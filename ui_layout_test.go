package main

import (
	"context"
	"fmt"
	"image/color"
	"testing"
	"testing/synctest"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/danmaku"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func TestPageHeadersUseTopInsetOnce(t *testing.T) {
	for _, tc := range []struct {
		name  string
		label string
		open  func(*shell)
	}{
		{"home", "当前服务器 NanPlayer", func(s *shell) { s.tab = tabHome }},
		{"live", "直播频道", func(s *shell) { s.tab = tabLive }},
		{"settings", "NanPlayer", func(s *shell) { s.tab = tabSettings }},
		{"cloud accounts", "网盘账号", func(s *shell) { s.tab, s.settings.panOpen = tabSettings, true }},
		{"QR scanner", "扫码导入", func(s *shell) { s.scan = &scanState{} }},
		{"portrait player", "返回", func(s *shell) { s.player = &playerState{opening: true} }},
		{"fullscreen player", "退出全屏", func(s *shell) { s.player = &playerState{opening: true, fullscreen: true} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const topInset = 24
			s := fakeShell()
			tc.open(s)
			tt := ui.NewTester(s.view, 320, 700)
			base, ok := tt.Find(tc.label)
			if !ok {
				t.Fatalf("header control %q is missing", tc.label)
			}

			tt.SetInsets(topInset, 0, 16, 0)
			inset, ok := tt.Find(tc.label)
			if !ok || inset.Y-base.Y != topInset {
				t.Fatalf("%q should move down by one top inset: base %+v, with inset %+v", tc.label, base, inset)
			}

			if tc.name != "home" { // home hero art bleeds behind the status bar
				bg := tt.Image().RGBAAt(160, topInset/4)
				want := colBG
				if bg.R != want.R || bg.G != want.G || bg.B != want.B || bg.A != want.A {
					t.Errorf("top inset background = %v, want %v", bg, want)
				}
			}
		})
	}
}

func TestNarrowPageRowsStayInsideTheirMargins(t *testing.T) {
	for _, tc := range []struct {
		name  string
		tab   int
		label string
	}{
		{"settings", tabSettings, "›"},
		{"live", tabLive, "收藏 CCTV-1"},
		{"live search", tabLive, "搜索频道"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeShell()
			s.tab = tc.tab
			tt := ui.NewTester(s.view, 320, 700)
			tt.SetInsets(24, 0, 16, 0)
			r, ok := tt.Find(tc.label)
			if !ok || r.X+r.W > 304 {
				t.Fatalf("trailing control %q must fit before the page margin: %+v", tc.label, r)
			}
		})
	}
}

func TestImportSheetFitsAboveKeyboard(t *testing.T) {
	s := fakeShell()
	s.tab = tabSettings
	s.settings.sheet = setSheetImportLive
	tt := ui.NewTester(s.view, 320, 700)
	tt.SetInsets(24, 0, 310, 0)
	for _, label := range []string{"导入直播源", "直播源地址（M3U / TXT 频道表链接）", "导入"} {
		r, ok := tt.Find(label)
		if !ok || r.H <= 0 || r.Y < 24 || r.Y+r.H > 390 {
			t.Errorf("%q must be visible above the keyboard: %+v", label, r)
		}
	}
}

func TestPlaybackErrorKeepsRetryClear(t *testing.T) {
	s := fakeShell()
	s.player = &playerState{title: "示例", live: true}
	s.player.vp.Error = "media error"
	tt := ui.NewTester(s.view, 320, 700)
	tt.SetInsets(24, 0, 16, 0)
	if !tt.HasText("重试") || tt.HasText("▶") {
		t.Fatal("a playback error must show the retry action without a play control over it")
	}
}

func TestFullscreenControlsAndPanelsStayReachable(t *testing.T) {
	s := fakeShell()
	s.player = &playerState{
		title: "一部标题很长的示例影片", fullscreen: true, rate: 1,
		sources: []detailSource{{label: "原片源"}, {label: "备用片源"}},
		detail: catalog.Detail{Sources: []catalog.Source{{Episodes: []catalog.Episode{
			{Name: "第1集"}, {Name: "第2集"}, {Name: "第3集"},
		}}}},
		epIdx: 1,
	}
	tt := ui.NewTester(s.view, 568, 320)
	tt.SetInsets(0, 30, 16, 20)
	for _, label := range []string{"退出全屏", s.player.displayTitle(), "锁屏", "快退10秒", "播放", "快进10秒", "上一集", "下一集", "选集", "更多"} {
		bounds, ok := tt.Find(label)
		if !ok || bounds.X < 20 || bounds.X+bounds.W > 538 || bounds.Y+bounds.H > 304 {
			t.Fatalf("%q should fit inside the landscape safe area: %+v", label, bounds)
		}
	}
	for _, action := range []struct {
		label string
		panel int
	}{
		{"选集", panelEpisodes},
		{"关闭面板", panelNone},
		{"更多", panelMore},
		{"关闭面板", panelNone},
	} {
		if err := tt.Click(action.label); err != nil {
			t.Fatal(err)
		}
		if s.player.panel != action.panel {
			t.Fatalf("tap on %s opened panel %d, want %d", action.label, s.player.panel, action.panel)
		}
		if action.panel == panelEpisodes {
			back, backOK := tt.Find("退出全屏")
			close, closeOK := tt.Find("关闭面板")
			if !backOK || !closeOK || back.Y != close.Y || back.H != close.H {
				t.Fatalf("the episode drawer and back button should share the top row: back %+v, close %+v", back, close)
			}
			if !tt.HasText("可选源") || !tt.HasText("原片源") || !tt.HasText("备用片源") {
				t.Fatal("the landscape episode drawer should expose the saved and alternative sources")
			}
		}
	}
	if err := tt.Click("倍速"); err != nil {
		t.Fatal(err)
	}
	if s.player.panel != panelNone || s.player.rate != 1.25 {
		t.Fatalf("speed should cycle in place, panel %d rate %v", s.player.panel, s.player.rate)
	}
	back, _ := tt.Find("快退10秒")
	play, _ := tt.Find("播放")
	fwd, _ := tt.Find("快进10秒")
	lock, _ := tt.Find("锁屏")
	mid := float32(568) / 2
	if play.X > mid || play.X+play.W < mid || back.X+back.W > play.X || fwd.X < play.X+play.W || lock.X < fwd.X+fwd.W {
		t.Fatalf("play stays centered, skips sit beside it, lock sits on the right: back %+v play %+v fwd %+v lock %+v", back, play, fwd, lock)
	}
	if err := tt.Click("锁屏"); err != nil {
		t.Fatal(err)
	}
	if !s.player.locked || tt.HasText("更多") {
		t.Fatal("locking should hide playback controls")
	}
	if unlock, ok := tt.Find("解锁"); !ok || unlock != lock {
		t.Fatalf("the lock button should stay in place after locking: before %+v after %+v", lock, unlock)
	}
	if err := tt.Click("解锁"); err != nil {
		t.Fatal(err)
	}
	if s.player.locked || !tt.HasText("更多") {
		t.Fatal("unlocking should restore playback controls")
	}
}

