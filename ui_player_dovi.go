package main

import (
	"encoding/json"
	"runtime"
	"strings"
	"time"

	mpv "github.com/arixbit/mygo-player"
)

// Dolby Vision Profile 5 has no HDR10 base layer: its IPTPQc2 colours
// render purple/green through the normal vo=gpu + MediaCodec zero-copy
// path. libplacebo (vo=gpu-next) reads the RPU and reshapes them to
// HDR/SDR, but only from decoded frames, so P5 needs software decoding.
// P5 only; every other stream keeps the existing path. Android switches
// to vo=gpu-next. iOS renders through the libmpv render API (vo=libmpv,
// gl_video) and mygo-player exposes no UIView for gpu-next's ios context,
// so iOS keeps vo and only forces software decoding + tone mapping, so
// decoded frames carry the RPU side data into the renderer.
// Reference: PEK TV's DV renderer (detect profile, reopen/switch once
// with gpu-next + hwdec=no). Here the switch is in place and a failure
// reverts once to the normal renderer instead of black-screening.
// iOS must NOT switch hwdec mid-stream: videotoolbox-copy -> software
// reinit during startup buffering kills the file (EndFileError), and
// the revert reopen then raced attachEngine's destroy-and-fall-back
// (v0.2.34 device failure: mpv -> soft retry -> AVPlayer, all failed).
// iOS instead recreates the whole engine as the P5 soft channel
// (hwdec=no from open, never a mid-stream switch): videotoolbox P5
// output blue-screens and carries no RPU, while decoded frames let
// the render API's gpu-next/libplacebo renderer (mpv master Libmpv
// built in CI, scripts/libmpv) reshape IPTPQc2 correctly. If the
// recreation fails the shell falls back to the normal engine.
type dvP5State struct {
	checked    bool      // detection finished for this open
	active     bool      // P5 renderer currently applied
	failed     bool      // switch failed once; never retry this open
	reverting  bool      // revert reopen in flight; attachEngine must not destroy
	voOverride bool      // PiP frame streaming owns vo; do not fight it
	deadline   time.Time // give up detecting after this
	lastCheck  time.Time // throttle for detection / vo re-assert
}

// consumeRevert reports (once) that the current error state is the one
// revertDolbyVision already handled by reopening, so attachEngine
// leaves the engine alone instead of destroying it mid-reopen.
func (d *dvP5State) consumeRevert() bool {
	if !d.reverting {
		return false
	}
	d.reverting = false
	return true
}

// isDolbyVisionP5 reports whether the selected video track is Dolby
// Vision Profile 5. trackList is mpv's track-list property as JSON;
// colormatrix is video-params/colormatrix ("dolbyvision" is the IPT
// matrix only P5 uses). Pure for tests.
func isDolbyVisionP5(trackList, colormatrix string) bool {
	if strings.EqualFold(strings.TrimSpace(colormatrix), "dolbyvision") {
		return true
	}
	var tracks []struct {
		Type     string `json:"type"`
		Selected bool   `json:"selected"`
		Profile  *int   `json:"dolby-vision-profile"`
	}
	if json.Unmarshal([]byte(trackList), &tracks) != nil {
		return false
	}
	anyP5 := false
	for _, t := range tracks {
		if t.Type != "video" || t.Profile == nil || *t.Profile != 5 {
			continue
		}
		if t.Selected {
			return true
		}
		anyP5 = true
	}
	// No selected flag reported yet: a lone P5 video track still counts,
	// but only when no other video track is selected instead.
	for _, t := range tracks {
		if t.Type == "video" && t.Selected {
			return false
		}
	}
	return anyP5
}

// dvVOReapplyNeeded: Android surface remount (rotation, PiP return)
// makes mygo-player set vo=gpu again. Only that exact signature is
// re-asserted; vo=null means the surface is gone and must be left alone.
func dvVOReapplyNeeded(active, failed, voOverride bool, currentVO string) bool {
	return active && !failed && !voOverride && currentVO == "gpu"
}

