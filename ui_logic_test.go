package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/videoplayer"

	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/danmaku"
	"github.com/arixbit/xiaomu-mobile/internal/iptv"
	"github.com/arixbit/xiaomu-mobile/internal/jarspider"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
	"github.com/arixbit/xiaomu-mobile/internal/playback"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func TestExternalUpdateURL(t *testing.T) {
	apkInfo := &app.UpdateInfo{
		HasPackage:  true,
		ReleaseURL:  "https://github.com/xu619231923-hash/nanplayer/releases/tag/v9.9.9",
		DownloadURL: "https://dl.arixbit.me/mobile/v9.9.9/xiaomu-9.9.9.apk",
	}
	if got := externalUpdateURL(apkInfo, "ios"); got != apkInfo.ReleaseURL {
		t.Fatalf("iOS opened APK %q, want release page", got)
	}
	if got := externalUpdateURL(apkInfo, "android"); got != apkInfo.DownloadURL {
		t.Fatalf("Android opened %q, want APK", got)
	}

	for _, directIPA := range []string{
		"https://github.com/xu619231923-hash/nanplayer/releases/download/v9.9.9/nanplayer-v9.9.9.ipa",
		"https://cdn.jsdelivr.net/gh/xu619231923-hash/nanplayer@main/mobile/v9.9.9/nanplayer-v9.9.9.ipa",
	} {
		ipaInfo := &app.UpdateInfo{
			HasPackage:  true,
			ReleaseURL:  "https://github.com/xu619231923-hash/nanplayer/releases/tag/v9.9.9",
			DownloadURL: directIPA,
		}
		if got := externalUpdateURL(ipaInfo, "ios"); got != directIPA {
			t.Fatalf("iOS direct IPA opened %q, want %q", got, directIPA)
		}
	}

	for _, fallbackURL := range []string{
		"https://github.com/xu619231923-hash/nanplayer/releases/tag/v9.9.9",
		"https://github.com/xu619231923-hash/nanplayer/releases/download/v9.9.9/xiaomu-9.9.9.ipa",
		"https://example.com/mobile/v9.9.9/nanplayer-v9.9.9.ipa",
		"https://github.com/xu619231923-hash/nanplayer/releases/download/v9.9.9/nanplayer-v9.9.9.ipa?x=1",
	} {
		info := &app.UpdateInfo{
			HasPackage:  true,
			ReleaseURL:  "https://github.com/xu619231923-hash/nanplayer/releases/tag/v9.9.9",
			DownloadURL: fallbackURL,
		}
		if got := externalUpdateURL(info, "ios"); got != info.ReleaseURL {
			t.Fatalf("iOS fallback (%q) opened %q, want release page", fallbackURL, got)
		}
	}
}

