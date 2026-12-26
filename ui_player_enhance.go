// Playback enhancements （播放设置）: rate, audio/subtitle track
// selection (mpv in-file tracks, Emby/Jellyfin external subtitles and
// transcode audio re-negotiation), dual subtitles, subtitle style,
// chapters with skip-intro/outro, and ASSRT online subtitles with the
// user's own token (docs/subtitle.md). PiP and danmaku already exist;
// danmaku speed/area rows live with the other danmaku settings.
package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	mpv "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/subtitle"
)

type subtitlePrefs struct {
	Scale float64
	Color string
	Pos   int
	Delay float64
}

func defaultSubtitlePrefs() subtitlePrefs {
	return subtitlePrefs{Scale: 1, Color: "#FFFFFF", Pos: 100}
}

func (s *shell) loadSubtitlePrefs(p *playerState) {
	prefs := defaultSubtitlePrefs()
	if s.svc != nil {
		get := func(key string, out any) { _, _ = s.svc.GetSetting(key, out) }
		get(app.SettingSubtitleScale, &prefs.Scale)
		get(app.SettingSubtitleColor, &prefs.Color)
		get(app.SettingSubtitlePos, &prefs.Pos)
		get(app.SettingSubtitleDelay, &prefs.Delay)
		get(app.SettingSubtitleASSRTToken, &p.assrtToken)
	}
	if prefs.Scale < 0.5 || prefs.Scale > 2.5 {
		prefs.Scale = 1
	}
	if prefs.Color == "" {
		prefs.Color = "#FFFFFF"
	}
	if prefs.Pos < 0 || prefs.Pos > 150 {
		prefs.Pos = 100
	}
	p.subPrefs = prefs
	p.subQuery = p.title
}

// applySubtitleStyle pushes the style prefs into mpv; the system
// fallback player has no track/style API and is left alone.
func (p *playerState) applySubtitleStyle() {
	v := p.mpv()
	if v == nil {
		return
	}
	_ = v.SetSubtitleScale(p.subPrefs.Scale)
	_ = v.SetSubtitlePos(p.subPrefs.Pos)
	_ = v.SetSubtitleDelay(time.Duration(p.subPrefs.Delay * float64(time.Second)))
	_ = v.SetPropertyString("sub-color", p.subPrefs.Color)
	_ = v.SetPropertyString("secondary-sub-color", p.subPrefs.Color)
}

func (p *playerState) mpv() *mpvVideo {
	v, _ := p.player.(*mpvVideo)
	return v
}

func trackLabel(t mpv.Track) string {
	name := strings.TrimSpace(t.Title)
	if name == "" {
		name = strings.TrimSpace(t.Lang)
	}
	if name == "" {
		name = fmt.Sprintf("轨道 %d", t.ID)
	}
	var notes []string
	if t.Lang != "" && !strings.Contains(name, t.Lang) {
		notes = append(notes, t.Lang)
	}
	if t.Codec != "" {
		notes = append(notes, t.Codec)
	}
	if t.Channels > 0 {
		notes = append(notes, fmt.Sprintf("%d声道", t.Channels))
	}
	if t.External {
		notes = append(notes, "外挂")
	}
	if t.Forced {
		notes = append(notes, "强制")
	}
	if len(notes) > 0 {
		name += "（" + strings.Join(notes, " · ") + "）"
	}
	return name
}

func serverTrackLabel(t mediaserver.StreamTrack) string {
	name := strings.TrimSpace(t.Title)
	if name == "" {
		name = strings.TrimSpace(t.Language)
	}
	if name == "" {
		name = fmt.Sprintf("轨道 %d", t.Index)
	}
	var notes []string
	if t.Codec != "" {
		notes = append(notes, t.Codec)
	}
	if t.External {
		notes = append(notes, "外挂")
	}
	if t.Default {
		notes = append(notes, "默认")
	}
	if len(notes) > 0 {
		name += "（" + strings.Join(notes, " · ") + "）"
	}
	return name
}

func (p *playerState) serverTracks(kind string) []mediaserver.StreamTrack {
	if p.opened == nil {
		return nil
	}
	var out []mediaserver.StreamTrack
	for _, t := range p.opened.MediaTracks {
		if t.Kind == kind {
			out = append(out, t)
		}
	}
	return out
}

