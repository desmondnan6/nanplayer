// 资源库： SenPlayer-style two-column source cards in our dark
// palette — 本地文件 / 网络链接 / IPTV / media servers / file
// servers, each with name, icon, counts or kind, and last-used time.
package main

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// loadLibraryMeta fetches per-server movie/series counts and last
// playback times for the cards. Failures leave the line out — counts
// are never fabricated.
func (s *shell) loadLibraryMeta() {
	m := &s.private
	if s.svc == nil || m.countsLoaded {
		return
	}
	m.countsLoaded = true
	servers := append([]store.MediaServer(nil), m.servers...)
	go logging.Guard("loadLibraryMeta", func() {
		counts := make(map[int64]mediaserver.Counts)
		for _, row := range servers {
			session, err := s.svc.MediaSession(row.ID)
			if err != nil {
				continue
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			if c, err := mediaserver.ServerCounts(ctx, session); err == nil {
				counts[row.ID] = c
			}
			cancel()
		}
		lastUsed, _ := s.svc.MediaLastUsed()
		s.update(func() {
			m.counts = counts
			m.lastUsed = lastUsed
		})
	})
}

func relativeUsed(at int64) string {
	if at <= 0 {
		return "未观看"
	}
	d := time.Since(time.Unix(at, 0))
	switch {
	case d < time.Minute:
		return "刚刚"
	case d < time.Hour:
		return fmt.Sprintf("%d分钟前", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%d小时前", int(d.Hours()))
	case d < 30*24*time.Hour:
		return fmt.Sprintf("%d天前", int(d.Hours()/24))
	default:
		return time.Unix(at, 0).Format("2006-01-02")
	}
}

type libraryCard struct {
	key      string
	name     string
	icon     iconDraw
	iconCol  style.Color
	bg       style.Color
	line1    string // counts or kind line
	line2L   string
	line2R   string
	current  bool
	onClick  func()
	menuKey  string // "" = no menu
	menuRows []libraryMenuRow
}

type libraryMenuRow struct {
	label string
	fn    func()
}

func (s *shell) libraryCards(m *mediaState) []libraryCard {
	cards := []libraryCard{
		{
			key: "local", name: "本地文件", icon: iconFolder, iconCol: colGold,
			bg: style.RGBA(252, 206, 98, 0.10), line1: "本地", line2R: "未观看",
			onClick: s.pickLocalFile,
		},
		{
			key: "url", name: "网络链接", icon: iconLink, iconCol: style.RGB(110, 168, 255),
			bg: style.RGBA(110, 168, 255, 0.10), line1: "网络链接", line2R: "未观看",
			onClick: func() { s.closeOtherSheets("url"); m.urlOpen, m.urlErr = true, "" },
		},
	}
	iptvLine := "IPTV"
	if n := liveChannelCount(s.live.groups); n > 0 {
		iptvLine = fmt.Sprintf("频道 %d", n)
	}
	cards = append(cards, libraryCard{
		key: "iptv", name: "IPTV", icon: iconTV, iconCol: style.RGB(140, 190, 255),
		bg: style.RGBA(140, 190, 255, 0.10), line1: iptvLine, line2L: "IPTV", line2R: "未观看",
		onClick: func() { s.tab = tabLive },
	})
	for _, row := range m.servers {
		row := row
		line1 := mediaserver.Product(row.Product).DisplayName()
		if c, ok := m.counts[row.ID]; ok {
			line1 = fmt.Sprintf("电影 %d  剧集 %d", c.Movies, c.Series)
		}
		key := mediaserver.Product(row.Product).StorageServerID(row.ServerID) + "\x00" + row.UserID
		cards = append(cards, libraryCard{
			key: fmt.Sprintf("server-%d", row.ID), name: row.ServerName,
			icon: iconStackedPosters, iconCol: colOK,
			bg: style.RGBA(62, 207, 142, 0.10), line1: line1,
			line2L: row.Username, line2R: relativeUsed(m.lastUsed[key]),
			current: m.accountID == row.ID,
			onClick: func() {
				if m.accountID != row.ID {
					m.resetAccount()
					m.accountID = row.ID
					s.reloadHomeMedia()
				}
				s.tab = tabHome
			},
			menuKey: fmt.Sprintf("server:%d", row.ID),
			menuRows: []libraryMenuRow{
				{"重新登录", func() {
					s.media = m
					m.form, m.kind, m.pass, m.err, m.remove = &row, row.Product, "", "", 0
				}},
				{"移除", func() { m.remove = row.ID; m.menu = fmt.Sprintf("server-remove:%d", row.ID) }},
			},
		})
		if m.menu == fmt.Sprintf("server-remove:%d", row.ID) {
			cards[len(cards)-1].menuRows = []libraryMenuRow{
				{"确认移除 " + row.ServerName, func() { s.removeMediaAccount(m, row.ID) }},
				{"取消", func() { m.remove = 0 }},
			}
		}
	}
	if s.svc != nil {
		for _, state := range s.svc.PanProviders() {
			if !state.LoggedIn {
				continue
			}
			state := state
			cards = append(cards, libraryCard{
				key: "pan-" + string(state.Provider), name: state.Label,
				icon: iconCloud, iconCol: style.RGB(110, 200, 255),
				bg:    style.RGBA(110, 200, 255, 0.10),
				line1: "网盘", line2L: "已授权", line2R: "未观看",
				onClick: func() { s.openPanBrowse(state.Provider, state.Label) },
			})
		}
	}
	if s.files != nil {
		for _, row := range s.files.servers {
			row := row
			cards = append(cards, libraryCard{
				key: fmt.Sprintf("file-%d", row.ID), name: row.Name,
				icon: iconCloud, iconCol: style.RGB(170, 150, 255),
				bg:    style.RGBA(170, 150, 255, 0.10),
				line1: fileServerSubtitle(row), line2L: "文件服务器", line2R: "未观看",
				onClick: func() {
					if !s.files.busy {
						s.openFileBrowse(row)
					}
				},
				menuKey: fmt.Sprintf("file:%d", row.ID),
				menuRows: []libraryMenuRow{
					{"编辑", func() { s.openFileForm(row) }},
					{"移除", func() { s.files.remove = row.ID; m.menu = fmt.Sprintf("file-remove:%d", row.ID) }},
				},
			})
			if m.menu == fmt.Sprintf("file-remove:%d", row.ID) {
				cards[len(cards)-1].menuRows = []libraryMenuRow{
					{"确认移除 " + row.Name, func() { s.removeFileServer(row.ID) }},
					{"取消", func() { s.files.remove = 0 }},
				}
			}
		}
	}
	return cards
}

func (s *shell) libraryCardView(m *mediaState, card libraryCard) {
	bg := card.bg
	if card.current {
		bg = colAccentSft
	}
	el := ui.Box().Key(card.key).Style(style.Height(104), style.Radius(20),
		style.Background(bg), style.BorderWidth(1), style.BorderColor(colLine),
		style.Overflow(style.Clip)).Role(ui.RoleButton).Label(card.name).Checked(card.current)
	el.OnPointer(func(ev ui.PointerEvent) {
		if card.menuKey == "" {
			return
		}
		switch ev.Kind {
		case ui.PointerPress:
			m.pressKey, m.pressAt = card.key, time.Now()
		case ui.PointerRelease:
			if m.pressKey == card.key && time.Since(m.pressAt) > 550*time.Millisecond {
				m.suppressClick = true
				s.action(func() { m.menu = card.menuKey })()
			}
			m.pressKey = ""
		case ui.PointerCancel:
			m.pressKey = ""
		}
	})
	el.OnClick(s.action(func() {
		if m.suppressClick {
			m.suppressClick = false
			return
		}
		if card.onClick != nil {
			card.onClick()
		}
	}))
	el.Children(func() {
		ui.Column().Style(style.Position(style.Absolute), style.Left(12), style.Right(12),
			style.Top(10), style.Bottom(9)).Children(func() {
			ui.Row().Style(style.Align(style.Start), style.Gap(6)).Children(func() {
				ui.Row().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(5), style.Align(style.Center)).Children(func() {
					ui.Text(card.name).Style(style.FontSize(15), style.FontWeight(style.Bold),
						style.TextColor(colText), style.SingleLine(true), style.MaxLines(1))
					if card.current {
						ui.Box().Style(style.Width(7), style.Height(7), style.Radius(999),
							style.Background(colOK), style.NoShrink(true))
					}
				})
				iconBox(24, card.iconCol, card.icon)
			})
			ui.Box().Style(style.Grow(1), style.Basis(0))
			if card.current {
				ui.Text("✓ 当前").Style(style.FontSize(11), style.FontWeight(style.Bold), style.TextColor(colAccentLt))
			}
			ui.Text(card.line1).Style(style.FontSize(12.5), style.TextColor(colMuted),
				style.SingleLine(true), style.MaxLines(1))
			ui.Row().Style(style.Align(style.Center), style.Gap(6)).Children(func() {
				ui.Text(card.line2L).Style(style.FontSize(12.5), style.TextColor(colMuted),
					style.Grow(1), style.Basis(0), style.SingleLine(true), style.MaxLines(1))
				ui.Text(card.line2R).Style(style.FontSize(12.5), style.TextColor(colFaint), style.NoShrink(true))
			})
		})
		if card.menuKey != "" {
			menuBtn := ui.Text("···").Style(style.Position(style.Absolute), style.Right(6), style.Top(38),
				style.Width(34), style.Height(28), style.FontSize(15), style.TextColor(colMuted),
				style.TextAlign(style.Center), style.Padding(3, 0)).
				Role(ui.RoleButton).Label(card.name + " 菜单")
			menuBtn.OnClick(s.action(func() { m.menu = card.menuKey }))
		}
	})
}

// libraryMenuPanel is the glass dropdown for + / … / card menus.
func (s *shell) libraryMenuPanel(m *mediaState, rows []libraryMenuRow) {
	mask := ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0),
		style.Top(0), style.Bottom(0), style.Background(style.RGBA(0, 0, 0, 0.25)))
	mask.OnClick(s.action(func() { m.menu = "" }))
	panel := ui.Column().Style(style.Position(style.Absolute), style.Right(16), style.Top(64),
		style.Width(230), style.Radius(18), style.Padding(6, 6), style.Gap(2))
	liquidGlassChrome(panel).Children(func() {
		for _, row := range rows {
			row := row
			ui.Text(row.label).Style(style.FontSize(14.5), style.TextColor(colText),
				style.Padding(11, 12), style.SingleLine(true), style.MaxLines(1)).
				Role(ui.RoleButton).Label(row.label).OnClick(s.action(func() {
				m.menu = ""
				row.fn()
			}))
		}
	})
}

