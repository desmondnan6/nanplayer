package mediaserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/proxy"
)

func TestNormalizeBaseURL(t *testing.T) {
	got, err := NormalizeBaseURL("https://emby.example.com:8096/emby/")
	if err != nil || got != "https://emby.example.com:8096/emby" {
		t.Fatalf("normalized = %q, %v", got, err)
	}
	if _, err := NormalizeBaseURL("emby.example.com:8096"); err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		"",
		"ftp://emby.example.com",
		"https://user:secret@emby.example.com",
		"https://emby.example.com/library?token=secret",
		"https://emby.example.com/#frag",
	} {
		if _, err := NormalizeBaseURL(raw); err == nil {
			t.Fatalf("accepted %q", raw)
		}
	}
}

func TestClassifyProduct(t *testing.T) {
	if ClassifyProduct("Jellyfin Server") != ProductJellyfin {
		t.Fatal("jellyfin")
	}
	if ClassifyProduct("Emby Server") != ProductEmby {
		t.Fatal("emby")
	}
	if ClassifyProduct("") != "" {
		t.Fatal("unknown")
	}
}

func TestConnectJellyfinCamelCaseAndStaticPlay(t *testing.T) {
	const token = "jellyfin-test-token"
	const password = "fixture-password"
	var sawPasswordInURL bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, password) || strings.Contains(r.URL.RawQuery, token) {
			sawPasswordInURL = true
		}
		switch {
		case r.URL.Path == "/System/Info/Public":
			io.WriteString(w, `{"serverName":"示例库","version":"10.10.0","productName":"Jellyfin Server","id":"server-1"}`)
		case r.URL.Path == "/Users/AuthenticateByName" && r.Method == http.MethodPost:
			auth := r.Header.Get("Authorization")
			if !strings.HasPrefix(auth, "MediaBrowser ") || !strings.Contains(auth, `Device="Android"`) {
				t.Errorf("jellyfin auth = %q", auth)
			}
			if r.Header.Get("X-Emby-Token") != "" {
				t.Errorf("jellyfin login should not depend on X-Emby-Token: %q", r.Header.Get("X-Emby-Token"))
			}
			body, _ := io.ReadAll(r.Body)
			var req map[string]string
			if json.Unmarshal(body, &req) != nil || req["Username"] != "alice" || req["Pw"] != password {
				t.Errorf("login body = %s", body)
			}
			io.WriteString(w, `{"accessToken":"`+token+`","serverId":"server-1","user":{"name":"alice","id":"user-1"}}`)
		case r.URL.Path == "/UserViews":
			if !strings.Contains(r.Header.Get("Authorization"), `Token="`+token+`"`) {
				t.Errorf("views auth = %q", r.Header.Get("Authorization"))
			}
			if r.Header.Get("X-Emby-Token") != "" {
				t.Errorf("views used legacy token header")
			}
			io.WriteString(w, `{"items":[
				{"name":"电影","id":"lib-movies","collectionType":"movies","type":"CollectionFolder","imageTags":{"primary":"p1"}},
				{"name":"电视直播","id":"lib-live","collectionType":"livetv","type":"CollectionFolder"},
				{"name":"音乐","id":"lib-music","collectionType":"music","type":"CollectionFolder"}
			],"totalRecordCount":3}`)
		case r.URL.Path == "/Items" && r.URL.Query().Get("ParentId") == "lib-movies":
			if r.URL.Query().Get("UserId") != "user-1" || r.URL.Query().Get("SortBy") != SortName || r.URL.Query().Get("static") != "" {
				t.Errorf("items query = %s", r.URL.RawQuery)
			}
			io.WriteString(w, `{"items":[
				{"name":"示例电影","id":"movie-1","type":"Movie","productionYear":2024,"imageTags":{"Primary":"img"}},
				{"name":"主题曲","id":"song-1","type":"Audio"}
			],"totalRecordCount":2}`)
		case r.URL.Path == "/Items/movie-1" && r.URL.Query().Get("UserId") == "user-1":
			w.Header().Set("Content-Type", "application/json")
			io.WriteString(w, `{
				"name":"示例电影","id":"movie-1","type":"Movie",
				"mediaSources":[
					{"id":"transcode","protocol":"File","container":"mkv","supportsDirectPlay":false,"supportsDirectStream":false,"path":"/media/nope.mkv"},
					{"id":"stream-1","protocol":"File","container":"mp4","supportsDirectStream":true},
					{"id":"direct-1","protocol":"File","container":"mkv","supportsDirectPlay":true,"supportsDirectStream":true,"path":"/media/示例电影.mkv"},
					{"id":"direct-2","protocol":"File","container":"mp4","supportsDirectPlay":true}
				]
			}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	sess, err := Connect(ctx, srv.URL, "alice", password, "device-1")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Product != ProductJellyfin || sess.UserID != "user-1" || sess.AccessToken != token || sess.ServerName != "示例库" {
		t.Fatalf("session = %+v", sess)
	}
	libs, err := Libraries(ctx, sess)
	if err != nil {
		t.Fatal(err)
	}
	if len(libs) != 1 || libs[0].ID != "lib-movies" || !libs[0].Folder || strings.Contains(libs[0].ImageURL, token) {
		t.Fatalf("libraries = %+v", libs)
	}
	page, err := Children(ctx, sess, "lib-movies", SortName, 0, 40)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].Name != "示例电影" || !page.Items[0].Playable || page.Items[0].Year != "2024" {
		t.Fatalf("page = %+v", page)
	}
	if page.Items[0].ImageURL == "" || strings.Contains(page.Items[0].ImageURL, "api_key") || strings.Contains(page.Items[0].ImageURL, token) {
		t.Fatalf("image url = %q", page.Items[0].ImageURL)
	}
	play, err := ResolvePlayback(ctx, sess, "movie-1")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(play.URL)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(u.Path, "/Videos/movie-1/stream.mkv") || u.Query().Get("static") != "true" || u.Query().Get("MediaSourceId") != "direct-1" {
		t.Fatalf("play url = %s", play.URL)
	}
	if strings.Contains(play.URL, token) || strings.Contains(strings.ToLower(play.URL), "api_key") || strings.Contains(play.URL, password) {
		t.Fatalf("secret leaked into url %s", play.URL)
	}
	if !strings.Contains(play.Headers["Authorization"], `Token="`+token+`"`) || play.Headers["X-Emby-Token"] != "" {
		t.Fatalf("play headers = %#v", play.Headers)
	}
	if sawPasswordInURL {
		t.Fatal("password or token appeared in a query string")
	}
	if strings.Contains(play.URL, "/media/") {
		t.Fatalf("filesystem path leaked into %s", play.URL)
	}
}

func TestConnectEmbyPascalCase(t *testing.T) {
	const token = "emby-test-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/System/Info/Public":
			io.WriteString(w, `{"ServerName":"Emby 示例","Version":"4.8.8.0","ProductName":"Emby Server","Id":"emb-1"}`)
		case "/Users/AuthenticateByName":
			auth := r.Header.Get("X-Emby-Authorization")
			if !strings.HasPrefix(auth, "Emby ") || !strings.Contains(auth, `Client="Emby for Android"`) || !strings.Contains(auth, `Device="Android"`) {
				t.Errorf("emby auth = %q", auth)
			}
			if r.Header.Get("X-Emby-Token") != "" {
				t.Errorf("login must not send a token yet")
			}
			io.WriteString(w, `{"AccessToken":"`+token+`","ServerId":"emb-1","User":{"Name":"bob","Id":"user-9"}}`)
		case "/Users/user-9/Items/ep-1":
			if r.Header.Get("X-Emby-Token") != token || !strings.HasPrefix(r.Header.Get("X-Emby-Authorization"), "Emby ") {
				t.Errorf("playback info headers token=%q auth=%q", r.Header.Get("X-Emby-Token"), r.Header.Get("X-Emby-Authorization"))
			}
			io.WriteString(w, `{
				"Name":"第1集","Id":"ep-1","Type":"Episode","SeriesName":"示例剧","IndexNumber":1,"ParentIndexNumber":1,
				"MediaSources":[{"Id":"src-ep","Protocol":"File","Container":"mp4","SupportsDirectPlay":true,"Path":"/videos/ep.mp4"}]
			}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	sess, err := Connect(context.Background(), srv.URL, "bob", "fixture-password", "device-emby")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Product != ProductEmby || sess.Username != "bob" || sess.AccessToken != token {
		t.Fatalf("%+v", sess)
	}
	play, err := ResolvePlayback(context.Background(), sess, "ep-1")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(play.URL)
	if !strings.HasSuffix(u.Path, "/Videos/ep-1/stream.mp4") || u.Query().Get("static") != "true" || u.Query().Get("MediaSourceId") != "src-ep" || u.Query().Get("PlaySessionId") == "" {
		t.Fatalf("url %s", play.URL)
	}
	if strings.Contains(play.URL, token) {
		t.Fatalf("token in url %s", play.URL)
	}
	if play.Headers["X-Emby-Token"] != token || !strings.Contains(play.Headers["X-Emby-Authorization"], `UserId="user-9"`) {
		t.Fatalf("headers %#v", play.Headers)
	}
}

// A transcode-only item is no longer refused: with PlaybackInfo
// unavailable, the item's source verdicts lead to a hand-built HLS
// transcode URL. When the server also forbids transcoding (the
// 公益服 shape), resolution falls back to forced direct play of the
// original file instead of refusing.
func TestResolvePlaybackTranscodeOnlyUsesHLS(t *testing.T) {
	const token = "token-transcode"
	transcoding := true
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Items/need-transcode" {
			supports := "false"
			if transcoding {
				supports = "true"
			}
			io.WriteString(w, `{
				"Name":"需要转码","Id":"need-transcode","Type":"Movie",
				"MediaSources":[{"Id":"only","Protocol":"File","Container":"mkv","SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":`+supports+`}]
			}`)
			return
		}
		http.NotFound(w, r) // no PlaybackInfo on this fixture server
	}))
	defer srv.Close()
	sess := Session{BaseURL: srv.URL, Product: ProductJellyfin, UserID: "user-1", AccessToken: token, DeviceID: "device-1"}
	play, err := ResolvePlayback(context.Background(), sess, "need-transcode")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(play.URL)
	if !strings.HasSuffix(u.Path, "/Videos/need-transcode/master.m3u8") || !play.Transcoding || play.Container != "m3u8" {
		t.Fatalf("expected HLS transcode, got %+v", play)
	}
	if u.Query().Get("MediaSourceId") != "only" || u.Query().Get("DeviceId") != "device-1" ||
		u.Query().Get("PlaySessionId") == "" || u.Query().Get("VideoCodec") != "h264" {
		t.Fatalf("transcode params = %s", u.RawQuery)
	}
	if strings.Contains(play.URL, token) || !strings.Contains(play.Headers["Authorization"], `Token="`+token+`"`) {
		t.Fatalf("token must ride headers only: %s %#v", play.URL, play.Headers)
	}
	transcoding = false
	play, err = ResolvePlayback(context.Background(), sess, "need-transcode")
	if err != nil {
		t.Fatalf("forbidden transcode must force direct play: %v", err)
	}
	u, _ = url.Parse(play.URL)
	if !strings.HasSuffix(u.Path, "/Videos/need-transcode/stream.mkv") || u.Query().Get("static") != "true" || play.Transcoding {
		t.Fatalf("forced direct url = %s transcoding=%v", play.URL, play.Transcoding)
	}
}

