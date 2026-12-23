package proxy

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/httpx"
)

// SessionConfig configures an isolated loopback stream endpoint (/s/<id>/<filename>)
// with its own headers and optional URL refresh callback.
type SessionConfig struct {
	// Lifetime confines spider playback (including HTTP results) to the
	// episode and to targets supplied by its own playlists.
	Lifetime      context.Context
	ParserHeaders bool
	Spider        Spider
	URL           string
	Headers       map[string]string
	Filename      string
	Refresh       func(ctx context.Context) (string, map[string]string, error)
	// Handler, when set, serves the file itself (SMB/WebDAV range
	// forwarding) instead of proxying URL. It receives the player's
	// request with its Range header intact.
	Handler http.HandlerFunc
	// OnClose runs once when the session is removed.
	OnClose func()
}

type sessionHeadersKey struct{}
type downloadCounterKey struct{}

// boundHeaders is a header set tied to the origin it was registered for.
// Credentials stay on that origin. A Referer may contain signed URLs.
type boundHeaders struct {
	parser  bool
	scoped  bool
	headers map[string]string
	origin  string // scheme://host, lowercased; "" means unbound
}

func originOf(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

func requestOrigin(u *url.URL) string {
	if u == nil || u.Host == "" {
		return ""
	}
	return strings.ToLower(u.Scheme) + "://" + strings.ToLower(u.Host)
}

// hasCredentialFor reports whether these bound headers carry a
// credential that will be sent to raw's origin.
func (bh boundHeaders) hasCredentialFor(raw string) bool {
	if bh.origin == "" || originOf(raw) != bh.origin {
		return false
	}
	for name := range bh.headers {
		if isCredentialHeader(name) {
			return true
		}
	}
	return false
}

// stripAPIKey removes api_key/ApiKey query parameters from a URL.
func stripAPIKey(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	changed := false
	for key := range q {
		if strings.EqualFold(key, "api_key") || strings.EqualFold(key, "ApiKey") {
			q.Del(key)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func isCredentialHeader(name string) bool {
	switch {
	case strings.EqualFold(name, "Authorization"),
		strings.EqualFold(name, "X-Emby-Authorization"),
		strings.EqualFold(name, "X-Emby-Token"),
		strings.EqualFold(name, "Cookie"):
		return true
	}
	return false
}

type proxySession struct {
	parser        bool
	stop          func() bool
	spider        Spider
	children      map[string]string
	childBytes    int
	life          context.Context
	cancel        context.CancelFunc
	mu            sync.RWMutex
	targetURL     string
	headers       map[string]string
	boundOrigin   string
	filename      string
	refresh       func(ctx context.Context) (string, map[string]string, error)
	handler       http.HandlerFunc
	onClose       func()
	closeOnce     sync.Once
	lastRefreshed time.Time
	downloaded    atomic.Int64
}

// RegisterSession mounts a dedicated local route that keeps its own headers and
// preserves the filename extension.
func (p *Proxy) RegisterSession(cfg SessionConfig) (id, localURL string) {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	id = hex.EncodeToString(raw[:])

	name := sanitizeFilename(cfg.Filename, cfg.URL)
	s := &proxySession{
		targetURL:   strings.TrimSpace(cfg.URL),
		parser:      cfg.ParserHeaders,
		headers:     clone(cfg.Headers),
		boundOrigin: originOf(cfg.URL),
		filename:    name,
		refresh:     cfg.Refresh,
		handler:     cfg.Handler,
		onClose:     cfg.OnClose,
	}
	if cfg.Lifetime != nil || cfg.Spider != nil {
		s.spider = cfg.Spider
		s.refresh = nil // A refresh must not replace the scoped target or transport.
		s.life, s.cancel = context.WithCancel(context.Background())
		s.children = make(map[string]string)
	}
	p.mu.Lock()
	if p.closed {
		if s.cancel != nil {
			s.cancel()
		}
		p.mu.Unlock()
		return "", ""
	}
	if p.sessions == nil {
		p.sessions = map[string]*proxySession{}
	}
	p.sessions[id] = s
	if cfg.Lifetime != nil {
		s.stop = context.AfterFunc(cfg.Lifetime, func() { p.RemoveSession(id) })
	}
	p.mu.Unlock()
	return id, p.base + "/s/" + id + "/" + url.PathEscape(name)
}

// RemoveSession unmounts a registered session.
func (p *Proxy) RemoveSession(id string) {
	if id == "" {
		return
	}
	p.mu.Lock()
	s := p.sessions[id]
	delete(p.sessions, id)
	p.invalidatePlaylistsLocked("s:" + id + "|")
	p.invalidatePlaylistsLocked("u:" + id + "|")
	p.mu.Unlock()
	s.close()
}

func (s *proxySession) close() {
	if s == nil {
		return
	}
	if s.stop != nil {
		s.stop()
	}
	if s.cancel != nil {
		s.cancel()
	}
	if s.spider != nil {
		s.spider.Close()
	}
	if s.onClose != nil {
		s.closeOnce.Do(s.onClose)
	}
}

func (p *Proxy) session(id string) (*proxySession, bool) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	s, ok := p.sessions[id]
	return s, ok
}

// SessionBytesDownloaded returns the upstream body bytes read for an active stream.
func (p *Proxy) SessionBytesDownloaded(id string) (int64, bool) {
	sess, ok := p.session(id)
	if !ok {
		return 0, false
	}
	return sess.downloaded.Load(), true
}

func (s *proxySession) snapshot() (target string, bh boundHeaders) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.targetURL, boundHeaders{headers: clone(s.headers), origin: s.boundOrigin, scoped: s.life != nil, parser: s.parser}
}

func (s *proxySession) tryRefresh(ctx context.Context) (string, boundHeaders, bool) {
	if s.refresh == nil {
		return "", boundHeaders{}, false
	}
	s.mu.Lock()
	// Coalesce/rate-limit refreshes so concurrent range probes do not hammer upstream.
	if time.Since(s.lastRefreshed) < 5*time.Second {
		t, bh := s.targetURL, boundHeaders{headers: clone(s.headers), origin: s.boundOrigin}
		s.mu.Unlock()
		return t, bh, true
	}
	s.mu.Unlock()

	newURL, newHeaders, err := s.refresh(ctx)
	if err != nil || strings.TrimSpace(newURL) == "" {
		return "", boundHeaders{}, false
	}
	s.mu.Lock()
	s.targetURL = strings.TrimSpace(newURL)
	s.boundOrigin = originOf(newURL)
	if newHeaders != nil {
		s.headers = clone(newHeaders)
	}
	s.lastRefreshed = time.Now()
	t, bh := s.targetURL, boundHeaders{headers: clone(s.headers), origin: s.boundOrigin}
	s.mu.Unlock()
	return t, bh, true
}

func (p *Proxy) serveSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	// Path format: /s/<id>/<filename> or /s/<id>/sub?url=<encoded>
	rest := strings.TrimPrefix(r.URL.Path, "/s/")
	id, tail, ok := strings.Cut(rest, "/")
	if !ok || id == "" {
		http.NotFound(w, r)
		return
	}
	sess, found := p.session(id)
	if !found {
		http.NotFound(w, r)
		return
	}

	if sess.handler != nil {
		if tail != sess.filename {
			http.NotFound(w, r)
			return
		}
		if !isPreviewRequest(r) {
			w = countingWriter{ResponseWriter: w, served: &sess.downloaded}
		}
		sess.handler(w, r)
		return
	}
	target, headers := sess.snapshot()
	isSub := tail == "sub"
	wrapSub := func(raw string) string {
		// Media-server HLS children (variant playlists, segments)
		// often carry api_key=<token>. When this session already
		// sends credential headers to that origin, strip the query
		// credential so the token never reaches the player-visible
		// loopback URL or the upstream request line.
		if headers.hasCredentialFor(raw) {
			raw = stripAPIKey(raw)
		}
		return p.base + "/s/" + id + "/sub?url=" + url.QueryEscape(raw)
	}
	if sess.life != nil {
		ctx, cancel := context.WithCancel(r.Context())
		stop := context.AfterFunc(sess.life, cancel)
		defer stop()
		defer cancel()
		r = r.WithContext(ctx)
		isSub = tail != sess.filename
		if isSub {
			sess.mu.RLock()
			target = sess.children[tail]
			sess.mu.RUnlock()
			if target == "" {
				http.NotFound(w, r)
				return
			}
		}
		callback := strings.HasPrefix(target, SpiderPrefix)
		base := p.base + "/s/" + id + "/"
		wrapSub = func(raw string) string {
			if !httpx.PublicHTTPS(raw) && !(callback && strings.HasPrefix(raw, SpiderPrefix)) {
				return base + "invalid"
			}
			return sess.childRoute(base, raw)
		}
		if callback && sess.spider != nil {
			sess.serveSpider(w, r, target, wrapSub)
			return
		}
		// HTTP children of a spider callback have no trusted header origin.
		if sess.spider != nil {
			headers = boundHeaders{scoped: true}
		}
		if !httpx.PublicHTTPS(target) {
			http.Error(w, "invalid media target", http.StatusBadRequest)
			return
		}
	} else if isSub {
		target = r.URL.Query().Get("url")
	}
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		http.Error(w, "url must be http or https", http.StatusBadRequest)
		return
	}

	isPreview := isPreviewRequest(r)
	reqLimit := time.Duration(0)
	if isPreview {
		reqLimit = previewIdleTimeout
	} else {
		r = r.WithContext(context.WithValue(r.Context(), downloadCounterKey{}, &sess.downloaded))
	}
	cacheKey := "s:" + id + "|" + target
	if p.serveCachedPlaylist(w, r.Method, cacheKey) {
		return
	}

	// Only the root inherits the session filename. Its HLS children can
	// be nested playlists or byte ranges within a shared media file.
	rootPlaylist := !isSub && playlist("", sess.filename)
	resp, err := p.doSessionRequest(r, target, headers, rootPlaylist, reqLimit)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return
		}
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	if !isSub && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
		if newURL, newHdr, refreshed := sess.tryRefresh(r.Context()); refreshed {
			p.mu.Lock()
			p.invalidatePlaylistsLocked("s:" + id + "|")
			p.mu.Unlock()
			httpx.DrainAndClose(resp.Body)
			resp, err = p.doSessionRequest(r, newURL, newHdr, rootPlaylist, reqLimit)
			if err != nil {
				if errors.Is(err, context.Canceled) {
					return
				}
				http.Error(w, err.Error(), http.StatusBadGateway)
				return
			}
			headers = newHdr
			cacheKey = "s:" + id + "|" + newURL
		}
	}
	p.writeMediaResponse(w, r, resp, u, cacheKey, headers, true, wrapSub, reqLimit)
}

