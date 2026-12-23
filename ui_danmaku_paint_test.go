package main

import (
	"bytes"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/videoplayer"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/danmaku"
)

func TestDanmakuOverlayFontSizes(t *testing.T) {
	p := &playerState{vp: videoplayer.State{Ready: true}, dmPrefs: defaultDanmakuPrefs()}
	p.dmScreen.Reset([]danmaku.Comment{{Mode: 5, Color: 0xffffff, Text: "弹幕"}})
	tt := ui.NewTester(p.danmakuOverlay, 400, 225)
	for _, tc := range []struct {
		setting float64
		want    float32
	}{{p.dmPrefs.Size, 18.7}, {16, 13.6}, {30, 25.5}} {
		p.dmPrefs.Size = tc.setting
		p.dmLayer.Repaint()
		tt.Frame()
		if p.dmMeasureSize != tc.want || p.dmLayoutSize != tc.want {
			t.Errorf("size %g: measured at %g and drawn at %g, want %g", tc.setting, p.dmMeasureSize, p.dmLayoutSize, tc.want)
		}
	}
}

func TestDanmakuPositionStaysFixedWhenControlsToggle(t *testing.T) {
	p := &playerState{
		vp:      videoplayer.State{Ready: true, Playing: true, Width: 1280, Height: 720},
		dmPrefs: defaultDanmakuPrefs(),
	}
	tt := ui.NewTester(p.danmakuOverlay, 400, 225)
	tt.Frame()
	empty := bytes.Clone(tt.Image().Pix)

	p.dmScreen.Reset([]danmaku.Comment{{Mode: 5, Color: 0xffffff, Text: "Danmaku"}})
	p.dmLayer.Repaint()
	tt.Frame()
	hidden := bytes.Clone(tt.Image().Pix)
	if bytes.Equal(hidden, empty) {
		t.Fatal("expected a visible comment")
	}

	p.controlsUntil = time.Now().Add(time.Minute)
	tt.Frame()
	if !bytes.Equal(tt.Image().Pix, hidden) {
		t.Fatal("showing playback controls changed the danmaku rendering")
	}

	p.controlsUntil = time.Time{}
	tt.Frame()
	if !bytes.Equal(tt.Image().Pix, hidden) {
		t.Fatal("hiding playback controls changed the danmaku rendering")
	}
}

