package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
)

// streamInfoText formats the bottom-left stream line, SenPlayer
// style: "HW HEVC HDR 2160P 24FPS 68.1mbps". Unknown fields are
// skipped, never invented.
func streamInfoText(hw bool, knownHW bool, codec string, hdr bool, height int, fps float64, bitrate int64) string {
	var parts []string
	if knownHW {
		if hw {
			parts = append(parts, "HW")
		} else {
			parts = append(parts, "SW")
		}
	}
	if codec != "" {
		parts = append(parts, shortCodecName(codec))
	}
	if hdr {
		parts = append(parts, "HDR")
	}
	if height > 0 {
		parts = append(parts, fmt.Sprintf("%dP", height))
	}
	if fps > 0 {
		parts = append(parts, fmt.Sprintf("%dFPS", int(fps+0.5)))
	}
	if bitrate > 0 {
		parts = append(parts, fmt.Sprintf("%.1fmbps", float64(bitrate)/1e6))
	}
	return strings.Join(parts, " ")
}

// shortCodecName reduces mpv's verbose codec description
// ("h265 / hevc (high efficiency video coding)") to the SenPlayer
// short form ("HEVC"). Server-reported names ("hevc", "h264")
// pass through uppercased.
func shortCodecName(codec string) string {
	lower := strings.ToLower(codec)
	switch {
	case strings.Contains(lower, "hevc") || strings.Contains(lower, "h265") || strings.Contains(lower, "h.265"):
		return "HEVC"
	case strings.Contains(lower, "avc") || strings.Contains(lower, "h264") || strings.Contains(lower, "h.264"):
		return "H264"
	case strings.Contains(lower, "av1"):
		return "AV1"
	case strings.Contains(lower, "vp9"):
		return "VP9"
	case strings.Contains(lower, "vp8"):
		return "VP8"
	case strings.Contains(lower, "mpeg4") || strings.Contains(lower, "mpeg-4"):
		return "MPEG4"
	case strings.Contains(lower, "mpeg2") || strings.Contains(lower, "mpeg-2"):
		return "MPEG2"
	}
	// Unknown codec: first token only, no parenthetical expansion.
	name := strings.FieldsFunc(lower, func(r rune) bool {
		return r == ' ' || r == '/' || r == '(' || r == ','
	})
	if len(name) == 0 {
		return strings.ToUpper(codec)
	}
	return strings.ToUpper(strings.ReplaceAll(name[0], ".", ""))
}

// streamInfoLabel is the current stream line, refreshed at most
// every two seconds. mpv Stats is the source of truth; before it
// reports (or on the system player) the chosen media version's
// server-reported video stream stands in, without an HW/SW claim
// for the system player.
func (p *playerState) streamInfo() string {
	now := time.Now()
	if p.streamInfoLabel != "" && now.Sub(p.streamInfoAt) < 2*time.Second {
		return p.streamInfoLabel
	}
	label := ""
	if v := p.mpv(); v != nil {
		if stats, err := v.Stats(); err == nil && (stats.VideoCodec != "" || stats.VideoHeight > 0) {
			hw := stats.HWDec != "" && stats.HWDec != "no"
			label = streamInfoText(hw, true, stats.VideoCodec, stats.HDR,
				stats.VideoHeight, stats.VideoFPS, stats.VideoBitrate)
		} else if cur := v.Snapshot().CurrentHWDec; cur != "" {
			label = streamInfoText(cur != "no", true, "", false, p.vp.Height, 0, 0)
		}
	}
	if label == "" && p.opened != nil {
		for _, src := range p.opened.MediaVersions {
			if src.ID != p.opened.MediaSourceID {
				continue
			}
			for _, st := range src.Streams {
				if st.Kind != "video" {
					continue
				}
				hdr := st.VideoRange != "" && !strings.EqualFold(st.VideoRange, "SDR")
				label = streamInfoText(p.decodeMode != decodeSoftware, p.mpv() != nil,
					st.Codec, hdr, st.Height, st.FrameRate, st.BitRate)
				break
			}
		}
	}
	if label == "" && p.vp.Height > 0 {
		label = streamInfoText(false, false, "", false, p.vp.Height, 0, 0)
	}
	p.streamInfoLabel, p.streamInfoAt = label, now
	return label
}