func TestResolvePlaybackRelaysEmbyHTTPSource(t *testing.T) {
	const token = "fixture-token"
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Emby-Token") != "" || r.Header.Get("X-Emby-Authorization") != "" {
			t.Error("server credentials reached the redirected origin")
		}
		if r.Header.Get("Range") != "bytes=0-4" {
			t.Error("redirected stream lost the byte range")
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-4/12")
		w.WriteHeader(http.StatusPartialContent)
		io.WriteString(w, "video")
	}))
	defer cdn.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/user-1/Items/movie", "/Items/movie":
			io.WriteString(w, `{"Id":"movie","Type":"Movie","MediaSources":[{"Id":"http-source","Protocol":"Http","Container":"strm","Path":"https://storage.example.com/movie.mp4","SupportsDirectPlay":true}]}`)
		case "/Videos/movie/stream":
			query := r.URL.Query()
			if query.Get("static") != "true" || query.Get("MediaSourceId") != "http-source" || query.Get("PlaySessionId") == "" ||
				r.Header.Get("X-Emby-Token") != token || r.Header.Get("Range") != "bytes=0-4" {
				http.Error(w, "invalid original stream request", http.StatusBadRequest)
				return
			}
			http.Redirect(w, r, cdn.URL+"/video.mp4", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()

	for _, tc := range []struct {
		name    string
		product Product
	}{
		{"emby", ProductEmby},
		{"unidentified", ""},
		{"jellyfin", ProductJellyfin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sess := Session{BaseURL: origin.URL, Product: tc.product, UserID: "user-1", AccessToken: token, DeviceID: "dev"}
			play, err := ResolvePlayback(t.Context(), sess, "movie")
			if err != nil {
				t.Fatal(err)
			}
			if tc.product == ProductJellyfin {
				if play.URL != "https://storage.example.com/movie.mp4" || len(play.Headers) != 0 {
					t.Fatalf("Jellyfin HTTP source changed: %q", play.URL)
				}
				return
			}
			if !strings.HasPrefix(play.URL, origin.URL+"/Videos/movie/stream?") || strings.Contains(play.URL, token) {
				t.Fatalf("expected server streaming URL without token, got %q", play.URL)
			}
			p, err := proxy.Start(nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = p.Close() })
			p.SetHeadersFor(play.URL, play.Headers)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, p.Wrap(play.URL), nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Range", "bytes=0-4")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil || resp.StatusCode != http.StatusPartialContent || string(body) != "video" {
				t.Fatalf("original stream: HTTP %d, body %q, err %v", resp.StatusCode, body, err)
			}
		})
	}
}

