package main

import (
	"errors"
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
	if !openWatchdogDue(true, false, false, false, false) {
		t.Fatal("wedged engine must fire watchdog")
	}
	for _, tc := range []struct {
		name                              string
		same, ready, err, closing, bgPaus bool
	}{
		{"replaced engine", false, false, false, false, false},
		{"already ready", true, true, false, false, false},
		{"already errored", true, false, true, false, false},
		{"closing", true, false, false, true, false},
		{"background paused", true, false, false, false, true},
	} {
		if openWatchdogDue(tc.same, tc.ready, tc.err, tc.closing, tc.bgPaus) {
			t.Fatalf("%s must not fire watchdog", tc.name)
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
