package main

import (
	"context"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/videoplayer"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/playback"
)

func TestPlayerBuffering(t *testing.T) {
	for _, layout := range []struct {
		name          string
		width, height int
		fullscreen    bool
		panel         int
		live          bool
		insets        [4]float32
	}{
		{name: "portrait", width: 320, height: 700, insets: [4]float32{24, 0, 16, 0}},
		{name: "fullscreen live", width: 844, height: 390, fullscreen: true, live: true, insets: [4]float32{0, 24, 16, 36}},
		{name: "compact fullscreen with episodes", width: 568, height: 320, fullscreen: true, panel: panelEpisodes, insets: [4]float32{0, 30, 16, 20}},
	} {
		t.Run(layout.name, func(t *testing.T) {
			const label = "视频缓冲"
			s := fakeShell()
			p := &playerState{fullscreen: layout.fullscreen, panel: layout.panel, live: layout.live}
			s.player = p
			var c *ui.Context
			tt := ui.NewTester(func() { c = ui.Current(); s.view() }, float32(layout.width), float32(layout.height))
			top, right, bottom, left := layout.insets[0], layout.insets[1], layout.insets[2], layout.insets[3]
			tt.SetInsets(top, right, bottom, left)
			p.bufferAfter = c.Now().Add(playerStartBufferDelay)
			s.refresh()
			tt.Frame()
			// Both Frame and Advance end with a 16 ms frame.
			tt.Advance(playerStartBufferDelay - 33*time.Millisecond)
			if tt.HasText(label) {
				t.Fatal("short startup waits should stay clear")
			}
			tt.Advance(time.Millisecond)
			bounds, ok := tt.Find(label)
			if !ok {
				t.Fatal("the startup hint must appear without a native state callback")
			}
			pictureWidth := float32(layout.width)
			pictureTop, pictureHeight := top, pictureWidth*9/16
			if layout.fullscreen {
				pictureHeight = float32(layout.height) - pictureTop
			}
			if layout.panel != panelNone {
				pictureWidth = landscapePictureWidth(pictureWidth, left, right)
				pictureTop += landscapeHeaderBand
				pictureHeight -= landscapeHeaderBand + landscapeFrameBottom(bottom)
			}
			if math.Abs(float64(bounds.X+bounds.W/2-pictureWidth/2)) > 1 || math.Abs(float64(bounds.Y+bounds.H/2-pictureTop-pictureHeight/2)) > 1 {
				t.Fatalf("the ring should be centered in the picture: %+v", bounds)
			}
			if tt.HasText("正在缓冲") {
				t.Fatal("the ring should have no visible loading caption")
			}
			if layout.fullscreen {
				pause, ok := tt.Find("暂停")
				if !ok || pause.W != 36 || pause.Y < bounds.Y+bounds.H {
					t.Fatalf("pause should be reachable in the bottom bar without overlapping the ring: ring %+v, pause %+v", bounds, pause)
				}
			}

			st := videoplayer.State{Ready: true, Playing: true, Position: time.Second}
			p.updatePlaybackProgress(st, c.Now())
			s.refresh()
			tt.Frame()
			if tt.HasText(label) {
				t.Fatal("advancing playback should clear the hint immediately")
			}
			tt.Advance(playerStallBufferDelay - 33*time.Millisecond)
			if tt.HasText(label) {
				t.Fatal("a short interruption during playback should stay clear")
			}
			tt.Advance(time.Millisecond)
			if !tt.HasText(label) {
				t.Fatal("a frozen position should show buffering even if Playing is true")
			}
			st.Playing = false
			p.updatePlaybackProgress(st, c.Now())
			s.refresh()
			tt.Frame()
			if !tt.HasText(label) {
				t.Fatal("the engine can report Playing false while playback is still requested")
			}
			p.bufferAfter = time.Time{}
			tt.Advance(playerStallBufferDelay)
			s.refresh()
			tt.Frame()
			if tt.HasText(label) {
				t.Fatal("a user pause should clear buffering")
			}
			p.bufferAfter = c.Now()
			st.Ended = true
			p.updatePlaybackProgress(st, c.Now())
			s.refresh()
			tt.Frame()
			if tt.HasText(label) || p.playRequested() {
				t.Fatal("normal completion should clear buffering")
			}
			p.bufferAfter = c.Now()
			st.Ended = false
			st.Error = "media error"
			p.updatePlaybackProgress(st, c.Now())
			s.refresh()
			tt.Frame()
			if tt.HasText(label) || p.playRequested() || !tt.HasText("重试") {
				t.Fatal("a playback error should clear buffering and display retry")
			}
		})
	}
}

func TestPlayerBufferingShowsCurrentDownloadSpeed(t *testing.T) {
	body := strings.Repeat("x", 1_200_000)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		_, _ = io.WriteString(w, body)
	}))
	defer upstream.Close()
	service := playback.New(nil, "")
	defer service.Close()
	opened, err := service.Open(context.Background(), catalog.Playback{URL: upstream.URL + "/sample.mp4"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()

	s := fakeShell()
	p := &playerState{opened: opened}
	s.player = p
	var c *ui.Context
	tt := ui.NewTester(func() { c = ui.Current(); s.view() }, 320, 700)
	p.bufferAfter = c.Now()
	s.refresh()
	tt.Frame()
	if !tt.HasText("视频缓冲") || tt.HasText("0 B/s") {
		t.Fatal("only the ring should appear before the first sample")
	}

	resp, err := http.Get(opened.URL)
	if err != nil {
		t.Fatal(err)
	}
	n, err := io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || n != int64(len(body)) {
		t.Fatalf("could not read the fixture stream: status=%d bytes=%d err=%v", resp.StatusCode, n, err)
	}
	tt.Advance(bufferSpeedInterval)
	speed, ok := tt.Find("1.2 MB/s")
	ring, _ := tt.Find("视频缓冲")
	if !ok || math.Abs(float64(speed.X+speed.W/2-ring.X-ring.W/2)) > 1 || speed.Y < ring.Y+ring.H {
		t.Fatalf("the speed should be centered below the ring: ring %+v, speed %+v", ring, speed)
	}
	tt.Advance(bufferSpeedInterval)
	if !tt.HasText("0 B/s") || tt.HasText("1.2 MB/s") {
		t.Fatal("a full interval without new data should display zero speed")
	}
	p.updatePlaybackProgress(videoplayer.State{Playing: true, Position: time.Second}, c.Now())
	s.refresh()
	tt.Frame()
	if tt.HasText("视频缓冲") || tt.HasText("0 B/s") {
		t.Fatal("resumed playback should clear the hint and the speed")
	}
}