func TestIOSUpdateCopy(t *testing.T) {
	s := &shell{}
	direct := &app.UpdateInfo{
		HasUpdate:   true,
		HasPackage:  true,
		ReleaseURL:  "https://github.com/xu619231923-hash/nanplayer/releases/tag/v9.9.9",
		DownloadURL: "https://github.com/xu619231923-hash/nanplayer/releases/download/v9.9.9/nanplayer-v9.9.9.ipa",
	}
	if got := s.updateActionLabelFor(direct, "ios"); got != "下载 IPA（需自签）" {
		t.Fatalf("iOS direct IPA label = %q, want 下载 IPA（需自签）", got)
	}
	if got := updateHintFor(direct, false, "ios"); got != "将在浏览器下载未签名 .ipa 文件，下载后需重新自签才能安装。" {
		t.Fatalf("iOS direct IPA hint = %q", got)
	}

	backupDirect := *direct
	backupDirect.DownloadURL = "https://cdn.jsdelivr.net/gh/xu619231923-hash/nanplayer@main/mobile/v9.9.9/nanplayer-v9.9.9.ipa"
	if got := s.updateActionLabelFor(&backupDirect, "ios"); got != "下载 IPA（需自签）" {
		t.Fatalf("iOS backup direct IPA label = %q, want 下载 IPA（需自签）", got)
	}

	ghFallback := &app.UpdateInfo{
		HasUpdate:   true,
		HasPackage:  true,
		ReleaseURL:  "https://github.com/xu619231923-hash/nanplayer/releases/tag/v9.9.9",
		DownloadURL: "https://github.com/xu619231923-hash/nanplayer/releases/tag/v9.9.9",
	}
	if got := s.updateActionLabelFor(ghFallback, "ios"); got != "查看发布页" {
		t.Fatalf("iOS GitHub fallback label = %q, want 查看发布页", got)
	}
	if got := updateHintFor(ghFallback, false, "ios"); got != "请在发布页的附件中查找 .ipa 文件，下载后需重新自签才能安装。" {
		t.Fatalf("iOS GitHub fallback hint = %q", got)
	}

	apkURL := &app.UpdateInfo{
		HasUpdate:   true,
		HasPackage:  true,
		ReleaseURL:  "https://github.com/xu619231923-hash/nanplayer/releases/tag/v9.9.9",
		DownloadURL: "https://dl.arixbit.me/mobile/v9.9.9/xiaomu-9.9.9.apk",
	}
	if got := s.updateActionLabelFor(apkURL, "ios"); got != "查看发布页" {
		t.Fatalf("iOS APK URL label = %q, want 查看发布页", got)
	}
	if got := updateHintFor(apkURL, false, "ios"); got != "请在发布页的附件中查找 .ipa 文件，下载后需重新自签才能安装。" {
		t.Fatalf("iOS APK URL hint = %q", got)
	}
}

func TestCancelledDownloadCannotFinishItsRetry(t *testing.T) {
	s := &shell{}
	old, cancel := context.WithCancel(t.Context())
	s.settings.updateCtx, s.settings.updateCancel = old, cancel
	s.settings.sheet = setSheetUpdate
	s.goBack()
	if old.Err() != context.Canceled || s.settings.sheet != setSheetNone {
		t.Fatal("back did not cancel the download and dismiss its sheet")
	}
	retry := t.Context()
	s.settings.updateCtx = retry
	s.settings.sheet = setSheetUpdate
	s.settings.updateProgress = 42
	s.finishUpdate(old, nil, "旧下载完成")
	if s.settings.updateCtx != retry || s.settings.sheet != setSheetUpdate || s.settings.updateProgress != 42 || s.settings.notice != "" {
		t.Fatal("stale download changed the active update")
	}
}

func TestProgressFraction(t *testing.T) {
	cases := []struct {
		pos, dur, want float64
	}{
		{0, 0, 0}, {10, 0, 0}, {0, 100, 0}, {50, 100, 0.5},
		{100, 100, 1}, {120, 100, 1}, {-5, 100, 0},
	}
	for _, tc := range cases {
		if got := progressFraction(tc.pos, tc.dur); got != tc.want {
			t.Errorf("progressFraction(%v,%v) = %v, want %v", tc.pos, tc.dur, got, tc.want)
		}
	}
}

func TestPlaybackKeepsScreenAwakeOnlyWhilePlaying(t *testing.T) {
	p := &playerState{}
	var held, acquired bool
	keepAwake := func(_ string, display bool) func() {
		if held || !display {
			t.Fatal("playback should acquire one display assertion at a time")
		}
		held, acquired = true, true
		return func() {
			if !held {
				t.Fatal("playback released an inactive display assertion")
			}
			held = false
		}
	}
	for _, st := range []videoplayer.State{
		{},
		{Playing: true},
		{Playing: true, Position: time.Second},
		{Ready: true},
		{Playing: true},
		{Playing: true, Ended: true},
		{Playing: true},
		{Playing: true, Error: "test error"},
		{Playing: true},
	} {
		p.updateScreenAwake(st.Playing && !st.Ended && st.Error == "", keepAwake)
		if held != (st.Playing && !st.Ended && st.Error == "") {
			t.Fatalf("display assertion does not match playback state %+v", st)
		}
	}
	(&shell{}).teardownEngine(p)
	if held || p.releaseAwake != nil || !acquired {
		t.Fatal("closing the player should release its display assertion")
	}
}