// switchMediaVersion re-opens the item pinned to another media
// source version （资源版本）, keeping the position.
func (s *shell) switchMediaVersion(p *playerState, sourceID string) {
	pos := p.vp.Position.Seconds()
	if !p.canRecordPosition() {
		pos = p.startPos
	}
	p.mediaSourceID = sourceID
	p.mediaAudioIndex = -1
	p.extSubLoaded = nil
	s.teardownEngine(p)
	p.startPos = pos
	s.openEpisode(p, true)
}

// versionLabel names a media source version for menus: the server
// name when readable, else its position (mirrors the detail page).
func versionLabel(src mediaserver.MediaSourceInfo, index int) string {
	if name := strings.TrimSpace(src.Name); name != "" && len([]rune(name)) <= 24 {
		return name
	}
	return fmt.Sprintf("版本 %d", index+1)
}

// versionMeta is the playlist/menu meta line for a version:
// 2160P · 24FPS · HDR · 82.13G, skipping whatever the server
// did not report.
func versionMeta(src mediaserver.MediaSourceInfo) string {
	var parts []string
	for _, st := range src.Streams {
		if st.Kind != "video" {
			continue
		}
		if st.Height > 0 {
			parts = append(parts, fmt.Sprintf("%dP", st.Height))
		}
		if st.FrameRate > 0 {
			parts = append(parts, fmt.Sprintf("%dFPS", int(st.FrameRate+0.5)))
		}
		if st.VideoRange != "" && !strings.EqualFold(st.VideoRange, "SDR") {
			parts = append(parts, st.VideoRange)
		}
		if st.Codec != "" {
			parts = append(parts, strings.ToUpper(st.Codec))
		}
		break
	}
	if src.Container != "" {
		parts = append(parts, strings.ToUpper(src.Container))
	}
	if src.SizeBytes > 0 {
		parts = append(parts, formatVersionSize(src.SizeBytes))
	}
	return strings.Join(parts, " · ")
}

func formatVersionSize(n int64) string {
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%.2fG", float64(n)/1e9)
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1e6)
	default:
		return fmt.Sprintf("%dK", n/1000)
	}
}

// switchDecodeMode applies 硬解/软解 during playback: mpv switches
// hwdec in place (SetHWDec re-inits the decoder chain, position
// kept); the choice persists as the decode preference. Auto is a
// settings-page choice; the menu mirrors SenPlayer's HW/SW pair,
// with auto shown checked as HW (its platform default is hardware).
func (s *shell) switchDecodeMode(p *playerState, mode decodeMode) {
	p.decodeMode = mode
	p.softFallbackUsed = mode == decodeSoftware
	s.saveSetting(settingDecodeMode, string(mode))
	if v := p.mpv(); v != nil {
		if v.dv.active && mode != decodeSoftware {
			// The user explicitly chose hardware decoding; that ends
			// the P5 renderer (zero-copy frames cannot be reshaped).
			v.dv.active = false
			v.dv.checked = true
			if runtime.GOOS == "android" {
				_ = v.SetPropertyString("vo", "gpu")
			}
			_ = v.SetPropertyString("tone-mapping", "auto")
		}
		v.dvMode = mode
		_ = v.SetHWDec(mode.currentHWDecMode())
	}
	p.streamInfoLabel = ""
}

// switchServerAudio re-negotiates a transcode/remux for another audio
// stream index, keeping the position. Direct play never lands here:
// mpv switches audio inside the file.
func (s *shell) switchServerAudio(p *playerState, index int) {
	pos := p.vp.Position.Seconds()
	if !p.canRecordPosition() {
		pos = p.startPos
	}
	p.mediaAudioIndex = index
	p.extSubLoaded = nil
	s.teardownEngine(p)
	p.startPos = pos
	s.openEpisode(p, true)
}

type playerChapter struct {
	Title string
	Start time.Duration
}