// The shared-server .strm shape that used to refuse outright:
// PlaybackInfo returns several Http sources with the remote Path
// hidden and every mode refused (transcoding forbidden). Forced
// direct play must take the first source through the server's static
// stream route, which redirects to the remote file; the token rides
// headers to the server origin only and must not follow the redirect
// to the third-party host.
func TestResolvePlaybackHTTPSourcesHiddenPathForceDirect(t *testing.T) {
	const token = "fixture-token"
	cdn := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Emby-Token") != "" || r.Header.Get("X-Emby-Authorization") != "" {
			t.Error("server credentials reached the redirected origin")
		}
		if r.Header.Get("Range") != "bytes=0-4" {
			t.Error("redirected stream lost the byte range")
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Range", "bytes 0-4/12")
		w.WriteHeader(http.StatusPartialContent)
		io.WriteString(w, "video")
	}))
	defer cdn.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Items/movie/PlaybackInfo":
			io.WriteString(w, `{"PlaySessionId":"ps-1","MediaSources":[
				{"Id":"http-1","Protocol":"Http","Container":"strm","SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":false},
				{"Id":"http-2","Protocol":"Http","Container":"strm","SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":false},
				{"Id":"http-3","Protocol":"Http","Container":"strm","SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":false}]}`)
		case "/Videos/movie/stream":
			query := r.URL.Query()
			if query.Get("static") != "true" || query.Get("MediaSourceId") != "http-1" || query.Get("PlaySessionId") != "ps-1" ||
				r.Header.Get("X-Emby-Token") != token || r.Header.Get("Range") != "bytes=0-4" {
				http.Error(w, "invalid original stream request", http.StatusBadRequest)
				return
			}
			http.Redirect(w, r, cdn.URL+"/video.mp4", http.StatusFound)
		case "/Users/user-1/Items/movie":
			io.WriteString(w, `{}`) // chapters lookup
		default:
			http.NotFound(w, r)
		}
	}))
	defer origin.Close()

	sess := Session{BaseURL: origin.URL, Product: ProductEmby, UserID: "user-1", AccessToken: token, DeviceID: "dev"}
	play, err := ResolvePlayback(t.Context(), sess, "movie")
	if err != nil {
		t.Fatalf("hidden-Path Http sources must force direct play: %v", err)
	}
	if play.MediaSourceID != "http-1" || play.Transcoding ||
		!strings.HasPrefix(play.URL, origin.URL+"/Videos/movie/stream?") || strings.Contains(play.URL, token) {
		t.Fatalf("expected first Http source via server stream, got %+v", play)
	}
	if play.Headers["X-Emby-Token"] != token {
		t.Fatalf("headers = %#v", play.Headers)
	}
	p, err := proxy.Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.Close() })
	p.SetHeadersFor(play.URL, play.Headers)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, p.Wrap(play.URL), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=0-4")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusPartialContent || string(body) != "video" {
		t.Fatalf("redirected stream: HTTP %d, body %q, err %v", resp.StatusCode, body, err)
	}
}

