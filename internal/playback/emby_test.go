package playback

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func TestOpenMediaForwardsRangeAndUsesAccountHistory(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		token := r.Header.Get("X-Emby-Token")
		if token != "token-a" && token != "token-b" {
			t.Error("upstream request has no account token")
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/Users/a/Items/movie", "/Users/b/Items/movie":
			fmt.Fprint(w, `{"Id":"movie","Name":"示例电影","Type":"Movie","MediaSources":[{"Id":"version","Container":"mp4","SupportsDirectPlay":true}]}`)
		case "/Videos/movie/stream.mp4":
			if token != "token-a" || r.Header.Get("Range") != "bytes=2-4" ||
				r.URL.Query().Get("static") != "true" || r.URL.Query().Get("MediaSourceId") != "version" {
				t.Error("stream lost the account, byte range, or direct-play parameters")
			}
			w.Header().Set("Content-Type", "video/mp4")
			w.Header().Set("Content-Range", "bytes 2-4/7")
			w.WriteHeader(http.StatusPartialContent)
			fmt.Fprint(w, "234")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	st, err := store.Open(t.TempDir() + "/data.db")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	svc := New(st, "")
	defer svc.Close()

	ref := HistoryRef{ServerID: "server", MediaProduct: mediaserver.ProductEmby, UserID: "a", VideoID: "movie", Name: "示例电影"}
	svc.RecordStart(ref, 0).Finish(42, 100, false)
	// Closing a newly opened player before it seeks must preserve the last position.
	svc.RecordStart(ref, 42).Finish(0, 0, false)

	session := mediaserver.Session{
		BaseURL: upstream.URL, Product: mediaserver.ProductEmby, ServerID: "server",
		UserID: "a", AccessToken: "token-a", DeviceID: "device",
	}
	opened, start, err := svc.OpenMedia(context.Background(), session, "movie")
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	local, err := url.Parse(opened.URL)
	if err != nil || local.Hostname() != "127.0.0.1" || strings.Contains(opened.URL, "token-a") || local.RawQuery != "" || start != 42 {
		t.Fatalf("expected private loopback URL and saved position 42, got position %v (URL parse error %v)", start, err)
	}
	req, err := http.NewRequest(http.MethodGet, opened.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=2-4")
	resp, err := upstream.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusPartialContent || string(body) != "234" {
		t.Fatalf("proxy response = %d %q, %v", resp.StatusCode, body, err)
	}

	session.UserID, session.AccessToken = "b", "token-b"
	other, start, err := svc.OpenMedia(context.Background(), session, "movie")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if start != 0 {
		t.Fatalf("different account resumed at %v", start)
	}
	history, err := st.MediaHistory("server", "a", "movie")
	if err != nil || history.Position != 42 {
		t.Fatalf("account A history = %+v, %v", history, err)
	}
	if _, err := st.MediaHistory("server", "b", "movie"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("account B history lookup = %v", err)
	}
}

// A transcode-only episode opens as HLS through the loopback proxy
// (auth headers upstream, no token in any player-visible URL), and
// closing it tells the server to stop the encoding job.
func TestOpenMediaTranscodeHLSAndStopOnClose(t *testing.T) {
	const token = "token-transcode"
	var stopped atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.RawQuery, token) {
			t.Errorf("token in upstream query: %s", r.URL.RequestURI())
		}
		if r.Header.Get("X-Emby-Token") != token {
			t.Errorf("missing auth header on %s", r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch {
		case r.URL.Path == "/Items/ep1/PlaybackInfo" && r.Method == http.MethodPost:
			fmt.Fprint(w, `{"MediaSources":[{"Id":"src","Protocol":"File","Container":"mkv",
				"SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":true,
				"TranscodingUrl":"/Videos/ep1/master.m3u8?DeviceId=device&MediaSourceId=src&PlaySessionId=ps-1&api_key=`+token+`",
				"TranscodingSubProtocol":"hls"}],"PlaySessionId":"ps-1"}`)
		case r.URL.Path == "/Videos/ep1/master.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprint(w, "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nmain.m3u8?PlaySessionId=ps-1&api_key="+token+"\n")
		case r.URL.Path == "/Videos/ep1/main.m3u8":
			w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
			fmt.Fprint(w, "#EXTM3U\n#EXTINF:4,\n0.ts?api_key="+token+"\n#EXT-X-ENDLIST\n")
		case r.URL.Path == "/Videos/ep1/0.ts":
			fmt.Fprint(w, "SEGMENT")
		case r.URL.Path == "/Videos/ActiveEncodings" && r.Method == http.MethodDelete:
			if r.URL.Query().Get("DeviceId") != "device" || r.URL.Query().Get("PlaySessionId") != "ps-1" {
				t.Errorf("stop query = %s", r.URL.RawQuery)
			}
			stopped.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	svc := New(nil, "")
	defer svc.Close()
	session := mediaserver.Session{
		BaseURL: upstream.URL, Product: mediaserver.ProductEmby, ServerID: "server",
		UserID: "a", AccessToken: token, DeviceID: "device",
	}
	opened, _, err := svc.OpenMedia(context.Background(), session, "ep1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(opened.URL, "/master.m3u8") || strings.Contains(opened.URL, token) {
		t.Fatalf("opened url = %s", opened.URL)
	}
	get := func(u string) string {
		resp, err := http.Get(u)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK || strings.Contains(string(body), token) {
			t.Fatalf("GET %s = %d %s", u, resp.StatusCode, body)
		}
		return string(body)
	}
	child := func(playlist string) string {
		for _, line := range strings.Split(playlist, "\n") {
			if strings.HasPrefix(line, "http://127.0.0.1") {
				return line
			}
		}
		t.Fatalf("no child in %q", playlist)
		return ""
	}
	if got := get(child(get(child(get(opened.URL))))); got != "SEGMENT" {
		t.Fatalf("segment = %q", got)
	}
	opened.Close()
	opened.Close() // idempotent: one stop only
	deadline := time.Now().Add(3 * time.Second)
	for stopped.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if stopped.Load() != 1 {
		t.Fatalf("stop-transcoding calls = %d, want 1", stopped.Load())
	}
}

// A 403 on the stream (stale/rejected play session) refreshes the
// playback session once via PlaybackInfo and retries with the new
// PlaySessionId instead of handing the player the 403.
func TestOpenMediaRefreshesSessionOn403(t *testing.T) {
	var infos atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Emby-Token") != "token-a" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/Items/movie/PlaybackInfo":
			n := infos.Add(1)
			fmt.Fprintf(w, `{"MediaSources":[{"Id":"version","Container":"mp4","SupportsDirectPlay":true}],"PlaySessionId":"ps-%d"}`, n)
		case "/Videos/movie/stream.mp4":
			if r.URL.Query().Get("DeviceId") != "device" {
				t.Errorf("stream missing DeviceId: %s", r.URL.RawQuery)
			}
			if r.URL.Query().Get("PlaySessionId") != "ps-2" {
				w.WriteHeader(http.StatusForbidden)
				fmt.Fprint(w, "You do not have permission to access the requested resource.")
				return
			}
			w.Header().Set("Content-Type", "video/mp4")
			fmt.Fprint(w, "VIDEO")
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	svc := New(nil, "")
	defer svc.Close()
	session := mediaserver.Session{
		BaseURL: upstream.URL, Product: mediaserver.ProductEmby, ServerID: "server",
		UserID: "a", AccessToken: "token-a", DeviceID: "device",
	}
	opened, _, err := svc.OpenMedia(context.Background(), session, "movie")
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	resp, err := http.Get(opened.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || string(body) != "VIDEO" {
		t.Fatalf("after refresh = %d %q", resp.StatusCode, body)
	}
	if infos.Load() != 2 {
		t.Fatalf("PlaybackInfo calls = %d, want 2 (initial + refresh)", infos.Load())
	}
}
