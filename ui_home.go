// The home page （主页）: brand on top and the continue-watching
// strip for media-library (Emby/Jellyfin) playback.
package main

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

type homeLibrary struct {
	library mediaserver.Item
	latest  []mediaserver.Item
}

type homeState struct {
	started bool

	cw       []cwCard
	cwLoaded bool
	cwRead   uint64

	// Media-library content for the signed-in server.
	mediaAccount int64
	mediaSession mediaserver.Session
	mediaLibs    []homeLibrary
	mediaLoaded  bool
	mediaBusy    bool
	mediaErr     string
	mediaRead    uint64
	mediaServer  string
	// heroItems is the carousel source: most-played movies/series
	// (mediaserver.Popular). Empty when the query failed or the
	// server has none — homeHeroItems then falls back to the
	// libraries' latest movies/series.
	heroItems []mediaserver.Item

	// Server search, across every signed-in server.
	searchOpen    bool
	searchQuery   string
	searchResults []homeSearchHit
	searchBusy    bool
	searchErr     string // every server failed (or none is signed in)
	searchNotice  string // some servers failed; results are partial
	searchDone    bool
	searchRead    uint64

	resumeRequest uint64
	resumeNotice  string

	heroIndex     int
	heroTouchX    float32
	heroTouchY    float32
	heroSwiped    bool
	heroAutoStart bool
}

// loadHome kicks the first continue-watching load.
func (s *shell) loadHome() {
	s.home.started = true
	s.loadContinueWatching()
	if s.home.heroAutoStart {
		return
	}
	s.home.heroAutoStart = true
	go logging.Guard("homeHeroAuto", func() {
		ticker := time.NewTicker(6 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			// updateIf, not update: a tick that rotates nothing
			// must not rebuild the page — the rebuild dropped
			// input focus and dismissed the keyboard every
			// 6 seconds wherever the user was typing (add-server
			// form, search). Any overlay or form also pauses it.
			s.updateIf(func() bool {
				if s.tab != tabHome || s.player != nil || s.detail != nil || s.favorites != nil ||
					s.media != nil || s.files != nil || s.scan != nil || s.homeSearchActive() {
					return false
				}
				items := homeHeroItems(s.home.heroItems, s.home.mediaLibs)
				if len(items) <= 1 {
					return false
				}
				s.home.heroIndex = (s.home.heroIndex + 1) % len(items)
				return true
			})
		}
	})
}

// currentHomeServer is the signed-in server the home page shows: the
// one selected in the 媒体库 tab, or the first signed-in server before
// any selection. Library rows and continue-watching both follow it.
func (s *shell) currentHomeServer() (store.MediaServer, bool) {
	if len(s.private.servers) == 0 {
		return store.MediaServer{}, false
	}
	for _, row := range s.private.servers {
		if row.ID == s.private.accountID {
			return row, true
		}
	}
	return s.private.servers[0], true
}

// loadContinueWatching (re)loads the resume strip for the current
// server only — switching servers swaps the strip, it never mixes
// history across servers. Old film-source records stay in the
// database but have no entry point any more.
func (s *shell) loadContinueWatching() {
	s.home.cwRead++
	read := s.home.cwRead
	account, ok := s.currentHomeServer()
	if !ok {
		// No server signed in (or the list is still loading; the load
		// completion reloads this). Clear any previous server's strip.
		s.home.cw = nil
		if s.serversLoaded {
			s.home.cwLoaded = true
		}
		return
	}
	siteKey := mediaserver.Product(account.Product).StorageServerID(account.ServerID)
	mediaUser := account.UserID
	go logging.Guard("loadContinueWatching", func() {
		items, err := s.svc.ContinueWatchingForAccount(0, siteKey, mediaUser)
		var media []store.History
		for _, item := range items {
			if item.Kind == store.HistoryKindMedia {
				media = append(media, item)
			}
		}
		cards := cwCards(media)
		s.update(func() {
			if s.home.cwRead != read {
				return
			}
			s.home.cwLoaded = true
			if err == nil {
				s.home.cw = cards
			}
		})
	})
}

