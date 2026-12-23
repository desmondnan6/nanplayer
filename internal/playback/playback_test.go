package playback

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
)

// mediaServer is a fake upstream media host recording the headers it
// sees, keyed by path.
type mediaServer struct {
	*httptest.Server
	mu      sync.Mutex
	headers map[string]http.Header
}

func newMediaServer(t *testing.T, handler http.HandlerFunc) *mediaServer {
	t.Helper()
	ms := &mediaServer{headers: map[string]http.Header{}}
	ms.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ms.mu.Lock()
		ms.headers[r.URL.Path] = r.Header.Clone()
		ms.mu.Unlock()
		handler(w, r)
	}))
	t.Cleanup(ms.Close)
	return ms
}

func (ms *mediaServer) seen(path string) http.Header {
	ms.mu.Lock()
	defer ms.mu.Unlock()
	return ms.headers[path]
}

func get(t *testing.T, url string, headers map[string]string) (int, http.Header, string) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return resp.StatusCode, resp.Header, string(body)
}

func TestOpenHLSRewritesAndInjectsHeaders(t *testing.T) {
	ms := newMediaServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-KEY:METHOD=AES-128,URI=\"key.bin\"\n#EXTINF:4,\nseg1.ts\n#EXTINF:4,\nseg2.ts\n#EXT-X-ENDLIST\n")
		case "/seg1.ts":
			fmt.Fprint(w, "segment-one")
		case "/key.bin":
			fmt.Fprint(w, "key-bytes")
		default:
			http.NotFound(w, r)
		}
	})
	svc := New(nil, "")
	defer svc.Close()
	opened, err := svc.Open(context.Background(), catalog.Playback{
		URL: ms.URL + "/index.m3u8",
		Headers: map[string]string{
			"Referer":    "https://example.com/watch",
			"User-Agent": "XiaomuTest/1.0",
		},
	}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer opened.Close()
	if !strings.HasPrefix(opened.URL, "http://127.0.0.1:") {
		t.Fatalf("opened URL = %q, want loopback", opened.URL)
	}
	if opened.Filename != "index.m3u8" {
		t.Fatalf("Filename = %q, want index.m3u8 (URL fallback)", opened.Filename)
	}

	status, _, body := get(t, opened.URL, nil)
	if status != http.StatusOK {
		t.Fatalf("playlist status = %d", status)
	}
	if strings.Contains(body, "\nseg1.ts") || strings.Contains(body, `URI="key.bin"`) {
		t.Fatalf("playlist not rewritten:\n%s", body)
	}
	if !strings.Contains(body, "/sub?url=") {
		t.Fatalf("playlist has no proxy sub URLs:\n%s", body)
	}
	if got := ms.seen("/index.m3u8"); got.Get("Referer") != "https://example.com/watch" || got.Get("User-Agent") != "XiaomuTest/1.0" {
		t.Fatalf("upstream playlist headers = %v", got)
	}

	// Follow the first rewritten segment through the proxy.
	var segURL string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "http://127.0.0.1:") {
			segURL = line
			break
		}
	}
	if segURL == "" {
		t.Fatalf("no rewritten segment URL in:\n%s", body)
	}
	status, _, segBody := get(t, segURL, nil)
	if status != http.StatusOK || segBody != "segment-one" {
		t.Fatalf("segment = %d %q", status, segBody)
	}
	if got := ms.seen("/seg1.ts"); got.Get("Referer") != "https://example.com/watch" || got.Get("User-Agent") != "XiaomuTest/1.0" {
		t.Fatalf("upstream segment headers = %v", got)
	}
}