func TestDanmakuAreaUsesPlaybackBounds(t *testing.T) {
	bounds := ui.Rect{X: 40, Y: 60, W: 1200, H: 900}
	picture := fitRect(bounds, 1920, 1080)
	for _, tc := range []struct {
		name     string
		picture  ui.Rect
		fraction float32
		subtitle bool
		want     ui.Rect
	}{
		{"horizontal black bars", picture, 1, false, ui.Rect{X: 40, Y: 72, W: 1200, H: 876}},
		{"vertical black bars", fitRect(bounds, 1080, 1920), 1, false, ui.Rect{X: 40, Y: 72, W: 1200, H: 876}},
		{"half area", picture, 0.5, false, ui.Rect{X: 40, Y: 72, W: 1200, H: 438}},
		{"subtitle protection", picture, 1, true, ui.Rect{X: 40, Y: 72, W: 1200, H: 681}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := danmakuAreaRect(tc.picture, bounds, tc.fraction, tc.subtitle); got != tc.want {
				t.Fatalf("danmaku area = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestSyncPlaybackClockSmoothAndMonotonic(t *testing.T) {
	base := time.Now()
	p := &playerState{rate: 1}
	prev := videoplayer.State{Ready: true, Playing: false, Position: 10 * time.Second}
	st := videoplayer.State{Ready: true, Playing: true, Position: 10 * time.Second}
	p.vp = st
	if !p.syncPlaybackClock(prev, st, base) {
		t.Fatal("start playing should report clock jump")
	}

	// Simulate 20 ticks of 250ms native reports with realistic +/-60ms jitter.
	jitters := []time.Duration{-45 * time.Millisecond, +30 * time.Millisecond, -60 * time.Millisecond, +50 * time.Millisecond, -20 * time.Millisecond}
	now := base
	lastPos := p.estimatedMediaPosition(now)
	for i := 1; i <= 20; i++ {
		// Sample 15 frames at ~60fps between reports.
		for f := 1; f <= 15; f++ {
			tFrame := now.Add(time.Duration(f) * 16 * time.Millisecond)
			pos := p.estimatedMediaPosition(tFrame)
			if pos < lastPos {
				t.Fatalf("frame clock moved backwards at tick %d frame %d: %v < %v", i, f, pos, lastPos)
			}
			lastPos = pos
		}
		now = now.Add(250 * time.Millisecond)
		truePos := 10*time.Second + time.Duration(i)*250*time.Millisecond
		reported := truePos + jitters[i%len(jitters)]
		prev = p.vp
		st = videoplayer.State{Ready: true, Playing: true, Position: reported}
		p.vp = st
		if p.syncPlaybackClock(prev, st, now) {
			t.Fatalf("unexpected jump on jittery report %d (reported=%v)", i, reported)
		}
		after := p.estimatedMediaPosition(now)
		if after < lastPos {
			t.Fatalf("sync moved clock backwards at tick %d: %v < %v", i, after, lastPos)
		}
		lastPos = after
	}

	// Steady drift should converge closely to true media time.
	finalTrue := 10*time.Second + 20*250*time.Millisecond
	if diff := lastPos - finalTrue; diff < -120*time.Millisecond || diff > 120*time.Millisecond {
		t.Fatalf("clock drifted too far from true position: got %v, true %v (diff %v)", lastPos, finalTrue, diff)
	}

	// Seek (>400ms jump) must snap immediately and report jumped=true.
	prev = p.vp
	seeked := videoplayer.State{Ready: true, Playing: true, Position: 60 * time.Second}
	p.vp = seeked
	if !p.syncPlaybackClock(prev, seeked, now.Add(50*time.Millisecond)) {
		t.Fatal("seek should report clock jump")
	}
	if got := p.estimatedMediaPosition(now.Add(50 * time.Millisecond)); got != 60*time.Second {
		t.Fatalf("post-seek clock = %v, want 60s", got)
	}

	// Stalled report (Position unchanged) must not extend danmakuClockLead.
	prev = p.vp
	if p.syncPlaybackClock(prev, seeked, now.Add(5*time.Second)) {
		t.Fatal("stalled report should not report clock jump")
	}
	if got := p.estimatedMediaPosition(now.Add(5 * time.Second)); got != 60*time.Second+danmakuClockLead {
		t.Fatalf("stalled clock = %v, want %v", got, 60*time.Second+danmakuClockLead)
	}
}

func TestPlayerLayoutChangesOnlyForVideoAndTimeline(t *testing.T) {
	prev := videoplayer.State{Ready: true, Playing: true, Position: 10 * time.Second, Duration: time.Minute, Width: 1280, Height: 720}
	next := prev
	next.Position = 10*time.Second + 250*time.Millisecond
	if playerLayoutChanged(prev, next) {
		t.Fatal("position updates must not replace the video view")
	}
	next.Playing = false
	if playerLayoutChanged(prev, next) {
		t.Fatal("pausing must not replace the video view")
	}
	next.Width = 1920
	if !playerLayoutChanged(prev, next) {
		t.Fatal("video resize must update the picture bounds")
	}
	next = prev
	next.Duration += time.Minute
	if !playerLayoutChanged(prev, next) {
		t.Fatal("duration change must update the seek range")
	}
}

func TestDanmakuLayoutSingleShapeAndEviction(t *testing.T) {
	p := &playerState{
		rate: 1,
		vp:   videoplayer.State{Ready: true, Playing: true, Width: 1280, Height: 720},
	}
	comments := make([]danmaku.Comment, dmLayoutCap+30)
	for i := range comments {
		comments[i] = danmaku.Comment{
			Time:  time.Duration(i) * 10 * time.Millisecond,
			Mode:  1,
			Color: 0xffffff,
			Text:  fmt.Sprintf("测试弹幕条目-%04d", i),
		}
	}
	p.dmScreen.SetDensity(12, 12)
	p.dmScreen.Reset(comments)

	// Pre-populate cache beyond dmLayoutCap, then paint a single frame.
	op := danmakuOpacityByte(0.85)
	p.dmMeasureSize = 22
	p.dmMeasureOp = op
	for i := range comments {
		if w := p.measureFn()(comments[i].Text); w <= 0 {
			t.Fatalf("measureDanmaku(%q) = %v, want > 0", comments[i].Text, w)
		}
	}
	if len(p.dmLayouts) != len(comments) {
		t.Fatalf("cached layouts = %d, want %d", len(p.dmLayouts), len(comments))
	}
	firstLayout := p.dmLayouts[comments[0].Text].layout

	area := ui.Rect{W: 800, H: 400}
	sprites := p.dmScreen.Frame(500*time.Millisecond, area.W, area.H, 22, 1, p.measureFn())
	tt := ui.NewTester(func() {
		ui.Box().Style(s.Width(800), s.Height(400)).Draw(func(paint *ui.Painter, _ ui.Rect) {
			p.paintDanmaku(paint, area, sprites, 22, 0.85)
		})
	}, 800, 400)
	tt.Frame()

	// Eviction drops off-screen entries while preserving the exact shaped layout
	// for comments still on screen (no double-shaping).
	if len(p.dmLayouts) > len(sprites) {
		t.Fatalf("layouts after eviction = %d, want <= %d active sprites", len(p.dmLayouts), len(sprites))
	}
	if entry := p.dmLayouts[comments[0].Text]; entry != nil && entry.layout != firstLayout {
		t.Fatal("paintDanmaku reshaped an already-measured comment")
	}
}
