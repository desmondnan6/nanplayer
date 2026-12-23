package proxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSpiderScopedPlaylist(t *testing.T) {
	p, err := StartSessions()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	const site = "https://example.com"
	const cdn = "https://cdn.example.com"
	calls := 0
	p.publicClient.Transport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("User-Agent") != "fixture" {
			t.Error("lost User-Agent")
		}
		if (r.Header.Get("X-Private") != "") != (r.URL.Host == "example.com") {
			t.Error("wrong header origin")
		}
		h := http.Header{}
		code := 200
		body := "media"
		switch r.URL.String() {
		case site + "/list.m3u8":
			body = "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"https://127.0.0.1/key\"\n" + cdn + "/part.ts\nredirect\nhttp://cdn.example.com/plain.ts\nhttp://10.0.0.1/no.ts\nhttps://10.0.0.1/no.ts\nproxy://do=foreign\n"
		case site + "/redirect":
			code = 302
			h.Set("Location", cdn+"/target")
		case cdn + "/part.ts", cdn + "/target", "http://cdn.example.com/plain.ts":
		default:
			t.Error("unregistered upstream")
		}
		return &http.Response{StatusCode: code, Request: r, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	id, root := p.RegisterSession(SessionConfig{URL: site + "/list.m3u8", Lifetime: t.Context(), Headers: map[string]string{"X-Private": "fixture", "User-Agent": "fixture"}})
	fetch := func(raw string, want int) string {
		t.Helper()
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), "GET", raw, nil))
		if w.Code != want {
			t.Fatalf("unexpected status %d", w.Code)
		}
		return w.Body.String()
	}
	body := fetch(root, 200)
	lines := strings.Split(body, "\n")
	if len(lines) != 9 || strings.Contains(body, "https://") || strings.Contains(body, "proxy://") {
		t.Fatal(body)
	}
	fetch(strings.Split(lines[1], "\"")[1], 404)
	for _, line := range lines[2:5] {
		if fetch(line, 200) != "media" {
			t.Fatal("missing media")
		}
	}
	for _, line := range lines[5:8] {
		fetch(line, 404)
	}
	fetch(p.Base()+"/s/"+id+"/sub?url=https://example.com/forged", 404)
	fetch(p.Base()+"/u?url=https://example.com/forged", 404)
	if calls != 5 {
		t.Fatal("unexpected upstream calls", calls)
	}
}

type fakeSpiderFunc func(context.Context, map[string]string, map[string]string) (SpiderResponse, error)

func (f fakeSpiderFunc) Proxy(ctx context.Context, params, headers map[string]string) (SpiderResponse, error) {
	return f(ctx, params, headers)
}

func (fakeSpiderFunc) Close() {}