// ensureHomeMedia loads the signed-in server's libraries and their
// latest items for the home page, once per account. The home page used
// to show only continue-watching, so a signed-in user with no history
// saw the "add a server" guide even though the library tab worked.
func (s *shell) ensureHomeMedia() {
	account, ok := s.currentHomeServer()
	if s.svc == nil || !ok {
		return
	}
	if s.home.mediaBusy || (s.home.mediaLoaded && s.home.mediaAccount == account.ID) {
		return
	}
	s.home.mediaBusy = true
	s.home.mediaErr = ""
	s.home.mediaRead++
	read := s.home.mediaRead
	id := account.ID
	go logging.Guard("ensureHomeMedia", func() {
		session, err := s.svc.MediaSession(id)
		var libs []homeLibrary
		var hero []mediaserver.Item
		if err == nil {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			var libraries []mediaserver.Item
			libraries, err = mediaserver.Libraries(ctx, session)
			if err == nil {
				for _, library := range libraries {
					if len(libs) >= 10 {
						break
					}
					latest, latestErr := mediaserver.Latest(ctx, session, library.ID, 12)
					if latestErr != nil {
						latest = nil
					}
					libs = append(libs, homeLibrary{library: library, latest: latest})
				}
				// Hot carousel: most-played movies/series. A failure
				// here must not sink the home page — the hero falls
				// back to latest movies/series.
				hero, _ = mediaserver.Popular(ctx, session, 24)
			}
		}
		s.update(func() {
			if s.home.mediaRead != read {
				return
			}
			s.home.mediaBusy = false
			s.home.mediaLoaded = true
			s.home.mediaAccount = id
			if err != nil {
				s.home.mediaErr = mediaErrorText(err)
				return
			}
			s.home.mediaSession = session
			s.home.mediaLibs = libs
			s.home.heroItems = hero
			s.home.mediaServer = session.ServerName
		})
	})
}

// reloadHomeMedia forces a refresh after accounts change, including
// the continue-watching strip, which follows the current server.
func (s *shell) reloadHomeMedia() {
	s.loadContinueWatching()
	s.home.mediaLoaded = false
	s.home.mediaLibs = nil
	s.home.heroItems = nil
	s.home.mediaSession = mediaserver.Session{}
	s.home.heroIndex = 0
	s.home.searchDone = false
	s.home.searchResults = nil
	s.home.searchErr, s.home.searchNotice = "", ""
	s.ensureHomeMedia()
}

// homeSearchHit is one search result plus the server it came from, so
// the grid can label it and its detail page opens on that server.
type homeSearchHit struct {
	item       mediaserver.Item
	session    mediaserver.Session
	serverName string
}

// searchAllServers searches every signed-in server concurrently.
func searchAllServers(ctx context.Context, servers []store.MediaServer, term string,
	resolve func(id int64) (mediaserver.Session, error),
	search func(ctx context.Context, session mediaserver.Session, term string) ([]mediaserver.Item, error),
) (hits []homeSearchHit, failures []string) {
	return collectAllServers(ctx, servers, "搜索", resolve,
		func(ctx context.Context, session mediaserver.Session) ([]mediaserver.Item, error) {
			return search(ctx, session, term)
		})
}

// collectAllServers fetches items from every signed-in server
// concurrently (search, favorites). One server failing never sinks
// the rest: its failure is reported in failures while the other
// servers' hits still come back, grouped in the servers' listed order.
func collectAllServers(ctx context.Context, servers []store.MediaServer, verb string,
	resolve func(id int64) (mediaserver.Session, error),
	fetch func(ctx context.Context, session mediaserver.Session) ([]mediaserver.Item, error),
) (hits []homeSearchHit, failures []string) {
	type outcome struct {
		hits    []homeSearchHit
		failure string
	}
	outcomes := make([]outcome, len(servers))
	done := make(chan int, len(servers))
	for i, row := range servers {
		go logging.Guard("collectAllServers", func() {
			defer func() { done <- i }()
			session, err := resolve(row.ID)
			var items []mediaserver.Item
			if err == nil {
				ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
				defer cancel()
				items, err = fetch(ctx, session)
			}
			if err != nil {
				name := row.ServerName
				if name == "" {
					name = "一台服务器"
				}
				outcomes[i].failure = "「" + name + "」" + verb + "失败：" + mediaErrorText(err)
				return
			}
			for _, item := range items {
				outcomes[i].hits = append(outcomes[i].hits, homeSearchHit{
					item: item, session: session, serverName: session.ServerName,
				})
			}
		})
	}
	for range servers {
		<-done
	}
	for _, outcome := range outcomes {
		hits = append(hits, outcome.hits...)
		if outcome.failure != "" {
			failures = append(failures, outcome.failure)
		}
	}
	return hits, failures
}

