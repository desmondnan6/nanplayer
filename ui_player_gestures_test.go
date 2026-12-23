package main

import (
	"slices"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/videoplayer"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

type picturePlaybackLog struct {
	seeks      []time.Duration
	rates      []float64
	pauses     int
	levelModes []pictureGestureMode
	levels     []float64
}

func (l *picturePlaybackLog) Seek(pos time.Duration) { l.seeks = append(l.seeks, pos) }
func (l *picturePlaybackLog) SetRate(rate float64)   { l.rates = append(l.rates, rate) }
func (l *picturePlaybackLog) Pause()                 { l.pauses++ }

func TestPictureDoubleTap(t *testing.T) {
	p := &playerState{rate: 1, vp: videoplayer.State{
		Ready: true, Playing: true, Position: time.Minute, Duration: 10 * time.Minute,
	}}
	engine := &picturePlaybackLog{}
	singles, toggles := 0, 0
	tt := ui.NewTester(func() {
		area := ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill))
		p.bindPictureGesture(area, 400, 220, engine, nil, func() { singles++ }, func() {
			toggles++
			p.vp.Playing = !p.vp.Playing
		})
	}, 400, 220)
	tap := func(x float32) {
		tt.FingerDown(ui.Point{X: x, Y: 110})
		tt.FingerUp(ui.Point{X: x, Y: 110})
	}

	tap(200)
	tt.Advance(100 * time.Millisecond)
	if singles != 0 || toggles != 0 {
		t.Fatal("first tap should wait for a second tap before showing controls")
	}
	tap(208)
	tt.Advance(pictureTapDelay)
	if singles != 0 || toggles != 1 || p.vp.Playing {
		t.Fatalf("double tap should only pause: singles %d, toggles %d", singles, toggles)
	}
	tap(200)
	tt.Advance(100 * time.Millisecond)
	tap(200)
	if singles != 0 || toggles != 2 || !p.vp.Playing {
		t.Fatalf("double tap should also resume: singles %d, toggles %d", singles, toggles)
	}

	tap(120)
	tt.Advance(100 * time.Millisecond)
	tap(260)
	tt.Advance(pictureTapDelay)
	if singles != 2 || toggles != 2 {
		t.Fatalf("distant taps should each toggle controls: singles %d, toggles %d", singles, toggles)
	}

	tap(120)
	tt.Advance(100 * time.Millisecond)
	tt.FingerDown(ui.Point{X: 120, Y: 110})
	tt.FingerMove(ui.Point{X: 260, Y: 110})
	tt.FingerUp(ui.Point{X: 260, Y: 110})
	tt.Advance(pictureTapDelay)
	if len(engine.seeks) != 1 || singles != 2 || toggles != 2 {
		t.Fatalf("a drag after a tap should only seek: seeks %v, singles %d, toggles %d", engine.seeks, singles, toggles)
	}

	tt.FingerDown(ui.Point{X: 280, Y: 110})
	tt.Advance(pictureHoldDelay)
	tt.FingerUp(ui.Point{X: 280, Y: 110})
	tt.Advance(pictureTapDelay)
	if !slices.Equal(engine.rates, []float64{pictureHoldRate, 1}) || singles != 2 || toggles != 2 {
		t.Fatalf("a hold should only change the rate: rates %v, singles %d, toggles %d", engine.rates, singles, toggles)
	}

	tap(200)
	tt.FingerDown(ui.Point{X: 200, Y: 110})
	tt.FingerCancel()
	tt.Advance(pictureTapDelay)
	if singles != 3 || toggles != 2 {
		t.Fatalf("a canceled second touch should leave only the first tap: singles %d, toggles %d", singles, toggles)
	}
}

