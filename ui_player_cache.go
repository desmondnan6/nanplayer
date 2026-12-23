package main

import (
	"time"

	mpv "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo/ui"
)

func mpvExtraOptions(live, accelerated bool) map[string]string {
	opts := map[string]string{"sid": "no", "sub-auto": "no"}
	if live {
		return opts
	}
	// Keep the demuxer's seekable memory cache and byte budgets. A time
	// limit also bounds how far low-bitrate streams read ahead.
	opts["cache"] = "yes"
	opts["demuxer-max-bytes"] = "150MiB"
	opts["demuxer-max-back-bytes"] = "50MiB"
	opts["cache-secs"] = "120"
	if !accelerated { // Metered or unknown network.
		opts["cache-secs"] = "20"
	}
	opts["cache-pause-initial"] = "no"
	return opts
}

func videoCacheRanges(engine videoEngine) *ui.Signal[[]mpv.CacheRange] {
	if v, ok := engine.(*mpvVideo); ok {
		return v.cached
	}
	return nil
}

type cachePlayer interface {
	Stats() (mpv.PlaybackStats, error)
	SetPropertyString(string, string) error
}

// Per open, driven by existing state notifications. Leave startup, user
// pause and seeking to the engine. Only change how it resumes after a stall.
type rebufferPolicy struct {
	last     time.Time
	slow     bool
	extended bool
	disabled bool
}

func (b *rebufferPolicy) update(player cachePlayer, s mpv.Snapshot, now time.Time) {
	if b.disabled || s.State != mpv.StatePlaying || s.Paused || s.Speed <= 0 {
		b.slow = false
		return
	}
	if s.Position < 2*time.Second || s.Duration-s.Position < 5*time.Second || s.CacheDuration >= 5*time.Second {
		b.reset(player)
		return
	}
	elapsed := now.Sub(b.last)
	if elapsed < time.Second {
		return
	}
	if elapsed > 2*time.Second {
		b.slow = false
	}
	b.last = now
	stats, err := player.Stats()
	if err != nil || stats.VideoBitrate <= 0 {
		b.slow = false
		return
	}
	// The network meter includes prefetch. Without acceleration only
	// the demuxer's read speed is available. Both are bytes per second.
	speed := s.DownloadSpeed
	if speed == 0 {
		speed = stats.CacheSpeed
	}
	demand := (float64(stats.VideoBitrate) + float64(stats.AudioBitrate)) * s.Speed / 8
	slow := speed > 0 && float64(speed) < demand
	if slow && b.slow {
		b.setExtended(player, true)
	} else if float64(speed) > 1.5*demand {
		b.setExtended(player, false)
	}
	b.slow = slow
}

func (b *rebufferPolicy) reset(player cachePlayer) {
	b.slow = false
	b.setExtended(player, false)
}

func (b *rebufferPolicy) setExtended(player cachePlayer, extended bool) {
	if b.disabled || b.extended == extended {
		return
	}
	wait := "1"
	if extended {
		wait = "2"
	}
	if err := player.SetPropertyString("cache-pause-wait", wait); err != nil {
		// A native build may not support changing this at runtime.
		b.disabled = true
		return
	}
	b.extended = extended
}