func (s *shell) homeSearch() {
	term := strings.TrimSpace(s.home.searchQuery)
	if term == "" || s.home.searchBusy {
		return
	}
	if len(s.private.servers) == 0 {
		s.home.searchErr = "还没添加服务器，先在底栏「资源库」添加 Emby / Jellyfin / Plex 服务器。"
		s.home.searchDone = true
		return
	}
	s.home.searchBusy = true
	s.home.searchErr, s.home.searchNotice = "", ""
	s.home.searchRead++
	read := s.home.searchRead
	servers := append([]store.MediaServer(nil), s.private.servers...)
	go logging.Guard("homeSearch", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		hits, failures := searchAllServers(ctx, servers, term,
			func(id int64) (mediaserver.Session, error) { return s.svc.MediaSession(id) },
			func(ctx context.Context, session mediaserver.Session, term string) ([]mediaserver.Item, error) {
				return mediaserver.Search(ctx, session, term, 60)
			})
		s.update(func() {
			if s.home.searchRead != read {
				return
			}
			s.home.searchBusy = false
			s.home.searchDone = true
			s.home.searchResults = hits
			switch {
			case len(failures) == len(servers):
				s.home.searchErr = strings.Join(failures, "\n")
			case len(failures) > 0:
				s.home.searchNotice = strings.Join(failures, "\n")
			}
		})
	})
}

// openHomeItem opens a poster's detail page, or a library/folder in
// the media-library tab using the existing browse chain.
func (s *shell) openHomeItem(item mediaserver.Item) {
	session := s.home.mediaSession
	if isDetailItem(item) {
		s.openMediaDetail(session, item)
		return
	}
	m := &s.private
	m.resetAccount()
	m.accountID = s.home.mediaAccount
	m.session = session
	m.browse = []*mediaPage{{item: mediaserver.Item{Name: session.ServerName}}}
	s.tab = tabPrivate
	s.openMediaPage(m, item)
}

// homeSearchActive reports whether the home page is in search mode
// (typing, searching, or showing results), so back exits search first.
func (s *shell) homeSearchActive() bool {
	return s.home.searchOpen || s.home.searchBusy || s.home.searchDone
}

// exitHomeSearch leaves search mode and returns to the home content.
func (s *shell) exitHomeSearch() {
	s.home.searchOpen = false
	s.home.searchBusy = false
	s.home.heroIndex = 0
	s.home.searchDone = false
	s.home.searchResults = nil
	s.home.searchErr, s.home.searchNotice = "", ""
	s.home.searchQuery = ""
	s.home.searchRead++ // drop any in-flight search result
}

func (s *shell) homeView() {
	s.ensureHomeMedia()
	insets := s.insets
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		if s.homeSearchActive() {
			s.homeHeader(insets)
			s.showResumeNotice()
			pageScroll().TrackScroll(keepScroll(&s.homeScroll)).Children(func() {
				ui.Column().Style(style.Width(style.Fill),
					style.Padding(0, insets.Right, tabPageBottomPadding, insets.Left)).Children(func() {
					s.homeSections()
				})
			})
			return
		}
		pageScroll().TrackScroll(keepScroll(&s.homeScroll)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, 0, tabPageBottomPadding, 0)).Children(func() {
				s.homeHero(insets)
				s.showResumeNotice()
				ui.Column().Style(style.Width(style.Fill),
					style.Padding(0, insets.Right, 0, insets.Left)).Children(func() {
					s.homeSections()
				})
			})
		})
	})
}

func (s *shell) showResumeNotice() {
	if s.home.resumeNotice == "" {
		return
	}
	ui.Text(s.home.resumeNotice).Style(style.FontSize(13), style.TextColor(colAccentLt), style.Background(colAccentSft), style.Radius(8), style.Padding(8, 12), style.Margin(8, 16, 0, 16))
}

