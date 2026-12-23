package main

import (
	"runtime"
	"strings"

	mpv "github.com/arixbit/mygo-player"
)

// Decode mode （解码方式） for the mpv engine, persisted under
// settingDecodeMode. The default is auto: mygo-player's platform
// default, which is hardware decoding on both mobile platforms
// (Android MediaCodec zero-copy, iOS VideoToolbox copy-back) with
// libmpv falling back to software decoding per stream when the
// hardware decoder cannot handle a codec or profile. Hardware pins
// the platform zero-copy decoder explicitly; software disables
// hardware decoding entirely (hwdec=no). A pre-Ready mpv failure in
// auto/hardware retries once in software before the system-player
// fallback (see attachEngine).
type decodeMode string

const (
	decodeAuto     decodeMode = "auto"
	decodeHardware decodeMode = "hardware"
	decodeSoftware decodeMode = "software"
)

const settingDecodeMode = "playback.decodeMode"

// Settings sheet chips, in display order; values are what gets
// persisted. Index 0 is the default.
var (
	decodeLabels = []string{"自动", "硬解", "软解"}
	decodeValues = []decodeMode{decodeAuto, decodeHardware, decodeSoftware}
)

// parseDecodeMode normalizes a stored value; anything unknown
// (including the never-set empty string) means auto.
func parseDecodeMode(value string) decodeMode {
	switch decodeMode(strings.ToLower(strings.TrimSpace(value))) {
	case decodeHardware:
		return decodeHardware
	case decodeSoftware:
		return decodeSoftware
	default:
		return decodeAuto
	}
}

func decodeIndex(mode decodeMode) int {
	for i, v := range decodeValues {
		if v == mode {
			return i
		}
	}
	return 0
}

// hwDecMode maps the user-facing mode to libmpv's hwdec option for
// goos. Auto returns "" so mygo-player applies its platform default
// (Android: mediacodec, iOS: videotoolbox-copy); hardware pins the
// platform zero-copy decoder so a library default change cannot
// silently turn playback into software decoding.
func (m decodeMode) hwDecMode(goos string) mpv.HWDecMode {
	switch m {
	case decodeSoftware:
		return mpv.HWDecNone
	case decodeHardware:
		switch goos {
		case "android":
			return mpv.HWDecMediaCodec
		case "ios", "darwin":
			return mpv.HWDecVideoToolbox
		default:
			return mpv.HWDecAutoSafe
		}
	default:
		return ""
	}
}

// decodeMode reads the persisted decode mode; auto when unset or
// when there is no service (tests, early startup).
func (s *shell) decodeMode() decodeMode {
	if s.svc == nil {
		return decodeAuto
	}
	value := ""
	_, _ = s.svc.GetSetting(settingDecodeMode, &value)
	return parseDecodeMode(value)
}

// currentHWDecMode is hwDecMode for the running platform.
func (m decodeMode) currentHWDecMode() mpv.HWDecMode {
	return m.hwDecMode(runtime.GOOS)
}
