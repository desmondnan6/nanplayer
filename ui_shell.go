// Page data and scroll positions live in the shell across navigation.
// The bottom bar is the prototype's floating glass capsule.
package main

import (
	"context"
	"runtime"
	"sync/atomic"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/playback"
)

const (
	tabHome = iota
	tabPrivate
	tabLive
	tabRecord
	tabSettings
	// tabSearch is an action, not a page: it opens home search.
	tabSearch
)

// Bottom padding lets the last item scroll clear of the floating tab bar.
const tabPageBottomPadding = 96

type shell struct {
	win *mygo.Window
	// uiCtx is the mounted view's context, captured in view(). Async
	// completions post through it when there is no window (tests):
	// running them on their own goroutine instead raced the frame
	// being built and corrupted mygo's context stack (pop panic in
	// the media-library pagination test). Atomic because view()
	// stores it on the UI thread while completions load it off-thread.
	uiCtx    atomic.Pointer[ui.Context]
	svc      *app.Service
	playback *playback.Service
	tab      int
	changed  *ui.Signal[struct{}]
	// formChanged drives the full-screen form page (add-server /
	// file-server) in its own Dynamic, apart from the page Dynamic.
	// A page rebuild recreates the form's native inputs and drops
	// focus, dismissing the keyboard mid-typing (proven by
	// TestFormTypingSurvivesPageRefresh); background refreshes —
	// hero rotation, counts, update check — must never rebuild the
	// form. Only form-internal actions and open/close transitions
	// notify formChanged.
	formChanged                           *ui.Signal[struct{}]
	formWasOpen                           bool
	homeScroll, settingsScroll, panScroll *ui.ScrollState

	home          homeState
	record        recordState
	live          liveState
	settings      settingsState
	private       mediaState
	serversRead   bool
	serversLoaded bool // the signed-in server list has loaded at least once

	credentialNotice string

	// Overlay pages over the tabs: the player.
	player    *playerState
	detail    *mediaDetailState
	favorites *favoritesState
	scan      *scanState
	media     *mediaState
	files     *fileState
	panBrowse *panBrowseState

	// insets is the safe area without Bottom, refreshed each page
	// build. Builders must use it instead of SafeArea().Get(): Get
	// subscribes the page to inset changes, so the keyboard opening
	// rebuilt the whole page, recreating overlay sheets (stacked,
	// misaligned panels) and dropping the focused input (typing
	// went nowhere in the search box and the add-server form).
	insets ui.Insets

	playbackInactive bool
	pip              pictureInPicture
}

func newShell(a *app.App) *shell {
	sh := &shell{svc: a.Service, playback: a.Playback}
	sh.pip.separateLayer = runtime.GOOS == "ios"
	if a.TemporaryCredentials() {
		sh.credentialNotice = "系统安全存储暂时不可用。本次登录仅在应用运行期间有效，重启后需重新登录。"
	}
	a.Playback.SetSniffer(sh.sniffPage)
	return sh
}

// The model is shared with service callbacks. Notify the mounted page after
// a UI action or a posted result. Inputs, posters and playback progress have
// their own bindings so they don't remount the page on each change.
func (s *shell) formOpen() bool {
	return (s.media != nil && s.media.form != nil) ||
		(s.files != nil && s.files.form != nil)
}

func (s *shell) refresh() {
	// A startup update popup that waited out the player/detail/
	// form shows as soon as an action lands back on a tab page.
	s.maybeShowUpdatePopup()
	if s.changed != nil {
		s.changed.Notify()
	}
	// Open/close transitions cross between the page and the form
	// page; steady-state page refreshes leave the form untouched.
	if open := s.formOpen(); open != s.formWasOpen {
		s.formWasOpen = open
		s.refreshForm()
	}
}

func (s *shell) refreshForm() {
	if s.formChanged != nil {
		s.formChanged.Notify()
	}
}

// refreshAll rebuilds page and form: for async completions that
// change form state while it stays open (login/save result, error).
func (s *shell) refreshAll() {
	s.refresh()
	s.refreshForm()
}

// formAction is action() for controls inside the form page: it
// rebuilds only the form, so the page behind stays put.
func (s *shell) formAction(fn func()) func() {
	return func() {
		fn()
		if s.formOpen() != s.formWasOpen {
			s.refreshAll()
			return
		}
		s.refreshForm()
	}
}

