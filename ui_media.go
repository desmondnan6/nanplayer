package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

type mediaState struct {
	accountID int64
	servers   []store.MediaServer
	form      *store.MediaServer
	kind      string // add-form server type: "" = Emby/Jellyfin auto-detect, "plex"
	address   string
	port      string
	useHTTPS  bool
	user      string
	pass      string
	showPass  bool
	remove    int64
	loaded    bool

	// Resource-library cards.
	counts        map[int64]mediaserver.Counts
	countsLoaded  bool
	lastUsed      map[string]int64
	menu          string
	urlOpen       bool
	url           string
	urlErr        string
	pressKey      string
	pressAt       time.Time
	suppressClick bool

	session mediaserver.Session
	browse  []*mediaPage

	// busy is a user action in flight (login/save/remove/load page);
	// loading is only the server-list read. They must stay separate:
	// openMediaAdd reads the list while the form is already open, and
	// sharing busy made the login button open as「正在登录…」disabled
	// before the user touched anything (the read's completion only
	// refreshes the page, never the form, so it never cleared).
	busy    bool
	loading bool
	err     string
	cancel  context.CancelFunc
}

type mediaPage struct {
	item      mediaserver.Item
	items     []mediaserver.Item
	next      int
	pauseAuto bool
	scroll    *ui.ScrollState
}

func (s *shell) openMediaSettings() {
	s.closeOtherSheets("media")
	m := &mediaState{}
	s.media = m
	s.loadMediaServers(m)
}

// openMediaAdd goes straight to the add-server form: routing through
// the manage sheet first flashed it under the form.
func (s *shell) openMediaAdd() {
	s.closeOtherSheets("media")
	m := &mediaState{form: &store.MediaServer{}, useHTTPS: true}
	s.media = m
	s.loadMediaServers(m)
}

func (s *shell) loadMediaServers(m *mediaState) {
	if m.loading {
		return
	}
	m.loading = true
	go logging.Guard("loadMediaServers", func() {
		rows, err := s.svc.MediaServers()
		s.update(func() {
			if !s.activeMedia(m) {
				return
			}
			m.loading = false
			if m.form == nil {
				// The form shows m.err as its login error; a list
				// read failing behind an open form is not that.
				m.err = mediaErrorText(err)
			}
			if err != nil {
				return
			}
			m.servers = rows
			m.loaded = true
			library := &s.private
			library.loaded = true
			library.countsLoaded = false
			s.serversRead = true
			s.serversLoaded = true
			library.servers = rows
			if library.accountID == 0 && s.svc != nil {
				var saved int64
				if found, err := s.svc.GetSetting(currentAccountKey, &saved); err == nil && found {
					library.accountID = saved
				}
			}
			keep := false
			for _, row := range rows {
				if row.ID == library.accountID {
					keep = true
				}
			}
			if !keep {
				library.resetAccount()
			}
			// The current server may only be known now (first load) or
			// may have changed; the resume strip follows it.
			s.loadContinueWatching()
		})
	})
}

func (s *shell) activeMedia(m *mediaState) bool {
	return s.media == m || &s.private == m
}

const currentAccountKey = "media.currentAccountID"

// setCurrentAccount switches the current server and remembers it, so
// reopening the app returns to the same server instead of the first.
func (s *shell) setCurrentAccount(id int64) {
	s.private.resetAccount()
	s.private.accountID = id
	if s.svc != nil {
		go logging.Guard("setCurrentAccount", func() {
			_ = s.svc.SetSetting(currentAccountKey, id)
		})
	}
}

func (m *mediaState) resetAccount() {
	m.stop()
	m.accountID, m.session, m.browse = 0, mediaserver.Session{}, nil
}

func mediaErrorText(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, store.ErrNotFound):
		return "这个账号已移除"
	default:
		return err.Error()
	}
}

func (m *mediaState) begin() context.Context {
	m.stop()
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.busy, m.err = true, ""
	return ctx
}

func (m *mediaState) stop() {
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.busy, m.err = false, ""
}

