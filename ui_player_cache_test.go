package main

import (
	"errors"
	"image/color"
	"slices"
	"testing"
	"time"

	mpv "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo/plugins/videoplayer"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

func TestMPVCacheOptions(t *testing.T) {
	for _, tc := range []struct {
		live, accelerated bool
		seconds           string
	}{
		{false, true, "120"},
		{false, false, "20"},
		{true, false, ""},
	} {
		opts := mpvExtraOptions(tc.live, tc.accelerated)
		if opts["sid"] != "no" || opts["sub-auto"] != "no" || opts["cache-secs"] != tc.seconds {
			t.Errorf("live=%v accelerated=%v options=%v", tc.live, tc.accelerated, opts)
		}
		if tc.live {
			if opts["cache"] != "" || opts["demuxer-max-back-bytes"] != "" {
				t.Errorf("VOD cache options on live: %v", opts)
			}
		} else if opts["cache"] != "yes" || opts["cache-pause-initial"] != "no" ||
			opts["demuxer-max-bytes"] != "150MiB" || opts["demuxer-max-back-bytes"] != "50MiB" {
			t.Errorf("unexpected VOD cache options: %v", opts)
		}
	}
}

type cacheProbe struct {
	stats   mpv.PlaybackStats
	queries int
	writes  []string
	err     error
}

func (p *cacheProbe) Stats() (mpv.PlaybackStats, error) {
	p.queries++
	return p.stats, nil
}

func (p *cacheProbe) SetPropertyString(name, value string) error {
	p.writes = append(p.writes, name+"="+value)
	return p.err
}

func TestRebufferPolicy(t *testing.T) {
	var b rebufferPolicy
	p := &cacheProbe{stats: mpv.PlaybackStats{VideoBitrate: 720000, AudioBitrate: 80000}}
	s := mpv.Snapshot{State: mpv.StatePlaying, Speed: 1, Duration: time.Minute, CacheDuration: time.Second, DownloadSpeed: 120000}
	now := time.Unix(100, 0)
	sample := func() {
		b.update(p, s, now)
		now = now.Add(time.Second)
	}
	sample()
	if p.queries != 0 {
		t.Fatal("startup should not query statistics")
	}
	s.Position = 10 * time.Second
	sample()
	sample()
	s.Speed = 1.5 // 120 KB/s is enough at normal speed, below the 150 KB/s now needed.
	sample()
	b.update(p, s, now.Add(-time.Millisecond))
	if p.queries != 3 || len(p.writes) != 0 {
		t.Fatalf("before second slow sample: calls=%d writes=%v", p.queries, p.writes)
	}
	sample()
	sample()
	s.DownloadSpeed = 160000
	sample()
	if !slices.Equal(p.writes, []string{"cache-pause-wait=2"}) {
		t.Fatalf("expected a single longer recovery wait, got %v", p.writes)
	}
	s.DownloadSpeed = 300000
	sample()
	s.DownloadSpeed, p.stats.CacheSpeed = 0, 100000
	sample()
	sample()
	b.reset(p) // User seek.
	if !slices.Equal(p.writes, []string{"cache-pause-wait=2", "cache-pause-wait=1", "cache-pause-wait=2", "cache-pause-wait=1"}) {
		t.Fatalf("recovery, demuxer speed fallback and seek: %v", p.writes)
	}
}

func TestRebufferPolicyMissingSamplesAndUnsupportedOption(t *testing.T) {
	var b rebufferPolicy
	p := &cacheProbe{err: errors.ErrUnsupported}
	s := mpv.Snapshot{State: mpv.StatePlaying, Speed: 1, Position: 10 * time.Second, Duration: time.Minute, DownloadSpeed: 1000}
	now := time.Unix(100, 0)
	sample := func() {
		b.update(p, s, now)
		now = now.Add(time.Second)
	}
	sample()
	sample()
	p.stats.VideoBitrate = 800000
	sample()
	s.CacheDuration = 10 * time.Second
	sample()
	s.CacheDuration = 0
	sample()
	s.Paused = true
	sample()
	s.Paused = false
	sample()
	if len(p.writes) != 0 {
		t.Fatalf("updated on missing or interrupted samples: %v", p.writes)
	}
	sample()
	sample()
	if p.queries != 6 || len(p.writes) != 1 {
		t.Fatalf("unsupported option: queries=%d writes=%v, want 6 queries and no retries", p.queries, p.writes)
	}
}

func TestPlayerSliderCacheRanges(t *testing.T) {
	video := &mpvVideo{cached: ui.NewSignalFunc([]mpv.CacheRange(nil), slices.Equal[[]mpv.CacheRange])}
	p := &playerState{player: video, seekPos: 40, vp: videoplayer.State{Duration: 100 * time.Second}}
	s := &shell{player: p}
	tt := ui.NewTester(func() {
		ui.Row().Style(style.Width(420), style.Height(22), style.Background(colVideoBG)).Children(func() { s.playerSeek(p) })
	}, 420, 22)
	r, ok := tt.Find("播放进度")
	if !ok {
		t.Fatal("missing progress slider")
	}
	pixel := func(f float32) color.RGBA {
		return tt.Image().RGBAAt(int(r.X+7+(r.W-14)*f), int(r.Y+r.H/2))
	}
	played, empty := pixel(0.1), pixel(0.7)
	video.cached.Set([]mpv.CacheRange{
		{Start: -time.Second, End: 20 * time.Second},
		{Start: 45 * time.Second, End: 55 * time.Second},
		{Start: 85 * time.Second, End: 65 * time.Second},
		{Start: 90 * time.Second, End: 110 * time.Second},
	})
	tt.Frame()
	if pixel(0.1) == played || pixel(0.3) != played || pixel(0.5) == empty || pixel(0.7) != empty || pixel(0.95) == empty {
		t.Fatal("cache-only update must distinguish past, future and discontinuous ranges")
	}
	video.cached.Set(nil)
	tt.Frame()
	if pixel(0.1) != played || pixel(0.5) != empty || pixel(0.95) != empty {
		t.Fatal("stale ranges after clearing the cache")
	}
}
