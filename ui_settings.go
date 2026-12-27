// The settings page （设置）: brand block, menu cards
// （直播源、媒体库、网盘账号、播放与弹幕设置、检查更新、关于 NanPlayer）
// drilling into sheets and the pan subpage —
// wired to app.Service with async loads. Drive authorizations are
// entered by the user and kept in the app's credential store. No
// backup/restore, no playback history page, no
// log export.
package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// appVersion is the running version (internal/app.Version is the
// single source in Go code; mygo.json's version field mirrors it).
const appVersion = app.Version

const (
	disclaimerText    = "NanPlayer 只是播放器。它不提供、不收录、不分发任何影视内容。\n服务器和账号由使用者自己提供，使用后果也由使用者自己承担。"
	disclaimerPrivacy = "本软件完全开源、免费使用；\nNanPlayer 不收集数据。登录或播放时会连接你选择的服务器。"
)

// Settings sheets (prototype sh-*).
const (
	setSheetNone = iota
	setSheetLiveSources
	setSheetImportLive
	setSheetPanLogin
	setSheetPlayback
	setSheetUpdate
)

const settingAutoNext = "playback.autoNext"
const settingDoviRestore = "playback.doviRestore"
const settingAspectMode = "playback.aspectMode"

// settingUpdatePrompted stores the version the startup update popup
// last showed. It does not gate the popup: a pending update pops up
// on every launch (忽略 dismisses it for that launch only). The
// 设置 → 检查更新 badge stays regardless.
const settingUpdatePrompted = "update.promptedVersion"

// Update check modes: silent refreshes the badge only, manual (from
// 设置/关于） opens the details sheet, startup pops the update sheet
// over the home page when a new version is found.
const (
	updateCheckSilent = iota
	updateCheckManual
	updateCheckStartup
)

type settingsState struct {
	started bool
	loading bool
	err     string

	sheet         int
	panOpen       bool
	panSheetAt    int // provider index for the login sheet
	panCredential string
	panError      string
	panManual     bool
	panWrite      <-chan func()
	panCancel     context.CancelFunc

	liveSources       []store.LiveSource
	importLiveURL     string
	importingLive     bool
	importLiveError   string
	liveNotice        string
	liveBusy          bool
	confirmLiveDelete int64

	pan []app.PanProviderState

	danmakuAuto    bool   // 自动弹幕，默认开 (danmaku.enabled)
	danmakuAPI     string // 自定义弹幕服务地址，空=内置本地聚合
	danmakuAPIMsg  string
	danmakuSize    float64
	danmakuDensity float64 // 0–100 slider (stored as ""/low/high)
	danmakuProtect bool
	quality        int
	autoNext       bool
	decode         int
	autoSubtitle   bool
	doviRestore    bool // 杜比视界 P5 颜色还原，默认开

	aboutOpen bool
	notice    string

	checkingUpdate bool
	checkFailed    bool
	update         *app.UpdateInfo // last successful check, retained when the sheet closes
	updatePopup    bool            // startup update popup showing over the tab pages
	updatePending  bool            // startup popup waiting for a tab page (player/detail/form open)
	updatePrompted string          // version the startup popup already showed
	updateCtx      context.Context // identifies the active download, including queued UI callbacks
	updateProgress int             // 0–100 while downloading; negative when the size is unknown
	updateCancel   func()
}

func (s *shell) loadSettings() {
	s.settings.loading = true
	s.settings.err = ""
	go logging.Guard("loadSettings", func() {
		liveSources, err := s.svc.LiveSources()
		protect, autoNext, autoSubtitle, doviRestore := false, true, true, true
		danmakuAuto := true // 自动弹幕默认开，存过的关闭状态优先
		danmakuAPI := ""
		size := danmakuDefaultSize
		density, quality, decode := "", "", ""
		if s.svc != nil {
			_, _ = s.svc.GetSetting(app.SettingDanmakuEnabled, &danmakuAuto)
			storedAPI := ""
			if ok, _ := s.svc.GetSetting(app.SettingDanmakuAPI, &storedAPI); ok && strings.TrimSpace(storedAPI) != "" {
				// Legacy built-in addresses are cleared, not shown.
				if !app.IsLegacyDanmakuAddress(storedAPI) {
					danmakuAPI = strings.TrimSpace(storedAPI)
				}
			}
			_, _ = s.svc.GetSetting(app.SettingDanmakuProtectSubtitle, &protect)
			_, _ = s.svc.GetSetting(app.SettingDanmakuSize, &size)
			_, _ = s.svc.GetSetting(app.SettingDanmakuDensity, &density)
			_, _ = s.svc.GetSetting(app.SettingPlaybackQuality, &quality)
			_, _ = s.svc.GetSetting(settingAutoNext, &autoNext)
			_, _ = s.svc.GetSetting(settingDecodeMode, &decode)
			_, _ = s.svc.GetSetting(settingAutoSubtitle, &autoSubtitle)
			_, _ = s.svc.GetSetting(settingDoviRestore, &doviRestore)
		}
		s.update(func() {
			s.settings.loading = false
			if err != nil {
				s.settings.err = "直播源列表没读出来，稍后再试"
			}
			s.settings.liveSources = liveSources
			s.settings.pan = s.svc.PanProviders()
			s.settings.danmakuAuto = danmakuAuto
			s.settings.danmakuAPI = danmakuAPI
			s.settings.danmakuProtect = protect
			s.settings.danmakuSize = size
			s.settings.danmakuDensity = densityPctFromValue(density)
			s.settings.quality = qualityIndex(quality)
			s.settings.autoNext = autoNext
			s.settings.decode = decodeIndex(parseDecodeMode(decode))
			s.settings.autoSubtitle = autoSubtitle
			s.settings.doviRestore = doviRestore
		})
	})
}

