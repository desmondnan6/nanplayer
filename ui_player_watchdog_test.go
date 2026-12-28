package main

import (
	"errors"
	"os"
	"testing"
	"time"

	mpv "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/videoplayer"

	"github.com/arixbit/xiaomu-mobile/internal/playback"
)

// testChannelEngine is a fake mpv engine with a decode channel, so
// watchdog/handoff routing can be tested off iOS.
type testChannelEngine struct {
	*testVideoEngine
	ch engineChannel
}

func (*testChannelEngine) isMPVVideo() bool         { return true }
func (v *testChannelEngine) channel() engineChannel { return v.ch }

func newTestChannelEngine(ch engineChannel) *testChannelEngine {
	return &testChannelEngine{testVideoEngine: &testVideoEngine{}, ch: ch}
}

func watchdogTestShell(t *testing.T) (*shell, *playerState) {
	t.Helper()
	pb := playback.New(nil, "")
	t.Cleanup(func() { _ = pb.Close() })
	opened, _ := openTestJarPlayback(t, pb)
	p := &playerState{opened: opened, openedReady: true, releaseAwake: func() {}}
	s := &shell{win: &mygo.Window{}, player: p}
	return s, p
}

func stubVariantOpener(t *testing.T, fn func(mpvVariant) (videoEngine, error)) *[]mpvVariant {
	t.Helper()
	prev := openVariantVideo
	t.Cleanup(func() { openVariantVideo = prev })
	var seen []mpvVariant
	openVariantVideo = func(_ *mygo.Window, _ string, _ bool, _ bool, _ decodeMode, v mpvVariant) (videoEngine, error) {
		seen = append(seen, v)
		return fn(v)
	}
	return &seen
}

func TestWatchdogStaleReadyAndBufferingSilence(t *testing.T) {
	s, p := watchdogTestShell(t)
	// Previous engine left vp Ready+Playing on screen.
	p.vp = videoplayer.State{Ready: true, Playing: true, Position: 30 * time.Second, Duration: time.Hour}
	engine := newTestChannelEngine(channelNormal)
	s.attachEngine(p, engine, true)
	if p.openProg.ready || p.openProg.opened {
		t.Fatalf("attach must reset per-engine evidence, got %+v", p.openProg)
	}
	// New engine reports Buffering once, then goes silent.
	engine.notify(videoplayer.State{Ready: true, Position: 30 * time.Second, Duration: time.Hour})
	if !p.openProg.ready || p.openProg.opened {
		t.Fatalf("buffering is ready but not opened: %+v", p.openProg)
	}
	next := newTestChannelEngine(channelNormal)
	seen := stubVariantOpener(t, func(mpvVariant) (videoEngine, error) { return next, nil })
	s.openWatchdogFired(p, engine, p.engineGeneration)
	if len(*seen) != 1 || p.player != videoEngine(next) || !engine.closed {
		t.Fatalf("wedged engine must be retried once: seen=%+v player=%v closed=%v", *seen, p.player == videoEngine(next), engine.closed)
	}
	if (*seen)[0].hwdec == mpv.HWDecNone || (*seen)[0].extra["nanplayer-renderer"] != "gpu" {
		t.Fatalf("normal watchdog route: %+v", (*seen)[0])
	}
}

func TestWatchdogProgressRearms(t *testing.T) {
	s, p := watchdogTestShell(t)
	engine := newTestChannelEngine(channelNormal)
	s.attachEngine(p, engine, true)
	engine.notify(videoplayer.State{Ready: true, Duration: time.Hour})
	// Download progress during the window (slow network).
	p.openProg.note(time.Now(), true, false, 0, 0, 1<<20, true)
	seen := stubVariantOpener(t, func(mpvVariant) (videoEngine, error) {
		t.Fatal("progressing engine must not be retried")
		return nil, nil
	})
	seq := p.watchdogSeq
	s.openWatchdogFired(p, engine, p.engineGeneration)
	if len(*seen) != 0 || p.player != videoEngine(engine) || engine.closed {
		t.Fatal("progress must re-arm, not fire")
	}
	if p.watchdogSeq <= seq {
		t.Fatal("re-arm must bump watchdog seq")
	}
}

