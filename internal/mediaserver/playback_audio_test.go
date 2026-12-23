package mediaserver

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// A chosen audio index reaches PlaybackInfo and the transcode URL.
func TestResolvePlaybackWithAudioIndex(t *testing.T) {
	var audioIndex *int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/Items/m1/PlaybackInfo":
			var body struct {
				AudioStreamIndex *int `json:"AudioStreamIndex"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			audioIndex = body.AudioStreamIndex
			io.WriteString(w, `{"MediaSources":[{"Id":"src","Protocol":"File","Container":"mkv",
				"SupportsDirectPlay":false,"SupportsDirectStream":false,"SupportsTranscoding":true,
				"TranscodingUrl":"/Videos/m1/master.m3u8?MediaSourceId=src","TranscodingSubProtocol":"hls"}],
				"PlaySessionId":"ps"}`)
		case r.Method == http.MethodGet:
			io.WriteString(w, `{"Id":"m1"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	sess := Session{BaseURL: srv.URL, Product: ProductJellyfin, UserID: "viewer", AccessToken: "tok", DeviceID: "dev"}
	play, err := ResolvePlaybackWithAudio(context.Background(), sess, "m1", 2)
	if err != nil {
		t.Fatal(err)
	}
	if audioIndex == nil || *audioIndex != 2 {
		t.Fatalf("PlaybackInfo AudioStreamIndex = %v", audioIndex)
	}
	u, _ := url.Parse(play.URL)
	if u.Query().Get("AudioStreamIndex") != "2" || !play.Transcoding || play.AudioIndex != 2 {
		t.Fatalf("transcode play = %+v", play)
	}
}