func (s *shell) mediaBack() {
	m := s.media
	if m.busy {
		return
	}
	if m.form != nil {
		m.form, m.pass, m.err = nil, "", ""
		return
	}
	m.stop()
	s.media = nil
}

func (m *mediaState) backToParent() {
	m.stop()
	m.browse = m.browse[:len(m.browse)-1]
}

// privateLibrary is the 资源库 tab: SenPlayer-style two-column
// source cards in our dark palette, + to add, … for management.
func (s *shell) privateLibrary() {
	m := &s.private
	if len(m.browse) > 1 {
		s.mediaBrowseView(m, m.browse[len(m.browse)-1])
		return
	}
	if !m.loaded && !m.loading && !m.busy {
		s.loadMediaServers(m)
	}
	if m.loaded {
		s.loadLibraryMeta()
	}
	cards := s.libraryCards(m)
	top := s.insets.Top
	ui.Box().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
		ui.ScrollView().Style(style.Grow(1), style.Basis(0), style.Width(style.Fill)).Children(func() {
			ui.Column().Style(style.Padding(top+10, 14, 24, 14), style.Gap(10)).Children(func() {
				ui.Row().Style(style.Align(style.Center), style.Gap(10)).Children(func() {
					ui.Text("资源库").Style(style.FontSize(26), style.FontWeight(style.Bold),
						style.TextColor(colText), style.Grow(1), style.Basis(0))
					for _, btn := range []struct{ glyph, label, menu string }{
						{"＋", "添加来源", "add"}, {"···", "更多", "more"},
					} {
						btn := btn
						b := ui.Box().Style(style.Width(40), style.Height(40), style.Radius(999),
							style.Align(style.Center), style.Justify(style.Center)).
							Role(ui.RoleButton).Label(btn.label)
						liquidGlassChrome(b).Children(func() {
							ui.Text(btn.glyph).Style(style.FontSize(17), style.FontWeight(style.Bold), style.TextColor(colText))
						})
						b.OnClick(s.action(func() { m.menu = btn.menu }))
					}
				})
				if m.err != "" {
					ui.Text(m.err).Style(style.FontSize(13), style.TextColor(colAccentLt))
				}
				for i := 0; i < len(cards); i += 2 {
					ui.Row().Style(style.Gap(10)).Children(func() {
						for _, card := range cards[i:min(i+2, len(cards))] {
							ui.Box().Style(style.Grow(1), style.Basis(0)).Children(func() {
								s.libraryCardView(m, card)
							})
						}
						if i+1 >= len(cards) {
							ui.Box().Style(style.Grow(1), style.Basis(0))
						}
					})
				}
				if (m.loaded || s.serversLoaded || s.serversRead || s.svc == nil) && len(m.servers) == 0 {
					ui.Text("还没添加服务器。点右上 ＋ 添加 Emby / Jellyfin / Plex 服务器，或添加文件服务器（WebDAV / SMB / FTP）。").
						Style(style.FontSize(13), style.TextColor(colMuted))
				}
			})
		})
		if rows := s.libraryMenuRows(m); m.menu != "" && rows != nil {
			s.libraryMenuPanel(m, rows)
		}
		if m.urlOpen {
			s.libraryURLSheet(m)
		}
	})
}

