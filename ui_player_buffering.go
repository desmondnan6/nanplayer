package main

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/plugins/videoplayer"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const (
	playerStartBufferDelay = 500 * time.Millisecond
	playerStallBufferDelay = 1500 * time.Millisecond
	bufferSpeedInterval    = time.Second
)

type bufferDownloadSample struct {
	at    time.Time
	bytes int64
	label string
}

func (s *bufferDownloadSample) update(now time.Time, downloaded int64) time.Duration {
	if s.at.IsZero() || downloaded < s.bytes {
		*s = bufferDownloadSample{at: now, bytes: downloaded}
		return bufferSpeedInterval
	}
	elapsed := now.Sub(s.at)
	if elapsed < bufferSpeedInterval {
		return bufferSpeedInterval - elapsed
	}
	bytesPerSecond := float64(downloaded-s.bytes) / elapsed.Seconds()
	s.label = formatBufferSpeed(bytesPerSecond)
	s.at, s.bytes = now, downloaded
	return bufferSpeedInterval
}

func formatBufferSpeed(bytesPerSecond float64) string {
	switch {
	case bytesPerSecond < 1_000:
		return fmt.Sprintf("%.0f B/s", bytesPerSecond)
	case bytesPerSecond < 1_000_000:
		return fmt.Sprintf("%.1f KB/s", bytesPerSecond/1_000)
	default:
		return fmt.Sprintf("%.1f MB/s", bytesPerSecond/1_000_000)
	}
}

func (p *playerState) playRequested() bool {
	return !p.bufferAfter.IsZero()
}

func (p *playerState) updatePlaybackProgress(st videoplayer.State, now time.Time) {
	// MyGo reports position but has no buffering flag. A stall may leave
	// Playing true or false, so keep the play request until pause or end.
	if st.Ended || st.Error != "" {
		p.bufferAfter = time.Time{}
	} else if p.playRequested() && st.Playing && st.Position != p.vp.Position {
		p.bufferAfter = now.Add(playerStallBufferDelay)
	}
	p.vp = st
}

func (p *playerState) showBuffering(refresh func()) bool {
	c := ui.Current()
	if !p.playRequested() || c.WindowHidden().Get() {
		p.bufferSpeed = bufferDownloadSample{}
		return false
	}
	if delay := p.bufferAfter.Sub(c.Now()); delay > 0 {
		p.bufferSpeed = bufferDownloadSample{}
		// A stalled native player can stop issuing state callbacks.
		ui.OnCleanup(c.After(delay, refresh))
		return false
	}
	speed := ""
	if bytes, ok := p.opened.BytesDownloaded(); ok {
		ui.OnCleanup(c.After(p.bufferSpeed.update(c.Now(), bytes), refresh))
		speed = p.bufferSpeed.label
	}
	const ringSize = 24
	reduceMotion := c.Preferences().ReduceMotion
	stageCenter().Children(func() {
		ui.Box().Style(style.Width(ringSize), style.Height(ringSize)).Role(ui.RoleProgress).Label("视频缓冲").PassThrough(true).
			Draw(func(paint *ui.Painter, r ui.Rect) {
				const turn = 900 * time.Millisecond
				angle := float32(0)
				if !reduceMotion {
					angle = 360 * float32(paint.Now().UnixNano()%int64(turn)) / float32(turn)
					paint.RepaintAfter(time.Second / 30)
				}
				white := style.RGB(255, 255, 255)
				var ring ui.Path
				ring.Circle(r.X+r.W/2, r.Y+r.H/2, ringSize/2-1)
				paint.StrokePath(&ring, 3, style.RGBA(0, 0, 0, 0.45))
				paint.StrokePathConicGradient(&ring, 2, ui.ConicGradient{
					Angle: angle,
					Stops: []ui.GradientStop{{Color: white}, {Color: white, At: 0.25}, {Color: white.Alpha(0.22), At: 0.25}},
				})
			})
	})
	if speed != "" {
		// Keep the ring centered while putting the speed 7 points below it.
		stageCenter().Style(style.Padding(ringSize+14+14, 0, 0, 0)).Children(func() {
			ui.Text(speed).Style(style.FontSize(11), style.FixedLineHeight(14), style.TextColor(style.RGB(255, 255, 255)), ui.TextShadow(0, 1, 3, style.RGBA(0, 0, 0, 0.85))).PassThrough(true)
		})
	}
	return true
}
