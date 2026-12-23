package main

import (
	"context"
	"embed"
	"fmt"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/danmaku"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
)

//go:embed resources/icons/danmaku/*.png
var danmakuMarkFiles embed.FS

var danmakuPlatformMarks = map[string]ui.ImageSource{
	"B站":   danmakuMark("bilibili.png"),
	"爱奇艺":  danmakuMark("iqiyi.png"),
	"芒果TV": danmakuMark("mango.png"),
	"腾讯视频": danmakuMark("tencent.png"),
	"优酷":   danmakuMark("youku.png"),
}

func danmakuMark(name string) ui.ImageSource {
	data, _ := danmakuMarkFiles.ReadFile("resources/icons/danmaku/" + name)
	image, _ := ui.DecodeImage(data)
	return image
}

func danmakuPlatformMark(name string) {
	if mark := danmakuPlatformMarks[name]; mark != nil {
		ui.Image(func() ui.ImageSource { return mark }).Style(style.Width(24), style.Height(24), style.Radius(5), style.NoShrink(true)).Role(ui.RoleImage).Label(name)
		return
	}
	ui.Text(name).Style(style.FontSize(11), style.TextColor(colAccentLt), style.MaxWidth(44), style.SingleLine(true), style.NoShrink(true))
}

func (p *playerState) danmakuCurrentCard() {
	platform, title := danmakuCandidateLabel(p.dmSource)
	ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Padding(7, 10), style.Background(style.RGBA(255, 255, 255, 0.06)), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.09)), style.Radius(12), style.Margin(0, 0, 6, 0)).Children(func() {
		if platform == "弹幕" {
			iconBox(24, colText, iconDanmaku)
		} else {
			danmakuPlatformMark(platform)
		}
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(4)).Children(func() {
				ui.Text("当前弹幕").Style(style.FontSize(11), style.TextColor(colMuted), style.Grow(1), style.Basis(0), style.MinWidth(0), style.SingleLine(true))
				ui.Text(danmakuCountNumber(len(p.dmRaw))+" 条").Style(style.FontSize(11), style.TextColor(colMuted), style.NoShrink(true))
			})
			danmakuScrollingTitle(title)
		})
	})
}

const (
	danmakuCountPending     = -1
	danmakuCountUnavailable = -2
	danmakuCountWorkers     = 3
)

func (p *playerState) danmakuCandidateCountText(id string) string {
	count, known := p.dmCounts[id]
	if id != "" && id == p.dmSource.ID {
		count, known = len(p.dmRaw), true
	}
	switch {
	case count == danmakuCountUnavailable || id == "":
		return "数量暂不可用"
	case !known || count == danmakuCountPending:
		return "正在统计…"
	default:
		return "弹幕 " + danmakuCountNumber(count)
	}
}

func danmakuCountNumber(count int) string {
	if count >= danmaku.MaxComments {
		return fmt.Sprintf("%d+", count)
	}
	return fmt.Sprint(count)
}

func (p *playerState) rememberDanmakuCount(id string, count int) {
	if p.dmCounts == nil {
		p.dmCounts = make(map[string]int)
	}
	p.dmCounts[id] = count
}

// Search responses contain titles and episode IDs. Load counts for visible
// results with a small concurrency limit, and keep only the counts.
func (s *shell) countDanmakuCandidate(p *playerState, id string) {
	if id == "" || id == p.dmSource.ID || p.dmCounting >= danmakuCountWorkers ||
		p.episodeCtx == nil || p.episodeCtx.Err() != nil || s.svc == nil {
		return
	}
	if _, exists := p.dmCounts[id]; exists {
		return
	}
	p.rememberDanmakuCount(id, danmakuCountPending)
	p.dmCounting++
	episodeCtx := p.episodeCtx
	go logging.Guard("countDanmakuCandidate", func() {
		ctx, cancel := context.WithTimeout(episodeCtx, 30*time.Second)
		defer cancel()
		comments, err := s.svc.DanmakuComments(ctx, id)
		count := len(comments)
		if err != nil {
			count = danmakuCountUnavailable
		}
		s.update(func() {
			if s.player == p && p.episodeCtx == episodeCtx {
				p.dmCounting--
				if p.dmCounts[id] == danmakuCountPending {
					p.rememberDanmakuCount(id, count)
				}
			}
		})
	})
}

func danmakuScrollingTitle(title string) {
	c := ui.Current()
	const fontSize = 12.5
	ui.Show(func() bool { return c.Preferences().ReduceMotion }, func() {
		ui.Text(title).Style(style.Width(style.Fill), style.FontSize(fontSize), style.TextColor(colText))
	}, func() {
		danmakuMarquee(title, fontSize)
	})
}

func danmakuMarquee(title string, fontSize float32) {
	const pause = time.Second
	const speed = 32 // DIPs per second
	box := ui.Box().Style(style.Width(style.Fill), style.Height(18)).Role(ui.RoleGroup).Label(title)
	var start time.Time
	span := ui.Span{Text: title, Style: style.Of(style.FontSize(fontSize), style.TextColor(colText))}
	box.Draw(func(p *ui.Painter, r ui.Rect) {
		layout := p.ShapeText(title, span.Style, 0)
		w, h := layout.Width, layout.Height
		overflow := w - r.W
		var offset float32
		if overflow > 0 && r.W > 0 {
			now := p.Now()
			if start.IsZero() {
				start = now
			}
			travel := time.Duration(float64(overflow) / speed * float64(time.Second))
			period := travel + 2*pause
			elapsed := now.Sub(start) % period
			switch {
			case elapsed < pause:
				p.RepaintAfter(pause - elapsed)
			case elapsed < pause+travel:
				offset = float32((elapsed - pause).Seconds() * speed)
				p.AnimationFrameRate(30)
			default:
				offset = overflow
				p.RepaintAfter(period - elapsed)
			}
		}
		p.Clip(r, 0, func() {
			p.Text(layout, r.X-offset, r.Y+(r.H-h)/2, colText)
		})
	})
}
