package main

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"

	"github.com/arixbit/xiaomu-mobile/internal/logging"
)

type playbackLevels struct {
	Brightness   float64 `json:"brightness"`
	Volume       float64 `json:"volume"`
	DeviceVolume bool    `json:"deviceVolume"`
}

var playbackControlRevision atomic.Uint64

func (s *shell) loadPlaybackLevels(p *playerState) {
	if !mygo.Native("playbackcontrols").Available() {
		return
	}
	revision := playbackControlRevision.Load()
	go logging.Guard("loadPlaybackLevels", func() {
		var levels playbackLevels
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := mygo.Native("playbackcontrols").Call(ctx, "levels", nil, &levels); err != nil {
			return
		}
		s.update(func() {
			if s.player == p && !s.playbackInactive && playbackControlRevision.Load() == revision {
				p.levels, p.levelsReady = levels, true
			}
		})
	})
}

func applyPlaybackLevel(method string, value float64) {
	revision := playbackControlRevision.Add(1)
	go logging.Guard("applyPlaybackLevel", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = mygo.Native("playbackcontrols").Call(ctx, method, map[string]any{"revision": revision, "value": value}, nil)
	})
}

func (p *playerState) playerVolume() float64 {
	if p.volumeAdjusted {
		return p.volume
	}
	return 1
}

func (p *playerState) applyPictureLevel(mode pictureGestureMode, level float64) {
	if mode == pictureBrightness {
		p.levels.Brightness = level
		p.brightnessAdjusted = true
		applyPlaybackLevel("brightness", level)
	} else if p.levels.DeviceVolume {
		p.levels.Volume = level
		applyPlaybackLevel("volume", level)
	} else {
		p.volume, p.volumeAdjusted = level, true
		if !p.backgroundPaused {
			p.player.SetVolume(level)
		}
	}
}

func (p *playerState) restorePlaybackBrightness() {
	if p.brightnessAdjusted {
		applyPlaybackLevel("restoreBrightness", 0)
		p.brightnessAdjusted = false
	}
}

// Mobile MyGo also reports the foreground transition through OnActivate.
func (s *shell) playbackActivated(visible bool) {
	if visible {
		s.playbackForeground()
	}
}

func (s *shell) setPlaybackInactive(inactive bool) {
	if s.playbackInactive == inactive {
		return
	}
	s.playbackInactive = inactive
	p := s.player
	if p == nil {
		return
	}
	if inactive {
		s.cancelPendingPiP()
		s.pip.active = false
		s.stopPiPFrames()
		s.configurePiP(nil)
		if p.canRecordPosition() {
			p.startPos = p.vp.Position.Seconds()
			if p.vp.Ended {
				p.startPos = 0
			}
			if p.recorder != nil {
				p.recorder.Finish(p.vp.Position.Seconds(), p.vp.Duration.Seconds(), p.vp.Ended)
			}
		}
		p.backgroundPaused = true
		if p.openedReady && (p.player == nil || p.opened == nil) {
			p.recoveryRequested = true
		}
		p.levelsReady = false
		p.pictureTap = pictureTap{}
		p.pictureInput = pictureGesture{}
		p.bufferAfter = time.Time{}
		p.updateScreenAwake(false, mygo.Power.KeepAwake)
		if p.player != nil {
			p.player.SetVolume(0)
			p.player.Pause()
		}
		p.restorePlaybackBrightness()
	} else {
		if p.player != nil {
			s.loadPlaybackLevels(p)
		}
	}
	s.refresh()
}
