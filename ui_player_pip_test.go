package main

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/plugins/videoplayer"
	"github.com/egoist/mygo/ui"
)

type pipTestVideo struct {
	testVideoEngine
	pauses, plays int
	volume        float64
}

func (v *pipTestVideo) Pause()                  { v.pauses++ }
func (v *pipTestVideo) Play()                   { v.plays++ }
func (v *pipTestVideo) SetVolume(level float64) { v.volume = level }

func playingPiPTest(separateLayer bool) (*shell, *pipTestVideo) {
	video := &pipTestVideo{volume: 1}
	p := &playerState{
		title: "示例剧", player: video, bufferAfter: time.Now(), releaseAwake: func() {},
		vp: videoplayer.State{Playing: true, Ready: true, Position: 19 * time.Second, Duration: time.Minute, Width: 1280, Height: 720},
	}
	s := &shell{player: p}
	s.pip.separateLayer = separateLayer
	s.syncPiP(p)
	return s, video
}

func TestPiPAndroidActivity(t *testing.T) {
	s, v := playingPiPTest(false)
	s.playbackResigned()
	if v.pauses != 0 || s.player.releaseAwake != nil {
		t.Fatal("onPause stopped the video or kept the wake lock")
	}
	s.pictureInPictureEvent([]byte(`{"revision":1,"active":true}`))
	tt := ui.NewTester(s.view, 320, 180)
	tt.SetInsets(18, 6, 16, 6)
	if r, ok := tt.Find("测试视频"); !ok || r != (ui.Rect{W: 320, H: 180}) || tt.HasText("返回") || tt.HasText("示例剧") {
		t.Fatalf("PiP bounds %+v, visible UI %v", r, tt.Texts())
	}
	s.pictureInPictureEvent([]byte(`{"revision":1,"active":false}`))
	s.player.releaseAwake = func() {}
	s.playbackForeground()
	tt.Resize(390, 844)
	if v.pauses != 0 || !s.player.playRequested() || !tt.HasText("示例剧") {
		t.Fatalf("failed to restore player: %v", tt.Texts())
	}
	s.playbackResigned()
	s.pictureInPictureEvent([]byte(`{"revision":1,"active":true}`))
	s.playbackSuspended()
	if v.pauses != 1 || v.volume != 0 || s.player.startPos != 19 || s.pip.active {
		t.Fatal("closing PiP did not pause at 19 seconds")
	}
}

func TestPiPSeparateLayer(t *testing.T) {
	s, v := playingPiPTest(true)
	s.playbackResigned()
	s.pictureInPictureEvent([]byte(`{"revision":1,"active":true}`))
	s.playbackSuspended()
	if v.pauses != 0 || s.playbackInactive || !s.pip.active {
		t.Fatal("background stopped active PiP")
	}
	s.pictureInPictureEvent([]byte(`{"revision":1,"playing":false}`))
	s.pictureInPictureEvent([]byte(`{"revision":1,"playing":true}`))
	if v.pauses != 1 || v.plays != 1 || !s.player.playRequested() {
		t.Fatal("PiP playback controls ignored")
	}
	s.pictureInPictureEvent([]byte(`{"revision":1,"active":false}`))
	if !s.playbackInactive || s.player.playRequested() || v.pauses != 2 {
		t.Fatal("dismissing PiP left audio running")
	}
	s.playbackForeground()
	s.pictureInPictureEvent([]byte(`{"revision":1,"active":true}`))
	if s.pip.active || !s.player.backgroundPaused {
		t.Fatal("stale activation revived a closed session")
	}
}

func TestPiPOnDemandTimeline(t *testing.T) {
	s, fallback := playingPiPTest(true)
	p := s.player
	p.player = &mpvVideo{}
	previous := updatePiPTime
	t.Cleanup(func() { updatePiPTime = previous })
	var updates int
	updatePiPTime = func(revision uint64, position, duration time.Duration) {
		updates++
		if revision != 1 || position != p.vp.Position || duration != p.vp.Duration {
			t.Fatalf("unexpected timeline %d %s/%s", revision, position, duration)
		}
	}
	s.syncPiP(p)
	s.pip.active, s.pip.resigned = true, true
	p.vp.Position = 42 * time.Second
	s.syncPiP(p)
	p.vp.Position, p.vp.Duration = 0, 2*time.Minute
	s.syncPiP(p)
	if updates != 3 {
		t.Fatalf("expected resume, seek and next episode, got %d updates", updates)
	}
	p.live = true
	s.syncPiP(p)
	p.live, p.player = false, fallback
	s.syncPiP(p)
	if updates != 3 {
		t.Fatal("overrode live or system player timeline")
	}
}

func TestPiPRestorePlayer(t *testing.T) {
	for _, started := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s, v := playingPiPTest(true)
			s.playbackResigned()
			s.playbackSuspended()
			if started {
				s.pictureInPictureEvent([]byte(`{"revision":1,"active":true}`))
			}
			s.player.releaseAwake = func() {}
			s.playbackForeground()
			s.pictureInPictureEvent([]byte(`{"revision":1,"active":false}`))
			time.Sleep(time.Second)
			synctest.Wait()
			if s.pip.active || s.playbackInactive || s.player.backgroundPaused || v.pauses != 0 {
				t.Fatalf("returning to the player paused playback, started=%v", started)
			}
		})
	}
}

func TestPiPDeniedAndLateStart(t *testing.T) {
	for _, late := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			s, v := playingPiPTest(true)
			s.playbackResigned()
			s.playbackSuspended()
			if late {
				s.pictureInPictureEvent([]byte(`{"revision":1,"active":true}`))
			}
			time.Sleep(time.Second)
			synctest.Wait()
			if s.pip.active != late || s.playbackInactive == late || (v.pauses == 0) != late {
				t.Fatalf("late=%v active=%v inactive=%v pauses=%d", late, s.pip.active, s.playbackInactive, v.pauses)
			}
		})
	}
}

func TestPiPRequiresPlayingVideo(t *testing.T) {
	for _, change := range []func(*playerState){
		func(p *playerState) { p.vp.Playing = false },
		func(p *playerState) { p.vp.Width = 0 },
		func(p *playerState) { p.bufferAfter = time.Time{} },
		func(p *playerState) { p.vp.Ended = true },
		func(p *playerState) { p.closing = true },
	} {
		s, _ := playingPiPTest(false)
		change(s.player)
		s.syncPiP(s.player)
		if s.pip.width != 0 {
			t.Fatal("inactive video still eligible")
		}
		s.playbackResigned()
		if !s.player.backgroundPaused {
			t.Fatal("inactive video started PiP")
		}
	}
}

func TestPiPFrameSize(t *testing.T) {
	for _, tc := range [][4]int{{3840, 2160, 640, 360}, {1080, 1920, 360, 640}, {321, 181, 320, 180}} {
		if w, h := pipFrameSize(tc[0], tc[1]); w != tc[2] || h != tc[3] {
			t.Errorf("%v got %dx%d", tc, w, h)
		}
	}
}
