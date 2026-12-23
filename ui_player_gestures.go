package main

import (
	_ "embed"
	"fmt"
	"math"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	pictureDragThreshold = 12 // DIPs
	pictureTapSpacing    = 24 // DIPs
	pictureTapDelay      = 300 * time.Millisecond
	pictureHoldDelay     = 500 * time.Millisecond
	pictureRewindTick    = 250 * time.Millisecond
	pictureSeekSpan      = time.Minute // seek for a drag across the picture's whole width
	pictureHoldRate      = 2
)

type pictureTap struct {
	at   time.Time
	x, y float32
}

type pictureGestureMode uint8

const (
	picturePending pictureGestureMode = iota
	pictureIgnored
	pictureScrub
	pictureFastForward
	pictureRewind
	pictureBrightness
	pictureVolume
)

type pictureGesture struct {
	mode       pictureGestureMode
	started    time.Time
	x, y       float32
	right      bool
	from       time.Duration
	target     time.Duration
	next       time.Time
	startLevel float64
	level      float64
}

func (g pictureGesture) showing() bool {
	return g.mode >= pictureScrub
}

type picturePlayback interface {
	Seek(time.Duration)
	SetRate(float64)
	Pause()
}

func (p *playerState) pictureGesturesAvailable() bool {
	return p.vp.Ready && !p.locked && p.panel == panelNone
}

func (p *playerState) canSeekPicture() bool {
	return p.vp.Duration > 0 && !p.live
}

func (p *playerState) effectivePlaybackRate() float64 {
	if p.pictureInput.mode == pictureFastForward {
		return pictureHoldRate
	}
	return p.rate
}

// Keep the pointer target mounted through the press. Only the preview
// and controls follow the gesture, so a redraw cannot swallow the release.
func (p *playerState) bindPictureGesture(area ui.Element, width, height float32, engine picturePlayback, applyLevel func(pictureGestureMode, float64), single, double func()) ui.Reader[pictureGesture] {
	c := ui.Current()
	feedback := ui.NewSignal(pictureGesture{})
	var origin ui.Point
	var stopHold, stopTap func()
	cancelHold := func() {
		if stopHold != nil {
			stopHold()
			stopHold = nil
		}
	}
	cancelTap := func() {
		if stopTap != nil {
			stopTap()
			stopTap = nil
		}
		p.pictureTap = pictureTap{}
	}
	ui.OnCleanup(func() {
		cancelHold()
		cancelTap()
		if !p.pictureInput.started.IsZero() {
			p.finishPictureGesture(c.Now(), engine, false)
		}
	})
	// Delay a single tap until a second release can no longer double-tap.
	tap := func(x, y float32) {
		if double == nil {
			single()
			return
		}
		last := p.pictureTap
		cancelTap()
		now := c.Now()
		if !last.at.IsZero() {
			if now.Sub(last.at) <= pictureTapDelay && math.Hypot(float64(x-last.x), float64(y-last.y)) <= pictureTapSpacing {
				double()
				return
			}
			single()
		}
		p.pictureTap = pictureTap{at: now, x: x, y: y}
		stopTap = c.After(pictureTapDelay, func() {
			if !p.pictureTap.at.IsZero() {
				p.pictureTap = pictureTap{}
				if p.pictureInput.mode == picturePending {
					single()
				}
			}
		})
	}
	var update func()
	update = func() {
		cancelHold()
		if p.pictureInput.started.IsZero() {
			return
		}
		delay := p.movePictureGesture(c.Now(), width, height, engine, applyLevel)
		if p.pictureInput.showing() {
			feedback.Set(p.pictureInput)
		}
		if delay > 0 {
			stopHold = c.After(delay, update)
		}
	}
	area.OnPointer(func(e ui.PointerEvent) {
		if e.Button != 0 {
			return
		}
		g := &p.pictureInput
		switch e.Kind {
		case ui.PointerPress:
			if !p.pictureGesturesAvailable() || width <= 0 {
				return
			}
			origin = ui.Point{X: e.X, Y: e.Y}
			now := c.Now()
			*g = pictureGesture{started: now, right: e.X >= width/2, from: p.playbackTarget(p.estimatedMediaPosition(now))}
			update()
		case ui.PointerMove, ui.PointerRelease, ui.PointerCancel:
			if g.started.IsZero() {
				return
			}
			if e.Kind != ui.PointerCancel {
				g.x, g.y = e.X-origin.X, e.Y-origin.Y
				update()
			}
			if e.Kind == ui.PointerMove {
				return
			}
			cancelHold()
			released := e.Kind == ui.PointerRelease
			// A system cancellation can send a final move to (0,0).
			// Discard a pending tap only after a completed drag.
			clicked := released && g.mode == picturePending
			if released && !clicked {
				cancelTap()
			}
			p.finishPictureGesture(c.Now(), engine, released)
			feedback.Set(pictureGesture{})
			if clicked {
				tap(e.X, e.Y)
			}
		}
	})
	return feedback
}

