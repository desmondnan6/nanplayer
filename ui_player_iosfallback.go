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

// Crash-marker ownership, generation-guarded. The marker file is
// global, but several paths can clear it (15s stable timer, probe
// clear, watchdog, episode finish, failed opens) while a newer P5
// engine may already have armed it again. Each arm bumps the
// generation; a clear carrying an older generation must not wipe
// the newer arm. clearDoviMarker (no generation) is only for
// paths that end the current episode/engine outright.
func (p *playerState) armDoviMarker() uint64 {
	p.doviMarkerGen++
	p.doviMarkerArmed = true
	doviMarkerArm()
	return p.doviMarkerGen
}

func (p *playerState) clearDoviMarker() {
	if !p.doviMarkerArmed {
		return
	}
	p.doviMarkerArmed = false
	p.doviMarkerGen++
	doviMarkerClear()
}

func (p *playerState) clearDoviMarkerGen(gen uint64) {
	if !p.doviMarkerArmed || gen != p.doviMarkerGen {
		return
	}
	p.clearDoviMarker()
}

// engineChannel is which decode route the attached engine is on.
// Confirmed-P5 (dvSoft) and suspect-DV probe engines must never be
// retried into hardware decode: videotoolbox touching a P5 frame
// is the v0.2.45 crash. Every retry route keys off this.
type engineChannel int

const (
	channelNormal   engineChannel = iota
	channelProbe                  // suspect DV: soft probe, not yet cleared
	channelDoviSoft               // confirmed P5: soft-decode channel
)

func (v *mpvVideo) channel() engineChannel {
	switch {
	case v.dvSoft:
		return channelDoviSoft
	case v.probe:
		return channelProbe
	default:
		return channelNormal
	}
}

func playerChannel(player videoEngine) engineChannel {
	type channeler interface{ channel() engineChannel }
	if c, ok := player.(channeler); ok {
		return c.channel()
	}
	return channelNormal
}

// openWatchdogTimeout bounds "正在打开…": no picture, no progress
// and no error within this window means the engine is wedged
// (v0.2.46: after a crash + auto-disabled restore, playback sat
// on a black 正在打开… screen indefinitely — the probe's clear
// path only runs on state notifications, which stop arriving
// when the demuxer stalls, and no other timeout existed).
const openWatchdogTimeout = 12 * time.Second

// openProgress is the per-engine evidence the watchdog judges by.
// It is reset on every attach: p.vp is not (handoff keeps the old
// position/duration on screen), so vp.Ready can be stale-true from
// the previous engine, and Ready also covers Buffering — an
// engine that reported Buffering once and then went silent used
// to pass the watchdog forever. opened means this engine actually
// produced picture (Playing/Paused/Ended, not Buffering);
// progressed means position, download bytes or the cached range
// advanced, or buffering notifications kept arriving into the
// second half of the window (slow network, not wedged).
type openProgress struct {
	ready    bool // this engine reported Ready (incl. Buffering)
	opened   bool // this engine reached Playing/Paused/Ended
	pos      time.Duration
	cacheEnd time.Duration
	bytes    int64
	hasBytes bool

	armedAt     time.Time
	lastNotify  time.Time
	lastAdvance time.Time
}

func (o *openProgress) reset(now time.Time, pos time.Duration, bytes int64, hasBytes bool) {
	*o = openProgress{
		pos: pos, bytes: bytes, hasBytes: hasBytes,
		armedAt: now, lastNotify: now, lastAdvance: now,
	}
}

// rearm starts a fresh window from the current baselines after a
// window that showed progress (or a background deferral).
func (o *openProgress) rearm(now time.Time) {
	o.armedAt = now
	o.lastAdvance = now
}

// sample folds in position/cache/download evidence without
// counting as a notification (the watchdog samples at fire time;
// that sample itself must not look like liveness).
func (o *openProgress) sample(now time.Time, ready, opened bool, pos, cacheEnd time.Duration, bytes int64, hasBytes bool) {
	if ready {
		o.ready = true
	}
	if opened {
		o.opened = true
	}
	if pos > o.pos {
		if pos > o.pos+500*time.Millisecond {
			o.lastAdvance = now
		}
		o.pos = pos
	}
	if cacheEnd > o.cacheEnd {
		if cacheEnd > o.cacheEnd+time.Second {
			o.lastAdvance = now
		}
		o.cacheEnd = cacheEnd
	}
	if hasBytes {
		if !o.hasBytes {
			o.bytes, o.hasBytes = bytes, true
		} else if bytes >= o.bytes+32<<10 {
			// Baseline only moves on a meaningful jump, so a
			// slow-but-real download still crosses it.
			o.bytes = bytes
			o.lastAdvance = now
		}
	}
}

