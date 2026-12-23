package main

import (
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func TestLibraryCardsShowCountsAndMenuDoesNotSwitch(t *testing.T) {
	s := fakeShell()
	s.tab = tabPrivate
	m := &s.private
	m.loaded = true
	m.servers = []store.MediaServer{
		{ID: 1, Product: "emby", ServerName: "家里的库", Username: "本人"},
		{ID: 2, Product: "jellyfin", ServerName: "第二个库", Username: "访客"},
	}
	m.accountID = 1
	m.counts = map[int64]mediaserver.Counts{1: {Movies: 120, Series: 30}}
	m.countsLoaded = true
	tt := ui.NewTester(s.view, 390, 844)
	if !tt.HasText("电影 120  剧集 30") || !tt.HasText("本地文件") ||
		!tt.HasText("网络链接") || tt.HasText("我的收藏") {
		t.Fatalf("library cards wrong: %v", tt.Texts())
	}
	// Card menu opens without switching the current server.
	if err := tt.Click("第二个库 菜单"); err != nil {
		t.Fatal(err)
	}
	if m.accountID != 1 || s.tab != tabPrivate || !tt.HasText("重新登录") || !tt.HasText("移除") {
		t.Fatalf("menu switched server or missing rows: account=%d tab=%d %v", m.accountID, s.tab, tt.Texts())
	}
}

func TestFavoritesSummaryCurrentServerOnly(t *testing.T) {
	got := favoritesSummary([]homeSearchHit{{serverName: "家里的库"}, {serverName: "家里的库"}})
	if got != "共 2 部 · 家里的库" {
		t.Fatalf("summary = %q", got)
	}
}

func TestAspectModeNamesAndRelativeUsed(t *testing.T) {
	if aspectModeName(0) != "适应" || aspectModeName(1) != "填充" || aspectModeName(2) != "拉伸" {
		t.Fatal("aspect names wrong")
	}
	if relativeUsed(0) != "未观看" {
		t.Fatal("zero last-used should be 未观看")
	}
	if got := relativeUsed(time.Now().Add(-14 * time.Minute).Unix()); got != "14分钟前" {
		t.Fatalf("relativeUsed = %q", got)
	}
}

func TestHomeHeroHeartAndNoFavoritesCard(t *testing.T) {
	s := fakeShell()
	s.tab = tabHome
	tt := ui.NewTester(s.view, 390, 844)
	if tt.HasText("我的收藏") {
		// The heart carries the label for accessibility; the big card
		// text (with its count line) must be gone.
		if tt.HasText("收藏的电影和剧集都在这里") {
			t.Fatal("home still shows the big favorites card")
		}
	}
	if _, ok := tt.Find("我的收藏"); !ok {
		t.Fatal("home hero heart missing")
	}
}
