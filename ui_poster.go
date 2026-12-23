// Poster loading for remote cover images. Replaces ui/netimage: its
// cache abandons pictures that are not re-asked for within 2 seconds,
// which fits continuously-rendered views but not this app's
// render-on-update shell — slow CDNs lost the race and covers stayed
// placeholders. This loader shares in-flight downloads (browser UA +
// same-origin Referer for anti-hotlink CDNs), decodes, keeps the
// bitmap in memory, saves reusable originals on disk, and asks the
// image to refresh when the cover lands.
// A visible failed cover gets one automatic retry after a cooldown.
package main

import (
	"container/list"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/httpx"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
)

type posterSource struct {
	rawURL, key string
	maxSide     int
	thumbnail   bool
}

type posterEntry struct {
	src      ui.ImageSource
	recent   *list.Element
	bytes    int
	retryAt  time.Time
	original bool // thumbnail failed; admit the original on the next visible pass
}

type posterCache struct {
	mu           sync.Mutex
	entries      map[string]*posterEntry
	client       *http.Client
	recent       list.List
	bytes        int
	pending      int
	thumbPending int
	requests     map[string]*posterRequest

	completed *ui.Signal[int] // only touched on the UI thread

	diskDir string
	diskMu  sync.Mutex
}

type posterRequest struct {
	limit int
	done  chan struct{}
	data  []byte
	err   error
}

var posters = &posterCache{
	entries: map[string]*posterEntry{},
	client:  &http.Client{Timeout: 30 * time.Second},
}

const posterUA = "Mozilla/5.0 (Linux; Android 13; Pixel 7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Mobile Safari/537.36"

const (
	posterCacheMaxEntries = 192
	posterCacheMaxBytes   = 32 << 20
	posterPrefetchMargin  = 120
	posterMaxLoads        = 4
	thumbnailMaxLoads     = 12
	posterMaxDecodes      = 4
	posterRetryDelay      = 5 * time.Second
)

// posterImage renders the cover at rawURL, or a placeholder box while
// it loads (or after it failed). maxSide bounds the decoded bitmap.
func posterImage(rawURL string, maxSide int) *ui.ImageElement {
	return cachedPosterImage(rawURL, rawURL, maxSide)
}

// Keep the hero's decode separate from thumbnails of the same URL.
func largePosterImage(rawURL string) *ui.ImageElement {
	return cachedPosterImage(rawURL, "detail:"+rawURL, 1080)
}

func cachedPosterImage(rawURL, key string, maxSide int) *ui.ImageElement {
	return posterImageWith(rawURL, key, maxSide, nil)
}

// load, when supplied, keeps authenticated artwork in the memory cache only.
func posterImageWith(rawURL, key string, maxSide int, load func() (ui.ImageSource, error)) *ui.ImageElement {
	return posterImageFit(rawURL, key, maxSide, ui.Cover, nil, load)
}

func posterImageFit(rawURL, key string, maxSide int, fit ui.Fit, fallback ui.ImageSource, load func() (ui.ImageSource, error)) *ui.ImageElement {
	return renderPoster(posterSource{rawURL: rawURL, key: key, maxSide: maxSide}, fit, fallback, load)
}

// Share the cover key with detail's initial bitmap, never its full-size decode.
func thumbnailPosterImage(cover, thumb string, maxSide int) *ui.ImageElement {
	if cover == "" {
		return posterImage(thumb, maxSide)
	}
	if thumb == "" || thumb == cover {
		return posterImage(cover, maxSide)
	}
	return renderPoster(posterSource{rawURL: thumb, key: cover, maxSide: maxSide, thumbnail: true}, ui.Cover, nil, nil)
}

func renderPoster(source posterSource, fit ui.Fit, fallback ui.ImageSource, load func() (ui.ImageSource, error)) *ui.ImageElement {
	rawURL, key := source.rawURL, source.key
	c := ui.Current()
	cache := posters
	// A memory-cache hit is available on the very first frame, before InView.
	initial, done, _ := cache.lookup(key, rawURL, load == nil, fallback)
	src := ui.NewSignal[ui.ImageSource](initial)
	picture := ui.Image(src).Fit(fit)
	picture.Role(ui.RoleImage)
	// Override the bitmap's intrinsic dimensions, including a nil image's
	// zero height. The caller supplies a box or a width and aspect ratio.
	picture.Style(s.Width(s.Auto), s.Height(s.Auto), s.Background(func() s.Color {
		if src.Get() == nil {
			return colPlaceholder
		}
		return s.Transparent
	}))
	if rawURL == "" {
		return picture
	}

	visible := picture.InView(ui.InViewOptions{})
	nearby := picture.InView(ui.InViewOptions{Margin: s.Pad(posterPrefetchMargin)})
	if cache.completed == nil {
		cache.completed = ui.NewSignal(0)
	}
	type view struct {
		visible, nearby bool
		version         int
	}
	release := func() {
		src.Set(fallback)
		done = false
	}
	var failure time.Time
	ui.Watch(func() view {
		v := view{visible: visible.Get(), nearby: nearby.Get()}
		if (v.visible || v.nearby) && !done {
			v.version = cache.completed.Get()
		}
		return v
	}, func(v, prev view) {
		if !v.visible {
			failure = time.Time{}
		}
		if !v.visible && !v.nearby {
			// Drop the bitmap when the row leaves the prefetch margin.
			if prev.visible || prev.nearby {
				release()
			} else if src.Peek() != nil {
				// Keep a cache hit through the first layout only. Entering
				// the margin cancels this before the next frame.
				first := true
				ui.OnFrame(func(ui.Frame) bool {
					if first {
						first = false
						return true
					}
					release()
					return false
				})
			}
			return
		}
		image, loaded, retryAt := cache.lookup(key, rawURL, load == nil, fallback)
		done = loaded
		src.Set(image)
		if loaded {
			return
		}
		start := func() { cache.start(source, c, load) }
		if !retryAt.IsZero() {
			// All cells sharing this failure get just one retry per visit.
			if !v.visible || (!failure.IsZero() && failure != retryAt) {
				return
			}
			failure = retryAt
			if wait := time.Until(retryAt); wait > 0 {
				ui.OnCleanup(c.After(wait, start))
				return
			}
		}
		if v.visible {
			start()
		} else {
			// InView updates arrive one element at a time after layout.
			// Let every visible cell compete before prefetching spare slots.
			ui.OnCleanup(c.After(0, start))
		}
	})
	return picture
}