// With the Path exposed and every mode refused, Jellyfin plays the
// remote URL directly with no credential headers (external host),
// while Emby still goes through its own stream route.
func TestResolvePlaybackHTTPSourcePathAllRefused(t *testing.T) {
	const token = "fixture-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/user-1/Items/movie", "/Items/movie":
			io.WriteString(w, `{"Id":"movie","Type":"Movie","MediaSources":[{"Id":"http-source","Protocol":"Http","Container":"strm","Path":"https://storage.example.com/movie.mp4","SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":false}]}`)
		default:
			http.NotFound(w, r) // no PlaybackInfo: item-document fallback
		}
	}))
	defer srv.Close()

	jelly := Session{BaseURL: srv.URL, Product: ProductJellyfin, UserID: "user-1", AccessToken: token, DeviceID: "dev"}
	play, err := ResolvePlayback(t.Context(), jelly, "movie")
	if err != nil {
		t.Fatal(err)
	}
	if play.URL != "https://storage.example.com/movie.mp4" || len(play.Headers) != 0 {
		t.Fatalf("Jellyfin must play the Path URL bare, got %q headers %#v", play.URL, play.Headers)
	}

	emby := Session{BaseURL: srv.URL, Product: ProductEmby, UserID: "user-1", AccessToken: token, DeviceID: "dev"}
	play, err = ResolvePlayback(t.Context(), emby, "movie")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(play.URL, srv.URL+"/Videos/movie/stream?") ||
		strings.Contains(play.URL, "storage.example.com") || strings.Contains(play.URL, token) ||
		play.Headers["X-Emby-Token"] != token {
		t.Fatalf("Emby must use its stream route with header auth, got %q headers %#v", play.URL, play.Headers)
	}
}

