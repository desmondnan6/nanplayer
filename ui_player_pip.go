package main

import (
	"context"
	"encoding/json"
	"runtime"
	"time"

	"github.com/egoist/mygo"

	"github.com/arixbit/xiaomu-mobile/internal/logging"
)

// Android puts the whole Activity into PiP. iOS displays a separate video
// layer and sends its play/pause controls back to the current engine.
type pictureInPicture struct {
	separateLayer bool
	active        bool
	resigned      bool
	revision      uint64
	width, height int
	cancel        context.CancelFunc
	pending       context.CancelFunc
}

var updatePiPTime func(uint64, time.Duration, time.Duration)

func (p *playerState) canEnterPiP() bool {
	return p != nil && p.player != nil && !p.closing && !p.backgroundPaused &&
		p.playRequested() && p.vp.Playing && p.vp.Ready && !p.vp.Ended &&
		p.vp.Error == "" && p.vp.Width > 0 && p.vp.Height > 0
}

func (s *shell) syncPiP(p *playerState) {
	// Keep the system timeline current even while PiP owns the display.
	if updatePiPTime != nil && s.pip.width > 0 && p != nil && !p.live {
		if _, ok := p.player.(*mpvVideo); ok {
			updatePiPTime(s.pip.revision, p.vp.Position, p.vp.Duration)
		}
	}
	if s.pip.active || s.pip.resigned {
		return
	}
	if !p.canEnterPiP() || s.playbackInactive {
		s.configurePiP(nil)
		return
	}
	s.configurePiP(p)
}

func (s *shell) configurePiP(p *playerState) {
	width, height := 0, 0
	var video *mpvVideo
	if p != nil {
		width, height = p.vp.Width, p.vp.Height
		video, _ = p.player.(*mpvVideo)
	}
	if s.pip.width == width && s.pip.height == height {
		return
	}
	s.pip.width, s.pip.height = width, height
	s.pip.revision++
	revision := s.pip.revision
	if !mygo.Native("playbackcontrols").Available() {
		return
	}
	args := map[string]any{
		"revision": revision, "enabled": p != nil, "width": width, "height": height, "mpv": video != nil,
	}
	if video != nil && s.pip.separateLayer {
		args["live"] = p.live
		args["position"] = p.vp.Position.Seconds()
		args["duration"] = p.vp.Duration.Seconds()
	}
	go logging.Guard("configurePiP", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		var ready bool
		err := mygo.Native("playbackcontrols").Call(ctx, "pictureInPicture", args, &ready)
		if err == nil && ready && video != nil && runtime.GOOS == "ios" {
			primePiP(video, revision)
		}
	})
}

func (s *shell) playbackResigned() {
	s.pip.resigned = true
	p := s.player
	if !s.pip.active && !p.canEnterPiP() {
		s.setPlaybackInactive(true)
		return
	}
	// Resigning precedes the system's PiP decision. Don't mute the video
	// here. Android calls onStop only if the Activity is no longer visible.
	if p != nil {
		p.pictureTap = pictureTap{}
		if p.player != nil {
			p.finishPictureGesture(time.Now(), p.player, false)
		}
		p.updateScreenAwake(false, mygo.Power.KeepAwake)
		p.restorePlaybackBrightness()
		p.levelsReady = false
	}
}

func (s *shell) playbackSuspended() {
	if s.pip.separateLayer && s.pip.active {
		return
	}
	// AVKit may report willStart just after sceneDidEnterBackground.
	// Bound this race even if the user disabled automatic PiP.
	if s.pip.separateLayer && s.pip.width > 0 && s.pip.resigned {
		s.cancelPendingPiP()
		ctx, cancel := context.WithCancel(context.Background())
		s.pip.pending = cancel
		time.AfterFunc(750*time.Millisecond, func() {
			if ctx.Err() != nil {
				return
			}
			s.update(func() {
				if ctx.Err() == nil && s.pip.resigned && !s.pip.active {
					s.setPlaybackInactive(true)
				}
			})
		})
		return
	}
	s.setPlaybackInactive(true)
}

func (s *shell) cancelPendingPiP() {
	if s.pip.pending != nil {
		s.pip.pending()
		s.pip.pending = nil
	}
}

func (s *shell) playbackForeground() {
	s.cancelPendingPiP()
	resigned := s.pip.resigned
	s.pip.resigned = false
	s.setPlaybackInactive(false)
	if p := s.player; p != nil && p.backgroundPaused && !p.opening && p.playbackNeedsRecovery() {
		s.recoverInterruptedPlayback(p)
	}
	// A wedged-but-unopened engine does not need recovery, but a
	// watchdog timer that expired in the background was deferred:
	// re-arm it now so the open cannot hang forever in foreground.
	if p := s.player; p != nil && p.backgroundPaused {
		s.maybeRearmOpenWatchdog(p)
	}
	if p := s.player; p != nil && resigned && !p.backgroundPaused {
		p.updateScreenAwake(p.playRequested(), mygo.Power.KeepAwake)
		s.loadPlaybackLevels(p)
		s.syncPiP(p)
	}
}

func (s *shell) pictureInPictureEvent(data []byte) {
	var event struct {
		Revision uint64
		Active   bool
		Playing  *bool
	}
	if json.Unmarshal(data, &event) != nil || event.Revision != s.pip.revision {
		return
	}
	p := s.player
	if p == nil || p.closing || s.playbackInactive {
		return
	}
	if event.Playing != nil {
		if s.pip.active && p.player != nil && *event.Playing != p.playRequested() {
			s.togglePlay(p)
		}
		return
	}
	if s.pip.active == event.Active {
		return
	}
	s.pip.active = event.Active
	if s.pip.separateLayer {
		s.cancelPendingPiP()
		if event.Active {
			if video, ok := p.player.(*mpvVideo); ok {
				s.startPiPFrames(video)
			}
		} else {
			s.stopPiPFrames()
			if s.pip.resigned {
				s.setPlaybackInactive(true)
			}
			s.syncPiP(p)
		}
	} else if !event.Active {
		s.syncPiP(p)
	}
	s.refresh()
}

func (s *shell) stopPiPFrames() {
	if s.pip.cancel != nil {
		s.pip.cancel()
		s.pip.cancel = nil
	}
}