func TestWatchdogBackgroundDeferAndForegroundRearm(t *testing.T) {
	s, p := watchdogTestShell(t)
	engine := newTestChannelEngine(channelProbe)
	s.attachEngine(p, engine, true)
	p.backgroundPaused = true
	seen := stubVariantOpener(t, func(mpvVariant) (videoEngine, error) {
		t.Fatal("background expiry must defer, not retry")
		return nil, nil
	})
	s.openWatchdogFired(p, engine, p.engineGeneration)
	if !p.watchdogPending || len(*seen) != 0 || engine.closed {
		t.Fatalf("background expiry must pend: pending=%v seen=%d closed=%v", p.watchdogPending, len(*seen), engine.closed)
	}
	// Foreground: wedged engine does not need recovery, but the
	// deferred watchdog re-arms.
	seq := p.watchdogSeq
	s.playbackForeground()
	if p.watchdogPending || p.watchdogSeq <= seq {
		t.Fatalf("foreground must re-arm: pending=%v seq %d->%d", p.watchdogPending, seq, p.watchdogSeq)
	}
	// Resume also re-arms (user taps play after foreground).
	seq = p.watchdogSeq
	s.resumeInterruptedPlayback(p)
	if p.backgroundPaused || engine.plays == 0 || p.watchdogSeq <= seq {
		t.Fatalf("resume must play and re-arm: bg=%v plays=%d seq %d->%d", p.backgroundPaused, engine.plays, seq, p.watchdogSeq)
	}
}

func TestWatchdogP5AndProbeRetrySoft(t *testing.T) {
	for _, ch := range []engineChannel{channelDoviSoft, channelProbe} {
		s, p := watchdogTestShell(t)
		engine := newTestChannelEngine(ch)
		s.attachEngine(p, engine, true)
		next := newTestChannelEngine(ch)
		seen := stubVariantOpener(t, func(mpvVariant) (videoEngine, error) { return next, nil })
		s.openWatchdogFired(p, engine, p.engineGeneration)
		if len(*seen) != 1 {
			t.Fatalf("channel %v: seen %+v", ch, *seen)
		}
		v := (*seen)[0]
		if v.hwdec != mpv.HWDecNone || v.extra["nanplayer-renderer"] != "gpu" {
			t.Fatalf("channel %v watchdog retry must be soft+gpu: %+v", ch, v)
		}
	}
}

func TestHandoffFailuresLandOnErrorUI(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	// Probe clear open fails.
	{
		s, p := watchdogTestShell(t)
		engine := newTestChannelEngine(channelProbe)
		s.attachEngine(p, engine, true)
		stubVariantOpener(t, func(mpvVariant) (videoEngine, error) { return nil, errors.New("boom") })
		s.probeClearHandoff(p, engine, p.engineGeneration, 10*time.Second, false)
		if p.openErr == "" || p.opening || p.player != nil {
			t.Fatalf("probe handoff failure must land on error UI: err=%q opening=%v player=%v", p.openErr, p.opening, p.player)
		}
	}
	// P5 handoff: both opens fail, both soft, marker cleared.
	{
		s, p := watchdogTestShell(t)
		engine := newTestChannelEngine(channelNormal)
		s.attachEngine(p, engine, true)
		seen := stubVariantOpener(t, func(mpvVariant) (videoEngine, error) { return nil, errors.New("boom") })
		s.dolbyHandoff(p, engine, p.engineGeneration, 10*time.Second, false)
		if p.openErr == "" || p.opening || p.player != nil {
			t.Fatalf("dolby handoff failure must land on error UI: err=%q opening=%v player=%v", p.openErr, p.opening, p.player)
		}
		if len(*seen) != 2 {
			t.Fatalf("dolby handoff attempts: %+v", *seen)
		}
		for _, v := range *seen {
			if v.hwdec != mpv.HWDecNone {
				t.Fatalf("dolby handoff must never use hardware: %+v", v)
			}
		}
		if (*seen)[1].extra["nanplayer-renderer"] != "gpu" {
			t.Fatalf("dolby fallback must be soft gpu: %+v", (*seen)[1])
		}
		if _, err := os.Stat(doviCrashMarkerPath()); !os.IsNotExist(err) {
			t.Fatal("failed dolby handoff must clear crash marker")
		}
	}
	// P5 handoff: restore open fails, soft gpu fallback attaches.
	{
		s, p := watchdogTestShell(t)
		engine := newTestChannelEngine(channelNormal)
		s.attachEngine(p, engine, true)
		next := newTestChannelEngine(channelDoviSoft)
		calls := 0
		stubVariantOpener(t, func(mpvVariant) (videoEngine, error) {
			calls++
			if calls == 1 {
				return nil, errors.New("boom")
			}
			return next, nil
		})
		s.dolbyHandoff(p, engine, p.engineGeneration, 10*time.Second, false)
		if p.player != videoEngine(next) || p.openErr != "" {
			t.Fatalf("soft fallback must attach: player=%v err=%q", p.player == videoEngine(next), p.openErr)
		}
	}
}

