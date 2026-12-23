package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// The collector keeps listed order and names failures; the page
// itself only ever feeds it the current server (see loadFavorites).
func TestAggregateFavoritesPartialFailure(t *testing.T) {
	servers := []store.MediaServer{
		{ID: 1, ServerName: "慢的库"},
		{ID: 2, ServerName: "坏的库"},
		{ID: 3, ServerName: "快的库"},
	}
	resolve := func(id int64) (mediaserver.Session, error) {
		return mediaserver.Session{ServerName: servers[id-1].ServerName}, nil
	}
	fetch := func(ctx context.Context, session mediaserver.Session) ([]mediaserver.Item, error) {
		switch session.ServerName {
		case "坏的库":
			return nil, errors.New("无法连接服务器")
		case "慢的库":
			time.Sleep(50 * time.Millisecond)
			return []mediaserver.Item{{ID: "m1", Name: "慢收藏", Type: "Movie", Playable: true, IsFavorite: true}}, nil
		default:
			return []mediaserver.Item{{ID: "m2", Name: "快收藏", Type: "Series", Folder: true, IsFavorite: true}}, nil
		}
	}
	hits, failures := aggregateFavorites(context.Background(), servers, resolve, fetch)
	if len(hits) != 2 || hits[0].serverName != "慢的库" || hits[1].serverName != "快的库" {
		t.Fatalf("hits should keep server order: %+v", hits)
	}
	if len(failures) != 1 || !strings.Contains(failures[0], "坏的库") || !strings.Contains(failures[0], "加载收藏失败") {
		t.Fatalf("failures = %v", failures)
	}
	if got := favoritesSummary(hits); got != "共 2 部 · 慢的库" {
		t.Fatalf("summary = %q", got)
	}
	if favoritesSummary(nil) != "" {
		t.Fatal("empty summary must be empty")
	}
}

// The favorites page labels posters with their server, opens the
// detail page on that server, and back unwinds detail first, then
// the favorites page itself.
func TestFavoritesViewAndBack(t *testing.T) {
	s := fakeShell()
	s.tab = tabHome
	s.favorites = &favoritesState{
		loaded: true,
		notice: "「坏的库」加载收藏失败：无法连接服务器",
		hits: []homeSearchHit{
			{item: mediaserver.Item{ID: "m1", Name: "示例电影", Type: "Movie", Playable: true, Year: "2024", IsFavorite: true},
				session: mediaserver.Session{ServerName: "甲库"}, serverName: "甲库"},
			{item: mediaserver.Item{ID: "s1", Name: "示例剧", Type: "Series", Folder: true, IsFavorite: true},
				session: mediaserver.Session{ServerName: "甲库"}, serverName: "甲库"},
		},
	}
	tt := ui.NewTester(s.view, 390, 844)
	for _, want := range []string{"♥ 我的收藏", "共 2 部 · 甲库", "2024 · 甲库", "「坏的库」加载收藏失败：无法连接服务器"} {
		if !tt.HasText(want) {
			t.Fatalf("favorites missing %q, got %v", want, tt.Texts())
		}
	}
	if err := tt.Click("示例剧"); err != nil {
		t.Fatalf("click favorite: %v", err)
	}
	if s.detail == nil || s.detail.item.ID != "s1" || s.detail.session.ServerName != "甲库" {
		t.Fatalf("favorite did not open its own server's detail: %+v", s.detail)
	}
	// Back closes the detail first; the favorites page stays (its
	// reload is a no-op here: no service in the fake shell, and the
	// hits are kept for the assertion below via err state).
	tt.Key(0, ui.KeyBack)
	if s.detail != nil || s.favorites == nil {
		t.Fatalf("back should close detail only: detail=%v favorites=%v", s.detail, s.favorites)
	}
	tt.Key(0, ui.KeyBack)
	if s.favorites != nil {
		t.Fatal("second back did not close favorites")
	}
}