func TestPlaybackStaysPausedWhenAppReturns(t *testing.T) {
	p := &playerState{
		bufferAfter:  time.Now(),
		pictureInput: pictureGesture{mode: pictureBrightness},
		levelsReady:  true,
		vp:           videoplayer.State{Ready: true, Playing: true, Position: 19 * time.Second, Duration: time.Minute},
	}
	released := false
	p.releaseAwake = func() { released = true }
	s := &shell{player: p}
	s.setPlaybackInactive(true)
	if !s.playbackInactive || !p.backgroundPaused || p.playRequested() || !released || p.levelsReady {
		t.Fatal("leaving the app should suspend playback and release the display assertion")
	}
	if p.pictureInput != (pictureGesture{}) || p.startPos != 19 {
		t.Fatal("leaving the app should cancel the gesture and preserve the playback position")
	}
	s.playbackActivated(false)
	if !s.playbackInactive {
		t.Fatal("an activation without a visible window should leave playback inactive")
	}
	s.playbackActivated(true)
	if s.playbackInactive || !p.backgroundPaused || p.playRequested() || p.releaseAwake != nil {
		t.Fatal("returning to the app should leave playback paused")
	}
	p.vp.Position = 0 // a late report from the interrupted player
	if p.canRecordPosition() || p.startPos != 19 || !p.controlsVisible(time.Now()) {
		t.Fatal("returning should expose Play and keep the pre-lock position despite a stale player report")
	}
	p.seekPlayback(&picturePlaybackLog{}, 27*time.Second)
	if p.startPos != 27 {
		t.Fatal("a new seek after unlocking should replace the pre-lock position")
	}
}

