package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	mpv "github.com/arixbit/mygo-player"
)

// iOS mpv startup can fail before Ready on 4K HEVC HDR streams
// (videotoolbox-copy + render API, or the network-acceleration range
// bridge on top of our already-proxied loopback URL — mygo-player
// documents NetworkAcceleration as "leave off for already proxied
// sources"). The system player cannot play MKV/P5, so falling back
// to it is a dead end. Instead iOS retries mpv itself with a short
// ordered list of engine variants, each created fresh (decoder set
// at open, never switched mid-stream), and only gives up to the
// system player after every variant failed. Android is untouched.
type mpvVariant struct {
	label   string
	hwdec   mpv.HWDecMode // "" = decode mode's platform default
	noAccel bool
	extra   map[string]string
	start   time.Duration // resume position for engine recreation
	dovi    bool          // Dolby Vision P5 soft-decode channel
}

// iosDoviVariant is the iOS P5 channel: software decoding from open
// (never videotoolbox, whose P5 output blue-screens / carries no RPU
// into the renderer) so decoded frames with RPU side data reach the
// libmpv render API, whose gpu-next/libplacebo renderer (mpv master
// Libmpv built in CI) reshapes IPTPQc2 to correct colours.
func iosDoviVariant(start time.Duration) mpvVariant {
	return mpvVariant{
		label: "杜比P5软解",
		hwdec: mpv.HWDecNone,
		dovi:  true,
		start: start,
		extra: map[string]string{
			// v0.2.43 device evidence: normal HEVC hardware
			// playback was fine, but this P5 soft-decode channel
			// crashed with the mpv-master default gpu-next
			// renderer. Keep the known-good gpu renderer here
			// too until gpu-next + soft P5 frames are proven on
			// device; colours stay unreshaped rather than crash.
			"nanplayer-renderer":     "gpu",
			"tone-mapping":           "bt.2390",
			"hdr-compute-peak":       "no",
			"demuxer-max-bytes":      "64MiB",
			"demuxer-max-back-bytes": "16MiB",
			"cache-secs":             "30",
		},
	}
}

// iosMPVVariants is the retry order for goos=ios. The first entry is
// exactly the pre-v0.2.36 behaviour, so streams that already play
// never see a change. Later entries remove one suspect at a time:
// the range bridge, then hardware decoding, then copy-back.
func iosMPVVariants(mode decodeMode, live bool) []mpvVariant {
	smallCache := map[string]string{
		"demuxer-max-bytes":      "64MiB",
		"demuxer-max-back-bytes": "16MiB",
		"cache-secs":             "30",
	}
	if mode == decodeSoftware {
		return []mpvVariant{
			{label: "软解"},
			{label: "软解·直连", noAccel: true, extra: smallCache},
		}
	}
	variants := []mpvVariant{
		{label: "硬解"},
		{label: "硬解·直连", noAccel: true, extra: smallCache},
		{label: "软解·直连", hwdec: mpv.HWDecNone, noAccel: true, extra: smallCache},
		{label: "硬解零拷贝·直连", hwdec: mpv.HWDecVideoToolbox, noAccel: true, extra: smallCache},
	}
	if live {
		// Live never uses acceleration, so the 直连 twin of the
		// first variant would retry the identical engine.
		variants = append(variants[:1], variants[2:]...)
	}
	return variants
}

// mpvDiag keeps the tail of libmpv's warn/error log for one engine
// so a startup failure can show the real reason instead of a generic
// network message. Lines are sanitized before display.
type mpvDiag struct {
	mu    sync.Mutex
	lines []string
}

// mpvDiagPath is where the iOS mpv log tail is persisted so a
// native crash during playback still leaves evidence the next
// launch can show on the failure screen.
func mpvDiagPath() string {
	return filepath.Join(os.TempDir(), "nanplayer-mpv-diag.log")
}

func (d *mpvDiag) add(level, prefix, text string) {
	line := strings.TrimSpace(prefix + ": " + text)
	if line == ":" || line == "" {
		return
	}
	// Persist sanitized lines as they arrive: a native crash
	// (e.g. in the renderer) kills the process before any
	// failure UI can show the in-memory tail.
	if f, err := os.OpenFile(mpvDiagPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		if st, err := f.Stat(); err == nil && st.Size() > 64<<10 {
			_ = f.Truncate(0)
			_, _ = f.Seek(0, 0)
		}
		_, _ = f.WriteString(sanitizeMPVText(line) + "\n")
		_ = f.Close()
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.lines = append(d.lines, line)
	if len(d.lines) > 12 {
		d.lines = d.lines[len(d.lines)-12:]
	}
}

// tail returns the last n sanitized log lines, oldest first.
func (d *mpvDiag) tail(n int) string {
	if d == nil {
		return ""
	}
	d.mu.Lock()
	lines := append([]string(nil), d.lines...)
	d.mu.Unlock()
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	for i, line := range lines {
		lines[i] = sanitizeMPVText(line)
	}
	return strings.Join(lines, "\n")
}

var (
	mpvURLPattern   = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://\S+`)
	mpvTokenPattern = regexp.MustCompile(`(?i)\b(api[_-]?key|token|password|authorization|cookie)=?\S*`)
)

// sanitizeMPVText strips URLs and credential-looking fragments from
// mpv errors/logs before they reach the screen. The diagnostic value
// (codec, decoder, HTTP status, file format) survives.
func sanitizeMPVText(s string) string {
	s = mpvURLPattern.ReplaceAllString(s, "<url>")
	s = mpvTokenPattern.ReplaceAllString(s, "$1=<hidden>")
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 220 {
		s = s[:220] + "…"
	}
	return s
}

// mpvErrorText is the failure headline: generic advice plus the
// sanitized real error when libmpv reported one.
func mpvErrorText(err error) string {
	if err == nil {
		return "播放失败，检查网络后重试"
	}
	detail := sanitizeMPVText(err.Error())
	if detail == "" || detail == "<url>" {
		return "播放失败，检查网络后重试"
	}
	return "播放失败：" + detail
}