func TestLandscapePlayerButtonsShowPressFeedback(t *testing.T) {
	s := fakeShell()
	s.player = &playerState{fullscreen: true, rate: 1}
	tt := ui.NewTester(s.view, 568, 320)
	tt.SetInsets(0, 30, 16, 20)
	for _, label := range []string{"快退10秒", "快进10秒", "锁屏", "解锁"} {
		bounds, ok := tt.Find(label)
		if !ok {
			t.Fatalf("missing %q button", label)
		}
		x, y := bounds.X+bounds.W/2, bounds.Y+bounds.H/2
		background := func() color.RGBA { return tt.Image().RGBAAt(int(x), int(bounds.Y)+8) }
		idle := background()
		tt.FingerDown(ui.Point{X: x, Y: y})
		if pressed := background(); pressed.R <= idle.R || pressed.R <= pressed.G {
			t.Errorf("%q should show an accent-colored background during touch: idle %v, pressed %v", label, idle, pressed)
		}
		tt.FingerUp(ui.Point{X: x, Y: y})
		if released := background(); released != idle {
			t.Errorf("%q should restore its background on release: idle %v, released %v", label, idle, released)
		}
	}
}

func TestDanmakuSearchFillsFromTheEpisode(t *testing.T) {
	s := fakeShell()
	s.player = &playerState{
		title: "示例影片", panel: panelDanmaku, epIdx: 11,
		detail: catalog.Detail{Sources: []catalog.Source{{Episodes: []catalog.Episode{
			{Name: "第12集"},
		}}}},
	}
	tt := ui.NewTester(s.view, 390, 800)
	if s.player.dmQuery != "示例影片" || s.player.dmEp != "12" || !tt.HasText("片名") || !tt.HasText("集数") {
		t.Fatalf("danmaku search should be filled before a match, query %q episode %q", s.player.dmQuery, s.player.dmEp)
	}
}

func TestPortraitDanmakuSheetLayoutAndDismissal(t *testing.T) {
	s := fakeShell()
	episodes := make([]catalog.Episode, 10)
	for i := range episodes {
		episodes[i].Name = fmt.Sprintf("第%d集", i+1)
	}
	s.player = &playerState{
		title: "示例影片", dmStatus: "自动匹配中…",
		dmPrefs:      danmakuPrefs{Size: 22, Opacity: 0.85, ProtectSubtitle: true},
		dmCandidates: []danmaku.Episode{{Anime: "示例影片", Name: "【B站】 第1集"}},
		sources:      []detailSource{{label: "示例源 A"}, {label: "示例源 B"}},
		detail:       catalog.Detail{Sources: []catalog.Source{{Name: "线路一", Episodes: episodes}, {Name: "线路二", Episodes: episodes}}},
	}
	s.svc = app.NewService(nil)
	tt := ui.NewTester(s.view, 320, 880)
	tt.SetInsets(48, 0, 34, 0)
	open := func() {
		t.Helper()
		if err := tt.Click("弹幕设置"); err != nil {
			t.Fatal(err)
		}
		tt.Advance(320 * time.Millisecond)
	}
	before, _ := tt.Find("1")
	open()
	first, firstOK := tt.Find("1")
	heading, headingOK := tt.Find("弹幕匹配")
	if !firstOK || !headingOK || first != before || first.Y+first.H >= heading.Y ||
		!tt.HasText("示例影片") || tt.HasText("可选源") || tt.HasText("线路一") {
		t.Fatalf("the panel should replace sources and lines below the unchanged episode strip: first %+v, heading %+v", first, heading)
	}
	if err := tt.Click("全部 ›"); err != nil {
		t.Fatal(err)
	}
	last, lastOK := tt.Find("10")
	heading, headingOK = tt.Find("弹幕匹配")
	if !lastOK || !headingOK || last.Y+last.H >= heading.Y {
		t.Fatalf("the panel should follow the last expanded row of episodes: last %+v, heading %+v", last, heading)
	}
	if err := tt.Click("收起 ›"); err != nil {
		t.Fatal(err)
	}
	if tt.Focused("片名") || tt.Focused("集数") {
		t.Fatal("opening the sheet should leave the search fields unfocused")
	}
	prevY := float32(48)
	for _, label := range []string{
		"关闭弹幕", "自动匹配中…", "片名", "B站", "稀疏", "大", "不透明度", "0.0s", "防挡字幕",
	} {
		r, ok := tt.Find(label)
		if !ok || r.Y < prevY || r.Y+r.H > 880-34 || r.X < 16 || r.X+r.W > 320-16 {
			t.Fatalf("%q should be inside the sheet in prototype order, after %.1f: %+v", label, prevY, r)
		}
		prevY = r.Y
	}
	if err := tt.Click("密集"); err != nil {
		t.Fatal(err)
	}
	if s.player.dmPrefs.Density != "high" || s.player.panel != panelDanmaku {
		t.Fatal("choosing a density should apply it and leave the sheet open")
	}
	if err := tt.Click("片名"); err != nil || !tt.Focused("片名") {
		t.Fatalf("tapping the title field should focus it: %v", err)
	}
	tt.SetInsets(48, 0, 480, 0)
	tt.Advance(320 * time.Millisecond)
	if r, ok := tt.Find("搜索"); !ok || r.Y+r.H > 400 {
		t.Fatalf("manual search should stay above the keyboard: %+v", r)
	}
	tt.SetInsets(48, 0, 34, 0)
	if err := tt.Click("关闭弹幕"); err != nil || s.player.panel != panelNone {
		t.Fatalf("close button did not dismiss the sheet: %v", err)
	}
	if !tt.HasText("可选源") || !tt.HasText("线路一") || tt.HasText("弹幕匹配") {
		t.Fatal("dismissing the panel should restore the sources and lines")
	}
	open()
	tt.ClickAt(ui.Point{X: 160, Y: 60})
	if s.player.panel != panelDanmaku {
		t.Fatal("the settings sit on the page, so a tap on the picture should leave them open")
	}
	if err := tt.Click("关闭弹幕"); err != nil || s.player.panel != panelNone {
		t.Fatal(err)
	}
	open()
	tt.Key(0, ui.KeyBack)
	if s.player.panel != panelNone {
		t.Fatal("system back did not dismiss the sheet")
	}
}

