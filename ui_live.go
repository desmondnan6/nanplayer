// The live page shows a flat channel list, with filters and favorite shortcuts.
package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/logging"
)

type liveState struct {
	started bool
	loading bool
	groups  []liveGroupVM
	failed  []string // human failure lines, one per failed source
	err     string   // whole-load failure
	notice  string
	query   string
	filter  string
	list    *ui.ScrollState

	importOpen  bool
	importURL   string
	importing   bool
	importError string
}

const liveFavoritesFilter = "favorites"

var liveSearchReplacer = strings.NewReplacer(" ", "", "-", "")

func liveSearchKey(text string) string {
	return liveSearchReplacer.Replace(strings.ToLower(strings.TrimSpace(text)))
}

func (l *liveState) channelRows() (rows, favorites []liveChannelRow) {
	query := liveSearchKey(l.query)
	for _, group := range l.groups {
		for _, ch := range group.Channels {
			if ch.Favorite {
				favorites = append(favorites, ch)
			}
			if l.filter != "" && l.filter != "group:"+group.Name && (l.filter != liveFavoritesFilter || !ch.Favorite) {
				continue
			}
			if query == "" || strings.Contains(liveSearchKey(ch.Name), query) {
				rows = append(rows, ch)
			}
		}
	}
	return rows, favorites
}

func (s *shell) loadLive() {
	s.live.loading = true
	s.live.err = ""
	go logging.Guard("loadLive", func() {
		result, err := s.svc.LiveChannels(context.Background())
		s.update(func() {
			s.live.loading = false
			if err != nil {
				s.live.err = "频道列表没拉到，检查网络后重试"
				s.live.groups = nil
				return
			}
			s.live.groups = liveGroupsOf(result)
			if strings.HasPrefix(s.live.filter, "group:") {
				name := strings.TrimPrefix(s.live.filter, "group:")
				s.live.filter = ""
				for _, group := range s.live.groups {
					if group.Name == name {
						s.live.filter = "group:" + name
						break
					}
				}
			}
			s.live.failed = s.live.failed[:0]
			for _, f := range result.Failed {
				s.live.failed = append(s.live.failed, liveFailureText(f.SourceName))
			}
		})
	})
}

func (s *shell) liveView() {
	if !s.live.started {
		s.live.started = true
		s.loadLive()
	}
	ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Padding(10, 16, 6, 16), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				ui.Text("直播频道").Style(style.FontSize(18), style.FontWeight(style.Bold), style.TextColor(colText))
				ui.Box().Style(style.Grow(1), style.Basis(0))
				chip("导入频道表", false).OnClick(s.action(func() {
					s.live.importError = ""
					s.live.importOpen = true
				}))
			})
			noticeBanner(s.live.notice, 0, 8)
			query := ui.NewSignal(s.live.query)
			scroll := keepScroll(&s.live.list)
			ui.Row().Key("live-search").Style(style.Align(style.Center), style.Gap(7), style.Background(colFlat), style.BorderWidth(1), style.BorderColor(colLineSoft), style.Radius(999), style.Padding(6, 12), style.Margin(6, 16, 6, 16), style.NoShrink(true)).
				Children(func() {
					iconBox(16, colMuted, iconSearch)
					ui.TextInput(query).OnChange(func() { scroll.ScrollTo(0, 0) }).Placeholder("搜台名，比如 CCTV-1").
						Keyboard(ui.KeyboardSearch).Label("搜索频道").
						Style(style.FontSize(14), style.BorderWidth(0), style.Grow(1), style.Basis(0), style.MinWidth(0))
				})
			ui.Dynamic(func() {
				s.live.query = query.Get()
				channels, favorites := s.live.channelRows()
				s.liveFilters(len(favorites))
				s.liveList(channels, favorites)
			})
		})
		if s.live.importOpen {
			s.importLiveSheet()
		}
	})
}

