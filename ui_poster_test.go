package main

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type posterRoundTripper func(*http.Request) (*http.Response, error)

func (f posterRoundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPosterLoadPanicReleasesWaitersAndCapacity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		cache := &posterCache{
			entries: map[string]*posterEntry{},
			client: &http.Client{Transport: posterRoundTripper(func(*http.Request) (*http.Response, error) {
				<-release
				panic("poster transport failed")
			})},
		}
		const rawURL = "https://example.com/shared.jpg"
		cache.start(posterSource{rawURL: rawURL, key: "thumbnail", maxSide: 10, thumbnail: true}, nil, nil)
		cache.start(posterSource{rawURL: rawURL, key: "hero", maxSide: 20}, nil, nil)
		synctest.Wait()
		close(release)
		synctest.Wait()
		if cache.pending != 0 || cache.thumbPending != 0 || len(cache.requests) != 0 {
			t.Fatalf("after panic: pending=%d, thumbnails=%d, requests=%d", cache.pending, cache.thumbPending, len(cache.requests))
		}
	})
}

func TestPosterImageBoundsLoadsAndRefreshes(t *testing.T) {
	var jpegData bytes.Buffer
	if err := jpeg.Encode(&jpegData, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		const host = "https://example.com/"
		urls := []string{"a", "b", "c", "d", "e", "a"}
		started := make(chan string, len(urls)+1)
		release := make(chan struct{})
		original := posters
		t.Cleanup(func() { posters = original })
		posters = &posterCache{
			entries: map[string]*posterEntry{},
			client: &http.Client{Transport: posterRoundTripper(func(r *http.Request) (*http.Response, error) {
				started <- r.URL.Path
				<-release
				return &http.Response{
					StatusCode: http.StatusOK,
					Body:       io.NopCloser(bytes.NewReader(jpegData.Bytes())),
				}, nil
			})},
		}
		tt := ui.NewTester(func() {
			ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Row().Children(func() {
					for _, path := range urls {
						posterImage(host+path, 8).Style(s.Width(8), s.Height(8))
					}
				})
				ui.Box().Style(s.Height(400), s.NoShrink(true))
				posterImage(host+"far", 8).Style(s.Width(8), s.Height(8))
			})
		}, 64, 24)

		synctest.Wait()
		inFlight := len(started)
		before := tt.Image().RGBAAt(3, 3)
		close(release)
		if inFlight != 4 {
			t.Errorf("started %d loads before releasing responses, want 4", inFlight)
		}
		synctest.Wait()
		if len(started) != 4 {
			t.Errorf("loads queued before the next frame: %d", len(started))
		}
		if !tt.FrameRequested() {
			t.Fatal("poster completion did not request a redraw")
		}
		tt.Frame()
		synctest.Wait()
		if len(started) != 5 {
			t.Errorf("made %d requests, want 5 distinct covers", len(started))
		}
		if after := tt.Image().RGBAAt(3, 3); after == before {
			t.Errorf("redraw still shows the placeholder at the first cover: %v", after)
		}
		tt.Scroll(ui.Point{X: 12, Y: 12}, 0, 600)
		synctest.Wait()
		if len(started) != 6 {
			t.Errorf("made %d requests after reaching the far cover, want 6", len(started))
		}
	})
}

func TestDownloadPoster(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 40, 56))
	for y := 0; y < 56; y++ {
		for x := 0; x < 40; x++ {
			img.Set(x, y, color.RGBA{R: 200, G: 80, B: 60, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	var gotUA, gotReferer string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		gotReferer = r.Header.Get("Referer")
		w.Header().Set("Content-Type", "image/jpeg")
		w.Write(buf.Bytes())
	}))
	defer srv.Close()

	src, err := posters.download(srv.URL+"/cover.jpg", 200)
	if err != nil {
		t.Fatalf("downloadPoster: %v", err)
	}
	if src == nil {
		t.Fatal("nil source")
	}
	if gotUA != posterUA {
		t.Fatalf("UA = %q", gotUA)
	}
	if gotReferer != srv.URL+"/" {
		t.Fatalf("Referer = %q", gotReferer)
	}
}