// A Http source addressed only by DirectStreamUrl plays that URL
// (api_key stripped); an unusable DirectStreamUrl falls back to the
// server stream route instead of an empty target.
func TestResolvePlaybackHTTPSourceDirectStreamURL(t *testing.T) {
	const token = "fixture-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Items/good/PlaybackInfo":
			io.WriteString(w, `{"PlaySessionId":"ps-1","MediaSources":[{"Id":"ds","Protocol":"Http","SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":false,"DirectStreamUrl":"/Videos/good/stream.mkv?MediaSourceId=ds&static=true&api_key=`+token+`"}]}`)
		case "/Items/bad/PlaybackInfo":
			io.WriteString(w, `{"PlaySessionId":"ps-1","MediaSources":[{"Id":"ds","Protocol":"Http","SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":false,"DirectStreamUrl":"ftp://storage.example.com/movie.mkv"}]}`)
		default:
			io.WriteString(w, `{}`) // chapters lookup
		}
	}))
	defer srv.Close()
	sess := Session{BaseURL: srv.URL, Product: ProductEmby, UserID: "user-1", AccessToken: token, DeviceID: "dev"}

	play, err := ResolvePlayback(t.Context(), sess, "good")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(play.URL)
	if u.Path != "/Videos/good/stream.mkv" || u.Query().Get("MediaSourceId") != "ds" ||
		strings.Contains(strings.ToLower(play.URL), "api_key") || strings.Contains(play.URL, token) ||
		play.Headers["X-Emby-Token"] != token {
		t.Fatalf("DirectStreamUrl playback = %q headers %#v", play.URL, play.Headers)
	}
	play, err = ResolvePlayback(t.Context(), sess, "bad")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(play.URL, srv.URL+"/Videos/bad/stream?") {
		t.Fatalf("unusable DirectStreamUrl must fall back to server stream, got %q", play.URL)
	}
}

func TestNoPlayableSourceErrorDedupsAndTruncates(t *testing.T) {
	err := noPlayableSourceError([]rawSource{
		{Protocol: "Http"}, {Protocol: "Http"}, {Protocol: "http"}, {Protocol: "Http"},
	})
	if strings.Count(err.Error(), "Http") != 1 || !strings.Contains(err.Error(), "媒体源协议 Http 无法直放") {
		t.Fatalf("repeated protocol not deduplicated: %v", err)
	}
	err = noPlayableSourceError([]rawSource{
		{Protocol: "Rtsp"}, {Protocol: "Udp"}, {Protocol: "Mms"},
		{Protocol: "Ftp"}, {Protocol: "Sftp"}, {Protocol: ""},
	})
	if !strings.Contains(err.Error(), "Rtsp/Udp/Mms/Ftp 等 6 种") || strings.Contains(err.Error(), "Sftp") {
		t.Fatalf("protocol list not truncated: %v", err)
	}
	if !errors.Is(err, ErrNoPlayableSource) {
		t.Fatalf("error must wrap ErrNoPlayableSource: %v", err)
	}
}