// chapters prefers mpv's in-file chapters and falls back to the
// media server's chapter/intro markers (a transcode loses the former).
func (p *playerState) chapters() []playerChapter {
	if v := p.mpv(); v != nil {
		if chs := v.Chapters(); len(chs) > 0 {
			out := make([]playerChapter, 0, len(chs))
			for _, ch := range chs {
				out = append(out, playerChapter{Title: ch.Title, Start: ch.Start})
			}
			return out
		}
	}
	if p.opened == nil {
		return nil
	}
	out := make([]playerChapter, 0, len(p.opened.MediaChapters))
	for _, ch := range p.opened.MediaChapters {
		title := ch.Title
		if title == "" {
			title = ch.MarkerType
		}
		out = append(out, playerChapter{Title: title, Start: time.Duration(ch.StartSeconds * float64(time.Second))})
	}
	return out
}

// skipChapterTarget reports a 跳过片头/片尾 button when the position
// sits inside a chapter whose title/marker names an intro or credits
// segment, targeting the next chapter's start.
func skipChapterTarget(chapters []playerChapter, pos time.Duration) (label string, target time.Duration, ok bool) {
	for i, ch := range chapters {
		if pos < ch.Start {
			break
		}
		if i+1 >= len(chapters) || pos >= chapters[i+1].Start {
			continue
		}
		lower := strings.ToLower(ch.Title)
		switch {
		case strings.Contains(lower, "intro") || strings.Contains(lower, "opening") ||
			strings.Contains(ch.Title, "片头") || strings.Contains(ch.Title, "序章"):
			return "跳过片头", chapters[i+1].Start, true
		case strings.Contains(lower, "credits") || strings.Contains(lower, "ending") ||
			strings.Contains(lower, "outro") || strings.Contains(ch.Title, "片尾"):
			return "跳过片尾", chapters[i+1].Start, true
		}
	}
	return "", 0, false
}

// subtitleScore ranks a subtitle track for auto-selection:
// remembered language first, then Simplified Chinese, Chinese,
// Traditional, the default track, then anything. Forced tracks
// (signs only) rank last.
func subtitleScore(lang, title string, isDefault, forced bool, prefLang string) int {
	text := strings.ToLower(lang + " " + title)
	langLower := strings.ToLower(strings.TrimSpace(lang))
	score := 0
	switch {
	case prefLang != "" && strings.EqualFold(lang, prefLang):
		score = 100
	case langLower == "chs" || langLower == "sc" || strings.HasPrefix(langLower, "zh-cn") ||
		strings.HasPrefix(langLower, "zh-hans") || strings.Contains(text, "简体") ||
		strings.Contains(text, "简中") || strings.Contains(text, "simplified"):
		score = 90
	case langLower == "cht" || langLower == "tc" || strings.HasPrefix(langLower, "zh-tw") ||
		strings.HasPrefix(langLower, "zh-hant") || strings.Contains(text, "繁体") ||
		strings.Contains(text, "繁中") || strings.Contains(text, "traditional"):
		score = 70
	case strings.HasPrefix(langLower, "zh") || langLower == "chi" || langLower == "zho" ||
		strings.Contains(text, "中文") || strings.Contains(text, "chinese") ||
		strings.Contains(text, "国语"):
		score = 80
	case isDefault:
		score = 60
	default:
		score = 10
	}
	if forced {
		score -= 50
	}
	return score
}

// maybeAutoSubtitle turns subtitles on by default once tracks are
// known: best in-file track by subtitleScore, else the best
// external server subtitle. sid=no in the mpv options keeps this
// the single selection point, so the setting can turn it off.
func (s *shell) maybeAutoSubtitle(p *playerState) {
	if p.presetSubOff {
		p.subAutoDone = true
		return
	}
	if p.subAutoDone || (!p.autoSubtitle && !p.presetSubPicked) || p.live {
		return
	}
	v := p.mpv()
	if v == nil {
		return
	}
	snap := v.Snapshot()
	bestID, bestScore := int64(0), -1
	for _, t := range snap.Tracks {
		if t.Type != mpv.TrackSub {
			continue
		}
		score := subtitleScore(t.Lang, t.Title, t.Default, t.Forced, p.subPrefLang)
		if p.presetSubPicked && t.Lang == p.presetSubLang && t.Title == p.presetSubTitle {
			score += 1000
		}
		if score > bestScore {
			bestID, bestScore = t.ID, score
		}
	}
	if bestID > 0 {
		p.subAutoDone = true
		if snap.SubTrackID != bestID {
			_ = v.SelectSubtitleTrack(bestID)
		}
		return
	}
	// No in-file subtitles: auto-load the best external server one.
	var best *mediaserver.StreamTrack
	bestScore = -1
	for _, t := range p.serverTracks("subtitle") {
		if !t.External || t.DeliveryURL == "" || p.extSubLoaded[t.Index] {
			continue
		}
		score := subtitleScore(t.Language, t.Title, t.Default, t.Forced, p.subPrefLang)
		if p.presetSubPicked && t.Index == p.presetSubIndex {
			score += 1000
		}
		if score > bestScore {
			track := t
			best, bestScore = &track, score
		}
	}
	if best != nil {
		p.subAutoDone = true
		s.loadExternalSubtitle(p, *best)
		return
	}
	if snap.Duration > 0 {
		p.subAutoDone = true // genuinely no subtitles
	}
}