func TestLargePosterImageShowsThumbnailUntilSeparateDecodeCompletes(t *testing.T) {
	const cover = "https://example.com/picture.jpg"
	var data bytes.Buffer
	if err := jpeg.Encode(&data, image.NewGray(image.Rect(0, 0, 640, 960)), nil); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		original := posters
		t.Cleanup(func() { posters = original })
		sample := image.NewRGBA(image.Rect(0, 0, 20, 30))
		for y := range 30 {
			for x := range 20 {
				sample.SetRGBA(x, y, color.RGBA{R: 230, A: 255})
			}
		}
		thumb := ui.NewBitmap(sample)
		release := make(chan struct{})
		posters = &posterCache{
			entries: map[string]*posterEntry{cover: {src: thumb}},
			client: &http.Client{Transport: posterRoundTripper(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != cover {
					t.Errorf("hero request = %q, want the original cover URL", r.URL)
				}
				<-release
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data.Bytes()))}, nil
			})},
		}
		tt := ui.NewTester(func() {
			largePosterImage(cover).Style(s.Width(30), s.Height(40))
		}, 40, 50)
		synctest.Wait()
		first := tt.Image().RGBAAt(15, 15)
		close(release)
		if first.R < 200 || first.G != 0 || first.B != 0 {
			t.Errorf("cached thumbnail should fill the hero while the download waits: %v", first)
		}
		synctest.Wait()
		entry := posters.entries["detail:"+cover]
		if entry == nil || entry.src == nil {
			t.Fatal("large poster should load when a thumbnail of the same URL is already cached")
		}
		if w, h := entry.src.(*ui.Bitmap).Size(); w != 640 || h != 960 || posters.entries[cover].src != thumb {
			t.Fatalf("hero decoded at %dx%d or replaced its thumbnail", w, h)
		}
		tt.Frame()
		if after := tt.Image().RGBAAt(15, 15); after == first {
			t.Fatal("the full-sized image should replace its thumbnail after decoding")
		}
	})
}

func TestDownloadPosterHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	if _, err := posters.download(srv.URL+"/x.jpg", 200); err == nil {
		t.Fatal("expected error")
	}
}

func TestPosterDiskReusesOneOriginalAfterMemoryEviction(t *testing.T) {
	const cover = "https://example.com/cover.jpg"
	var data bytes.Buffer
	if err := jpeg.Encode(&data, image.NewGray(image.Rect(0, 480, 320, 960)), nil); err != nil {
		t.Fatal(err)
	}
	requests := 0
	client := &http.Client{Transport: posterRoundTripper(func(r *http.Request) (*http.Response, error) {
		requests++
		header := http.Header{}
		if r.URL.Path == "/private.jpg" {
			header.Set("Cache-Control", "private, no-store")
		}
		return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(bytes.NewReader(data.Bytes()))}, nil
	})}
	dir := t.TempDir()
	first := &posterCache{diskDir: dir, client: client}
	if _, err := first.download(cover, 150); err != nil {
		t.Fatal(err)
	}

	// An empty bitmap cache, as after eviction or reopening the app.
	next := &posterCache{diskDir: dir, client: client}
	src, err := next.download(cover, 1080)
	if err != nil || src == nil {
		t.Fatalf("cached hero: %v", err)
	}
	if w, h := src.(*ui.Bitmap).Size(); w != 320 || h != 480 || requests != 1 {
		t.Fatalf("hero size %dx%d, requests %d; expected the original from disk", w, h, requests)
	}

	path := next.posterDiskPath(cover)
	if err := os.WriteFile(path, []byte("not an image"), 0600); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(time.Hour)
	if err := os.Chtimes(path, future, future); err != nil {
		t.Fatal(err)
	}
	if _, err := next.download(cover, 150); err != nil || requests != 2 {
		t.Fatalf("an unreadable file should be replaced by a download: requests=%d, err=%v", requests, err)
	}
	const privateCover = "https://example.com/private.jpg"
	for range 2 {
		if _, err := next.download(privateCover, 150); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(next.posterDiskPath(privateCover)); !os.IsNotExist(err) || requests != 4 {
		t.Fatalf("no-store covers should never be written to disk: requests=%d, err=%v", requests, err)
	}
}