// note is sample plus a state notification from this engine.
func (o *openProgress) note(now time.Time, ready, opened bool, pos, cacheEnd time.Duration, bytes int64, hasBytes bool) {
	o.lastNotify = now
	o.sample(now, ready, opened, pos, cacheEnd, bytes, hasBytes)
}

func (o *openProgress) progressed() bool {
	if o.opened || o.lastAdvance.After(o.armedAt) {
		return true
	}
	// Buffering notifications still arriving in the second half
	// of the window: the demuxer is alive, just slow.
	return o.ready && o.lastNotify.After(o.armedAt.Add(openWatchdogTimeout/2))
}

type watchdogAction int

const (
	watchdogNone  watchdogAction = iota // opened/errored/replaced/closing
	watchdogDefer                       // backgrounded: re-arm on foreground
	watchdogRearm                       // progress: another window
	watchdogFire                        // wedged: retry once, then error
)

// watchdogDecision is the pure decision at timer expiry.
func watchdogDecision(sameEngine, opened, progressed, hasError, closing, backgroundPaused bool) watchdogAction {
	switch {
	case !sameEngine || opened || hasError || closing:
		return watchdogNone
	case backgroundPaused:
		return watchdogDefer
	case progressed:
		return watchdogRearm
	default:
		return watchdogFire
	}
}

// iosSafeVariant is the watchdog retry route for a normal engine:
// hardware decode on the safe gpu renderer, direct (no range
// bridge), small cache.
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

// iosWatchdogVariant is the watchdog retry route per channel.
// A wedged P5/probe engine retries soft-decode on the safe gpu
// renderer — never hardware (P5 frames), never gpu-next again
// (that is the channel that just wedged). The probe retry stays
// a probe so detection still runs and can hand over either way.
func iosWatchdogVariant(ch engineChannel, start time.Duration) mpvVariant {
	switch ch {
	case channelDoviSoft:
		v := iosDoviVariant(start, false)
		v.label, v.noAccel = "看门狗·杜比软解直连", true
		return v
	case channelProbe:
		v := iosProbeVariant(start)
		v.label, v.noAccel = "看门狗·软解探针直连", true
		return v
	default:
		return iosSafeVariant(start)
	}
}

// iosErrorRetries is the startup-error retry list for P5/probe
// engines, replacing the normal ladder whose first entries are
// hardware decode. Bounded, soft-only, direct. The probe's last
// retry keeps probe=true (dovi=false so attach wires both
// handoffs) so a stream that finally opens still gets detected.
func iosErrorRetries(ch engineChannel, start time.Duration, restore bool) []mpvVariant {
	switch ch {
	case channelDoviSoft:
		safe := iosDoviVariant(start, false)
		safe.label, safe.noAccel = "杜比软解·直连", true
		if !restore {
			return []mpvVariant{safe}
		}
		// The gpu-next channel errored; one direct retry of the
		// restore route, then the safe gpu soft route.
		direct := iosDoviVariant(start, true)
		direct.label, direct.noAccel = "杜比P5软解·直连", true
		return []mpvVariant{direct, safe}
	case channelProbe:
		direct := iosProbeVariant(start)
		direct.label, direct.noAccel = "软解探针·直连", true
		last := iosDoviVariant(start, false)
		last.dovi, last.probe, last.noAccel = false, true, true
		last.label = "软解探针·直连2"
		return []mpvVariant{direct, last}
	default:
		return nil
	}
}

// variantNeedsMarker: only the gpu-next restore channel arms the
// crash marker; soft gpu fallbacks must not blame restore.
func variantNeedsMarker(v mpvVariant) bool {
	return v.dovi && v.extra["nanplayer-renderer"] == "gpu-next"
}
