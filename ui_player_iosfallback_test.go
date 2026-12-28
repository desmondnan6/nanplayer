package main

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	mpv "github.com/arixbit/mygo-player"
)

func TestIOSMPVVariants(t *testing.T) {
	auto := iosMPVVariants(decodeAuto, false)
	if len(auto) != 4 || auto[0].hwdec != "" || auto[0].noAccel {
		t.Fatalf("auto ladder: %+v", auto)
	}
	if !auto[1].noAccel || auto[1].hwdec != "" {
		t.Fatalf("second must be 直连 hard decode: %+v", auto[1])
	}
	if auto[2].hwdec != mpv.HWDecNone || !auto[2].noAccel {
		t.Fatalf("third must be soft from open: %+v", auto[2])
	}
	if auto[3].hwdec != mpv.HWDecVideoToolbox {
		t.Fatalf("fourth must be zero-copy: %+v", auto[3])
	}
	live := iosMPVVariants(decodeAuto, true)
	if len(live) != 3 || live[1].hwdec != mpv.HWDecNone {
		t.Fatalf("live ladder must skip accel twin: %+v", live)
	}
	soft := iosMPVVariants(decodeSoftware, false)
	if len(soft) != 2 || soft[0].noAccel || !soft[1].noAccel {
		t.Fatalf("software ladder: %+v", soft)
	}
}

func TestSanitizeMPVText(t *testing.T) {
	got := sanitizeMPVText("Failed to open https://example.com/x.mkv?token=abc123 HTTP 403")
	if strings.Contains(got, "example.com") || strings.Contains(got, "abc123") || !strings.Contains(got, "403") {
		t.Fatalf("sanitize: %q", got)
	}
	if mpvErrorText(nil) != "播放失败，检查网络后重试" {
		t.Fatal("nil error headline")
	}
	if got := mpvErrorText(errors.New("vd: Could not open codec")); !strings.Contains(got, "Could not open codec") {
		t.Fatalf("error headline: %q", got)
	}
}

func TestMPVDiagTail(t *testing.T) {
	d := &mpvDiag{}
	for i := 0; i < 15; i++ {
		d.add("error", "vd", "line https://example.com/a")
	}
	tail := d.tail(3)
	if strings.Count(tail, "\n") != 2 || strings.Contains(tail, "example.com") {
		t.Fatalf("tail: %q", tail)
	}
	var nilDiag *mpvDiag
	if nilDiag.tail(3) != "" {
		t.Fatal("nil diag")
	}
}

func TestIOSDoviVariant(t *testing.T) {
	v := iosDoviVariant(90*time.Second, true)
	if v.hwdec != mpv.HWDecNone || !v.dovi || v.start != 90*time.Second {
		t.Fatalf("dovi variant must soft-decode from open at resume pos: %+v", v)
	}
	if v.extra["tone-mapping"] != "clip" || v.extra["target-trc"] != "srgb" {
		t.Fatalf("dovi variant tone-mapping: %+v", v.extra)
	}
	if v.extra["nanplayer-renderer"] != "gpu-next" {
		t.Fatalf("dovi restore must use gpu-next: %+v", v.extra)
	}
	if off := iosDoviVariant(0, false); off.extra["nanplayer-renderer"] != "gpu" {
		t.Fatalf("restore off must use safe gpu: %+v", off.extra)
	}
	// The normal ladder must never start on the P5 channel.
	for _, variant := range iosMPVVariants(decodeAuto, false) {
		if variant.dovi {
			t.Fatalf("normal ladder leaked dovi variant: %+v", variant)
		}
		// Normal playback must not request gpu-next: it crashed
		// iOS playback in v0.2.43 (openMPV defaults it to gpu).
		if variant.extra["nanplayer-renderer"] == "gpu-next" {
			t.Fatalf("normal ladder leaked gpu-next: %+v", variant)
		}
	}
}