func TestPosterConcurrentSizesShareOneDownload(t *testing.T) {
	var data bytes.Buffer
	if err := jpeg.Encode(&data, image.NewGray(image.Rect(0, 0, 12, 20)), nil); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		calls := make(chan struct{}, 2)
		release := make(chan struct{})
		cache := &posterCache{client: &http.Client{Transport: posterRoundTripper(func(*http.Request) (*http.Response, error) {
			calls <- struct{}{}
			<-release
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data.Bytes()))}, nil
		})}}
		for _, size := range []int{10, 20} {
			go func() {
				src, err := cache.download("https://example.com/shared.jpg", size)
				if err != nil {
					t.Error(err)
					return
				}
				if _, height := src.(*ui.Bitmap).Size(); height != size {
					t.Errorf("decoded %d pixels high, want %d", height, size)
				}
			}()
		}
		synctest.Wait()
		close(release)
		if got := len(calls); got != 1 {
			t.Errorf("made %d requests for two sizes of one cover", got)
		}
	})
}

func TestVisiblePosterRetriesAfterCooldown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		original := posters
		t.Cleanup(func() { posters = original })
		posters = &posterCache{entries: map[string]*posterEntry{}}
		const key = "https://example.com/retry.jpg"
		calls := 0
		visible := ui.NewSignal(true)
		load := func() (ui.ImageSource, error) {
			calls++
			if calls <= 2 {
				return nil, io.ErrUnexpectedEOF
			}
			return ui.NewBitmap(image.NewRGBA(image.Rect(0, 0, 8, 8))), nil
		}
		tt := ui.NewTester(func() {
			ui.Dynamic(func() {
				if visible.Get() {
					posterImageWith(key, key, 8, load).Style(s.Width(8), s.Height(8))
				}
			})
		}, 32, 32)
		synctest.Wait()
		tt.Frame()
		synctest.Wait()
		if calls != 1 {
			t.Fatalf("requests before cooldown: %d", calls)
		}

		time.Sleep(posterRetryDelay)
		tt.Advance(posterRetryDelay)
		synctest.Wait()
		tt.Frame()
		time.Sleep(posterRetryDelay)
		tt.Advance(posterRetryDelay)
		tt.Frame()
		synctest.Wait()
		if calls != 2 {
			t.Fatalf("want one automatic retry, got %d requests", calls)
		}

		visible.Set(false)
		tt.Frame()
		visible.Set(true)
		tt.Frame()
		synctest.Wait()
		if calls != 3 || posters.entries[key].src == nil || posters.recent.Len() != 1 {
			t.Fatalf("retry on return: calls=%d, entries=%d", calls, posters.recent.Len())
		}
	})
}

func TestHomePosterRequestsThumbnailBeforeDetail(t *testing.T) {
	const cover = "https://example.com/large.jpg"
	const small = "https://example.com/small.jpg"
	var jpegData bytes.Buffer
	if err := jpeg.Encode(&jpegData, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		original := posters
		t.Cleanup(func() { posters = original })
		requests := make(chan string, 4)
		posters = &posterCache{
			entries: map[string]*posterEntry{},
			client: &http.Client{Transport: posterRoundTripper(func(r *http.Request) (*http.Response, error) {
				requests <- r.URL.String()
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(jpegData.Bytes()))}, nil
			})},
		}
		cardCover, cardThumb := cover, small
		detail := ui.NewSignal(false)
		tt := ui.NewTester(func() {
			ui.Dynamic(func() {
				if detail.Get() {
					largePosterImage(cardCover).Style(s.Width(30), s.Height(40))
					return
				}
				thumbnailPosterImage(cardCover, cardThumb, 300).Style(s.Width(30), s.Height(42))
			})
		}, 40, 64)
		synctest.Wait()
		if len(requests) != 1 || <-requests != small || posters.entries[cover].src == nil {
			t.Fatal("home should load only the thumbnail and keep it available for detail")
		}
		detail.Set(true)
		tt.Frame()
		synctest.Wait()
		if len(requests) != 1 || <-requests != cover || posters.entries["detail:"+cover].src == nil {
			t.Fatal("detail should load the original cover")
		}
	})
}