func TestPlayerPictureGestures(t *testing.T) {
	setup := func() (*ui.Tester, *playerState, *picturePlaybackLog, *int) {
		p := &playerState{rate: 1.25, vp: videoplayer.State{
			Ready: true, Playing: true, Position: time.Minute, Duration: 10 * time.Minute,
		}}
		log := &picturePlaybackLog{}
		taps := 0
		tt := ui.NewTester(func() {
			area := ui.Box().Style(s.Width(s.Fill), s.Height(s.Fill))
			gesture := p.bindPictureGesture(area, 400, 220, log, func(mode pictureGestureMode, level float64) {
				log.levelModes = append(log.levelModes, mode)
				log.levels = append(log.levels, level)
			}, func() { taps++ }, nil)
			ui.Dynamic(func() {
				if gesture.Get().showing() {
					p.showPictureGesture()
				}
			})
		}, 400, 220)
		return tt, p, log, &taps
	}

	t.Run("horizontal drag previews and commits once", func(t *testing.T) {
		tt, p, log, taps := setup()
		tt.FingerDown(ui.Point{X: 80, Y: 120})
		tt.FingerMove(ui.Point{X: 280, Y: 123})
		if !tt.HasText("1:30 · +30 秒") || len(log.seeks) != 0 {
			t.Fatalf("drag should preview the target without seeking: target %v, seeks %v", p.pictureInput.target, log.seeks)
		}
		tt.Advance(time.Second)
		tt.FingerUp(ui.Point{X: 240, Y: 123})
		if want := []time.Duration{84 * time.Second}; !slices.Equal(log.seeks, want) || len(log.rates) != 0 || *taps != 0 {
			t.Fatalf("expected only one seek to the release position %v: %+v, taps %d", want, log, *taps)
		}
	})

	t.Run("small, vertical and canceled movements", func(t *testing.T) {
		tt, p, log, taps := setup()
		tt.FingerDown(ui.Point{X: 260, Y: 100})
		tt.FingerMove(ui.Point{X: 264, Y: 101})
		tt.FingerUp(ui.Point{X: 264, Y: 101})
		tt.FingerDown(ui.Point{X: 260, Y: 100})
		tt.FingerMove(ui.Point{X: 266, Y: 132})
		tt.Advance(time.Second)
		tt.FingerUp(ui.Point{X: 266, Y: 132})
		tt.FingerDown(ui.Point{X: 260, Y: 100})
		tt.FingerMove(ui.Point{X: 60, Y: 100})
		if !tt.HasText("0:30 · -30 秒") {
			t.Fatalf("left drag should preview an earlier position, got %v", p.pictureInput.target)
		}
		tt.FingerCancel()
		if *taps != 1 || len(log.seeks) != 0 || len(log.rates) != 0 || p.pictureInput.showing() {
			t.Fatalf("only the small movement should register as a tap: %+v, taps %d", log, *taps)
		}
	})

	t.Run("left vertical drag changes brightness and right changes volume", func(t *testing.T) {
		tt, p, log, taps := setup()
		p.levelsReady = true
		p.levels = playbackLevels{Brightness: 0.5, Volume: 0.5, DeviceVolume: true}
		tt.FingerDown(ui.Point{X: 80, Y: 135})
		tt.FingerMove(ui.Point{X: 84, Y: 80})
		if rect, ok := tt.Find("亮度"); !ok || rect.X+rect.W/2 != 200 || tt.HasText("%") {
			t.Fatalf("expected centered brightness feedback without percentages: %v, levels %v", rect, log.levels)
		}
		tt.FingerUp(ui.Point{X: 84, Y: 80})
		if tt.HasText("亮度") {
			t.Fatal("brightness meter stayed visible after release")
		}
		tt.FingerDown(ui.Point{X: 320, Y: 70})
		tt.FingerMove(ui.Point{X: 316, Y: 125})
		if rect, ok := tt.Find("音量"); !ok || rect.X+rect.W/2 != 200 || tt.HasText("%") {
			t.Fatalf("expected centered volume feedback without percentages: %v, levels %v", rect, log.levels)
		}
		tt.FingerUp(ui.Point{X: 316, Y: 125})
		if tt.HasText("音量") {
			t.Fatal("volume meter stayed visible after release")
		}
		if !slices.Equal(log.levelModes, []pictureGestureMode{pictureBrightness, pictureVolume}) ||
			!slices.Equal(log.levels, []float64{0.75, 0.25}) ||
			len(log.seeks) != 0 || len(log.rates) != 0 || *taps != 0 {
			t.Fatalf("vertical swipes should only change their assigned levels: %+v", log)
		}
	})

	t.Run("right hold restores selected speed", func(t *testing.T) {
		tt, p, log, taps := setup()
		tt.FingerDown(ui.Point{X: 280, Y: 120})
		// FingerDown and Advance each finish with a 16 ms frame.
		tt.Advance(pictureHoldDelay - 33*time.Millisecond)
		if len(log.rates) != 0 {
			t.Fatalf("speed changed before hold threshold: %v", log.rates)
		}
		tt.Advance(time.Millisecond)
		if !tt.HasText("2× 快进") || p.rate != 1.25 || p.effectivePlaybackRate() != 2 {
			t.Fatalf("temporary fast-forward should preserve the selected speed: rate %.2f, effective %.2f", p.rate, p.effectivePlaybackRate())
		}
		tt.FingerUp(ui.Point{X: 280, Y: 120})
		if !slices.Equal(log.rates, []float64{2, 1.25}) || *taps != 0 || p.pictureInput.showing() {
			t.Fatalf("release should restore the rate without tapping: %+v, taps %d", log, *taps)
		}
		tt.FingerDown(ui.Point{X: 280, Y: 120})
		tt.Advance(pictureHoldDelay)
		tt.FingerCancel()
		if !slices.Equal(log.rates, []float64{2, 1.25, 2, 1.25}) || p.pictureInput.showing() {
			t.Fatalf("system cancel should also restore the rate: %+v", log)
		}
	})

	t.Run("paused video can scrub to the end without playing", func(t *testing.T) {
		tt, p, log, _ := setup()
		p.vp.Playing = false
		p.vp.Position = p.vp.Duration - 4*time.Second
		tt.FingerDown(ui.Point{X: 240, Y: 100})
		tt.Advance(time.Second)
		tt.FingerMove(ui.Point{X: 340, Y: 100})
		if !tt.HasText("10:00 · +4 秒") {
			t.Fatalf("the preview should stop at the video duration, got %v", p.pictureInput.target)
		}
		tt.FingerUp(ui.Point{X: 340, Y: 100})
		if !slices.Equal(log.seeks, []time.Duration{p.vp.Duration}) || len(log.rates) != 0 || log.pauses != 0 {
			t.Fatalf("scrubbing while paused should only seek: %+v", log)
		}
	})

	t.Run("left hold rewinds at double speed and stops at the start", func(t *testing.T) {
		tt, p, log, taps := setup()
		p.vp.Position = 750 * time.Millisecond
		tt.FingerDown(ui.Point{X: 80, Y: 120})
		tt.Advance(pictureHoldDelay)
		p.vp.Playing = false // the engine reports the pause during rewind
		tt.Advance(pictureRewindTick)
		tt.Advance(pictureRewindTick)
		tt.Advance(time.Second)
		if want := []time.Duration{250 * time.Millisecond, 0}; log.pauses != 1 || !slices.Equal(log.seeks, want) || !tt.HasText("2× 快退 · 0:00") {
			t.Fatalf("rewind should pause and seek to %v only: %+v", want, log)
		}
		tt.FingerCancel()
		tt.Advance(time.Second)
		if !slices.Equal(log.rates, []float64{1.25}) || len(log.seeks) != 2 || *taps != 0 || p.pictureInput.showing() {
			t.Fatalf("cancel should stop seeking and resume at the selected speed: %+v, taps %d", log, *taps)
		}
	})

	t.Run("locked and live pictures ignore gestures", func(t *testing.T) {
		tt, p, log, _ := setup()
		p.locked = true
		tt.Frame()
		tt.FingerDown(ui.Point{X: 280, Y: 120})
		tt.Advance(time.Second)
		tt.FingerUp(ui.Point{X: 280, Y: 120})
		p.locked, p.live = false, true
		tt.Frame()
		tt.FingerDown(ui.Point{X: 280, Y: 120})
		tt.FingerMove(ui.Point{X: 80, Y: 120})
		tt.FingerUp(ui.Point{X: 80, Y: 120})
		if len(log.rates) != 0 || len(log.seeks) != 0 || p.pictureInput.showing() {
			t.Fatalf("locked and live pictures should leave playback untouched: %+v", log)
		}
	})
}