// resetDolbyVision restores the normal renderer before a reused engine
// opens the next episode, so a P5 episode cannot leak gpu-next/soft
// decode into a normal one.
func (v *mpvVideo) resetDolbyVision(mode decodeMode) {
	if v.dv.active {
		if runtime.GOOS == "android" {
			_ = v.SetPropertyString("vo", "gpu")
			_ = v.SetHWDec(mode.currentHWDecMode())
		}
		_ = v.SetPropertyString("tone-mapping", "auto")
	}
	if runtime.GOOS == "ios" && v.dvSoft {
		// Reused P5 soft engine: restore configured decoding before
		// the next episode opens (not mid-stream).
		_ = v.SetHWDec(mode.currentHWDecMode())
		v.dvSoft = false
	}
	v.dv = dvP5State{}
	v.dvMode = mode
}

// resetDolbyVisionKeepSoft re-arms detection for a reused P5 soft
// engine opening another confirmed-P5 episode, without restoring
// hardware decode or the normal renderer.
func (v *mpvVideo) resetDolbyVisionKeepSoft(mode decodeMode) {
	v.dv = dvP5State{}
	v.dvMode = mode
	v.probe = false
}

// checkDolbyVisionP5 runs on the UI thread from state notifications,
// throttled. It detects once per open, applies the P5 renderer, keeps
// it applied across surface remounts, and reverts once on error.
func (v *mpvVideo) checkDolbyVisionP5(snap mpv.Snapshot) {
	if (runtime.GOOS != "android" && runtime.GOOS != "ios") || v.live || v.dv.voOverride || v.dv.failed {
		return
	}
	now := time.Now()
	if snap.State == mpv.StateError {
		if v.dv.active {
			v.revertDolbyVision(snap)
		}
		return
	}
	switch snap.State {
	case mpv.StatePlaying, mpv.StatePaused, mpv.StateBuffering:
	default:
		return
	}
	if now.Sub(v.dv.lastCheck) < 500*time.Millisecond {
		return
	}
	v.dv.lastCheck = now
	if v.dv.active {
		if runtime.GOOS != "android" {
			return // iOS: vo never switched, nothing to re-assert
		}
		if vo, err := v.GetPropertyString("vo"); err == nil &&
			dvVOReapplyNeeded(v.dv.active, v.dv.failed, v.dv.voOverride, vo) {
			if v.SetPropertyString("vo", "gpu-next") != nil {
				v.revertDolbyVision(snap)
			}
		}
		return
	}
	if v.dv.checked {
		return
	}
	if v.dv.deadline.IsZero() {
		v.dv.deadline = now.Add(10 * time.Second)
	}
	trackList, _ := v.GetPropertyString("track-list")
	colormatrix, _ := v.GetPropertyString("video-params/colormatrix")
	if trackList == "" && colormatrix == "" && now.Before(v.dv.deadline) {
		return // demuxer has not reported tracks yet; retry throttled
	}
	v.dv.checked = true
	if !isDolbyVisionP5(trackList, colormatrix) {
		if v.probe && v.onProbeClear != nil {
			v.probe = false
			v.onProbeClear(snap.Position, snap.Paused)
		}
		return
	}
	// Tone-map the reshaped HDR to the panel; bt.2390 is mpv's
	// reference curve. target-colorspace-hint stays off: the Android
	// GLES surface path does not reliably switch the display to HDR,
	// and a wrong hint washes colours out.
	_ = v.SetPropertyString("tone-mapping", "bt.2390")
	if runtime.GOOS == "ios" && !v.dvSoft && v.onDolbyVisionP5 != nil {
		// Hand over to the shell, which destroys this engine and
		// opens the P5 soft channel at the current position.
		v.dv.active = true
		v.dv.checked = true
		v.onDolbyVisionP5(snap.Position, snap.Paused)
		return
	}
	if runtime.GOOS == "android" {
		if err := v.SetHWDec(mpv.HWDecNone); err != nil {
			v.dv.failed = true
			return
		}
		if err := v.SetPropertyString("vo", "gpu-next"); err != nil {
			v.dv.failed = true
			_ = v.SetHWDec(v.dvMode.currentHWDecMode())
			return
		}
	}
	v.dv.active = true
}

