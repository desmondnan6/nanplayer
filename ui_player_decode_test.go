package main

import (
	"testing"
	"time"

	mpv "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/videoplayer"

	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/playback"
)

func TestDecodeModeMapping(t *testing.T) {
	// Default (unset/unknown) is auto: library platform default,
	// which is hardware on Android (mediacodec) and iOS
	// (videotoolbox-copy).
	for _, raw := range []string{"", "auto", "AUTO", "bogus"} {
		if got := parseDecodeMode(raw); got != decodeAuto {
			t.Errorf("parseDecodeMode(%q) = %q, want auto", raw, got)
		}
	}
	if got := decodeAuto.hwDecMode("android"); got != "" {
		t.Errorf("auto/android hwdec = %q, want empty (platform default mediacodec)", got)
	}
	if got := decodeHardware.hwDecMode("android"); got != mpv.HWDecMediaCodec {
		t.Errorf("hardware/android hwdec = %q, want mediacodec", got)
	}
	if got := decodeHardware.hwDecMode("ios"); got != mpv.HWDecVideoToolbox {
		t.Errorf("hardware/ios hwdec = %q, want videotoolbox", got)
	}
	for _, goos := range []string{"android", "ios", "linux"} {
		if got := decodeSoftware.hwDecMode(goos); got != mpv.HWDecNone {
			t.Errorf("software/%s hwdec = %q, want no", goos, got)
		}
	}
	if len(decodeLabels) != len(decodeValues) || decodeValues[0] != decodeAuto {
		t.Fatalf("decode chips misaligned: %v %v", decodeLabels, decodeValues)
	}
	if decodeIndex(decodeSoftware) != 2 || decodeIndex(decodeMode("x")) != 0 {
		t.Fatal("decodeIndex wrong")
	}
	// No service (tests/early startup) still defaults to auto.
	if got := (&shell{}).decodeMode(); got != decodeAuto {
		t.Fatalf("shell.decodeMode without svc = %q, want auto", got)
	}
}

type testMPVEngine struct {
	*testVideoEngine
}

func (*testMPVEngine) isMPVVideo() bool { return true }

// An mpv startup failure in auto/hardware retries once in software
// before the system-player fallback.
func TestMPVStartupFailureRetriesSoftware(t *testing.T) {
	prevOpen, prevFallback := openPlayerVideo, openFallbackVideo
	t.Cleanup(func() { openPlayerVideo, openFallbackVideo = prevOpen, prevFallback })

	primary := &testMPVEngine{testVideoEngine: &testVideoEngine{}}
	soft := &testMPVEngine{testVideoEngine: &testVideoEngine{}}
	var modes []decodeMode
	openPlayerVideo = func(_ *mygo.Window, _ string, _, _ bool, mode decodeMode) (videoEngine, error) {
		modes = append(modes, mode)
		return soft, nil
	}
	fallbackCalled := false
	openFallbackVideo = func(_ *mygo.Window, _ string, _ bool) (videoEngine, error) {
		fallbackCalled = true
		return &testSystemEngine{testVideoEngine: &testVideoEngine{}}, nil
	}

	p := &playerState{
		releaseAwake: func() {},
		decodeMode:   decodeAuto,
		opened:       &playback.Opened{URL: "http://127.0.0.1/stream"},
	}
	s := &shell{win: &mygo.Window{}, player: p}
	s.attachEngine(p, primary, true)
	primary.notify(videoplayer.State{Error: "mediacodec init failed"})

	if !primary.closed || p.player != videoEngine(soft) || fallbackCalled {
		t.Fatalf("soft retry failed: primaryClosed=%v playerIsSoft=%v fallback=%v",
			primary.closed, p.player == videoEngine(soft), fallbackCalled)
	}
	if len(modes) != 1 || modes[0] != decodeSoftware || !p.softFallbackUsed {
		t.Fatalf("retry modes = %v softFallbackUsed=%v, want [software] true", modes, p.softFallbackUsed)
	}

	// The software engine failing too goes to the system player,
	// without another software retry.
	soft.notify(videoplayer.State{Error: "still failing"})
	if !fallbackCalled || !soft.closed {
		t.Fatalf("second failure should reach system fallback: fallback=%v softClosed=%v", fallbackCalled, soft.closed)
	}
	if len(modes) != 1 {
		t.Fatalf("software retried more than once: %v", modes)
	}
}

