package main

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"strings"
	"testing"
	"time"

	mpv "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/videoplayer"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/playback"
)

func TestMPVOpenOptions(t *testing.T) {
	for _, tc := range []struct {
		name                              string
		live, online, metered, accelerate bool
	}{
		{"VOD", false, true, false, true},
		{"live", true, true, false, false},
		{"metered", false, true, true, false},
		{"unknown network", false, false, false, false},
	} {
		for _, autoplay := range []bool{false, true} {
			opts := mpvOpenOptions(autoplay, tc.live, mygo.NetworkStatus{Online: tc.online, Metered: tc.metered})
			if opts.Paused == autoplay || opts.NetworkAcceleration != tc.accelerate {
				t.Errorf("%s autoplay=%v: paused=%v acceleration=%v", tc.name, autoplay, opts.Paused, opts.NetworkAcceleration)
			}
		}
	}
}

func TestMPVPlaybackState(t *testing.T) {
	for _, tc := range []struct {
		state                 mpv.State
		ready, playing, ended bool
	}{
		{mpv.StateIdle, false, false, false},
		{mpv.StateLoading, false, false, false},
		{mpv.StatePlaying, true, true, false},
		{mpv.StatePaused, true, false, false},
		{mpv.StateBuffering, true, false, false},
		{mpv.StateEnded, true, false, true},
	} {
		s := mpv.Snapshot{
			State: tc.state, Position: 17 * time.Second, Duration: time.Minute,
			VideoWidth: 1280, VideoHeight: 720,
		}
		got := mpvState(s)
		if got.Ready != tc.ready || got.Playing != tc.playing || got.Ended != tc.ended ||
			got.Position != s.Position || got.Duration != s.Duration ||
			got.Width != 1280 || got.Height != 720 || got.Error != "" {
			t.Fatalf("%v: %+v", tc.state, got)
		}
	}
	st := mpvState(mpv.Snapshot{State: mpv.StateError, Err: errors.New("https://example.com/private")})
	if st.Ready || st.Playing || st.Ended || st.Error == "" || strings.Contains(st.Error, "example.com") {
		t.Fatalf("unexpected error state: %+v", st)
	}
}

type testMPVSurface struct {
	paused bool
	writes [][2]string
}

func (p *testMPVSurface) Snapshot() mpv.Snapshot { return mpv.Snapshot{Paused: p.paused} }
func (p *testMPVSurface) SetPropertyString(key, value string) error {
	p.writes = append(p.writes, [2]string{key, value})
	return nil
}

func TestAndroidPausedSurfaceResize(t *testing.T) {
	player := &testMPVSurface{}
	visible := ui.NewSignal(true)
	tt := ui.NewTester(func() {
		ui.Show(visible, func() {
			video := ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill))
			watchAndroidSurface(video, player)
		})
	}, 390, 220)
	tt.Resize(844, 390)
	tt.Advance(100 * time.Millisecond)
	if len(player.writes) != 0 {
		t.Fatalf("playing resize changed mpv properties: %v", player.writes)
	}

	player.paused = true
	tt.Resize(390, 390)
	tt.Resize(390, 220)
	tt.Advance(100 * time.Millisecond)
	if len(player.writes) != 1 || player.writes[0] != [2]string{"android-surface-size", "0x0"} {
		t.Fatalf("expected one redraw at the final size: %v", player.writes)
	}

	tt.Resize(844, 390)
	player.paused = false
	tt.Advance(100 * time.Millisecond)
	player.paused = true
	tt.Resize(390, 220)
	visible.Set(false)
	tt.Frame()
	tt.Advance(100 * time.Millisecond)
	if len(player.writes) != 1 {
		t.Fatalf("redraw after resume or unmount: %v", player.writes)
	}
}

func TestMPVResumeFrame(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 640, 480))
	if frame := encodeResumeFrame(img); len(frame) != 0 {
		t.Fatal("blank picture would replace the last resume frame")
	}
	draw.Draw(img, img.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	frame := encodeResumeFrame(img)
	cfg, err := jpeg.DecodeConfig(bytes.NewReader(frame))
	if err != nil || len(frame) > 128<<10 || cfg.Width != 450 || cfg.Height != 337 {
		t.Fatalf("resume picture: %+v (%d bytes), %v", cfg, len(frame), err)
	}
}

type testVideoEngine struct {
	videoEngine
	views  int
	notify func(videoplayer.State)
	seek   time.Duration
	seeks  int
	closed bool
	plays  int
	pauses int
}

