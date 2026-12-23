package playback

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/proxy"
	"github.com/arixbit/xiaomu-mobile/internal/resolve"
)

type spiderMedia struct {
	closed chan struct{}
	call   func(context.Context, map[string]string, map[string]string) (proxy.SpiderResponse, error)
}

func (s *spiderMedia) Close() { close(s.closed) }
func (s *spiderMedia) Proxy(ctx context.Context, p, h map[string]string) (proxy.SpiderResponse, error) {
	return s.call(ctx, p, h)
}

func TestJarPlaybackRoutes(t *testing.T) {
	const upstream = "https://example.com"
	spider := &spiderMedia{closed: make(chan struct{})}
	spider.call = func(_ context.Context, p, h map[string]string) (proxy.SpiderResponse, error) {
		if h["Cookie"] != "" || h["Authorization"] != "" {
			t.Error("forwarded private header")
		}
		switch p["do"] {
		case "play":
			if p["url"] != upstream+"/media/list.m3u8" {
				t.Error("wrong params")
			}
			if h["Range"] != "" {
				return proxy.SpiderResponse{Status: 206, Mime: "application/vnd.apple.mpegurl", Body: []byte("#EXTM3U")}, nil
			}
			return proxy.SpiderResponse{Status: 200, Body: []byte("#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"proxy://do=key\"\nproxy://do=chunk&id=a%2Fb\nhttp://127.0.0.1/part.ts\n#EXT-X-ENDLIST")}, nil
		case "chunk":
			if h["Range"] != "bytes=0-1" || p["id"] != "a/b" {
				t.Error("wrong range or id")
			}
			return proxy.SpiderResponse{Status: 206, Mime: "video/mp2t", Headers: map[string]string{"Content-Range": "bytes 0-1/3", "Set-Cookie": "private"}, Body: []byte("ab")}, nil
		case "key":
			return proxy.SpiderResponse{Status: 403, Body: []byte("denied")}, nil
		}
		t.Error("unexpected callback")
		return proxy.SpiderResponse{}, fmt.Errorf("fixture")
	}
	svc := New(nil, "4k")
	defer svc.Close()
	play, err := catalog.ReadJarPlayback(fmt.Sprintf(`{"url":["1080P","https://example.com/a.mp4","4K","proxy://do=play&url=%s"],"header":{"X-Token":"private"}}`, url.QueryEscape(upstream+"/media/list.m3u8")))
	if err != nil {
		t.Fatal(err)
	}
	play.Spider = spider
	opened, err := svc.Open(t.Context(), play, nil)
	if err != nil {
		t.Fatal(err)
	}
	if opened.Stream != 1 || strings.Contains(opened.URL, "do=") {
		t.Fatal(opened.URL, opened.Stream)
	}
	status, _, body := get(t, opened.URL+"?do=forged&url=https%3A%2F%2Fexample.com%2Fforged", map[string]string{"Range": "bytes=0-", "Cookie": "private"})
	lines := strings.Split(body, "\n")
	if status != 200 || len(lines) != 5 || strings.Contains(body, "proxy://") || strings.Contains(body, upstream) {
		t.Fatal(status, body)
	}
	key := strings.Split(lines[1], "\"")[1]
	if status, _, _ := get(t, key, nil); status != 403 {
		t.Fatal(status)
	}
	status, h, b := get(t, lines[2], map[string]string{"Authorization": "private", "Range": "bytes=0-1"})
	if status != 206 || h.Get("Content-Range") != "bytes 0-1/3" || h.Get("Set-Cookie") != "" || b != "ab" {
		t.Fatal(status, h, b)
	}
	if status, _, b := get(t, lines[3], nil); status != 404 {
		t.Fatal(status, b)
	}
	if n, ok := opened.BytesDownloaded(); !ok || n < 9 {
		t.Fatal(n, ok)
	}
	for _, path := range []string{"/u?url=", "/s/" + opened.id + "/sub?url=", "/u?sid=" + opened.id + "&url="} {
		if status, _, _ := get(t, svc.px.Base()+path+url.QueryEscape(upstream+"/forged"), nil); status != 404 {
			t.Fatal(status)
		}
	}
	opened.Close()
	opened.Close()
	select {
	case <-spider.closed:
	default:
		t.Fatal("not closed")
	}
	if status, _, _ := get(t, lines[2], nil); status != 404 {
		t.Fatal(status)
	}
}

func TestJarPlaybackCleanup(t *testing.T) {
	for _, action := range []string{"cancel", "exit", "invalid"} {
		t.Run(action, func(t *testing.T) {
			svc := New(nil, "")
			defer svc.Close()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			started, finished := make(chan struct{}), make(chan struct{})
			spider := &spiderMedia{closed: make(chan struct{}), call: func(ctx context.Context, _, _ map[string]string) (proxy.SpiderResponse, error) {
				close(started)
				<-ctx.Done()
				close(finished)
				return proxy.SpiderResponse{}, ctx.Err()
			}}
			play := catalog.Playback{URL: "proxy://do=test", Spider: spider}
			if action == "invalid" {
				play.URL = "proxy://invalid"
			}
			opened, err := svc.Open(ctx, play, nil)
			if action == "invalid" {
				if err == nil {
					t.Fatal("accepted bad url")
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				go func() {
					if resp, err := http.Get(opened.URL); err == nil {
						resp.Body.Close()
					}
				}()
				select {
				case <-started:
				case <-time.After(time.Second):
					t.Fatal("no callback")
				}
				if action == "exit" {
					svc.Close()
				} else {
					cancel()
				}
				select {
				case <-finished:
				case <-time.After(time.Second):
					t.Fatal("callback not canceled")
				}
				opened.Close()
			}
			select {
			case <-spider.closed:
			case <-time.After(time.Second):
				t.Fatal("not closed")
			}
		})
	}
}

func TestJarRejectsUnrestrictedFallbacks(t *testing.T) {
	svc := New(nil, "")
	defer svc.Close()
	svc.SetSniffer(func(context.Context, catalog.Playback) (catalog.Playback, error) {
		t.Fatal("called native sniffer")
		return catalog.Playback{}, nil
	})
	local := newMediaServer(t, func(w http.ResponseWriter, r *http.Request) { t.Error("JAR reached local server") })
	for _, play := range []catalog.Playback{
		{Jar: true, URL: local.URL + "/movie.mp4"},
		{Jar: true, URL: "id", PlayURL: local.URL + "/watch?id="},
		{Jar: true, PanShare: "pan://fake?sid=1&fid=2"},
		{Jar: true, Streams: []catalog.Stream{{URL: "https://[::1]/movie.mp4"}}},
	} {
		if _, err := svc.Open(t.Context(), play, nil); err == nil {
			t.Error("unsafe playback accepted")
		}
	}
	// Exercise the resolver fallback directly with no external network.
	if _, err := resolveJar(t.Context(), resolve.Resolver{Sniff: svc.sniff, Parsers: []config.Parser{{Type: 0, URL: local.URL + "/parser?url="}}}, catalog.Playback{Jar: true, URL: local.URL + "/page", JX: true}); err == nil {
		t.Error("resolver visited local page")
	}
	for _, tc := range []struct{ input, want string }{{local.URL + "/d", ""}, {"https://example.com/d", "jar+https://example.com/d"}} {
		opened, err := svc.Open(t.Context(), catalog.Playback{Jar: true, URL: "https://example.com/movie.mp4", Danmaku: tc.input}, nil)
		if err != nil {
			t.Fatal(err)
		}
		opened.Close()
		if opened.Danmaku != tc.want {
			t.Fatal(opened.Danmaku)
		}
	}
}

func TestParserCredentialsStayOffCrossOriginSegments(t *testing.T) {
	for _, mode := range []string{"page", "json-direct", "json-inspect"} {
		t.Run(mode, func(t *testing.T) {
			cdn := newMediaServer(t, func(w http.ResponseWriter, r *http.Request) {
				for _, key := range []string{"X-Private", "Cookie", "Authorization", "Referer"} {
					if r.Header.Get(key) != "" {
						t.Errorf("%s received %s", r.URL.Path, key)
					}
				}
				fmt.Fprint(w, "segment")
			})
			parser := newMediaServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/watch":
					http.NotFound(w, r)
					return
				case "/parse":
					if mode != "page" {
						path := "/media.m3u8"
						if mode == "json-inspect" {
							path = "/media"
						}
						fmt.Fprintf(w, `{"url":"http://%s%s","header":{"X-Private":"fixture","Cookie":"a=b","Authorization":"fixture","Referer":"http://%s/watch?sig=fixture"}}`, r.Host, path, r.Host)
						return
					}
				case "/jump":
					http.Redirect(w, r, cdn.URL+"/redirect.ts", http.StatusFound)
					return
				}
				if r.Header.Get("X-Private") != "fixture" {
					t.Error("missing same-origin credentials")
				}
				w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
				fmt.Fprintf(w, "#EXTM3U\n#EXT-X-KEY:METHOD=AES-128,URI=\"%s/key\"\n%s/seg.ts\n/jump?sig=fixture\n", cdn.URL, cdn.URL)
			})
			p := config.Parser{URL: parser.URL + "/parse?url=", Ext: []byte(`{"header":{"X-Private":"fixture"}}`)}
			if mode != "page" {
				p.Type = 1
			}
			svc := New(nil, "")
			defer svc.Close()
			opened, err := svc.Open(t.Context(), catalog.Playback{URL: parser.URL + "/watch", Parse: true}, []config.Parser{p})
			if err != nil {
				t.Fatal(err)
			}
			defer opened.Close()
			_, _, body := get(t, opened.URL, nil)
			lines := strings.Split(strings.TrimSpace(body), "\n")
			if len(lines) != 4 {
				t.Fatal("missing playlist entries")
			}
			key := strings.TrimSuffix(strings.TrimPrefix(lines[1], `#EXT-X-KEY:METHOD=AES-128,URI="`), `"`)
			for _, child := range []string{key, lines[2], lines[3]} {
				if _, _, data := get(t, child, nil); data != "segment" {
					t.Fatal("missing child response")
				}
			}
			if parser.seen("/jump").Get("X-Private") != "fixture" {
				t.Error("lost same-origin segment credentials")
			}
		})
	}
}
