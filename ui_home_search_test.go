package main

import (
	"github.com/arixbit/xiaomu-mobile/internal/store"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The home search capsule is the input itself: one box only, with a
// back button in search mode, and the system back key exits search
// (including the no-results state) back to the home content.
func TestHomeSearchSingleBoxAndBackExits(t *testing.T) {
	s := fakeShell()
	s.tab = tabHome
	s.home.searchOpen = true
	s.home.searchDone = true
	s.home.searchQuery = "不存在的片"
	tt := ui.NewTester(s.view, 390, 844)
	if !tt.HasExactText("搜索结果") || !tt.HasExactText("没搜到，换个关键词试试。") {
		t.Fatalf("expected no-results state, got %v", tt.Texts())
	}
	if tt.HasExactText("清除") {
		t.Fatal("search should not rely on a 清除 button to go back")
	}
	// System back key exits search.
	tt.Key(0, ui.KeyBack)
	if s.homeSearchActive() || s.home.searchQuery != "" {
		t.Fatal("system back did not exit home search")
	}
	if tt.HasExactText("搜索结果") {
		t.Fatal("search results still shown after back")
	}
	// The on-screen back button exits search too.
	s.home.searchOpen = true
	s.refresh()
	tt.Frame()
	if err := tt.Click("返回"); err != nil {
		t.Fatalf("click back button: %v", err)
	}
	if s.homeSearchActive() {
		t.Fatal("back button did not exit home search")
	}
}

func TestMediaServerRowManageButtonsDoNotSwitch(t *testing.T) {
	s := fakeShell()
	s.tab = tabPrivate
	m := &s.private
	m.servers = []store.MediaServer{{ID: 1, Product: "emby", ServerName: "家里的库", Username: "本人"}}
	m.accountID = 1
	tt := ui.NewTester(s.view, 390, 844)
	if err := tt.Click("家里的库 菜单"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("移除"); err != nil {
		t.Fatal(err)
	}
	if s.tab != tabPrivate || m.remove != 1 {
		t.Fatalf("remove tap leaked to card: tab=%d remove=%d", s.tab, m.remove)
	}
}

// Entering search mode must not raise the keyboard by itself: the
// input takes focus only when the user taps the capsule.
func TestHomeSearchDoesNotAutoFocus(t *testing.T) {
	s := fakeShell()
	s.tab = tabHome
	s.home.searchOpen = true
	tt := ui.NewTester(s.view, 390, 844)
	tt.Frame()
	if tt.Focused("搜索影片") || tt.TextInputState().Active {
		t.Fatal("search input auto-focused on entering search mode")
	}
	if err := tt.Click("搜索影片"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !tt.Focused("搜索影片") || !tt.TextInputState().Active {
		t.Fatal("tapping the search capsule did not focus the input")
	}
}