func (v *testVideoEngine) view() ui.Element {
	v.views++
	return ui.Box().Label("测试视频")
}

func TestFullscreenStageFollowsWindowRotation(t *testing.T) {
	p := &playerState{player: &testVideoEngine{}, rate: 1}
	p.vp = videoplayer.State{Ready: true, Width: 1280, Height: 720}
	p.dmPrefs.Enabled = true
	s := &shell{player: p}
	tt := ui.NewTester(s.view, 430, 932)
	tt.SetInsets(59, 0, 34, 0)
	check := func(stage ui.Rect) {
		t.Helper()
		if got, ok := tt.Find("弹幕画面"); !ok || got != stage {
			t.Errorf("danmaku bounds %+v, want %+v", got, stage)
		}
		want := fitRect(stage, p.vp.Width, p.vp.Height)
		near := func(a, b float32) bool {
			d := a - b
			return d >= -0.001 && d <= 0.001
		}
		if got, ok := tt.Find("测试视频"); !ok || !near(got.X, want.X) || !near(got.Y, want.Y) ||
			!near(got.W, want.W) || !near(got.H, want.H) {
			t.Errorf("video bounds %+v, want %+v", got, want)
		}
	}
	portrait := ui.Rect{Y: 59, W: 430, H: 430 * 9.0 / 16}
	check(portrait)
	p.fullscreen = true
	s.refresh()
	tt.Frame()
	check(ui.Rect{Y: 59, W: 430, H: 932 - 59})

	tt.Resize(932, 430)
	tt.SetInsets(0, 59, 20, 59)
	check(ui.Rect{W: 932, H: 430})
	tt.FingerDown(ui.Point{X: 466, Y: 5})
	if p.pictureInput.started.IsZero() {
		t.Error("the picture should accept gestures at the top of the window")
	}
	tt.FingerCancel()
	for _, label := range []string{"退出全屏", "锁屏", "选集"} {
		if r, ok := tt.Find(label); !ok || r.X < 59 || r.X+r.W > 932-59 || r.Y+r.H > 430-20 {
			t.Errorf("%s outside safe bounds: %+v", label, r)
		}
	}
	if err := tt.Click("选集"); err != nil {
		t.Fatal(err)
	}
	check(ui.Rect{
		Y: landscapeHeaderBand, W: landscapePictureWidth(932, 59, 59),
		H: 430 - landscapeHeaderBand - landscapeFrameBottom(20),
	})
	if r, ok := tt.Find("关闭面板"); !ok || r.X+r.W > 932-59 || r.Y != landscapeHeaderTop {
		t.Errorf("drawer close button outside safe header: %+v", r)
	}
	if err := tt.Click("关闭面板"); err != nil {
		t.Fatal(err)
	}
	check(ui.Rect{W: 932, H: 430})

	tt.Resize(844, 390)
	tt.SetInsets(0, 24, 16, 36)
	check(ui.Rect{W: 844, H: 390})
	checkHeader := func(label string, wantY float32) {
		t.Helper()
		if r, ok := tt.Find(label); !ok || r.Y != wantY {
			t.Errorf("%s bounds %+v, want Y=%v", label, r, wantY)
		}
	}
	// No drawer: the status line (clock/speed/title/battery) sits
	// above the back row. With the drawer open the single header
	// row returns and close shares landscapeHeaderTop.
	if r, ok := tt.Find("退出全屏"); !ok || r.Y <= landscapeHeaderTop {
		t.Errorf("退出全屏 bounds %+v, want below the status line (Y>%v)", r, landscapeHeaderTop)
	}
	if err := tt.Click("选集"); err != nil {
		t.Fatal(err)
	}
	checkHeader("关闭面板", landscapeHeaderTop)
	if err := tt.Click("关闭面板"); err != nil {
		t.Fatal(err)
	}

	p.fullscreen = false
	s.refresh()
	tt.Resize(430, 932)
	tt.SetInsets(59, 0, 34, 0)
	check(portrait)
}