func (s *shell) reloadLiveSources() {
	go logging.Guard("reloadLiveSources", func() {
		sources, err := s.svc.LiveSources()
		s.update(func() {
			if err == nil {
				s.settings.liveSources = sources
			}
		})
	})
}

func (s *shell) saveSetting(key string, value any) {
	if s.svc == nil {
		return
	}
	go logging.Guard("saveSetting", func() { _ = s.svc.SetSetting(key, value) })
}

// pasteInto fills a text field from the clipboard (prototype
// 从剪贴板粘贴）. Failure leaves the field as-is with a notice.
func (s *shell) pasteInto(dst *string) {
	data, err := mygo.Clipboard.ReadFormat(transfer.Text)
	if err != nil || len(data) == 0 {
		s.settings.notice = "剪贴板里没有文字，先复制地址再粘贴"
		return
	}
	*dst = strings.TrimSpace(string(data))
}

// --- view ---

func (s *shell) settingsView() {
	if !s.settings.started {
		s.settings.started = true
		s.loadSettings()
		s.startUpdateCheck(updateCheckSilent)
	}
	ui.Box().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		if s.settings.aboutOpen {
			s.aboutPage()
		} else if s.settings.panOpen {
			s.panPage()
		} else {
			ui.Dynamic(s.settingsMain)
		}
		switch s.settings.sheet {
		case setSheetLiveSources:
			s.liveSourcesSheet()
		case setSheetImportLive:
			s.importLiveSheetSettings()
		case setSheetPanLogin:
			s.panLoginSheet(mygo.Shell.OpenExternal)
		case setSheetPlayback:
			s.playbackSheet()
		case setSheetUpdate:
			s.updateSheet()
		}
	})
}

func (s *shell) settingsMain() {
	c := ui.Current()
	size := c.Size().Get()
	width, height := size.Width, size.Height
	insets := c.SafeArea().Get() // own Dynamic; rebuilding the list on keyboard is harmless, sheets are siblings
	top, right, bottom, left := insets.Top, insets.Right, insets.Bottom, insets.Left
	viewportHeight := height - top - bottom
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		if s.settings.notice != "" {
			const (
				noticeFontSize = 13
				marginX        = 16
				marginTop      = 8
				paddingX       = 12
				paddingY       = 8
			)
			textWidth := max(1, width-left-right-2*(marginX+paddingX))
			noticeHeight := c.ShapeText(s.settings.notice, style.FontSize(noticeFontSize), textWidth).Height
			viewportHeight -= noticeHeight + marginTop + 2*paddingY
			ui.Text(s.settings.notice).Style(style.FontSize(noticeFontSize), style.TextColor(colAccentLt), style.Background(colAccentSft), style.Radius(8), style.Padding(paddingY, paddingX), style.Margin(marginTop, marginX, 0, marginX))
		}
		pageScroll().TrackScroll(keepScroll(&s.settingsScroll)).Children(func() {
			// Fill the scroll viewport on tall screens while letting the footer scroll on short ones.
			ui.Column().Style(style.Width(style.Fill), style.MinHeight(max(0, viewportHeight)), style.Padding(0, 0, 78, 0)).Children(func() {
				s.brandBlock()
				if s.settings.loading && len(s.settings.liveSources) == 0 {
					ui.Text("加载中…").Style(style.FontSize(14), style.TextColor(colMuted), style.Padding(16, 16))
				} else {
					s.settingsMenus()
					ui.Box().Style(style.Grow(1), style.Basis(0))
					s.disclaimerBlock()
				}
			})
		})
	})
}

func (s *shell) brandBlock() {
	ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(30, 16, 16, 16), style.Gap(10)).Children(func() {
		if src := logoImage(); src != nil {
			ui.Image(func() ui.ImageSource { return src }).Style(style.Width(64), style.Height(64), style.Radius(14))
		}
		ui.Text("NanPlayer").Style(style.FontSize(22), style.FontWeight(style.Bold), style.TextColor(colText))
	})
}

// menuCard is one prototype .menu group.
func menuCard(body func()) {
	ui.Column().Style(style.Margin(10, 16, 0, 16), style.Background(colFlat), style.BorderWidth(1), style.BorderColor(colLineSoft), style.Radius(20), style.Overflow(style.Clip)).Children(body)
}

// menuRow is one prototype .mi line: icon, label, optional right
// status, ›. The caller handles the tap.
func menuRow(icon iconDraw, label, right string) ui.Element {
	return menuStatusRow(icon, label, right, false)
}

func menuStatusRow(icon iconDraw, label, right string, highlight bool) ui.Element {
	row := ui.Row().Style(style.Width(style.Fill), style.Padding(14, 16), style.Gap(12), style.Align(style.Center))
	row.Children(func() {
		iconBox(20, colText, icon)
		ui.Text(label).Style(style.FontSize(15), style.TextColor(colText), style.Grow(1), style.Basis(0), style.SingleLine(true), style.MaxLines(1))
		if right != "" {
			status := ui.Text(right).Style(style.FontSize(12), style.TextColor(colMuted), style.MaxWidth(style.Percent(45)), style.SingleLine(true), style.MaxLines(1), style.NoShrink(true))
			if highlight {
				status.Style(style.TextColor(colAccentLt), style.FontWeight(style.Bold), style.Background(colAccentSft), style.Radius(999), style.Padding(4, 9))
			}
		}
		ui.Text("›").Style(style.FontSize(16), style.TextColor(colFaint), style.NoShrink(true))
	})
	return row
}