func (s *shell) liveFilters(favorites int) {
	ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill), style.NoShrink(true), style.Gap(8), style.Padding(5, 16)).Key("live-filters").Scrollbars(false).Children(func() {
		filter := func(key, name string, count int) {
			chip(fmt.Sprintf("%s %d", name, count), s.live.filter == key).Role(ui.RoleButton).OnClick(s.action(func() {
				s.live.filter = key
				s.live.list.ScrollTo(0, 0)
			}))
		}
		filter("", "全部", liveChannelCount(s.live.groups))
		filter(liveFavoritesFilter, "★ 收藏", favorites)
		for _, group := range s.live.groups {
			filter("group:"+group.Name, group.Name, len(group.Channels))
		}
	})
}

func (s *shell) liveFavoriteStrip(favorites []liveChannelRow) {
	ui.Column().Style(style.Width(style.Fill), style.Padding(6, 0), style.Gap(5)).Children(func() {
		ui.Text("我的收藏").Style(style.FontSize(13), style.TextColor(colMuted), style.Padding(0, 16))
		ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill), style.Gap(8), style.Padding(2, 16)).Scrollbars(false).Children(func() {
			for i, ch := range favorites {
				card := ui.Column().Key(i).Style(style.Width(liveLogoW), style.NoShrink(true), style.Align(style.Center), style.Gap(3)).Role(ui.RoleButton).Label("播放收藏 " + ch.Name)
				card.Children(func() {
					liveChannelLogo(ch)
					ui.Text(ch.Name).Style(style.FontSize(11), style.TextColor(colText), style.SingleLine(true), style.MaxLines(1))
					ui.Text("● 直播").Style(style.FontSize(10), style.TextColor(colAccent))
				})
				card.OnClick(s.action(func() {
					s.openLivePlayer(ch)
				}))
			}
		})
	})
}

// importLiveSheet is the prototype sh-import-live: address field,
// clipboard paste and import.
func (s *shell) importLiveSheet() {
	s.urlImportSheet(urlImportSheetOpts{
		title: "导入直播源", label: "直播源地址（M3U / TXT 频道表链接）", placeholder: "https://…/channels.m3u",
		dst: &s.live.importURL, busy: s.live.importing,
		errText: s.live.importError,
		hint:    "启用的直播源会一起显示在直播页。可在设置里管理直播源。",
		onClose: func() { s.live.importOpen = false }, onSubmit: s.startLiveImport,
	})
}

func (s *shell) startLiveImport() {
	raw := strings.TrimSpace(s.live.importURL)
	if raw == "" || s.live.importing {
		return
	}
	s.live.importing = true
	s.live.importError = ""
	s.update(func() {})
	go logging.Guard("startLiveImport", func() {
		err := s.svc.ImportLiveSources(context.Background(), raw)
		s.update(func() {
			s.live.importing = false
			if err != nil {
				s.live.importError = importErrorText(err)
				return
			}
			s.live.importURL = ""
			s.live.importOpen = false
			s.live.notice = "导入成功"
			s.loadLive()
			s.reloadLiveSources()
		})
	})
}

func (s *shell) liveList(channels, favorites []liveChannelRow) {
	empty := len(channels) == 0
	showFavorites := len(favorites) > 0 && s.live.filter == "" && strings.TrimSpace(s.live.query) == ""
	failures := len(s.live.failed)
	firstChannel := failures
	if showFavorites {
		firstChannel++
	}
	count := firstChannel + len(channels) + 1
	if empty {
		count++
	}
	indexedList(count, func(i int) {
		switch {
		case i < failures:
			ui.Text(s.live.failed[i]).Style(style.FontSize(13), style.TextColor(colAccentLt), style.Padding(6, 16, 0, 16))
		case i < firstChannel:
			s.liveFavoriteStrip(favorites)
		case i == count-1:
			ui.Box().Style(style.Height(tabPageBottomPadding))
		case empty:
			s.liveEmpty()
		default:
			s.liveChannelRow(channels[i-firstChannel])
		}
	}).TrackScroll(s.live.list)
}

func (s *shell) liveEmpty() {
	switch {
	case s.live.loading:
		skelLiveRows()
	case s.live.err != "":
		s.retryBlock(s.live.err, 16, 16, s.loadLive)
	case strings.TrimSpace(s.live.query) != "":
		ui.Text("没有找到匹配的频道").Style(style.FontSize(14), style.TextColor(colMuted), style.Padding(16))
	case s.live.filter == liveFavoritesFilter:
		ui.Text("还没有收藏频道，点频道右侧的星标即可收藏").Style(style.FontSize(14), style.TextColor(colMuted), style.Padding(16))
	default:
		ui.Text("还没有直播频道，点右上导入频道表").Style(style.FontSize(14), style.TextColor(colMuted), style.Padding(16, 16))
	}
}