func TestPortraitDanmakuOpacitySlider(t *testing.T) {
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	s := fakeShell()
	s.svc = app.NewService(&app.App{Store: db})
	s.serversRead = true
	s.player = &playerState{title: "示例影片", panel: panelDanmaku, dmPrefs: defaultDanmakuPrefs()}
	tt := ui.NewTester(s.view, 320, 800)
	r, ok := tt.Find("弹幕不透明度")
	if !ok || !tt.HasText("85%") {
		t.Fatal("expected an opacity slider with the default percentage")
	}
	x, y := r.X+r.W/2, r.Y+r.H/2
	synctest.Test(t, func(t *testing.T) {
		tt.FingerDown(ui.Point{X: r.X + r.W - 1, Y: y})
		if !tt.HasText("100%") {
			t.Fatal("the end of the track should be fully opaque")
		}
		tt.FingerCancel()
		if s.player.dmPrefs.Opacity != danmakuDefaultOpacity || !tt.HasText("85%") {
			t.Fatal("cancel should restore the previous opacity")
		}
		tt.FingerDown(ui.Point{X: r.X + 1, Y: y})
		if !tt.HasText("10%") {
			t.Fatal("the start of the track should keep comments visible")
		}
		tt.FingerMove(ui.Point{X: x, Y: y})
		if s.player.dmPrefs.Opacity != 0.55 || !tt.HasText("55%") {
			t.Fatalf("opacity during drag = %v", s.player.dmPrefs.Opacity)
		}
		synctest.Wait()
		if found, err := db.GetSetting(app.SettingDanmakuOpacity, nil); err != nil || found {
			t.Fatalf("unexpected save during drag: found=%v err=%v", found, err)
		}
		tt.FingerUp(ui.Point{X: x, Y: y})
		synctest.Wait()
	})
	var next playerState
	s.loadDanmakuPrefs(&next)
	if next.dmPrefs.Opacity != 0.55 {
		t.Fatalf("reloaded opacity = %v", next.dmPrefs.Opacity)
	}
}

func TestLandscapeDanmakuPanelClearsChrome(t *testing.T) {
	s := fakeShell()
	s.svc = app.NewService(nil)
	matched := danmaku.Episode{ID: "1", Anime: "示例影片 (2026) 【动漫】 from bilibili1", Name: "【B站】 第1集"}
	s.player = &playerState{
		title: "示例影片", fullscreen: true, rate: 1,
		detail:       catalog.Detail{Sources: []catalog.Source{{Episodes: []catalog.Episode{{Name: "第1集"}}}}},
		dmSource:     matched,
		dmRaw:        []danmaku.Comment{{Text: "示例弹幕"}},
		dmCandidates: []danmaku.Episode{matched},
	}
	s.player.vp.Width, s.player.vp.Height = 1920, 1080
	tt := ui.NewTester(s.view, 844, 390)
	tt.SetInsets(0, 24, 12, 36)
	// Fullscreen shows the SenPlayer-style stream line bottom-left
	// (decode/codec/resolution) instead of the old top-right badge.
	badge, ok := tt.Find("1080P")
	if !ok || badge.X > 200 || badge.Y < 200 {
		t.Fatalf("stream info should sit bottom-left, got %+v", badge)
	}
	if err := tt.Click("更多"); err != nil {
		t.Fatal(err)
	}
	closeBtn, closeOK := tt.Find("关闭面板")
	backBtn, backOK := tt.Find("退出全屏")
	speed, speedOK := tt.Find("倍速")
	use, useOK := tt.Find("使用 B站 示例影片 (2026) 第1集")
	drawerTitle, titleOK := tt.Find("弹幕匹配")
	searchButton, searchOK := tt.Find("搜索")
	if !closeOK || !speedOK || !useOK || !titleOK || !searchOK || closeBtn.Y != 12 || closeBtn.W != 34 ||
		closeBtn.X+closeBtn.W != 844-24-8 || searchButton.X+searchButton.W != closeBtn.X+closeBtn.W ||
		drawerTitle.X != landscapePictureWidth(844, 36, 24)+8 {
		t.Fatalf("landscape match drawer should use the right pane's safe area: close %+v, use %+v", closeBtn, use)
	}
	if !backOK || backBtn.Y != closeBtn.Y || backBtn.H != closeBtn.H {
		t.Fatalf("the fullscreen back button and drawer close button should line up: back %+v, close %+v", backBtn, closeBtn)
	}
	if use.Y+use.H > speed.Y {
		t.Fatalf("match drawer runs into the bottom bar: use %+v speed %+v close %+v", use, speed, closeBtn)
	}
	for _, label := range []string{"当前弹幕", "弹幕 1", "片名", "集数", "弹幕设置", "稀疏", "大", "防挡字幕"} {
		if !tt.HasText(label) {
			t.Errorf("landscape match drawer is missing %q", label)
		}
	}
	searchWithCard, _ := tt.Find("搜索")
	logo, logoOK := tt.Find("B站")
	currentTitle, currentTitleOK := tt.Find("示例影片 (2026) 第1集")
	currentCount, currentCountOK := tt.Find("1 条")
	if !logoOK || !currentTitleOK || !currentCountOK || logo.W != 24 || logo.X+logo.W > currentTitle.X ||
		currentCount.Y+currentCount.H > currentTitle.Y || currentTitle.Y+currentTitle.H > searchWithCard.Y {
		t.Fatalf("the top card should show the matched platform, title and count: %+v %+v %+v", logo, currentTitle, currentCount)
	}
	s.player.dmRaw = nil
	s.player.dmSource = danmaku.Episode{}
	s.player.dmStatus = danmakuStatusText(app.DanmakuCandidates, 0, nil)
	s.refresh()
	tt.Frame()
	if search, ok := tt.Find("搜索"); !ok || search.Y >= searchWithCard.Y || !tt.HasText("没有匹配到弹幕，请手动搜索") || !tt.HasText("B站") {
		t.Fatal("when manual selection is needed, the unmatched prompt, search and candidates should appear")
	}
	if err := tt.Click("更多"); err != nil || s.player.panel != panelNone {
		t.Fatalf("More should close the open drawer: %v", err)
	}
	if err := tt.Click("更多"); err != nil {
		t.Fatal(err)
	}
	// Tap the picture to the left of the rewind button.
	tt.ClickAt(ui.Point{X: 100, Y: 160})
	if s.player.panel != panelNone {
		t.Fatal("a tap outside should close the landscape drawer")
	}
	for i := range 10 {
		s.player.dmCandidates = append(s.player.dmCandidates, danmaku.Episode{
			Anime: "示例影片", Name: fmt.Sprintf("【优酷】 第%d集", i+2),
		})
	}
	if err := tt.Click("更多"); err != nil {
		t.Fatal(err)
	}
	tt.Scroll(ui.Point{X: 730, Y: 210}, 0, 2000)
	if protect, ok := tt.Find("防挡字幕"); !ok || protect.Y < 12 || protect.Y+protect.H > 390-12-60 || protect.H <= 0 {
		t.Fatalf("the subtitle protection row should scroll into the drawer above the transport bar: %+v", protect)
	}
	if !tt.HasText("倍速") || s.player.panel != panelMore {
		t.Fatal("scrolling the drawer should leave playback controls visible")
	}
	if closeAfterScroll, ok := tt.Find("关闭面板"); !ok || closeAfterScroll != closeBtn {
		t.Fatalf("the drawer header should stay aligned when its content scrolls: before %+v, after %+v", closeBtn, closeAfterScroll)
	}
	if err := tt.Click("密集"); err != nil || s.player.dmPrefs.Density != "high" || s.player.panel != panelMore {
		t.Fatalf("selecting a density should apply it while keeping the landscape drawer open: %v", err)
	}
}