// movePictureGesture returns the delay to the next hold or rewind tick.
func (p *playerState) movePictureGesture(now time.Time, width, height float32, engine picturePlayback, applyLevel func(pictureGestureMode, float64)) time.Duration {
	g := &p.pictureInput
	if g.mode == picturePending {
		if x, y := math.Abs(float64(g.x)), math.Abs(float64(g.y)); max(x, y) >= pictureDragThreshold {
			g.mode = pictureIgnored
			if x > y && p.canSeekPicture() {
				g.mode = pictureScrub
			} else if y >= x && p.levelsReady && height > 0 {
				g.mode, g.startLevel = pictureBrightness, p.levels.Brightness
				if g.right {
					g.mode, g.startLevel = pictureVolume, p.playerVolume()
					if p.levels.DeviceVolume {
						g.startLevel = p.levels.Volume
					}
				}
				g.level = g.startLevel
			}
		} else if p.canSeekPicture() && p.vp.Playing && !p.vp.Ended {
			if wait := pictureHoldDelay - now.Sub(g.started); wait > 0 {
				return wait
			} else if g.right {
				p.reanchorPlayback(now)
				g.mode = pictureFastForward
				engine.SetRate(pictureHoldRate)
			} else {
				// The plugin has no portable reverse playback. Pause and seek
				// backwards from the position at which the hold took effect.
				pos := p.playbackTarget(p.estimatedMediaPosition(now))
				g.mode, g.started, g.from, g.target = pictureRewind, now, pos, pos
				g.next = now.Add(pictureRewindTick)
				engine.Pause()
			}
		}
	}
	switch g.mode {
	case pictureScrub:
		offset := time.Duration(float64(g.x) / float64(width) * float64(pictureSeekSpan))
		g.target = p.playbackTarget(g.from + offset)
	case pictureBrightness, pictureVolume:
		minimum := 0.0
		if g.mode == pictureBrightness {
			minimum = 0.03
		}
		level := min(1, max(minimum, g.startLevel-float64(g.y/height)))
		if level != g.level {
			g.level = level
			applyLevel(g.mode, level)
		}
	case pictureRewind:
		if g.target > 0 && !now.Before(g.next) {
			g.target = p.playbackTarget(g.from - pictureHoldRate*now.Sub(g.started))
			p.seekPlayback(engine, g.target)
			g.next = now.Add(pictureRewindTick)
		}
		if g.target > 0 {
			return g.next.Sub(now)
		}
	}
	return 0
}

func (p *playerState) finishPictureGesture(now time.Time, engine picturePlayback, commit bool) {
	switch p.pictureInput.mode {
	case pictureScrub:
		if commit {
			p.seekPlayback(engine, p.pictureInput.target)
		}
	case pictureFastForward, pictureRewind:
		p.reanchorPlayback(now)
		if !p.vp.Ended && p.vp.Error == "" {
			// Setting a positive rate also resumes the player after rewind.
			if p.pictureInput.mode == pictureRewind && p.playRequested() {
				p.bufferAfter = now.Add(playerStartBufferDelay)
			}
			engine.SetRate(p.rate)
		}
	}
	p.pictureInput = pictureGesture{}
}

