// 我的收藏： the currently selected server's server-side favorites
// only — same rule as continue-watching, switching servers swaps
// the page, never a cross-server aggregate. Favorites live on the
// server (Emby/Jellyfin UserData.IsFavorite), never locally, so
// this page is a fresh fetch each time it opens and each time a
// detail page over it closes.
package main

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

type favoritesState struct {
	hits   []homeSearchHit
	busy   bool
	loaded bool
	err    string // every server failed (or none is signed in)
	notice string // some servers failed; the list is partial
	read   uint64
	scroll *ui.ScrollState
}

func (s *shell) openFavorites() {
	if s.favorites == nil {
		s.favorites = &favoritesState{}
	}
	s.loadFavorites()
}

func (s *shell) closeFavorites() {
	s.favorites = nil
}

// loadFavorites fetches the current server's favorites only.
func (s *shell) loadFavorites() {
	f := s.favorites
	if f == nil {
		return
	}
	if len(s.private.servers) == 0 || s.svc == nil {
		f.busy, f.loaded = false, true
		f.hits = nil
		f.err = "还没添加服务器，先在「设置 → 资源库」添加 Emby / Jellyfin / Plex 服务器。"
		f.notice = ""
		return
	}
	f.busy = true
	f.err, f.notice = "", ""
	f.read++
	read := f.read
	account, ok := s.currentHomeServer()
	if !ok {
		f.busy, f.loaded = false, true
		f.err = "还没添加服务器，先在「设置 → 资源库」添加 Emby / Jellyfin / Plex 服务器。"
		return
	}
	servers := []store.MediaServer{account}
	go logging.Guard("loadFavorites", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		hits, failures := aggregateFavorites(ctx, servers,
			func(id int64) (mediaserver.Session, error) { return s.svc.MediaSession(id) },
			func(ctx context.Context, session mediaserver.Session) ([]mediaserver.Item, error) {
				return mediaserver.Favorites(ctx, session, 500)
			})
		s.update(func() {
			if s.favorites != f || f.read != read {
				return
			}
			f.busy, f.loaded = false, true
			f.hits = hits
			switch {
			case len(failures) == len(servers):
				f.err = strings.Join(failures, "\n")
			case len(failures) > 0:
				f.notice = strings.Join(failures, "\n")
			}
		})
	})
}

// aggregateFavorites is collectAllServers for the favorites fetch,
// kept separate so tests can drive it with fakes.
func aggregateFavorites(ctx context.Context, servers []store.MediaServer,
	resolve func(id int64) (mediaserver.Session, error),
	fetch func(ctx context.Context, session mediaserver.Session) ([]mediaserver.Item, error),
) (hits []homeSearchHit, failures []string) {
	return collectAllServers(ctx, servers, "加载收藏", resolve, fetch)
}

// favoritesSummary is the count line under the title.
func favoritesSummary(hits []homeSearchHit) string {
	if len(hits) == 0 {
		return ""
	}
	if name := hits[0].serverName; name != "" {
		return fmt.Sprintf("共 %d 部 · %s", len(hits), name)
	}
	return fmt.Sprintf("共 %d 部", len(hits))
}

func (s *shell) favoritesView() {
	f := s.favorites
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(10, 16, 6, 16), style.Gap(10), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			backControl("返回").OnClick(s.action(s.closeFavorites))
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(1)).Children(func() {
				ui.Text("♥ 我的收藏").Style(style.FontSize(19), style.FontWeight(style.Bold), style.TextColor(colText))
				if summary := favoritesSummary(f.hits); summary != "" {
					ui.Text(summary).Style(style.FontSize(12), style.TextColor(colMuted), style.SingleLine(true), style.MaxLines(1))
				}
			})
			label := "刷新"
			if f.busy {
				label = "加载中…"
			}
			chip(label, false).Style(style.MinHeight(38), style.Padding(8, 16)).Role(ui.RoleButton).Label("刷新收藏").Disabled(f.busy).OnClick(s.action(s.loadFavorites))
		})
		pageScroll().TrackScroll(keepScroll(&f.scroll)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, 0, tabPageBottomPadding, 0)).Children(func() {
				s.favoritesBody(f)
			})
		})
	})
}

func (s *shell) favoritesBody(f *favoritesState) {
	if f.notice != "" {
		ui.Text(f.notice).Style(style.FontSize(13), style.TextColor(colAccentLt), style.Padding(8, 16, 0, 16))
	}
	switch {
	case f.busy && len(f.hits) == 0:
		ui.Text("正在加载收藏…").Style(style.FontSize(14), style.TextColor(colMuted), style.Padding(12, 16))
	case f.err != "":
		ui.Column().Style(style.Width(style.Fill), style.Padding(12, 16), style.Gap(8)).Children(func() {
			ui.Text(f.err).Style(style.FontSize(14), style.TextColor(colAccentLt))
			ui.Button("重试").OnClick(s.action(s.loadFavorites))
		})
	case f.loaded && len(f.hits) == 0:
		ui.Column().Style(style.Width(style.Fill), style.Padding(24, 16), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text("♡").Style(style.FontSize(34), style.TextColor(colFaint))
			ui.Text("还没有收藏").Style(style.FontSize(16), style.FontWeight(style.Bold), style.TextColor(colText))
			ui.Text("在影片详情页点「♡ 收藏」，就会出现在这里。").Style(style.FontSize(13), style.TextColor(colMuted), style.TextAlign(style.Center))
		})
	default:
		s.serverHitGrid(f.hits)
	}
}