func TestDanmakuResultsKeepMarksAndActionsFixedWhileTitleScrolls(t *testing.T) {
	s := fakeShell()
	// The CI runner and mobile devices have different fallback fonts for CJK.
	const longTitle = "The Long Journey Across the Valley and Back Again, Episode One"
	s.player = &playerState{
		panel:    panelDanmaku,
		dmStatus: danmakuStatusText(app.DanmakuCandidates, 0, nil),
		dmCounts: map[string]int{"1": 19042, "2": 0, "3": danmakuCountUnavailable, "4": danmaku.MaxComments},
		dmCandidates: []danmaku.Episode{
			{ID: "1", Name: "【芒果】 " + longTitle},
			{ID: "2", Name: "【优酷】 示例片名"},
			{ID: "3", Name: "【腾讯】 示例片名"},
			{ID: "4", Name: "【爱奇艺】 示例片名"},
			{ID: "5", Name: "【B站】 示例片名"},
		},
	}
	tt := ui.NewTester(s.view, 320, 844)
	tt.SetInsets(44, 0, 34, 0)
	for _, platform := range []string{"芒果TV", "优酷", "腾讯视频", "爱奇艺", "B站"} {
		if _, ok := tt.AccessByRole(ui.RoleImage, platform); !ok {
			t.Errorf("missing official image labelled %q", platform)
		}
	}
	mark, _ := tt.Find("芒果TV")
	title, titleOK := tt.Find(longTitle)
	count, countOK := tt.Find("弹幕 19042")
	actionLabel := "使用 芒果TV " + longTitle
	action, actionOK := tt.Find(actionLabel)
	if !titleOK || !countOK || !actionOK || mark.W != 24 || title.X < mark.X+mark.W ||
		title.X+title.W > action.X || count.X != title.X || count.Y < title.Y+title.H || action.X+action.W > 304 {
		t.Fatalf("the narrow result should fit its mark, title, count and action: %+v %+v %+v %+v", mark, title, count, action)
	}
	for _, label := range []string{"弹幕 0", "数量暂不可用", "弹幕 50000+", "正在统计…"} {
		if !tt.HasText(label) {
			t.Errorf("missing candidate count state %q before any result is selected", label)
		}
	}
	before := tt.Image()
	tt.Advance(1500 * time.Millisecond)
	after := tt.Image()
	changed := false
	for y := int(title.Y); y < int(title.Y+title.H); y++ {
		for x := int(title.X); x < int(title.X+title.W); x++ {
			changed = changed || before.RGBAAt(x, y) != after.RGBAAt(x, y)
		}
	}
	if next, _ := tt.Find(actionLabel); !changed || next != action {
		t.Fatal("the long title should visibly scroll while the use button stays in place")
	}
}

func TestDanmakuTitleWrapsWithReducedMotion(t *testing.T) {
	const title = "这是一部片名特别长的示例电视剧"
	tt := ui.NewTesterWith(func() { danmakuScrollingTitle(title) }, 96, 160,
		ui.TesterOptions{Preferences: ui.Preferences{ReduceMotion: true}})
	if bounds, ok := tt.Find(title); !ok || bounds.H <= 18 {
		t.Fatalf("reduced motion should show the title on multiple lines: %+v", bounds)
	}
}

func TestLandscapeDrawersSplitPictureAndRestoreFullscreen(t *testing.T) {
	s := fakeShell()
	s.player = &playerState{fullscreen: true, title: "示例影片"}
	width := landscapePictureWidth(844, 36, 24)
	if width != 36+0.65*(844-36-24) {
		t.Fatalf("the video should get 65%% of the usable width: %v", width)
	}
	if compact := landscapePictureWidth(568, 20, 30); 568-30-compact < 224 {
		t.Fatalf("the controls need a minimum width on compact screens: %v", compact)
	}
	for _, panel := range []int{panelEpisodes, panelMore} {
		s.player.panel = panel
		tt := ui.NewTester(s.view, 844, 390)
		tt.SetInsets(0, 24, 12, 36)
		img := tt.Image()
		black := color.RGBA{A: 255}
		if video := img.RGBAAt(int(width)-4, 215); video != black {
			t.Fatalf("panel %d should leave the picture area clear: %v", panel, video)
		}
		// The drawer body is liquid glass over the stage: a dark
		// translucent tint, not the old solid black veil.
		if sidebar := img.RGBAAt(int(width)+4, 215); sidebar == black || sidebar.R > 80 || sidebar.G > 80 || sidebar.B > 80 {
			t.Fatalf("panel %d body should be dark glass over the stage: %v", panel, sidebar)
		}
		if header := img.RGBAAt(int(width)+4, 20); header != black {
			t.Fatalf("panel %d should share the black title band: %v", panel, header)
		}
		if below := img.RGBAAt(int(width)+4, 330); below != black {
			t.Fatalf("panel %d should stop above the transport bar: %v", panel, below)
		}
		if err := tt.Click("关闭面板"); err != nil {
			t.Fatal(err)
		}
		if video := tt.Image().RGBAAt(int(width)+4, 215); s.player.panel != panelNone || video != (color.RGBA{A: 255}) {
			t.Fatalf("closing panel %d should restore the fullscreen picture: %v", panel, video)
		}
	}
	s.player.panel = panelMore
	tt := ui.NewTester(s.view, 568, 320)
	tt.SetInsets(0, 30, 160, 20)
	if search, ok := tt.Find("搜索"); !ok || search.Y+search.H > 160 || tt.HasText("倍速") {
		t.Fatalf("manual search should stay above the landscape keyboard and clear of the transport row: %+v", search)
	}
}