func (s *shell) settingsMenus() {
	menuCard(func() {
		enabled := 0
		for _, source := range s.settings.liveSources {
			if source.Enabled {
				enabled++
			}
		}
		menuRow(iconTV, "直播源", fmt.Sprintf("%d/%d 已启用", enabled, len(s.settings.liveSources))).OnClick(s.action(func() {
			s.settings.liveNotice = ""
			s.settings.confirmLiveDelete = 0
			s.settings.sheet = setSheetLiveSources
		}))
		divider(colLineSoft)
		menuRow(iconStackedPosters, "资源库", "Emby / Jellyfin / Plex").OnClick(s.action(func() {
			s.openMediaSettings()
		}))
		divider(colLineSoft)
		menuRow(iconLayers, "文件服务器", "WebDAV / SMB / FTP").OnClick(s.action(func() {
			s.openFileSettings()
		}))
	})
	menuCard(func() {
		menuRow(iconCloud, "网盘账号", panSummaryText(s.settings.pan)).OnClick(s.action(func() {
			s.settings.panOpen = true
		}))
	})
	menuCard(func() {
		menuRow(iconSliders, "播放与弹幕设置", "").OnClick(s.action(func() {
			s.settings.sheet = setSheetPlayback
		}))
		divider(colLineSoft)
		s.updateRow()
		divider(colLineSoft)
		menuRow(iconInfo, "关于 NanPlayer", "当前 v"+appVersion).OnClick(s.action(func() {
			s.settings.notice = ""
			s.settings.aboutOpen = true
		}))
	})
}

// panSummaryText summarizes locally configured authorizations.
func panSummaryText(states []app.PanProviderState) string {
	logged := []string{}
	for _, st := range states {
		if st.LoggedIn {
			logged = append(logged, st.Label)
		}
	}
	switch len(logged) {
	case 0:
		return "未添加授权"
	case 1:
		return logged[0] + "已添加授权"
	default:
		return fmt.Sprintf("已添加 %d 个授权", len(logged))
	}
}

// --- Source settings sheets ---

func (s *shell) liveSourcesSheet() {
	s.sheetShell("管理直播源", func() { s.settings.sheet = setSheetNone }, func() {
		if s.settings.liveNotice != "" {
			ui.Text(s.settings.liveNotice).Style(style.FontSize(13), style.TextColor(colAccentLt))
		}
		if len(s.settings.liveSources) == 0 {
			ui.Text("还没导入直播源").Style(style.FontSize(14), style.TextColor(colMuted), style.Padding(8, 4))
		}
		for _, src := range s.settings.liveSources {
			s.liveSourceRow(src)
		}
		accentButton("＋ 导入直播源").Disabled(s.settings.liveBusy).OnClick(s.action(func() {
			s.settings.importLiveError = ""
			s.settings.sheet = setSheetImportLive
		}))
	})
}

func (s *shell) liveSourceRow(src store.LiveSource) {
	name := src.Name
	if name == "" {
		name = "未命名直播源"
	}
	status, toggle := "已停用", "启用"
	if src.Enabled {
		status, toggle = "已启用", "停用"
	}
	ui.Column().Style(style.Width(style.Fill)).Children(func() {
		optRow(name, status, src.Enabled)
		if u, err := url.Parse(src.URL); err == nil {
			ui.Text(u.Host+u.EscapedPath()).Style(style.FontSize(11), style.TextColor(colMuted), style.SingleLine(true), style.MaxLines(1), style.Padding(2, 4))
		}
		ui.Row().Style(style.Width(style.Fill), style.Padding(2, 4, 6, 4), style.Gap(16)).Children(func() {
			if s.settings.confirmLiveDelete == src.ID {
				chip("确认删除", true).Role(ui.RoleButton).OnClick(s.action(func() {
					s.deleteLiveSource(src.ID)
				}))
				chip("取消", false).Role(ui.RoleButton).OnClick(s.action(func() {
					s.settings.confirmLiveDelete = 0
				}))
				return
			}
			ui.Text(toggle).Style(style.FontSize(13), style.TextColor(colText), style.Padding(8, 4)).
				Role(ui.RoleButton).Disabled(s.settings.liveBusy).OnClick(s.action(func() {
				s.settings.confirmLiveDelete = 0
				s.changeLiveSources(func() error { return s.svc.SetLiveSourceEnabled(src.ID, !src.Enabled) }, "已"+toggle+"直播源")
			}))
			chip("删除", false).Role(ui.RoleButton).Disabled(s.settings.liveBusy).OnClick(s.action(func() {
				s.settings.confirmLiveDelete = src.ID
			}))
		})
	})
}

func (s *shell) deleteLiveSource(id int64) {
	s.settings.confirmLiveDelete = 0
	s.changeLiveSources(func() error { return s.svc.DeleteLiveSource(id) }, "已删除直播源")
}

func (s *shell) changeLiveSources(change func() error, notice string) {
	s.settings.liveBusy = true
	s.settings.liveNotice = ""
	go logging.Guard("changeLiveSources", func() {
		err := change()
		var sources []store.LiveSource
		if err == nil {
			sources, err = s.svc.LiveSources()
		}
		s.update(func() {
			s.settings.liveBusy = false
			if err != nil {
				s.settings.liveNotice = "更新直播源失败，稍后再试"
				return
			}
			s.settings.liveNotice = notice
			s.settings.liveSources = sources
			s.live.started = false
		})
	})
}

// configOptRow: tap switches the current config (prototype opt
// row); refresh/delete/sites stay as a compact secondary line —
// the prototype sheet does not draw them, real use needs them.
func (s *shell) importLiveSheetSettings() {
	s.urlImportSheet(urlImportSheetOpts{
		title: "导入直播源", label: "直播源地址（M3U / TXT 频道表链接）", placeholder: "https://…/channels.m3u",
		dst: &s.settings.importLiveURL, busy: s.settings.importingLive, showScan: true,
		errText: s.settings.importLiveError,
		hint:    "启用的直播源会一起显示在直播页。",
		onClose: func() { s.settings.sheet = setSheetLiveSources }, onSubmit: s.startSettingsLiveImport,
	})
}