// revertDolbyVision returns to vo=gpu + the configured decode mode and
// reopens the same stream at the current position, once. The normal
// path shows wrong P5 colours but never a black screen.
func (v *mpvVideo) revertDolbyVision(snap mpv.Snapshot) {
	v.dv.active = false
	v.dv.failed = true
	v.dv.checked = true
	v.dv.reverting = true
	_ = v.SetPropertyString("tone-mapping", "auto")
	if runtime.GOOS == "android" {
		_ = v.SetPropertyString("vo", "gpu")
		_ = v.SetHWDec(v.dvMode.currentHWDecMode())
	}
	if v.dvURL == "" {
		return
	}
	opts := v.dvOpts
	opts.StartTime = snap.Position
	opts.Paused = snap.Paused
	_ = v.Player.Open(v.dvURL, opts)
}

// Pre-playback P5 detection from server metadata. v0.2.45 crashed
// while still showing HW: videotoolbox touched P5 frames before
// track-list detection could switch engines. So iOS decides BEFORE
// the engine opens, from MediaStreams fields (Jellyfin DvProfile /
// VideoRangeType, Emby ExtendedVideoSubtype / VideoRange).
type dvPreDetect int

const (
	dvUnknown dvPreDetect = iota // no metadata: normal path, in-play detection
	dvNotP5                      // metadata says HDR10/SDR/DV-with-base: normal HW
	dvSuspect                    // Dolby Vision without profile: soft probe first
	dvP5                         // confirmed Profile 5: soft+gpu-next directly
)

// dvPreDetectOf classifies the chosen media version's video stream.
// filename is a hint only (网盘/direct files carry DV in the name).
func dvPreDetectOf(versions []mediaVersionStreams, sourceID, filename string) dvPreDetect {
	for _, v := range versions {
		if sourceID != "" && v.id != sourceID {
			continue
		}
		for _, st := range v.streams {
			if st.kind != "video" {
				continue
			}
			if st.dvProfile != nil {
				if *st.dvProfile == 5 {
					return dvP5
				}
				return dvNotP5 // DV 7/8 has an HDR10 base layer
			}
			sub := strings.ToLower(st.subtype)
			if strings.Contains(sub, "profile5") || strings.Contains(sub, "dovip5") {
				return dvP5
			}
			rangeType := strings.ToUpper(strings.TrimSpace(st.rangeType))
			switch {
			case rangeType == "DOVI":
				return dvP5 // Jellyfin: bare DOVI = no HDR10 fallback (P5)
			case strings.HasPrefix(rangeType, "DOVI"):
				return dvNotP5 // DOVIWithHDR10 etc. carry a base layer
			case rangeType == "HDR10" || rangeType == "HDR10PLUS" || rangeType == "HLG" || rangeType == "SDR":
				return dvNotP5
			}
			vr := strings.ToLower(st.videoRange)
			if strings.Contains(vr, "dolby") || strings.Contains(vr, "dovi") {
				return dvSuspect
			}
			if vr != "" {
				return dvNotP5
			}
		}
		if sourceID != "" {
			break
		}
	}
	name := strings.ToLower(filename)
	for _, hint := range []string{"dovi", "dolby vision", "dolbyvision", ".dv.", " dv ", "profile 5", "profile5"} {
		if strings.Contains(name, hint) {
			return dvSuspect
		}
	}
	return dvUnknown
}

type mediaVersionStreams struct {
	id      string
	streams []mediaStreamMeta
}

type mediaStreamMeta struct {
	kind       string
	dvProfile  *int
	subtype    string
	rangeType  string
	videoRange string
}