func TestVisiblePostersBeforeScrollMargin(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		original := posters
		t.Cleanup(func() { posters = original })
		posters = &posterCache{entries: map[string]*posterEntry{}}
		release := make(chan struct{})
		load := func() (ui.ImageSource, error) {
			<-release
			return nil, nil
		}
		ready := ui.NewSignal(false)
		tt := ui.NewTester(func() {
			ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				ui.Dynamic(func() {
					for _, key := range []string{"above", "a", "b", "c", "d"} {
						url := ""
						if ready.Get() {
							url = key
						}
						posterImageWith(url, key, 8, load).Style(s.Width(8), s.Height(8), s.NoShrink(true))
					}
				})
			})
		}, 32, 32)
		tt.Scroll(ui.Point{X: 10, Y: 12}, 0, 8)
		ready.Set(true)
		tt.Frame()
		synctest.Wait()
		if posters.pending != 4 || posters.entries["above"] != nil || posters.entries["d"] == nil {
			t.Error("prefetch displaced the last visible poster")
		}
		close(release)
		synctest.Wait()
		tt.Frame()
		synctest.Wait()
		if posters.entries["above"] == nil {
			t.Error("spare capacity should prefetch the nearby poster")
		}
	})
}

func TestGridThumbnailLoadsWhileDecodersAreBusy(t *testing.T) {
	var data bytes.Buffer
	if err := jpeg.Encode(&data, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		original, slots := posters, posterDecodes
		t.Cleanup(func() { posters, posterDecodes = original, slots })

		// Occupy all decoders. HTTP requests must still run to completion.
		posterDecodes = make(chan struct{}, cap(slots))
		if cap(posterDecodes) != 4 {
			t.Fatalf("decoder slots = %d, want 4", cap(posterDecodes))
		}
		for range 4 {
			posterDecodes <- struct{}{}
		}
		started := make(chan string, 18)
		posters = &posterCache{
			entries: map[string]*posterEntry{},
			client: &http.Client{Transport: posterRoundTripper(func(r *http.Request) (*http.Response, error) {
				started <- r.URL.Path
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data.Bytes()))}, nil
			})},
		}
		tt := ui.NewTester(func() {
			for i := range 18 {
				cover := "https://example.com/full/" + itoa(i)
				thumb := ""
				if i < 13 {
					thumb = "https://example.com/thumb/" + itoa(i)
				}
				thumbnailPosterImage(cover, thumb, 300).Style(s.Position(s.Absolute), s.Top(0), s.Left(0), s.Width(12), s.Height(17))
			}
		}, 32, 32)
		synctest.Wait()
		if len(started) != 16 || posters.thumbPending != 12 || posters.pending != 4 || posters.recent.Len() != 0 {
			t.Errorf("requests=%d, thumbnails=%d, other=%d, decoded=%d",
				len(started), posters.thumbPending, posters.pending, posters.recent.Len())
		}

		for range 4 {
			<-posterDecodes
		}
		synctest.Wait()
		tt.Frame()
		synctest.Wait()
		if len(started) != 18 || posters.recent.Len() != 18 || len(posterDecodes) != 0 {
			t.Fatalf("requests=%d, loaded=%d, busy decoders=%d", len(started), posters.recent.Len(), len(posterDecodes))
		}
	})
}