func (p *posterCache) lookup(key, rawURL string, thumbnail bool, fallback ui.ImageSource) (ui.ImageSource, bool, time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry := p.entries[key]
	if entry != nil {
		if entry.recent != nil {
			p.recent.MoveToFront(entry.recent)
		}
		if entry.src != nil {
			return entry.src, true, time.Time{}
		}
		if entry.recent != nil {
			return fallback, !entry.original && entry.retryAt.IsZero(), entry.retryAt
		}
	}
	if thumbnail && key != rawURL {
		if thumb := p.entries[rawURL]; thumb != nil && thumb.src != nil {
			return thumb.src, false, time.Time{}
		}
	}
	return fallback, false, time.Time{}
}

func (p *posterCache) start(
	source posterSource,
	window *ui.Context,
	load func() (ui.ImageSource, error),
) {
	p.mu.Lock()
	defer p.mu.Unlock()
	// Completion wakes unresolved images instead of queuing stale rows.
	entry := p.entries[source.key]
	if entry != nil {
		if entry.original {
			// Release the thumbnail slot before competing with full covers.
			source.rawURL, source.thumbnail = source.key, false
		} else if entry.retryAt.IsZero() || time.Now().Before(entry.retryAt) {
			return
		}
	}
	pending, limit := &p.pending, posterMaxLoads
	if source.thumbnail {
		pending, limit = &p.thumbPending, thumbnailMaxLoads
	}
	if *pending >= limit {
		return
	}
	if entry != nil {
		p.recent.Remove(entry.recent)
	}
	p.entries[source.key] = &posterEntry{}
	*pending++
	go logging.Guard("fetchPoster", func() { p.fetch(source, window, load) })
}

func (p *posterCache) fetch(source posterSource, window *ui.Context, load func() (ui.ImageSource, error)) {
	var src ui.ImageSource
	var err error
	defer func() {
		p.finish(source, src, err != nil)
		if window != nil {
			window.Post(func() { p.completed.Set(p.completed.Peek() + 1) })
		}
	}()
	if source.thumbnail {
		src, err = p.downloadLimited(source.rawURL, source.maxSide, thumbnailBodyLimit)
	} else if load == nil {
		src, err = p.download(source.rawURL, source.maxSide)
	} else {
		src, err = load()
	}
	if err != nil {
		attrs := []slog.Attr{logging.Err(err)}
		if u, perr := url.Parse(source.rawURL); perr == nil {
			attrs = append(attrs, logging.URL(u))
		}
		logging.Warn(context.Background(), "poster load failed", attrs...)
	}
}

func (p *posterCache) finish(source posterSource, src ui.ImageSource, failed bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if source.thumbnail {
		p.thumbPending--
	} else {
		p.pending--
	}
	key := source.key
	if e := p.entries[key]; e != nil {
		e.src = src
		if failed && source.thumbnail {
			e.original = true
		} else if failed {
			e.retryAt = time.Now().Add(posterRetryDelay)
		}
		if bmp, ok := src.(*ui.Bitmap); ok {
			w, h := bmp.Size()
			e.bytes = w * h * 4
		}
		p.bytes += e.bytes
		e.recent = p.recent.PushFront(key)
		for p.recent.Len() > posterCacheMaxEntries || p.bytes > posterCacheMaxBytes {
			last := p.recent.Back()
			key := last.Value.(string)
			p.bytes -= p.entries[key].bytes
			delete(p.entries, key)
			p.recent.Remove(last)
		}
	}
}

func (p *posterCache) download(rawURL string, maxSide int) (ui.ImageSource, error) {
	return p.downloadLimited(rawURL, maxSide, posterBodyLimit)
}