func TestStartDoviChannelSyncFailure(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	for _, pre := range []dvPreDetect{dvP5, dvSuspect} {
		s, p := watchdogTestShell(t)
		seen := stubVariantOpener(t, func(mpvVariant) (videoEngine, error) { return nil, errors.New("boom") })
		if !s.startDoviChannel(p, p.opened, true, pre) {
			t.Fatalf("pre %v: sync failure must be handled, not fall through", pre)
		}
		if p.openErr == "" || p.player != nil {
			t.Fatalf("pre %v: err=%q player=%v", pre, p.openErr, p.player)
		}
		if len(*seen) != 2 {
			t.Fatalf("pre %v attempts: %+v", pre, *seen)
		}
		for _, v := range *seen {
			if v.hwdec != mpv.HWDecNone {
				t.Fatalf("pre %v sync route must be soft-only: %+v", pre, v)
			}
		}
		if _, err := os.Stat(doviCrashMarkerPath()); !os.IsNotExist(err) {
			t.Fatalf("pre %v sync failure must clear crash marker", pre)
		}
	}
}

func TestRetryDoviChannelExhaustedClearsMarker(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	s, p := watchdogTestShell(t)
	p.armDoviMarker()
	seen := stubVariantOpener(t, func(mpvVariant) (videoEngine, error) { return nil, errors.New("boom") })
	s.retryDoviChannel(p, channelDoviSoft, true)
	if p.openErr == "" || p.opening {
		t.Fatalf("exhausted retries must land on error UI: err=%q opening=%v", p.openErr, p.opening)
	}
	for _, v := range *seen {
		if v.hwdec != mpv.HWDecNone {
			t.Fatalf("error retries must be soft-only: %+v", v)
		}
	}
	if _, err := os.Stat(doviCrashMarkerPath()); !os.IsNotExist(err) {
		t.Fatal("exhausted retries must clear crash marker")
	}
}

func TestFinishEpisodeClearsMarker(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	// player == nil (ladder exhausted / handoff failed).
	{
		s, p := watchdogTestShell(t)
		p.armDoviMarker()
		s.finishEpisode(p, nil, false)
		if _, err := os.Stat(doviCrashMarkerPath()); !os.IsNotExist(err) {
			t.Fatal("finish with nil player must clear marker")
		}
	}
	// PiP keepEngine episode switch keeps the engine, clears marker.
	{
		s, p := watchdogTestShell(t)
		engine := newTestChannelEngine(channelDoviSoft)
		s.attachEngine(p, engine, true)
		p.armDoviMarker()
		s.finishEpisode(p, nil, true)
		if p.player != videoEngine(engine) || engine.closed {
			t.Fatal("keepEngine must keep the engine")
		}
		if _, err := os.Stat(doviCrashMarkerPath()); !os.IsNotExist(err) {
			t.Fatal("keepEngine switch must clear marker")
		}
	}
}

func TestLadderExhaustedClearsMarker(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	prevOpen, prevFallback := openPlayerVideo, openFallbackVideo
	t.Cleanup(func() { openPlayerVideo, openFallbackVideo = prevOpen, prevFallback })
	openPlayerVideo = func(*mygo.Window, string, bool, bool, decodeMode) (videoEngine, error) {
		return nil, errors.New("soft failed")
	}
	openFallbackVideo = func(*mygo.Window, string, bool) (videoEngine, error) {
		return nil, errors.New("system failed")
	}
	s, p := watchdogTestShell(t)
	engine := newTestChannelEngine(channelNormal)
	s.attachEngine(p, engine, true)
	p.armDoviMarker()
	engine.notify(videoplayer.State{Error: "demuxer error"})
	if p.player != nil || p.opened != nil {
		t.Fatalf("exhausted ladder must release engine/opened: player=%v opened=%v", p.player, p.opened)
	}
	if _, err := os.Stat(doviCrashMarkerPath()); !os.IsNotExist(err) {
		t.Fatal("exhausted ladder must clear crash marker")
	}
}

func TestEngineOpenedState(t *testing.T) {
	st := videoplayer.State{Ready: true}
	for _, tc := range []struct {
		state mpv.State
		want  bool
	}{
		{mpv.StatePlaying, true},
		{mpv.StatePaused, true},
		{mpv.StateEnded, true},
		{mpv.StateBuffering, false},
		{mpv.StateLoading, false},
		{mpv.StateIdle, false},
	} {
		v := &mpvVideo{lastState: tc.state}
		if got := engineOpenedState(v, st, true); got != tc.want {
			t.Fatalf("state %v: got %v want %v", tc.state, got, tc.want)
		}
	}
}

func TestResetDolbyVisionKeepSoft(t *testing.T) {
	v := &mpvVideo{dvSoft: true, probe: true}
	v.dv.active = true
	v.resetDolbyVisionKeepSoft(decodeAuto)
	if !v.dvSoft || v.probe || v.dv.active {
		t.Fatalf("keep-soft reset must keep dvSoft, clear probe/detection: %+v", v)
	}
}