func TestPlayerKeepsEpisodeAndProgressAcrossFullscreen(t *testing.T) {
	s := fakeShell()
	p := &playerState{title: "示例影片", epIdx: 1, seekPos: 90}
	p.vp.Position = 90 * time.Second
	p.vp.Duration = 5 * time.Minute
	s.player = p
	tt := ui.NewTester(s.view, 390, 700)
	for _, step := range []struct {
		label      string
		fullscreen bool
	}{
		{"全屏", true},
		{"退出全屏", false},
	} {
		if err := tt.Click(step.label); err != nil {
			t.Fatal(err)
		}
		if s.player != p || p.fullscreen != step.fullscreen || p.epIdx != 1 || p.seekPos != 90 || p.vp.Position != 90*time.Second {
			t.Fatalf("%s changed the playback session, episode or progress", step.label)
		}
	}
}

func TestPortraitPlayerEpisodeStripScrolls(t *testing.T) {
	s := fakeShell()
	episodes := make([]catalog.Episode, 12)
	for i := range episodes {
		episodes[i].Name = fmt.Sprintf("第%d集", i+1)
	}
	s.player = &playerState{
		title:  "示例影片",
		detail: catalog.Detail{Sources: []catalog.Source{{Name: "线路一", Episodes: episodes}}},
	}
	tt := ui.NewTester(s.view, 320, 700)
	tt.SetInsets(48, 0, 34, 0)
	if back, ok := tt.Find("返回"); !ok || back.Y < 48 {
		t.Fatalf("the back button should stay inside the safe area: %+v", back)
	}
	if !tt.HasText(s.player.title) || tt.HasText(s.player.displayTitle()) {
		t.Fatal("the portrait title should appear below the picture, without a duplicate episode title in the controls")
	}
	first, ok := tt.Find("5")
	if !ok {
		t.Fatal("missing initial episode in the strip")
	}
	y := first.Y + first.H/2
	tt.FingerDown(ui.Point{X: 300, Y: y})
	tt.FingerMove(ui.Point{X: 180, Y: y})
	tt.FingerMove(ui.Point{X: 60, Y: y})
	tt.FingerMove(ui.Point{X: 20, Y: y})
	tt.FingerUp(ui.Point{X: 20, Y: y})
	later, ok := tt.Find("7")
	if !ok || later.X >= 320 || s.player.epIdx != 0 {
		t.Fatalf("swiping the episode strip should reveal later episodes without starting one: %+v", later)
	}
}

func TestLivePageFiltersFlatListAndShowsFavoriteShortcuts(t *testing.T) {
	s := fakeShell()
	s.tab = tabLive
	s.live.groups = []liveGroupVM{
		{Name: "央视", Channels: []liveChannelRow{{Name: "CCTV 1", Group: "央视"}, {Name: "CCTV 6", Group: "央视", Favorite: true}}},
		{Name: "卫视", Channels: []liveChannelRow{{Name: "湖南卫视", Group: "卫视"}}},
	}
	tt := ui.NewTester(s.view, 390, 844)
	for _, label := range []string{"全部 3", "★ 收藏 1", "央视 2", "卫视 1", "我的收藏", "播放收藏 CCTV 6", "CCTV 1", "湖南卫视"} {
		if _, ok := tt.Find(label); !ok {
			t.Errorf("missing %q", label)
		}
	}
	logo, ok := tt.Find("台标 CCTV 1")
	if !ok || logo.W != liveLogoW || logo.H != liveLogoH || logo.W <= logo.H*2 {
		t.Fatalf("channel marks should stay wide and uncropped: %+v", logo)
	}
	for _, heading := range []string{"央视", "卫视"} {
		if _, ok := tt.Find(heading); ok {
			t.Fatalf("the flat list should not have a heading for %s", heading)
		}
	}
	if err := tt.Click("卫视 1"); err != nil || tt.HasText("CCTV 1") || !tt.HasText("湖南卫视") {
		t.Fatalf("the category should filter the flat list: %v", err)
	}
	if err := tt.Click("★ 收藏 1"); err != nil || tt.HasText("湖南卫视") || !tt.HasText("CCTV 6") {
		t.Fatalf("the favorites filter should show the saved channel: %v", err)
	}
	if err := tt.Click("全部 3"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("搜索频道"); err != nil {
		t.Fatal(err)
	}
	tt.Type("cctv-1")
	if !tt.HasText("CCTV 1") || tt.HasText("CCTV 6") || tt.HasText("湖南卫视") {
		t.Fatal("search should match a channel despite spacing and hyphens")
	}
}

func TestLiveSourceDeleteViaSettings(t *testing.T) {
	a, err := app.Bootstrap(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { a.Close() })
	added, err := a.Store.AddStandaloneLiveSource("测试频道表", "https://example.com/live.m3u")
	if err != nil || !added {
		t.Fatalf("save playlist: %v", err)
	}
	sources, err := a.Service.LiveSources()
	if err != nil || len(sources) != 1 || !sources[0].Enabled {
		t.Fatalf("new source should be enabled by default: %+v, %v", sources, err)
	}
	s := fakeShell()
	s.svc = a.Service
	s.tab = tabSettings
	s.settings.sheet = setSheetLiveSources
	s.settings.liveSources = sources
	tt := ui.NewTester(s.view, 390, 844)
	for _, label := range []string{"删除", "取消", "删除"} {
		if err := tt.Click(label); err != nil {
			t.Fatal(err)
		}
	}
	if !tt.HasText("确认删除") || s.settings.confirmLiveDelete != sources[0].ID {
		t.Fatal("delete must expose confirmation for the selected source")
	}
	synctest.Test(t, func(t *testing.T) {
		s.deleteLiveSource(sources[0].ID)
		synctest.Wait()
	})
	s.refresh()
	tt.Frame()
	if tt.HasText("测试频道表") || !tt.HasText("已删除直播源") {
		t.Fatal("deleting should immediately update the management sheet")
	}
	if sources, err = a.Service.LiveSources(); err != nil || len(sources) != 0 {
		t.Fatalf("deleted source is still persisted: %+v, %v", sources, err)
	}
}

func TestLiveImportFailureIsVisibleInsideSheet(t *testing.T) {
	for _, tc := range []struct {
		name  string
		start func(*shell)
		view  func(*shell)
	}{
		{"直播", (*shell).startLiveImport, (*shell).importLiveSheet},
		{"设置", (*shell).startSettingsLiveImport, (*shell).importLiveSheetSettings},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeShell()
			s.svc = app.NewService(nil)
			s.live.importURL = "https://example.com/live.m3u"
			s.settings.importLiveURL = s.live.importURL
			synctest.Test(t, func(t *testing.T) {
				tc.start(s)
				synctest.Wait()
			})
			tt := ui.NewTester(func() { tc.view(s) }, 390, 750)
			if !tt.HasText(importErrorText(app.ErrNoStore)) {
				t.Fatal("the open import sheet should show the error")
			}
		})
	}
}

