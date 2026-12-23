package main

/*
#include <stdint.h>
extern void xiaomu_pip_time(uint64_t revision, double position, double duration);
extern int32_t xiaomu_pip_frame(uint64_t revision, const void *pixels, int32_t width, int32_t height, int32_t stride);
*/
import "C"

import (
	"image"
	"time"
	"unsafe"
)

func init() {
	updatePiPTime = func(revision uint64, position, duration time.Duration) {
		C.xiaomu_pip_time(C.uint64_t(revision), C.double(position.Seconds()), C.double(duration.Seconds()))
	}
	submitPiPFrame = func(revision uint64, frame *image.RGBA) bool {
		b := frame.Bounds()
		return C.xiaomu_pip_frame(C.uint64_t(revision), unsafe.Pointer(&frame.Pix[0]),
			C.int32_t(b.Dx()), C.int32_t(b.Dy()), C.int32_t(frame.Stride)) != 0
	}
}