// mediaServerRow is one signed-in server in the 媒体库 tab. Tapping it
// switches the current server and goes home; 重新登录/移除 manage it.
func (s *shell) mediaServerRow(m *mediaState, row store.MediaServer) {
	current := m.accountID == row.ID
	bg := colFlat
	if current {
		bg = colAccentSft
	}
	card := ui.Column().Key(row.ID).Style(style.Width(style.Fill), style.Padding(12, 14), style.Gap(6), style.Radius(14), style.Background(bg)).
		Role(ui.RoleButton).Label("切换到 " + row.ServerName).Checked(current)
	card.Children(func() {
		ui.Row().Style(style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text(row.ServerName).Style(style.FontSize(16), style.FontWeight(style.Bold), style.Grow(1), style.Basis(0), style.SingleLine(true), style.MaxLines(1))
			if current {
				ui.Text("✓ 当前").Style(style.FontSize(12), style.TextColor(colAccentLt), style.NoShrink(true))
			}
		})
		ui.Text(mediaserver.Product(row.Product).DisplayName()+" · "+row.Username).Style(style.FontSize(13), style.TextColor(colMuted), style.SingleLine(true), style.MaxLines(1))
		ui.Row().Style(style.Gap(16), style.Wrap(true)).Children(func() {
			ui.Text("重新登录").Style(style.FontSize(12), style.TextColor(colMuted), style.Padding(6, 4)).
				Role(ui.RoleButton).Disabled(m.busy).OnClick(s.action(func() {
				s.media = m
				m.form, m.kind, m.pass, m.showPass, m.err, m.remove = &row, row.Product, "", false, "", 0
			}))
			remove := "移除"
			if m.remove == row.ID {
				remove = "确认移除"
			}
			ui.Text(remove).Style(style.FontSize(12), style.TextColor(colMuted), style.Padding(6, 4)).
				Role(ui.RoleButton).Disabled(m.busy).OnClick(s.action(func() {
				if m.remove == row.ID {
					s.removeMediaAccount(m, row.ID)
				} else {
					m.remove = row.ID
				}
			}))
		})
	})
	card.OnClick(s.action(func() {
		if m.accountID != row.ID {
			s.setCurrentAccount(row.ID)
			s.reloadHomeMedia()
		}
		s.tab = tabHome
	}))
}

func (s *shell) mediaAccountRows(m *mediaState) {
	if m.busy || m.loading {
		ui.Text("正在处理…").Style(style.TextColor(colMuted))
	}
	if m.err != "" {
		ui.Text(m.err).Style(style.TextColor(colAccentLt))
	}
	for _, row := range m.servers {
		ui.Column().Key(row.ID).Style(style.Width(style.Fill), style.Padding(12, 14), style.Gap(6), style.Radius(14), style.Background(colFlat)).Children(func() {
			ui.Text(row.ServerName).Style(style.FontSize(16), style.FontWeight(style.Bold), style.SingleLine(true), style.MaxLines(1))
			ui.Text(mediaserver.Product(row.Product).DisplayName()+" · "+row.Username).Style(style.FontSize(13), style.TextColor(colMuted), style.SingleLine(true), style.MaxLines(1))
			ui.Row().Style(style.Gap(16), style.Wrap(true)).Children(func() {
				ui.Text("重新登录").Style(style.FontSize(12), style.TextColor(colMuted), style.Padding(6, 4)).
					Role(ui.RoleButton).Disabled(m.busy).OnClick(s.action(func() {
					m.form, m.kind, m.pass, m.showPass, m.err, m.remove = &row, row.Product, "", false, "", 0
				}))
				remove := "移除"
				if m.remove == row.ID {
					remove = "确认移除"
				}
				ui.Text(remove).Style(style.FontSize(12), style.TextColor(colMuted), style.Padding(6, 4)).
					Role(ui.RoleButton).Disabled(m.busy).OnClick(s.action(func() {
					if m.remove == row.ID {
						s.removeMediaAccount(m, row.ID)
					} else {
						m.remove = row.ID
					}
				}))
			})
		})
	}
}

func (s *shell) mediaSheet(m *mediaState) {
	if m.form != nil {
		return // the form is a full page in its own Dynamic (shell.view)
	}
	s.sheetShell("管理媒体库", s.mediaBack, func() {
		noticeBanner(s.credentialNotice, 0, 0)
		s.mediaAccountRows(m)
		accentButton("＋ 添加账号").Disabled(m.busy).OnClick(s.action(func() {
			m.form, m.kind, m.address, m.port, m.useHTTPS, m.user, m.pass, m.showPass, m.err = &store.MediaServer{}, "", "", "", true, "", "", false, ""
			m.remove = 0
		}))
	})
}