// homeHeader: logo + NanPlayer wordmark on the left and the search capsule on the
// right. The capsule is the search input itself — tapping it types
// right there, no second search box pops up. In search mode the logo
// gives way to a back button and a 搜索 button appears; back (button
// or the Android system back key) exits search to the home content.
func (s *shell) homeHeader(insets ui.Insets) {
	active := s.homeSearchActive()
	ui.Row().Style(style.Width(style.Fill), style.Padding(insets.Top+10, 16+insets.Right, 6, 16+insets.Left), style.Gap(10), style.Align(style.Center), style.NoShrink(true)).Children(func() {
		if active {
			backControl("返回").OnClick(s.action(s.exitHomeSearch))
		} else {
			ui.Row().Style(style.Gap(7), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				if src := logoImage(); src != nil {
					ui.Image(func() ui.ImageSource { return src }).Style(style.Width(26), style.Height(26), style.Radius(6), style.NoShrink(true))
				}
				ui.Text("NanPlayer").Style(style.FontSize(17), style.FontWeight(style.Bold), style.LetterSpacing(0.2), style.TextColor(colText), style.NoShrink(true))
			})
		}
		submit := s.action(func() {
			s.home.searchOpen = true
			s.homeSearch()
		})
		box := ui.Row().Key("home-search").Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(38), style.Align(style.Center), style.Gap(8), style.Radius(999), style.Padding(0, 13))
		liquidGlassChrome(box).Children(func() {
			iconBox(20, colMuted, iconSearch)
			input := textInput(&s.home.searchQuery).Placeholder("搜索影片…").
				Keyboard(ui.KeyboardSearch).ReturnKey(ui.ReturnSearch)
			input.OnSubmit(submit)
			input.Label("搜索影片")
			// Transparent background/padding so the input blends into
			// the capsule instead of showing its own dark rectangle.
			input.Style(style.FontSize(13.5), style.TextColor(colText), style.Background(style.RGBA(0, 0, 0, 0)), style.BorderWidth(0), style.Radius(0), style.Padding(0, 0), style.Grow(1), style.Basis(0), style.MinWidth(0))
			// No AutoFocus: entering search mode (bottom tab, detail
			// jump) must not raise the keyboard by itself; only
			// tapping the capsule does. Tapping the already-focused
			// input re-raises a dismissed keyboard via the
			// mygo-touch-menu patch's ShowKeyboard count.
			box.OnClick(func() { input.Focus() })
			input.OnFocus(func(focused bool) {
				if focused && !s.home.searchOpen {
					s.action(func() { s.home.searchOpen = true })()
				}
			})
		})
		if active {
			label := "搜索"
			if s.home.searchBusy {
				label = "搜索中…"
			}
			chip(label, true).Style(style.MinHeight(38), style.Padding(8, 16)).Role(ui.RoleButton).Label("搜索").Disabled(s.home.searchBusy).OnClick(submit)
		}
	})
}

func (s *shell) homeSections() {
	if s.home.searchDone || s.home.searchBusy {
		sectionTitle("搜索结果")
		if s.home.searchNotice != "" {
			ui.Text(s.home.searchNotice).Style(style.FontSize(13), style.TextColor(colAccentLt), style.Padding(8, 16, 0, 16))
		}
		switch {
		case s.home.searchBusy:
			ui.Text("正在搜索…").Style(style.FontSize(14), style.TextColor(colMuted), style.Padding(12, 16))
		case s.home.searchErr != "":
			ui.Text(s.home.searchErr).Style(style.FontSize(14), style.TextColor(colAccentLt), style.Padding(12, 16))
		case len(s.home.searchResults) == 0:
			ui.Text("没搜到，换个关键词试试。").Style(style.FontSize(14), style.TextColor(colMuted), style.Padding(12, 16))
		default:
			s.serverHitGrid(s.home.searchResults)
		}
		return
	}
	s.homeContinueSection()
	if len(s.private.servers) > 0 {
		switch {
		case s.home.mediaBusy && len(s.home.mediaLibs) == 0:
			skelPosterGrid()
		case s.home.mediaErr != "":
			ui.Column().Style(style.Width(style.Fill), style.Padding(12, 16), style.Gap(8)).Children(func() {
				ui.Text(s.home.mediaErr).Style(style.FontSize(14), style.TextColor(colAccentLt))
				ui.Button("重试").OnClick(s.action(s.reloadHomeMedia))
			})
		default:
			for _, lib := range s.home.mediaLibs {
				s.homeLibrarySection(lib)
			}
		}
		return
	}
	if s.home.cwLoaded && !showContinueSection(s.home.cw) {
		sectionTitle("资源库")
		ui.Text("在底栏「资源库」添加 Emby / Jellyfin / Plex 服务器，或在「直播」里看频道。").Style(style.FontSize(14), style.TextColor(colMuted), style.Padding(12, 16))
		accentButton("＋ 添加服务器").Style(style.Margin(4, 16)).OnClick(s.action(func() {
			s.openMediaAdd()
		}))
	}
}