func TestPlayerProgressAndControlsKeepVideoMounted(t *testing.T) {
	p := &playerState{rate: 1, releaseAwake: func() {}}
	s := &shell{player: p}
	engine := &testVideoEngine{}
	s.attachEngine(p, engine, true)
	defer s.teardownEngine(p)
	state := videoplayer.State{Ready: true, Playing: true, Duration: time.Minute}
	engine.notify(state)
	tt := ui.NewTester(func() {
		p.controlsUntil = ui.Current().Now().Add(time.Second)
		s.view()
	}, 390, 844)
	tt.Frame()
	state.Position = 2 * time.Second
	engine.notify(state)
	tt.Frame()
	if !tt.HasText("0:02/1:00") || engine.views != 1 {
		t.Fatalf("progress should update in place, views=%d, texts=%v", engine.views, tt.Texts())
	}
	tt.Advance(1100 * time.Millisecond)
	if _, shown := tt.Find("播放进度"); shown || engine.views != 1 {
		t.Fatalf("hiding controls should keep video mounted, shown=%v views=%d", shown, engine.views)
	}
	state.Playing = false
	engine.notify(state)
	tt.Frame()
	if _, shown := tt.Find("播放进度"); !shown || engine.views != 1 {
		t.Fatalf("pausing should restore controls in place, shown=%v views=%d", shown, engine.views)
	}
}

func (v *testVideoEngine) OnState(fn func(videoplayer.State)) { v.notify = fn }
func (v *testVideoEngine) Seek(pos time.Duration)             { v.seek, v.seeks = pos, v.seeks+1 }
func (v *testVideoEngine) SetRate(float64)                    {}
func (v *testVideoEngine) SetVolume(float64)                  {}
func (v *testVideoEngine) Play()                              { v.plays++ }
func (v *testVideoEngine) Pause()                             { v.pauses++ }
func (v *testVideoEngine) Destroy()                           { v.closed = true }

func TestPlayerSliderCommitsOnRelease(t *testing.T) {
	p := &playerState{rate: 1, releaseAwake: func() {}}
	s := &shell{player: p}
	engine := &testVideoEngine{}
	s.attachEngine(p, engine, true)
	defer s.teardownEngine(p)
	state := videoplayer.State{Ready: true, Playing: true, Duration: time.Minute}
	engine.notify(state)
	tt := ui.NewTester(func() {
		p.controlsUntil = ui.Current().Now().Add(time.Second)
		s.view()
	}, 390, 844)
	r, ok := tt.Find("播放进度")
	if !ok {
		t.Fatal("missing progress slider")
	}
	at := func(f float32) ui.Point {
		return ui.Point{X: r.X + 7 + (r.W-14)*f, Y: r.Y + r.H/2}
	}

	tt.FingerDown(at(0.1))
	for i := 1; i <= 12; i++ {
		tt.FingerMove(at(float32(i) / 24))
	}
	if engine.seeks != 0 {
		t.Fatalf("drag issued %d seeks before release", engine.seeks)
	}
	preview := p.seekValue.Peek()
	// Neither native progress nor the controls timer may steal the drag.
	state.Position = 5 * time.Second
	engine.notify(state)
	tt.Advance(1100 * time.Millisecond)
	if p.seekValue == nil || p.seekValue.Peek() != preview || preview < 29 || preview > 31 {
		t.Fatalf("lost drag preview: %v", tt.Texts())
	}
	tt.FingerUp(at(0.75))
	if engine.seeks != 1 || (engine.seek-45*time.Second).Abs() > time.Second {
		t.Fatalf("release issued %d seeks, last %v, want one at 45s", engine.seeks, engine.seek)
	}

	tt.FingerDown(at(0.2))
	state.Position = 46 * time.Second
	engine.notify(state)
	tt.FingerCancel()
	if engine.seeks != 1 || !tt.HasText("0:46/1:00") {
		t.Fatalf("cancel: seeks=%d texts=%v, want unchanged count and latest progress", engine.seeks, tt.Texts())
	}
	tt.FingerDown(at(0.25))
	tt.FingerUp(at(0.25))
	if engine.seeks != 2 || (engine.seek-15*time.Second).Abs() > time.Second {
		t.Fatalf("tap: seeks=%d last=%v, want second seek at 15s", engine.seeks, engine.seek)
	}
	if err := tt.Focus("播放进度"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyHome)
	if engine.seeks != 3 || engine.seek != 0 {
		t.Fatalf("Home: seeks=%d last=%v, want third seek at zero", engine.seeks, engine.seek)
	}
}