func TestLivePlayerControlsInPortraitAndFullscreen(t *testing.T) {
	s := fakeShell()
	s.player = &playerState{title: "示例频道", liveName: "示例频道", live: true}
	for _, mode := range []struct {
		fullscreen bool
		width      int
		height     int
	}{
		{false, 320, 700},
		{true, 568, 320},
	} {
		s.player.fullscreen = mode.fullscreen
		tt := ui.NewTester(s.view, float32(mode.width), float32(mode.height))
		if !tt.HasText("示例频道") || !tt.HasText("播放") {
			t.Fatal("live player should show the channel and transport control")
		}
		for _, label := range []string{"上一集", "下一集", "播放进度", "弹幕设置"} {
			if tt.HasText(label) {
				t.Errorf("live player unexpectedly shows %q", label)
			}
		}
	}
}

func TestTabsCanBeTappedWithSystemInsets(t *testing.T) {
	s := fakeShell()
	tt := ui.NewTester(s.view, 320, 700)
	tt.SetInsets(24, 0, 24, 0)
	for _, target := range []struct {
		label string
		tab   int
	}{
		{"资源库", tabPrivate}, {"直播", tabLive}, {"记录", tabRecord}, {"设置", tabSettings}, {"首页", tabHome},
	} {
		r, ok := tt.Find(target.label)
		if !ok || r.Y+r.H > 676 || r.H <= 0 {
			t.Fatalf("tab %q must be visible above the system bar: %+v", target.label, r)
		}
		x, y := r.X+r.W/2, r.Y+r.H/2
		tt.FingerDown(ui.Point{X: x, Y: y})
		tt.FingerUp(ui.Point{X: x, Y: y})
		tt.Frame()
		if s.tab != target.tab {
			t.Fatalf("tap on %q left tab index at %d", target.label, s.tab)
		}
	}
}

func TestOtherTabPagesScrollBehindTabBar(t *testing.T) {
	for _, tc := range []struct {
		name string
		tab  int
		last string
	}{
		{"直播", tabLive, "最后一个频道"},
		{"设置", tabSettings, disclaimerPrivacy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeShell()
			s.tab = tc.tab
			for range 4 {
				s.live.groups[0].Channels = append(s.live.groups[0].Channels, liveChannelRow{Name: "示例频道"})
			}
			s.live.groups[0].Channels = append(s.live.groups[0].Channels, liveChannelRow{Name: "最后一个频道"})

			tt := ui.NewTester(s.view, 320, 480)
			tt.SetInsets(24, 0, 24, 0)
			tab, ok := tt.Find("首页")
			if !ok {
				t.Fatal("missing tab bar")
			}
			before := tt.Image()
			tt.Scroll(ui.Point{X: 160, Y: 210}, 0, 2000)
			last, ok := tt.Find(tc.last)
			if !ok || last.Y < 24 || last.Y+last.H > tab.Y-8 {
				t.Fatalf("last item should be fully visible above the tab bar: %+v, tab %+v", last, tab)
			}
			after := tt.Image()
			for y := int(tab.Y + tab.H/2); y < int(tab.Y+tab.H-3); y++ {
				for x := 40; x < 280; x++ {
					if before.RGBAAt(x, y) != after.RGBAAt(x, y) {
						return
					}
				}
			}
			t.Fatal("the content visible through the tab bar should change when scrolling")
		})
	}
}

func TestSettingsDisclaimerSitsAboveTabBar(t *testing.T) {
	for _, tc := range []struct {
		width, height int
		scroll        bool
		notice        bool
	}{
		{320, 480, true, true},
		{390, 844, true, true},
		{768, 1024, false, false},
	} {
		t.Run(fmt.Sprintf("%dx%d", tc.width, tc.height), func(t *testing.T) {
			s := fakeShell()
			s.tab = tabSettings
			if tc.notice {
				s.settings.notice = "示例通知：这是一段足够长的设置通知，用来检查文字换行时是否仍然给免责声明留出正确的空隙。"
			}
			tt := ui.NewTester(s.view, float32(tc.width), float32(tc.height))
			tt.SetInsets(24, 0, 24, 0)
			if tc.scroll {
				before, _ := tt.Find(s.settings.notice)
				tt.Scroll(ui.Point{X: 160, Y: 210}, 0, 2000)
				if after, ok := tt.Find(s.settings.notice); !ok || after != before {
					t.Fatal("settings notice should stay visible while the page scrolls")
				}
			}
			about, aboutOK := tt.Find("关于 NanPlayer")
			heading, headingOK := tt.Find("免责声明")
			copy, copyOK := tt.Find(disclaimerText)
			privacy, privacyOK := tt.Find(disclaimerPrivacy)
			tab, tabOK := tt.Find("首页")
			if !aboutOK || !headingOK || !copyOK || !privacyOK || !tabOK {
				t.Fatal("missing settings footer or navigation text")
			}
			if heading.Y < about.Y+about.H || heading.Y < 24 || copy.Y < heading.Y+heading.H || privacy.Y < copy.Y+copy.H {
				t.Fatalf("settings footer lines should appear in order: row %+v, heading %+v, copy %+v, privacy %+v", about, heading, copy, privacy)
			}
			// Text metrics differ across platforms (CI Linux vs
			// macOS), which shifts the content-driven footer by a
			// line or so; keep the intent — above the nav, not
			// overlapping it, not floating far away.
			if gap := tab.Y - (privacy.Y + privacy.H); gap < 4 || gap > 48 {
				t.Fatalf("last line should sit just above navigation: gap to tab label = %.1f", gap)
			}
		})
	}
}