func (p *Proxy) doSessionRequest(r *http.Request, target string, bh boundHeaders, rootPlaylist bool, timeoutLimit time.Duration) (*http.Response, error) {
	reqCtx := context.WithValue(r.Context(), sessionHeadersKey{}, bh)
	req, err := http.NewRequestWithContext(reqCtx, r.Method, target, nil)
	if err != nil {
		return nil, err
	}
	applyMap(req, bh)
	if !rootPlaylist && !playlist("", req.URL.Path) {
		forwardRange(req.Header, r.Header)
	}
	return p.doWithTimeout(req, timeoutLimit)
}

func applyMap(req *http.Request, bh boundHeaders) {
	target := requestOrigin(req.URL)
	cross := target != bh.origin
	restricted := bh.scoped || bh.parser
	for k, v := range bh.headers {
		if v == "" || strings.EqualFold(k, "Host") {
			continue
		}
		if restricted && cross && !PortableHeader(k) {
			// net/http may already have copied the original headers on redirect.
			req.Header.Del(k)
			continue
		}
		if isCredentialHeader(k) && cross {
			continue
		}
		req.Header.Set(k, v)
	}
	if restricted {
		if ref := req.Header.Get("Referer"); ref != "" && (cross || originOf(ref) != target) {
			req.Header.Del("Referer")
		}
	} else if cross && bh.origin != "" {
		limitReferer(req.Header)
	}
}

// Plain playback sources may need the referring origin for CDN requests.
func limitReferer(h http.Header) {
	if ref := h.Get("Referer"); ref != "" {
		origin := originOf(ref)
		if strings.HasPrefix(origin, "https://") || strings.HasPrefix(origin, "http://") {
			h.Set("Referer", origin+"/")
		} else {
			h.Del("Referer")
		}
	}
}

func sanitizeFilename(filename, rawURL string) string {
	name := strings.TrimSpace(filename)
	if name == "" {
		if u, err := url.Parse(rawURL); err == nil {
			name = path.Base(u.Path)
		}
	}
	name = path.Base(strings.ReplaceAll(name, "\\", "/"))
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == "/" {
		return "stream.mp4"
	}
	return name
}