func (s *shell) homeLibrarySection(lib homeLibrary) {
	ui.Row().Style(style.Width(style.Fill), style.Padding(16, 16, 4, 16), style.Align(style.Center)).Children(func() {
		ui.Text(lib.library.Name).Style(style.FontSize(16), style.FontWeight(style.Bold), style.TextColor(colText), style.Grow(1), style.Basis(0), style.SingleLine(true), style.MaxLines(1))
		ui.Text("全部 ›").Style(style.FontSize(13), style.TextColor(colMuted), style.Padding(4, 4)).Role(ui.RoleButton).Label("打开" + lib.library.Name).OnClick(s.action(func() {
			s.openHomeItem(lib.library)
		}))
	})
	if len(lib.latest) == 0 {
		ui.Text("这个库还没有内容").Style(style.FontSize(13), style.TextColor(colMuted), style.Padding(8, 16))
		return
	}
	s.homePosterGrid(lib.latest)
}

func (s *shell) homePosterGrid(items []mediaserver.Item) {
	posterGrid().Children(func() {
		for i, item := range items {
			s.posterCell(i, s.home.mediaSession, item, "", func() {
				s.openHomeItem(item)
			})
		}
	})
}

// serverHitGrid labels every hit with its source server and opens
// the detail page on that server. Search results and favorites share it.
func (s *shell) serverHitGrid(hits []homeSearchHit) {
	posterGrid().Children(func() {
		for i, hit := range hits {
			s.posterCell(i, hit.session, hit.item, hit.serverName, func() {
				s.openMediaDetail(hit.session, hit.item)
			})
		}
	})
}

func (s *shell) posterCell(key int, session mediaserver.Session, item mediaserver.Item, source string, onClick func()) {
	cell := ui.Column().Key(key).Style(style.MinWidth(0), style.Gap(4)).Role(ui.RoleButton).Label(item.Name)
	cell.Children(func() {
		mediaPoster(session, item.ImageURL).Style(style.Width(style.Fill), style.AspectRatio(3.0/4.2), style.Radius(9))
		ui.Text(item.Name).Style(style.FontSize(12), style.SingleLine(true), style.MaxLines(1))
		meta := item.Year
		if source != "" {
			if meta != "" {
				meta += " · "
			}
			meta += source
		}
		if meta != "" {
			ui.Text(meta).Style(style.FontSize(11), style.TextColor(colMuted), style.SingleLine(true), style.MaxLines(1))
		}
	})
	cell.OnClick(s.action(onClick))
}

const posterGridGutter, posterGridGap = 16, 10

func posterGridColumns() int {
	c := ui.Current()
	const maxPosterWidth = 125
	width := c.Size().Peek().Width
	insets := c.SafeArea().Peek()
	right, left := insets.Right, insets.Left
	available := width - left - right - 2*posterGridGutter
	return max(4, int(math.Ceil(float64(available+posterGridGap)/(maxPosterWidth+posterGridGap))))
}

func posterGrid() ui.Element {
	return ui.Box().Style(style.Columns(style.Repeat(posterGridColumns(), style.Fr(1))), style.Gap(posterGridGap), style.Padding(10, posterGridGutter), style.Width(style.Fill))
}

func sectionTitle(title string) {
	ui.Text(title).Style(style.FontSize(16), style.FontWeight(style.Bold), style.TextColor(colText), style.Padding(16, 16, 4, 16))
}

