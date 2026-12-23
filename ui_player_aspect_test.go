package main

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

// The native surface must span the full stage in 填充/拉伸 so mpv's
// panscan/keepaspect have a viewport wider than the video to crop
// or stretch into; a video-aspect surface made all three modes
// look identical on device.
func TestAspectRectModes(t *testing.T) {
	// 16:9 video on a wider phone stage.
	fit := aspectRect(0, 800, 360, 1920, 1080)
	if fit != (ui.Rect{X: 80, Y: 0, W: 640, H: 360}) {
		t.Fatalf("适应 rect = %+v, want letterboxed 640x360", fit)
	}
	for _, mode := range []int{1, 2} {
		if got := aspectRect(mode, 800, 360, 1920, 1080); got != (ui.Rect{W: 800, H: 360}) {
			t.Fatalf("mode %d rect = %+v, want full stage 800x360", mode, got)
		}
	}
	// Unknown video size keeps the full stage in every mode.
	if got := aspectRect(0, 800, 360, 0, 0); got != (ui.Rect{W: 800, H: 360}) {
		t.Fatalf("适应 unknown-size rect = %+v, want full stage", got)
	}
}