func (s *shell) startSettingsLiveImport() {
	raw := strings.TrimSpace(s.settings.importLiveURL)
	if raw == "" || s.settings.importingLive {
		return
	}
	s.settings.importingLive = true
	s.settings.importLiveError = ""
	s.update(func() {})
	go logging.Guard("startSettingsLiveImport", func() {
		err := s.svc.ImportLiveSources(context.Background(), raw)
		s.update(func() {
			s.settings.importingLive = false
			if err != nil {
				s.settings.importLiveError = importErrorText(err)
				return
			}
			s.settings.importLiveURL = ""
			if s.settings.sheet == setSheetImportLive {
				s.settings.sheet = setSheetLiveSources
			}
			s.settings.liveNotice = "直播源已保存"
			s.reloadLiveSources()
			s.live.started = false
		})
	})
}

func (s *shell) panPage() {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(10, 16, 4, 6), style.Gap(2), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Text("‹").Style(style.FontSize(22), style.TextColor(colText), style.Padding(6, 8), style.NoShrink(true)).OnClick(s.action(func() {
				s.settings.panOpen = false
			}))
			ui.Text("网盘账号").Style(style.FontSize(17), style.FontWeight(style.Bold), style.TextColor(colText))
		})
		ui.Text("添加自己的网盘授权后，即可用于播放。").Style(style.FontSize(12), style.TextColor(colMuted), style.Padding(2, 16, 8, 16))
		noticeBanner(s.credentialNotice, 0, 8)
		noticeBanner(s.settings.notice, 0, 8)
		pageScroll().TrackScroll(keepScroll(&s.panScroll)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, 0, 16, 0)).Children(func() {
				menuCard(func() {
					rows := panRowsOf(s.settings.pan)
					for i, row := range rows {
						if i > 0 {
							divider(colLineSoft)
						}
						state := s.settings.pan[i]
						ui.Row().Key(i).Style(style.Width(style.Fill), style.Padding(14, 16), style.Gap(12), style.Align(style.Center)).Children(func() {
							iconBox(20, colText, iconCloud)
							ui.Column().Style(style.Grow(1), style.Basis(0), style.Gap(2)).Children(func() {
								ui.Text(row.Label).Style(style.FontSize(15), style.TextColor(colText))
								ui.Text(row.StatusText).Style(style.FontSize(12), style.TextColor(colMuted))
							})
							chip(row.ActionText, false).Disabled(s.settings.panWrite != nil).OnClick(s.action(func() {
								if row.LoggedIn {
									s.writePanAuthorization(state, "")
								} else {
									s.settings.notice = ""
									s.settings.panSheetAt = i
									s.settings.sheet = setSheetPanLogin
								}
							}))
						})
					}
				})
			})
		})
	})
}

func (s *shell) panLoginSheet(openWebsite func(string) error) {
	c := ui.Current()
	if s.settings.panSheetAt < 0 || s.settings.panSheetAt >= len(s.settings.pan) {
		return
	}
	state := s.settings.pan[s.settings.panSheetAt]
	busy := s.settings.panWrite != nil
	label := "Cookie"
	if state.Provider == pan.ProviderAli {
		label = "刷新令牌（refresh_token）"
	}
	s.sheetShell("添加"+state.Label+"授权", s.closePanLogin, func() {
		if state.Provider == pan.ProviderQuark && quarkWebLogin != nil && !s.settings.panManual {
			ui.Text("在夸克官网登录并确认授权。NanPlayer 会在这台设备上保存登录状态，播放时会将所选文件临时转存到你的网盘。").
				Style(style.FontSize(13), style.TextColor(colMuted))
			noticeBanner(s.credentialNotice, 0, 0)
			action := "登录夸克"
			if busy {
				action = "正在等待或验证授权…"
			}
			accentButton(action).Disabled(busy).OnClick(s.action(func() {
				s.settings.panError = ""
				s.startQuarkLogin(context.Background(), func(message string) {
					if message != "" {
						s.settings.panError = message
						return
					}
					s.closePanLogin()
					s.settings.notice = "已添加" + state.Label + "授权"
				})
			}))
			ghostButton("手动填写 Cookie").Disabled(busy).OnClick(s.action(func() {
				s.settings.panManual, s.settings.panError = true, ""
			}))
			noticeBanner(s.settings.panError, 0, 0)
			return
		}
		ui.Text("请粘贴你已有的"+state.Label+label+"。在浏览器登录后，仍需返回 NanPlayer 手动填写。").
			Style(style.FontSize(13), style.TextColor(colMuted))
		ghostButton("打开官方登录页").Disabled(busy).OnClick(s.action(func() {
			s.settings.panError = ""
			if err := openWebsite(state.LoginURL); err != nil {
				s.settings.panError = "无法打开登录页，请稍后重试"
			}
		}))
		fieldLabel(label)
		fieldInput(&s.settings.panCredential, label).Password(true).Keyboard(ui.KeyboardASCII).Autocorrect(false).Capitalize(ui.CapitalizeNone).Label("授权凭证").Disabled(busy)
		ghostButton("从剪贴板粘贴").Disabled(busy).OnClick(s.action(func() {
			value := strings.TrimSpace(c.Clipboard().Text())
			if value == "" {
				s.settings.panError = "剪贴板中没有可粘贴的文字"
			} else {
				s.settings.panCredential, s.settings.panError = value, ""
			}
		}))
		noticeBanner(s.credentialNotice, 0, 0)
		save := "保存授权"
		if busy {
			save = "正在保存…"
		}
		accentButton(save).Disabled(busy).OnClick(s.action(func() {
			s.savePanCredential(state)
		}))
		noticeBanner(s.settings.panError, 0, 0)
	})
}

func (s *shell) closePanLogin() {
	if s.settings.panCancel != nil {
		s.settings.panCancel()
		s.settings.panCancel = nil
	}
	s.settings.sheet = setSheetNone
	s.settings.panManual = false
	s.settings.panCredential, s.settings.panError = "", ""
}

