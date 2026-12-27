package main

import "testing"

func TestIsDolbyVisionP5(t *testing.T) {
	cases := []struct {
		name        string
		trackList   string
		colormatrix string
		want        bool
	}{
		{"selected p5", `[{"type":"video","selected":true,"dolby-vision-profile":5},{"type":"audio","selected":true}]`, "bt.2020-ncl", true},
		{"selected p8", `[{"type":"video","selected":true,"dolby-vision-profile":8}]`, "bt.2020-ncl", false},
		{"selected p7", `[{"type":"video","selected":true,"dolby-vision-profile":7}]`, "", false},
		{"ipt colormatrix", `[{"type":"video","selected":true}]`, "dolbyvision", true},
		{"ipt colormatrix case", "", "DolbyVision", true},
		{"hdr10", `[{"type":"video","selected":true}]`, "bt.2020-ncl", false},
		{"sdr", `[{"type":"video","selected":true}]`, "bt.709", false},
		{"unselected p5, selected hdr10", `[{"type":"video","selected":false,"dolby-vision-profile":5},{"type":"video","selected":true}]`, "", false},
		{"lone p5 no selected flag", `[{"type":"video","dolby-vision-profile":5}]`, "", true},
		{"audio profile ignored", `[{"type":"audio","selected":true,"dolby-vision-profile":5}]`, "", false},
		{"empty", "", "", false},
		{"garbage", "not json", "", false},
	}
	for _, c := range cases {
		if got := isDolbyVisionP5(c.trackList, c.colormatrix); got != c.want {
			t.Errorf("%s: isDolbyVisionP5(%q, %q) = %v, want %v", c.name, c.trackList, c.colormatrix, got, c.want)
		}
	}
}

func TestDVConsumeRevert(t *testing.T) {
	d := dvP5State{}
	if d.consumeRevert() {
		t.Error("no revert in flight must not consume")
	}
	d.reverting = true
	if !d.consumeRevert() {
		t.Error("revert in flight must consume once")
	}
	if d.consumeRevert() {
		t.Error("second error must fall through to normal fallback")
	}
}

func TestDVVOReapplyNeeded(t *testing.T) {
	cases := []struct {
		active, failed, override bool
		vo                       string
		want                     bool
	}{
		{true, false, false, "gpu", true},       // surface remount reset
		{true, false, false, "gpu-next", false}, // already applied
		{true, false, false, "null", false},     // surface gone, leave it
		{true, false, true, "gpu", false},       // PiP owns vo
		{true, true, false, "gpu", false},       // failed once, no loop
		{false, false, false, "gpu", false},     // not a P5 stream
	}
	for _, c := range cases {
		if got := dvVOReapplyNeeded(c.active, c.failed, c.override, c.vo); got != c.want {
			t.Errorf("dvVOReapplyNeeded(%v,%v,%v,%q) = %v, want %v",
				c.active, c.failed, c.override, c.vo, got, c.want)
		}
	}
}

func TestDVPreDetectOf(t *testing.T) {
	five, eight := 5, 8
	mk := func(st mediaStreamMeta) []mediaVersionStreams {
		st.kind = "video"
		return []mediaVersionStreams{{id: "v1", streams: []mediaStreamMeta{st}}}
	}
	cases := []struct {
		name string
		in   []mediaVersionStreams
		file string
		want dvPreDetect
	}{
		{"dvprofile5", mk(mediaStreamMeta{dvProfile: &five}), "", dvP5},
		{"dvprofile8", mk(mediaStreamMeta{dvProfile: &eight}), "", dvNotP5},
		{"bare dovi", mk(mediaStreamMeta{rangeType: "DOVI"}), "", dvP5},
		{"dovi hdr10", mk(mediaStreamMeta{rangeType: "DOVIWithHDR10"}), "", dvNotP5},
		{"hdr10", mk(mediaStreamMeta{rangeType: "HDR10", videoRange: "HDR"}), "", dvNotP5},
		{"emby subtype", mk(mediaStreamMeta{subtype: "DoviProfile5"}), "", dvP5},
		{"dv no profile", mk(mediaStreamMeta{videoRange: "Dolby Vision"}), "", dvSuspect},
		{"filename hint", nil, "Movie.2024.DV.HDR.mkv", dvSuspect},
		{"unknown", nil, "Movie.mkv", dvUnknown},
	}
	for _, c := range cases {
		if got := dvPreDetectOf(c.in, "v1", c.file); got != c.want {
			t.Errorf("%s: got %v want %v", c.name, got, c.want)
		}
	}
}