// rememberSubtitleChoice persists a manual subtitle decision
// globally: choosing a track remembers its language and re-enables
// auto subtitles; closing them turns auto subtitles off.
func (s *shell) rememberSubtitleChoice(p *playerState, lang string, on bool) {
	p.autoSubtitle = on
	s.saveSetting(settingAutoSubtitle, on)
	if on && lang != "" {
		p.subPrefLang = lang
		s.saveSetting(settingSubPrefLang, lang)
	}
}

// maybeAutoSkip implements 片头片尾 auto-skip: with the toggle on,
// entering an intro/credits chapter seeks to its end once; a fixed
// intro length (when set and no chapter markers cover the start)
// seeks past it once at the beginning. Manual button stays as-is.
func (s *shell) maybeAutoSkip(p *playerState, pos time.Duration) {
	if p.live || p.player == nil || p.seekDragging {
		return
	}
	if p.autoSkipIntro {
		if _, target, ok := skipChapterTarget(p.chapters(), pos); ok && target != p.autoSkippedTo {
			p.autoSkippedTo = target
			p.seekPlayback(p.player, target)
			return
		}
	}
	if p.introSkipSecs > 0 && !p.introSkipDone {
		intro := time.Duration(p.introSkipSecs * float64(time.Second))
		if pos < intro && p.startPos < p.introSkipSecs {
			// Only from a fresh start, never yank a resumed viewer.
			if pos < 5*time.Second {
				p.introSkipDone = true
				p.seekPlayback(p.player, intro)
			}
		} else {
			p.introSkipDone = true
		}
	}
}

// skipChapterButton overlays the skip button while inside an
// intro/credits chapter, independent of the transport controls.
func (s *shell) skipChapterButton(p *playerState) {
	if p.live || p.player == nil || p.locked {
		return
	}
	c := ui.Current()
	tick := ui.NewSignal(struct{}{})
	ui.Dynamic(func() {
		tick.Get()
		if p.vp.Playing {
			ui.OnCleanup(c.After(time.Second, tick.Notify))
		}
		label, target, ok := skipChapterTarget(p.chapters(), time.Duration(p.seekPos*float64(time.Second)))
		if !ok {
			return
		}
		btn := ui.Text(label+" ›").Style(style.Position(style.Absolute), style.Right(16), style.Bottom(84),
			style.FontSize(13), style.FontWeight(style.Bold), style.TextColor(colText),
			style.Background(colPlayerControl), style.BorderWidth(1), style.BorderColor(colGlassBrd12),
			style.Radius(999), style.Padding(8, 14)).Role(ui.RoleButton).Label(label)
		btn.OnClick(s.action(func() {
			if p.player != nil {
				p.seekPlayback(p.player, target)
				p.controlsUntil = time.Now().Add(4 * time.Second)
			}
		}))
	})
}

func enhanceSection(title string) {
	ui.Text(title).Style(style.FontSize(12), style.TextColor(colMuted), style.Padding(10, 0, 2, 0))
}

func enhanceNote(text string) {
	ui.Text(text).Style(style.FontSize(12), style.TextColor(colMuted), style.Padding(4, 0))
}