func TestOpenWatchdogDue(t *testing.T) {
	// same, opened, progressed, err, closing, background
	if got := watchdogDecision(true, false, false, false, false, false); got != watchdogFire {
		t.Fatalf("wedged engine must fire, got %v", got)
	}
	for _, tc := range []struct {
		name                                       string
		same, opened, progressed, err, closing, bg bool
		want                                       watchdogAction
	}{
		{"replaced engine", false, false, false, false, false, false, watchdogNone},
		{"already opened", true, true, false, false, false, false, watchdogNone},
		{"already errored", true, false, false, true, false, false, watchdogNone},
		{"closing", true, false, false, false, true, false, watchdogNone},
		{"background paused defers", true, false, false, false, false, true, watchdogDefer},
		{"progress re-arms", true, false, true, false, false, false, watchdogRearm},
		{"opened in background", true, true, false, false, false, true, watchdogNone},
	} {
		if got := watchdogDecision(tc.same, tc.opened, tc.progressed, tc.err, tc.closing, tc.bg); got != tc.want {
			t.Fatalf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
	safe := iosSafeVariant(30 * time.Second)
	if safe.dovi || safe.probe || !safe.noAccel || safe.start != 30*time.Second {
		t.Fatalf("safe variant shape: %+v", safe)
	}
	if safe.extra["nanplayer-renderer"] != "gpu" {
		t.Fatalf("safe variant must use gpu renderer: %+v", safe.extra)
	}
	if openWatchdogTimeout <= 0 || openWatchdogTimeout > 30*time.Second {
		t.Fatalf("watchdog timeout out of range: %v", openWatchdogTimeout)
	}
}

func TestOpenProgressBufferingThenSilence(t *testing.T) {
	t0 := time.Unix(1000, 0)
	var o openProgress
	o.reset(t0, 30*time.Second, 1<<20, true)
	// Buffering (Ready, not opened) once, then silence: at expiry
	// this must read as wedged, not as ready.
	o.note(t0.Add(time.Second), true, false, 30*time.Second, 0, 1<<20, true)
	if o.opened || o.progressed() {
		t.Fatalf("buffering-then-silence must not count as progress: %+v", o)
	}
	// Download progress in the window re-arms instead of firing.
	o.note(t0.Add(8*time.Second), true, false, 30*time.Second, 0, (1<<20)+(64<<10), true)
	if !o.progressed() {
		t.Fatal("download progress must count")
	}
	o.rearm(t0.Add(12 * time.Second))
	if o.progressed() {
		t.Fatal("fresh window must start un-progressed")
	}
	// Position advance counts; cache-range advance counts.
	o.note(t0.Add(14*time.Second), true, false, 32*time.Second, 0, (1<<20)+(64<<10), true)
	if !o.progressed() {
		t.Fatal("position progress must count")
	}
	o.rearm(t0.Add(24 * time.Second))
	o.sample(t0.Add(36*time.Second), true, false, 32*time.Second, 45*time.Second, 0, false)
	if !o.progressed() {
		t.Fatal("cache progress sampled at fire time must count")
	}
	// Buffering notifications arriving in the second half count
	// as slow-network liveness; the fire-time sample must not.
	o.rearm(t0.Add(36 * time.Second))
	o.sample(t0.Add(48*time.Second), true, false, 32*time.Second, 45*time.Second, 0, false)
	if o.progressed() {
		t.Fatal("fire-time sample must not fake liveness")
	}
	o.note(t0.Add(47*time.Second), true, false, 32*time.Second, 45*time.Second, 0, false)
	if !o.progressed() {
		t.Fatal("late buffering notification must count as liveness")
	}
	// Opened is sticky and wins outright.
	o.note(t0.Add(48*time.Second), true, true, 33*time.Second, 45*time.Second, 0, false)
	if !o.opened || !o.progressed() {
		t.Fatal("opened must stick")
	}
}

func TestIOSWatchdogVariantChannels(t *testing.T) {
	normal := iosWatchdogVariant(channelNormal, 10*time.Second)
	if normal.dovi || normal.probe || normal.hwdec == mpv.HWDecNone {
		t.Fatalf("normal watchdog route stays hardware: %+v", normal)
	}
	for _, ch := range []engineChannel{channelDoviSoft, channelProbe} {
		v := iosWatchdogVariant(ch, 10*time.Second)
		if v.hwdec != mpv.HWDecNone || !v.noAccel || v.start != 10*time.Second {
			t.Fatalf("channel %v watchdog route must soft-decode direct: %+v", ch, v)
		}
		if v.extra["nanplayer-renderer"] != "gpu" {
			t.Fatalf("channel %v watchdog route must use gpu, not gpu-next: %+v", ch, v.extra)
		}
		if variantNeedsMarker(v) {
			t.Fatalf("channel %v watchdog route must not arm marker", ch)
		}
	}
	if v := iosWatchdogVariant(channelProbe, 0); !v.probe || v.dovi {
		t.Fatalf("probe watchdog route must stay a probe: %+v", v)
	}
	if v := iosWatchdogVariant(channelDoviSoft, 0); !v.dovi || v.probe {
		t.Fatalf("dovi watchdog route must stay dvSoft: %+v", v)
	}
}

func TestIOSErrorRetriesSoftOnly(t *testing.T) {
	for _, ch := range []engineChannel{channelDoviSoft, channelProbe} {
		for _, restore := range []bool{true, false} {
			retries := iosErrorRetries(ch, 5*time.Second, restore)
			if len(retries) == 0 || len(retries) > 2 {
				t.Fatalf("channel %v restore=%v retries: %+v", ch, restore, retries)
			}
			for _, v := range retries {
				if v.hwdec != mpv.HWDecNone || !v.noAccel || v.start != 5*time.Second {
					t.Fatalf("channel %v retry must soft-decode direct: %+v", ch, v)
				}
			}
		}
	}
	// Restore on: gpu-next direct first (marker), safe gpu second.
	retries := iosErrorRetries(channelDoviSoft, 0, true)
	if !variantNeedsMarker(retries[0]) || variantNeedsMarker(retries[1]) {
		t.Fatalf("dovi retries marker shape: %+v", retries)
	}
	// Restore off: only the safe gpu route, no duplicate.
	if got := iosErrorRetries(channelDoviSoft, 0, false); len(got) != 1 {
		t.Fatalf("dovi retries restore off: %+v", got)
	}
	// Probe retries stay probes so detection still runs.
	for _, v := range iosErrorRetries(channelProbe, 0, true) {
		if !v.probe || v.dovi {
			t.Fatalf("probe retry must stay probe: %+v", v)
		}
	}
	if iosErrorRetries(channelNormal, 0, true) != nil {
		t.Fatal("normal channel keeps the normal ladder")
	}
}

func TestDoviMarkerGenerationGuard(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	p := &playerState{}
	gen1 := p.armDoviMarker()
	if _, err := os.Stat(doviCrashMarkerPath()); err != nil {
		t.Fatalf("marker not armed: %v", err)
	}
	gen2 := p.armDoviMarker() // newer P5 engine re-arms
	p.clearDoviMarkerGen(gen1)
	if _, err := os.Stat(doviCrashMarkerPath()); err != nil {
		t.Fatal("stale generation cleared the newer arm")
	}
	p.clearDoviMarkerGen(gen2)
	if _, err := os.Stat(doviCrashMarkerPath()); !os.IsNotExist(err) {
		t.Fatal("current generation must clear")
	}
	// Unconditional clear with nothing armed is a no-op, and a
	// later arm is not wiped by the old generation.
	p.clearDoviMarker()
	gen3 := p.armDoviMarker()
	p.clearDoviMarkerGen(gen2)
	if _, err := os.Stat(doviCrashMarkerPath()); err != nil {
		t.Fatal("old generation cleared a fresh arm")
	}
	p.clearDoviMarker()
	_ = gen3
	if _, err := os.Stat(doviCrashMarkerPath()); !os.IsNotExist(err) {
		t.Fatal("unconditional clear must remove marker")
	}
}
