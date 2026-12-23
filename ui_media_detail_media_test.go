package main

import (
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
)

func boolPtr(v bool) *bool { return &v }

// Media-info rows follow the SenPlayer field order and skip
// whatever the server did not report.
func TestStreamInfoRows(t *testing.T) {
	video := mediaserver.StreamInfo{
		Kind: "video", Title: "4K HEVC", Codec: "hevc",
		Width: 3840, Height: 2160, FrameRate: 23.976, BitRate: 61200000,
		VideoRange: "HDR", Profile: "Main 10", Level: 153, AspectRatio: "16:9",
		Interlaced: boolPtr(false), ColorPrimaries: "bt2020",
		ColorSpace: "bt2020nc", ColorTransfer: "smpte2084", PixelFormat: "yuv420p10le",
	}
	var got []string
	for _, pair := range streamInfoRows(video) {
		got = append(got, pair[0]+" "+pair[1])
	}
	want := "标题 4K HEVC|编码 hevc|分辨率 3840x2160|帧率 23.976|比特率 61.2mbps|" +
		"动态范围 HDR|配置 Main 10|等级 153.0|长宽比 16:9|交错 否|基色 bt2020|" +
		"色域 bt2020nc|色偏 smpte2084|像素格式 yuv420p10le"
	if strings.Join(got, "|") != want {
		t.Fatalf("video rows = %v", got)
	}

	audio := mediaserver.StreamInfo{
		Kind: "audio", Title: "英语 DTS 5.1", Language: "English",
		ChannelLayout: "5.1(side)", Channels: 6, Codec: "dts",
		BitRate: 3784000, SampleRate: 48000, Profile: "DTS-HD MA", Default: true,
	}
	got = got[:0]
	for _, pair := range streamInfoRows(audio) {
		got = append(got, pair[0]+" "+pair[1])
	}
	want = "标题 英语 DTS 5.1|语言 English|布局 5.1(side)|声道 6|编码 dts|" +
		"比特率 3784kbps|采样率 48000Hz|配置 DTS-HD MA|外部 否|默认 是"
	if strings.Join(got, "|") != want {
		t.Fatalf("audio rows = %v", got)
	}

	// A bare stream shows only what exists; interlaced unknown is
	// omitted, not guessed as 否.
	bare := streamInfoRows(mediaserver.StreamInfo{Kind: "video", Codec: "h264"})
	if len(bare) != 1 || bare[0] != [2]string{"编码", "h264"} {
		t.Fatalf("bare rows = %v", bare)
	}
	sub := streamInfoRows(mediaserver.StreamInfo{
		Kind: "subtitle", Language: "chi", Codec: "subrip", External: true, Forced: true,
	})
	if len(sub) != 5 || sub[4] != [2]string{"强制", "是"} {
		t.Fatalf("subtitle rows = %v", sub)
	}
}

// The detail page's lower half: links pills and media-info cards,
// with a version picker switching the source shown.
func TestDetailLinksAndMediaInfoView(t *testing.T) {
	s := fakeShell()
	s.detail = &mediaDetailState{
		session: mediaserver.Session{ServerName: "示例服务器"},
		item:    mediaserver.Item{ID: "m1", Name: "示例电影", Type: "Movie", Playable: true},
		detail: &mediaserver.Detail{
			Item:  mediaserver.Item{ID: "m1", Name: "示例电影", Type: "Movie", Playable: true},
			Links: []mediaserver.ExternalLink{{Name: "豆瓣", URL: "https://movie.douban.com/subject/12345/"}},
			Sources: []mediaserver.MediaSourceInfo{
				{Name: "4K版", Streams: []mediaserver.StreamInfo{
					{Kind: "video", Title: "4K HEVC", Codec: "hevc", Width: 3840, Height: 2160},
					{Kind: "audio", Codec: "dts", Channels: 6},
				}},
				{Name: "1080版", Streams: []mediaserver.StreamInfo{
					{Kind: "video", Title: "1080P AVC", Codec: "h264", Width: 1920, Height: 1080},
				}},
			},
		},
	}
	tt := ui.NewTester(s.view, 390, 844)
	for _, want := range []string{"链接", "豆瓣", "媒体信息", "4K版", "1080版", "▣ 视频", "4K HEVC", "3840x2160", "♪ 音频", "dts"} {
		if !tt.HasText(want) {
			t.Fatalf("detail missing %q, got %v", want, tt.Texts())
		}
	}
	if err := tt.Click("1080版"); err != nil {
		t.Fatalf("click version: %v", err)
	}
	tt.Frame()
	if !tt.HasText("1080P AVC") || tt.HasText("4K HEVC") {
		t.Fatalf("version switch did not swap streams, got %v", tt.Texts())
	}
}
