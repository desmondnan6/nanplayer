package main

import (
	"context"
	"fmt"
	"image"
	"time"

	mpv "github.com/arixbit/mygo-player"
	"golang.org/x/image/draw"

	"github.com/arixbit/xiaomu-mobile/internal/logging"
)

// Bound conversion and memory bandwidth even for a 4K source. Keep both
// dimensions even for 4:2:0 video.
func pipFrameSize(w, h int) (int, int) {
	long := max(w, h, 640)
	return max(2, (w*640/long)&^1), max(2, (h*640/long)&^1)
}

// Installed by the iOS host. Pixels are copied synchronously, never passed
// through the JSON plugin transport or written to disk.
var submitPiPFrame func(uint64, *image.RGBA) bool

func sendPiPFrame(video *mpvVideo, revision uint64) bool {
	frame, err := video.Screenshot(mpv.ScreenshotVideo)
	if err != nil || frame == nil || frame.Bounds().Empty() {
		return false
	}
	b := frame.Bounds()
	if w, h := pipFrameSize(b.Dx(), b.Dy()); w != b.Dx() || h != b.Dy() {
		small := image.NewRGBA(image.Rect(0, 0, w, h))
		draw.ApproxBiLinear.Scale(small, small.Bounds(), frame, b, draw.Src, nil)
		frame = small
	}
	return submitPiPFrame(revision, frame)
}

// AVKit needs a sample before it can offer automatic inline PiP.
func primePiP(video *mpvVideo, revision uint64) {
	for range 5 {
		if sendPiPFrame(video, revision) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func (s *shell) startPiPFrames(video *mpvVideo) {
	ctx, cancel := context.WithCancel(context.Background())
	s.pip.cancel = cancel
	revision := s.pip.revision
	w, h := pipFrameSize(s.pip.width, s.pip.height)
	go logging.Guard("pictureInPictureFrames", func() {
		if !streamPiPFrames(ctx, video, revision, w, h) && ctx.Err() == nil {
			s.update(func() {
				if ctx.Err() == nil && s.pip.revision == revision {
					s.setPlaybackInactive(true)
				}
			})
		}
	})
}

// The foreground renderer is OpenGL ES and cannot submit work in the
// background. Keep the same demuxer, audio clock and proxy session. null
// advances the video clock without a GPU, screenshot-sw reads its raw frames.
func streamPiPFrames(ctx context.Context, video *mpvVideo, revision uint64, w, h int) bool {
	video.pipMu.Lock()
	defer video.pipMu.Unlock()
	if ctx.Err() != nil {
		return true
	}
	filter, err := video.GetPropertyString("vf")
	if err != nil || video.SetPropertyString("vo", "null") != nil {
		return false
	}
	// PiP frame streaming owns vo until it returns; the Dolby Vision
	// P5 check must not re-assert gpu-next over vo=null/libmpv.
	video.dv.voOverride = true
	defer func() { video.dv.voOverride = false }()
	defer video.SetPropertyString("vo", "libmpv")
	if video.SetPropertyString("vf", fmt.Sprintf("lavfi=[scale=%d:%d:flags=fast_bilinear]", w, h)) != nil {
		return false
	}
	defer video.SetPropertyString("vf", filter)
	tick := time.NewTicker(time.Second / 24)
	defer tick.Stop()
	failures := 0
	for {
		select {
		case <-ctx.Done():
			return true
		case <-tick.C:
			if video.Snapshot().State != mpv.StatePlaying {
				continue
			}
			if sendPiPFrame(video, revision) {
				failures = 0
			} else if failures++; failures >= 48 {
				return false
			}
		}
	}
}