// enhanceBody is the 播放设置 panel: versions, decode, order,
// intro/outro, rate, audio, subtitles (primary, secondary/dual,
// style, online), chapters.
func (s *shell) enhanceBody(p *playerState) {
	if p.opened != nil && len(p.opened.MediaVersions) > 1 {
		enhanceSection("资源版本")
		for i, src := range p.opened.MediaVersions {
			src := src
			selected := src.ID == p.opened.MediaSourceID
			optRow(versionLabel(src, i), versionMeta(src), selected).OnClick(s.action(func() {
				if !selected {
					s.switchMediaVersion(p, src.ID)
				}
			}))
		}
	}

	enhanceSection("解码方式")
	if p.mpv() == nil {
		enhanceNote("当前为系统播放器（系统硬解），切换解码需 mpv 引擎")
	} else {
		optRow("硬解码（HW/GPU）", "", p.decodeMode != decodeSoftware).OnClick(s.action(func() {
			s.switchDecodeMode(p, decodeHardware)
		}))
		optRow("软解码（SW/CPU）", "", p.decodeMode == decodeSoftware).OnClick(s.action(func() {
			s.switchDecodeMode(p, decodeSoftware)
		}))
	}

	enhanceSection("顺序播放")
	s.switchOptRow("播完自动下一集", &p.autoNext, func(on bool) {
		s.saveSetting(settingAutoNext, on)
	})

	enhanceSection("片头片尾")
	s.switchOptRow("自动跳过片头片尾", &p.autoSkipIntro, func(on bool) {
		s.saveSetting(settingAutoSkipIntro, on)
	})
	enhanceNote("按章节/片头标记自动跳；无标记时可用固定片头时长")
	introValues := []float64{0, 30, 60, 90, 120}
	introIdx := 0
	for i, v := range introValues {
		if v == p.introSkipSecs {
			introIdx = i
		}
	}
	s.danmakuSegmentedRow("片头时长", []string{"关", "30秒", "60秒", "90秒", "120秒"}, introIdx, func(i int) {
		p.introSkipSecs = introValues[i]
		p.introSkipDone = false
		s.saveSetting(settingIntroSkipSecs, p.introSkipSecs)
	})

	rates := []float64{0.5, 0.75, 1, 1.25, 1.5, 2}
	labels := make([]string, len(rates))
	rateIdx := 2
	for i, r := range rates {
		labels[i] = playerRateText(r)
		if r == p.rate {
			rateIdx = i
		}
	}
	enhanceSection("倍速")
	s.danmakuSegmentedRow("播放速度", labels, rateIdx, func(i int) {
		p.applyPlaybackRate(rates[i])
	})

	v := p.mpv()
	var snap mpv.Snapshot
	if v != nil {
		snap = v.Snapshot()
	}
	var audio, subs []mpv.Track
	for _, t := range snap.Tracks {
		switch t.Type {
		case mpv.TrackAudio:
			audio = append(audio, t)
		case mpv.TrackSub:
			subs = append(subs, t)
		}
	}

	enhanceSection("音轨")
	switch {
	case v == nil:
		enhanceNote("当前为系统播放器，不支持切换音轨")
	case len(audio) > 1:
		for _, t := range audio {
			t := t
			optRow(trackLabel(t), "", t.ID == snap.AudioTrackID).OnClick(s.action(func() {
				_ = v.SelectAudioTrack(t.ID)
			}))
		}
	case len(p.serverTracks("audio")) > 1:
		// Transcode/remux carries one audio; switching re-negotiates.
		enhanceNote("服务器转码播放，切换音轨将重新加载（保持进度）")
		for _, t := range p.serverTracks("audio") {
			t := t
			selected := t.Index == p.mediaAudioIndex || (p.mediaAudioIndex < 0 && t.Default)
			optRow(serverTrackLabel(t), "", selected).OnClick(s.action(func() {
				if !selected {
					s.switchServerAudio(p, t.Index)
				}
			}))
		}
	default:
		enhanceNote("当前条目只有一条音轨")
	}

	enhanceSection("字幕")
	s.switchOptRow("自动开启字幕", &p.autoSubtitle, func(on bool) {
		s.saveSetting(settingAutoSubtitle, on)
		if on {
			p.subAutoDone = false
			s.maybeAutoSubtitle(p)
		}
	})
	if v == nil {
		enhanceNote("当前为系统播放器，不支持字幕选择")
	} else {
		optRow("关闭字幕", "", snap.SubTrackID <= 0).OnClick(s.action(func() {
			_ = v.DisableSubtitleTrack()
			s.rememberSubtitleChoice(p, "", false)
		}))
		for _, t := range subs {
			t := t
			optRow(trackLabel(t), "", t.ID == snap.SubTrackID).OnClick(s.action(func() {
				_ = v.SelectSubtitleTrack(t.ID)
				s.rememberSubtitleChoice(p, t.Lang, true)
			}))
		}
		for _, t := range p.serverTracks("subtitle") {
			if !t.External || t.DeliveryURL == "" || p.extSubLoaded[t.Index] {
				continue
			}
			t := t
			optRow(serverTrackLabel(t), "服务器外挂", false).OnClick(s.action(func() {
				s.loadExternalSubtitle(p, t)
				s.rememberSubtitleChoice(p, t.Language, true)
			}))
		}
		if len(subs) == 0 && len(p.serverTracks("subtitle")) == 0 {
			enhanceNote("当前条目没有内封/外挂字幕，可用下方在线字幕")
		}

		enhanceSection("副字幕（双字幕）")
		optRow("关闭副字幕", "", snap.SecondarySubTrackID <= 0).OnClick(s.action(func() {
			_ = v.DisableSecondarySubtitleTrack()
		}))
		for _, t := range subs {
			if t.ID == snap.SubTrackID {
				continue
			}
			t := t
			optRow(trackLabel(t), "", t.ID == snap.SecondarySubTrackID).OnClick(s.action(func() {
				_ = v.SelectSecondarySubtitleTrack(t.ID)
			}))
		}
		if len(subs) < 2 {
			enhanceNote("需要至少两条字幕轨才能双字幕同显")
		}
		s.subtitleStyleRows(p)
		s.onlineSubtitleRows(p)
	}

	enhanceSection("弹幕样式")
	s.danmakuDensityRow(p)
	s.danmakuSizeRow(p)
	s.danmakuSpeedRow(p)
	s.danmakuAreaRow(p)
	s.danmakuOpacityRow(p)

	enhanceSection("章节 / 跳片头片尾")
	chs := p.chapters()
	if len(chs) == 0 {
		enhanceNote("无章节/片头标记数据，用快进/快退代替")
		ui.Row().Style(style.Gap(8), style.Padding(4, 0)).Children(func() {
			danmakuUseButton("快退10秒", false).OnClick(s.action(func() { s.nudgePlayback(p, -playerNudgeStep) }))
			danmakuUseButton("快进10秒", false).OnClick(s.action(func() { s.nudgePlayback(p, playerNudgeStep) }))
			danmakuUseButton("快进90秒", false).OnClick(s.action(func() { s.nudgePlayback(p, 90*time.Second) }))
		})
	} else {
		for _, ch := range chs {
			ch := ch
			title := ch.Title
			if title == "" {
				title = "章节"
			}
			optRow(title, formatClock(ch.Start), false).OnClick(s.action(func() {
				if p.player != nil {
					p.seekPlayback(p.player, ch.Start)
				}
			}))
		}
	}
}