func (s *shell) libraryMenuRows(m *mediaState) []libraryMenuRow {
	switch {
	case m.menu == "add":
		return []libraryMenuRow{
			{"添加服务器", func() { s.openMediaAdd() }},
			{"添加文件服务器", func() { s.openFileSettings() }},
			{"本地文件", s.pickLocalFile},
			{"网络链接", func() { s.closeOtherSheets("url"); m.urlOpen, m.urlErr = true, "" }},
		}
	case m.menu == "more":
		return []libraryMenuRow{
			{"管理服务器", func() { s.openMediaSettings() }},
			{"管理文件服务器", func() { s.openFileSettings() }},
			{"刷新数量", func() { m.countsLoaded = false; s.loadLibraryMeta() }},
		}
	default:
		for _, card := range s.libraryCards(m) {
			if card.menuKey == m.menu || strings.HasPrefix(m.menu, strings.Split(card.menuKey, ":")[0]+"-remove:") &&
				strings.HasSuffix(m.menu, strings.TrimPrefix(card.menuKey, strings.Split(card.menuKey, ":")[0]+":")) {
				return card.menuRows
			}
		}
		return nil
	}
}

// pickLocalFile opens the system document picker (a copy lands in the
// app temp dir on phones) and plays the chosen video.
func (s *shell) pickLocalFile() {
	go logging.Guard("pickLocalFile", func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Title: "选择视频文件",
			Filters: []mygo.FileFilter{
				{Name: "视频", Extensions: []string{"mp4", "mkv", "mov", "avi", "ts", "m4v", "webm", "flv", "wmv", "mpg", "mpeg", "3gp", "rmvb"}},
			},
		})
		s.update(func() {
			if err != nil || len(paths) == 0 {
				return
			}
			name := path.Base(strings.ReplaceAll(paths[0], "\\", "/"))
			title := strings.TrimSuffix(name, path.Ext(name))
			s.openDirectPlayer(title, "", paths[0])
		})
	})
}

func (s *shell) libraryURLSheet(m *mediaState) {
	s.sheetShell("网络链接", func() { m.urlOpen = false }, func() {
		fieldLabel("视频链接（http / https 直链或 m3u8）")
		fieldInput(&m.url, "https://example.com/movie.mp4").Keyboard(ui.KeyboardURL).Label("视频链接")
		if m.urlErr != "" {
			ui.Text(m.urlErr).Style(style.FontSize(13), style.TextColor(colAccentLt))
		}
		accentButton("播放").Role(ui.RoleButton).Label("播放链接").OnClick(s.action(func() {
			raw := strings.TrimSpace(m.url)
			u, err := url.Parse(raw)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
				m.urlErr = "链接不对，填 http 或 https 开头的视频直链。"
				return
			}
			m.urlOpen, m.urlErr = false, ""
			title := strings.TrimSuffix(path.Base(u.Path), path.Ext(u.Path))
			if title == "" || title == "." {
				title = u.Host
			}
			s.openDirectPlayer(title, raw, "")
		}))
	})
}
