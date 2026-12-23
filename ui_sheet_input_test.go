package main

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// Regression: 资源库 … → 管理服务器 → 添加账号, the add-server form
// stacked over the manage sheet and its fields would not take typing
// (focus died when the keyboard inset changed, because build-time
// SafeArea().Get() subscribed the page to inset changes and rebuilt
// it, recreating the overlay sheet and its inputs). Opening, closing
// and reopening must show one sheet and accept typing throughout.
func TestLibrarySheetStackAndTyping(t *testing.T) {
	s := fakeShell()
	s.tab = tabPrivate
	s.private.loaded = true
	tt := ui.NewTester(s.view, 390, 844)
	tt.SetInsets(48, 0, 34, 0)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v", label, err)
		}
		tt.Frame()
	}
	click("更多")
	click("管理服务器")
	if s.media != nil {
		s.media.busy = false // no service in the fake shell
		s.refresh()
		tt.Frame()
	}
	if _, ok := tt.Find("管理媒体库"); !ok {
		t.Fatal("manage sheet missing")
	}
	typeAddress := func(want string) {
		t.Helper()
		click("服务器地址")
		if !tt.Focused("服务器地址") {
			t.Fatal("address field did not take focus")
		}
		tt.SetInsets(48, 0, 340, 0) // keyboard up
		tt.Frame()
		if !tt.Focused("服务器地址") {
			t.Fatal("address field lost focus when the keyboard opened")
		}
		tt.Type(want)
		if s.media.address != want {
			t.Fatalf("typing did not land: %q, want %q", s.media.address, want)
		}
		tt.SetInsets(48, 0, 34, 0) // keyboard down
		tt.Frame()
	}
	click("＋ 添加账号")
	if _, ok := tt.Find("添加服务器账号"); !ok {
		t.Fatal("add form missing")
	}
	if _, ok := tt.Find("管理媒体库"); ok {
		t.Fatal("manage sheet still rendered under the add form")
	}
	typeAddress("example.org")
	// Close the form (✕ at the sheet's top right), back to manage,
	// reopen: still one sheet, typing still lands.
	r, _ := tt.Find("添加服务器账号")
	tt.ClickAt(ui.Point{X: 360, Y: r.Y + 10})
	tt.Frame()
	if _, ok := tt.Find("管理媒体库"); !ok {
		t.Fatal("manage sheet missing after closing the form")
	}
	click("＋ 添加账号")
	if _, ok := tt.Find("添加服务器账号"); !ok {
		t.Fatal("add form missing after reopen")
	}
	if _, ok := tt.Find("管理媒体库"); ok {
		t.Fatal("manage sheet still rendered under the reopened form")
	}
	typeAddress("example.net")
}

// Regression: home search typing went nowhere for the same reason —
// the keyboard inset rebuilt the page and dropped the input.
func TestHomeSearchTyping(t *testing.T) {
	s := fakeShell()
	s.tab = tabHome
	s.private.servers = []store.MediaServer{{ID: 1, ServerName: "示例", Product: "emby"}}
	tt := ui.NewTester(s.view, 390, 844)
	tt.SetInsets(48, 0, 34, 0)
	if err := tt.Click("搜索"); err != nil {
		t.Fatalf("click search tab: %v", err)
	}
	tt.Frame()
	if err := tt.Click("搜索影片"); err != nil {
		t.Fatalf("click search field: %v", err)
	}
	tt.Frame()
	tt.SetInsets(48, 0, 340, 0)
	tt.Frame()
	if !tt.Focused("搜索影片") {
		t.Fatal("search field lost focus when the keyboard opened")
	}
	tt.Type("权力的游戏")
	if s.home.searchQuery != "权力的游戏" {
		t.Fatalf("search typing did not land: %q", s.home.searchQuery)
	}
}