func TestDoubanPosterHTMLFallback(t *testing.T) {
	const base = "https://img9.doubanio.com"
	const small = "/view/photo/s_ratio_poster/public/p123.jpg"
	const large = "/view/photo/m_ratio_poster/public/p123.jpg"
	html := []byte("<html>not a poster</html>")
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	picture := buf.Bytes()
	for _, tc := range []struct {
		name, url     string
		first, second []byte
		wantOK        bool
	}{
		{"thumbnail", base + small, html, picture, true},
		{"detail", base + large, html, picture, true},
		{"original works", base + small, picture, nil, true},
		{"both fail", base + small, html, html, false},
		{"broken JPEG", base + small, picture[:8], nil, false},
		{"another host", "https://example.com" + small, html, nil, false},
		{"other artwork", base + "/other.jpg", html, nil, false},
		{"query", base + small + "?token=example", html, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := []string{tc.url}
			if tc.second != nil {
				want = append(want, "https://img3.doubanio.com"+strings.TrimPrefix(tc.url, base))
			}
			calls := 0
			cache := &posterCache{diskDir: t.TempDir()}
			cache.client = &http.Client{Transport: posterRoundTripper(func(r *http.Request) (*http.Response, error) {
				if calls >= len(want) || r.URL.String() != want[calls] {
					t.Fatalf("unexpected request %d: %s", calls+1, r.URL)
				}
				body := tc.first
				if calls == 1 {
					body = tc.second
				}
				calls++
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(body))}, nil
			})}
			src, err := cache.download(tc.url, 300)
			if (err == nil) != tc.wantOK || (src != nil) != tc.wantOK || calls != len(want) {
				t.Fatalf("requests=%d, decoded=%t, err=%v", calls, src != nil, err)
			}

			saved := readPosterFile(cache.posterDiskPath(tc.url), posterBodyLimit)
			if !tc.wantOK {
				if saved != nil {
					t.Fatal("failed response was cached")
				}
				return
			}
			if !bytes.Equal(saved, picture) {
				t.Fatal("missing JPEG at the original cache key")
			}
			if _, err := cache.download(tc.url, 300); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPosterThumbnailFallsBackToOriginal(t *testing.T) {
	const cover = "https://img3.doubanio.com/view/photo/m_ratio_poster/public/p123.jpg"
	var original bytes.Buffer
	if err := jpeg.Encode(&original, image.NewGray(image.Rect(0, 0, 640, 960)), nil); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, thumb string
		cached      bool
	}{
		{"old chart with cached original", "", true},
		{"explicit thumbnail without cache", "https://example.com/missing.jpg", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			synctest.Test(t, func(t *testing.T) {
				previous := posters
				t.Cleanup(func() { posters = previous })
				cardThumb := tc.thumb
				if cardThumb == "" {
					cardThumb = "https://img3.doubanio.com/view/photo/s_ratio_poster/public/p123.jpg"
				}
				var thumbnails, originals int
				posters = &posterCache{entries: map[string]*posterEntry{}, diskDir: dir, client: &http.Client{Transport: posterRoundTripper(func(r *http.Request) (*http.Response, error) {
					switch r.URL.String() {
					case cardThumb:
						thumbnails++
						return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
					case cover:
						originals++
						return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(original.Bytes()))}, nil
					default:
						t.Errorf("unexpected poster request")
						return nil, io.ErrUnexpectedEOF
					}
				})}}
				if tc.cached {
					posters.savePosterFile(posters.posterDiskPath(cover), original.Bytes(), time.Now().Add(time.Hour))
				}
				detail := ui.NewSignal(false)
				tt := ui.NewTester(func() {
					ui.Dynamic(func() {
						if detail.Get() {
							largePosterImage(cover).Style(s.Width(30), s.Height(40))
							return
						}
						for range 2 {
							thumbnailPosterImage(cover, cardThumb, 300).Style(s.Position(s.Absolute), s.Width(30), s.Height(42))
						}
					})
				}, 40, 64)
				before := tt.Image().RGBAAt(15, 15)
				for range 3 {
					synctest.Wait()
					tt.Frame()
				}
				synctest.Wait()
				e := posters.entries[cover]
				if e == nil || e.src == nil || tt.Image().RGBAAt(15, 15) == before {
					t.Fatalf("thumbnail 404 left a placeholder: thumbnail requests=%d original requests=%d", thumbnails, originals)
				}
				if _, h := e.src.(*ui.Bitmap).Size(); h != 300 {
					t.Fatalf("grid height %d", h)
				}
				time.Sleep(posterRetryDelay)
				tt.Advance(posterRetryDelay)
				detail.Set(true)
				tt.Frame()
				synctest.Wait()
				if _, h := posters.entries["detail:"+cover].src.(*ui.Bitmap).Size(); h != 960 {
					t.Fatalf("detail height %d", h)
				}
				if thumbnails != 1 || (tc.cached && originals != 0) || (!tc.cached && originals != 1) {
					t.Fatalf("thumbnail requests=%d original requests=%d", thumbnails, originals)
				}
			})
		})
	}
}