func TestAboutSettingsShowsCurrentVersionAndReturns(t *testing.T) {
	s := fakeShell()
	s.tab = tabSettings
	tt := ui.NewTester(s.view, 320, 700)
	tt.SetInsets(24, 0, 24, 0)
	if !tt.HasExactText("当前 v" + appVersion) {
		t.Fatal("settings should show the installed version before any update check")
	}
	if err := tt.Click("关于 NanPlayer"); err != nil {
		t.Fatal(err)
	}
	tt.Advance(3 * time.Second)
	for _, label := range []string{"当前版本 v" + appVersion, "检查更新", "更新日志", "项目源码", "问题反馈"} {
		if !tt.HasExactText(label) {
			t.Errorf("about page missing %q", label)
		}
	}
	if tt.HasExactText("首页") {
		t.Fatal("tab bar should not cover About")
	}
	tt.Resize(320, 480)
	tt.Scroll(ui.Point{X: 160, Y: 250}, 0, 1400)
	if r, ok := tt.Find("问题反馈"); !ok || r.Y < 24 || r.Y+r.H > 456 {
		t.Fatalf("feedback should be reachable on a short screen: %+v", r)
	}
	if err := tt.Click("返回"); err != nil || !tt.HasExactText("直播源") {
		t.Fatalf("back should return to settings: %v", err)
	}
}

func TestUpdateBadgeAndAboutShareRelease(t *testing.T) {
	s := fakeShell()
	s.tab = tabSettings
	s.settings.notice = "已有的设置提示"
	info := app.UpdateInfo{HasUpdate: true, HasPackage: true, LatestVersion: "9.9.9", Notes: "新版说明"}
	s.finishUpdateCheck(info, nil, false)
	if s.settings.sheet != setSheetNone || s.settings.notice != "已有的设置提示" {
		t.Fatal("background check interrupted settings")
	}
	tt := ui.NewTester(s.view, 320, 700)
	tt.SetInsets(24, 0, 24, 0)
	const badge = "有新版 v9.9.9"
	if !tt.HasExactText(badge) || !tt.HasExactText("当前 v"+appVersion) {
		t.Fatal("new and installed versions should be distinguishable")
	}
	if err := tt.Click("检查更新"); err != nil || !tt.HasExactText("新版说明") {
		t.Fatalf("open release details: %v", err)
	}
	tt.Key(0, ui.KeyBack)
	if !tt.HasExactText(badge) || tt.HasExactText("新版说明") {
		t.Fatal("dismissing details should keep the update badge")
	}
	if err := tt.Click("关于 NanPlayer"); err != nil || !tt.HasExactText(badge) {
		t.Fatalf("about page should show the same available update: %v", err)
	}
	if err := tt.Click("检查更新"); err != nil {
		t.Fatal(err)
	}
	tt.Key(0, ui.KeyBack)
	if !tt.HasExactText("当前版本 v"+appVersion) || s.settings.sheet != setSheetNone {
		t.Fatal("closing the sheet should return to About")
	}
	tt.Key(0, ui.KeyBack)
	if !tt.HasExactText("直播源") || !tt.HasExactText(badge) {
		t.Fatal("back from About should restore settings and badge")
	}
}

func TestStartupUpdatePopupEveryLaunch(t *testing.T) {
	s := fakeShell() // home tab
	info := app.UpdateInfo{HasUpdate: true, HasPackage: true, LatestVersion: "9.9.9", Notes: "新版说明"}
	s.finishStartupUpdateCheck(info, nil, "")
	if !s.settings.updatePopup || s.settings.updatePrompted != "9.9.9" {
		t.Fatal("startup check should pop the update sheet and record the version")
	}
	tt := ui.NewTester(s.view, 390, 844)
	if !tt.HasExactText("发现新版本") || !tt.HasExactText("忽略") {
		t.Fatalf("popup should show title and 忽略： %v", tt.Texts())
	}
	if err := tt.Click("忽略"); err != nil || s.settings.updatePopup || tt.HasExactText("发现新版本") {
		t.Fatalf("忽略 should dismiss the popup: %v", err)
	}
	// Same version already prompted (persisted): the popup still
	// shows on the next launch until the user updates (never forced:
	// 忽略 always dismisses it for this launch).
	s.finishStartupUpdateCheck(info, nil, "9.9.9")
	if !s.settings.updatePopup {
		t.Fatal("same version should pop up again on the next launch")
	}
	s.refresh() // finishStartupUpdateCheck normally runs inside s.update
	tt.Frame()
	if err := tt.Click("忽略"); err != nil || s.settings.updatePopup || tt.HasExactText("发现新版本") {
		t.Fatalf("忽略 should dismiss the repeated popup: %v", err)
	}
	// A newer version pops up again.
	info.LatestVersion = "9.9.10"
	s.finishStartupUpdateCheck(info, nil, "9.9.9")
	if !s.settings.updatePopup {
		t.Fatal("newer version should pop up again")
	}
	s.refresh() // finishStartupUpdateCheck normally runs inside s.update
	tt.Frame()
	tt.Key(0, ui.KeyBack)
	if s.settings.updatePopup {
		t.Fatal("back should dismiss the popup")
	}
	// No package / no update: never pop.
	s.finishStartupUpdateCheck(app.UpdateInfo{HasUpdate: true, LatestVersion: "9.9.11"}, nil, "")
	s.finishStartupUpdateCheck(app.UpdateInfo{LatestVersion: appVersion}, nil, "")
	if s.settings.updatePopup || s.settings.updatePending {
		t.Fatal("no-package or up-to-date must not pop up")
	}
}

func TestStartupUpdatePopupWaitsForTabPage(t *testing.T) {
	s := fakeShell()
	s.detail = &mediaDetailState{}
	info := app.UpdateInfo{HasUpdate: true, HasPackage: true, LatestVersion: "9.9.9"}
	s.finishStartupUpdateCheck(info, nil, "")
	if s.settings.updatePopup || !s.settings.updatePending || s.settings.updatePrompted != "" {
		t.Fatal("popup should wait while the detail page is open, unrecorded")
	}
	s.detail = nil
	s.refresh()
	if !s.settings.updatePopup || s.settings.updatePrompted != "9.9.9" {
		t.Fatal("popup should show once back on a tab page")
	}
}