func TestFavoritesEmptyAndErrorStates(t *testing.T) {
	s := fakeShell()
	s.favorites = &favoritesState{loaded: true}
	tt := ui.NewTester(s.view, 390, 844)
	if !tt.HasExactText("还没有收藏") || !tt.HasText("在影片详情页点「♡ 收藏」") {
		t.Fatalf("empty state missing, got %v", tt.Texts())
	}
	s.favorites = &favoritesState{loaded: true, err: "「甲库」加载收藏失败：无法连接服务器"}
	s.refresh()
	tt.Frame()
	if !tt.HasText("「甲库」加载收藏失败：无法连接服务器") || !tt.HasExactText("重试") {
		t.Fatalf("error state missing, got %v", tt.Texts())
	}
}

// Only the home hero heart opens 我的收藏; 资源库 has no favorites card.
func TestFavoritesEntriesOpenPage(t *testing.T) {
	s := fakeShell()
	s.tab = tabHome
	s.private.servers = []store.MediaServer{{ID: 1, ServerName: "示例服务器"}}
	s.home.mediaLoaded = true
	s.home.mediaAccount = 1
	tt := ui.NewTester(s.view, 390, 844)
	if !tt.HasExactText("我的收藏") {
		t.Fatalf("home favorites entry missing, got %v", tt.Texts())
	}
	if err := tt.Click("我的收藏"); err != nil {
		t.Fatalf("click home entry: %v", err)
	}
	if s.favorites == nil {
		t.Fatal("home entry did not open favorites")
	}
	s.favorites = nil
	s.tab = tabPrivate
	s.refresh()
	tt.Frame()
	if tt.HasExactText("我的收藏") {
		t.Fatal("resource library must not carry a favorites card")
	}
}

// The detail toggle label follows server state; a failed toggle
// changes nothing but the message, and a server-reported state that
// differs from the request is shown as reported.
func TestDetailFavoriteLabelAndApplyResult(t *testing.T) {
	d := &mediaDetailState{item: mediaserver.Item{ID: "m1", Name: "示例电影"}}
	if got := favoriteButtonLabel(d); got != "♡ 收藏" {
		t.Fatalf("label = %q", got)
	}
	d.detail = &mediaserver.Detail{Item: d.item, IsFavorite: true}
	if got := favoriteButtonLabel(d); got != "♥ 已收藏" || !detailIsFavorite(d) {
		t.Fatalf("detail state must win: label = %q", got)
	}
	d.favBusy, d.favTarget = true, false
	if got := favoriteButtonLabel(d); got != "取消中…" {
		t.Fatalf("busy label = %q", got)
	}
	applyFavoriteResult(d, false, false, errors.New("无法连接服务器"))
	if d.favBusy || !detailIsFavorite(d) || !strings.Contains(d.favErr, "取消收藏失败") {
		t.Fatalf("failure must keep server state: %+v err=%q", d.detail, d.favErr)
	}
	applyFavoriteResult(d, false, true, nil)
	if !detailIsFavorite(d) || !strings.Contains(d.favErr, "按服务器状态显示") {
		t.Fatalf("mismatch must show reported state: err=%q", d.favErr)
	}
	applyFavoriteResult(d, false, false, nil)
	if detailIsFavorite(d) || d.item.IsFavorite || d.favErr != "" {
		t.Fatalf("unmark not applied: %+v", d.detail)
	}
}

// The detail page shows the favorite icon under 播放, filled when
// the server says favorited.
func TestMediaDetailFavoriteButtonRenders(t *testing.T) {
	s := fakeShell()
	s.detail = &mediaDetailState{
		session: mediaserver.Session{ServerName: "示例服务器", BaseURL: "https://media.example.com"},
		item:    mediaserver.Item{ID: "m1", Name: "示例电影", Type: "Movie", Playable: true},
		detail: &mediaserver.Detail{
			Item:       mediaserver.Item{ID: "m1", Name: "示例电影", Type: "Movie", Playable: true, IsFavorite: true},
			IsFavorite: true,
		},
	}
	tt := ui.NewTester(s.view, 390, 844)
	if !tt.HasExactText("♥") || !tt.HasExactText("播放") || !tt.HasExactText("收藏") {
		t.Fatalf("favorite/play buttons missing, got %v", tt.Texts())
	}
	play, ok := tt.Find("播放")
	if !ok {
		t.Fatal("play button not found")
	}
	fav, ok := tt.Find("♥")
	if !ok {
		t.Fatal("favorite button not found")
	}
	if fav.Y <= play.Y {
		t.Fatalf("favorite icon should sit under play: play=%+v fav=%+v", play, fav)
	}
}