// liveChannelRow is the prototype .chan card: flat fill, hairline
// border, radius 18; the station mark sits in the row with no frame,
// then the name, the now line and the LIVE dot.
// The favorite star (real feature, no prototype slot) stays small
// at the right edge.
func (s *shell) liveChannelRow(ch liveChannelRow) {
	row := ui.Row().Style(style.Margin(8, 16, 0, 16), style.Padding(12, 12), style.Gap(10), style.Align(style.Center), style.Background(colFlat), style.BorderWidth(1), style.BorderColor(colLineSoft), style.Radius(18))
	row.Children(func() {
		liveChannelLogo(ch)
		ui.Column().Style(style.Grow(1), style.Basis(0), style.Gap(2)).Children(func() {
			ui.Text(ch.Name).Style(style.FontSize(15), style.TextColor(colText), style.SingleLine(true), style.MaxLines(1))
			meta := fmt.Sprintf("%s · %d 条线路", ch.Group, len(ch.Streams))
			if ch.SourceName != "" {
				meta += " · " + ch.SourceName
			}
			ui.Text(meta).Style(style.FontSize(12), style.TextColor(colMuted), style.SingleLine(true), style.MaxLines(1))
		})
		ui.Text("● LIVE").Style(style.FontSize(11), style.TextColor(colAccent), style.NoShrink(true))
		star := "☆"
		starColor := colFaint
		if ch.Favorite {
			star = "★"
			starColor = colGold
		}
		action := "收藏 "
		if ch.Favorite {
			action = "取消收藏 "
		}
		starEl := ui.Text(star).Style(style.FontSize(16), style.TextColor(starColor), style.Padding(6, 2), style.NoShrink(true)).Role(ui.RoleButton).Label(action + ch.Name)
		starEl.OnClick(s.action(func() {
			s.toggleLiveFavorite(ch)
		}))
	})
	row.OnClick(s.action(func() {
		s.openLivePlayer(ch)
	}))
}

const (
	liveLogoW float32 = 88
	liveLogoH float32 = 36
)

// liveChannelLogo shows the station mark on its own. The marks are long
// strips, so the slot is wide and the picture keeps its proportions.
// There is no plate, border or corner around it.
func liveChannelLogo(ch liveChannelRow) {
	label := "台标 " + ch.Name
	if ch.Logo != "" {
		posterImage(ch.Logo, 360).Fit(ui.Contain).Style(style.Width(liveLogoW), style.Height(liveLogoH), style.NoShrink(true)).
			Role(ui.RoleImage).Label(label)
		return
	}
	ui.Column().Style(style.Width(liveLogoW), style.Height(liveLogoH), style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
		Role(ui.RoleImage).Label(label).Children(func() {
		ui.Text(firstRune(ch.Name)).Style(style.FontSize(15), style.FontWeight(style.Bold), style.TextColor(colText))
	})
}

// firstRune is the channel's first character for the logo block.
func firstRune(s string) string {
	for _, r := range s {
		return string(r)
	}
	return "?"
}

// toggleLiveFavorite flips the favorite mark optimistically, then
// persists off the UI thread; a failed write reloads the list.
func (s *shell) toggleLiveFavorite(ch liveChannelRow) {
	for gi := range s.live.groups {
		for ci := range s.live.groups[gi].Channels {
			row := &s.live.groups[gi].Channels[ci]
			if row.SourceID == ch.SourceID && row.Name == ch.Name && row.Group == ch.Group {
				row.Favorite = !row.Favorite
			}
		}
	}
	go logging.Guard("toggleLiveFavorite", func() {
		var err error
		if ch.Favorite {
			err = s.svc.RemoveLiveFavorite(ch.SourceID, ch.Name, ch.Group)
		} else {
			err = s.svc.AddLiveFavorite(ch.SourceID, ch.Name, ch.Group)
		}
		if err != nil {
			s.update(func() { s.loadLive() })
		}
	})
}