func (s *shell) loadExternalSubtitle(p *playerState, t mediaserver.StreamTrack) {
	v := p.mpv()
	if v == nil {
		return
	}
	p.subStatus = "正在加载外挂字幕…"
	go logging.Guard("loadExternalSubtitle", func() {
		err := v.AddSubtitleFile(t.DeliveryURL, mpv.SubtitleSelect)
		s.update(func() {
			if s.player != p {
				return
			}
			if err != nil {
				p.subStatus = "外挂字幕加载失败"
				return
			}
			if p.extSubLoaded == nil {
				p.extSubLoaded = map[int]bool{}
			}
			p.extSubLoaded[t.Index] = true
			p.subStatus = "已加载外挂字幕"
			p.applySubtitleStyle()
		})
	})
}

func (s *shell) subtitleStyleRows(p *playerState) {
	enhanceSection("字幕样式")
	scales := []float64{0.8, 1, 1.25, 1.5}
	scaleIdx := 1
	for i, sc := range scales {
		if sc == p.subPrefs.Scale {
			scaleIdx = i
		}
	}
	s.danmakuSegmentedRow("大小", []string{"小", "中", "大", "特大"}, scaleIdx, func(i int) {
		p.subPrefs.Scale = scales[i]
		s.saveSetting(app.SettingSubtitleScale, p.subPrefs.Scale)
		p.applySubtitleStyle()
	})
	colors := []string{"#FFFFFF", "#FFE600", "#00E5FF", "#69F0AE"}
	colorIdx := 0
	for i, c := range colors {
		if c == p.subPrefs.Color {
			colorIdx = i
		}
	}
	s.danmakuSegmentedRow("颜色", []string{"白", "黄", "青", "绿"}, colorIdx, func(i int) {
		p.subPrefs.Color = colors[i]
		s.saveSetting(app.SettingSubtitleColor, p.subPrefs.Color)
		p.applySubtitleStyle()
	})
	positions := []int{100, 88, 15}
	posIdx := 0
	for i, pos := range positions {
		if pos == p.subPrefs.Pos {
			posIdx = i
		}
	}
	s.danmakuSegmentedRow("位置", []string{"底部", "偏上", "顶部"}, posIdx, func(i int) {
		p.subPrefs.Pos = positions[i]
		s.saveSetting(app.SettingSubtitlePos, p.subPrefs.Pos)
		p.applySubtitleStyle()
	})
	ui.Row().Style(style.Width(style.Fill), style.Padding(6, 0), style.Align(style.Center), style.Gap(8)).Children(func() {
		ui.Text("时间偏移").Style(style.FontSize(12.5), style.TextColor(colMuted))
		ui.Box().Style(style.Grow(1), style.Basis(0))
		danmakuUseButton("-0.5s", false).OnClick(s.action(func() { s.nudgeSubtitleDelay(p, -0.5) }))
		ui.Text(fmt.Sprintf("%+.1fs", p.subPrefs.Delay)).Style(style.FontSize(12.5), style.TextColor(colText), style.Width(52), style.TextAlign(style.Center))
		danmakuUseButton("+0.5s", false).OnClick(s.action(func() { s.nudgeSubtitleDelay(p, 0.5) }))
	})
}