func (s *shell) action(fn func()) func() {
	return func() {
		fn()
		s.refresh()
	}
}

// dispatch runs fn on the UI thread: through the window in the app,
// through the mounted view's context when there is no window (tests,
// where Context.Post queues it for the next frame), and inline only
// before any view has mounted.
func (s *shell) dispatch(fn func()) {
	if s.win != nil {
		s.win.Update(fn)
		return
	}
	if c := s.uiCtx.Load(); c != nil {
		c.Post(fn)
		return
	}
	fn()
}

func (s *shell) update(fn func()) {
	if s.win == nil && s.uiCtx.Load() == nil {
		fn()
		return
	}
	s.dispatch(s.action(fn))
}

// updateIf runs fn on the UI thread and rebuilds only when fn
// reports a visible change. Periodic work (hero rotation) used
// update() unconditionally, rebuilding the whole page every tick
// even when it changed nothing — dropping input focus and
// dismissing the keyboard wherever the user was typing.
func (s *shell) updateIf(fn func() bool) {
	run := func() {
		if fn() {
			s.refresh()
		}
	}
	s.dispatch(run)
}

// updateAll is update() plus a form rebuild, for async form
// completions (see refreshAll).
func (s *shell) updateAll(fn func()) {
	run := func() {
		fn()
		s.refreshAll()
	}
	s.dispatch(run)
}

func keepScroll(state **ui.ScrollState) *ui.ScrollState {
	if *state == nil {
		*state = ui.NewScrollState()
	}
	return *state
}

func (s *shell) view() {
	c := ui.Current()
	s.uiCtx.Store(c)
	if !s.serversRead && s.svc != nil {
		s.serversRead = true
		s.loadMediaServers(&s.private)
		// Update check at startup; a new version pops the
		// 发现新版本 sheet on every launch (and shows on the
		// 设置 → 检查更新 row). If the user is already in the
		// player/detail/a form it waits for a tab page instead
		// of interrupting playback or typing.
		s.startUpdateCheck(updateCheckStartup)
	}
	theme := appTheme()
	ui.Effect(func() { c.SetTheme(theme.WithPreferences(c.Preferences())) })
	s.changed = ui.NewSignal(struct{}{})
	s.formChanged = ui.NewSignal(struct{}{})
	// Grids and episode rows measure the usable width when built. A keyboard
	// changes the bottom inset only, so it needn't rebuild those rows.
	// Bottom excluded: the keyboard changes it alone and must not
	// rebuild the page (see shell.insets).
	edgeInsets := ui.NewMemo(func() ui.Insets {
		in := c.SafeArea().Get()
		return ui.Insets{Top: in.Top, Left: in.Left, Right: in.Right}
	})
	ui.Overlay(func() {
		ui.Dynamic(func() {
			s.changed.Get()
			c.Size().Get()
			s.insets = edgeInsets.Get()
			c.Preferences()
			if s.player != nil {
				c.WindowHidden().Get()
				if s.player.fullscreen {
					c.SafeArea().Get()
				}
			}
			if s.canGoBack() {
				ui.Shortcut(0, ui.KeyBack, s.action(s.goBack))
				ui.Shortcut(0, ui.KeyEscape, s.action(s.goBack))
			}
			s.page()
		})
		// The form page sits above the tabs in its own Dynamic so
		// page refreshes cannot rebuild its inputs (see
		// formChanged). It is a full page, not a sheet: no mask to
		// misclick, no panel height animating with the keyboard.
		ui.Dynamic(func() {
			s.formChanged.Get()
			if s.media != nil && s.media.form != nil {
				s.mediaFormPage(s.media)
			} else if s.files != nil && s.files.form != nil {
				s.fileFormPage()
			}
		})
	})
}

