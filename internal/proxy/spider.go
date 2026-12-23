package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/arixbit/xiaomu-mobile/internal/httpx"
	"github.com/arixbit/xiaomu-mobile/internal/urljoin"
)

const SpiderPrefix = "proxy://"

// Spider is owned by one playback session. Close must be nonblocking.
type Spider interface {
	Proxy(context.Context, map[string]string, map[string]string) (SpiderResponse, error)
	Close()
}

type SpiderResponse struct {
	Status  int
	Mime    string
	Headers map[string]string
	Body    []byte
}

// SpiderParams parses the part after proxy:// as a query, not a URL host:
// percent escapes (including embedded media URLs) must survive until here.
func SpiderParams(target string) (map[string]string, error) {
	raw, ok := strings.CutPrefix(target, SpiderPrefix)
	values, err := url.ParseQuery(strings.TrimPrefix(raw, "?"))
	if !ok || err != nil || strings.TrimSpace(values.Get("do")) == "" {
		return nil, errors.New("站点代理参数无效")
	}
	if ref := strings.TrimSpace(values.Get("url")); strings.Contains(ref, "://") && !httpx.PublicHTTPS(ref) {
		return nil, httpx.ErrPublicHTTPS
	}
	params := make(map[string]string, len(values))
	for k, v := range values {
		params[k] = v[0]
	}
	return params, nil
}

// Only URLs supplied by the spider or a fetched playlist can become
// children. Never accept caller-supplied targets or expose their parameters.
func (s *proxySession) childRoute(base, target string) string {
	sum := sha256.Sum256([]byte(target))
	key := "media-" + hex.EncodeToString(sum[:16])
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.children[key]; !ok {
		if s.childBytes+len(target)+len(key) > playlistLimit {
			return base + "invalid"
		}
		s.children[key] = strings.Clone(target)
		s.childBytes += len(target) + len(key)
	}
	return base + key
}

func (s *proxySession) serveSpider(w http.ResponseWriter, r *http.Request, target string, wrap func(string) string) {
	params, err := SpiderParams(target)
	if err != nil {
		http.Error(w, "invalid spider target", http.StatusBadRequest)
		return
	}
	limit := upstreamIdleTimeout
	if isPreviewRequest(r) {
		limit = previewIdleTimeout
	}
	ctx, cancel := context.WithTimeout(r.Context(), limit)
	defer cancel()
	headers := map[string]string{}
	if rg := r.Header.Get("Range"); rg != "" {
		headers["Range"] = rg
		if v := r.Header.Get("If-Range"); v != "" {
			headers["If-Range"] = v
		}
	}
	for {
		res, err := s.spider.Proxy(ctx, params, headers)
		if err != nil || ctx.Err() != nil || res.Status < 200 || res.Status > 599 || len(res.Body) > playlistLimit {
			http.Error(w, "spider proxy failed", http.StatusBadGateway)
			return
		}
		h := http.Header{}
		for name, value := range res.Headers {
			h.Set(name, value)
		}
		if encodedMedia(h) {
			http.Error(w, "encoded spider media", http.StatusBadGateway)
			return
		}
		if res.Mime != "" {
			h.Set("Content-Type", res.Mime)
		}
		if r.Method == http.MethodGet && res.Status >= 200 && res.Status < 300 {
			if !isPreviewRequest(r) {
				s.downloaded.Add(int64(len(res.Body)))
			}
			if playlist(h.Get("Content-Type"), "") || bytes.HasPrefix(bytes.TrimSpace(res.Body), []byte("#EXTM3U")) {
				if res.Status == http.StatusPartialContent {
					if len(headers) == 0 {
						http.Error(w, "incomplete spider playlist", http.StatusBadGateway)
						return
					}
					headers = map[string]string{}
					continue
				}
				if !bytes.HasPrefix(bytes.TrimSpace(res.Body), []byte("#EXTM3U")) {
					http.Error(w, "invalid spider playlist", http.StatusBadGateway)
					return
				}
				// Relative references need a real upstream base; proxy:// is not hierarchical.
				base := params["url"]
				if !httpx.PublicHTTPS(base) {
					base = ""
				}
				out := rewriteM3U8(string(res.Body), base, wrap)
				w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
				w.WriteHeader(res.Status)
				_, _ = w.Write([]byte(out))
				return
			}
		}
		if isRedirectStatus(res.Status) {
			next, ok := resolveSpiderRedirect(params["url"], h.Get("Location"))
			if !ok {
				http.Error(w, "invalid spider redirect", http.StatusBadGateway)
				return
			}
			rewritten := wrap(next)
			if strings.HasSuffix(rewritten, "/invalid") {
				http.Error(w, "invalid spider redirect", http.StatusBadGateway)
				return
			}
			w.Header().Set("Location", rewritten)
			if r.Method != http.MethodHead {
				h.Del("Content-Length")
			}
			copyMediaHeaders(w.Header(), h)
			w.WriteHeader(res.Status)
			if r.Method != http.MethodHead {
				_, _ = w.Write(res.Body)
			}
			return
		}
		if r.Method != http.MethodHead {
			h.Del("Content-Length")
		}
		copyMediaHeaders(w.Header(), h)
		w.WriteHeader(res.Status)
		if r.Method != http.MethodHead {
			_, _ = w.Write(res.Body)
		}
		return
	}
}

func isRedirectStatus(code int) bool {
	switch code {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}
	return false
}

func resolveSpiderRedirect(base, location string) (string, bool) {
	loc := strings.TrimSpace(location)
	if loc == "" {
		return "", false
	}
	next := loc
	if !strings.HasPrefix(next, SpiderPrefix) && httpx.PublicHTTPS(base) {
		next = urljoin.Join(base, next)
	}
	if strings.HasPrefix(next, SpiderPrefix) {
		_, err := SpiderParams(next)
		return next, err == nil
	}
	return next, httpx.PublicHTTPS(next)
}

// Content-encoded bytes could hide a playlist from URL rewriting.
func encodedMedia(h http.Header) bool {
	encoding := h.Get("Content-Encoding")
	return encoding != "" && !strings.EqualFold(encoding, "identity")
}

// PortableHeader limits which spider headers follow cross-origin media
// requests and external parser calls. Unknown headers stay origin-bound.
func PortableHeader(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "User-Agent", "Origin", "Accept", "Accept-Language":
		return true
	}
	return false
}