// playerStreamInfo overlays the stream line at the bottom-left,
// above the transport bar (fullscreen; portrait keeps the badge).
func (s *shell) playerStreamInfo(p *playerState) {
	label := p.streamInfo()
	if label == "" {
		return
	}
	c := ui.Current()
	insets := c.SafeArea().Get()
	tick := ui.NewSignal(struct{}{})
	ui.Dynamic(func() {
		tick.Get()
		if p.vp.Playing {
			ui.OnCleanup(c.After(2*time.Second, tick.Notify))
		}
		ui.Text(p.streamInfo()).Style(style.FontSize(12), style.FontWeight(style.Bold),
			style.TextColor(colText), ui.TextShadow(0, 1, 4, colTextSh),
			style.Position(style.Absolute), style.Left(insets.Left+16),
			style.Bottom(insets.Bottom+84)).PassThrough(true)
	})
}

// downloadSpeedLabel samples the proxy byte counter for the top
// status row; empty until a second sample exists.
func (p *playerState) downloadSpeedLabel() string {
	if p.opened == nil {
		return ""
	}
	bytes, ok := p.opened.BytesDownloaded()
	if !ok {
		return ""
	}
	p.speedSample.update(time.Now(), bytes)
	return p.speedSample.label
}

// playerStatusRow is the fullscreen top line: clock and download
// speed on the left, title centered, battery on the right when the
// platform reports it (Level < 0 hides it; nothing is invented).
func (s *shell) playerStatusRow(p *playerState) {
	c := ui.Current()
	tick := ui.NewSignal(struct{}{})
	s.refreshBattery(p)
	ui.Dynamic(func() {
		tick.Get()
		if p.vp.Playing {
			ui.OnCleanup(c.After(time.Second, tick.Notify))
		}
		left := time.Now().Format("15:04")
		if speed := p.downloadSpeedLabel(); speed != "" {
			left += "  " + speed
		}
		battery := p.batteryLabel
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(10)).PassThrough(true).Children(func() {
			ui.Text(left).Style(style.FontSize(12), style.FontWeight(style.Bold), style.TextColor(colText),
				ui.TextShadow(0, 1, 4, colTextSh), style.NoShrink(true))
			ui.Text(p.displayTitle()).Style(style.FontSize(13), style.FontWeight(style.Bold), style.TextColor(colText),
				ui.TextShadow(0, 1, 4, colTextSh), style.Grow(1), style.Basis(0), style.MinWidth(0),
				style.SingleLine(true), style.MaxLines(1), style.TextAlign(style.Center))
			if battery != "" {
				ui.Text(battery).Style(style.FontSize(12), style.FontWeight(style.Bold), style.TextColor(colText),
					ui.TextShadow(0, 1, 4, colTextSh), style.NoShrink(true))
			}
		})
	})
}

// versionStreamOf returns the chosen version, for playlist cards.
func (p *playerState) chosenVersion() (mediaserver.MediaSourceInfo, bool) {
	if p.opened == nil {
		return mediaserver.MediaSourceInfo{}, false
	}
	for _, src := range p.opened.MediaVersions {
		if src.ID == p.opened.MediaSourceID {
			return src, true
		}
	}
	return mediaserver.MediaSourceInfo{}, false
}

// batteryStatus reads the platform battery; a var so the async
// refresh below is the only caller (Battery blocks on the main
// loop, so it must never run inside render).
var batteryStatus = func() (level float64, charging bool) {
	b := mygo.Power.Battery()
	return b.Level, b.Charging
}

// refreshBattery updates the cached battery label at most every
// 30s, off the render path. Unknown level (desktop) stays empty.
func (s *shell) refreshBattery(p *playerState) {
	if p.batteryBusy || time.Since(p.batteryAt) < 30*time.Second {
		return
	}
	p.batteryBusy = true
	p.batteryAt = time.Now()
	go func() {
		level, charging := batteryStatus()
		label := ""
		if level >= 0 {
			label = fmt.Sprintf("%d%%", int(level*100+0.5))
			if charging {
				label += " ⚡"
			}
		}
		s.update(func() {
			p.batteryLabel = label
			p.batteryBusy = false
		})
	}()
}
