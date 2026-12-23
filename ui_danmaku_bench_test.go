package main

import (
	"fmt"
	"math"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/videoplayer"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/danmaku"
)

// BenchmarkDanmakuPaint compares steady-state frames across:
//   - legacy: 5 TextLayout draws per comment (4-way outline + fill)
//   - canvas: per-comment offscreen Canvas stamp blit (previous implementation)
//   - stroked: single-batch native stroked glyphs (current implementation)
func BenchmarkDanmakuPaint(b *testing.B) {
	b.Run("empty", func(b *testing.B) {
		benchDanmakuPaint(b, 0, benchModeStroked)
	})
	for _, n := range []int{36, 120} {
		b.Run(fmt.Sprintf("legacy/%d", n), func(b *testing.B) {
			benchDanmakuPaint(b, n, benchModeLegacy)
		})
		b.Run(fmt.Sprintf("canvas/%d", n), func(b *testing.B) {
			benchDanmakuPaint(b, n, benchModeCanvas)
		})
		b.Run(fmt.Sprintf("stroked/%d", n), func(b *testing.B) {
			benchDanmakuPaint(b, n, benchModeStroked)
		})
	}
}

// BenchmarkDanmakuStreaming measures realistic playback where new comments
// continuously enter the screen (the workload that caused per-comment Canvas
// FBO/atlas creation stalls on mobile GPUs).
func BenchmarkDanmakuStreaming(b *testing.B) {
	for _, tc := range []struct {
		name string
		mode int
	}{
		{"canvas", benchModeCanvas},
		{"stroked", benchModeStroked},
	} {
		b.Run(tc.name, func(b *testing.B) {
			benchDanmakuStreaming(b, tc.mode)
		})
	}
}

const (
	benchModeStroked = iota
	benchModeLegacy
	benchModeCanvas
)

type benchCanvasStamp struct {
	canvas *ui.Canvas
	w, h   float32
	gen    uint32
}

func benchDanmakuPaint(b *testing.B, n int, mode int) {
	p := benchPlayer(n)
	area := ui.Rect{W: 800, H: 700}
	layouts := map[string]*ui.TextLayout{}
	stamps := map[string]*benchCanvasStamp{}
	var stampGen uint32
	var tick int
	var paintNs int64
	var paints int
	var shown int
	view := func() {
		ui.Box().Style(s.Width(800), s.Height(700)).Draw(func(paint *ui.Painter, _ ui.Rect) {
			paint.RepaintNext()
			at := time.Duration(tick%30) * 16 * time.Millisecond
			p.dmMeasureSize = 22
			p.dmMeasureOp = danmakuOpacityByte(0.85)
			sprites := p.dmScreen.Frame(time.Second+at, area.W, area.H, 22, 1, p.measureFn())
			shown = len(sprites)
			t0 := time.Now()
			switch mode {
			case benchModeLegacy:
				benchLegacyDanmaku(paint, area, sprites, layouts, 22, 0.85)
			case benchModeCanvas:
				stampGen++
				benchCanvasDanmaku(paint, area, sprites, stamps, stampGen, 22, 0.85)
			default:
				p.paintDanmaku(paint, area, sprites, 22, 0.85)
			}
			paintNs += time.Since(t0).Nanoseconds()
			paints++
		})
	}
	tt := ui.NewTester(view, 800, 700)
	for range 3 {
		tick++
		tt.Frame()
	}
	paintNs, paints = 0, 0
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		tick++
		tt.Frame()
	}
	if paints > 0 {
		b.ReportMetric(float64(paintNs)/float64(paints), "paint-ns")
	}
	b.ReportMetric(float64(shown), "sprites")
}

func benchDanmakuStreaming(b *testing.B, mode int) {
	const total = 4000
	phrases := []string{
		"前方高能预警！", "哈哈哈笑死我了", "这一段太精彩了", "名场面打卡",
		"细节拉满绝了", "演技在线真好看", "弹幕护体6666", "配乐太燃了！",
	}
	comments := make([]danmaku.Comment, total)
	for i := range comments {
		comments[i] = danmaku.Comment{
			Time:  time.Duration(i) * 40 * time.Millisecond,
			Mode:  1,
			Color: 0xffffff,
			Text:  fmt.Sprintf("%s#%d", phrases[i%len(phrases)], i),
		}
	}
	p := &playerState{
		rate: 1,
		vp:   videoplayer.State{Ready: true, Playing: true, Width: 1280, Height: 720},
	}
	p.dmScreen.SetDensity(12, 12)
	p.dmScreen.Reset(comments)

	area := ui.Rect{W: 800, H: 400}
	stamps := map[string]*benchCanvasStamp{}
	var stampGen uint32
	var tick int
	var paintNs int64
	var paints int
	view := func() {
		ui.Box().Style(s.Width(800), s.Height(400)).Draw(func(paint *ui.Painter, _ ui.Rect) {
			paint.RepaintNext()
			at := time.Duration(tick%3500) * 16 * time.Millisecond
			p.dmMeasureSize = 22
			p.dmMeasureOp = danmakuOpacityByte(0.85)
			sprites := p.dmScreen.Frame(at, area.W, area.H, 22, 1, p.measureFn())
			t0 := time.Now()
			if mode == benchModeCanvas {
				stampGen++
				benchCanvasDanmaku(paint, area, sprites, stamps, stampGen, 22, 0.85)
			} else {
				p.paintDanmaku(paint, area, sprites, 22, 0.85)
			}
			paintNs += time.Since(t0).Nanoseconds()
			paints++
		})
	}
	tt := ui.NewTester(view, 800, 400)
	for range 10 {
		tick++
		tt.Frame()
	}
	paintNs, paints = 0, 0
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		tick++
		tt.Frame()
	}
	if paints > 0 {
		b.ReportMetric(float64(paintNs)/float64(paints), "paint-ns")
	}
}