func (s *shell) resumeArtwork(card cwCard) *ui.ImageElement {
	// A saved exit frame is the still. Covers and server artwork fill cards that have none.
	if card.Frame != nil {
		return posterImageFit("", "", 450, ui.Contain, card.Frame, nil)
	}
	if card.Kind == store.HistoryKindMedia && s.svc != nil {
		key := fmt.Sprintf("resume:%s:%s:%s", card.SiteKey, card.MediaUser, card.VideoID)
		return posterImageFit(key, key, 450, ui.Contain, nil, func() (ui.ImageSource, error) {
			if session, err := s.svc.MediaSessionForHistory(card.SiteKey, card.MediaUser); err == nil {
				ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
				defer cancel()
				targets := [][2]string{{card.VideoID, "Thumb"}, {card.VideoID, "Backdrop/0"}}
				if card.EntryKey != "" && card.EntryKey != card.VideoID {
					targets = append(targets, [2]string{card.EntryKey, "Thumb"}, [2]string{card.EntryKey, "Backdrop/0"})
				}
				targets = append(targets, [2]string{card.VideoID, "Primary"})
				for _, target := range targets {
					rawURL := strings.TrimRight(session.BaseURL, "/") + "/Items/" + url.PathEscape(target[0]) + "/Images/" + target[1] + "?maxWidth=450&quality=80"
					data, err := mediaserver.Artwork(ctx, session, rawURL, posterBodyLimit)
					if err == nil {
						if image, err := decodePoster(data, 450); err == nil {
							return image, nil
						}
					}
				}
			}
			return nil, nil
		})
	}
	return posterImageFit(card.Pic, card.Pic, 450, ui.Contain, nil, nil)
}

// resumeCard reopens a continue-watching title straight into the
// player at its saved episode and position.
func (s *shell) resumeCard(card cwCard) {
	s.setPlaybackInactive(false)
	s.home.resumeRequest++
	request := s.home.resumeRequest
	s.home.resumeNotice = ""
	if card.Kind != store.HistoryKindMedia {
		s.home.resumeNotice = "这条记录已不可用"
		return
	}
	s.resumeMediaCard(card, request)
}

func (s *shell) canOpenResume(request uint64) bool {
	return s.home.resumeRequest == request && (s.tab == tabHome || s.tab == tabRecord) && s.player == nil
}

func (s *shell) resumeMediaCard(card cwCard, request uint64) {
	if card.VideoID == "" || card.SiteKey == "" || card.MediaUser == "" {
		s.home.resumeNotice = "这条记录缺少原服务器或剧集信息"
		return
	}
	go logging.Guard("resumeMediaCard", func() {
		session, err := s.svc.MediaSessionForHistory(card.SiteKey, card.MediaUser)
		index := 0
		episodeName := card.EpisodeName
		if episodeName == "" {
			episodeName = card.Title
		}
		episodes := []catalog.Episode{{ID: card.VideoID, Name: episodeName}}
		if err == nil && card.EntryKey != "" {
			// The saved item can still play on its own if the series list has changed.
			if items, seriesErr := mediaserver.SeriesEpisodes(context.Background(), session, card.EntryKey); seriesErr == nil {
				list := mediaEpisodes(items)
				for i, item := range list {
					if item.ID == card.VideoID {
						episodes, index = list, i
						break
					}
				}
			}
		}
		s.update(func() {
			if !s.canOpenResume(request) {
				return
			}
			if err != nil {
				s.home.resumeNotice = mediaErrorText(err)
				return
			}
			s.openMediaPlayer(session, card.EntryKey, card.Title, episodes, index)
		})
	})
}

// progressBar is the thin accent-on-track bar under a card.
func progressBar(frac float64) {
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	ui.Row().Style(style.Width(style.Fill), style.Height(3), style.Radius(2), style.Background(style.RGBA(255, 255, 255, 0.12)), style.Overflow(style.Clip)).Children(func() {
		if frac > 0 {
			ui.Box().Style(style.Grow(float32(frac)), style.Basis(0), style.Height(3), style.Background(colAccent))
		}
		if frac < 1 {
			ui.Box().Style(style.Grow(float32(1-frac)), style.Basis(0), style.Height(3))
		}
	})
}