func TestOpenHLSByteRanges(t *testing.T) {
	ms := newMediaServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nvideo.m3u8\n")
		case "/video.m3u8":
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:4,\n#EXT-X-BYTERANGE:4@4\nall.ts\n#EXT-X-ENDLIST\n")
		case "/all.ts":
			http.ServeContent(w, r, "all.ts", time.Time{}, strings.NewReader("0123456789"))
		default:
			http.NotFound(w, r)
		}
	})
	svc := New(nil, "")
	defer svc.Close()
	opened, err := svc.Open(t.Context(), catalog.Playback{URL: ms.URL + "/index.m3u8"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	target := opened.URL
	headers := map[string]string{"Range": "bytes=4-7"}
	for _, path := range []string{"/index.m3u8", "/video.m3u8"} {
		status, _, body := get(t, target, headers)
		if status != http.StatusOK || ms.seen(path).Get("Range") != "" {
			t.Fatalf("%s playlist requested partially, status=%d", path, status)
		}
		target = ""
		for line := range strings.Lines(body) {
			if strings.HasPrefix(line, "http://127.0.0.1:") {
				target = strings.TrimSpace(line)
			}
		}
		if target == "" {
			t.Fatalf("no rewritten child of %s", path)
		}
	}
	status, h, body := get(t, target, headers)
	if status != http.StatusPartialContent || h.Get("Content-Range") != "bytes 4-7/10" || body != "4567" {
		t.Fatalf("HLS range: upstream=%q status=%d body=%q, want 206 with 4567", ms.seen("/all.ts").Get("Range"), status, body)
	}
}

func TestOpenStreamDeliversSeekPrefix(t *testing.T) {
	const offset = 3 << 20
	const length = 2 << 20
	const prefix = 32 << 10
	release := make(chan struct{})
	defer close(release)
	ms := newMediaServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, offset+length))
		w.Header().Set("Content-Length", fmt.Sprint(length))
		w.Header().Set("ETag", `"current"`)
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, strings.Repeat("x", prefix))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	svc := New(nil, "")
	defer svc.Close()
	opened, err := svc.Open(t.Context(), catalog.Playback{Streams: []catalog.Stream{
		{URL: ms.URL + "/movie.mp4", NativePlayable: true},
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	req, err := http.NewRequest(http.MethodGet, opened.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=3145728-")
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("first 32 KiB blocked on the rest of the stream: %v", err)
	}
	defer resp.Body.Close()
	buf := make([]byte, prefix)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != strings.Repeat("x", prefix) {
		t.Fatalf("bad seek prefix: %v", err)
	}
	if got := ms.seen("/movie.mp4").Get("Range"); got != "bytes=3145728-" || resp.Header.Get("ETag") != `"current"` {
		t.Fatalf("proxy changed player range or validator: range=%q tag=%q", got, resp.Header.Get("ETag"))
	}
}

func TestOpenRangePassthrough(t *testing.T) {
	content := []byte("0123456789abcdef")
	ms := newMediaServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "movie.mp4", time.Unix(0, 0), strings.NewReader(string(content)))
	})
	svc := New(nil, "")
	defer svc.Close()
	opened, err := svc.Open(context.Background(), catalog.Playback{URL: ms.URL + "/movie.mp4"}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer opened.Close()

	status, header, body := get(t, opened.URL, map[string]string{"Range": "bytes=4-7"})
	if status != http.StatusPartialContent {
		t.Fatalf("status = %d, want 206", status)
	}
	if body != "4567" {
		t.Fatalf("body = %q, want 4567", body)
	}
	if got := header.Get("Content-Range"); got != "bytes 4-7/16" {
		t.Fatalf("Content-Range = %q", got)
	}
}

func TestOpenPicksStream(t *testing.T) {
	ms := newMediaServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "media:"+r.URL.Path)
	})
	streams := []catalog.Stream{
		{Label: "高清", Quality: "high", URL: ms.URL + "/high.mp4", NativePlayable: true, Filename: "示例片-高清.mp4"},
		{Label: "原盘", Quality: "original", URL: ms.URL + "/orig.mkv", NativePlayable: true, IsOriginal: true, Filename: "示例片-原盘.mkv"},
	}

	svc := New(nil, "original")
	defer svc.Close()
	opened, err := svc.Open(context.Background(), catalog.Playback{Streams: streams}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer opened.Close()
	if opened.Stream != 1 || opened.Filename != "示例片-原盘.mkv" {
		t.Fatalf("opened = %+v, want original stream", opened)
	}
	if len(opened.Streams) != 2 {
		t.Fatalf("Streams = %d, want 2", len(opened.Streams))
	}

	// An explicit URL match beats the quality preference (desktop
	// selectPlaybackStream semantics).
	opened2, err := svc.Open(context.Background(), catalog.Playback{URL: ms.URL + "/high.mp4", Streams: streams}, nil)
	if err != nil {
		t.Fatalf("Open 2: %v", err)
	}
	defer opened2.Close()
	if opened2.Stream != 0 {
		t.Fatalf("opened2.Stream = %d, want 0 (URL match)", opened2.Stream)
	}
}

func TestOpenRejectsBadURL(t *testing.T) {
	svc := New(nil, "")
	defer svc.Close()
	for _, raw := range []string{"", "ftp://example.com/movie.mp4", "example.com/movie.mp4"} {
		if _, err := svc.Open(context.Background(), catalog.Playback{URL: raw}, nil); err == nil {
			t.Fatalf("Open(%q) succeeded, want error", raw)
		}
	}
}