func (s *shell) savePanCredential(state app.PanProviderState) {
	value, msg := normalizeDriveCredential(state.Provider, cleanSecret(syncInput(&s.settings.panCredential)))
	if msg != "" {
		s.settings.panError = msg
		return
	}
	s.writePanAuthorization(state, value)
}

// normalizeDriveCredential trims a pasted credential. Cookie rows accept
// a leading "Cookie:" header and a trailing semicolon; Ali stays a single
// refresh token. The returned message is empty when value can be stored.
func normalizeDriveCredential(provider pan.Provider, raw string) (string, string) {
	value := strings.TrimSpace(raw)
	if value == "" {
		return "", "请先填写授权凭证"
	}
	if provider == pan.ProviderAli {
		if strings.ContainsAny(value, " \t\r\n") || strings.Contains(value, "://") {
			return "", "请只填写 refresh_token 的值"
		}
		return value, ""
	}
	const prefix = "cookie:"
	if len(value) >= len(prefix) && strings.EqualFold(value[:len(prefix)], prefix) {
		value = strings.TrimSpace(value[len(prefix):])
	}
	value = strings.TrimSpace(strings.TrimRight(value, ";"))
	if value == "" {
		return "", "请填写 Cookie 的名称和值，多个 Cookie 用分号隔开"
	}
	if _, err := http.ParseCookie(value); err != nil {
		return "", "请填写 Cookie 的名称和值，多个 Cookie 用分号隔开"
	}
	return value, ""
}

// confirmStoredPanAuth checks the credential PanSaveCredential just
// stored. confirmPanAuth is this function; tests replace the variable.
func confirmStoredPanAuth(ctx context.Context, svc *app.Service, p pan.Provider) error {
	status, err := svc.PanCheckAuth(ctx, p)
	if err != nil {
		return err
	}
	if !status.Valid {
		return errors.New("pan auth not valid")
	}
	return nil
}

var confirmPanAuth = confirmStoredPanAuth

// Only one platform write may be in flight. Leaving the login sheet
// cancels it: a credential written before the cancel is removed, and
// the result is not announced after the form is gone.
func (s *shell) writePanAuthorization(state app.PanProviderState, value string) {
	c := ui.Current()
	if s.settings.panWrite != nil {
		return
	}
	done := make(chan func(), 1)
	s.settings.panWrite = done
	s.settings.panError, s.settings.notice = "", ""
	ctx, cancel := context.WithCancel(context.Background())
	s.settings.panCancel = cancel

	go logging.Guard("writePanAuthorization", func() {
		ok := false
		rejected := false
		// cancel runs after the result is queued, so a finished save
		// is not treated as cancelled.
		defer cancel()
		defer func() {
			cancelled := ctx.Err() != nil
			if !state.LoggedIn && (cancelled || !ok) {
				_ = s.svc.PanLogout(context.Background(), state.Provider)
				ok = false
			}
			done <- func() { s.panAuthorizationResult(state, ok, rejected && !cancelled) }
			c.Post(s.action(s.finishPanWrite))
		}()
		if ctx.Err() != nil {
			return
		}
		if state.LoggedIn {
			ok = s.svc.PanLogout(ctx, state.Provider) == nil
			return
		}
		if s.svc.PanSaveCredential(ctx, state.Provider, value) != nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		if confirmPanAuth(ctx, s.svc, state.Provider) != nil {
			if ctx.Err() == nil {
				rejected = true
			}
			return
		}
		if ctx.Err() != nil {
			return
		}
		ok = true
	})
}

func (s *shell) finishPanWrite() {
	select {
	case apply := <-s.settings.panWrite:
		s.settings.panWrite = nil
		apply()
	default:
	}
}

func (s *shell) panAuthorizationResult(state app.PanProviderState, ok, rejected bool) {
	defer func() { s.settings.panCancel = nil }()
	// The sheet is already gone: drop anything this write stored and
	// stay quiet. The list still means "a credential is stored".
	if !state.LoggedIn && s.settings.sheet != setSheetPanLogin {
		_ = s.svc.PanLogout(context.Background(), state.Provider)
		s.settings.pan = s.svc.PanProviders()
		return
	}
	s.settings.pan = s.svc.PanProviders()
	if !s.settings.panOpen {
		return
	}
	if state.LoggedIn {
		if ok {
			s.settings.notice = "已移除" + state.Label + "授权"
		} else {
			s.settings.notice = "无法移除授权，请稍后重试"
		}
		return
	}
	if !ok {
		if rejected {
			s.settings.panError = "这个授权无法使用，请检查后再试"
		} else {
			s.settings.panError = "无法保存授权，请稍后重试"
		}
		return
	}
	s.closePanLogin()
	s.settings.notice = "已添加" + state.Label + "授权"
}

// --- 检查更新 ---

func (s *shell) updateRow() {
	info := s.settings.update
	available := info != nil && info.HasUpdate && info.HasPackage
	status := ""
	switch {
	case s.settings.checkingUpdate:
		status = "检查中…"
	case available:
		status = "有新版 v" + info.LatestVersion
	case s.settings.checkFailed:
		status = "检查失败，重试"
	case info != nil && info.HasUpdate:
		status = "暂无适用安装包"
	case info != nil && info.LatestVersion == "":
		status = "暂无版本信息"
	case info != nil:
		status = "已是最新版本"
	}
	menuStatusRow(iconRefresh, "检查更新", status, available).Disabled(s.settings.checkingUpdate).OnClick(s.action(func() {
		s.settings.notice = ""
		if available {
			s.settings.updatePopup = false
			s.settings.sheet = setSheetUpdate
			return
		}
		s.startUpdateCheck(updateCheckManual)
	}))
}

