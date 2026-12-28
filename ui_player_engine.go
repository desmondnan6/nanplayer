package main

import (
	"os"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	mpv "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/videoplayer"
	"github.com/egoist/mygo/ui"
)

// Both engines consume the same loopback URL. The page owns the playback
// intent, resume point and screen wake assertion across startup failures.
type videoEngine interface {
	picturePlayback
	Play()
	SetVolume(float64)
	Destroy()
	OnState(func(videoplayer.State))
	view() ui.Element
	resumeFrame(width, height int) []byte
}

type systemVideo struct{ *videoplayer.Player }

func openSystemVideo(win *mygo.Window, url string, autoplay bool) (*systemVideo, error) {
	player, err := videoplayer.New(win, url, videoplayer.Options{AutoPlay: autoplay})
	if err != nil {
		return nil, err
	}
	return &systemVideo{player}, nil
}

func (v *systemVideo) view() ui.Element            { return ui.WebView(v.Player) }
func (v *systemVideo) resumeFrame(w, h int) []byte { return captureResumeFrame(w, h) }

type mpvVideo struct {
	*mpv.Player
	onState func(videoplayer.State) // UI thread only
	cached  *ui.Signal[[]mpv.CacheRange]
	buffer  rebufferPolicy
	pipMu   sync.Mutex // serialize overlapping PiP enter/leave transitions
	// Dolby Vision P5 renderer state (ui_player_dovi.go). dvURL/dvOpts
	// remember the current open so a failed P5 switch can reopen the
	// same stream on the normal renderer at the same position.
	dv     dvP5State
	dvMode decodeMode
	dvURL  string
	dvOpts mpv.OpenOptions
	live   bool
	// diag is the libmpv log tail (iOS only) and variantLabel the
	// engine variant that produced it; both surface on failure.
	diag         *mpvDiag
	variantLabel string
	dvSoft       bool // this engine already is the iOS P5 soft channel
	// onDolbyVisionP5 recreates the engine as the iOS P5 channel;
	// set by the shell in attachEngine. UI thread only.
	onDolbyVisionP5 func(pos time.Duration, paused bool)
	probe           bool // iOS soft probe for suspect DV; onProbeClear switches back to HW
	onProbeClear    func(pos time.Duration, paused bool)
	// lastState is the raw mpv state behind the latest onState:
	// videoplayer.State merges Paused and Buffering into
	// Ready+!Playing, but the open watchdog must tell a paused
	// picture (opened) from buffering (not opened yet). UI thread.
	lastState mpv.State
}

// diagText is the sanitized log tail for the failure screen.
func (v *mpvVideo) diagText() string {
	tail := v.diag.tail(5)
	if tail == "" {
		// No log this session: show the persisted tail from a
		// previous (possibly crashed) playback instead.
		if data, err := os.ReadFile(mpvDiagPath()); err == nil {
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) > 5 {
				lines = lines[len(lines)-5:]
			}
			tail = strings.Join(lines, "\n")
		}
		if tail == "" {
			return ""
		}
		return "[上次播放日志] " + tail
	}
	if v.variantLabel != "" {
		return "[" + v.variantLabel + "] " + tail
	}
	return tail
}

func openVideo(win *mygo.Window, url string, autoplay, live bool, mode decodeMode) (videoEngine, error) {
	return openVideoVariant(win, url, autoplay, live, mode, mpvVariant{})
}

// openVideoVariant opens mpv with one engine variant (iOS retry
// ladder, ui_player_ios.go); the zero variant is the default engine.
func openVideoVariant(win *mygo.Window, url string, autoplay, live bool, mode decodeMode, variant mpvVariant) (videoEngine, error) {
	if runtime.GOOS == "ios" || runtime.GOOS == "android" {
		opts := mpvOpenOptions(autoplay, live, mygo.Network.Status())
		if variant.noAccel {
			opts.NetworkAcceleration = false
		}
		if variant.start > 0 {
			opts.StartTime = variant.start
		}
		if video, err := openMPV(win, url, opts, live, mode, variant); err == nil {
			return video, nil
		}
	}
	return openSystemVideo(win, url, autoplay)
}

// The session proxy handles credentials and forwards each request as-is.
// Only mygo-player schedules parallel ranges and HLS segment read-ahead.
func mpvOpenOptions(autoplay, live bool, network mygo.NetworkStatus) mpv.OpenOptions {
	return mpv.OpenOptions{
		Paused:              !autoplay,
		NetworkAcceleration: !live && network.Online && !network.Metered,
	}
}