func (s *shell) nudgeSubtitleDelay(p *playerState, delta float64) {
	p.subPrefs.Delay = min(max(p.subPrefs.Delay+delta, -30), 30)
	s.saveSetting(app.SettingSubtitleDelay, p.subPrefs.Delay)
	p.applySubtitleStyle()
}

// onlineSubtitleRows is ASSRT keyword search with the user's own
// token (docs/subtitle.md). Shooter hash matching needs a local file
// and is not available for streamed playback.
func (s *shell) onlineSubtitleRows(p *playerState) {
	enhanceSection("在线字幕（ASSRT，需自填 Token）")
	ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center)).Children(func() {
		textInput(&p.assrtToken).Placeholder("ASSRT Token（仅存本机）").
			Style(style.FontSize(12.5), style.Background(style.RGBA(255, 255, 255, 0.07)), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.12)), style.Radius(999), style.Padding(8, 14), style.Grow(1), style.Basis(0), style.MinWidth(0)).Label("ASSRT Token")
		danmakuUseButton("保存", false).OnClick(s.action(func() {
			p.assrtToken = strings.TrimSpace(p.assrtToken)
			s.saveSetting(app.SettingSubtitleASSRTToken, p.assrtToken)
			p.subStatus = "Token 已保存到本机"
		}))
	})
	ui.Row().Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center), style.Padding(6, 0, 0, 0)).Children(func() {
		submit := s.action(func() { s.searchOnlineSubtitle(p) })
		textInput(&p.subQuery).OnSubmit(submit).Keyboard(ui.KeyboardSearch).ReturnKey(ui.ReturnSearch).
			Placeholder("片名关键词").Style(style.FontSize(12.5), style.Background(style.RGBA(255, 255, 255, 0.07)), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.12)), style.Radius(999), style.Padding(8, 14), style.Grow(1), style.Basis(0), style.MinWidth(0)).Label("字幕片名")
		danmakuUseButton("搜索", p.subBusy).OnClick(submit)
	})
	if p.subStatus != "" {
		enhanceNote(p.subStatus)
	}
	for _, cand := range p.subCandidates {
		cand := cand
		note := cand.Lang
		if cand.Format != "" {
			note = strings.TrimSpace(note + " " + cand.Format)
		}
		optRow(cand.Title, note, false).OnClick(s.action(func() {
			s.loadOnlineSubtitle(p, cand)
		}))
	}
}