// The first settings visit checks silently. A manual check can open
// details only if the user is still on the page that requested them.
// The startup check pops the update sheet over the tab pages on
// every launch while an update is pending.
func (s *shell) startUpdateCheck(mode int) {
	if s.settings.checkingUpdate {
		return
	}
	s.settings.checkingUpdate = true
	about := s.settings.aboutOpen
	go func() {
		var info app.UpdateInfo
		var err error
		prompted := ""
		defer func() {
			s.update(func() {
				if mode == updateCheckStartup {
					s.finishStartupUpdateCheck(info, err, prompted)
					return
				}
				s.finishUpdateCheck(info, err, mode == updateCheckManual && about == s.settings.aboutOpen)
			})
		}()
		defer logging.Recover("startUpdateCheck", &err)
		if mode == updateCheckStartup && s.svc != nil {
			_, _ = s.svc.GetSetting(settingUpdatePrompted, &prompted)
		}
		info, err = s.svc.CheckUpdate(context.Background())
	}()
}

func (s *shell) finishUpdateCheck(info app.UpdateInfo, err error, showDetails bool) {
	s.settings.checkingUpdate = false
	s.settings.checkFailed = err != nil
	if err != nil {
		return
	}
	s.settings.update = &info
	if !info.HasUpdate {
		s.settings.updatePending = false
	}
	if showDetails && info.HasUpdate && s.tab == tabSettings && s.settings.sheet == setSheetNone &&
		!s.settings.panOpen && s.media == nil && s.scan == nil {
		s.settings.updatePopup = false
		s.settings.sheet = setSheetUpdate
	}
}

// finishStartupUpdateCheck shows the 发现新版本 popup when the
// startup check finds a new version, on every launch.
// If the user already jumped into the player/detail/a form, the
// popup waits until they are back on a tab page.
func (s *shell) finishStartupUpdateCheck(info app.UpdateInfo, err error, prompted string) {
	s.settings.checkingUpdate = false
	s.settings.checkFailed = err != nil
	if err != nil {
		return
	}
	s.settings.update = &info
	if prompted != "" {
		s.settings.updatePrompted = prompted
	}
	if !info.HasUpdate || !info.HasPackage || info.LatestVersion == "" {
		s.settings.updatePending = false
		return
	}
	s.settings.updatePending = true
	s.maybeShowUpdatePopup()
}

// updatePopupEligible reports whether the startup popup may show
// now: on a tab page with nothing else open over it.
func (s *shell) updatePopupEligible() bool {
	return s.player == nil && s.detail == nil && s.favorites == nil && s.scan == nil &&
		s.media == nil && s.panBrowse == nil && !s.formOpen() &&
		!(s.files != nil && (s.files.sheet || s.files.browsing)) &&
		s.settings.sheet == setSheetNone && !s.settings.panOpen && !s.settings.aboutOpen &&
		!s.live.importOpen && !s.private.urlOpen && s.private.menu == "" &&
		!s.homeSearchActive()
}

// maybeShowUpdatePopup promotes a pending startup popup to visible
// and records the version as prompted (record only; see
// settingUpdatePrompted).
func (s *shell) maybeShowUpdatePopup() {
	if !s.settings.updatePending || s.settings.updatePopup {
		return
	}
	info := s.settings.update
	if info == nil || !info.HasUpdate || !info.HasPackage || info.LatestVersion == "" {
		s.settings.updatePending = false
		return
	}
	if !s.updatePopupEligible() {
		return
	}
	s.settings.updatePending = false
	s.settings.updatePopup = true
	s.settings.updatePrompted = info.LatestVersion
	s.saveSetting(settingUpdatePrompted, info.LatestVersion)
}

func (s *shell) updateSheet() {
	info := s.settings.update
	if info == nil {
		return
	}
	inApp := canInstallInApp() && app.DirectAPK(info.DownloadURL)
	s.sheetShell("发现新版本", s.dismissUpdateSheet, func() {
		ui.Text("NanPlayer v"+info.LatestVersion+" 已发布（当前 v"+appVersion+"）").
			Style(style.FontSize(15), style.FontWeight(style.Bold), style.TextColor(colText))
		if notes := strings.TrimSpace(info.Notes); notes != "" {
			ui.Text(truncateRunes(notes, 600)).Style(style.FontSize(13), style.TextColor(colMuted), style.LineHeight(1.6))
		}
		accentButton(s.updateActionLabel(info)).OnClick(s.action(func() {
			if s.settings.updateCtx == nil {
				s.startUpdateDownload(info, inApp)
			}
		}))
		ghostButton("忽略").OnClick(s.action(s.dismissUpdateSheet))
		if s.settings.notice != "" {
			ui.Text(s.settings.notice).Style(style.FontSize(13), style.TextColor(colAccentLt), style.LineHeight(1.5))
		}
		ui.Text(updateHintFor(info, inApp, runtime.GOOS)).Style(style.FontSize(12), style.TextColor(colMuted), style.LineHeight(1.5))
	})
}

func updateHintFor(info *app.UpdateInfo, inApp bool, goos string) string {
	if info == nil || !info.HasPackage {
		return "这个版本暂未提供适用于本机的安装包。"
	}
	if inApp {
		return "下载完成后会打开系统安装，确认后覆盖当前版本。第一次需要允许 NanPlayer 安装应用。"
	}
	if goos == "ios" {
		if app.DirectIPA(info.DownloadURL) {
			return "将在浏览器下载未签名 .ipa 文件，下载后需重新自签才能安装。"
		}
		return "请在发布页的附件中查找 .ipa 文件，下载后需重新自签才能安装。"
	}
	return "下载后按系统提示安装。"
}

func (s *shell) updateActionLabel(info *app.UpdateInfo) string {
	return s.updateActionLabelFor(info, runtime.GOOS)
}