func TestResolvePlaybackFallsBackWhenMediaSourcesMissing(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"Name":"示例电影","Id":"movie-2","Type":"Movie"}`)
	}))
	defer srv.Close()
	sess := Session{BaseURL: srv.URL, Product: ProductEmby, UserID: "user-1", AccessToken: "token-fallback", DeviceID: "dev"}
	play, err := ResolvePlayback(context.Background(), sess, "movie-2")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(play.URL)
	if u.Query().Get("static") != "true" || u.Query().Get("MediaSourceId") != "movie-2" || strings.Contains(play.URL, "token-fallback") {
		t.Fatalf("url %s", play.URL)
	}
}

func TestAuthHeadersStayOffOtherHosts(t *testing.T) {
	var leaked bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" || r.Header.Get("X-Emby-Token") != "" || r.Header.Get("X-Emby-Authorization") != "" {
			leaked = true
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer other.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/System/Info/Public" {
			http.Redirect(w, r, other.URL+"/System/Info/Public", http.StatusFound)
			return
		}
		http.NotFound(w, r)
	}))
	defer origin.Close()

	c, err := New(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.PublicInfo(context.Background()); err != nil {
		t.Fatal(err)
	}
	if leaked {
		t.Fatal("auth headers followed a redirect to another host")
	}
}

func TestLoginBodyStaysOffOtherHosts(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer other.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()

	c, err := New(origin.URL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Login(context.Background(), ProductJellyfin, "device-1", "user", "secret"); err == nil || err.Error() != "服务器把请求重定向到了其他地址" {
		t.Errorf("login redirect error = %v", err)
	}
	if hits.Load() != 0 {
		t.Fatal("login body reached another host")
	}
}

func TestPublicInfoPreservesCancellation(t *testing.T) {
	c, err := New("https://jellyfin.example.com")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.PublicInfo(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("public info error = %v, want %v", err, context.Canceled)
	}
}

func TestUpgradedBase(t *testing.T) {
	cases := []struct {
		base, final, want string
		ok                bool
	}{
		{"http://media.example.com:8096", "https://media.example.com:8920/System/Info/Public", "https://media.example.com:8920", true},
		{"http://media.example.com/emby", "https://media.example.com/emby/System/Info/Public", "https://media.example.com/emby", true},
		{"http://media.example.com:8096", "http://media.example.com:8096/System/Info/Public", "", false},
		{"http://media.example.com:8096", "https://other.example.com/System/Info/Public", "", false},
		{"https://media.example.com:8920", "https://media.example.com:8920/System/Info/Public", "", false},
		{"http://media.example.com:8096", "https://media.example.com:8920/somewhere/else", "", false},
	}
	for _, tc := range cases {
		got, ok := upgradedBase(tc.base, tc.final)
		if ok != tc.ok || got != tc.want {
			t.Fatalf("upgradedBase(%q, %q) = %q, %v; want %q, %v", tc.base, tc.final, got, ok, tc.want, tc.ok)
		}
	}
}

func TestConnectImplicitSchemeKeepsPasswordOffOtherHosts(t *testing.T) {
	var otherPosts atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			otherPosts.Add(1)
		}
		io.WriteString(w, `{"ProductName":"Jellyfin Server","ServerName":"示例","Id":"srv-1"}`)
	}))
	defer other.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer origin.Close()

	// No scheme typed: the probe follows to the other host, but the base
	// must not move there, and the password must never be posted to it.
	bare := strings.TrimPrefix(origin.URL, "http://")
	if _, err := Connect(context.Background(), bare, "user", "secret", "device-1"); err == nil {
		t.Fatal("connect succeeded through a cross-host redirect chain")
	}
	if otherPosts.Load() != 0 {
		t.Fatal("login password was posted to another host")
	}
}

func TestBadLogin(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/System/Info/Public" {
			io.WriteString(w, `{"ProductName":"Jellyfin Server","ServerName":"示例"}`)
			return
		}
		http.Error(w, "nope", http.StatusUnauthorized)
	}))
	defer srv.Close()
	_, err := Connect(context.Background(), srv.URL, "alice", "wrong-password", "dev")
	if err == nil || !strings.Contains(err.Error(), "用户名或密码") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "wrong-password") {
		t.Fatal("password leaked into the error")
	}
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestArtworkCredentialsStayOnServerOrigin(t *testing.T) {
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, name := range []string{"Authorization", "X-Emby-Authorization", "X-Emby-Token"} {
			if r.Header.Get(name) != "" {
				t.Errorf("redirect received %s", name)
			}
		}
		fmt.Fprint(w, "poster")
	}))
	defer other.Close()
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "test-token" {
			t.Error("server did not receive artwork credentials")
		}
		http.Redirect(w, r, other.URL+"/poster", http.StatusFound)
	}))
	defer origin.Close()
	session := Session{BaseURL: origin.URL, Product: ProductEmby, UserID: "user", AccessToken: "test-token"}
	data, err := Artwork(context.Background(), session, origin.URL+"/poster", 100)
	if err != nil || string(data) != "poster" {
		t.Fatalf("artwork = %q, %v", data, err)
	}
	if _, err := Artwork(context.Background(), session, other.URL+"/poster", 100); err == nil {
		t.Fatal("artwork accepted an unrelated URL")
	}
}

func TestConnectEmbyWithoutProductNameBehindPrefix(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/System/Info/Public":
			_, _ = io.WriteString(w, "<html>proxy home</html>")
		case "/emby/System/Info/Public":
			_, _ = io.WriteString(w, `{"Id":"example-id","ServerName":"示例","Version":"4.8.10.0","LocalAddresses":[],"RemoteAddresses":[]}`)
		case "/emby/Users/AuthenticateByName":
			if !strings.HasPrefix(r.Header.Get("X-Emby-Authorization"), "Emby ") {
				t.Error("missing Emby authorization header")
			}
			_, _ = io.WriteString(w, `{"AccessToken":"example-token","User":{"Id":"example-user"}}`)
		default:
			t.Errorf("unexpected server request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer s.Close()
	session, err := Connect(t.Context(), s.URL, "viewer", "fixture-password", "")
	if err != nil {
		t.Fatal(err)
	}
	if session.Product != ProductEmby || session.BaseURL != s.URL+"/emby" || session.ServerID != "example-id" {
		t.Fatal("did not retain inferred Emby product, API prefix, and server ID")
	}
}

func TestConnectPublicAccessDenialIsNotExpiredLogin(t *testing.T) {
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/System/Info/Public" {
			t.Errorf("unexpected server request %s %s", r.Method, r.URL.Path)
		}
		w.WriteHeader(http.StatusForbidden)
	}))
	defer s.Close()
	_, err := Connect(t.Context(), s.URL, "viewer", "fixture-password", "")
	if err == nil || errors.Is(err, ErrUnauthorized) || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("error = %v, want the public HTTP 403", err)
	}
}

func TestLibrariesPreserveServerCategoriesAndOrder(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/UserViews" {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"Items":[
			{"Id":"custom-one","Name":"加长剪辑","Type":"CollectionFolder","CollectionType":"movies"},
			{"Id":"custom-two","Name":"家庭档案","Type":"CustomFolder","IsFolder":true},
			{"Id":"custom-three","Name":"电影收藏","Type":"CollectionFolder","CollectionType":"movies"}
		]}`)
	}))
	defer server.Close()
	libraries, err := Libraries(t.Context(), Session{
		BaseURL: server.URL, Product: ProductJellyfin, UserID: "viewer", AccessToken: "test-token",
	})
	if err != nil || len(libraries) != 3 {
		t.Fatalf("libraries = %+v, %v", libraries, err)
	}
	for i, want := range []string{"加长剪辑", "家庭档案", "电影收藏"} {
		if libraries[i].Name != want {
			t.Fatalf("library %d = %q, want %q", i, libraries[i].Name, want)
		}
	}
}