func (p *posterCache) downloadLimited(rawURL string, maxSide, limit int) (ui.ImageSource, error) {
	// The hero and thumbnail use separate decoded sizes of the same original.
	p.mu.Lock()
	if request := p.requests[rawURL]; request != nil {
		p.mu.Unlock()
		<-request.done
		if request.err == errPosterTooLarge && limit > request.limit {
			// The same URL can also be an original on another card.
			return p.download(rawURL, maxSide)
		}
		if request.err != nil {
			return nil, request.err
		}
		// A thumbnail joining an original must not decode its larger body.
		if len(request.data) > limit {
			return nil, errPosterTooLarge
		}
		return decodePoster(request.data, maxSide)
	}
	request := &posterRequest{limit: limit, done: make(chan struct{}), err: errors.New("poster download interrupted")}
	if p.requests == nil {
		p.requests = make(map[string]*posterRequest)
	}
	p.requests[rawURL] = request
	p.mu.Unlock()

	defer func() {
		p.mu.Lock()
		delete(p.requests, rawURL)
		close(request.done)
		p.mu.Unlock()
	}()
	data, src, err := p.loadPoster(rawURL, maxSide, limit)
	request.data, request.err = data, err
	return src, err
}

var doubanPublicPoster = regexp.MustCompile(
	`^https://img9\.doubanio\.com/view/photo/[sm]_ratio_poster/public/p[0-9]+\.jpg$`,
)

func (p *posterCache) loadPoster(rawURL string, maxSide, limit int) ([]byte, ui.ImageSource, error) {
	path := p.posterDiskPath(rawURL)
	if data := readPosterFile(path, limit); data != nil {
		if src, err := decodePoster(data, maxSide); err == nil {
			return data, src, nil
		}
	}
	data, expires, err := p.fetchPosterBytes(rawURL, limit)
	if err != nil {
		return nil, nil, err
	}
	src, err := decodePoster(data, maxSide)
	// img9 sometimes serves an HTML page with HTTP 200. Keep the original cache key.
	if err != nil && doubanPublicPoster.MatchString(rawURL) &&
		strings.HasPrefix(http.DetectContentType(data), "text/html") {
		alternate := strings.Replace(rawURL, "img9.", "img3.", 1)
		data, expires, err = p.fetchPosterBytes(alternate, limit)
		if err != nil {
			return nil, nil, err
		}
		src, err = decodePoster(data, maxSide)
	}
	if err == nil && path != "" && !expires.IsZero() {
		p.savePosterFile(path, data, expires)
	}
	return data, src, err
}

// At most 12 small responses and 4 originals (including fallbacks):
// 6 MiB + 48 MiB of encoded payloads, separate from bitmap storage.
const (
	thumbnailBodyLimit = 512 << 10
	posterBodyLimit    = 12 << 20
)

var errPosterTooLarge = errors.New("poster response exceeds size limit")

// No cookie jar or shared credentials. Rebuild headers on every hop so
// even an automatically generated Referer cannot carry a signed query.
var jarPosterClient = func() *http.Client {
	c := httpx.NewPublicClient(30 * time.Second)
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || !httpx.PublicHTTPS(req.URL.String()) {
			return httpx.ErrPublicHTTPS
		}
		req.Header = http.Header{}
		req.Header.Set("User-Agent", posterUA)
		req.Header.Set("Referer", req.URL.Scheme+"://"+req.URL.Host+"/")
		return nil
	}
	return c
}()

func (p *posterCache) fetchPosterBytes(rawURL string, limit int) ([]byte, time.Time, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client := p.client
	if target, marked := strings.CutPrefix(rawURL, "jar+"); marked {
		if !httpx.PublicHTTPS(target) || strings.ContainsAny(target, "|#") {
			return nil, time.Time{}, httpx.ErrPublicHTTPS
		}
		rawURL, client = target, jarPosterClient
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, time.Time{}, err
	}
	req.Header.Set("User-Agent", posterUA)
	if u, err := url.Parse(rawURL); err == nil && u.Host != "" {
		req.Header.Set("Referer", u.Scheme+"://"+u.Host+"/")
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, time.Time{}, &posterHTTPError{status: resp.StatusCode}
	}
	if resp.ContentLength > int64(limit) {
		return nil, time.Time{}, errPosterTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, time.Time{}, err
	}
	if len(data) > limit {
		return nil, time.Time{}, errPosterTooLarge
	}
	return data, posterExpiry(resp.Header, time.Now()), nil
}

// Bound pixel buffers across both download pools, including disk cache hits.
var posterDecodes = make(chan struct{}, posterMaxDecodes)

func decodePoster(data []byte, maxSide int) (ui.ImageSource, error) {
	posterDecodes <- struct{}{}
	defer func() { <-posterDecodes }()

	if maxSide <= 0 {
		maxSide = 450
	}
	if bmp, err := ui.DecodeBitmapScaled(data, maxSide); err == nil {
		return bmp, nil
	}
	return ui.DecodeImage(data)
}

type posterHTTPError struct{ status int }

func (e *posterHTTPError) Error() string {
	return "poster HTTP " + strings.TrimSpace(http.StatusText(e.status)) +
		" (" + itoa(e.status) + ")"
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