func (s *shell) updateActionLabelFor(info *app.UpdateInfo, goos string) string {
	if s.settings.updateCtx != nil {
		switch {
		case s.settings.updateProgress < 0:
			return "正在下载…"
		case s.settings.updateProgress >= 100:
			return "正在打开安装…"
		default:
			return fmt.Sprintf("正在下载 %d%%", s.settings.updateProgress)
		}
	}
	if canInstallInApp() && info != nil && app.DirectAPK(info.DownloadURL) {
		return "下载并安装"
	}
	if goos == "ios" {
		if info != nil && app.DirectIPA(info.DownloadURL) {
			return "下载 IPA（需自签）"
		}
		return "查看发布页"
	}
	if info != nil && info.DownloadURL == info.ReleaseURL {
		return "查看发布页"
	}
	return "去下载"
}

func (s *shell) dismissUpdateSheet() {
	if s.settings.updateCancel != nil {
		s.settings.updateCancel()
		s.settings.updateCancel = nil
	}
	s.settings.updateCtx = nil
	s.settings.updateProgress = 0
	s.settings.sheet = setSheetNone
	s.settings.updatePopup = false
}

// On iOS, only a verified direct IPA link is opened directly; everything else
// (including release pages or APK links) falls back to the release page.
func externalUpdateURL(info *app.UpdateInfo, goos string) string {
	if info == nil {
		return ""
	}
	if goos == "ios" {
		if app.DirectIPA(info.DownloadURL) {
			return info.DownloadURL
		}
		return info.ReleaseURL
	}
	return info.DownloadURL
}

func (s *shell) startUpdateDownload(info *app.UpdateInfo, inApp bool) {
	if info == nil || s.settings.updateCtx != nil {
		return
	}
	if !inApp {
		s.dismissUpdateSheet()
		if err := mygo.Shell.OpenExternal(externalUpdateURL(info, runtime.GOOS)); err != nil {
			s.settings.notice = "没打开下载链接，稍后再试"
		}
		return
	}
	cache, err := mygo.App.Path(mygo.PathCache)
	if err != nil || cache == "" {
		s.settings.notice = "下载失败，稍后再试"
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.settings.updateCtx = ctx
	s.settings.updateProgress = -1 // no bytes yet: show 正在下载… not a fake 0%
	s.settings.updateCancel = cancel
	s.settings.notice = ""
	go logging.Guard("startUpdateDownload", func() {
		defer cancel()
		// One directory for this download, reused across attempts.
		// A failed or cancelled transfer leaves update.apk.part there
		// so the same release can continue. The installer only receives
		// update.apk, and only after the checksum check renames it.
		dest := filepath.Join(cache, "xiaomu-update", "update.apk")
		defer os.Remove(dest)
		err := app.DownloadUpdate(ctx, info.DownloadURL, dest, func(written, total int64) {
			if ctx.Err() != nil {
				return
			}
			pct := -1
			if total > 0 {
				pct = int(written * 100 / total)
				if pct > 99 {
					pct = 99
				}
			}
			s.update(func() {
				if s.settings.updateCtx == ctx {
					s.settings.updateProgress = pct
				}
			})
		})
		if err != nil {
			notice := "下载失败，稍后再试"
			switch {
			case errors.Is(err, app.ErrUpdateChecksum):
				notice = "无法验证安装包的 SHA-256 校验值，已停止安装"
			case errors.Is(err, app.ErrUpdateTimeout):
				notice = "下载超时，已自动换源重试仍失败。检查网络后点「下载并安装」重试"
			case errors.Is(err, app.ErrUpdateNotReady):
				notice = "更新包还没准备好或网络不通，稍后再试"
			case errors.Is(err, app.ErrUpdateUnavailable):
				notice = "下载失败：所有下载源都连不上。检查网络后点「下载并安装」重试"
			}
			s.finishUpdate(ctx, err, notice)
			return
		}
		if ctx.Err() != nil {
			return
		}
		s.update(func() {
			if s.settings.updateCtx == ctx {
				s.settings.updateProgress = 100
			}
		})
		err = installAPK(ctx, dest)
		s.finishUpdate(ctx, err, updateInstallNotice(err))
	})
}

func (s *shell) finishUpdate(ctx context.Context, err error, notice string) {
	s.update(func() {
		if s.settings.updateCtx != ctx {
			return
		}
		s.settings.updateCtx = nil
		s.settings.updateProgress = 0
		s.settings.updateCancel = nil
		if errors.Is(err, context.Canceled) {
			return
		}
		s.settings.notice = notice
		if err == nil {
			s.settings.sheet = setSheetNone
			s.settings.updatePopup = false
		}
	})
}

func updateInstallNotice(err error) string {
	if err == nil {
		return "请按系统提示完成安装"
	}
	var ne *mygo.NativeError
	if errors.As(err, &ne) && ne.Code == "NeedPermission" {
		return "请允许 NanPlayer 安装应用，然后回来再点一次"
	}
	return "没打开系统安装，稍后再试"
}

// truncateRunes caps s at n runes, ending with an ellipsis when cut.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// --- 播放与弹幕设置 sheet ---

func (s *shell) playbackSheet() {
	s.sheetShell("播放与弹幕设置", func() { s.settings.sheet = setSheetNone }, func() {
		s.switchOptRow("自动弹幕（播放时自动搜索加载）", &s.settings.danmakuAuto, func(on bool) {
			s.saveSetting(app.SettingDanmakuEnabled, on)
		})
		ui.Column().Style(style.Width(style.Fill), style.Gap(6), style.Padding(6, 0, 0, 0)).Children(func() {
			fieldLabel("自定义弹幕服务地址（可选，弹弹Play 兼容 API）")
			in := fieldInput(&s.settings.danmakuAPI, "留空使用内置本地弹幕")
			in.Keyboard(ui.KeyboardURL).ReturnKey(ui.ReturnDone).Label("弹幕服务地址")
			ui.Text("弹幕由内置本地聚合提供（danmu_api 方式，App 内直接请求腾讯/爱奇艺/优酷/芒果/B站弹幕，不经过外部弹幕服务器）。也可改填自建 danmu_api 地址，清空后保存恢复内置；播放页仍可手动开关、换源。").Style(style.FontSize(12), style.TextColor(colMuted), style.FixedLineHeight(18))
			ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(8)).Children(func() {
				chip("保存地址", true).Role(ui.RoleButton).OnClick(s.action(func() {
					address := strings.TrimSpace(s.settings.danmakuAPI)
					if !app.DanmakuAPIAddressValid(address) {
						s.settings.danmakuAPIMsg = "地址无效，请输入 http 或 https 开头的弹幕服务地址"
						return
					}
					s.saveSetting(app.SettingDanmakuAPI, address)
					s.settings.danmakuAPIMsg = "已保存，下次播放弹幕时生效"
				}))
				chip("恢复内置", false).Role(ui.RoleButton).OnClick(s.action(func() {
					s.settings.danmakuAPI = ""
					s.saveSetting(app.SettingDanmakuAPI, "")
					s.settings.danmakuAPIMsg = "已恢复内置本地弹幕"
				}))
				chip("从剪贴板粘贴", false).Role(ui.RoleButton).OnClick(s.action(func() {
					s.pasteInto(&s.settings.danmakuAPI)
				}))
			})
			if s.settings.danmakuAPIMsg != "" {
				ui.Text(s.settings.danmakuAPIMsg).Style(style.FontSize(12), style.TextColor(colAccentLt))
			}
		})
		ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
			fieldLabel("弹幕密度")
			value := ui.NewSignal(s.settings.danmakuDensity)
			ui.Slider(value, 0, 100).OnChange(func() {
				s.settings.danmakuDensity = value.Peek()
				s.saveSetting(app.SettingDanmakuDensity, densityValueFromPct(s.settings.danmakuDensity))
			})
		})
		ui.Column().Style(style.Width(style.Fill), style.Gap(6)).Children(func() {
			fieldLabel("弹幕字号")
			value := ui.NewSignal(s.settings.danmakuSize)
			ui.Slider(value, 14, 36).OnChange(func() {
				s.settings.danmakuSize = value.Peek()
				s.saveSetting(app.SettingDanmakuSize, s.settings.danmakuSize)
			})
		})
		s.switchOptRow("弹幕防挡字幕", &s.settings.danmakuProtect, func(on bool) {
			s.saveSetting(app.SettingDanmakuProtectSubtitle, on)
		})
		s.switchOptRow("自动下一集", &s.settings.autoNext, func(on bool) {
			s.saveSetting(settingAutoNext, on)
		})
		s.switchOptRow("自动开启字幕（优先简体中文）", &s.settings.autoSubtitle, func(on bool) {
			s.saveSetting(settingAutoSubtitle, on)
		})
		s.switchOptRow("杜比视界颜色还原（P5）", &s.settings.doviRestore, func(on bool) {
			s.saveSetting(settingDoviRestore, on)
		})
		if tail := lastMPVDiagTail(5); tail != "" {
			ui.Text("上次播放日志（截图可发）\n"+tail).Style(style.FontSize(11), style.TextColor(colMuted), style.MaxLines(7))
		}
		ui.Column().Style(style.Width(style.Fill), style.Gap(6), style.Padding(10, 0, 0, 0)).Children(func() {
			fieldLabel("解码方式（自动/硬解为硬件解码，失败自动回退软解）")
			ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(8)).Children(func() {
				for i, label := range decodeLabels {
					chip(label, s.settings.decode == i).OnClick(s.action(func() {
						if s.settings.decode != i {
							s.settings.decode = i
							s.saveSetting(settingDecodeMode, string(decodeValues[i]))
						}
					}))
				}
			})
		})
		// 网盘画质偏好 is an implementation addition (not in the
		// prototype sheet), kept at the end.
		ui.Column().Style(style.Width(style.Fill), style.Gap(6), style.Padding(10, 0, 0, 0)).Children(func() {
			fieldLabel("网盘画质偏好")
			ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(8)).Children(func() {
				for i, label := range qualityLabels {
					chip(label, s.settings.quality == i).OnClick(s.action(func() {
						if s.settings.quality != i {
							s.settings.quality = i
							s.saveSetting(app.SettingPlaybackQuality, qualityValues[i])
						}
					}))
				}
			})
		})
	})
}