// mediaFormPage is the add-server / re-login form as a full page
// (formPage), not a sheet: see formPage for why.
func (s *shell) mediaFormPage(m *mediaState) {
	form := m.form
	title := "添加服务器账号"
	if form.ID != 0 {
		title = "重新登录 " + mediaserver.Product(form.Product).DisplayName()
	}
	s.formPage(title, s.mediaBack, func() {
		if m.form != form {
			return
		}
		noticeBanner(s.credentialNotice, 0, 0)
		plex := m.kind == string(mediaserver.ProductPlex)
		if form.ID == 0 {
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				chip("Emby / Jellyfin", !plex).Role(ui.RoleButton).Label("Emby 或 Jellyfin").Checked(!plex).OnClick(s.formAction(func() {
					m.kind = ""
				}))
				chip("Plex", plex).Role(ui.RoleButton).Label("Plex").Checked(plex).OnClick(s.formAction(func() {
					m.kind = string(mediaserver.ProductPlex)
				}))
			})
			fieldLabel("服务器地址")
			fieldInput(&m.address, "example.com").Keyboard(ui.KeyboardURL).Label("服务器地址")
			ui.Row().Style(style.Gap(8), style.Align(style.Center)).Children(func() {
				chip("https", m.useHTTPS).Role(ui.RoleButton).Label("使用 https").Checked(m.useHTTPS).OnClick(s.formAction(func() {
					m.useHTTPS = true
				}))
				chip("http", !m.useHTTPS).Role(ui.RoleButton).Label("使用 http").Checked(!m.useHTTPS).OnClick(s.formAction(func() {
					m.useHTTPS = false
				}))
			})
			if plex {
				fieldLabel("端口（可选，Plex 默认 32400）")
				fieldInput(&m.port, "32400").Keyboard(ui.KeyboardNumber).Label("端口")
			} else {
				fieldLabel("端口（可选，Emby 默认 8096，https 常用 443）")
				fieldInput(&m.port, "8096").Keyboard(ui.KeyboardNumber).Label("端口")
				fieldLabel("用户名")
				fieldInput(&m.user, "服务器用户名").Autofill(ui.AutofillUsername).Autocorrect(false).Capitalize(ui.CapitalizeNone).Label("用户名")
			}
		} else {
			ui.Text(form.ServerName+" · "+form.Username).Style(style.FontSize(15), style.TextColor(colMuted))
		}
		if plex {
			fieldLabel("X-Plex-Token")
			ui.Text("在 Plex 网页版打开任意影片 → ⋯ → 获取信息 → 查看 XML，地址里的 X-Plex-Token 即是。Token 只存系统安全存储。").Style(style.FontSize(12), style.TextColor(colMuted))
		} else {
			fieldLabel("密码")
		}
		passHint := "服务器密码"
		if plex {
			passHint = "粘贴 X-Plex-Token"
		}
		password := s.passwordField(&m.pass, passHint, &m.showPass)
		password.Label("密码")
		label := "登录"
		if m.busy {
			label = "正在登录…"
		}
		login := s.formAction(func() {
			if !m.busy {
				s.saveMediaAccount(m)
			}
		})
		accentButton(label).Disabled(m.busy).OnClick(login)
		password.OnSubmit(login)
		if m.err != "" {
			ui.Text(m.err).Style(style.FontSize(13), style.TextColor(colAccentLt))
		}
	})
}

func (s *shell) runMedia(m *mediaState, fn func(context.Context) (func(), error)) {
	ctx := m.begin()
	go logging.Guard("runMedia", func() {
		apply, err := fn(ctx)
		s.updateAll(func() {
			if !s.activeMedia(m) || ctx.Err() != nil {
				return
			}
			m.stop()
			if err != nil {
				m.err = mediaErrorText(err)
			}
			if apply != nil {
				apply()
			}
		})
	})
}

