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
	"testing"
)

// PlaybackInfo carries a broad mpv DeviceProfile, and a direct-play
// verdict becomes the static stream URL with the server's session id.
func TestPlaybackInfoDirectPlayWithProfile(t *testing.T) {
	const token = "emby-token"
	var profile map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Users/viewer/Items/m1" && r.Method == http.MethodGet {
			io.WriteString(w, `{"Id":"m1","Chapters":[{"Name":"Intro","MarkerType":"IntroStart","StartPositionTicks":10000000},{"Name":"正片","StartPositionTicks":900000000}]}`)
			return
		}
		if r.URL.Path != "/Items/m1/PlaybackInfo" || r.Method != http.MethodPost {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.URL.Query().Get("UserId") != "viewer" || r.Header.Get("X-Emby-Token") != token {
			t.Errorf("playbackinfo auth/query = %s token=%q", r.URL.RawQuery, r.Header.Get("X-Emby-Token"))
		}
		var body struct {
			UserID             string         `json:"UserId"`
			EnableDirectPlay   bool           `json:"EnableDirectPlay"`
			EnableDirectStream bool           `json:"EnableDirectStream"`
			EnableTranscoding  bool           `json:"EnableTranscoding"`
			DeviceProfile      map[string]any `json:"DeviceProfile"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if body.UserID != "viewer" || !body.EnableDirectPlay || !body.EnableDirectStream || !body.EnableTranscoding {
			t.Errorf("playbackinfo body = %+v", body)
		}
		profile = body.DeviceProfile
		io.WriteString(w, `{"MediaSources":[
			{"Id":"src-mkv","Protocol":"File","Container":"mkv","SupportsDirectPlay":true,"SupportsDirectStream":true,"SupportsTranscoding":true,
			 "TranscodingUrl":"/Videos/m1/master.m3u8?api_key=`+token+`","TranscodingSubProtocol":"hls",
			 "MediaStreams":[
			   {"Index":1,"Type":"Audio","Codec":"aac","Language":"jpn","DisplayTitle":"日语 AAC","IsDefault":true},
			   {"Index":2,"Type":"Audio","Codec":"ac3","Language":"chi","DisplayTitle":"国语 AC3"},
			   {"Index":3,"Type":"Subtitle","Codec":"srt","Language":"chi","IsExternal":true}]}
		],"PlaySessionId":"ps-1"}`)
	}))
	defer srv.Close()
	sess := Session{BaseURL: srv.URL, Product: ProductEmby, UserID: "viewer", AccessToken: token, DeviceID: "device-1"}
	play, err := ResolvePlayback(context.Background(), sess, "m1")
	if err != nil {
		t.Fatal(err)
	}
	u, _ := url.Parse(play.URL)
	if !strings.HasSuffix(u.Path, "/Videos/m1/stream.mkv") || u.Query().Get("static") != "true" ||
		u.Query().Get("MediaSourceId") != "src-mkv" || u.Query().Get("PlaySessionId") != "ps-1" || play.Transcoding {
		t.Fatalf("direct play = %+v", play)
	}
	if len(play.Tracks) != 3 || play.Tracks[1].Index != 2 || !play.Tracks[2].External ||
		!strings.Contains(play.Tracks[2].DeliveryURL, "/Subtitles/3/Stream.srt") {
		t.Fatalf("tracks = %+v", play.Tracks)
	}
	if len(play.Chapters) != 2 || play.Chapters[0].MarkerType != "IntroStart" || play.Chapters[1].StartSeconds != 90 {
		t.Fatalf("chapters = %+v", play.Chapters)
	}
	direct, _ := profile["DirectPlayProfiles"].([]any)
	if len(direct) != 1 {
		t.Fatalf("direct profiles = %v", profile["DirectPlayProfiles"])
	}
	first, _ := direct[0].(map[string]any)
	for field, wants := range map[string][]string{
		"Container":  {"mkv", "mp4", "ts", "webm"},
		"VideoCodec": {"h264", "hevc", "av1", "vp9"},
		"AudioCodec": {"aac", "ac3", "eac3", "dts", "truehd"},
	} {
		got, _ := first[field].(string)
		for _, want := range wants {
			if !strings.Contains(got, want) {
				t.Errorf("profile %s = %q, missing %s", field, got, want)
			}
		}
	}
	transcoding, _ := profile["TranscodingProfiles"].([]any)
	if len(transcoding) == 0 {
		t.Fatal("no transcoding profile")
	}
	hls, _ := transcoding[0].(map[string]any)
	if hls["Protocol"] != "hls" || hls["Container"] != "ts" || hls["VideoCodec"] != "h264" {
		t.Fatalf("transcoding profile = %v", hls)
	}
	for _, sub := range profile["SubtitleProfiles"].([]any) {
		if sub.(map[string]any)["Method"] == "Encode" {
			t.Fatal("subtitle profile must never declare Encode (burn-in transcode)")
		}
	}
}

// A transcode verdict uses the server's TranscodingUrl with its
// api_key stripped; stopping hits ActiveEncodings with Jellyfin's
// parameter casing.
func TestPlaybackInfoTranscodingURLAndStop(t *testing.T) {
	const token = "jelly-token"
	var stopped url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/Items/m1/PlaybackInfo":
			io.WriteString(w, `{"mediaSources":[
				{"id":"src1","protocol":"File","container":"mkv","supportsDirectPlay":false,"supportsDirectStream":false,"supportsTranscoding":true,
				 "transcodingUrl":"/videos/m1/master.m3u8?DeviceId=device-1&MediaSourceId=src1&PlaySessionId=ps-9&api_key=`+token+`&VideoCodec=h264&AudioCodec=aac",
				 "transcodingSubProtocol":"hls","transcodingContainer":"ts"}
			],"playSessionId":"ps-9"}`)
		case r.URL.Path == "/Videos/ActiveEncodings" && r.Method == http.MethodDelete:
			stopped = r.URL.Query()
			if !strings.Contains(r.Header.Get("Authorization"), `Token="`+token+`"`) {
				t.Errorf("stop auth = %q", r.Header.Get("Authorization"))
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	sess := Session{BaseURL: srv.URL, Product: ProductJellyfin, UserID: "viewer", AccessToken: token, DeviceID: "device-1"}
	play, err := ResolvePlayback(context.Background(), sess, "m1")
	if err != nil {
		t.Fatal(err)
	}
	if !play.Transcoding || play.Container != "m3u8" || play.PlaySessionID != "ps-9" {
		t.Fatalf("transcode play = %+v", play)
	}
	u, _ := url.Parse(play.URL)
	if u.Host != strings.TrimPrefix(srv.URL, "http://") || u.Path != "/videos/m1/master.m3u8" {
		t.Fatalf("transcoding url = %s", play.URL)
	}
	if strings.Contains(play.URL, token) || strings.Contains(strings.ToLower(play.URL), "api_key") {
		t.Fatalf("credential leaked into transcoding url %s", play.URL)
	}
	if u.Query().Get("PlaySessionId") != "ps-9" || u.Query().Get("MediaSourceId") != "src1" {
		t.Fatalf("transcoding params lost: %s", u.RawQuery)
	}
	if !strings.Contains(play.Headers["Authorization"], `Token="`+token+`"`) {
		t.Fatalf("headers = %#v", play.Headers)
	}
	if err := StopTranscoding(context.Background(), sess, play.PlaySessionID); err != nil {
		t.Fatal(err)
	}
	if stopped.Get("deviceId") != "device-1" || stopped.Get("playSessionId") != "ps-9" {
		t.Fatalf("stop query = %v", stopped)
	}
}

// Source choice: a direct-play version beats a transcode-only one
// regardless of order; a remux verdict without a URL becomes the
// non-static stream route; PlaybackInfo auth failure is not masked.
func TestPlaybackInfoSourceSelection(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Items/multi/PlaybackInfo":
			io.WriteString(w, `{"MediaSources":[
				{"Id":"transcode-only","Protocol":"File","Container":"mkv","SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":true,
				 "TranscodingUrl":"/Videos/multi/master.m3u8?MediaSourceId=transcode-only","TranscodingSubProtocol":"hls"},
				{"Id":"direct","Protocol":"File","Container":"mp4","SupportsDirectPlay":true,"SupportsDirectStream":true,"SupportsTranscoding":true}
			],"PlaySessionId":"ps"}`)
		case "/Items/remux/PlaybackInfo":
			io.WriteString(w, `{"MediaSources":[
				{"Id":"remux-src","Protocol":"File","Container":"mkv","SupportsDirectPlay":false,"SupportsDirectStream":true,"SupportsTranscoding":true}
			],"PlaySessionId":"ps2"}`)
		case "/Items/forbidden/PlaybackInfo":
			io.WriteString(w, `{"MediaSources":[
				{"Id":"no","Protocol":"File","Container":"mkv","SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":false}
			],"PlaySessionId":"ps3"}`)
		case "/Items/unauthorized/PlaybackInfo":
			w.WriteHeader(http.StatusUnauthorized)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	sess := Session{BaseURL: srv.URL, Product: ProductEmby, UserID: "viewer", AccessToken: "token", DeviceID: "device-1"}

	play, err := ResolvePlayback(context.Background(), sess, "multi")
	if err != nil || play.MediaSourceID != "direct" || play.Transcoding {
		t.Fatalf("multi = %+v, %v", play, err)
	}
	play, err = ResolvePlayback(context.Background(), sess, "remux")
	if err != nil || !play.Transcoding {
		t.Fatalf("remux = %+v, %v", play, err)
	}
	u, _ := url.Parse(play.URL)
	if !strings.HasSuffix(u.Path, "/Videos/remux/stream.mkv") || u.Query().Get("static") != "" || u.Query().Get("PlaySessionId") != "ps2" {
		t.Fatalf("remux url = %s", play.URL)
	}
	// Transcoding forbidden and every verdict false: forced direct
	// play of the original file, not a refusal.
	play, err = ResolvePlayback(context.Background(), sess, "forbidden")
	if err != nil || play.Transcoding {
		t.Fatalf("forbidden = %+v, %v", play, err)
	}
	u, _ = url.Parse(play.URL)
	if !strings.HasSuffix(u.Path, "/Videos/forbidden/stream.mkv") || u.Query().Get("static") != "true" {
		t.Fatalf("forced direct url = %s", play.URL)
	}
	if _, err := ResolvePlayback(context.Background(), sess, "unauthorized"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("unauthorized err = %v", err)
	}
}

func TestSetFavoriteEmby(t *testing.T) {
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		if r.Header.Get("X-Emby-Token") != "token" {
			t.Errorf("favorite auth token = %q", r.Header.Get("X-Emby-Token"))
		}
		switch r.Method {
		case http.MethodPost:
			io.WriteString(w, `{"IsFavorite":true,"Played":false}`)
		case http.MethodDelete:
			io.WriteString(w, `{"IsFavorite":false}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	sess := Session{BaseURL: srv.URL, Product: ProductEmby, UserID: "viewer", AccessToken: "token", DeviceID: "device-1"}
	got, err := SetFavorite(context.Background(), sess, "m1", true)
	if err != nil || !got {
		t.Fatalf("mark = %v, %v", got, err)
	}
	got, err = SetFavorite(context.Background(), sess, "m1", false)
	if err != nil || got {
		t.Fatalf("unmark = %v, %v", got, err)
	}
	want := []string{"POST /Users/viewer/FavoriteItems/m1", "DELETE /Users/viewer/FavoriteItems/m1"}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

// Jellyfin 10.9+ uses the token-scoped route; an older server 404s it
// and the legacy user-scoped route takes over. A response without
// IsFavorite is confirmed by re-reading the item, never assumed.
func TestSetFavoriteJellyfinModernLegacyAndConfirm(t *testing.T) {
	var calls []string
	legacy := false
	empty := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls = append(calls, r.Method+" "+r.URL.Path)
		switch {
		case r.URL.Path == "/UserFavoriteItems/m1" && !legacy:
			if r.URL.Query().Get("UserId") != "viewer" {
				t.Errorf("modern favorite query = %s", r.URL.RawQuery)
			}
			if empty {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			io.WriteString(w, `{"isFavorite":true}`)
		case r.URL.Path == "/Users/viewer/FavoriteItems/m1" && legacy:
			io.WriteString(w, `{"isFavorite":false}`)
		case r.URL.Path == "/Items/m1" && r.Method == http.MethodGet:
			io.WriteString(w, `{"id":"m1","name":"示例电影","type":"Movie","userData":{"isFavorite":true}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	sess := Session{BaseURL: srv.URL, Product: ProductJellyfin, UserID: "viewer", AccessToken: "token", DeviceID: "device-1"}
	got, err := SetFavorite(context.Background(), sess, "m1", true)
	if err != nil || !got {
		t.Fatalf("modern mark = %v, %v", got, err)
	}
	legacy = true
	got, err = SetFavorite(context.Background(), sess, "m1", false)
	if err != nil || got {
		t.Fatalf("legacy unmark = %v, %v", got, err)
	}
	legacy, empty = false, true
	got, err = SetFavorite(context.Background(), sess, "m1", true)
	if err != nil || !got {
		t.Fatalf("empty response must confirm via detail: %v, %v", got, err)
	}
	want := []string{
		"POST /UserFavoriteItems/m1",
		"DELETE /UserFavoriteItems/m1",
		"DELETE /Users/viewer/FavoriteItems/m1",
		"POST /UserFavoriteItems/m1",
		"GET /Items/m1",
	}
	if fmt.Sprint(calls) != fmt.Sprint(want) {
		t.Fatalf("calls = %v, want %v", calls, want)
	}
}

func TestSetFavoriteFailureSurfaces(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	sess := Session{BaseURL: srv.URL, Product: ProductEmby, UserID: "viewer", AccessToken: "token"}
	if _, err := SetFavorite(context.Background(), sess, "m1", true); err == nil {
		t.Fatal("server failure must surface, not pretend success")
	}
}

// Favorite lists are the IsFavorite-filtered Items query, user-scoped
// by path on Emby and by UserId on Jellyfin, paged to the total.
func TestFavoritesListBothProducts(t *testing.T) {
	for _, tc := range []struct {
		product  Product
		wantPath string
	}{
		{ProductEmby, "/Users/viewer/Items"},
		{ProductJellyfin, "/Items"},
	} {
		t.Run(string(tc.product), func(t *testing.T) {
			var queries []url.Values
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != tc.wantPath {
					t.Errorf("favorites path = %s, want %s", r.URL.Path, tc.wantPath)
					http.NotFound(w, r)
					return
				}
				queries = append(queries, r.URL.Query())
				// 101 favorites: a full first page, then one more.
				start := 0
				fmt.Sscanf(r.URL.Query().Get("StartIndex"), "%d", &start)
				var b strings.Builder
				b.WriteString(`{"Items":[`)
				for i := start; i < start+100 && i < 101; i++ {
					if i > start {
						b.WriteString(",")
					}
					// The last row's UserData lags the filter on
					// purpose (Emby provider-id copies do this).
					fav := "true"
					if i == 100 {
						fav = "false"
					}
					fmt.Fprintf(&b, `{"Id":"m%d","Name":"示例电影%d","Type":"Movie","ProductionYear":2024,"UserData":{"IsFavorite":%s},"ImageTags":{"Primary":"p1"}}`, i, i, fav)
				}
				b.WriteString(`],"TotalRecordCount":101}`)
				io.WriteString(w, b.String())
			}))
			defer srv.Close()
			sess := Session{BaseURL: srv.URL, Product: tc.product, UserID: "viewer", AccessToken: "token"}
			items, err := Favorites(context.Background(), sess, 500)
			if err != nil {
				t.Fatal(err)
			}
			if len(items) != 101 || items[0].Name != "示例电影0" || !items[100].IsFavorite {
				t.Fatalf("favorites paged to %d (server filter is truth even if UserData lags)", len(items))
			}
			if len(queries) != 2 || queries[1].Get("StartIndex") != "100" {
				t.Fatalf("favorites paging queries = %v", queries)
			}
			q := queries[0]
			if q.Get("Filters") != "IsFavorite" || q.Get("Recursive") != "true" || q.Get("EnableUserData") != "true" {
				t.Fatalf("favorites query = %s", q.Encode())
			}
			if tc.product == ProductJellyfin && q.Get("UserId") != "viewer" {
				t.Fatalf("jellyfin favorites must scope by UserId: %s", q.Encode())
			}
		})
	}
}

// Detail carries UserData.IsFavorite for the toggle's initial state.
func TestItemDetailFavoriteFlag(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("EnableUserData") != "true" {
			t.Errorf("detail must ask for user data: %s", r.URL.RawQuery)
		}
		io.WriteString(w, `{"Id":"m1","Name":"示例电影","Type":"Movie","UserData":{"IsFavorite":true}}`)
	}))
	defer srv.Close()
	detail, err := ItemDetail(context.Background(), Session{
		BaseURL: srv.URL, Product: ProductEmby, UserID: "viewer", AccessToken: "token",
	}, "m1")
	if err != nil || !detail.IsFavorite || !detail.Item.IsFavorite {
		t.Fatalf("detail = %+v, %v", detail, err)
	}
}