func TestSpiderRedirectRewritesAndValidatesLocation(t *testing.T) {
	p, err := StartSessions()
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	const cdnMedia = "https://cdn.example.com/movie.mp4"
	var upstreamHits int
	p.publicClient.Transport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		upstreamHits++
		if r.URL.String() != cdnMedia {
			t.Fatalf("unexpected upstream target %s", r.URL)
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Request:    r,
			Header:     http.Header{"Content-Type": []string{"video/mp4"}},
			Body:       io.NopCloser(strings.NewReader("video-bytes")),
		}, nil
	})

	spider := fakeSpiderFunc(func(_ context.Context, params, _ map[string]string) (SpiderResponse, error) {
		switch params["do"] {
		case "redir-http":
			return SpiderResponse{
				Status:  http.StatusFound,
				Mime:    "text/plain",
				Headers: map[string]string{"Location": cdnMedia},
				Body:    []byte{},
			}, nil
		case "redir-rel":
			return SpiderResponse{
				Status:  http.StatusFound,
				Mime:    "text/plain",
				Headers: map[string]string{"Location": "/movie.mp4"},
				Body:    []byte{},
			}, nil
		case "redir-spider":
			return SpiderResponse{
				Status:  http.StatusFound,
				Mime:    "text/plain",
				Headers: map[string]string{"Location": "proxy://do=final"},
				Body:    []byte{},
			}, nil
		case "final":
			return SpiderResponse{
				Status: http.StatusOK,
				Mime:   "video/mp4",
				Body:   []byte("spider-final"),
			}, nil
		case "redir-private":
			return SpiderResponse{
				Status:  http.StatusFound,
				Mime:    "text/plain",
				Headers: map[string]string{"Location": "http://127.0.0.1/secret.mp4"},
				Body:    []byte{},
			}, nil
		case "redir-missing":
			return SpiderResponse{
				Status: http.StatusFound,
				Mime:   "text/plain",
				Body:   []byte{},
			}, nil
		default:
			return SpiderResponse{Status: http.StatusNotFound, Mime: "text/plain", Body: []byte{}}, nil
		}
	})

	req := func(raw string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		p.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, raw, nil))
		return w
	}

	// 1. Absolute public HTTPS redirect -> rewritten to local /s/<id>/media-... and playable via publicClient.
	_, root := p.RegisterSession(SessionConfig{URL: "proxy://do=redir-http", Lifetime: t.Context(), Spider: spider})
	w := req(root)
	loc := w.Header().Get("Location")
	if w.Code != http.StatusFound || !strings.HasPrefix(loc, p.Base()+"/s/") || strings.Contains(loc, "cdn.example.com") {
		t.Fatalf("unexpected redirect: code=%d location=%q", w.Code, loc)
	}
	w2 := req(loc)
	if w2.Code != http.StatusOK || w2.Body.String() != "video-bytes" {
		t.Fatalf("redirect target failed: code=%d body=%q", w2.Code, w2.Body.String())
	}

	// 2. Relative redirect resolved against public params["url"].
	_, rootRel := p.RegisterSession(SessionConfig{URL: "proxy://do=redir-rel&url=https%3A%2F%2Fcdn.example.com%2Fstart", Lifetime: t.Context(), Spider: spider})
	w = req(rootRel)
	loc = w.Header().Get("Location")
	if w.Code != http.StatusFound || !strings.HasPrefix(loc, p.Base()+"/s/") {
		t.Fatalf("relative redirect failed: code=%d location=%q", w.Code, loc)
	}
	w2 = req(loc)
	if w2.Code != http.StatusOK || w2.Body.String() != "video-bytes" {
		t.Fatalf("relative redirect target failed: code=%d body=%q", w2.Code, w2.Body.String())
	}

	// 3. Chained proxy:// redirect stays scoped to the spider session.
	_, rootSpider := p.RegisterSession(SessionConfig{URL: "proxy://do=redir-spider", Lifetime: t.Context(), Spider: spider})
	w = req(rootSpider)
	loc = w.Header().Get("Location")
	if w.Code != http.StatusFound || !strings.HasPrefix(loc, p.Base()+"/s/") {
		t.Fatalf("spider redirect failed: code=%d location=%q", w.Code, loc)
	}
	w2 = req(loc)
	if w2.Code != http.StatusOK || w2.Body.String() != "spider-final" {
		t.Fatalf("spider redirect target failed: code=%d body=%q", w2.Code, w2.Body.String())
	}

	// 4. Private target or missing Location must be rejected with 502 (never a broken 302 or SSRF).
	for _, target := range []string{"proxy://do=redir-private", "proxy://do=redir-missing"} {
		_, rURL := p.RegisterSession(SessionConfig{URL: target, Lifetime: t.Context(), Spider: spider})
		w = req(rURL)
		if w.Code != http.StatusBadGateway || w.Header().Get("Location") != "" {
			t.Fatalf("%s: code=%d location=%q, want 502 without Location", target, w.Code, w.Header().Get("Location"))
		}
	}
	if upstreamHits != 2 {
		t.Fatalf("upstreamHits = %d, want 2", upstreamHits)
	}
}