func TestOpenParseResolves(t *testing.T) {
	var ms *mediaServer
	ms = newMediaServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/play.html":
			w.Header().Set("Content-Type", "text/html")
			fmt.Fprintf(w, `<html><script>var u = "%s/media.m3u8";</script></html>`, ms.URL)
		case "/media.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:4,\nseg.ts\n#EXT-X-ENDLIST\n")
		default:
			http.NotFound(w, r)
		}
	})
	svc := New(nil, "")
	defer svc.Close()
	opened, err := svc.Open(context.Background(), catalog.Playback{URL: ms.URL + "/play.html", Parse: true}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer opened.Close()
	status, _, body := get(t, opened.URL, nil)
	if status != http.StatusOK || !strings.Contains(body, "#EXTM3U") {
		t.Fatalf("resolved playlist = %d %q", status, body)
	}
}

func TestOpenPanShareNeedsAuth(t *testing.T) {
	pan.SetDefaultCredentials(pan.Credentials{})
	svc := New(nil, "")
	defer svc.Close()
	_, err := svc.Open(context.Background(), catalog.Playback{PanShare: "https://pan.quark.cn/s/abc123DEF456"}, nil)
	var authErr *pan.AuthRequiredError
	if !errors.As(err, &authErr) {
		t.Fatalf("Open PanShare err = %v, want AuthRequiredError", err)
	}
}

func TestOpenEpisodePanLinkNeedsAuth(t *testing.T) {
	pan.SetDefaultCredentials(pan.Credentials{})
	svc := New(nil, "")
	defer svc.Close()
	called := false
	svc.playSite = func(context.Context, int64, string, library.Entry, string, catalog.Episode, string) (catalog.Playback, error) {
		called = true
		return catalog.Playback{}, nil
	}
	_, err := svc.OpenEpisode(context.Background(), EpisodeRequest{
		ConfigID: 3,
		Platform: "ios",
		Entry:    library.Entry{Site: config.Site{Key: "pan", Name: "网盘站", Kind: config.KindPanShare}},
		Line:     "网盘",
		Episode:  catalog.Episode{Name: "正片", ID: "https://pan.quark.cn/s/abc123DEF456"},
	})
	if called {
		t.Fatal("pan-link episode opened the site session")
	}
	var failure *library.Failure
	if !errors.As(err, &failure) || failure.Class != library.ClassAuth {
		t.Fatalf("OpenEpisode err = %v, want auth failure", err)
	}
}

func TestOpenEpisodeViaPlaySite(t *testing.T) {
	ms := newMediaServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "media")
	})
	svc := New(nil, "")
	defer svc.Close()
	svc.playSite = func(_ context.Context, _ int64, _ string, _ library.Entry, line string, ep catalog.Episode, _ string) (catalog.Playback, error) {
		if line != "线路一" || ep.ID != "ep1" {
			return catalog.Playback{}, fmt.Errorf("unexpected line/episode %q %q", line, ep.ID)
		}
		return catalog.Playback{URL: ms.URL + "/movie.mp4", Danmaku: "dm-hint"}, nil
	}
	opened, err := svc.OpenEpisode(context.Background(), EpisodeRequest{
		ConfigID: 3,
		Platform: "android",
		Entry:    library.Entry{Site: config.Site{Key: "ok", Name: "示例站", Kind: config.KindJSON}},
		Line:     "线路一",
		Episode:  catalog.Episode{Name: "第1集", ID: "ep1"},
	})
	if err != nil {
		t.Fatalf("OpenEpisode: %v", err)
	}
	defer opened.Close()
	if opened.Danmaku != "dm-hint" || opened.Stream != -1 {
		t.Fatalf("opened = %+v", opened)
	}
	status, _, body := get(t, opened.URL, nil)
	if status != http.StatusOK || body != "media" {
		t.Fatalf("media = %d %q", status, body)
	}

	// A PlaySite failure passes through untouched (already classified
	// and logged by library.PlaySite).
	want := &library.Failure{Class: library.ClassTimeout, Err: context.DeadlineExceeded}
	svc.playSite = func(context.Context, int64, string, library.Entry, string, catalog.Episode, string) (catalog.Playback, error) {
		return catalog.Playback{}, want
	}
	_, err = svc.OpenEpisode(context.Background(), EpisodeRequest{
		ConfigID: 3,
		Platform: "android",
		Entry:    library.Entry{Site: config.Site{Key: "ok", Name: "示例站", Kind: config.KindJSON}},
		Episode:  catalog.Episode{Name: "第1集", ID: "ep1"},
	})
	if !errors.Is(err, want) {
		t.Fatalf("OpenEpisode err = %v, want passthrough of %v", err, want)
	}
}

func TestOpenedCloseUnmounts(t *testing.T) {
	ms := newMediaServer(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "media")
	})
	svc := New(nil, "")
	defer svc.Close()
	opened, err := svc.Open(context.Background(), catalog.Playback{URL: ms.URL + "/movie.mp4"}, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	opened.Close()
	status, _, _ := get(t, opened.URL, nil)
	if status != http.StatusNotFound {
		t.Fatalf("status after Close = %d, want 404", status)
	}
}