func TestLibrariesEmbyFallsBackToUserViewsNotAdminRoute(t *testing.T) {
	var sawAdmin bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/viewer/Views":
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, "Access denied")
		case "/UserViews":
			if r.URL.Query().Get("UserId") != "viewer" {
				t.Errorf("UserViews query = %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"Items":[{"Id":"lib1","Name":"电影","Type":"CollectionFolder","CollectionType":"movies"}]}`)
		case "/Library/MediaFolders":
			sawAdmin = true
			w.WriteHeader(http.StatusForbidden)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	libraries, err := Libraries(t.Context(), Session{
		BaseURL: server.URL, Product: ProductEmby, UserID: "viewer", AccessToken: "test-token",
	})
	if err != nil || len(libraries) != 1 || libraries[0].Name != "电影" || sawAdmin {
		t.Fatalf("libraries = %+v, err = %v, sawAdmin = %v", libraries, err, sawAdmin)
	}
}

func TestLibrariesEmbyReportsOriginalViewsError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, "Access token is invalid or expired.")
	}))
	defer server.Close()
	_, err := Libraries(t.Context(), Session{
		BaseURL: server.URL, Product: ProductEmby, UserID: "viewer", AccessToken: "test-token",
	})
	if err == nil || !strings.Contains(err.Error(), "/Users/viewer/Views") ||
		!strings.Contains(err.Error(), "Access token is invalid") ||
		strings.Contains(err.Error(), "MediaFolders") {
		t.Fatalf("error = %v, want original Views 403 with server reason", err)
	}
}

