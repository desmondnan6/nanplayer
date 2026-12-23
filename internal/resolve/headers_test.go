package resolve

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
)

func TestExtensionlessLiveReferer(t *testing.T) {
	const ref = "https://example.com/live/watch?channel=fixture"
	for _, tc := range []struct {
		name string
		play catalog.Playback
		want string
	}{
		{"iptv", catalog.Playback{}, ref},
		{"jar", catalog.Playback{Jar: true}, ""},
		{"parser", catalog.Playback{ParserHeaders: true}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			live := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Referer() != tc.want {
					http.Error(w, "unexpected Referer", http.StatusForbidden)
					return
				}
				fmt.Fprint(w, "#EXTM3U\n")
			}))
			defer live.Close()
			play := tc.play
			play.URL = live.URL + "/live?channel=fixture"
			play.Headers = map[string]string{"Referer": ref}
			out, err := (Resolver{}).Resolve(t.Context(), play)
			if err != nil {
				t.Fatal(err)
			}
			if out.Headers["Referer"] != tc.want {
				t.Error("unexpected playback Referer")
			}
		})
	}
}

func TestParserOriginIsolation(t *testing.T) {
	for _, mode := range []string{"redirect", "iframe", "json", "json-page"} {
		t.Run(mode, func(t *testing.T) {
			media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				for _, k := range []string{"X-Private", "Cookie", "Authorization", "X-Site", "Referer"} {
					if r.Header.Get(k) != "" {
						t.Errorf("media received %s", k)
					}
				}
				fmt.Fprint(w, "#EXTM3U\n")
			}))
			defer media.Close()
			parser := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Referer") != "" || r.Header.Get("X-Site") != "" || r.Header.Get("X-Private") != "fixture" || r.Header.Get("Cookie") == "" {
					t.Error("wrong parser headers")
				}
				switch mode {
				case "redirect":
					http.Redirect(w, r, media.URL+"/movie", 302)
				case "iframe":
					fmt.Fprintf(w, "<iframe src='%s/movie'></iframe>", media.URL)
				case "json":
					fmt.Fprintf(w, `{"url":"%s/movie.mp4","header":{"Referer":"http://%s/parse?sig=fixture"}}`, media.URL, r.Host)
				case "json-page":
					fmt.Fprintf(w, `{"url":"%s/movie","header":{"referer":"http://%s/parse?sig=fixture"}}`, media.URL, r.Host)
				}
			}))
			defer parser.Close()
			site := httptest.NewServer(http.NotFoundHandler())
			defer site.Close()
			p := config.Parser{URL: parser.URL + "/parse?url=", Ext: []byte(`{"header":{"X-Private":"fixture","Cookie":"a=b","Authorization":"fixture"}}`)}
			if mode == "json" || mode == "json-page" {
				p.Type = 1
			}
			out, err := (Resolver{Parsers: []config.Parser{p}}).Resolve(context.Background(), catalog.Playback{URL: site.URL + "/watch?sig=fixture", Headers: map[string]string{"X-Site": "site", "Referer": site.URL + "/private?sig=fixture"}})
			if err != nil {
				t.Fatal(err)
			}
			for _, k := range []string{"X-Private", "Cookie", "Authorization", "X-Site", "Referer"} {
				if header(out.Headers, k) != "" {
					t.Errorf("media result retained %s", k)
				}
			}
		})
	}
}

func TestRedirectBackDoesNotExposeIntermediateURL(t *testing.T) {
	mux := http.NewServeMux()
	site := httptest.NewServer(mux)
	defer site.Close()
	hop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Referer() != "" {
			t.Error("redirect exposed the original address")
		}
		http.Redirect(w, r, site.URL+"/media", http.StatusFound)
	}))
	defer hop.Close()
	mux.HandleFunc("/watch", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, hop.URL+"/jump?sig=fixture", http.StatusFound)
	})
	mux.HandleFunc("/media", func(w http.ResponseWriter, r *http.Request) {
		if r.Referer() != "" {
			t.Error("return redirect exposed the intermediate address")
		}
		fmt.Fprint(w, "#EXTM3U\n")
	})
	if _, err := (Resolver{}).Resolve(t.Context(), catalog.Playback{URL: site.URL + "/watch?sig=fixture"}); err != nil {
		t.Fatal(err)
	}
}

func TestPlayURLBindsHeadersAfterConcatenation(t *testing.T) {
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "fixture" || r.Header.Get("X-Site") != "fixture" {
			t.Error("lost site credentials")
		}
		if r.URL.Path == "/watch" {
			fmt.Fprint(w, `<video src="/movie.mp4"></video>`)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		fmt.Fprint(w, "movie")
	}))
	defer site.Close()
	play := catalog.Playback{URL: "id", PlayURL: site.URL + "/watch?id=", Headers: map[string]string{"Authorization": "fixture", "X-Site": "fixture"}}
	out, err := (Resolver{}).Resolve(t.Context(), play)
	if err != nil || out.URL != site.URL+"/movie.mp4" || out.Headers["X-Site"] != "fixture" || out.Headers["Authorization"] != "fixture" {
		t.Fatal(out, err)
	}
}
