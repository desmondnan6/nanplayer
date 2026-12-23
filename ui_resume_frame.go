package main

import (
	"bytes"
	"context"
	"image"
	"image/jpeg"
	"runtime"
	"time"

	mpv "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo"
	"golang.org/x/image/draw"
)

func prepareResumeFrame() {
	if runtime.GOOS != "ios" || !mygo.Native("playbackcontrols").Available() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()
	_ = mygo.Native("playbackcontrols").Call(ctx, "prepareResumeFrame", nil, nil)
}

func captureResumeFrame(width, height int) []byte {
	if !mygo.Native("playbackcontrols").Available() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 350*time.Millisecond)
	defer cancel()
	var frame []byte
	if err := mygo.Native("playbackcontrols").Call(ctx, "resumeFrame", map[string]int{
		"width": width, "height": height,
	}, &frame); err != nil || len(frame) == 0 || len(frame) > 128<<10 {
		return nil
	}
	img, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil || !hasResumePicture(img) {
		return nil
	}
	return frame
}

func (v *mpvVideo) resumeFrame(_, _ int) []byte {
	img, err := v.Screenshot(mpv.ScreenshotVideo)
	if err != nil {
		return nil
	}
	return encodeResumeFrame(img)
}

func encodeResumeFrame(img *image.RGBA) []byte {
	if img == nil || img.Bounds().Empty() {
		return nil
	}
	b := img.Bounds()
	if side := max(b.Dx(), b.Dy()); side > 450 {
		small := image.NewRGBA(image.Rect(0, 0, max(1, b.Dx()*450/side), max(1, b.Dy()*450/side)))
		draw.ApproxBiLinear.Scale(small, small.Bounds(), img, b, draw.Src, nil)
		img = small
	}
	if !hasResumePicture(img) {
		return nil
	}
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, img, nil); err != nil || frame.Len() > 128<<10 {
		return nil
	}
	return frame.Bytes()
}

func hasResumePicture(img image.Image) bool {
	// Keep the previous image when the player returned a blank frame.
	bounds := img.Bounds()
	for row := 1; row < 8; row++ {
		for col := 1; col < 8; col++ {
			r, g, b, _ := img.At(bounds.Min.X+col*bounds.Dx()/8, bounds.Min.Y+row*bounds.Dy()/8).RGBA()
			if max(r, g, b) > 24*257 {
				return true
			}
		}
	}
	return false
}