func (s *shell) saveMediaAccount(m *mediaState) {
	syncInput(&m.address)
	syncInput(&m.port)
	row, address, user, password := *m.form, strings.TrimSpace(m.address), strings.TrimSpace(syncInput(&m.user)), cleanSecret(syncInput(&m.pass))
	plex := m.kind == string(mediaserver.ProductPlex)
	if plex && strings.TrimSpace(password) == "" {
		m.err = "请填写 X-Plex-Token"
		return
	}
	if row.ID == 0 && address == "" {
		m.err = "请填写服务器地址"
		return
	}
	if row.ID == 0 && !plex && user == "" {
		m.err = "请填写服务器地址和用户名"
		return
	}
	if row.ID == 0 {
		composed, err := composeMediaAddress(address, m.port, m.useHTTPS)
		if err != nil {
			m.err = err.Error()
			return
		}
		address = composed
	}
	m.pass = ""
	s.runMedia(m, func(ctx context.Context) (func(), error) {
		var saved store.MediaServer
		var err error
		if plex {
			saved, err = s.svc.SavePlexServer(ctx, address, password, row)
		} else {
			saved, err = s.svc.SaveMediaServer(ctx, address, user, password, row)
		}
		if err != nil {
			return nil, err
		}
		return func() {
			m.form = nil
			if library := &s.private; library.accountID == saved.ID {
				library.resetAccount()
			}
			s.loadMediaServers(m)
			s.loadContinueWatching()
			s.reloadHomeMedia()
		}, nil
	})
}

// composeMediaAddress builds the server URL from the form: the https/http
// choice sets the scheme (an explicit scheme typed in the address wins),
// and a filled port field is validated and applied, replacing any port
// already in the address.
func composeMediaAddress(address, port string, useHTTPS bool) (string, error) {
	address = strings.TrimSpace(address)
	port = strings.TrimSpace(port)
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("端口不对，请填 1–65535 之间的数字")
		}
		port = strconv.Itoa(n)
	}
	if !strings.Contains(address, "://") {
		scheme := "http"
		if useHTTPS {
			scheme = "https"
		}
		address = scheme + "://" + address
	}
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" {
		return "", errors.New("请填写正确的服务器地址")
	}
	if existing := u.Port(); existing != "" {
		n, err := strconv.Atoi(existing)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("地址里的端口不对，请填 1–65535 之间的数字")
		}
	}
	if port != "" {
		u.Host = net.JoinHostPort(u.Hostname(), port)
	}
	return u.String(), nil
}

func (s *shell) removeMediaAccount(m *mediaState, id int64) {
	s.runMedia(m, func(ctx context.Context) (func(), error) {
		if err := s.svc.RemoveMediaServer(ctx, id); err != nil {
			return func() { m.remove = 0 }, err
		}
		return func() {
			m.remove = 0
			s.loadMediaServers(m)
			s.loadContinueWatching()
			s.reloadHomeMedia()
		}, nil
	})
}

func (s *shell) openMediaAccount(m *mediaState, id int64) {
	m.resetAccount()
	m.accountID = id
	s.runMedia(m, func(context.Context) (func(), error) {
		session, err := s.svc.MediaSession(id)
		if err != nil {
			return nil, err
		}
		return func() {
			m.session = session
			s.openMediaPage(m, mediaserver.Item{Name: session.ServerName})
		}, nil
	})
}

func (s *shell) openMediaPage(m *mediaState, item mediaserver.Item) {
	p := &mediaPage{item: item}
	m.browse = append(m.browse, p)
	s.loadMediaPage(m, p, 0)
}

func (s *shell) loadMediaPage(m *mediaState, p *mediaPage, start int) {
	session, item := m.session, p.item
	s.runMedia(m, func(ctx context.Context) (func(), error) {
		var page mediaserver.Page
		var err error
		switch {
		case item.ID == "":
			page.Items, err = mediaserver.Libraries(ctx, session)
		case item.Type == "Series":
			page.Items, err = mediaserver.SeriesEpisodes(ctx, session, item.ID)
		default:
			sort := mediaserver.SortName
			if item.Type == "Season" {
				sort = mediaserver.SortIndex
			}
			page, err = mediaserver.Children(ctx, session, item.ID, sort, start, 48)
		}
		if err != nil {
			return nil, err
		}
		return func() {
			p.applyPage(start, page)
		}, nil
	})
}

