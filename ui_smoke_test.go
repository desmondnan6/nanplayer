// Headless render smoke tests: every page and overlay must build
// a frame without panicking (MyGo ui.NewTester). Data is faked and
// loads are pre-marked started so no service is needed.
package main

import (
	"image/color"
	"runtime"
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func fakeShell() *shell {
	s := &shell{}
	s.home.cw = []cwCard{{Title: "繁花", Episode: "看到第3集", Progress: 0.5}}
	s.home.cwLoaded = true
	s.serversRead = true
	s.live.started = true
	s.live.groups = []liveGroupVM{{Name: "央视", Channels: []liveChannelRow{
		{Name: "CCTV-1", SourceName: "示例直播源"},
		{Name: "CCTV-5", SourceName: "示例直播源", Favorite: true},
	}}}
	s.settings.started = true
	s.settings.liveSources = []store.LiveSource{{ID: 1, Name: "示例直播源", Enabled: true}}
	s.settings.danmakuSize = danmakuDefaultSize
	s.settings.danmakuDensity = 50
	return s
}

func render(t *testing.T, s *shell, want string) {
	t.Helper()
	tt := ui.NewTester(s.view, 390, 844)
	if want != "" && !tt.HasText(want) {
		t.Errorf("missing text %q", want)
	}
}

func TestRenderTabs(t *testing.T) {
	s := fakeShell()
	render(t, s, "继续观看")
	s.tab = tabPrivate
	render(t, s, "还没添加服务器")
	s.tab = tabLive
	render(t, s, "CCTV-1")
	s.tab = tabSettings
	render(t, s, "资源库")
}

func TestRenderSettingsSheets(t *testing.T) {
	s := fakeShell()
	s.tab = tabSettings
	s.settings.update = &app.UpdateInfo{
		HasUpdate:     true,
		LatestVersion: "9.9.9",
		Notes:         "示例更新说明",
		DownloadURL:   "https://example.com/xiaomu.apk",
		ReleaseURL:    "https://example.com/releases",
	}
	for _, sheet := range []int{setSheetLiveSources, setSheetImportLive, setSheetPlayback, setSheetUpdate} {
		s.settings.sheet = sheet
		render(t, s, "")
	}
	s.settings.sheet = setSheetUpdate
	if runtime.GOOS == "ios" {
		render(t, s, "查看发布页")
	} else {
		render(t, s, "去下载")
	}
	s.settings.sheet = setSheetNone
	s.settings.panOpen = true
	render(t, s, "网盘账号")
}

func TestSettingsLiveMenuOpensLiveList(t *testing.T) {
	s := fakeShell()
	s.tab = tabSettings
	tt := ui.NewTester(s.view, 390, 844)
	if tt.HasText("影视源") {
		t.Fatal("film-source menu should be gone")
	}
	if err := tt.Click("直播源"); err != nil {
		t.Fatal(err)
	}
	if !tt.HasText("示例直播源") || !tt.HasText("停用") || !tt.HasText("删除") {
		t.Fatal("the live sheet should only list live sources and their controls")
	}
}

func TestRenderPlayer(t *testing.T) {
	s := fakeShell()
	detail := catalog.Detail{
		Name: "繁花", Year: "2023", Type: "电视剧", Content: "简介",
		Sources: []catalog.Source{
			{Name: "线路一", Episodes: []catalog.Episode{{Name: "第1集"}, {Name: "第2集"}}},
			{Name: "线路二", Episodes: []catalog.Episode{{Name: "第1集"}}},
		},
	}
	sources := []detailSource{
		{label: "源A", fastest: true},
		{label: "源B"},
	}
	s.player = &playerState{
		title: "繁花", detail: detail, sources: sources, rate: 1,
	}
	render(t, s, "弹幕")
	s.player.fullscreen = true
	render(t, s, "选集")
	s.player.panel = panelSpeed
	render(t, s, "倍速")
	s.player.panel = panelDanmaku
	render(t, s, "弹幕")
	s.player.fullscreen = false
	s.player.panel = panelDanmaku
	render(t, s, "弹幕")
}

func TestTabBarAndSheetGeometry(t *testing.T) {
	s := fakeShell()
	tt := ui.NewTester(s.view, 390, 844)
	r, ok := tt.Find("设置")
	if !ok {
		t.Fatal("tab label 设置 not found")
	}
	// Floating capsule: near the bottom, inside 16px side margins.
	if r.Y < 700 || r.X < 16 || r.X+r.W > 390-16 {
		t.Errorf("tab bar rect = %+v, want floating capsule near bottom", r)
	}
	// Live sources sheet: title inside the lower 82% of the screen.
	s.tab = tabSettings
	s.settings.sheet = setSheetLiveSources
	tt2 := ui.NewTester(s.view, 390, 844)
	r2, ok := tt2.Find("＋ 导入直播源")
	if !ok {
		t.Fatal("import button not found in live sources sheet")
	}
	if r2.Y < 844*0.18 || r2.Y+r2.H > 844 {
		t.Errorf("sheet content rect = %+v, want within bottom 82%%", r2)
	}
	// Tab bar hidden while a sheet is open.
	if tt2.HasText("首页") {
		// 首页 appears only in the tab bar on the settings page.
		t.Error("tab bar should be hidden while sheet open")
	}
}

func TestLiquidGlassChrome(t *testing.T) {
	s := fakeShell()
	tt := ui.NewTester(s.view, 390, 844)
	tt.SetInsets(54, 0, 34, 0)

	tab, ok := tt.Find("设置")
	if !ok {
		t.Fatal("settings tab not found")
	}
	if tab.Y+tab.H > 844-34 {
		t.Fatalf("settings tab overlaps the bottom safe area: %+v", tab)
	}
	yTab := int(tab.Y + tab.H/2)
	glassTab := tt.Image().RGBAAt(195, yTab)

	tt.SetPreferences(ui.Preferences{ReduceTransparency: true})
	opaque := color.RGBA{R: colFlat.R, G: colFlat.G, B: colFlat.B, A: 255}
	if got := tt.Image().RGBAAt(195, yTab); got != opaque || got == glassTab {
		t.Errorf("tab bar should switch from glass (%v) to opaque (%v), got %v", glassTab, opaque, got)
	}

	tt.SetPreferences(ui.Preferences{})
	if err := tt.Click("设置"); err != nil {
		t.Fatal(err)
	}
	if s.tab != tabSettings {
		t.Fatal("glass tab bar did not switch tabs")
	}
}