func (s *shell) disclaimerBlock() {
	ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(32, 20, 0, 20), style.Gap(12)).Children(func() {
		ui.Text("免责声明").Style(style.FontSize(20), style.FontWeight(style.Bold), style.TextColor(colText))
		ui.Text(disclaimerText).Style(style.Width(style.Fill), style.FontSize(12), style.FixedLineHeight(21), style.TextColor(colMuted), style.TextAlign(style.Center))
		ui.Text(disclaimerPrivacy).Style(style.Width(style.Fill), style.FontSize(12), style.FixedLineHeight(21), style.TextColor(colMuted), style.TextAlign(style.Center))
	})
}

// doviRestoreEnabled reads the P5 restore switch (default on).
// First call per process consumes a leftover crash marker: if the
// previous launch died inside the gpu-next P5 channel, restore is
// turned off and saved, so playback stays safe until the user
// re-enables it in settings.
var doviMarkerOnce sync.Once

func (s *shell) doviRestoreEnabled() bool {
	enabled := true
	if s.svc != nil {
		_, _ = s.svc.GetSetting(settingDoviRestore, &enabled)
	}
	doviMarkerOnce.Do(func() {
		if doviMarkerCrashed() && enabled {
			enabled = false
			s.saveSetting(settingDoviRestore, false)
			s.settings.doviRestore = false
			s.settings.notice = "上次杜比还原播放闪退，已自动关闭，可在设置里重新打开"
		}
	})
	return enabled
}
