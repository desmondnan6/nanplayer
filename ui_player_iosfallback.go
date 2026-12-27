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
	probe   bool          // soft probe: decide P5 before HW ever sees a frame
}

// iosDoviVariant is the iOS P5 channel: software decoding from open
// (never videotoolbox, whose P5 output blue-screens / carries no RPU
// into the renderer) so decoded frames with RPU side data reach the
// libmpv render API, whose gpu-next/libplacebo renderer (mpv master
// Libmpv built in CI) reshapes IPTPQc2 to correct colours.
// iosDoviVariant is the P5 restore channel. v0.2.43 crashed here
// with gpu-next defaults; v0.2.45 keeps gpu-next (only libplacebo
// reshapes IPTPQc2) but removes every heavy/ambiguous stage around
// it: explicit SDR target (the render FBO is 8-bit; no HDR swapchain
// negotiation), clip tone mapping, no peak computation, bilinear
// scaling, no deband/dither/interpolation. A crash-marker file
// (below) auto-disables this channel on the next launch if it
// still crashes, falling back to the safe gpu renderer.
func iosDoviVariant(start time.Duration, restore bool) mpvVariant {
	renderer := "gpu"
	if restore {
		renderer = "gpu-next"
	}
	return mpvVariant{
		label: "杜比P5软解",
		hwdec: mpv.HWDecNone,
		dovi:  true,
		start: start,
		extra: map[string]string{
			"nanplayer-renderer":     renderer,
			"tone-mapping":           "clip",
			"hdr-compute-peak":       "no",
			"target-trc":             "srgb",
			"target-prim":            "bt.709",
			"target-peak":            "100",
			"scale":                  "bilinear",
			"cscale":                 "bilinear",
			"dscale":                 "bilinear",
			"deband":                 "no",
			"dither":                 "no",
			"interpolation":          "no",
			"demuxer-max-bytes":      "64MiB",
			"demuxer-max-back-bytes": "16MiB",
			"cache-secs":             "30",
		},
	}
}

// Crash marker for the gpu-next P5 channel: written before the
// channel opens, cleared once it has played stably. If the app
// dies inside the channel the marker survives; the next launch
// sees it, disables restore and tells the user why.
func doviCrashMarkerPath() string {
	return filepath.Join(os.TempDir(), "nanplayer-dovi-gpunext.marker")
}

func doviMarkerArm() {
	_ = os.WriteFile(doviCrashMarkerPath(), []byte("armed"), 0o600)
}

func doviMarkerClear() { _ = os.Remove(doviCrashMarkerPath()) }

// doviMarkerCrashed reports (and consumes) a leftover marker.
func doviMarkerCrashed() bool {
	if _, err := os.Stat(doviCrashMarkerPath()); err != nil {
		return false
	}
	doviMarkerClear()
	return true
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

// iosProbeVariant: suspect Dolby Vision (no profile in metadata)
// opens software-decoded on the safe gpu renderer. Detection then
// either hands over to the P5 restore channel or, once cleared,
// recreates the normal hardware engine. videotoolbox never touches
// a possible P5 frame (v0.2.45 crashed in HW before detection).
func iosProbeVariant(start time.Duration) mpvVariant {
	return mpvVariant{
		label: "软解探针", hwdec: mpv.HWDecNone, probe: true, start: start,
		extra: map[string]string{
			"nanplayer-renderer": "gpu",
			"demuxer-max-bytes":  "64MiB", "demuxer-max-back-bytes": "16MiB", "cache-secs": "30",
		},
	}
}

// lastMPVDiagTail returns the persisted mpv log tail for the
// settings/failure screens (screenshot-readable after a crash).
func lastMPVDiagTail(n int) string {
	data, err := os.ReadFile(mpvDiagPath())
	if err != nil {
		return ""
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// openWatchdogTimeout bounds "正在打开…": no Ready and no error
// within this window means the engine is wedged (v0.2.46: after a
// crash + auto-disabled restore, playback sat on a black
// 正在打开… screen indefinitely — the probe's clear path only
// runs on state notifications, which stop arriving when the
// demuxer stalls, and no other timeout existed).
const openWatchdogTimeout = 12 * time.Second

// openWatchdogDue is the pure decision: fire only while this exact
// engine is still attached, not ready, error-free and not closing.
func openWatchdogDue(sameEngine, ready, hasError, closing, backgroundPaused bool) bool {
	return sameEngine && !ready && !hasError && !closing && !backgroundPaused
}

// iosSafeVariant is the watchdog retry route: hardware decode on
// the safe gpu renderer, direct (no range bridge), small cache.
func iosSafeVariant(start time.Duration) mpvVariant {
	return mpvVariant{
		label: "看门狗·硬解直连", noAccel: true, start: start,
		extra: map[string]string{
			"nanplayer-renderer":     "gpu",
			"demuxer-max-bytes":      "64MiB",
			"demuxer-max-back-bytes": "16MiB",
			"cache-secs":             "30",
		},
	}
}