func TestSearchAndLatest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users/viewer/Items":
			if r.URL.Query().Get("SearchTerm") != "示例" || r.URL.Query().Get("Recursive") != "true" {
				t.Errorf("search query = %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `{"Items":[{"Id":"m1","Name":"示例电影","Type":"Movie","ProductionYear":2024}],"TotalRecordCount":1}`)
		case "/Users/viewer/Items/Latest":
			if r.URL.Query().Get("ParentId") != "lib1" {
				t.Errorf("latest query = %s", r.URL.RawQuery)
			}
			fmt.Fprint(w, `[{"Id":"s1","Name":"示例剧","Type":"Series"}]`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	session := Session{BaseURL: server.URL, Product: ProductEmby, UserID: "viewer", AccessToken: "test-token"}
	found, err := Search(t.Context(), session, "示例", 60)
	if err != nil || len(found) != 1 || found[0].Name != "示例电影" || !found[0].Playable {
		t.Fatalf("search = %+v, %v", found, err)
	}
	latest, err := Latest(t.Context(), session, "lib1", 12)
	if err != nil || len(latest) != 1 || latest[0].Name != "示例剧" {
		t.Fatalf("latest = %+v, %v", latest, err)
	}
}

func TestItemDetailEmby(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Users/viewer/Items/m1" {
			t.Errorf("detail path = %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fields := r.URL.Query().Get("Fields")
		for _, want := range []string{"Overview", "People", "CommunityRating", "ProductionYear"} {
			if !strings.Contains(fields, want) {
				t.Errorf("Fields %q missing %s", fields, want)
			}
		}
		fmt.Fprint(w, `{"Id":"m1","Name":"示例电影","Type":"Movie","ProductionYear":2024,
			"Overview":"一段示例剧情。","CommunityRating":8.5,"Genres":["剧情","喜剧"],
			"RunTimeTicks":67200000000,
			"People":[{"Name":"示例导演","Type":"Director"},{"Name":"示例演员","Role":"主角","Type":"Actor"},{"Name":"","Type":"Actor"}],
			"ImageTags":{"Primary":"p1"},"BackdropImageTags":["b1"]}`)
	}))
	defer server.Close()
	detail, err := ItemDetail(t.Context(), Session{
		BaseURL: server.URL, Product: ProductEmby, UserID: "viewer", AccessToken: "test-token",
	}, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Item.Name != "示例电影" || detail.Item.Year != "2024" || !detail.Item.Playable {
		t.Fatalf("item = %+v", detail.Item)
	}
	if detail.Overview != "一段示例剧情。" || detail.Rating != 8.5 || detail.RuntimeMinutes != 112 {
		t.Fatalf("detail = %+v", detail)
	}
	if len(detail.Genres) != 2 || len(detail.People) != 2 || detail.People[1].Role != "主角" {
		t.Fatalf("genres/people = %v %+v", detail.Genres, detail.People)
	}
	if detail.PosterURL != server.URL+"/Items/m1/Images/Primary?maxHeight=1600&quality=90" {
		t.Fatalf("poster = %s", detail.PosterURL)
	}
	if detail.BackdropURL != server.URL+"/Items/m1/Images/Backdrop/0?maxWidth=1920&quality=90" {
		t.Fatalf("backdrop = %s", detail.BackdropURL)
	}
}

func TestItemDetailJellyfinEpisodeParentBackdrop(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Items/ep1" || r.URL.Query().Get("UserId") != "viewer" {
			t.Errorf("detail path = %s?%s", r.URL.Path, r.URL.RawQuery)
			http.NotFound(w, r)
			return
		}
		// camelCase, and the episode has no backdrop of its own.
		fmt.Fprint(w, `{"id":"ep1","name":"第一集","type":"Episode","seriesName":"示例剧","seriesId":"s1",
			"indexNumber":1,"parentIndexNumber":2,"overview":"本集剧情。",
			"parentBackdropItemId":"s1","parentBackdropImageTags":["sb1"],
			"imageTags":{"primary":"ep-p1"}}`)
	}))
	defer server.Close()
	detail, err := ItemDetail(t.Context(), Session{
		BaseURL: server.URL, Product: ProductJellyfin, UserID: "viewer", AccessToken: "test-token",
	}, "ep1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Item.SeriesName != "示例剧" || detail.Overview != "本集剧情。" {
		t.Fatalf("detail = %+v", detail)
	}
	if detail.BackdropURL != server.URL+"/Items/s1/Images/Backdrop/0?maxWidth=1920&quality=90" {
		t.Fatalf("backdrop = %s", detail.BackdropURL)
	}
	if detail.Rating != 0 || detail.RuntimeMinutes != 0 {
		t.Fatalf("missing rating/runtime should stay zero: %+v", detail)
	}
}

// Popular is the home carousel source: most-played movies/series
// only, PlayCount descending, never episodes.
func TestPopularHotMoviesAndSeries(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Users/viewer/Items" {
			t.Errorf("popular path = %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if q.Get("SortBy") != "PlayCount,DatePlayed" || q.Get("SortOrder") != "Descending" ||
			q.Get("IncludeItemTypes") != "Movie,Series" || q.Get("Recursive") != "true" {
			t.Errorf("popular query = %s", r.URL.RawQuery)
		}
		fmt.Fprint(w, `{"Items":[
			{"Id":"m1","Name":"热播电影","Type":"Movie","ProductionYear":2024,"UserData":{"PlayCount":9},"ImageTags":{"Primary":"p1"}},
			{"Id":"s1","Name":"热播剧","Type":"Series","ProductionYear":2023,"UserData":{"PlayCount":7},"ImageTags":{"Primary":"p2"}}
		],"TotalRecordCount":2}`)
	}))
	defer server.Close()
	items, err := Popular(t.Context(), Session{
		BaseURL: server.URL, Product: ProductEmby, UserID: "viewer", AccessToken: "test-token",
	}, 24)
	if err != nil || len(items) != 2 || items[0].ID != "m1" || items[0].PlayCount != 9 ||
		items[1].Type != "Series" || items[1].PlayCount != 7 {
		t.Fatalf("popular = %+v, %v", items, err)
	}
}
