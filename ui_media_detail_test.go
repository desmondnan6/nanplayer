package main

import (
	"bytes"
	"context"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func TestGroupEpisodesBySeason(t *testing.T) {
	items := []mediaserver.Item{
		{ID: "a", ParentIndexNumber: 1, IndexNumber: 1},
		{ID: "b", ParentIndexNumber: 1, IndexNumber: 2},
		{ID: "c", ParentIndexNumber: 2, IndexNumber: 1},
	}
	seasons := groupEpisodesBySeason(items)
	if len(seasons) != 2 || seasons[0].season != 1 || seasons[0].start != 0 ||
		len(seasons[0].episodes) != 2 || seasons[1].season != 2 || seasons[1].start != 2 {
		t.Fatalf("seasons = %+v", seasons)
	}
	if groupEpisodesBySeason(nil) != nil {
		t.Fatal("empty list should group to nothing")
	}
}

func TestDetailMetaParts(t *testing.T) {
	item := mediaserver.Item{Name: "示例电影", Year: "2024"}
	detail := &mediaserver.Detail{
		Rating: 8.5, RuntimeMinutes: 166, Genres: []string{"剧情"},
		PremiereDate: "2026-09-23",
		Media: mediaserver.MediaInfo{
			Width: 3840, Height: 2160, HDR: "HDR",
			FrameRate: 23.976, SizeBytes: 16231956480,
		},
	}
	got := strings.Join(detailMetaParts(item, detail, 0), "  ")
	want := "2小时46分钟  2026年9月23日  4K  HDR  23.976FPS  15.12G"
	if got != want {
		t.Fatalf("meta = %q, want %q", got, want)
	}
	if got := detailMetaParts(item, nil, 0); len(got) != 1 || got[0] != "2024" {
		t.Fatalf("seed meta = %v", got)
	}
	if personTypeLabel("Actor") != "演员" || personTypeLabel("Director") != "导演" {
		t.Fatal("person type labels")
	}
}

func TestDetailPlayTarget(t *testing.T) {
	episodes := []mediaserver.Item{
		{ID: "e1", Name: "第一集", Type: "Episode", Playable: true, ParentIndexNumber: 1, IndexNumber: 1},
		{ID: "e2", Name: "第二集", Type: "Episode", Playable: true, ParentIndexNumber: 1, IndexNumber: 2},
	}
	series := &mediaDetailState{
		item:     mediaserver.Item{ID: "s1", Name: "示例剧", Type: "Series", Folder: true},
		episodes: episodes,
	}
	list, index, title, seriesID, ok := detailPlayTarget(series)
	if !ok || len(list) != 2 || index != 0 || title != "示例剧" || seriesID != "s1" {
		t.Fatalf("series target = %v %d %q %q %v", list, index, title, seriesID, ok)
	}
	episode := &mediaDetailState{
		item:     mediaserver.Item{ID: "e2", Name: "第二集", Type: "Episode", Playable: true, SeriesID: "s1", SeriesName: "示例剧"},
		episodes: episodes,
	}
	_, index, title, _, ok = detailPlayTarget(episode)
	if !ok || index != 1 || title != "示例剧" {
		t.Fatalf("episode target = %d %q %v", index, title, ok)
	}
	empty := &mediaDetailState{item: mediaserver.Item{ID: "s2", Name: "空剧", Type: "Series", Folder: true}}
	if _, _, _, _, ok := detailPlayTarget(empty); ok {
		t.Fatal("series without episodes must not be playable")
	}
	movie := &mediaDetailState{item: mediaserver.Item{ID: "m1", Name: "示例电影", Type: "Movie", Playable: true}}
	list, index, _, _, ok = detailPlayTarget(movie)
	if !ok || len(list) != 1 || list[0].ID != "m1" || index != 0 {
		t.Fatalf("movie target = %v %d %v", list, index, ok)
	}
}

func TestSearchAllServersPartialFailure(t *testing.T) {
	servers := []store.MediaServer{
		{ID: 1, ServerName: "慢的库"},
		{ID: 2, ServerName: "坏的库"},
		{ID: 3, ServerName: "快的库"},
	}
	resolve := func(id int64) (mediaserver.Session, error) {
		return mediaserver.Session{ServerName: servers[id-1].ServerName}, nil
	}
	search := func(ctx context.Context, session mediaserver.Session, term string) ([]mediaserver.Item, error) {
		switch session.ServerName {
		case "坏的库":
			return nil, errors.New("无法连接服务器")
		case "慢的库":
			time.Sleep(50 * time.Millisecond)
			return []mediaserver.Item{{ID: "m1", Name: "慢结果", Type: "Movie", Playable: true}}, nil
		default:
			return []mediaserver.Item{{ID: "m2", Name: "快结果", Type: "Movie", Playable: true}}, nil
		}
	}
	hits, failures := searchAllServers(context.Background(), servers, "示例", resolve, search)
	if len(hits) != 2 || hits[0].serverName != "慢的库" || hits[1].serverName != "快的库" {
		t.Fatalf("hits should keep server order despite timing: %+v", hits)
	}
	if len(failures) != 1 || !strings.Contains(failures[0], "坏的库") {
		t.Fatalf("failures = %v", failures)
	}
}

func TestSearchAllServersAllFail(t *testing.T) {
	servers := []store.MediaServer{{ID: 1, ServerName: "甲库"}, {ID: 2, ServerName: "乙库"}}
	resolve := func(id int64) (mediaserver.Session, error) {
		return mediaserver.Session{}, errors.New("登录已失效，请重新登录这台服务器")
	}
	search := func(ctx context.Context, session mediaserver.Session, term string) ([]mediaserver.Item, error) {
		t.Fatal("search must not run without a session")
		return nil, nil
	}
	hits, failures := searchAllServers(context.Background(), servers, "示例", resolve, search)
	if len(hits) != 0 || len(failures) != 2 {
		t.Fatalf("hits = %v failures = %v", hits, failures)
	}
}

// The detail page renders from the seed plus loaded metadata, and
// both the on-screen back button and the system back key return.
func TestMediaDetailViewAndBack(t *testing.T) {
	s := fakeShell()
	s.detail = &mediaDetailState{
		session: mediaserver.Session{ServerName: "示例服务器"},
		item:    mediaserver.Item{ID: "s1", Name: "示例剧", Type: "Series", Folder: true, Year: "2024"},
		detail: &mediaserver.Detail{
			Item:     mediaserver.Item{ID: "s1", Name: "示例剧", Type: "Series", Folder: true, Year: "2024"},
			Overview: "一段示例剧情。", Rating: 8.5, CriticRating: 83,
			OfficialRating: "TV-MA", Genres: []string{"西部", "剧情"},
			People: []mediaserver.Person{{Name: "示例导演", Type: "Director"}},
		},
		extRatings: []mediaserver.ExternalRating{{Source: "TVmaze", Value: "9.2"}},
		episodes: []mediaserver.Item{
			{ID: "e1", Name: "开端", Type: "Episode", Playable: true, ParentIndexNumber: 1, IndexNumber: 1,
				Overview: "第一集的简介。"},
			{ID: "e2", Name: "续集", Type: "Episode", Playable: true, ParentIndexNumber: 2, IndexNumber: 1},
		},
	}
	tt := ui.NewTester(s.view, 390, 844)
	for _, want := range []string{"示例剧", "★", "8.5", "TV-MA", "西部", "剧情",
		"[示例剧 · 第1/2季 · 第1集] 一段示例剧情。", "社区", "影评人", "83%", "TVmaze", "9.2",
		"演职人员", "示例导演", "导演", "季 1", "E01 · 开端", "第一集的简介。",
		"播放第1集", "已看", "收藏"} {
		if !tt.HasText(want) {
			t.Fatalf("detail missing %q, got %v", want, tt.Texts())
		}
	}
	// Only the selected season's cards show until the dropdown picks
	// another season, checked in the panel.
	if tt.HasText("E01 · 续集") {
		t.Fatalf("season 2 card shown before picking it: %v", tt.Texts())
	}
	if err := tt.Click("选择季"); err != nil {
		t.Fatalf("open season dropdown: %v", err)
	}
	if !tt.HasText("✓ 季 1") || !tt.HasText("季 2") {
		t.Fatalf("season panel missing check/options: %v", tt.Texts())
	}
	if err := tt.Click("季 2"); err != nil {
		t.Fatalf("pick season 2: %v", err)
	}
	if !tt.HasText("E01 · 续集") || tt.HasText("E01 · 开端") ||
		!tt.HasText("[示例剧 · 第2/2季 · 第1集]") {
		t.Fatalf("season 2 not selected: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyBack)
	if s.detail != nil {
		t.Fatal("system back did not close the detail page")
	}

	s.detail = &mediaDetailState{
		session: mediaserver.Session{ServerName: "示例服务器"},
		item:    mediaserver.Item{ID: "m1", Name: "示例电影", Type: "Movie", Playable: true},
	}
	s.refresh()
	tt.Frame()
	if err := tt.Click("返回"); err != nil {
		t.Fatalf("click back button: %v", err)
	}
	if s.detail != nil {
		t.Fatal("back button did not close the detail page")
	}
}

// Search hits are labelled with their source server, partial failures
// show as a notice, and tapping a hit opens that server's detail page.
func TestHomeSearchCrossServerResults(t *testing.T) {
	s := fakeShell()
	s.tab = tabHome
	s.home.searchOpen = true
	s.home.searchDone = true
	s.home.searchQuery = "示例"
	s.home.searchNotice = "「坏的库」搜索失败：无法连接服务器"
	s.home.searchResults = []homeSearchHit{
		{item: mediaserver.Item{ID: "m1", Name: "示例电影", Type: "Movie", Playable: true, Year: "2024"},
			session: mediaserver.Session{ServerName: "甲库"}, serverName: "甲库"},
		{item: mediaserver.Item{ID: "m2", Name: "示例剧", Type: "Series", Folder: true},
			session: mediaserver.Session{ServerName: "乙库"}, serverName: "乙库"},
	}
	tt := ui.NewTester(s.view, 390, 844)
	for _, want := range []string{"2024 · 甲库", "乙库", "「坏的库」搜索失败：无法连接服务器"} {
		if !tt.HasText(want) {
			t.Fatalf("search results missing %q, got %v", want, tt.Texts())
		}
	}
	if err := tt.Click("示例剧"); err != nil {
		t.Fatalf("click search hit: %v", err)
	}
	if s.detail == nil || s.detail.item.ID != "m2" || s.detail.session.ServerName != "乙库" {
		t.Fatalf("hit did not open its own server's detail: %+v", s.detail)
	}
}

// A home poster opens the detail page instead of playing directly.
func TestHomePosterOpensDetail(t *testing.T) {
	s := fakeShell()
	s.tab = tabHome
	s.private.servers = []store.MediaServer{{ID: 1, ServerName: "示例服务器"}}
	s.home.mediaLoaded = true
	s.home.mediaAccount = 1
	s.home.mediaSession = mediaserver.Session{ServerName: "示例服务器"}
	s.home.mediaLibs = []homeLibrary{{
		library: mediaserver.Item{ID: "lib1", Name: "电影", Type: "CollectionFolder", Folder: true},
		latest:  []mediaserver.Item{{ID: "m1", Name: "示例电影", Type: "Movie", Playable: true}},
	}}
	tt := ui.NewTester(s.view, 390, 844)
	if err := tt.Click("示例电影"); err != nil {
		t.Fatalf("click poster: %v", err)
	}
	if s.player != nil {
		t.Fatal("poster tap must not start playback directly")
	}
	if s.detail == nil || s.detail.item.ID != "m1" {
		t.Fatalf("poster tap did not open detail: %+v", s.detail)
	}
}

// Browsing a library, a series poster opens its detail page; a folder
// still browses deeper.
func TestMediaBrowsePosterOpensDetail(t *testing.T) {
	s := fakeShell()
	s.tab = tabPrivate
	m := &s.private
	m.session = mediaserver.Session{ServerName: "示例服务器"}
	m.browse = []*mediaPage{
		{item: mediaserver.Item{Name: "示例服务器"}},
		{item: mediaserver.Item{ID: "lib1", Name: "剧集", Type: "CollectionFolder", Folder: true},
			items: []mediaserver.Item{
				{ID: "s1", Name: "示例剧", Type: "Series", Folder: true},
				{ID: "f1", Name: "示例合集", Type: "BoxSet", Folder: true},
			}},
	}
	tt := ui.NewTester(s.view, 390, 844)
	if err := tt.Click("示例剧"); err != nil {
		t.Fatalf("click series poster: %v", err)
	}
	if s.detail == nil || s.detail.item.ID != "s1" {
		t.Fatalf("series poster did not open detail: %+v", s.detail)
	}
	s.detail = nil
	s.refresh()
	tt.Frame()
	// Folder click starts a browse load; with no service session load
	// would run against an empty base URL, so only check it does not
	// open a detail page synchronously via the busy guard.
	m.busy = true
	if err := tt.Click("示例合集"); err != nil {
		t.Fatalf("click folder poster: %v", err)
	}
	if s.detail != nil {
		t.Fatal("folder poster must browse, not open detail")
	}
}

func TestSelectedSeasonAndOverviewPrefix(t *testing.T) {
	episodes := []mediaserver.Item{
		{ID: "e0", ParentIndexNumber: 0, IndexNumber: 1},
		{ID: "e1", ParentIndexNumber: 1, IndexNumber: 1},
		{ID: "e2", ParentIndexNumber: 1, IndexNumber: 2},
		{ID: "e3", ParentIndexNumber: 2, IndexNumber: 1},
	}
	seasons := groupEpisodesBySeason(episodes)
	series := mediaserver.Item{ID: "s1", Name: "示例剧", Type: "Series"}
	d := &mediaDetailState{episodes: episodes}
	// No pick: first season in server order (the specials here).
	if got := selectedSeason(d, series, seasons); got.season != 0 {
		t.Fatalf("default season = %d", got.season)
	}
	// Season 0 has no prefix; picking season 2 does.
	if got := overviewPrefix(d, series); got != "" {
		t.Fatalf("specials prefix = %q", got)
	}
	d.seasonSel, d.seasonPicked = 2, true
	if got := overviewPrefix(d, series); got != "[示例剧 · 第2/2季 · 第1集] " {
		t.Fatalf("prefix = %q", got)
	}
	// Picking the specials is a real pick, not "unset".
	d.seasonSel = 0
	if got := selectedSeason(d, series, seasons); got.season != 0 {
		t.Fatalf("picked specials = %d", got.season)
	}
	// An opened episode defaults to its own season and number.
	d.seasonPicked = false
	episode := mediaserver.Item{ID: "e2", Name: "第二集", Type: "Episode",
		SeriesName: "示例剧", ParentIndexNumber: 1, IndexNumber: 2}
	if got := overviewPrefix(d, episode); got != "[示例剧 · 第1/2季 · 第2集] " {
		t.Fatalf("episode prefix = %q", got)
	}
	// Missing data means no prefix, never an invented one.
	if got := overviewPrefix(&mediaDetailState{}, series); got != "" {
		t.Fatalf("no-episode prefix = %q", got)
	}
	noNumber := &mediaDetailState{episodes: []mediaserver.Item{{ID: "x", ParentIndexNumber: 1}}}
	if got := overviewPrefix(noNumber, series); got != "" {
		t.Fatalf("unnumbered prefix = %q", got)
	}
	if seasonLabel(1) != "季 1" || seasonLabel(0) != "特别篇" {
		t.Fatal("season labels")
	}
}

func TestEpisodeCardTitleAndOverview(t *testing.T) {
	if got := episodeCardTitle(mediaserver.Item{Name: "开端", IndexNumber: 1}); got != "E01 · 开端" {
		t.Fatalf("card title = %q", got)
	}
	if got := episodeCardTitle(mediaserver.Item{IndexNumber: 12}); got != "E12" {
		t.Fatalf("card title = %q", got)
	}
	if got := episodeCardTitle(mediaserver.Item{Name: "特别篇"}); got != "特别篇" {
		t.Fatalf("card title = %q", got)
	}
	long := strings.Repeat("剧", 100)
	if got := episodeOverviewText("  第一行\n第二行  " + long); !strings.HasSuffix(got, "…") ||
		len([]rune(got)) != 85 || strings.Contains(got, "\n") {
		t.Fatalf("overview truncation = %q", got)
	}
	if got := episodeOverviewText("短简介。"); got != "短简介。" {
		t.Fatalf("short overview = %q", got)
	}
}

func TestDetailRatingBadges(t *testing.T) {
	d := &mediaDetailState{
		detail:     &mediaserver.Detail{Rating: 8.1, CriticRating: 83},
		extRatings: []mediaserver.ExternalRating{{Source: "TVmaze", Value: "9.2"}, {Source: "", Value: "1"}},
	}
	badges := detailRatingBadges(d)
	want := []ratingBadge{{"社区", "8.1"}, {"影评人", "83%"}, {"TVmaze", "9.2"}}
	if len(badges) != len(want) {
		t.Fatalf("badges = %+v", badges)
	}
	for i := range want {
		if badges[i] != want[i] {
			t.Fatalf("badge %d = %+v, want %+v", i, badges[i], want[i])
		}
	}
	if got := detailRatingBadges(&mediaDetailState{}); len(got) != 0 {
		t.Fatalf("no ratings = %+v", got)
	}
}

func TestDetailTrailerAudioCommentHelpers(t *testing.T) {
	d := &mediaDetailState{detail: &mediaserver.Detail{
		TrailerURL: "https://example.com/trailer",
		Links:      []mediaserver.ExternalLink{{Name: "豆瓣", URL: "https://example.com/douban"}},
		Sources: []mediaserver.MediaSourceInfo{{Streams: []mediaserver.StreamInfo{
			{Kind: "video", Codec: "hevc"},
			{Kind: "audio", Codec: "aac", Language: "chi"},
		}}},
	}}
	if got := detailStreams(d, "audio"); len(got) != 1 || got[0].Codec != "aac" {
		t.Fatalf("audio streams = %+v", got)
	}
	link, ok := detailCommentLink(d)
	if !ok || link.Name != "豆瓣" {
		t.Fatalf("comment link = %+v %v", link, ok)
	}
	if _, ok := detailCommentLink(&mediaDetailState{}); ok {
		t.Fatal("comment link without detail must be absent")
	}
}

// Switching version must refresh the spec line to that file.
func TestDetailMetaPartsFollowsSource(t *testing.T) {
	item := mediaserver.Item{Name: "示例电影", Year: "2024"}
	detail := &mediaserver.Detail{
		RuntimeMinutes: 100,
		Media:          mediaserver.MediaInfo{Width: 3840, Height: 2160, HDR: "HDR", SizeBytes: 90 << 30},
		Sources: []mediaserver.MediaSourceInfo{
			{ID: "a", SizeBytes: 90 << 30, Streams: []mediaserver.StreamInfo{
				{Kind: "video", Codec: "hevc", Width: 3840, Height: 2160, VideoRange: "HDR", FrameRate: 23.976},
			}},
			{ID: "b", SizeBytes: 8 << 30, Streams: []mediaserver.StreamInfo{
				{Kind: "video", Codec: "h264", Width: 1920, Height: 1080, VideoRange: "SDR", FrameRate: 25},
			}},
		},
	}
	got := strings.Join(detailMetaParts(item, detail, 1), "  ")
	if !strings.Contains(got, "1080P") || strings.Contains(got, "4K") || strings.Contains(got, "HDR") {
		t.Fatalf("meta after version switch = %q", got)
	}
}

// Brown art yields a dark brown page background, not navy.
func TestDominantColor(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	for y := 0; y < 8; y++ {
		for x := 0; x < 8; x++ {
			img.Set(x, y, color.RGBA{160, 110, 70, 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	r, g, b, ok := dominantColor(buf.Bytes())
	if !ok || !(r > g && g > b) || r > 110 {
		t.Fatalf("dominant = %d,%d,%d ok=%v", r, g, b, ok)
	}
	if _, _, _, ok := dominantColor([]byte("nope")); ok {
		t.Fatal("garbage should not yield a color")
	}
}

func TestResumeLabelAndMovieOverviewPrefix(t *testing.T) {
	movie := mediaserver.Item{ID: "m1", Name: "示例片", Type: "Movie", Playable: true}
	d := &mediaDetailState{detail: &mediaserver.Detail{ResumeSeconds: 32, Overview: "简介"}}
	if got := resumeLabel(d, movie); got != "继续播放  00:00:32" {
		t.Fatalf("resume label = %q", got)
	}
	if got := detailOverviewText(d, movie); got != "[示例片] 简介" {
		t.Fatalf("overview = %q", got)
	}
	d.detail.Overview = "[示例片] 简介"
	if got := detailOverviewText(d, movie); got != "[示例片] 简介" {
		t.Fatalf("double prefix = %q", got)
	}
	d.detail.ResumeSeconds = 0
	if got := resumeLabel(d, movie); got != "" {
		t.Fatalf("no resume label = %q", got)
	}
}

// The label and the start position share detailResumeSeconds:
// server ahead of local (watched elsewhere / fresh install) and
// local ahead of server both resolve to the later point.
func TestDetailResumeSecondsTakesLaterOfLocalAndServer(t *testing.T) {
	d := &mediaDetailState{localResume: 300, detail: &mediaserver.Detail{ResumeSeconds: 1800}}
	if got := detailResumeSeconds(d); got != 1800 {
		t.Fatalf("server ahead: resume = %v, want 1800", got)
	}
	d.localResume, d.detail.ResumeSeconds = 1800, 300
	if got := detailResumeSeconds(d); got != 1800 {
		t.Fatalf("local ahead: resume = %v, want 1800", got)
	}
	d.detail = nil
	if got := detailResumeSeconds(d); got != 1800 {
		t.Fatalf("no server detail: resume = %v, want 1800", got)
	}
}