func TestInterruptedPlaybackRebuildsEngineAndKeepsOpened(t *testing.T) {
	prevOpen := openPlayerVideo
	t.Cleanup(func() { openPlayerVideo = prevOpen })

	pb := playback.New(nil, "")
	t.Cleanup(func() { _ = pb.Close() })
	opened, spider := openTestJarPlayback(t, pb)
	first := &testVideoEngine{}
	next := &testVideoEngine{}
	var openedURL string
	openPlayerVideo = func(_ *mygo.Window, url string, _ bool, _ bool, _ decodeMode) (videoEngine, error) {
		openedURL = url
		return next, nil
	}
	p := &playerState{
		opened: opened, openedReady: true, recoveryRequested: true, player: first, backgroundPaused: true,
		vp:       videoplayer.State{Ready: true, Playing: true, Position: 19 * time.Second},
		startPos: 19, releaseAwake: func() {},
	}
	s := &shell{win: &mygo.Window{}, player: p, playbackInactive: true}
	s.attachEngine(p, first, false)
	first.notify(videoplayer.State{Error: "native engine lost"})
	if p.player != nil || p.opened != opened || p.vp.Error == "" {
		t.Fatalf("background error must preserve the current session: player=%v opened=%v state=%+v", p.player, p.opened == opened, p.vp)
	}

	s.playbackForeground()
	if p.player != next || p.opened != opened || openedURL != opened.URL || p.startPos != 19 {
		t.Fatalf("foreground recovery did not reuse the session: player=%v opened=%v url=%q pos=%v", p.player == next, p.opened == opened, openedURL, p.startPos)
	}
	if !first.closed || spider.closed.Load() != 0 {
		t.Fatalf("old engine/session ownership was not handled: engine=%v sessionClosed=%d", first.closed, spider.closed.Load())
	}

	p.releaseAwake = func() {}
	p.vp = videoplayer.State{Ready: true, Position: 0, Duration: time.Minute}
	s.resumeInterruptedPlayback(p)
	if p.backgroundPaused || next.plays != 1 || next.seek != 19*time.Second {
		t.Fatalf("recovered playback should remain paused until user play, then play once: paused=%v plays=%d seek=%v", p.backgroundPaused, next.plays, next.seek)
	}
}

func TestInterruptedRecoveryFailureDoesNotReopenEpisode(t *testing.T) {
	prevOpen := openPlayerVideo
	t.Cleanup(func() { openPlayerVideo = prevOpen })
	openPlayerVideo = func(*mygo.Window, string, bool, bool, decodeMode) (videoEngine, error) {
		return nil, errors.New("播放器启动失败")
	}
	pb := playback.New(nil, "")
	t.Cleanup(func() { _ = pb.Close() })
	opened, spider := openTestJarPlayback(t, pb)
	p := &playerState{
		opened: opened, openedReady: true, recoveryRequested: true,
		backgroundPaused: true, vp: videoplayer.State{Error: "native error"},
	}
	s := &shell{win: &mygo.Window{}, player: p, playback: pb}
	s.recoverInterruptedPlayback(p)
	if p.opening || p.episodeCtx != nil || p.openErr == "" || p.opened != nil || spider.closed.Load() != 1 {
		t.Fatalf("failed engine rebuild must stop without re-resolving: opening=%v ctx=%v err=%q opened=%v closed=%d", p.opening, p.episodeCtx != nil, p.openErr, p.opened != nil, spider.closed.Load())
	}
}

func TestCancelledOpenCannotOwnPlaybackResult(t *testing.T) {
	p := &playerState{}
	oldCtx := p.beginPlayerRequest()
	oldGeneration := p.openGeneration
	newCtx := p.beginPlayerRequest()
	newGeneration := p.openGeneration
	if oldCtx.Err() == nil || p.ownsPlayerRequest(oldCtx, oldGeneration) || !p.ownsPlayerRequest(newCtx, newGeneration) {
		t.Fatal("a cancelled open request still owns the player result")
	}
}

func TestForegroundErrorDoesNotBecomeBackgroundRecovery(t *testing.T) {
	pb := playback.New(nil, "")
	t.Cleanup(func() { _ = pb.Close() })
	opened, _ := openTestJarPlayback(t, pb)
	engine := &testVideoEngine{}
	p := &playerState{
		opened: opened, openedReady: true, player: engine,
		vp: videoplayer.State{Ready: true, Playing: true, Position: 19 * time.Second},
	}
	s := &shell{win: &mygo.Window{}, player: p}
	s.attachEngine(p, engine, false)
	engine.notify(videoplayer.State{Ready: true, Error: "foreground error"})
	s.setPlaybackInactive(true)
	s.playbackForeground()
	if p.player != engine || p.opened != opened || p.recoveryRequested {
		t.Fatal("a foreground error must not trigger background recovery")
	}
}