func openMPV(win *mygo.Window, url string, opts mpv.OpenOptions, live bool, mode decodeMode, variant mpvVariant) (*mpvVideo, error) {
	v := &mpvVideo{dvMode: mode, dvURL: url, dvOpts: opts, live: live, variantLabel: variant.label, dvSoft: variant.dovi, probe: variant.probe}
	if !live {
		v.cached = ui.NewSignalFunc([]mpv.CacheRange(nil), slices.Equal[[]mpv.CacheRange])
	}
	preventSleep := false
	// iOS reports a suspend even while PiP is visible. The shell handles
	// lock and background pauses there, independently of the GLES guard.
	pauseOnLock := runtime.GOOS != "ios"
	extra := mpvExtraOptions(live, opts.NetworkAcceleration)
	for k, val := range variant.extra {
		extra[k] = val
	}
	hwdec := mode.currentHWDecMode()
	logLevel := ""
	var onLog func(level, prefix, text string)
	if runtime.GOOS == "ios" {
		extra["screenshot-sw"] = "yes"
		// mpv master Libmpv defaults the render API to
		// gpu-next/libplacebo, which crashed iOS playback in
		// v0.2.43. Normal playback keeps the known-good gpu
		// (gl_video) renderer; only the DV P5 variant overrides
		// this to gpu-next (ui_player_iosfallback.go).
		if extra["nanplayer-renderer"] == "" {
			extra["nanplayer-renderer"] = "gpu"
		}
		// Keep the log tail so an iOS startup failure shows the
		// real mpv reason (sanitized) instead of a generic guess.
		v.diag = &mpvDiag{}
		logLevel = "warn"
		onLog = v.diag.add
		if variant.hwdec != "" {
			hwdec = variant.hwdec
		}
	}
	player, err := mpv.New(mpv.Options{
		// Explicit decode mode: auto keeps mygo-player's platform
		// default (Android mediacodec / iOS videotoolbox-copy, both
		// hardware), hardware pins the zero-copy decoder, software
		// is hwdec=no. See ui_player_decode.go.
		HWDec:             hwdec,
		PreventSleep:      &preventSleep,
		PauseOnLockScreen: &pauseOnLock,
		ExtraOptions:      extra,
		LogLevel:          logLevel,
		OnLog:             onLog,
		OnStateChange: func() {
			// Close waits for the mpv event loop. Never make that loop wait
			// for the UI thread, even when Open reports a change inline.
			win.Update(func() {
				if v.onState != nil {
					snap := v.Snapshot()
					v.lastState = snap.State
					v.checkDolbyVisionP5(snap)
					if v.cached != nil {
						v.cached.Set(snap.CachedRanges)
						v.buffer.update(v.Player, snap, time.Now())
					}
					v.onState(mpvState(snap))
				}
			})
		},
	})
	if err != nil {
		return nil, err
	}
	v.Player = player
	if err := player.Open(url, opts); err != nil {
		_ = player.Close()
		return nil, err
	}
	return v, nil
}

func mpvState(s mpv.Snapshot) videoplayer.State {
	st := videoplayer.State{
		Position: s.Position, Duration: s.Duration,
		Width: s.VideoWidth, Height: s.VideoHeight,
	}
	switch s.State {
	case mpv.StatePlaying, mpv.StatePaused, mpv.StateBuffering, mpv.StateEnded:
		st.Ready = true
		st.Playing = s.State == mpv.StatePlaying
		st.Ended = s.State == mpv.StateEnded
	case mpv.StateError:
		// A demuxer error may contain a source URL; sanitize it
		// but keep the real reason for diagnosis.
		st.Error = mpvErrorText(s.Err)
	}
	return st
}

func (v *mpvVideo) view() ui.Element {
	video := mpv.View(v.Player)
	if runtime.GOOS == "android" {
		watchAndroidSurface(video, v.Player)
	}
	return video
}

// A paused SurfaceView can still hold the old buffer after rotation.
// Once Android has applied the new layout, 0x0 asks libmpv to read the
// native window size and redraw the same frame without seeking.
func watchAndroidSurface(video ui.Element, player interface {
	Snapshot() mpv.Snapshot
	SetPropertyString(string, string) error
}) {
	c := ui.Current()
	ui.Watch(video.Size().Get, func(size, _ ui.Size) {
		if size.Width <= 0 || size.Height <= 0 || !player.Snapshot().Paused {
			return
		}
		ui.OnCleanup(c.After(50*time.Millisecond, func() {
			if player.Snapshot().Paused && !c.WindowHidden().Peek() {
				_ = player.SetPropertyString("android-surface-size", "0x0")
			}
		}))
	})
}

// isMPVVideo mirrors isSystemVideo's marker pattern so the
// soft-decode retry only fires for a failed mpv engine.
func (v *mpvVideo) isMPVVideo() bool { return true }

func isMPVVideo(player videoEngine) bool {
	if _, ok := player.(*mpvVideo); ok {
		return true
	}
	type mpvMarker interface{ isMPVVideo() bool }
	m, ok := player.(mpvMarker)
	return ok && m.isMPVVideo()
}

func (v *mpvVideo) OnState(fn func(videoplayer.State)) { v.onState = fn }
func (v *mpvVideo) Play()                              { _ = v.Player.Play() }
func (v *mpvVideo) Pause()                             { _ = v.Player.Pause() }
func (v *mpvVideo) Seek(pos time.Duration) {
	v.buffer.reset(v.Player)
	_ = v.Player.Seek(pos)
}
func (v *mpvVideo) SetVolume(level float64) { _ = v.Player.SetVolume(level * 100) }

func (v *mpvVideo) SetRate(rate float64) {
	// The native rate control also resumes after a hold-to-rewind pause.
	if err := v.SetSpeed(rate); err == nil {
		if s := v.Snapshot(); s.Paused && !s.EOF {
			v.Play()
		}
	}
}

func (v *mpvVideo) Destroy() {
	v.onState = nil
	_ = v.Close()
}