// The window root is padded by the safe area. Paint the backdrop edge to
// edge in an overlay and inset the interactive parts.
func (s *shell) page() {
	c := ui.Current()
	page := ui.Column().Key("shell").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Bottom(0), style.TextColor(colText))
	// The keyboard changes only the padding, keeping the focused input mounted.
	page.Style(style.Padding(func() style.Edges {
		in := c.SafeArea().Get()
		if s.player == nil && s.detail != nil {
			// The detail backdrop bleeds edge to edge; the page
			// insets its own controls.
			return style.Pad(0)
		}
		if s.player == nil && s.detail == nil && s.favorites == nil && s.scan == nil &&
			s.media == nil && s.files == nil && s.tab == tabHome {
			// The home hero bleeds edge to edge; the page insets
			// its own controls and sections.
			return style.Pad(0)
		}
		if s.player != nil {
			if s.pip.active && !s.pip.separateLayer {
				return style.Pad(0)
			}
			if s.player.fullscreen {
				return style.Pad(in.Top, 0, 0, 0)
			}
			return style.Pad(in.Top, 0, in.Bottom, 0)
		}
		return style.Pad(in.Top, in.Right, in.Bottom, in.Left)
	})).Draw(drawBackdrop)
	page.Children(func() {
		// Overlay pages replace the tabs wholesale; the tab
		// states underneath stay alive for the return.
		if s.player != nil {
			if s.pip.active && !s.pip.separateLayer {
				size := c.Size().Peek()
				ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill), style.Background(colVideoBG)).Children(func() {
					if s.player.player != nil {
						playerVideo(s.player, size.Width, size.Height)
					}
				})
				return
			}
			s.playerView()
			return
		}
		if s.scan != nil {
			s.scanView()
			return
		}
		if s.detail != nil {
			s.mediaDetailView()
			return
		}
		if s.favorites != nil {
			s.favoritesView()
			return
		}
		if s.files != nil && s.files.browsing {
			s.fileBrowseView()
			return
		}
		if s.panBrowse != nil {
			s.panBrowseView()
			return
		}
		ui.Box().Key(s.tab).Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.MinHeight(0), style.Overflow(style.Clip)).Children(func() {
			switch s.tab {
			case tabPrivate:
				s.privateLibrary()
			case tabLive:
				s.liveView()
			case tabRecord:
				s.recordView()
			case tabSettings:
				s.settingsView()
			default:
				s.homeView()
			}
		})
		if s.media != nil {
			s.mediaSheet(s.media)
		}
		if s.files != nil && s.files.sheet {
			s.fileSheet()
		}
		ui.Dynamic(s.tabBar)
		if s.settings.updatePopup {
			s.updateSheet()
		}
	})
}

func (s *shell) tabBar() {
	c := ui.Current()
	insets := c.SafeArea().Get()
	right, bottom, left := insets.Right, insets.Bottom, insets.Left
	if bottom > 120 { // keyboard up
		return
	}
	if s.settings.updatePopup || s.detail != nil || s.favorites != nil || s.media != nil || s.panBrowse != nil || (s.files != nil && (s.files.sheet || s.files.browsing)) || (s.tab == tabSettings && (s.settings.sheet != setSheetNone || s.settings.panOpen || s.settings.aboutOpen)) ||
		(s.tab == tabLive && s.live.importOpen) {
		return
	}
	// Absolute edges are the window's, so the bar has to clear the
	// gesture area itself.
	bar := ui.Row().Style(style.Position(style.Absolute), style.Left(max(11, left)), style.Right(max(11, right)), style.Bottom(10+bottom), style.Radius(999), style.Padding(4, 4), style.Gap(3)).Role(ui.RoleTabList)
	liquidGlassChrome(bar).Children(func() {
		for i, t := range shellTabs {
			on := t.tab == s.tab && !(t.tab == tabHome && s.homeSearchActive())
			if t.tab == tabSearch {
				on = s.tab == tabHome && s.homeSearchActive()
			}
			labelCol, iconCol := colMuted, colMuted
			item := ui.Column().Key(i).Style(style.Grow(1), style.Basis(0), style.Align(style.Center), style.Padding(4, 0, 3, 0), style.Gap(1), style.Radius(999)).
				Role(ui.RoleTab).Label(t.label).Checked(on)
			item.Style(style.MinHeight(44), style.Justify(style.Center))
			if on {
				labelCol, iconCol = colAccentLt, colAccent
				item.Style(style.Background(colAccentSft))
			}
			item.Children(func() {
				iconBox(20, iconCol, t.icon)
				ui.Text(t.label).Style(style.FontSize(10), style.TextColor(labelCol), ui.TextShadow(0, 1, 2, style.RGBA(0, 0, 0, 0.35)), style.NoWrap(true))
			})
			item.OnClick(s.action(func() {
				if t.tab == tabSearch {
					s.tab = tabHome
					s.home.searchOpen = true
					return
				}
				if (s.tab == tabHome || s.tab == tabRecord) && t.tab != s.tab {
					s.home.resumeRequest++
				}
				if s.homeSearchActive() {
					s.exitHomeSearch()
				}
				s.tab = t.tab
				if t.tab == tabRecord {
					s.loadRecord()
				}
			}))
		}
	})
}

