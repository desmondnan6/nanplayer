package main

import (
	"math"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/danmaku"
	"github.com/egoist/mygo/plugins/videoplayer"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// How far a playing clock may run ahead of the last player report.
// Reports arrive a few times a second; beyond this the picture is
// stalled and danmaku should wait with it.
const danmakuClockLead = 1500 * time.Millisecond

const (
	// Small drift below the deadband is absorbed silently without rate trim
	// so jittery native position reports never jerk scrolling text.
	danmakuClockDeadband = 25 * time.Millisecond
	// Larger jumps (seeks, stream discontinuities) snap immediately.
	danmakuClockSnapThreshold = 400 * time.Millisecond

	// dmLayoutCap bounds retained shaped layouts (with stroke metadata).
	// A layout is a few hundred bytes; active comments stay cached while
	// glyphs themselves live in mygo's shared GPU mask atlas.
	dmLayoutCap = 256

	// dmStrokeWidthDIP is centered on the glyph outline and painted under
	// the fill, producing a crisp 1 DIP outline in all directions.
	dmStrokeWidthDIP    float32 = 2
	dmStrokeAlphaFactor float32 = 0.85
)

type dmLayoutEntry struct {
	layout *ui.TextLayout
	spans  []ui.Span
	width  float32
	gen    uint32
}

func danmakuOpacityByte(opacity float32) uint8 {
	return uint8(min(max(opacity, 0), 1) * 255)
}

// setPlaybackRate keeps the interpolated clock continuous: the
// anchor becomes "where we are now", then the new rate applies.
func (p *playerState) setPlaybackRate(rate float64) {
	p.reanchorPlayback(time.Now())
	p.rate = rate
}

func (p *playerState) reanchorPlayback(now time.Time) {
	p.anchorPos = p.estimatedMediaPosition(now)
	p.anchorAt = now
	p.clockRateAdjust = 1
}

// syncPlaybackClock phase-locks the interpolated danmaku clock to periodic
// player state reports without backward steps or visible jumps.
// It returns true when the clock jumped (start/resume/seek) and callers
// should wake up any sleeping danmaku timer immediately.
func (p *playerState) syncPlaybackClock(prev, st videoplayer.State, now time.Time) bool {
	if !st.Playing {
		p.anchorPos = st.Position
		p.anchorAt = now
		p.clockRateAdjust = 1
		return false
	}
	if p.anchorAt.IsZero() || !prev.Playing {
		p.anchorPos = st.Position
		p.anchorAt = now
		p.clockRateAdjust = 1
		return true
	}
	if st.Position == prev.Position {
		// Playback appears stalled; keep anchorAt so danmakuClockLead caps extrapolation.
		p.clockRateAdjust = 1
		return false
	}
	cur := p.estimatedMediaPosition(now)
	drift := st.Position - cur
	if drift > danmakuClockSnapThreshold || drift < -danmakuClockSnapThreshold {
		p.anchorPos = st.Position
		p.anchorAt = now
		p.clockRateAdjust = 1
		return true
	}
	// Re-anchor monotonically at cur (zero step, never triggers Screen.Frame reset)
	// and gently trim speed to pull drift back to zero over ~1 second.
	p.anchorPos = cur
	p.anchorAt = now
	if drift > -danmakuClockDeadband && drift < danmakuClockDeadband {
		p.clockRateAdjust = 1
	} else {
		p.clockRateAdjust = min(max(1+drift.Seconds()*0.8, 0.85), 1.15)
	}
	return false
}

// estimatedMediaPosition is the video clock at now. While playing
// it advances from the last player report, so danmaku moves every
// frame instead of jumping when the next report arrives.
func (p *playerState) estimatedMediaPosition(now time.Time) time.Duration {
	if !p.vp.Playing || p.anchorAt.IsZero() {
		return p.vp.Position
	}
	rate := p.effectivePlaybackRate()
	if p.clockRateAdjust > 0 {
		rate *= p.clockRateAdjust
	}
	if rate < 0.1 {
		rate = 0.1
	}
	elapsed := time.Duration(float64(now.Sub(p.anchorAt)) * rate)
	if elapsed < 0 {
		return p.anchorPos
	}
	if elapsed > danmakuClockLead {
		elapsed = danmakuClockLead
	}
	return p.anchorPos + elapsed
}

func (p *playerState) measureFn() func(string) float32 {
	if p.dmMeasureFn == nil {
		p.dmMeasureFn = p.measureDanmaku
	}
	return p.dmMeasureFn
}

// measureDanmaku is the Screen.Frame width callback. It shapes each comment
// once with its stroke span and caches the TextLayout so paintDanmaku draws
// the same layout without shaping a second time.
func (p *playerState) measureDanmaku(text string) float32 {
	op := p.dmMeasureOp
	if op == 0 {
		op = danmakuOpacityByte(float32(danmakuDefaultOpacity))
	}
	entry := p.danmakuLayout(text, p.dmMeasureSize, op)
	if entry == nil {
		return 0
	}
	return entry.width
}

func (p *playerState) danmakuLayout(text string, size float32, op uint8) *dmLayoutEntry {
	if text == "" || size <= 0 {
		return nil
	}
	if p.dmLayouts == nil || p.dmLayoutSize != size || p.dmLayoutOp != op {
		p.dmLayouts = make(map[string]*dmLayoutEntry, 64)
		p.dmLayoutSize = size
		p.dmLayoutOp = op
	}
	if entry, ok := p.dmLayouts[text]; ok {
		entry.gen = p.dmLayoutGen
		return entry
	}
	outlineAlpha := (float32(op) / 255) * dmStrokeAlphaFactor
	stroke := ui.TextStroke(dmStrokeWidthDIP, s.RGBA(0, 0, 0, outlineAlpha))
	spans := []ui.Span{{Text: text, Style: stroke}}
	layout := ui.ShapeRichText(spans, s.FontSize(size), 0)
	w := layout.Width
	if w <= 0 || math.IsNaN(float64(w)) || math.IsInf(float64(w), 0) {
		return nil
	}
	entry := &dmLayoutEntry{
		layout: layout,
		spans:  spans,
		width:  w,
		gen:    p.dmLayoutGen,
	}
	p.dmLayouts[text] = entry
	return entry
}

// paintDanmaku renders visible comments directly through mygo's shared GPU
// glyph atlas with native stroked glyphs. All comments merge into a single
// instanced GPU draw batch with zero offscreen Canvas/FBO allocations, zero
// render-pass switches, and per-rune outline/fill reuse across comments.
func (p *playerState) paintDanmaku(paint *ui.Painter, area ui.Rect, sprites []danmaku.Sprite, size, opacity float32) {
	if len(sprites) == 0 || opacity <= 0 || size <= 0 {
		return
	}
	scale := paint.Scale()
	if scale < 1 {
		scale = 1
	}
	invScale := 1 / scale
	op := danmakuOpacityByte(opacity)
	p.dmLayoutGen++
	if p.dmLayoutGen == 0 {
		p.dmLayoutGen = 1
	}
	lineH := size * 1.4
	minX, maxX := area.X-dmStrokeWidthDIP, area.X+area.W+dmStrokeWidthDIP
	minY, maxY := area.Y-dmStrokeWidthDIP, area.Y+area.H+dmStrokeWidthDIP
	paint.Clip(area, 0, func() {
		for i := range sprites {
			sp := &sprites[i]
			x := area.X + sp.X
			y := area.Y + sp.Y
			if x+sp.Width < minX || x > maxX || y+lineH < minY || y > maxY {
				continue
			}
			entry := p.danmakuLayout(sp.Text, size, op)
			if entry == nil {
				continue
			}
			// Snap to whole device pixels so each scrolling glyph keeps a
			// constant subpixel phase across frames (4x less atlas churn, no shimmer).
			sx := float32(math.Round(float64(x*scale))) * invScale
			sy := float32(math.Round(float64(y*scale))) * invScale
			fill := s.RGBA(uint8(sp.Color>>16), uint8(sp.Color>>8), uint8(sp.Color), opacity)
			paint.TextSpans(entry.layout, entry.spans, sx, sy, fill)
		}
	})
	if len(p.dmLayouts) <= dmLayoutCap {
		return
	}
	for k, entry := range p.dmLayouts {
		if entry.gen != p.dmLayoutGen {
			delete(p.dmLayouts, k)
		}
	}
}
