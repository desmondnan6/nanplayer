package main

// 资源库网盘浏览： authorized cloud drives get a card in 资源库;
// tapping it browses the user's own drive folders and plays video
// files through the pan resolver (own-file episode IDs).

import (
	"context"
	"path"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
)

type panBrowseState struct {
	provider pan.Provider
	label    string
	stack    []panBrowsePage
	busy     bool
	err      string
}

type panBrowsePage struct {
	dir     string
	title   string
	entries []pan.DriveEntry
	loaded  bool
	scroll  *ui.ScrollState
}

func (s *shell) openPanBrowse(provider pan.Provider, label string) {
	b := &panBrowseState{provider: provider, label: label}
	b.stack = []panBrowsePage{{dir: pan.DriveRootID(provider), title: label}}
	s.panBrowse = b
	s.loadPanPage(b, 0)
}

func (s *shell) loadPanPage(b *panBrowseState, idx int) {
	if idx < 0 || idx >= len(b.stack) {
		return
	}
	dir := b.stack[idx].dir
	b.busy, b.err = true, ""
	go logging.Guard("loadPanPage", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		entries, err := pan.ListDrive(ctx, b.provider, dir)
		s.update(func() {
			if s.panBrowse != b {
				return
			}
			b.busy = false
			if err != nil {
				b.err = mediaErrorText(err)
				return
			}
			if idx < len(b.stack) && b.stack[idx].dir == dir {
				b.stack[idx].entries = entries
				b.stack[idx].loaded = true
			}
		})
	})
}

func (s *shell) panBrowseBack() {
	b := s.panBrowse
	if b == nil {
		return
	}
	if len(b.stack) > 1 {
		b.stack = b.stack[:len(b.stack)-1]
		b.err = ""
		return
	}
	s.panBrowse = nil
}

func (s *shell) panBrowseView() {
	b := s.panBrowse
	page := &b.stack[len(b.stack)-1]
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(s.insets.Top+4, 16, 4, 16),
			style.Gap(8), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			backControl("返回").OnClick(s.action(s.panBrowseBack))
			ui.Column().Style(style.Grow(1), style.Basis(0), style.Gap(1)).Children(func() {
				ui.Text(page.title).Style(style.FontSize(17), style.FontWeight(style.Bold),
					style.TextColor(colText), style.SingleLine(true), style.MaxLines(1))
				ui.Text(b.label+" · 我的网盘").Style(style.FontSize(12), style.TextColor(colMuted),
					style.SingleLine(true), style.MaxLines(1))
			})
		})
		pageScroll().TrackScroll(keepScroll(&page.scroll)).Children(func() {
			ui.Column().Style(style.Width(style.Fill),
				style.Padding(8, 16, tabPageBottomPadding, 16), style.Gap(8)).Children(func() {
				switch {
				case b.busy && !page.loaded:
					ui.Text("正在加载…").Style(style.TextColor(colMuted))
				case b.err != "":
					ui.Text(b.err).Style(style.TextColor(colAccentLt))
					ui.Button("重试").OnClick(s.action(func() {
						s.loadPanPage(b, len(b.stack)-1)
					}))
				case page.loaded && len(page.entries) == 0:
					ui.Text("这个目录是空的").Style(style.TextColor(colMuted))
				}
				for _, entry := range page.entries {
					s.panEntryRow(b, page, entry)
				}
			})
		})
	})
}

func (s *shell) panEntryRow(b *panBrowseState, page *panBrowsePage, entry pan.DriveEntry) {
	isVideo := !entry.IsDir && pan.IsVideoFilename(entry.Name)
	row := ui.Row().Key(entry.ID+entry.Path).Style(style.Width(style.Fill),
		style.Padding(8, 10), style.Gap(12), style.Align(style.Center),
		style.Radius(14), style.Background(colFlat))
	if entry.IsDir || isVideo {
		row.Role(ui.RoleButton).Label(entry.Name)
		row.OnClick(s.action(func() {
			if entry.IsDir {
				dir := entry.ID
				if b.provider == pan.ProviderBaidu {
					dir = entry.Path
				}
				b.stack = append(b.stack, panBrowsePage{dir: dir, title: entry.Name})
				s.loadPanPage(b, len(b.stack)-1)
				return
			}
			s.playPanEntry(b, page, entry)
		}))
	}
	row.Children(func() {
		icon := iconLayers
		if entry.IsDir {
			icon = iconFolder
		} else if isVideo {
			icon = iconPlay
		}
		ui.Row().Style(style.Width(48), style.Height(56), style.Radius(8),
			style.Background(colFlat2), style.Align(style.Center),
			style.Justify(style.Center), style.NoShrink(true)).Children(func() {
			iconBox(22, colMuted, icon)
		})
		ui.Column().Style(style.Grow(1), style.Basis(0), style.Gap(3)).Children(func() {
			nameCol := colText
			if !entry.IsDir && !isVideo {
				nameCol = colMuted
			}
			ui.Text(entry.Name).Style(style.FontSize(15), style.TextColor(nameCol),
				style.SingleLine(true), style.MaxLines(2))
			sub := "文件"
			if entry.IsDir {
				sub = "文件夹"
			} else if entry.Size > 0 {
				sub = fileSizeText(entry.Size)
			}
			ui.Text(sub).Style(style.FontSize(12), style.TextColor(colMuted),
				style.SingleLine(true), style.MaxLines(1))
		})
		if entry.IsDir {
			ui.Text("›").Style(style.FontSize(18), style.TextColor(colFaint), style.NoShrink(true))
		}
	})
}

// playPanEntry plays the tapped video with its folder siblings as
// the episode list, through pan:// own-file episode IDs.
func (s *shell) playPanEntry(b *panBrowseState, page *panBrowsePage, entry pan.DriveEntry) {
	var episodes []catalog.Episode
	index := 0
	for _, e := range page.entries {
		if e.IsDir || !pan.IsVideoFilename(e.Name) {
			continue
		}
		if e.ID == entry.ID && e.Path == entry.Path {
			index = len(episodes)
		}
		episodes = append(episodes, catalog.Episode{
			ID: pan.EncodeEpisodeID(pan.FileItem{
				Provider: b.provider, FileID: e.ID, Name: e.Name,
				Size: e.Size, Own: true, Path: e.Path,
			}),
			Name: e.Name,
		})
	}
	if len(episodes) == 0 {
		return
	}
	title := strings.TrimSuffix(entry.Name, path.Ext(entry.Name))
	s.launchPlayer(&playerState{
		title:  title,
		detail: catalog.Detail{Sources: []catalog.Source{{Name: b.label, Episodes: episodes}}},
		epIdx:  index, epRevealed: -1, fromTab: tabPrivate,
		mediaAudioIndex: -1,
	})
}