// A grid of oversized responses must not turn into twelve simultaneous originals.
func TestPosterOversizedThumbnailsShareOriginalBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		previous := posters
		t.Cleanup(func() { posters = previous })
		const size = 1 << 20
		data := make([]byte, size)
		readers := make(chan *bytes.Reader, 12)
		release := make(chan struct{})
		posters = &posterCache{entries: map[string]*posterEntry{}, client: &http.Client{Transport: posterRoundTripper(func(r *http.Request) (*http.Response, error) {
			if strings.HasPrefix(r.URL.Path, "/thumb/") {
				body := bytes.NewReader(data)
				readers <- body
				length := int64(-1)
				if r.URL.Path == "/thumb/0" {
					length = size
				}
				return &http.Response{StatusCode: http.StatusOK, ContentLength: length, Body: io.NopCloser(body)}, nil
			}
			<-release
			return &http.Response{StatusCode: http.StatusNotFound, Body: http.NoBody}, nil
		})}}
		tt := ui.NewTester(func() {
			for i := range 12 {
				thumbnailPosterImage("https://example.com/full/"+itoa(i), "https://example.com/thumb/"+itoa(i), 300).Style(s.Position(s.Absolute), s.Width(10), s.Height(10))
			}
		}, 32, 32)
		synctest.Wait()
		tt.Frame()
		synctest.Wait()
		if posters.pending != 4 || posters.thumbPending != 0 || len(readers) != 12 {
			t.Errorf("originals=%d thumbnails=%d responses=%d", posters.pending, posters.thumbPending, len(readers))
		}
		total := 0
		for len(readers) > 0 {
			n := size - (<-readers).Len()
			if n > thumbnailBodyLimit+1 {
				t.Errorf("read %d bytes", n)
			}
			total += n
		}
		if total != 11*(thumbnailBodyLimit+1) {
			t.Errorf("oversized responses read %d bytes", total)
		}
		t.Logf("12 oversized thumbnails: %d bytes read, %d original slots in use", total, posters.pending)
		close(release)
		for range 5 {
			synctest.Wait()
			tt.Frame()
		}
		synctest.Wait()
		if posters.pending != 0 || posters.thumbPending != 0 || len(posters.requests) != 0 || posters.recent.Len() != 12 {
			t.Fatal("fallback requests did not drain")
		}
	})
}

func TestPosterRetryStopsOutsideViewport(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		previous := posters
		t.Cleanup(func() { posters = previous })
		posters = &posterCache{entries: map[string]*posterEntry{}}
		calls := 0
		tt := ui.NewTester(func() {
			ui.ScrollView().Style(s.Width(s.Fill), s.Height(s.Fill)).Children(func() {
				posterImageWith("poster", "poster", 8, func() (ui.ImageSource, error) { calls++; return nil, io.ErrUnexpectedEOF }).Style(s.Width(8), s.Height(8), s.NoShrink(true))
				ui.Box().Style(s.Height(400), s.NoShrink(true))
			})
		}, 32, 32)
		synctest.Wait()
		tt.Frame()
		tt.Scroll(ui.Point{X: 10, Y: 12}, 0, 200)
		time.Sleep(posterRetryDelay)
		tt.Advance(posterRetryDelay)
		synctest.Wait()
		if calls != 1 {
			t.Fatalf("retry after scrolling away: %d loads", calls)
		}
		tt.Scroll(ui.Point{X: 10, Y: 12}, 0, -400)
		synctest.Wait()
		if calls != 2 {
			t.Fatalf("after scrolling back: %d loads", calls)
		}
	})
}