func (s *shell) searchOnlineSubtitle(p *playerState) {
	if p.subBusy {
		return
	}
	if strings.TrimSpace(p.assrtToken) == "" {
		p.subStatus = "先填写并保存自己的 ASSRT Token"
		return
	}
	p.subBusy = true
	p.subStatus = "正在搜索在线字幕…"
	token, query := p.assrtToken, p.subQuery
	go logging.Guard("searchOnlineSubtitle", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cands, err := subtitle.NewClient(token).SearchASSRT(ctx, query)
		s.update(func() {
			if s.player != p {
				return
			}
			p.subBusy = false
			if err != nil {
				p.subStatus = "搜索失败：" + err.Error()
				return
			}
			p.subCandidates = cands
			if len(cands) == 0 {
				p.subStatus = "未找到匹配的在线字幕，试试精简关键词"
			} else {
				p.subStatus = fmt.Sprintf("找到 %d 条，点击下载加载", len(cands))
			}
		})
	})
}

func (s *shell) loadOnlineSubtitle(p *playerState, cand subtitle.Candidate) {
	v := p.mpv()
	if v == nil || p.subBusy {
		return
	}
	p.subBusy = true
	p.subStatus = "正在下载字幕…"
	token := p.assrtToken
	go logging.Guard("loadOnlineSubtitle", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		dir := filepath.Join(os.TempDir(), "xiaomu-subtitles")
		path, err := subtitle.NewClient(token).Download(ctx, cand, dir)
		if err == nil {
			err = v.AddSubtitleFile(path, mpv.SubtitleSelect)
		}
		s.update(func() {
			if s.player != p {
				return
			}
			p.subBusy = false
			if err != nil {
				p.subStatus = "字幕加载失败：" + err.Error()
				return
			}
			p.subStatus = "已加载在线字幕：" + cand.Title
			p.applySubtitleStyle()
		})
	})
}

// portraitEnhance is the 播放设置 panel below the portrait stage.
func (s *shell) portraitEnhance(p *playerState) {
	c := ui.Current()
	insets := c.SafeArea().Peek()
	right, left := insets.Right, insets.Left
	ui.Column().Key("portrait-enhance").Style(style.Width(style.Fill), style.Margin(10, 0, 0, 0), style.BorderColor(colLineSoft), style.Padding(8, 16+right, 12, 16+left), style.Gap(6), style.BorderWidth(1, 0, 0, 0)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Text("播放设置").Style(style.FontSize(14), style.FontWeight(style.Bold), style.TextColor(colText), style.Grow(1), style.Basis(0))
			close := ui.Column().Style(style.Width(30), style.Height(30), style.Align(style.Center), style.Justify(style.Center), style.Background(style.RGBA(10, 14, 26, 0.56)), style.BorderWidth(1), style.BorderColor(colGlassBrd12), style.Radius(15)).
				Role(ui.RoleButton).Label("关闭播放设置").Focusable()
			close.Children(func() { ui.Text("✕").Style(style.FontSize(13), style.TextColor(colMuted)) })
			close.OnClick(s.action(func() { p.panel = panelNone }))
		})
		s.enhanceBody(p)
	})
}

// danmakuSpeedRow / danmakuAreaRow expose the already-persisted
// danmaku.speed / danmaku.area prefs the overlay consumes.
func (s *shell) danmakuSpeedRow(p *playerState) {
	values := []float64{0.25, 0.5, 1, 1.5}
	idx := 1
	for i, v := range values {
		if v == p.dmPrefs.Speed {
			idx = i
		}
	}
	s.danmakuSegmentedRow("弹幕速度", []string{"慢", "中", "快", "极快"}, idx, func(i int) {
		p.dmPrefs.Speed = values[i]
		s.saveSetting(app.SettingDanmakuSpeed, p.dmPrefs.Speed)
		p.dmLayer.Repaint()
	})
}

func (s *shell) danmakuAreaRow(p *playerState) {
	values := []float64{0.25, 0.5, 0.75, 1}
	idx := 1
	for i, v := range values {
		if v == p.dmPrefs.Area {
			idx = i
		}
	}
	s.danmakuSegmentedRow("显示区域", []string{"1/4", "半屏", "3/4", "全屏"}, idx, func(i int) {
		p.dmPrefs.Area = values[i]
		s.saveSetting(app.SettingDanmakuArea, p.dmPrefs.Area)
		p.dmLayer.Repaint()
	})
}
