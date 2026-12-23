// Pure view-model helpers for the home page: card assembly, empty
// states and human failure wording. ui_home.go renders the cards.
package main

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/danmaku"
	"github.com/arixbit/xiaomu-mobile/internal/iptv"
	"github.com/arixbit/xiaomu-mobile/internal/jarspider"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// progressFraction is the watched fraction in [0,1]; 0 when the
// duration is unknown (the bar then renders empty, like the
// desktop's Duration>0 guard).
func progressFraction(position, duration float64) float64 {
	if duration <= 0 || position <= 0 {
		return 0
	}
	if position >= duration {
		return 1
	}
	return position / duration
}

// cwCard is one continue-watching card (prototype final rules: 16:9
// still on top, title / episode / progress bar below, no percentage
// text). The identity fields reopen the exact site/episode on tap.
type cwCard struct {
	Title    string
	Episode  string // "看到第3集" style, "" when unknown
	Pic      string
	Frame    ui.ImageSource
	Progress float64

	Kind        string
	ConfigID    int64
	SiteKey     string
	MediaUser   string
	EntryKey    string
	VideoID     string
	Line        string
	EpisodeName string
	Position    float64
	Duration    float64
	UpdatedAt   int64
}

func cwCards(history []store.History) []cwCard {
	cards := make([]cwCard, 0, len(history))
	for _, h := range history {
		var frame ui.ImageSource
		if len(h.Thumbnail) > 0 {
			frame, _ = decodePoster(h.Thumbnail, 450)
		}
		cards = append(cards, cwCard{
			Title:       h.Name,
			Episode:     episodeLine(h.Episode),
			Pic:         h.Pic,
			Frame:       frame,
			Progress:    progressFraction(h.Position, h.Duration),
			Kind:        h.Kind,
			ConfigID:    h.ConfigID,
			SiteKey:     h.SiteKey,
			MediaUser:   h.MediaUser,
			EntryKey:    h.EntryKey,
			VideoID:     h.VideoID,
			Line:        h.Line,
			EpisodeName: h.Episode,
			Position:    h.Position,
			Duration:    h.Duration,
			UpdatedAt:   h.UpdatedAt,
		})
	}
	return cards
}