func TestSystemPlaybackDelayedErrorCallbackIsIgnored(t *testing.T) {
	pb := playback.New(nil, "")
	t.Cleanup(func() { _ = pb.Close() })
	opened, _ := openTestJarPlayback(t, pb)
	system := &testSystemEngine{testVideoEngine: &testVideoEngine{}}
	p := &playerState{opened: opened, openedReady: true, backgroundPaused: true,
		vp: videoplayer.State{Ready: true, Playing: true, Position: 19 * time.Second}}
	s := &shell{win: &mygo.Window{}, player: p, playbackInactive: true}
	s.attachEngine(p, system, false)
	system.notify(videoplayer.State{Error: "background native error"})
	if p.player != nil || p.opened != opened || p.vp.Error == "" {
		t.Fatal("background system error should release only the engine and keep the session")
	}
	// The native player can deliver this callback after Destroy. It must be
	// harmless and must not replace the current error or resurrect the engine.
	system.notify(videoplayer.State{Ready: true, Playing: true, Position: 42 * time.Second})
	if p.player != nil || p.opened != opened || p.vp.Error == "" {
		t.Fatal("a delayed system callback changed the interrupted player")
	}
}

func TestInvalidSessionReopensCurrentLiveEpisode(t *testing.T) {
	prevOpen := openPlayerVideo
	t.Cleanup(func() { openPlayerVideo = prevOpen })
	openPlayerVideo = func(*mygo.Window, string, bool, bool, decodeMode) (videoEngine, error) {
		return &testVideoEngine{}, nil
	}
	pb := playback.New(nil, "")
	t.Cleanup(func() { _ = pb.Close() })
	p := &playerState{
		live: true, liveURL: "https://example.com/video.mp4", backgroundPaused: true,
		openedReady: true, startPos: 12,
	}
	s := &shell{win: &mygo.Window{}, player: p, playback: pb}
	s.recoverInterruptedPlayback(p)
	if !p.opening || p.episodeCtx == nil || p.openErr != "" {
		t.Fatalf("invalid session did not start reopening the current episode: opening=%v ctx=%v err=%q", p.opening, p.episodeCtx != nil, p.openErr)
	}
	p.cancel()
}

func TestFailedBackgroundOpenDoesNotAutoRecover(t *testing.T) {
	p := &playerState{
		backgroundPaused: true, openErr: "授权失败", opening: false,
		openedReady: false, vp: videoplayer.State{Error: "授权失败"},
	}
	s := &shell{player: p, playbackInactive: true}
	s.playbackForeground()
	if p.openErr != "授权失败" || p.opening || p.playbackNeedsRecovery() {
		t.Fatalf("failed background open must wait for explicit retry: %+v", p)
	}
}

func TestPlaybackForegroundKeepsValidPausedSession(t *testing.T) {
	pb := playback.New(nil, "")
	t.Cleanup(func() { _ = pb.Close() })
	opened, _ := openTestJarPlayback(t, pb)
	engine := &testVideoEngine{}
	p := &playerState{
		opened: opened, openedReady: true, recoveryRequested: false, player: engine, backgroundPaused: true,
		vp: videoplayer.State{Ready: true, Position: 19 * time.Second},
	}
	s := &shell{player: p, playbackInactive: true}
	s.playbackForeground()
	s.playbackForeground()
	if p.player != engine || p.opened != opened || p.openErr != "" {
		t.Fatal("a valid paused session should survive foreground activation")
	}
}

func TestPlayerEngineResumeAndLateCallbacks(t *testing.T) {
	p := &playerState{startPos: 21}
	s := &shell{win: &mygo.Window{}, player: p}
	first, next := &testVideoEngine{}, &testVideoEngine{}
	s.attachEngine(p, first, false)
	first.notify(mpvState(mpv.Snapshot{State: mpv.StateLoading}))
	if first.seek != 0 {
		t.Fatal("seek before file loaded")
	}
	first.notify(mpvState(mpv.Snapshot{State: mpv.StatePaused, Duration: time.Minute}))
	if first.seek != 21*time.Second || p.canRecordPosition() {
		t.Fatal("resume seek must precede progress writes")
	}
	first.notify(mpvState(mpv.Snapshot{State: mpv.StatePaused, Position: first.seek, Duration: time.Minute}))
	if !p.canRecordPosition() {
		t.Fatal("progress still blocked after resume")
	}
	s.teardownEngine(p)
	if !first.closed || p.player != nil {
		t.Fatal("old engine was not released")
	}
	s.attachEngine(p, next, false)
	defer s.teardownEngine(p)
	first.notify(mpvState(mpv.Snapshot{State: mpv.StateEnded}))
	if p.vp.Ended || p.player != next {
		t.Fatal("an old EOF reached the new episode")
	}
}