func (p *mediaPage) showsEpisodesOnly() bool {
	return p.item.Type == "Series" || p.item.Type == "Season"
}

func (p *mediaPage) hasVisibleItems() bool {
	if p.showsEpisodesOnly() {
		for _, item := range p.items {
			if item.Playable {
				return true
			}
		}
		return false
	}
	return len(p.items) > 0
}

func (p *mediaPage) applyPage(start int, page mediaserver.Page) {
	episodesOnly := p.showsEpisodesOnly()
	existing := p.items
	if start == 0 {
		existing = nil
	}
	seen := make(map[string]struct{}, len(existing)+len(page.Items))
	for _, it := range existing {
		if it.ID != "" {
			seen[it.ID] = struct{}{}
		}
	}
	merged := existing
	visibleAdded := 0
	for _, it := range page.Items {
		if it.ID != "" {
			if _, dup := seen[it.ID]; dup {
				continue
			}
			seen[it.ID] = struct{}{}
		}
		merged = append(merged, it)
		if !episodesOnly || it.Playable {
			visibleAdded++
		}
	}
	p.items = merged
	if page.Next <= start {
		p.next = 0
	} else {
		p.next = page.Next
	}
	p.pauseAuto = p.next > 0 && visibleAdded == 0
}

func (s *shell) mediaBrowseView(m *mediaState, p *mediaPage) {
	pageScroll().TrackScroll(keepScroll(&p.scroll)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(0, 0, tabPageBottomPadding, 0), style.Gap(8)).Children(func() {
			switch {
			case p.item.ID == "":
				s.mediaLibraryTiles(m, p.items)
			case p.showsEpisodesOnly():
				s.mediaEpisodeList(m, p)
			default:
				s.mediaPosterGrid(m, p)
			}
			switch {
			case !m.busy && m.err == "" && p.next > 0 && p.pauseAuto:
				s.mediaManualNext(m, p)
			case p.hasVisibleItems():
				s.paginationFooter(m.busy, m.err, p.next > 0, func() {
					s.loadMediaPage(m, p, p.next)
				})
			case m.busy:
				ui.Text("正在加载…").Style(style.TextColor(colMuted), style.Padding(8, 16))
			case m.err != "":
				ui.Column().Style(style.Padding(8, 16), style.Gap(8)).Children(func() {
					ui.Text(m.err).Style(style.TextColor(colAccentLt))
					ui.Button("重试").OnClick(s.action(func() {
						s.loadMediaPage(m, p, p.next)
					}))
				})
			case p.next > 0:
				loadMoreSentinel(s.action(func() {
					s.loadMediaPage(m, p, p.next)
				}))
			default:
				ui.Text("这里还没有内容").Style(style.TextColor(colMuted), style.Padding(8, 16))
			}
		})
	})
}

func (s *shell) mediaManualNext(m *mediaState, p *mediaPage) {
	note := "这一页没有可显示的内容"
	if p.hasVisibleItems() {
		note = "这一页没有新的可显示内容"
	}
	ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(12, 16), style.Gap(8)).Children(func() {
		ui.Text(note).Style(style.FontSize(13), style.TextColor(colMuted))
		chip("继续加载", false).Style(style.Padding(6, 16)).Role(ui.RoleButton).OnClick(s.action(func() {
			s.loadMediaPage(m, p, p.next)
		}))
	})
}