func TestPosterSharedDownloadRespectsEachBodyLimit(t *testing.T) {
	const url = "https://example.com/shared.jpg"
	var data bytes.Buffer
	if err := jpeg.Encode(&data, image.NewGray(image.Rect(0, 0, 20, 30)), nil); err != nil {
		t.Fatal(err)
	}
	// A decodable JPEG larger than the thumbnail budget.
	data.Write(make([]byte, thumbnailBodyLimit))
	for _, thumbFirst := range []bool{false, true} {
		name := "original first"
		if thumbFirst {
			name = "thumbnail first"
		}
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				calls := 0
				release := make(chan struct{})
				cache := &posterCache{client: &http.Client{Transport: posterRoundTripper(func(*http.Request) (*http.Response, error) {
					calls++
					<-release
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(bytes.NewReader(data.Bytes()))}, nil
				})}}
				for _, thumbnail := range []bool{thumbFirst, !thumbFirst} {
					go func() {
						if thumbnail {
							if src, err := cache.downloadLimited(url, 10, thumbnailBodyLimit); err != errPosterTooLarge || src != nil {
								t.Errorf("oversized shared thumbnail: decoded=%t err=%v", src != nil, err)
							}
						} else if src, err := cache.download(url, 1080); err != nil || src == nil {
							t.Errorf("original: decoded=%t err=%v", src != nil, err)
						}
					}()
					synctest.Wait()
				}
				close(release)
				synctest.Wait()
				want := 1
				if thumbFirst {
					want = 2
				}
				if calls != want {
					t.Fatalf("requests=%d, want %d", calls, want)
				}
			})
		})
	}
}

func TestJarPosterDownload(t *testing.T) {
	const raw = "https://example.com/p.jpg?w=128"
	const marked = "jar+" + raw
	var data bytes.Buffer
	if err := jpeg.Encode(&data, image.NewGray(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	ordinary := 0
	cache := &posterCache{diskDir: t.TempDir(), client: &http.Client{Transport: posterRoundTripper(func(*http.Request) (*http.Response, error) {
		ordinary++
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data.Bytes()))}, nil
	})}}
	original := jarPosterClient
	restricted := *original
	jarPosterClient = &restricted
	t.Cleanup(func() { jarPosterClient = original })
	if restricted.Jar != nil {
		t.Fatal("poster client has a cookie jar")
	}
	calls := 0
	restricted.Transport = posterRoundTripper(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Authorization") != "" || r.Header.Get("Cookie") != "" || r.Header.Get("Referer") != "https://"+r.URL.Host+"/" {
			t.Error("unexpected poster headers")
		}
		if r.URL.String() == raw {
			return &http.Response{StatusCode: 302, Header: http.Header{"Location": {"https://cdn.example.com/p.jpg"}, "Set-Cookie": {"fixture=x; Domain=example.com"}}, Body: http.NoBody}, nil
		}
		if r.URL.String() != "https://cdn.example.com/p.jpg" {
			t.Error("unexpected target")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(data.Bytes()))}, nil
	})
	for _, source := range []string{raw, marked, marked} {
		if _, err := cache.download(source, 8); err != nil {
			t.Fatal(err)
		}
	}
	if ordinary != 1 || calls != 2 || cache.posterDiskPath(raw) == cache.posterDiskPath(marked) {
		t.Fatal("poster cache or transport isolation", ordinary, calls)
	}
}

func TestJarPosterRejectsUnsafeTargets(t *testing.T) {
	cache := &posterCache{client: &http.Client{Transport: posterRoundTripper(func(*http.Request) (*http.Response, error) {
		t.Fatal("ordinary transport used for marked poster")
		return nil, nil
	})}}
	for _, raw := range []string{"http://127.0.0.1/a", "http://10.0.0.1/a", "https://127.0.0.1/p", "https://[::1]/p", "https://192.168.1.1/a", "https://user@example.com/a", "jar+https://example.com/p", "file:///tmp/p", "proxy://do=image", "https://example.com/a|Cookie=fixture"} {
		if _, _, err := cache.fetchPosterBytes("jar+"+raw, 128); err == nil {
			t.Fatal("unsafe poster accepted")
		}
		req, err := http.NewRequest("GET", raw, nil)
		if err == nil && !strings.Contains(raw, "|") && jarPosterClient.CheckRedirect(req, nil) == nil {
			t.Fatal("unsafe redirect accepted")
		}
	}
	req, err := http.NewRequest(http.MethodGet, "http://example.com/a", nil)
	if err != nil || jarPosterClient.CheckRedirect(req, nil) != nil {
		t.Fatal("public http poster rejected", err)
	}
	if req.Header.Get("Referer") != "http://example.com/" {
		t.Fatal(req.Header.Get("Referer"))
	}
}