func TestSettingsUpdateResults(t *testing.T) {
	s := fakeShell()
	s.tab = tabSettings
	s.settings.checkingUpdate = true
	tt := ui.NewTester(s.view, 390, 844)
	if !tt.HasExactText("检查中…") {
		t.Fatal("missing check progress")
	}
	finish := func(info app.UpdateInfo, err error, want string) {
		t.Helper()
		s.finishUpdateCheck(info, err, false)
		s.refresh()
		tt.Frame()
		if s.settings.checkingUpdate || !tt.HasExactText(want) || tt.HasText("有新版") {
			t.Fatalf("expected %q, got %v", want, tt.Texts())
		}
	}
	finish(app.UpdateInfo{}, context.DeadlineExceeded, "检查失败，重试")
	finish(app.UpdateInfo{}, nil, "暂无版本信息")
	finish(app.UpdateInfo{HasUpdate: true, LatestVersion: "9.9.9"}, nil, "暂无适用安装包")
	finish(app.UpdateInfo{LatestVersion: appVersion}, nil, "已是最新版本")
	s.settings.sheet = setSheetPlayback
	s.finishUpdateCheck(app.UpdateInfo{HasUpdate: true, HasPackage: true, LatestVersion: "9.9.9"}, nil, true)
	if s.settings.sheet != setSheetPlayback {
		t.Fatal("a late check should not replace a different sheet")
	}
}

func TestManualUpdateWithoutPackageOpensReleaseOnly(t *testing.T) {
	s := fakeShell()
	s.tab = tabSettings
	const release = "https://example.com/releases/v9.9.9"
	s.finishUpdateCheck(app.UpdateInfo{
		HasUpdate: true, LatestVersion: "9.9.9", ReleaseURL: release, DownloadURL: release,
	}, nil, true)
	tt := ui.NewTester(s.view, 390, 844)
	if !tt.HasExactText("查看发布页") || !tt.HasText("暂未提供适用于本机的安装包") ||
		tt.HasExactText("下载并安装") || tt.HasExactText("去下载") {
		t.Fatalf("expected only a link to the release page: %v", tt.Texts())
	}
	tt.Key(0, ui.KeyBack)
	if !tt.HasExactText("暂无适用安装包") || tt.HasText("有新版") {
		t.Fatal("unavailable package should not be advertised after dismissing the sheet")
	}
}

func TestPaginationAutoLoadsNearEndAndOnShortScreens(t *testing.T) {
	cards := make([]string, 32)
	for i := range cards {
		cards[i] = fmt.Sprintf("影片 %d", i+1)
	}

	t.Run("long grid loads only when scrolled near bottom", func(t *testing.T) {
		s := fakeShell()
		var scroll *ui.ScrollState
		loading, hasMore, errText := false, true, ""
		loads := 0
		view := func() {
			s.changed = ui.NewSignal(struct{}{})
			ui.Dynamic(func() {
				s.changed.Get()
				ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					pageScroll().TrackScroll(keepScroll(&scroll)).Children(func() {
						ui.Column().Style(style.Width(style.Fill), style.Padding(0, 0, tabPageBottomPadding, 0)).Children(func() {
							posterGrid().Children(func() {
								for _, card := range cards {
									ui.Text(card).Style(style.AspectRatio(3.0 / 4.2))
								}
							})
							s.paginationFooter(loading, errText, hasMore, func() {
								loads++
								loading = true
							})
						})
					})
				})
			})
		}
		tt := ui.NewTester(view, 390, 844)
		tt.Frame()
		if loads != 0 {
			t.Fatalf("long grid triggered load before scrolling: loads = %d", loads)
		}
		if tt.HasExactText("加载更多") {
			t.Fatal("pagination should not show a standing 加载更多 button")
		}
		scroll.ScrollTo(0, scroll.MaxY())
		tt.Frame()
		tt.Frame()
		if loads != 1 || !tt.HasText("正在加载更多…") {
			t.Fatalf("scrolling near bottom did not auto-load once: loads=%d loadingText=%v", loads, tt.HasText("正在加载更多…"))
		}
		tt.Frame()
		if loads != 1 {
			t.Fatalf("redrawing while loading triggered another load: loads = %d", loads)
		}
		loading, errText = false, "下一页没拉到，稍后再试"
		s.refresh()
		tt.Frame()
		tt.Frame()
		if loads != 1 || !tt.HasText("重试") {
			t.Fatalf("error state should stop auto-loading and show 重试: loads=%d retry=%v", loads, tt.HasText("重试"))
		}
		if err := tt.Click("重试"); err != nil {
			t.Fatal(err)
		}
		if loads != 2 {
			t.Fatalf("tapping 重试 did not retry: loads = %d", loads)
		}
	})

	t.Run("short wide grid tops up without scrolling", func(t *testing.T) {
		s := fakeShell()
		var scroll *ui.ScrollState
		loading := false
		loads := 0
		view := func() {
			s.changed = ui.NewSignal(struct{}{})
			ui.Dynamic(func() {
				s.changed.Get()
				ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
					pageScroll().TrackScroll(keepScroll(&scroll)).Children(func() {
						ui.Column().Style(style.Width(style.Fill), style.Padding(0, 0, tabPageBottomPadding, 0)).Children(func() {
							posterGrid().Children(func() {
								for _, card := range cards[:24] {
									ui.Text(card).Style(style.AspectRatio(3.0 / 4.2))
								}
							})
							s.paginationFooter(loading, "", true, func() {
								loads++
								loading = true
							})
						})
					})
				})
			})
		}
		tt := ui.NewTester(view, 1200, 800)
		tt.Frame()
		if loads != 1 {
			t.Fatalf("short wide grid did not auto-load next page: loads = %d", loads)
		}
		if tt.HasExactText("加载更多") {
			t.Fatal("wide grid should not show a standing 加载更多 button")
		}
	})
}

func TestLongListsReachTheirLastResult(t *testing.T) {
	for _, page := range []string{"live"} {
		t.Run(page, func(t *testing.T) {
			s := fakeShell()
			const last = "最后一项"
			switch page {
			case "live":
				s.tab = tabLive
				for i := range 500 {
					s.live.groups[0].Channels = append(s.live.groups[0].Channels, liveChannelRow{Name: fmt.Sprintf("频道 %d", i)})
				}
				s.live.groups = append(s.live.groups, liveGroupVM{Name: "尾部分组", Channels: []liveChannelRow{{Name: last}}})
			}
			tt := ui.NewTester(s.view, 390, 844)
			if tt.HasText(last) {
				t.Fatal("offscreen result was built before scrolling")
			}
			tt.Scroll(ui.Point{X: 175, Y: 350}, 0, 100000)
			if !tt.HasText(last) {
				t.Fatal("last result is missing after scrolling to the end")
			}
		})
	}
}