func (p *playerState) playbackTarget(pos time.Duration) time.Duration {
	if p.vp.Duration > 0 {
		pos = min(pos, p.vp.Duration)
	}
	return max(pos, 0)
}

func (p *playerState) seekPlayback(engine picturePlayback, pos time.Duration) {
	pos = p.playbackTarget(pos)
	if p.backgroundPaused {
		p.startPos = pos.Seconds()
	}
	now := time.Now()
	if p.bufferAfter.After(now) {
		p.bufferAfter = now.Add(playerStartBufferDelay)
	}
	p.seekPos = pos.Seconds()
	p.anchorPos = pos
	p.anchorAt = now
	p.clockRateAdjust = 1
	p.seeked = true
	p.resumeTarget = 0
	engine.Seek(pos)
}

func (p *playerState) showPictureGesture() {
	g := p.pictureInput
	if g.mode == pictureBrightness || g.mode == pictureVolume {
		showPictureLevel(g)
		return
	}
	var label string
	switch g.mode {
	case pictureScrub:
		seconds := (g.target - g.from).Round(time.Second).Seconds()
		label = fmt.Sprintf("%s · %+.0f 秒", formatClock(g.target), seconds)
	case pictureFastForward:
		label = "2× 快进"
	case pictureRewind:
		label = "2× 快退 · " + formatClock(g.target)
	}
	stageCenter().Children(func() {
		ui.Text(label).Style(s.FontSize(14), s.FontWeight(s.Bold), s.TextColor(colText), s.Padding(8, 14), s.Radius(999), s.Background(s.RGBA(13, 17, 28, 0.8))).PassThrough(true)
	})
}

//go:embed resources/icons/tabler/sun.svg
var pictureSunSVG []byte

//go:embed resources/icons/tabler/brightness-down.svg
var pictureLowSunSVG []byte

//go:embed resources/icons/tabler/volume.svg
var pictureSpeakerSVG []byte

//go:embed resources/icons/tabler/volume-2.svg
var pictureQuietSpeakerSVG []byte

//go:embed resources/icons/tabler/volume-off.svg
var pictureMutedSVG []byte

var (
	pictureSunIcon          = ui.MustParseSVG(pictureSunSVG)
	pictureLowSunIcon       = ui.MustParseSVG(pictureLowSunSVG)
	pictureSpeakerIcon      = ui.MustParseSVG(pictureSpeakerSVG)
	pictureQuietSpeakerIcon = ui.MustParseSVG(pictureQuietSpeakerSVG)
	pictureMutedIcon        = ui.MustParseSVG(pictureMutedSVG)
)

func showPictureLevel(g pictureGesture) {
	level := float32(g.level)
	icon, label := pictureSunIcon, "亮度"
	fill := s.Hex("#cf9050").Mix(s.Hex("#ffe9a4"), level)
	if g.mode == pictureBrightness {
		if level < 0.45 {
			icon = pictureLowSunIcon
		}
	} else {
		icon, label = pictureSpeakerIcon, "音量"
		fill = s.Hex("#81bfff").Mix(s.Hex("#b6a0ff"), level)
		if level == 0 {
			icon = pictureMutedIcon
			fill = s.Hex("#b7bfd1")
		} else if level < 0.55 {
			icon = pictureQuietSpeakerIcon
		}
	}
	const trackWidth float32 = 108
	stageCenter().Children(func() {
		ui.Row().Style(s.Height(44), s.Padding(0, 14), s.Gap(10), s.Align(s.Center), s.Radius(22), s.Background(colPlayerControl)).Label(label).PassThrough(true).Children(func() {
			ui.Icon(icon).Style(s.Width(20), s.Height(20), s.TextColor(colText)).PassThrough(true)
			ui.Box().Style(s.Width(trackWidth), s.Height(5), s.Radius(2.5), s.Background(s.RGBA(255, 255, 255, 0.28)), s.Overflow(s.Clip)).PassThrough(true).Children(func() {
				if level > 0 {
					ui.Box().Style(s.Position(s.Absolute), s.Left(0), s.Top(0), s.Bottom(0), s.Width(trackWidth*level), s.Radius(2.5), s.Background(fill)).PassThrough(true)
				}
			})
		})
	})
}