func benchPlayer(n int) *playerState {
	comments := make([]danmaku.Comment, n)
	for i := range comments {
		comments[i] = danmaku.Comment{
			Time:  time.Duration(i%2) * time.Second,
			Mode:  1,
			Color: 0xffffff,
			Text:  fmt.Sprintf("前方高能弹幕%04d", i),
		}
	}
	p := &playerState{
		rate: 1,
		vp:   videoplayer.State{Ready: true, Playing: true, Width: 1280, Height: 720},
	}
	p.dmScreen.SetDensity(n, 8)
	p.dmScreen.Reset(comments)
	return p
}

func benchLegacyDanmaku(paint *ui.Painter, area ui.Rect, sprites []danmaku.Sprite, layouts map[string]*ui.TextLayout, size, opacity float32) {
	outline := s.RGBA(0, 0, 0, opacity*0.85)
	paint.Clip(area, 0, func() {
		for i := range sprites {
			sp := &sprites[i]
			layout := layouts[sp.Text]
			if layout == nil {
				layout = ui.ShapeText(sp.Text, s.FontSize(size), 0)
				layouts[sp.Text] = layout
			}
			color := s.RGBA(uint8(sp.Color>>16), uint8(sp.Color>>8), uint8(sp.Color), opacity)
			x, y := area.X+sp.X, area.Y+sp.Y
			paint.Text(layout, x-1, y, outline)
			paint.Text(layout, x+1, y, outline)
			paint.Text(layout, x, y-1, outline)
			paint.Text(layout, x, y+1, outline)
			paint.Text(layout, x, y, color)
		}
	})
}

func benchCanvasDanmaku(paint *ui.Painter, area ui.Rect, sprites []danmaku.Sprite, stamps map[string]*benchCanvasStamp, gen uint32, size, opacity float32) {
	scale := max(paint.Scale(), 1)
	const padDIP float32 = 2
	paint.Clip(area, 0, func() {
		for i := range sprites {
			sp := &sprites[i]
			st := stamps[sp.Text]
			if st == nil {
				layout := ui.ShapeText(sp.Text, s.FontSize(size*scale), 0)
				tw, th := layout.Width, layout.Height
				pad := padDIP * scale
				pw, ph := int(math.Ceil(float64(tw+pad*2))), int(math.Ceil(float64(th+pad*2)))
				if pw < 1 || ph < 1 || pw > 4096 || ph > 512 {
					continue
				}
				cv := ui.NewCanvas(pw, ph)
				outline := s.RGBA(0, 0, 0, opacity*0.85)
				fill := s.RGBA(uint8(sp.Color>>16), uint8(sp.Color>>8), uint8(sp.Color), opacity)
				cv.Draw(paint, func(cp *ui.Painter) {
					cp.Text(layout, pad-scale, pad, outline)
					cp.Text(layout, pad+scale, pad, outline)
					cp.Text(layout, pad, pad-scale, outline)
					cp.Text(layout, pad, pad+scale, outline)
					cp.Text(layout, pad, pad, fill)
				})
				st = &benchCanvasStamp{canvas: cv, w: float32(pw) / scale, h: float32(ph) / scale, gen: gen}
				stamps[sp.Text] = st
			} else {
				st.gen = gen
			}
			x, y := area.X+sp.X-padDIP, area.Y+sp.Y-padDIP
			paint.ImageRegion(st.canvas.Bitmap(), ui.Rect{}, ui.Rect{X: x, Y: y, W: st.w, H: st.h}, ui.ImageOptions{})
		}
	})
	if len(stamps) > 96 {
		for k, st := range stamps {
			if st.gen != gen {
				delete(stamps, k)
			}
		}
	}
}