// episodeLine renders the resume episode the way the prototype does
// ("看到第3集"). Site episode names arrive in many shapes ("第3集",
// "03", "EP3"); a bare number gets the 第…集 frame, anything else is
// shown as-is after 看到.
func episodeLine(episode string) string {
	ep := strings.TrimSpace(episode)
	if ep == "" {
		return ""
	}
	if isAllDigits(ep) {
		return "看到第" + strings.TrimLeft(ep, "0") + "集"
	}
	return "看到" + ep
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// showContinueSection: an empty resume list hides the whole section.
func showContinueSection(cards []cwCard) bool { return len(cards) > 0 }

// ("123ms"); unknown (0) renders nothing.
func latencyText(d time.Duration) string {
	if d <= 0 {
		return ""
	}
	return fmt.Sprintf("%dms", d.Milliseconds())
}

// failureText turns the six frozen error classes into one human
// sentence for the page. The original error text is kept out of the
// UI (it stays in the log via the aggregation layer).
var failureClassTexts = map[library.Class]string{
	library.ClassTimeout:     "这个源响应超时，换个源试试",
	library.ClassNetwork:     "连不上这个源，检查网络或换个源",
	library.ClassParse:       "这个源返回的内容看不懂，可能已失效",
	library.ClassUnsupported: "这个源的类型暂时不支持",
	library.ClassAuth:        "这个源需要先登录",
	library.ClassPlatform:    "这个源在这个系统上用不了",
}

const (
	jarUntrustedText         = "此 JAR 源未授权，无法播放"
	jarNativeLibraryText     = "此 JAR 的原生库加载失败，请换一个源"
	jarUnsupportedSpiderText = "此 JAR 缺少依赖或插件不兼容，请换一个源"
)

func jarFailureText(err error) string {
	switch {
	case errors.Is(err, jarspider.ErrUntrusted):
		return jarUntrustedText
	case errors.Is(err, jarspider.ErrNativeLibrary):
		return jarNativeLibraryText
	case errors.Is(err, jarspider.ErrUnsupportedSpider):
		return jarUnsupportedSpiderText
	default:
		return ""
	}
}

func failureText(f *library.Failure) string {
	if f == nil {
		return ""
	}
	if msg := jarFailureText(f.Err); msg != "" {
		return msg
	}
	if msg, ok := failureClassTexts[f.Class]; ok {
		return msg
	}
	return "这个源没返回结果"
}

// liveChannelRow is one channel line in a group. Streams carries
// the playable addresses for the player page.
type liveChannelRow struct {
	Name       string
	Logo       string
	SourceName string
	SourceID   int64
	Group      string
	Favorite   bool
	Streams    []iptv.Stream
}

type liveGroupVM struct {
	Name     string
	Channels []liveChannelRow
}

func liveGroupsOf(result app.LiveResult) []liveGroupVM {
	groups := make([]liveGroupVM, 0, len(result.Groups))
	for _, g := range result.Groups {
		vm := liveGroupVM{Name: g.Name}
		for _, ch := range g.Channels {
			vm.Channels = append(vm.Channels, liveChannelRow{
				Name:       ch.Channel.Name,
				Logo:       ch.Channel.Logo,
				SourceName: ch.SourceName,
				SourceID:   ch.SourceID,
				Group:      g.Name,
				Favorite:   ch.Favorite,
				Streams:    ch.Channel.Streams,
			})
		}
		groups = append(groups, vm)
	}
	return groups
}

// liveFailureText is the per-source failure line on the live page.
func liveFailureText(name string) string {
	if strings.TrimSpace(name) == "" {
		name = "直播源"
	}
	return fmt.Sprintf("「%s」没拉到，检查网络后重试", name)
}

// liveChannelCount totals the channels across groups (empty-state
// decisions in the view).
func liveChannelCount(groups []liveGroupVM) int {
	n := 0
	for _, g := range groups {
		n += len(g.Channels)
	}
	return n
}

// --- 设置 ---

// verbatim; anything else gets a plain prefix.
func importErrorText(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if strings.Contains(msg, "没有影视站点") || strings.Contains(msg, "没有直播频道") {
		return msg
	}
	return fmt.Sprintf("导入没成功：%v", err)
}

// panRow is one 网盘账号 line.
type panRow struct {
	Label      string
	StatusText string // 已登录 / 未登录
	ActionText string // 退出 / 登录
	LoggedIn   bool
}

func panRowsOf(states []app.PanProviderState) []panRow {
	rows := make([]panRow, 0, len(states))
	for _, st := range states {
		status, action := "未添加授权", "添加授权"
		if st.LoggedIn {
			status, action = "已添加授权", "移除授权"
		}
		rows = append(rows, panRow{Label: st.Label, StatusText: status, ActionText: action, LoggedIn: st.LoggedIn})
	}
	return rows
}

// Quality preference values follow pan.Credentials.PreferredQuality
// (auto, 4k, 2k, 1080p, original); "" is auto, matching
// playback.New's empty-means-auto contract.
var (
	qualityLabels = []string{"自动", "4K", "2K", "1080p", "原画"}
	qualityValues = []string{"", "4k", "2k", "1080p", "original"}
)

func qualityIndex(value string) int {
	v := strings.ToLower(strings.TrimSpace(value))
	if v == "auto" {
		v = ""
	}
	for i, qv := range qualityValues {
		if qv == v {
			return i
		}
	}
	return 0
}

// Danmaku display defaults mirror the desktop's
// defaultDanmakuPreferences (cmd/xiaomu/danmaku.go).
const (
	danmakuDefaultSize    = 22.0
	danmakuDefaultOpacity = 0.85
)

// densityPctFromValue / densityValueFromPct map between the stored
// three-step density and the settings sheet's 0–100 slider
// (prototype sh-settings). The stored values stay ""/low/high.
func densityPctFromValue(value string) float64 {
	switch value {
	case "low":
		return 20
	case "high":
		return 80
	default:
		return 50
	}
}

func densityValueFromPct(pct float64) string {
	switch {
	case pct < 35:
		return "low"
	case pct > 65:
		return "high"
	default:
		return ""
	}
}

func lineIndexByName(d catalog.Detail, name string) int {
	for i, src := range d.Sources {
		if src.Name == name {
			return i
		}
	}
	return -1
}

// episodeIndexByName finds an episode by exact name, then by equal
// episode number ("第3集" vs "03" vs "EP3" — the desktop's
// same-name/same-number rule for source switching); -1 when absent.
func episodeIndexByName(eps []catalog.Episode, name string) int {
	name = strings.TrimSpace(name)
	if name == "" {
		return -1
	}
	for i, ep := range eps {
		if strings.TrimSpace(ep.Name) == name {
			return i
		}
	}
	season, want := episodeNumbers(name)
	if want <= 0 {
		return -1
	}
	fallback := -1
	for i, ep := range eps {
		s, n := episodeNumbers(ep.Name)
		if n != want {
			continue
		}
		if s == season {
			return i
		}
		if fallback < 0 && (s < 0 || season < 0) {
			fallback = i
		}
	}
	return fallback
}

var seasonEpisodePattern = regexp.MustCompile(`(?i)S([0-9]{1,3})E([0-9]{1,4})`)

func episodeNumberOf(name string) int {
	_, n := episodeNumbers(name)
	return n
}

// Drive filenames often put the year or resolution before S01E02.
// A season of -1 means the source only supplied an episode number.
func episodeNumbers(name string) (season, episode int) {
	if m := seasonEpisodePattern.FindStringSubmatch(name); m != nil {
		season, _ = strconv.Atoi(m[1])
		episode, _ = strconv.Atoi(m[2])
		return season, episode
	}
	n := 0
	seen := false
	for _, r := range name {
		if r >= '0' && r <= '9' {
			n = n*10 + int(r-'0')
			seen = true
			continue
		}
		if seen {
			break
		}
	}
	return -1, n
}

func episodeChipLabel(name string) string {
	label := strings.TrimSpace(name)
	if middle, ok := strings.CutPrefix(label, "第"); ok {
		if number, ok := strings.CutSuffix(middle, "集"); ok {
			number = strings.TrimSpace(number)
			if isEpisodeNumberLabel(number) {
				return number
			}
		}
	}
	return label
}

func isEpisodeNumberLabel(label string) bool {
	return label != "" && strings.Trim(label, "0123456789０１２３４５６７８９零〇一二两三四五六七八九十百千万") == ""
}

func classifiedErrorText(err error, fallback string) string {
	if err == nil {
		return ""
	}
	if msg := jarFailureText(err); msg != "" {
		return msg
	}
	if p, ok := pan.AuthRequiredProvider(err); ok && p.Supported() {
		return "请到「设置 → 网盘账号」检查" + p.Label() + "授权"
	}
	var failure *library.Failure
	if errors.As(err, &failure) {
		return failureText(failure)
	}
	return fallback
}

// detailErrorText is the episode-detail load failure line.
func detailErrorText(err error) string {
	return classifiedErrorText(err, "内容没拉到，检查网络后重试")
}

// --- 播放页 ---

// formatClock renders a playback position ("12:34", "1:02:03").
func formatClock(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	total := int(d.Seconds())
	h, m, s := total/3600, (total%3600)/60, total%60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%d:%02d", m, s)
}

func rateLabel(rate float64) string {
	if rate == 1 {
		return "1.0×"
	}
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.2f", rate), "0"), ".") + "×"
}

// playerErrorText is the player page's open/play failure line.
// Classified source failures reuse the six-class wording; anything
// else (proxy, player engine) gets the plain network line — the
// raw error stays in the log.
func playerErrorText(err error) string {
	var refusal *pan.QuarkPlaybackError
	if errors.As(err, &refusal) {
		return refusal.Error()
	}
	return classifiedErrorText(err, "播放失败，检查网络后重试")
}

// danmakuPrefs is the player page's display-settings snapshot,
// read from the danmaku.* settings keys (desktop defaults:
// size 22, opacity 0.85, speed 0.5, area 0.5, merge repeat on).
// Danmaku is on by default: playback automatically searches by
// title/episode and loads it; the player toggle and the settings
// 自动弹幕 switch turn it off (a stored danmaku.enabled=false is
// honored over this default).
type danmakuPrefs struct {
	Enabled         bool
	Size            float64
	Opacity         float64
	Speed           float64
	Area            float64
	Density         string // "", "low", "high"
	HideTop         bool
	HideBottom      bool
	HideColor       bool
	MergeRepeat     bool
	ProtectSubtitle bool
	Blocked         string
}

func defaultDanmakuPrefs() danmakuPrefs {
	return danmakuPrefs{Enabled: true, Size: danmakuDefaultSize, Opacity: danmakuDefaultOpacity, Speed: 0.5, Area: 0.5, MergeRepeat: true}
}

// normalized clamps the prefs to the desktop's accepted ranges
// (cmd/xiaomu danmakuPreferences.normalized).
func (p danmakuPrefs) normalized() danmakuPrefs {
	if p.Size < 14 || p.Size > 36 {
		p.Size = danmakuDefaultSize
	}
	if p.Opacity < 0.1 || p.Opacity > 1 {
		p.Opacity = danmakuDefaultOpacity
	}
	if p.Speed < 0.25 || p.Speed > 1.5 {
		p.Speed = 0.5
	}
	if p.Area < 0.25 || p.Area > 1 {
		p.Area = 0.5
	}
	switch p.Density {
	case "", "low", "high":
	default:
		p.Density = ""
	}
	p.Blocked = strings.TrimSpace(p.Blocked)
	return p
}

// filterDanmaku applies the display filters (blocked words, hidden
// modes/colors, repeat merging) through the ported danmaku.Filter.
func filterDanmaku(comments []danmaku.Comment, p danmakuPrefs) []danmaku.Comment {
	return danmaku.Filter(comments, danmaku.FilterOptions{
		HideTop:     p.HideTop,
		HideBottom:  p.HideBottom,
		HideColor:   p.HideColor,
		MergeRepeat: p.MergeRepeat,
		Blocked:     danmaku.ParseBlockedTerms(p.Blocked),
	})
}

// danmakuDensityParams mirrors the desktop's lane mapping
// (cmd/xiaomu danmakuDensityParams).
func danmakuDensityParams(density string) (maxRows int, minGap float32) {
	switch density {
	case "low":
		return 4, 48
	case "high":
		return 18, 8
	default:
		return 12, 12
	}
}

// danmakuStatusText is the below-player status line for the
// automatic match outcome （桌面状态：已加载/待选/无弹幕）.
func danmakuStatusText(status app.DanmakuStatus, count int, err error) string {
	if err != nil {
		return "匹配失败，点这里手动搜"
	}
	switch status {
	case app.DanmakuMatched:
		return fmt.Sprintf("已加载 %d 条", count)
	case app.DanmakuCandidates:
		return "没自动对上，点这里手动选"
	case app.DanmakuEmpty:
		return "没找到弹幕，点这里手动搜"
	default:
		return "正在自动匹配…"
	}
}

// clampDanmakuOffset bounds the session offset to the prototype's
// ±10s slider range.
func clampDanmakuOffset(d time.Duration) time.Duration {
	return min(max(d, -10*time.Second), 10*time.Second)
}