func TestStreamInfoText(t *testing.T) {
	got := streamInfoText(true, true, "hevc", true, 2160, 23.976, 68_100_000)
	if got != "HW HEVC HDR 2160P 24FPS 68.1mbps" {
		t.Fatalf("streamInfoText = %q", got)
	}
	if got := streamInfoText(false, true, "h264", false, 1080, 0, 0); got != "SW H264 1080P" {
		t.Fatalf("streamInfoText soft = %q", got)
	}
	if got := streamInfoText(false, false, "", false, 720, 0, 0); got != "720P" {
		t.Fatalf("streamInfoText unknown-hw = %q", got)
	}
	if got := streamInfoText(false, false, "", false, 0, 0, 0); got != "" {
		t.Fatalf("streamInfoText empty = %q", got)
	}
	// mpv's verbose codec description shortens to SenPlayer form.
	got = streamInfoText(true, true, "h265 / hevc (high efficiency video coding)", true, 2160, 23.976, 54_200_000)
	if got != "HW HEVC HDR 2160P 24FPS 54.2mbps" {
		t.Fatalf("streamInfoText verbose codec = %q", got)
	}
}

func TestVersionMeta(t *testing.T) {
	src := mediaserver.MediaSourceInfo{
		Name: "4K 原盘", Container: "mkv", SizeBytes: 82_130_000_000,
		Streams: []mediaserver.StreamInfo{
			{Kind: "audio", Codec: "dts"},
			{Kind: "video", Codec: "hevc", Height: 2160, FrameRate: 23.976, VideoRange: "HDR"},
		},
	}
	if got := versionMeta(src); got != "2160P · 24FPS · HDR · HEVC · MKV · 82.13G" {
		t.Fatalf("versionMeta = %q", got)
	}
	if got := versionLabel(mediaserver.MediaSourceInfo{}, 1); got != "版本 2" {
		t.Fatalf("versionLabel = %q", got)
	}
}

func TestAutoSkipIntroChapter(t *testing.T) {
	engine := &testVideoEngine{}
	p := &playerState{
		player:        engine,
		autoSkipIntro: true,
		opened: &playback.Opened{MediaChapters: []mediaserver.Chapter{
			{Title: "Intro", StartSeconds: 0},
			{Title: "正片", StartSeconds: 90},
			{Title: "Credits", StartSeconds: 3600},
			{Title: "End", StartSeconds: 3720},
		}},
	}
	s := &shell{player: p}
	s.maybeAutoSkip(p, 10*time.Second)
	if engine.seek != 90*time.Second || engine.seeks != 1 {
		t.Fatalf("auto-skip seek = %v x%d, want 1m30s x1", engine.seek, engine.seeks)
	}
	// Same chapter again: no repeat seek.
	s.maybeAutoSkip(p, 20*time.Second)
	if engine.seeks != 1 {
		t.Fatalf("auto-skip repeated: %d seeks", engine.seeks)
	}
	// Toggle off: nothing.
	p.autoSkipIntro = false
	p.autoSkippedTo = 0
	s.maybeAutoSkip(p, 3610*time.Second)
	if engine.seeks != 1 {
		t.Fatalf("auto-skip fired while off: %d seeks", engine.seeks)
	}
	// Fixed intro length from a fresh start.
	p.introSkipSecs = 60
	s.maybeAutoSkip(p, 2*time.Second)
	if engine.seek != 60*time.Second || engine.seeks != 2 {
		t.Fatalf("fixed intro seek = %v x%d, want 1m0s x2", engine.seek, engine.seeks)
	}
}

func TestSubtitleScore(t *testing.T) {
	cases := []struct {
		lang, title string
		def, forced bool
		pref        string
		want        int
	}{
		{"eng", "English", false, false, "eng", 100},
		{"chs", "", false, false, "", 90},
		{"zh-CN", "", false, false, "", 90},
		{"", "简体中文", false, false, "", 90},
		{"chi", "", false, false, "", 80},
		{"zh-TW", "", false, false, "", 70},
		{"cht", "", false, false, "", 70},
		{"eng", "", true, false, "", 60},
		{"eng", "", false, false, "", 10},
		{"chs", "", false, true, "", 40},
	}
	for _, tc := range cases {
		if got := subtitleScore(tc.lang, tc.title, tc.def, tc.forced, tc.pref); got != tc.want {
			t.Errorf("subtitleScore(%q,%q,def=%v,forced=%v,pref=%q) = %d, want %d",
				tc.lang, tc.title, tc.def, tc.forced, tc.pref, got, tc.want)
		}
	}
	// Simplified beats default English; remembered language beats both.
	if subtitleScore("chs", "", false, false, "") <= subtitleScore("eng", "", true, false, "") {
		t.Fatal("simplified should beat default track")
	}
}