type shellTab struct {
	label string
	icon  iconDraw
	tab   int
}

// Tab icons share a 24×24 view box and a 1.8 stroke. SenPlayer's
// five (首页/资源库/记录/设置/搜索) plus 直播, which stays.
var shellTabs = []shellTab{
	{"首页", iconHome, tabHome},
	{"资源库", iconLayers, tabPrivate},
	{"直播", iconTV, tabLive},
	{"记录", iconRecord, tabRecord},
	{"设置", iconGear, tabSettings},
	{"搜索", iconSearch, tabSearch},
}

// background runs fn off the UI thread with a cancellable context
// derived from context.Background (page loads/searches).
func background(fn func(ctx context.Context)) context.CancelFunc {
	ctx, cancel := context.WithCancel(context.Background())
	go logging.Guard("background", func() { fn(ctx) })
	return cancel
}

// closeOtherSheets closes every sheet/menu except the named one
// ("media", "files", "settings", "url"), so opening a sheet never
// stacks it over another.
func (s *shell) closeOtherSheets(keep string) {
	if keep != "media" {
		s.media = nil
	}
	if keep != "files" && s.files != nil {
		s.files.sheet, s.files.form = false, nil
	}
	if keep != "settings" {
		s.settings.sheet = setSheetNone
		s.settings.panOpen = false
		s.live.importOpen = false
	}
	if keep != "url" {
		s.private.urlOpen = false
	}
	s.private.menu = ""
	// The startup update popup never stacks with another sheet; a
	// pending one still shows later on a tab page.
	s.settings.updatePopup = false
}

// canGoBack reports whether the system back key has somewhere to go.
func (s *shell) canGoBack() bool {
	return s.settings.updatePopup || s.player != nil || s.detail != nil || s.favorites != nil || s.media != nil || s.scan != nil ||
		(s.files != nil && (s.files.sheet || s.files.browsing)) ||
		s.settings.sheet != setSheetNone ||
		s.settings.panOpen || s.live.importOpen || s.tab != tabHome ||
		s.homeSearchActive()
}

// goBack unwinds one level of UI, innermost first.
func (s *shell) goBack() {
	switch {
	case s.settings.updatePopup:
		s.dismissUpdateSheet()
	case s.player != nil:
		p := s.player
		switch {
		case p.locked:
			// Locked: back does nothing; the floating unlock button
			// is the way out.
		case p.panel != panelNone:
			p.panel = panelNone
		case p.fullscreen:
			s.exitFullscreen(p)
		default:
			s.closePlayer()
		}
	case s.detail != nil:
		s.closeMediaDetail()
	case s.favorites != nil:
		s.closeFavorites()
	case s.media != nil:
		s.mediaBack()
	case s.panBrowse != nil:
		s.panBrowseBack()
	case s.files != nil && (s.files.sheet || s.files.browsing):
		s.fileBack()
	case s.scan != nil:
		s.closeScan()
	case s.settings.sheet == setSheetPanLogin:
		s.closePanLogin()
	case s.settings.sheet == setSheetUpdate:
		s.dismissUpdateSheet()
	case s.settings.aboutOpen:
		s.settings.aboutOpen = false
		s.settings.notice = ""
	case s.settings.panOpen:
		s.settings.panOpen = false
	case s.live.importOpen:
		s.live.importOpen = false
	case s.settings.sheet == setSheetImportLive:
		s.settings.sheet = setSheetLiveSources
	case s.settings.sheet != setSheetNone:
		s.settings.sheet = setSheetNone
	case s.tab == tabPrivate && len(s.private.browse) > 1:
		s.private.backToParent()
	case s.tab == tabHome && s.homeSearchActive():
		s.exitHomeSearch()
	case s.tab != tabHome:
		s.tab = tabHome
	}
}