func TestEpisodeLine(t *testing.T) {
	cases := map[string]string{
		"":        "",
		"  ":      "",
		"3":       "看到第3集",
		"03":      "看到第3集",
		"第3集":     "看到第3集",
		"EP3":     "看到EP3",
		"  第12集 ": "看到第12集",
	}
	for in, want := range cases {
		if got := episodeLine(in); got != want {
			t.Errorf("episodeLine(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCwCardsAndEmptySection(t *testing.T) {
	if showContinueSection(cwCards(nil)) {
		t.Error("empty history must hide the section")
	}
	cards := cwCards([]store.History{
		{Name: "甲剧", Episode: "3", Pic: "https://example.com/a.jpg", Position: 30, Duration: 60},
		{Name: "乙片", Position: 0, Duration: 0},
	})
	if !showContinueSection(cards) || len(cards) != 2 {
		t.Fatalf("cards = %+v", cards)
	}
	if cards[0].Episode != "看到第3集" || cards[0].Progress != 0.5 {
		t.Errorf("card0 = %+v", cards[0])
	}
	if cards[1].Episode != "" || cards[1].Progress != 0 {
		t.Errorf("card1 = %+v", cards[1])
	}
}

func TestFailureText(t *testing.T) {
	for _, class := range []library.Class{
		library.ClassTimeout, library.ClassNetwork, library.ClassParse,
		library.ClassUnsupported, library.ClassAuth, library.ClassPlatform,
		library.ClassNone,
	} {
		got := failureText(&library.Failure{Class: class, Err: errors.New("raw-secret-boom")})
		if got == "" {
			t.Errorf("class %q: empty text", class)
		}
		if got == "raw-secret-boom" {
			t.Errorf("class %q leaked raw error", class)
		}
	}
	if got := failureText(nil); got != "" {
		t.Errorf("nil failure = %q", got)
	}
	untrusted := &library.Failure{Class: library.ClassAuth, Err: jarspider.ErrUntrusted}
	if got := failureText(untrusted); got != jarUntrustedText {
		t.Errorf("untrusted failure = %q, want %q", got, jarUntrustedText)
	}
	if got := detailErrorText(untrusted); got != jarUntrustedText {
		t.Errorf("detail untrusted = %q, want %q", got, jarUntrustedText)
	}
	if got := playerErrorText(untrusted); got != jarUntrustedText {
		t.Errorf("player untrusted = %q, want %q", got, jarUntrustedText)
	}
	if got := playerErrorText(jarspider.ErrUntrusted); got != jarUntrustedText {
		t.Errorf("direct untrusted = %q, want %q", got, jarUntrustedText)
	}
	nativeErr := &library.Failure{
		Class: library.ClassUnsupported,
		Err:   fmt.Errorf("dlopen libfoo.so failed: %w", errors.Join(jarspider.ErrNativeLibrary, jarspider.ErrUnsupportedSpider)),
	}
	if got := detailErrorText(nativeErr); got != jarNativeLibraryText {
		t.Errorf("detail native library = %q, want %q", got, jarNativeLibraryText)
	}
	compatErr := &library.Failure{
		Class: library.ClassUnsupported,
		Err:   fmt.Errorf("NoClassDefFoundError okhttp: %w", jarspider.ErrUnsupportedSpider),
	}
	if got := detailErrorText(compatErr); got != jarUnsupportedSpiderText {
		t.Errorf("detail unsupported spider = %q, want %q", got, jarUnsupportedSpiderText)
	}
	nonJar := &library.Failure{Class: library.ClassUnsupported, Err: errors.New("raw-python-detail")}
	if got := failureText(nonJar); got != failureClassTexts[library.ClassUnsupported] {
		t.Errorf("non-jar unsupported = %q, want %q", got, failureClassTexts[library.ClassUnsupported])
	}
}

func TestLiveGroupsOf(t *testing.T) {
	groups := liveGroupsOf(app.LiveResult{Groups: []app.LiveGroup{
		{Name: "央视", Channels: []app.LiveChannel{
			{SourceID: 1, SourceName: "示例源", Channel: iptv.Channel{Name: "CCTV-1", Logo: "https://example.com/l.png"}, Favorite: true},
			{SourceID: 1, SourceName: "示例源", Channel: iptv.Channel{Name: "CCTV-5"}},
		}},
		{Name: "卫视", Channels: []app.LiveChannel{
			{SourceID: 2, SourceName: "另一源", Channel: iptv.Channel{Name: "湖南卫视"}},
		}},
	}})
	if len(groups) != 2 || liveChannelCount(groups) != 3 {
		t.Fatalf("groups = %+v", groups)
	}
	row := groups[0].Channels[0]
	if row.Name != "CCTV-1" || !row.Favorite || row.SourceID != 1 || row.Group != "央视" || row.SourceName != "示例源" {
		t.Errorf("row = %+v", row)
	}
	if got := liveGroupsOf(app.LiveResult{}); len(got) != 0 || liveChannelCount(got) != 0 {
		t.Errorf("empty result = %+v", got)
	}
}

func TestLiveFailureText(t *testing.T) {
	if got := liveFailureText("示例源"); got != "「示例源」没拉到，检查网络后重试" {
		t.Errorf("got %q", got)
	}
	if got := liveFailureText(""); got != "「直播源」没拉到，检查网络后重试" {
		t.Errorf("got %q", got)
	}
}

func TestImportErrorText(t *testing.T) {
	if got := importErrorText(nil); got != "" {
		t.Errorf("nil = %q", got)
	}
	const known = "这个地址里没有影视站点，也没有直播频道"
	if got := importErrorText(errors.New(known)); got != known {
		t.Errorf("known wording must pass through, got %q", got)
	}
	if got := importErrorText(errors.New("dial timeout")); got != "导入没成功：dial timeout" {
		t.Errorf("generic = %q", got)
	}
}

func TestPanRowsOf(t *testing.T) {
	rows := panRowsOf([]app.PanProviderState{
		{Label: "夸克网盘", LoggedIn: true},
		{Label: "百度网盘", LoggedIn: false},
	})
	if rows[0].StatusText != "已添加授权" || rows[0].ActionText != "移除授权" || !rows[0].LoggedIn {
		t.Errorf("row0 = %+v", rows[0])
	}
	if rows[1].StatusText != "未添加授权" || rows[1].ActionText != "添加授权" || rows[1].LoggedIn {
		t.Errorf("row1 = %+v", rows[1])
	}
}

func TestPixelQualityTextUsesTheRealFrame(t *testing.T) {
	for _, tc := range []struct {
		w, h int
		want string
	}{
		{0, 0, ""},
		{1920, 1080, "1080P"},
		{1080, 1920, "1080P"},
		{1280, 720, "720P"},
		{1920, 800, "800P"},
		{2560, 1440, "2K"},
		{3840, 2160, "4K"},
		{854, 480, "480P"},
	} {
		if got := pixelQualityText(tc.w, tc.h); got != tc.want {
			t.Errorf("pixelQualityText(%d,%d) = %q, want %q", tc.w, tc.h, got, tc.want)
		}
	}
	p := &playerState{}
	p.vp.Width, p.vp.Height = 1280, 720
	p.opened = &playback.Opened{Stream: 0, Streams: []catalog.Stream{{Quality: "1080p", Label: "高清"}}}
	if p.qualityBadge() != "720P" {
		t.Fatalf("measured frame should beat the source label, got %q", p.qualityBadge())
	}
	p.vp.Width, p.vp.Height = 0, 0
	if p.qualityBadge() != "1080P" {
		t.Fatalf("before a frame, the source quality should show, got %q", p.qualityBadge())
	}
}

func TestQualityIndex(t *testing.T) {
	if qualityIndex("") != 0 || qualityIndex("auto") != 0 || qualityIndex("1080P") != 3 || qualityIndex("original") != 4 || qualityIndex("720p") != 0 {
		t.Error("quality index mapping wrong")
	}
	if len(qualityLabels) != len(qualityValues) {
		t.Error("quality labels/values length mismatch")
	}
}

// --- 详情/播放 ---

func detailFixture() catalog.Detail {
	return catalog.Detail{
		Name: "示例剧", Year: "2024", Type: "电视剧",
		Sources: []catalog.Source{
			{Name: "线路一", Episodes: []catalog.Episode{{Name: "第1集", ID: "a1"}, {Name: "第2集", ID: "a2"}, {Name: "第3集", ID: "a3"}}},
			{Name: "线路二", Episodes: []catalog.Episode{{Name: "01", ID: "b1"}, {Name: "02", ID: "b2"}}},
		},
	}
}

func TestEpisodeIndexByName(t *testing.T) {
	eps := detailFixture().Sources[0].Episodes
	if episodeIndexByName(eps, "第2集") != 1 {
		t.Error("exact match failed")
	}
	if episodeIndexByName(eps, "02") != 1 {
		t.Error("number match failed")
	}
	if episodeIndexByName(eps, "EP3") != 2 {
		t.Error("EP match failed")
	}
	if episodeIndexByName(eps, "第9集") != -1 || episodeIndexByName(eps, "") != -1 {
		t.Error("miss should be -1")
	}
	if episodeNumberOf("第03集") != 3 || episodeNumberOf("EP12") != 12 || episodeNumberOf("正片") != 0 {
		t.Error("episodeNumberOf wrong")
	}
}

func TestEpisodeChipLabel(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{"第2集", "2"},
		{"第 03 集", "03"},
		{"第十二集", "十二"},
		{"第2集（加长版）", "第2集（加长版）"},
		{"第一部花絮合集", "第一部花絮合集"},
		{"正片", "正片"},
	} {
		if got := episodeChipLabel(tc.input); got != tc.want {
			t.Errorf("episodeChipLabel(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestPanEpisodeNamesAndSelection(t *testing.T) {
	eps := []catalog.Episode{
		{Name: "示例剧.2024.S01E10.4K", ID: "pan://quark?sid=test&fid=1"},
		{Name: "示例剧.2024.S02E02.4K", ID: "pan://quark?sid=test&fid=2"},
		{Name: "示例剧.2024.S02E10.4K", ID: "pan://quark?sid=test&fid=3"},
	}
	if got := episodeNames(eps); got[2] != "S02E10" {
		t.Errorf("expected compact season and episode, got %q", got[2])
	}
	if got := episodeIndexByName(eps, "示例剧.s02e10.1080p"); got != 2 {
		t.Errorf("source switch lost the selected season/episode: %d", got)
	}
	if got := episodeIndexByName(eps, "S03E10"); got != -1 {
		t.Errorf("matched another season: %d", got)
	}
	eps = append(eps, catalog.Episode{Name: "示例剧.2024.S02E10.1080p", ID: "pan://quark?sid=test&fid=4"})
	if got := episodeNames(eps); got[2] != eps[2].Name || got[3] != eps[3].Name {
		t.Error("different versions of the same episode must remain distinguishable")
	}
}

func TestPanLoginHint(t *testing.T) {
	err := &library.Failure{Class: library.ClassAuth, Err: &pan.AuthRequiredError{Provider: pan.ProviderQuark, Reason: "private error"}}
	want := "请到「设置 → 网盘账号」检查夸克网盘授权"
	if playerErrorText(err) != want || detailErrorText(err) != want {
		t.Errorf("missing drive-specific guidance: %q / %q", playerErrorText(err), detailErrorText(err))
	}
}

func TestFormatClockAndRate(t *testing.T) {
	if formatClock(0) != "0:00" || formatClock(754*time.Second) != "12:34" || formatClock(3723*time.Second) != "1:02:03" {
		t.Error("formatClock wrong")
	}
	if rateLabel(1) != "1.0×" || rateLabel(1.5) != "1.5×" || rateLabel(0.75) != "0.75×" {
		t.Error("rateLabel wrong")
	}
}

func TestEstimatedMediaPosition(t *testing.T) {
	now := time.Now()
	p := &playerState{rate: 2}
	p.vp.Playing = true
	p.vp.Position = time.Second
	p.anchorPos = time.Second
	p.anchorAt = now
	if got, want := p.estimatedMediaPosition(now.Add(100*time.Millisecond)), time.Second+200*time.Millisecond; got != want {
		t.Fatalf("playing clock = %v, want %v", got, want)
	}
	if got := p.estimatedMediaPosition(now.Add(5 * time.Second)); got != time.Second+danmakuClockLead {
		t.Fatalf("lead cap = %v, want %v", got, time.Second+danmakuClockLead)
	}
	p.vp.Playing = false
	if got := p.estimatedMediaPosition(now.Add(time.Second)); got != time.Second {
		t.Fatalf("paused clock = %v", got)
	}
	p.vp.Playing = true
	p.anchorPos = time.Second
	p.anchorAt = time.Now()
	p.setPlaybackRate(1)
	if p.rate != 1 || p.anchorPos < time.Second || p.anchorPos > time.Second+20*time.Millisecond {
		t.Fatalf("rate change anchor = %v at %v", p.anchorPos, p.rate)
	}
}

func TestDanmakuFollowsSelectionWithinPlayer(t *testing.T) {
	p := &playerState{
		title: "示例剧 高清", dmPrefs: defaultDanmakuPrefs(),
		detail: catalog.Detail{Sources: []catalog.Source{{Episodes: []catalog.Episode{
			{Name: "第1集"}, {Name: "第2集"}, {Name: "第5集"},
		}}}},
	}
	s := &shell{player: p}
	first := p.beginPlayerRequest()
	defer func() { p.cancel() }()
	p.syncDanmakuQuery()
	p.dmListTitle, p.dmQuery = "示例剧", "尚未搜索的输入"
	cand := danmaku.Episode{ID: "101", AnimeID: "show:youku", Name: "【优酷】 第1集"}
	s.useDanmaku(p, cand, []danmaku.Comment{{Text: "第一集"}}, p.dmListTitle)
	for i, want := range []string{"2", "5"} {
		p.epIdx = i + 1
		p.beginPlayerRequest()
		s.resetEpisodeDanmaku(p)
		p.syncDanmakuQuery()
		if first.Err() != context.Canceled || len(p.dmRaw) != 0 || p.dmSource.ID != "" || p.dmCounts != nil {
			t.Fatal("previous request or comments survived the episode change")
		}
		if p.dmQuery != "示例剧" || p.dmEp != want || p.dmSeriesID != cand.AnimeID {
			t.Fatalf("episode %s: query %q number %q series %q", want, p.dmQuery, p.dmEp, p.dmSeriesID)
		}
		cand.ID = "10" + want
		s.useDanmaku(p, cand, []danmaku.Comment{{Text: "本集"}}, "")
	}
	next := &playerState{title: "另一部剧"}
	if next.danmakuTitle() != next.title || next.dmSeriesID != "" {
		t.Fatal("a new player inherited the previous show's selection")
	}
}

func TestDanmakuPrefsAndFilter(t *testing.T) {
	p := danmakuPrefs{Size: 99, Opacity: 2, Speed: 9, Area: 0, Density: "x"}.normalized()
	if p.Size != danmakuDefaultSize || p.Opacity != danmakuDefaultOpacity || p.Speed != 0.5 || p.Area != 0.5 || p.Density != "" {
		t.Errorf("normalized = %+v", p)
	}
	comments := []danmaku.Comment{
		{Time: time.Second, Mode: 1, Color: 0xffffff, Text: "前方高能"},
		{Time: 2 * time.Second, Mode: 1, Color: 0xffffff, Text: "剧透警告"},
		{Time: 3 * time.Second, Mode: 5, Color: 0xffffff, Text: "顶部弹幕"},
	}
	got := filterDanmaku(comments, danmakuPrefs{Blocked: "剧透", HideTop: true})
	if len(got) != 1 || got[0].Text != "前方高能" {
		t.Errorf("filtered = %+v", got)
	}
	if rows, gap := danmakuDensityParams("low"); rows != 4 || gap != 48 {
		t.Error("low density params wrong")
	}
	if rows, gap := danmakuDensityParams("high"); rows != 18 || gap != 8 {
		t.Error("high density params wrong")
	}
	if rows, gap := danmakuDensityParams(""); rows != 12 || gap != 12 {
		t.Error("default density params wrong")
	}
	if clampDanmakuOffset(time.Minute) != 10*time.Second || clampDanmakuOffset(-time.Minute) != -10*time.Second {
		t.Error("offset clamp wrong")
	}
}

func TestDanmakuStatusText(t *testing.T) {
	if danmakuStatusText(app.DanmakuMatched, 42, nil) != "已加载 42 条" {
		t.Error("matched text wrong")
	}
	if danmakuStatusText(app.DanmakuCandidates, 0, nil) != "没有匹配到弹幕，请手动搜索" ||
		danmakuStatusText(app.DanmakuEmpty, 0, nil) != "没有匹配到弹幕，请手动搜索" {
		t.Error("unmatched text wrong")
	}
	if danmakuStatusText(app.DanmakuMatched, 0, errors.New("x")) != "匹配失败，点这里手动搜" {
		t.Error("error text wrong")
	}
}

func TestPlayerErrorText(t *testing.T) {
	f := &library.Failure{Class: library.ClassNetwork, Err: errors.New("boom")}
	if playerErrorText(f) != failureText(f) {
		t.Error("classified error should reuse failure wording")
	}
	if playerErrorText(errors.New("raw")) != "播放失败，检查网络后重试" {
		t.Error("raw error wording wrong")
	}
	if playerErrorText(nil) != "" || detailErrorText(nil) != "" {
		t.Error("nil should be empty")
	}
}

func TestDensityPctMapping(t *testing.T) {
	if densityPctFromValue("low") != 20 || densityPctFromValue("") != 50 || densityPctFromValue("high") != 80 {
		t.Error("pct from value wrong")
	}
	cases := map[float64]string{0: "low", 34: "low", 35: "", 50: "", 65: "", 66: "high", 100: "high"}
	for pct, want := range cases {
		if got := densityValueFromPct(pct); got != want {
			t.Errorf("densityValueFromPct(%v) = %q, want %q", pct, got, want)
		}
	}
	// Round-trip: every stored value survives pct→value.
	for _, v := range []string{"", "low", "high"} {
		if got := densityValueFromPct(densityPctFromValue(v)); got != v {
			t.Errorf("round trip %q -> %q", v, got)
		}
	}
}