func (s *shell) mediaLibraryTiles(m *mediaState, libraries []mediaserver.Item) {
	ui.Box().Style(style.Columns(style.Repeat(2, style.Fr(1))), style.Gap(10), style.Padding(6, 16), style.Width(style.Fill)).Children(func() {
		for _, library := range libraries {
			tile := ui.Column().Key(library.ID).Style(style.Width(style.Fill), style.MinWidth(0), style.Gap(6)).
				Role(ui.RoleButton).Label(library.Name)
			tile.Children(func() {
				if library.ImageURL != "" {
					mediaPoster(m.session, library.ImageURL).Style(style.Width(style.Fill), style.AspectRatio(16.0/9.0), style.Radius(12))
				} else {
					ui.Row().Style(style.Width(style.Fill), style.AspectRatio(16.0/9.0), style.Radius(12), style.Background(colFlat), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						iconBox(24, colMuted, iconStackedPosters)
					})
				}
				ui.Text(library.Name).Style(style.FontSize(14), style.FontWeight(style.Bold), style.SingleLine(true), style.MaxLines(1))
			})
			tile.OnClick(s.action(func() {
				s.openMediaPage(m, library)
			}))
		}
	})
}

func (s *shell) mediaPosterGrid(m *mediaState, p *mediaPage) {
	posterGrid().Children(func() {
		for i, item := range p.items {
			cell := ui.Column().Key(i).Style(style.MinWidth(0), style.Gap(4)).Role(ui.RoleButton).Label(item.Name)
			cell.Children(func() {
				mediaPoster(m.session, item.ImageURL).Style(style.Width(style.Fill), style.AspectRatio(3.0/4.2), style.Radius(9))
				ui.Text(item.Name).Style(style.FontSize(12), style.SingleLine(true), style.MaxLines(1))
			})
			cell.OnClick(s.action(func() {
				if !m.busy || len(p.items) > 0 {
					if isDetailItem(item) {
						m.stop()
						s.openMediaDetail(m.session, item)
					} else {
						s.openMediaPage(m, item)
					}
				}
			}))
		}
	})
}

func (s *shell) mediaEpisodeList(m *mediaState, p *mediaPage) {
	ui.Column().Style(style.Padding(6, 16), style.Gap(6)).Children(func() {
		episodes := mediaEpisodes(p.items)
		seriesID := p.item.ID
		if p.item.Type == "Season" {
			seriesID = p.item.SeriesID
			if seriesID == "" && len(p.items) > 0 {
				seriesID = p.items[0].SeriesID
			}
		}
		for i, ep := range episodes {
			ui.Button(ep.Name).Key(ep.ID).Disabled(m.busy).OnClick(s.action(func() {
				title := p.item.Name
				if p.item.Type == "Season" && len(p.items) > 0 && p.items[0].SeriesName != "" {
					title = p.items[0].SeriesName
				}
				s.openMediaPlayer(m.session, seriesID, title, episodes, i)
			}))
		}
	})
}

func mediaEpisodes(items []mediaserver.Item) []catalog.Episode {
	var episodes []catalog.Episode
	for _, item := range items {
		if !item.Playable {
			continue
		}
		name := item.Name
		if item.Type == "Episode" && item.IndexNumber > 0 {
			name = fmt.Sprintf("第%d季 第%d集 · %s", item.ParentIndexNumber, item.IndexNumber, name)
		}
		episodes = append(episodes, catalog.Episode{ID: item.ID, Name: name})
	}
	return episodes
}

func mediaPoster(session mediaserver.Session, rawURL string) *ui.ImageElement {
	return mediaArtwork(session, rawURL, 360)
}

// mediaArtwork is mediaPoster at a caller-chosen decode size, for the
// detail page's backdrop and larger poster.
func mediaArtwork(session mediaserver.Session, rawURL string, maxSide int) *ui.ImageElement {
	// A fresh login gets its own cache entries, including on servers
	// that reuse image URLs across accounts.
	key := fmt.Sprintf("media:%x:%d:%s", sha256.Sum256([]byte(session.Product.StorageServerID(session.ServerID)+"\x00"+session.UserID+"\x00"+session.AccessToken)), maxSide, rawURL)
	return posterImageWith(rawURL, key, maxSide, func() (ui.ImageSource, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		data, err := mediaserver.Artwork(ctx, session, rawURL, posterBodyLimit)
		if err != nil {
			return nil, err
		}
		return decodePoster(data, maxSide)
	})
}
