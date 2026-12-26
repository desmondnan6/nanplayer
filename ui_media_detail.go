// The media detail page （影片详情）: tapping a poster on the home page,
// in search results, or in library browsing lands here first —
// backdrop, poster, rating, overview, cast, and for series the
// season/episode picker. Playback starts from the play button or an
// episode tap; back returns to wherever the poster was.
package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"strings"
	"time"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
)

type mediaDetailState struct {
	session mediaserver.Session
	item    mediaserver.Item // seed from the tapped poster, shown while loading

	detail      *mediaserver.Detail
	localResume float64 // local history position, label fallback
	episodes    []mediaserver.Item
	busy        bool
	err         string // detail load failure; the seed still renders
	epErr       string // episode list failure, detail itself is fine
	read        uint64
	scroll      *ui.ScrollState

	// Favorite toggle: state shown is the server's (detail
	// UserData.IsFavorite, then the toggle response), never a guess.
	moreOpen   bool
	playedBusy bool
	playedErr  string

	sourceIdx   int    // media-info card source version shown
	panel       string // expanded selector: "version"/"audio"/"subtitle"/""
	audioSel    int    // chosen audio stream index, valid when audioPicked
	audioPicked bool
	subSel      int // chosen subtitle stream index, valid when subPicked
	subPicked   bool
	subOff      bool   // subtitles disabled from the detail page
	linkErr     string // external link open failure

	// Season picker: seasonSel is the picked season number, valid
	// only once seasonPicked (season 0, 特别篇， is a real pick).
	seasonSel    int
	seasonPicked bool
	seasonOpen   bool // season dropdown expanded

	// extRatings are public-source ratings (TVmaze/Bangumi) fetched
	// by ProviderIds after the detail loads; empty until then, and
	// empty for good when no source answers.
	extRatings []mediaserver.ExternalRating

	// bgR/bgG/bgB is the hero artwork's dominant color, darkened;
	// the page background and hero gradient blend into it
	// (SenPlayer). hasBG false keeps the app background.
	bgR, bgG, bgB uint8
	hasBG         bool

	favBusy   bool
	favTarget bool   // state the in-flight toggle asked for
	favErr    string // toggle failure; the shown state did not change
	favGen    uint64 // bumps per toggle, so a stale detail load cannot undo it
}

// isDetailItem reports whether a poster opens the detail page.
// Containers (libraries, folders, collections) keep browsing instead.
func isDetailItem(item mediaserver.Item) bool {
	switch item.Type {
	case "Movie", "Series", "Season", "Episode", "Video", "MusicVideo":
		return true
	}
	return item.Playable
}

func (s *shell) openMediaDetail(session mediaserver.Session, item mediaserver.Item) {
	d := &mediaDetailState{session: session, item: item}
	s.detail = d
	s.loadMediaDetail(d)
	// Sample the seed art right away; the detail load re-samples
	// its own poster. (This loader existed but was never called,
	// so the page stayed app navy — v0.2.11 screenshot.)
	s.loadDetailBackground(d, d.read, mediaserver.Detail{PosterURL: item.ImageURL, BackdropURL: item.BackdropURL})
}

func (s *shell) closeMediaDetail() {
	s.detail = nil
	// Returning to 我的收藏 re-reads the servers, so a favorite
	// changed here is reflected (or gone) without a manual refresh.
	if s.favorites != nil {
		s.loadFavorites()
	}
}

// detailIsFavorite is the favorite state to show: the loaded detail's
// UserData wins over the seed poster's flag.
func detailIsFavorite(d *mediaDetailState) bool {
	if d.detail != nil {
		return d.detail.IsFavorite
	}
	return d.item.IsFavorite
}

// favoriteButtonLabel names the toggle by current server state, or
// by the in-flight request while it runs.
func favoriteButtonLabel(d *mediaDetailState) string {
	if d.favBusy {
		if d.favTarget {
			return "收藏中…"
		}
		return "取消中…"
	}
	if detailIsFavorite(d) {
		return "♥ 已收藏"
	}
	return "♡ 收藏"
}

// applyFavoriteResult folds a finished toggle into the detail state.
// On error nothing changes but the message — the button keeps showing
// the server's last known state. On success the server-reported state
// is shown even when it differs from what was asked, and says so.
func applyFavoriteResult(d *mediaDetailState, target, reported bool, err error) {
	d.favBusy = false
	if err != nil {
		verb := "收藏"
		if !target {
			verb = "取消收藏"
		}
		d.favErr = verb + "失败：" + mediaErrorText(err)
		return
	}
	d.item.IsFavorite = reported
	if d.detail != nil {
		d.detail.IsFavorite = reported
		d.detail.Item.IsFavorite = reported
	}
	if reported != target {
		d.favErr = "服务器返回的状态与操作不一致，已按服务器状态显示"
	} else {
		d.favErr = ""
	}
}

// toggleFavorite asks the server to mark/unmark this item. The button
// is disabled while the detail itself loads, so the direction always
// comes from the server's UserData, not a possibly stale poster seed.
func (s *shell) toggleFavorite(d *mediaDetailState) {
	if d.favBusy || d.busy || d.session.BaseURL == "" || d.item.ID == "" {
		return
	}
	target := !detailIsFavorite(d)
	d.favBusy, d.favTarget, d.favErr = true, target, ""
	d.favGen++
	session, itemID := d.session, d.item.ID
	go logging.Guard("toggleFavorite", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		reported, err := mediaserver.SetFavorite(ctx, session, itemID, target)
		s.update(func() {
			applyFavoriteResult(d, target, reported, err)
			// The user may have backed out to 我的收藏 while this
			// ran; its reload on close could predate the toggle.
			if err == nil && s.detail != d && s.favorites != nil {
				s.loadFavorites()
			}
		})
	})
}

func (s *shell) loadMediaDetail(d *mediaDetailState) {
	if d.session.BaseURL == "" || d.item.ID == "" {
		d.busy = false
		d.err = "登录已失效，请重新登录这台服务器"
		return
	}
	d.busy = true
	d.err, d.epErr = "", ""
	d.seasonOpen = false
	d.extRatings = nil
	d.read++
	read := d.read
	favGen := d.favGen
	session, item := d.session, d.item
	go logging.Guard("loadMediaDetail", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		detail, err := mediaserver.ItemDetail(ctx, session, item.ID)
		var localResume float64
		if s.svc != nil {
			localResume = s.svc.MediaPosition(session.Product.StorageServerID(session.ServerID), session.UserID, item.ID)
		}
		episodes, epErr := detailEpisodes(ctx, session, item)
		s.update(func() {
			if s.detail != d || d.read != read {
				return
			}
			d.busy = false
			d.localResume = localResume
			if err != nil {
				d.err = mediaErrorText(err)
			} else {
				if d.favGen != favGen {
					// A toggle finished while this load was in
					// flight; its server-reported state is newer
					// than this response's UserData.
					detail.IsFavorite = detailIsFavorite(d)
					detail.Item.IsFavorite = detail.IsFavorite
				}
				d.detail = &detail
			}
			if epErr != nil {
				d.epErr = mediaErrorText(epErr)
			} else {
				d.episodes = episodes
			}
			if err == nil {
				s.loadExternalRatings(d, read, detail.RatingIDs)
				s.loadDetailBackground(d, read, detail)
			}
		})
	})
}

// loadExternalRatings fetches public-source ratings by the ids the
// server named, off the detail load's critical path. No ids, no
// request; no answer, no badges.
func (s *shell) loadExternalRatings(d *mediaDetailState, read uint64, ids mediaserver.RatingIDs) {
	if ids.IMDb == "" && ids.Bangumi == "" {
		return
	}
	go logging.Guard("loadExternalRatings", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		ratings := mediaserver.ExternalRatings(ctx, ids)
		if len(ratings) == 0 {
			return
		}
		s.update(func() {
			if s.detail != d || d.read != read {
				return
			}
			d.extRatings = ratings
		})
	})
}

// loadDetailBackground samples the hero artwork's dominant color
// (a small rendition) so the page background blends with the art
// instead of sitting on the fixed app navy.
func (s *shell) loadDetailBackground(d *mediaDetailState, read uint64, detail mediaserver.Detail) {
	art := detail.PosterURL
	if art == "" {
		art = detail.BackdropURL
	}
	if art == "" {
		return
	}
	art = strings.Replace(art, "maxHeight=1600", "maxHeight=120", 1)
	art = strings.Replace(art, "maxWidth=1920", "maxWidth=160", 1)
	session := d.session
	go logging.Guard("loadDetailBackground", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		data, err := mediaserver.Artwork(ctx, session, art, 1<<20)
		if err != nil {
			return
		}
		r, g, b, ok := dominantColor(data)
		if !ok {
			return
		}
		s.update(func() {
			if s.detail != d || d.read != read {
				return
			}
			d.bgR, d.bgG, d.bgB, d.hasBG = r, g, b, true
		})
	})
}

// dominantColor averages an image's pixels and darkens the result
// to page-background luminance, keeping its hue (brown art, brown
// page). Pure, for tests.
func dominantColor(data []byte) (uint8, uint8, uint8, bool) {
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return 0, 0, 0, false
	}
	bounds := img.Bounds()
	var sr, sg, sb, n uint64
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			r, g, b, a := img.At(x, y).RGBA()
			if a < 0x8000 {
				continue
			}
			sr += uint64(r >> 8)
			sg += uint64(g >> 8)
			sb += uint64(b >> 8)
			n++
		}
	}
	if n == 0 {
		return 0, 0, 0, false
	}
	r, g, b := float64(sr/n), float64(sg/n), float64(sb/n)
	// Darken to a background: cap perceived luminance, floor it so
	// near-black art still tints the page.
	lum := 0.299*r + 0.587*g + 0.114*b
	if lum > 72 {
		f := 72 / lum
		r, g, b = r*f, g*f, b*f
	} else if lum < 26 && lum > 0 {
		f := 26 / lum
		r, g, b = r*f, g*f, b*f
	}
	clamp := func(v float64) uint8 {
		if v > 255 {
			return 255
		}
		return uint8(v)
	}
	return clamp(r), clamp(g), clamp(b), true
}

// detailBG is the page background: the artwork's dominant color
// once sampled, else the app background.
func detailBG(d *mediaDetailState) style.Color {
	if d.hasBG {
		return style.RGB(d.bgR, d.bgG, d.bgB)
	}
	return colBG
}

func detailBGAlpha(d *mediaDetailState, a float32) style.Color {
	if d.hasBG {
		return style.RGBA(d.bgR, d.bgG, d.bgB, a)
	}
	return style.RGBA(11, 21, 48, a)
}

// detailEpisodes loads the episode list a detail page needs: a series
// lists every episode, a season only its own, and an episode lists its
// series so the picker can jump between episodes. Movies have none.
func detailEpisodes(ctx context.Context, session mediaserver.Session, item mediaserver.Item) ([]mediaserver.Item, error) {
	switch item.Type {
	case "Series":
		return mediaserver.SeriesEpisodes(ctx, session, item.ID)
	case "Season":
		if item.SeriesID != "" {
			all, err := mediaserver.SeriesEpisodes(ctx, session, item.SeriesID)
			if err != nil {
				return nil, err
			}
			var own []mediaserver.Item
			for _, ep := range all {
				if ep.ParentIndexNumber == item.IndexNumber {
					own = append(own, ep)
				}
			}
			return own, nil
		}
		page, err := mediaserver.Children(ctx, session, item.ID, mediaserver.SortIndex, 0, 100)
		return page.Items, err
	case "Episode":
		if item.SeriesID != "" {
			return mediaserver.SeriesEpisodes(ctx, session, item.SeriesID)
		}
	}
	return nil, nil
}

type episodeSeason struct {
	season   int
	start    int // index of the first episode in the flat list
	episodes []mediaserver.Item
}

// groupEpisodesBySeason splits the flat, sorted episode list into
// seasons for the picker, keeping flat indexes for playback.
func groupEpisodesBySeason(items []mediaserver.Item) []episodeSeason {
	var seasons []episodeSeason
	for i, item := range items {
		if len(seasons) == 0 || seasons[len(seasons)-1].season != item.ParentIndexNumber {
			seasons = append(seasons, episodeSeason{season: item.ParentIndexNumber, start: i})
		}
		last := &seasons[len(seasons)-1]
		last.episodes = append(last.episodes, item)
	}
	return seasons
}

// seasonLabel names a season SenPlayer style: 季 1, with season 0
// the specials both servers file under it.
func seasonLabel(season int) string {
	if season == 0 {
		return "特别篇"
	}
	return fmt.Sprintf("季 %d", season)
}

// selectedSeason resolves which season's episodes the picker shows:
// the user's pick when it still exists, else the season the opened
// item belongs to, else the first season.
func selectedSeason(d *mediaDetailState, item mediaserver.Item, seasons []episodeSeason) episodeSeason {
	if len(seasons) == 0 {
		return episodeSeason{}
	}
	if d.seasonPicked {
		for _, season := range seasons {
			if season.season == d.seasonSel {
				return season
			}
		}
	}
	want := 0
	switch item.Type {
	case "Episode":
		want = item.ParentIndexNumber
	case "Season":
		want = item.IndexNumber
	}
	if want > 0 {
		for _, season := range seasons {
			if season.season == want {
				return season
			}
		}
	}
	return seasons[0]
}

// overviewPrefix is the "[片名 · 第1/4季 · 第1集] " tag SenPlayer
// puts before a series overview, built from the selected season and
// its first episode (or the opened episode itself). Any missing
// piece — no episodes, no season/episode number, no title — means
// no prefix rather than an invented one.
func overviewPrefix(d *mediaDetailState, item mediaserver.Item) string {
	seasons := groupEpisodesBySeason(d.episodes)
	if len(seasons) == 0 {
		// Movie: SenPlayer prefixes "[片名] " alone.
		if title := strings.TrimSpace(item.Name); title != "" && item.Type != "Series" && item.Type != "Season" {
			return "[" + title + "] "
		}
		return ""
	}
	sel := selectedSeason(d, item, seasons)
	if sel.season <= 0 {
		return ""
	}
	title := item.Name
	if (item.Type == "Episode" || item.Type == "Season") && item.SeriesName != "" {
		title = item.SeriesName
	}
	if strings.TrimSpace(title) == "" {
		return ""
	}
	episode := 0
	if item.Type == "Episode" && item.ParentIndexNumber == sel.season && item.IndexNumber > 0 {
		episode = item.IndexNumber
	} else if len(sel.episodes) > 0 && sel.episodes[0].IndexNumber > 0 {
		episode = sel.episodes[0].IndexNumber
	}
	if episode <= 0 {
		return ""
	}
	total := 0
	for _, season := range seasons {
		if season.season > 0 {
			total++
		}
	}
	if total >= sel.season {
		return fmt.Sprintf("[%s · 第%d/%d季 · 第%d集] ", title, sel.season, total, episode)
	}
	return fmt.Sprintf("[%s · 第%d季 · 第%d集] ", title, sel.season, episode)
}

// detailOverviewText is the overview with its SenPlayer prefix,
// unless the server text already carries one.
func detailOverviewText(d *mediaDetailState, item mediaserver.Item) string {
	overview := d.detail.Overview
	if strings.HasPrefix(overview, "[") {
		return overview
	}
	return overviewPrefix(d, item) + overview
}

// detailResumeSeconds is the one resume point the detail page
// promises: the later of local history and the server's saved
// position. The play button label and the player's start position
// both use it, so what the button says is where playback starts.
func detailResumeSeconds(d *mediaDetailState) float64 {
	resume := d.localResume
	if d.detail != nil && d.detail.ResumeSeconds > resume {
		resume = d.detail.ResumeSeconds
	}
	return resume
}

// resumeLabel is the play button text: 继续播放 HH:MM:SS when the
// server reports a resume point on a playable item.
func resumeLabel(d *mediaDetailState, item mediaserver.Item) string {
	if !item.Playable {
		return ""
	}
	resume := detailResumeSeconds(d)
	if resume < 1 {
		return ""
	}
	total := int(resume)
	return fmt.Sprintf("继续播放  %02d:%02d:%02d", total/3600, total%3600/60, total%60)
}

// episodeCardTitle is an episode card's heading: "E01 · 片名", the
// number alone when the server gave no name, the name alone when it
// gave no number.
func episodeCardTitle(ep mediaserver.Item) string {
	if ep.IndexNumber > 0 {
		if ep.Name != "" {
			return fmt.Sprintf("E%02d · %s", ep.IndexNumber, ep.Name)
		}
		return fmt.Sprintf("E%02d", ep.IndexNumber)
	}
	return ep.Name
}

// episodeOverviewText flattens an episode overview for its card and
// truncates it to about three lines.
func episodeOverviewText(overview string) string {
	text := strings.Join(strings.Fields(overview), " ")
	runes := []rune(text)
	if len(runes) > 84 {
		return string(runes[:84]) + "…"
	}
	return text
}

// detailPlayTarget resolves the main play button: a playable item
// plays itself (inside its episode list when loaded), a series or
// season plays its first episode. ok is false while there is nothing
// to play yet.
func detailPlayTarget(d *mediaDetailState) (episodes []catalog.Episode, index int, title, seriesID string, ok bool) {
	item := d.item
	title = item.Name
	switch item.Type {
	case "Series":
		seriesID = item.ID
	case "Season", "Episode":
		seriesID = item.SeriesID
		if item.SeriesName != "" {
			title = item.SeriesName
		}
	}
	list := mediaEpisodes(d.episodes)
	if item.Playable {
		for i, ep := range list {
			if ep.ID == item.ID {
				return list, i, title, seriesID, true
			}
		}
		return []catalog.Episode{{ID: item.ID, Name: item.Name}}, 0, title, seriesID, true
	}
	if len(list) > 0 {
		return list, 0, title, seriesID, true
	}
	return nil, 0, title, seriesID, false
}

func (s *shell) playFromDetail(d *mediaDetailState, episodeIndex int) {
	episodes, index, title, seriesID, ok := detailPlayTarget(d)
	if episodeIndex >= 0 {
		if episodeIndex >= len(episodes) {
			return
		}
		index, ok = episodeIndex, true
	}
	if !ok {
		return
	}
	s.openMediaPlayerSelected(d, seriesID, title, episodes, index, false)
}

// playFromDetailRestart is the ↻ action: same target, from zero
// instead of the server resume point.
func (s *shell) playFromDetailRestart(d *mediaDetailState) {
	episodes, index, title, seriesID, ok := detailPlayTarget(d)
	if !ok {
		return
	}
	s.openMediaPlayerSelected(d, seriesID, title, episodes, index, true)
}

// sourceMediaInfo summarizes one media source version for the
// meta line, from its own streams.
func sourceMediaInfo(src mediaserver.MediaSourceInfo) mediaserver.MediaInfo {
	info := mediaserver.MediaInfo{SizeBytes: src.SizeBytes, Container: src.Container}
	for _, st := range src.Streams {
		if st.Kind == "video" && info.VideoCodec == "" {
			info.Width, info.Height = st.Width, st.Height
			info.VideoCodec = st.Codec
			info.FrameRate = st.FrameRate
			if st.VideoRange != "" && st.VideoRange != "SDR" {
				info.HDR = st.VideoRange
			}
		}
		if st.Kind == "audio" && info.AudioCodec == "" {
			info.AudioCodec = st.Codec
		}
	}
	return info
}

// detailMetaParts is the centered meta line under the rating, in
// SenPlayer order: runtime, premiere date, resolution, HDR, frame
// rate, file size. Parts the server did not provide are skipped —
// nothing is invented.
func detailMetaParts(item mediaserver.Item, detail *mediaserver.Detail, sourceIdx int) []string {
	var parts []string
	if detail == nil {
		if item.Year != "" {
			parts = append(parts, item.Year)
		}
		return parts
	}
	if detail.RuntimeMinutes > 0 {
		parts = append(parts, runtimeText(detail.RuntimeMinutes))
	}
	if date := premiereDateText(detail.PremiereDate); date != "" {
		parts = append(parts, date)
	} else if item.Year != "" {
		parts = append(parts, item.Year)
	}
	// Specs follow the selected version, not always the first file.
	media := detail.Media
	if sourceIdx >= 0 && sourceIdx < len(detail.Sources) {
		media = sourceMediaInfo(detail.Sources[sourceIdx])
	}
	if label := resolutionLabel(media.Width, media.Height); label != "" {
		parts = append(parts, label)
	}
	if media.HDR != "" {
		parts = append(parts, media.HDR)
	}
	if media.FrameRate > 0 {
		parts = append(parts, frameRateText(media.FrameRate))
	}
	if media.SizeBytes > 0 {
		parts = append(parts, fileSizeText(media.SizeBytes))
	}
	return parts
}

func runtimeText(minutes int) string {
	if minutes >= 60 {
		if minutes%60 == 0 {
			return fmt.Sprintf("%d小时", minutes/60)
		}
		return fmt.Sprintf("%d小时%d分钟", minutes/60, minutes%60)
	}
	return fmt.Sprintf("%d分钟", minutes)
}

// premiereDateText renders "2026-09-23" as "2026年9月23日".
func premiereDateText(date string) string {
	var year, month, day int
	if _, err := fmt.Sscanf(date, "%d-%d-%d", &year, &month, &day); err != nil || year == 0 {
		return ""
	}
	return fmt.Sprintf("%d年%d月%d日", year, month, day)
}

func resolutionLabel(width, height int) string {
	switch {
	case width >= 3800 || height >= 2000:
		return "4K"
	case width >= 1900 || height >= 1000:
		return "1080P"
	case width >= 1200 || height >= 700:
		return "720P"
	case height > 0:
		return fmt.Sprintf("%dP", height)
	}
	return ""
}

func frameRateText(fps float64) string {
	text := fmt.Sprintf("%.3f", fps)
	text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	return text + "FPS"
}

func fileSizeText(bytes int64) string {
	const gb = 1 << 30
	const mb = 1 << 20
	switch {
	case bytes >= gb:
		return trimDecimal(fmt.Sprintf("%.2f", float64(bytes)/gb)) + "G"
	case bytes >= mb:
		return trimDecimal(fmt.Sprintf("%.1f", float64(bytes)/mb)) + "M"
	default:
		return fmt.Sprintf("%dK", bytes/1024)
	}
}

func trimDecimal(text string) string {
	return strings.TrimRight(strings.TrimRight(text, "0"), ".")
}

// personTypeLabel localizes a cast/crew type for the people cards.
func personTypeLabel(kind string) string {
	switch kind {
	case "Actor":
		return "演员"
	case "GuestStar":
		return "客串"
	case "Director":
		return "导演"
	case "Writer":
		return "编剧"
	case "Producer":
		return "制片人"
	case "Composer":
		return "作曲"
	case "Creator":
		return "创作者"
	}
	return kind
}

// detailHeroGradient fades the artwork into the page background
// color (the art's own dominant color), no hard bottom edge.
func detailHeroGradient(d *mediaDetailState) ui.LinearGradient {
	return ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
		{At: 0.42, Color: detailBGAlpha(d, 0)},
		{At: 0.68, Color: detailBGAlpha(d, 0.55)},
		{At: 0.88, Color: detailBGAlpha(d, 0.92)},
		{At: 1, Color: detailBG(d)},
	}}
}

func (s *shell) mediaDetailView() {
	d := s.detail
	c := ui.Current()
	insets := c.SafeArea().Peek()
	item := d.item
	if d.detail != nil && d.detail.Item.Name != "" {
		item = d.detail.Item
	}
	// The backdrop bleeds to the physical edges (the shell drops its
	// safe-area padding for this page); controls inset themselves.
	ui.Box().Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.MinHeight(0),
		style.Background(detailBG(d))).Children(func() {
		pageScroll().TrackScroll(keepScroll(&d.scroll)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Background(detailBG(d))).Children(func() {
				s.detailHero(d, item, insets)
				ui.Column().Style(style.Width(style.Fill),
					style.Padding(4, 16+insets.Right, 32+insets.Bottom, 16+insets.Left),
					style.Gap(14)).Children(func() {
					s.detailBody(d, item)
				})
			})
		})
		// No top scrim: the hero art bleeds under the status bar
		// (SenPlayer); the glass circle buttons stay readable.
		back := circleButton("‹", "返回")
		back.Style(style.Position(style.Absolute), style.Left(14+insets.Left), style.Top(insets.Top+10))
		back.OnClick(s.action(s.closeMediaDetail))
		ui.Row().Style(style.Position(style.Absolute), style.Right(14+insets.Right), style.Top(insets.Top+10), style.Gap(10)).Children(func() {
			search := circleButton("⌕", "搜索")
			search.OnClick(s.action(func() { s.searchFromDetail(item) }))
			more := circleButton("···", "更多")
			more.OnClick(s.action(func() { d.moreOpen = !d.moreOpen }))
		})
		if d.moreOpen {
			s.detailMoreMenu(d, insets)
		}
		if d.panel != "" {
			s.detailSelectorOverlay(d, insets)
		}
	})
}

// circleButton is the translucent round button floating over the
// backdrop (back / search / more, SenPlayer style).
func circleButton(glyph, label string) ui.Element {
	return ui.Text(glyph).Style(style.FontSize(20), style.TextColor(colText),
		style.TextAlign(style.Center), style.Width(44), style.Height(44),
		style.Padding(8, 0), style.NoShrink(true),
		style.Background(style.RGBA(120, 130, 150, 0.42)),
		style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.18)),
		style.Radius(22)).Role(ui.RoleButton).Label(label)
}

// searchFromDetail jumps to home search prefilled with the title,
// the detail page's search button.
func (s *shell) searchFromDetail(item mediaserver.Item) {
	s.closeMediaDetail()
	s.tab = tabHome
	s.home.searchQuery = item.Name
	s.home.searchOpen = true
	s.homeSearch()
}

func (s *shell) detailMoreMenu(d *mediaDetailState, insets ui.Insets) {
	panel := ui.Column().Style(style.Position(style.Absolute),
		style.Right(14+insets.Right), style.Top(insets.Top+62), style.Width(190),
		style.Radius(18), style.Padding(6, 6), style.Gap(2))
	liquidGlassChrome(panel).Children(func() {
		ui.Text("刷新详情").Style(style.FontSize(14), style.TextColor(colText), style.Padding(10, 12)).
			Role(ui.RoleButton).Label("刷新详情").OnClick(s.action(func() {
			d.moreOpen = false
			s.loadMediaDetail(d)
		}))
		if d.session.ServerName != "" {
			ui.Text("来自 "+d.session.ServerName).Style(style.FontSize(12), style.TextColor(colFaint), style.Padding(8, 12))
		}
	})
}

func (s *shell) detailHero(d *mediaDetailState, item mediaserver.Item, insets ui.Insets) {
	// SenPlayer's detail hero is the portrait poster, full-bleed;
	// a landscape backdrop in a tall hero crops the subject out.
	backdrop := ""
	if d.detail != nil {
		backdrop = d.detail.PosterURL
	}
	if backdrop == "" && item.ImageURL != "" {
		backdrop = strings.Replace(strings.Replace(item.ImageURL,
			"maxHeight=480", "maxHeight=1600", 1), "quality=80", "quality=90", 1)
	}
	if backdrop == "" && d.detail != nil {
		backdrop = d.detail.BackdropURL
	}
	if backdrop == "" {
		backdrop = item.BackdropURL
	}
	if backdrop == "" {
		// No backdrop: title block under the floating buttons.
		ui.Column().Style(style.Width(style.Fill), style.Align(style.Center),
			style.Padding(insets.Top+72, 24, 6, 24), style.Gap(6)).Children(func() {
			s.detailTitle(d, item)
		})
		return
	}
	hero := ui.Box().Style(style.Width(style.Fill), style.AspectRatio(0.92),
		style.Background(detailBG(d)), style.Overflow(style.Clip))
	hero.Children(func() {
		// Parallax (SenPlayer feel): the backdrop drifts down at a
		// third of the scroll speed and zooms on overscroll pull,
		// while the title fades as content covers it. Only this
		// Dynamic rebuilds per scroll frame.
		ui.Dynamic(func() {
			y := float32(0)
			if d.scroll != nil {
				y = d.scroll.Y()
			}
			shift := y * 0.35
			if shift > 150 {
				shift = 150
			}
			scale := float32(1.08)
			if y < 0 {
				scale = 1.08 + (-y)/500
				if scale > 1.3 {
					scale = 1.3
				}
				shift = 0
			}
			fade := 1 - y/240
			if fade < 0 {
				fade = 0
			}
			if fade > 1 {
				fade = 1
			}
			// Full-bleed: insets pin all four edges. Negative
			// insets plus Fill size left a margin on the right
			// and a hard strip under the art. Parallax overscan
			// comes from the scale instead.
			mediaArtwork(d.session, backdrop, 1920).ObjectPosition(0.5, 0.3).Style(
				style.Position(style.Absolute), style.Left(0), style.Right(0),
				style.Top(0), style.Bottom(0), style.Width(style.Fill), style.Height(style.Fill),
				style.Translate(0, shift), style.Scale(scale))
			ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0),
				style.Top(0), style.Bottom(0), ui.GradientFill(detailHeroGradient(d))).PassThrough(true)
			ui.Column().Style(style.Position(style.Absolute), style.Left(24), style.Right(24),
				style.Bottom(10), style.Align(style.Center), style.Gap(6),
				style.Translate(0, shift*0.45), style.Opacity(fade)).Children(func() {
				s.detailTitle(d, item)
			})
		})
	})
}

func (s *shell) detailTitle(d *mediaDetailState, item mediaserver.Item) {
	// Short titles spread wide over the art, SenPlayer style.
	spacing := float32(0)
	switch n := len([]rune(item.Name)); {
	case n <= 4:
		spacing = 30
	case n <= 6:
		spacing = 18
	case n <= 10:
		spacing = 6
	}
	ui.Text(item.Name).Style(style.FontSize(30), style.FontWeight(style.Bold),
		style.LetterSpacing(spacing),
		style.TextColor(style.RGB(140, 200, 255)), style.TextAlign(style.Center),
		ui.TextShadow(0, 0, 18, style.RGBA(90, 170, 255, 0.85)))
	if item.Type == "Episode" && item.SeriesName != "" {
		episode := item.SeriesName
		if item.IndexNumber > 0 {
			episode += fmt.Sprintf(" · 第%d季 第%d集", item.ParentIndexNumber, item.IndexNumber)
		}
		ui.Text(episode).Style(style.FontSize(13), style.TextColor(colMuted), style.TextAlign(style.Center))
	}
}

func (s *shell) detailBody(d *mediaDetailState, item mediaserver.Item) {
	official := item.OfficialRating
	if d.detail != nil && d.detail.OfficialRating != "" {
		official = d.detail.OfficialRating
	}
	if (d.detail != nil && d.detail.Rating > 0) || official != "" {
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Gap(8), style.Align(style.Center)).Children(func() {
			if d.detail != nil && d.detail.Rating > 0 {
				ui.Text("★").Style(style.FontSize(16), style.TextColor(colAccent))
				ui.Text(fmt.Sprintf("%.1f", d.detail.Rating)).Style(style.FontSize(17), style.FontWeight(style.Bold), style.TextColor(colText))
			}
			if official != "" {
				// The server's content rating (TV-MA, PG-13, …)
				// as SenPlayer's boxed badge; absent, no badge.
				ui.Text(official).Style(style.FontSize(12), style.FontWeight(style.Bold),
					style.TextColor(colText), style.Padding(2, 7),
					style.BorderWidth(1), style.BorderColor(colText), style.Radius(5),
					style.NoShrink(true))
			}
		})
	}
	if parts := detailMetaParts(item, d.detail, d.sourceIdx); len(parts) > 0 {
		meta := ui.Text(strings.Join(parts, "  ")).Style(style.FontSize(14), style.TextColor(colText),
			style.TextAlign(style.Center), style.Width(style.Fill))
		if d.detail != nil && len(d.detail.Sources) > 1 {
			// Spec line doubles as the version picker (SenPlayer).
			meta.Role(ui.RoleButton).Label("选择版本").OnClick(s.action(func() { s.toggleDetailPanel(d, "version") }))
		}
	}
	if d.detail != nil && len(d.detail.Genres) > 0 {
		// Genres underlined one by one, SenPlayer style.
		ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center),
			style.Wrap(true), style.Gap(6), style.Align(style.Center)).Children(func() {
			for i, genre := range d.detail.Genres {
				if i > 0 {
					ui.Text("·").Style(style.FontSize(14), style.TextColor(colMuted))
				}
				ui.Text(genre).Style(style.FontSize(14), style.TextColor(colText),
					style.Underline(true), style.UnderlineOffset(3), style.NoShrink(true))
			}
		})
	}

	_, _, _, _, canPlay := detailPlayTarget(d)
	label := "播放"
	if resume := resumeLabel(d, item); resume != "" && canPlay {
		label = resume
	}
	switch {
	case d.busy && !canPlay:
		label = "正在加载…"
	case !item.Playable && canPlay && label == "播放":
		label = "播放第1集"
	case !canPlay:
		label = "暂无可播放的剧集"
	}
	play := ui.Row().Style(style.Margin(2, 10, 0, 10), style.Height(54),
		style.Justify(style.Center), style.Align(style.Center), style.Gap(10),
		style.Background(style.RGB(255, 255, 255)), style.Radius(999),
		style.Shadow(style.BoxShadow{Y: 10, Blur: 28, Color: style.RGBA(0, 0, 0, 0.45)}))
	play.Children(func() {
		iconFill(20, style.RGB(10, 10, 14), iconPlay)
		ui.Text(label).Style(style.FontSize(17), style.FontWeight(style.Bold), style.TextColor(style.RGB(10, 10, 14)))
	})
	play.Role(ui.RoleButton).Label("播放").Disabled(!canPlay).OnClick(s.action(func() {
		s.playFromDetail(d, -1)
	}))

	ui.Row().Style(style.Width(style.Fill), style.Justify(style.Center), style.Gap(34)).Children(func() {
		if resumeLabel(d, item) != "" && canPlay {
			iconAction("↻", "从头播放", false, false).OnClick(s.action(func() { s.playFromDetailRestart(d) }))
		}
		if d.session.Product != mediaserver.ProductPlex {
			s.playedIconButton(d)
			s.favoriteIconButton(d)
		}
		if d.detail != nil && len(d.detail.Sources) > 1 {
			iconAction("▣", "版本", d.panel == "version", false).OnClick(s.action(func() { s.toggleDetailPanel(d, "version") }))
		}
		if len(detailStreams(d, "audio")) > 0 {
			iconAction("♪", "音轨", d.panel == "audio", false).OnClick(s.action(func() { s.toggleDetailPanel(d, "audio") }))
		}
		if len(detailStreams(d, "subtitle")) > 0 {
			iconAction("☰", "字幕", d.panel == "subtitle", false).OnClick(s.action(func() { s.toggleDetailPanel(d, "subtitle") }))
		}
		if link, ok := detailCommentLink(d); ok {
			iconAction("💬", "评论", false, false).OnClick(s.action(func() {
				if err := mygo.Shell.OpenExternal(link.URL); err != nil {
					d.linkErr = "无法打开评论，请稍后再试"
				}
			}))
		}
	})
	if d.favErr != "" {
		ui.Text(d.favErr).Style(style.FontSize(13), style.TextColor(colAccentLt), style.TextAlign(style.Center), style.Width(style.Fill))
	}
	if d.playedErr != "" {
		ui.Text(d.playedErr).Style(style.FontSize(13), style.TextColor(colAccentLt), style.TextAlign(style.Center), style.Width(style.Fill))
	}

	if d.err != "" {
		ui.Column().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
			ui.Text("详情加载失败："+d.err).Style(style.FontSize(13), style.TextColor(colAccentLt))
			ui.Button("重试").OnClick(s.action(func() {
				s.loadMediaDetail(d)
			}))
		})
	}

	switch {
	case d.detail != nil && d.detail.Overview != "":
		ui.Text(detailOverviewText(d, item)).Style(style.FontSize(15), style.TextColor(colText), style.FixedLineHeight(23))
	case d.busy:
		ui.Text("正在加载详情…").Style(style.FontSize(14), style.TextColor(colMuted))
	case d.err == "":
		ui.Text("暂无简介").Style(style.FontSize(14), style.TextColor(colMuted))
	}

	s.detailRatingsRow(d)

	// SenPlayer order: season/episode cards right under the
	// overview and ratings, cast below them.
	s.detailEpisodesView(d, item)

	if d.detail != nil && len(d.detail.People) > 0 {
		s.detailPeopleRow(d)
	}
	if d.detail != nil && len(d.detail.BackdropURLs) > 1 {
		s.detailArtworkRow(d)
	}
	if d.detail != nil && len(d.detail.Links) > 0 {
		s.detailLinksRow(d)
	}
	if d.detail != nil && len(d.detail.Sources) > 0 {
		s.detailMediaInfo(d)
	}
}

func (s *shell) toggleDetailPanel(d *mediaDetailState, panel string) {
	if d.panel == panel {
		d.panel = ""
	} else {
		d.panel = panel
	}
}

// detailStreams lists the selected source's streams of one kind.
func detailStreams(d *mediaDetailState, kind string) []mediaserver.StreamInfo {
	if d.detail == nil || len(d.detail.Sources) == 0 {
		return nil
	}
	idx := d.sourceIdx
	if idx < 0 || idx >= len(d.detail.Sources) {
		idx = 0
	}
	var out []mediaserver.StreamInfo
	for _, st := range d.detail.Sources[idx].Streams {
		if st.Kind == kind {
			out = append(out, st)
		}
	}
	return out
}

// detailCommentLink is the Douban link, where reviews live; no
// compliant comments API exists, so absent a link there is no
// 评论 button rather than a fabricated one.
func detailCommentLink(d *mediaDetailState) (mediaserver.ExternalLink, bool) {
	if d.detail == nil {
		return mediaserver.ExternalLink{}, false
	}
	for _, link := range d.detail.Links {
		if link.Name == "豆瓣" {
			return link, true
		}
	}
	return mediaserver.ExternalLink{}, false
}

func streamLabel(st mediaserver.StreamInfo) string {
	parts := []string{}
	for _, v := range []string{st.Title, st.Language, st.Codec, st.ChannelLayout} {
		if strings.TrimSpace(v) != "" {
			parts = append(parts, v)
		}
	}
	if len(parts) == 0 {
		return "轨道"
	}
	return strings.Join(parts, " · ")
}

// detailSelectorOverlay is the 版本/音轨/字幕 picker as a floating
// bottom sheet over a mask; in-flow it overlapped the overview and
// cast text. Choices apply when playback starts from this page.
func (s *shell) detailSelectorOverlay(d *mediaDetailState, insets ui.Insets) {
	ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0),
		style.Top(0), style.Bottom(0), style.Background(style.RGBA(0, 0, 0, 0.55))).
		Role(ui.RoleButton).Label("关闭选择").OnClick(s.action(func() { d.panel = "" }))
	title := map[string]string{"version": "选择版本", "audio": "选择音轨", "subtitle": "选择字幕"}[d.panel]
	row := func(label string, selected bool, pick func()) {
		fg := colText
		if selected {
			fg = colAccent
		}
		ui.Text(label).Style(style.FontSize(14), style.TextColor(fg),
			style.Padding(8, 4), style.Width(style.Fill)).
			Role(ui.RoleButton).Label(label).Checked(selected).
			OnClick(s.action(pick))
	}
	ui.Column().Style(style.Position(style.Absolute),
		style.Left(12+insets.Left), style.Right(12+insets.Right),
		style.Bottom(16+insets.Bottom), style.Gap(2),
		style.Padding(14, 18), style.Radius(22),
		style.Background(style.RGB(26, 28, 38)),
		style.BorderWidth(1), style.BorderColor(colGlassBorder),
		style.Shadow(style.BoxShadow{Y: 12, Blur: 32, Color: style.RGBA(0, 0, 0, 0.5)})).Children(func() {
		ui.Text(title).Style(style.FontSize(16), style.FontWeight(style.Bold),
			style.TextColor(colText), style.Padding(2, 4))
		switch d.panel {
		case "version":
			for i, src := range d.detail.Sources {
				i := i
				label := mediaSourceLabel(src, i)
				if src.Container != "" {
					label += " · " + src.Container
				}
				if src.SizeBytes > 0 {
					label += " · " + fileSizeText(src.SizeBytes)
				}
				row(label, i == d.sourceIdx, func() {
					d.sourceIdx = i
					d.audioPicked, d.subPicked, d.subOff = false, false, false
					d.panel = ""
				})
			}
		case "audio":
			for _, st := range detailStreams(d, "audio") {
				st := st
				sel := (d.audioPicked && d.audioSel == st.Index) || (!d.audioPicked && st.Default)
				row("♪  "+streamLabel(st), sel, func() {
					d.audioSel, d.audioPicked, d.panel = st.Index, true, ""
				})
			}
		case "subtitle":
			row("禁用字幕", d.subOff, func() {
				d.subOff, d.subPicked, d.panel = true, false, ""
			})
			for _, st := range detailStreams(d, "subtitle") {
				st := st
				sel := !d.subOff && ((d.subPicked && d.subSel == st.Index) || (!d.subPicked && st.Default))
				row("☰  "+streamLabel(st), sel, func() {
					d.subSel, d.subPicked, d.subOff, d.panel = st.Index, true, false, ""
				})
			}
		}
	})
}

// ratingBadge is one labeled score in the ratings row.
type ratingBadge struct {
	label string
	value string
}

// detailRatingBadges collects every rating actually in hand: the
// server's community/critic ratings first, then the public sources
// fetched by ProviderIds. Sources with no value contribute nothing.
func detailRatingBadges(d *mediaDetailState) []ratingBadge {
	var badges []ratingBadge
	if d.detail != nil && d.detail.Rating > 0 {
		badges = append(badges, ratingBadge{"社区", fmt.Sprintf("%.1f", d.detail.Rating)})
	}
	if d.detail != nil && d.detail.CriticRating > 0 {
		badges = append(badges, ratingBadge{"影评人", fmt.Sprintf("%.0f%%", d.detail.CriticRating)})
	}
	for _, rating := range d.extRatings {
		if rating.Source != "" && rating.Value != "" {
			badges = append(badges, ratingBadge{rating.Source, rating.Value})
		}
	}
	return badges
}

// detailRatingsRow is SenPlayer's multi-source ratings row, with
// text badges of our own: only sources that returned a value show.
func (s *shell) detailRatingsRow(d *mediaDetailState) {
	badges := detailRatingBadges(d)
	if len(badges) == 0 {
		return
	}
	row := ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX),
		style.Width(style.Fill), style.Gap(12), style.Align(style.Center))
	row.Scrollbars(false).Children(func() {
		for _, badge := range badges {
			ui.Row().Style(style.Gap(6), style.Align(style.Center), style.NoShrink(true)).Children(func() {
				ui.Text(badge.label).Style(style.FontSize(11), style.FontWeight(style.Bold),
					style.TextColor(colText), style.Padding(3, 7),
					style.Background(style.RGBA(255, 255, 255, 0.14)), style.Radius(5),
					style.NoShrink(true))
				ui.Text(badge.value).Style(style.FontSize(14), style.FontWeight(style.Bold),
					style.TextColor(colText), style.NoShrink(true))
			})
		}
	})
}

func (s *shell) detailPeopleRow(d *mediaDetailState) {
	ui.Text("演职人员").Style(style.FontSize(18), style.FontWeight(style.Bold), style.TextColor(colText))
	people := d.detail.People
	if len(people) > 20 {
		people = people[:20]
	}
	row := ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX),
		style.Width(style.Fill), style.Gap(14))
	row.Scrollbars(false).Children(func() {
		for _, person := range people {
			person := person
			ui.Column().Style(style.Width(92), style.NoShrink(true), style.Align(style.Center), style.Gap(3)).Children(func() {
				if person.ImageURL != "" {
					mediaArtwork(d.session, person.ImageURL, 360).Style(
						style.Width(92), style.Height(116), style.Radius(12), style.Background(colPlaceholder))
				} else {
					ui.Box().Style(style.Width(92), style.Height(116), style.Radius(12),
						style.Background(colPlaceholder), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						ui.Text(firstRune(person.Name)).Style(style.FontSize(30), style.TextColor(colFaint), style.TextAlign(style.Center))
					})
				}
				ui.Text(person.Name).Style(style.FontSize(13), style.TextColor(colText),
					style.TextAlign(style.Center), style.SingleLine(true), style.MaxLines(1), style.Width(92))
				if person.Role != "" {
					ui.Text(person.Role).Style(style.FontSize(12), style.TextColor(colMuted),
						style.TextAlign(style.Center), style.SingleLine(true), style.MaxLines(1), style.Width(92))
				}
				ui.Text(personTypeLabel(person.Type)).Style(style.FontSize(12), style.TextColor(colFaint),
					style.TextAlign(style.Center), style.Width(92))
			})
		}
	})
}

func (s *shell) detailArtworkRow(d *mediaDetailState) {
	ui.Text("艺术图").Style(style.FontSize(18), style.FontWeight(style.Bold), style.TextColor(colText))
	row := ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX),
		style.Width(style.Fill), style.Gap(12))
	row.Scrollbars(false).Children(func() {
		for _, artURL := range d.detail.BackdropURLs {
			mediaArtwork(d.session, artURL, 720).Style(style.Width(230), style.Height(130),
				style.Radius(12), style.Background(colPlaceholder), style.NoShrink(true))
		}
	})
}

// detailLinksRow is the 链接 section: one pill per external site
// the server's ProviderIds named, opened in the system browser.
func (s *shell) detailLinksRow(d *mediaDetailState) {
	ui.Text("链接").Style(style.FontSize(18), style.FontWeight(style.Bold), style.TextColor(colText))
	ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(10)).Children(func() {
		for _, link := range d.detail.Links {
			link := link
			ui.Text(link.Name).Style(style.FontSize(14), style.TextColor(colText),
				style.Padding(9, 18), style.Background(style.RGBA(255, 255, 255, 0.08)),
				style.BorderWidth(1), style.BorderColor(colGlassBorder), style.Radius(999),
				style.NoShrink(true)).Role(ui.RoleButton).Label("打开" + link.Name + "链接").
				OnClick(s.action(func() {
					d.linkErr = ""
					if err := mygo.Shell.OpenExternal(link.URL); err != nil {
						d.linkErr = "无法打开" + link.Name + "链接，请稍后再试"
					}
				}))
		}
	})
	if d.linkErr != "" {
		ui.Text(d.linkErr).Style(style.FontSize(13), style.TextColor(colAccentLt))
	}
}

// detailMediaInfo is the 媒体信息 section: one horizontally
// scrolling card per stream of the selected media source version,
// with a version picker when the server holds several.
func (s *shell) detailMediaInfo(d *mediaDetailState) {
	sources := d.detail.Sources
	if d.sourceIdx < 0 || d.sourceIdx >= len(sources) {
		d.sourceIdx = 0
	}
	ui.Text("媒体信息").Style(style.FontSize(18), style.FontWeight(style.Bold), style.TextColor(colText))
	if len(sources) > 1 {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(8)).Children(func() {
			for i, src := range sources {
				i := i
				bg, fg := style.RGBA(255, 255, 255, 0.08), colMuted
				if i == d.sourceIdx {
					bg, fg = style.RGB(255, 255, 255), style.RGB(10, 10, 14)
				}
				ui.Text(mediaSourceLabel(src, i)).Style(style.FontSize(13), style.TextColor(fg),
					style.Padding(7, 14), style.Background(bg), style.Radius(999),
					style.NoShrink(true), style.SingleLine(true), style.MaxLines(1)).
					Role(ui.RoleButton).Label("媒体版本" + mediaSourceLabel(src, i)).
					Checked(i == d.sourceIdx).OnClick(s.action(func() { d.sourceIdx = i }))
			}
		})
	}
	row := ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX),
		style.Width(style.Fill), style.Gap(12))
	row.Scrollbars(false).Children(func() {
		for _, stream := range sources[d.sourceIdx].Streams {
			rows := streamInfoRows(stream)
			if len(rows) == 0 {
				continue
			}
			ui.Column().Style(style.Width(288), style.NoShrink(true), style.Gap(7),
				style.Padding(16, 18), style.Radius(16),
				style.Background(style.RGBA(255, 255, 255, 0.06)),
				style.BorderWidth(1), style.BorderColor(colGlassBorder)).Children(func() {
				ui.Text(streamKindLabel(stream.Kind)).Style(style.FontSize(17),
					style.FontWeight(style.Bold), style.TextColor(colText))
				for _, pair := range rows {
					ui.Row().Style(style.Width(style.Fill), style.Gap(12)).Children(func() {
						ui.Text(pair[0]).Style(style.FontSize(14), style.TextColor(colText), style.NoShrink(true))
						ui.Text(pair[1]).Style(style.FontSize(14), style.TextColor(colMuted))
					})
				}
			})
		}
	})
}

// mediaSourceLabel names a source version chip: the server's name
// when it is short enough to read, else its position.
func mediaSourceLabel(src mediaserver.MediaSourceInfo, index int) string {
	if name := strings.TrimSpace(src.Name); name != "" && len([]rune(name)) <= 20 {
		return name
	}
	return fmt.Sprintf("版本 %d", index+1)
}

func streamKindLabel(kind string) string {
	switch kind {
	case "video":
		return "▣ 视频"
	case "audio":
		return "♪ 音频"
	case "subtitle":
		return "☰ 字幕"
	}
	return kind
}

func yesNo(v bool) string {
	if v {
		return "是"
	}
	return "否"
}

// bitRateText renders bits per second SenPlayer style: 61.2mbps
// at megabit scale, 3784kbps below it.
func bitRateText(bps int64) string {
	if bps >= 10_000_000 {
		return trimDecimal(fmt.Sprintf("%.1f", float64(bps)/1_000_000)) + "mbps"
	}
	return fmt.Sprintf("%dkbps", bps/1000)
}

// streamInfoRows lists a stream's technical fields in SenPlayer
// order. Fields the server did not report are skipped.
func streamInfoRows(st mediaserver.StreamInfo) [][2]string {
	var rows [][2]string
	add := func(label, value string) {
		if strings.TrimSpace(value) != "" {
			rows = append(rows, [2]string{label, value})
		}
	}
	add("标题", st.Title)
	switch st.Kind {
	case "video":
		add("编码", st.Codec)
		if st.Width > 0 && st.Height > 0 {
			add("分辨率", fmt.Sprintf("%dx%d", st.Width, st.Height))
		}
		if st.FrameRate > 0 {
			add("帧率", trimDecimal(fmt.Sprintf("%.3f", st.FrameRate)))
		}
		if st.BitRate > 0 {
			add("比特率", bitRateText(st.BitRate))
		}
		add("动态范围", st.VideoRange)
		add("配置", st.Profile)
		if st.Level > 0 {
			add("等级", fmt.Sprintf("%.1f", st.Level))
		}
		add("长宽比", st.AspectRatio)
		if st.Interlaced != nil {
			add("交错", yesNo(*st.Interlaced))
		}
		add("基色", st.ColorPrimaries)
		add("色域", st.ColorSpace)
		add("色偏", st.ColorTransfer)
		add("像素格式", st.PixelFormat)
	case "audio":
		add("语言", st.Language)
		add("布局", st.ChannelLayout)
		if st.Channels > 0 {
			add("声道", fmt.Sprintf("%d", st.Channels))
		}
		add("编码", st.Codec)
		if st.BitRate > 0 {
			add("比特率", bitRateText(st.BitRate))
		}
		if st.SampleRate > 0 {
			add("采样率", fmt.Sprintf("%dHz", st.SampleRate))
		}
		add("配置", st.Profile)
		add("外部", yesNo(st.External))
		add("默认", yesNo(st.Default))
	case "subtitle":
		add("语言", st.Language)
		add("编码", st.Codec)
		if st.BitRate > 0 {
			add("比特率", bitRateText(st.BitRate))
		}
		add("外部", yesNo(st.External))
		add("默认", yesNo(st.Default))
		add("强制", yesNo(st.Forced))
	}
	return rows
}

// iconAction is one icon+label action under the play button.
func iconAction(glyph, label string, on, disabled bool) ui.Element {
	fg := colMuted
	if on {
		fg = colAccent
	}
	// Pure icon, no caption (SenPlayer); label stays as the
	// accessibility name.
	col := ui.Column().Style(style.Align(style.Center), style.NoShrink(true))
	col.Children(func() {
		ui.Text(glyph).Style(style.FontSize(28), style.TextColor(fg), style.TextAlign(style.Center), style.Width(44), style.Height(38))
	})
	return col.Role(ui.RoleButton).Label(label).Checked(on).Disabled(disabled)
}

func (s *shell) favoriteIconButton(d *mediaDetailState) {
	on := detailIsFavorite(d)
	glyph := "♡"
	if on {
		glyph = "♥"
	}
	label := "收藏"
	if d.favBusy {
		label = "收藏中…"
	}
	iconAction(glyph, label, on, d.favBusy || d.busy || d.session.BaseURL == "" || d.item.ID == "").
		OnClick(s.action(func() { s.toggleFavorite(d) }))
}

func detailIsPlayed(d *mediaDetailState) bool {
	return d.detail != nil && d.detail.Played
}

func (s *shell) playedIconButton(d *mediaDetailState) {
	on := detailIsPlayed(d)
	label := "已看"
	if d.playedBusy {
		label = "标记中…"
	}
	iconAction("✓", label, on, d.playedBusy || d.busy || d.detail == nil || d.session.BaseURL == "" || d.item.ID == "").
		OnClick(s.action(func() { s.togglePlayed(d) }))
}

// togglePlayed marks watched/unwatched on the server, showing only
// the server-reported state, like the favorite toggle.
func (s *shell) togglePlayed(d *mediaDetailState) {
	if d.playedBusy || d.busy || d.detail == nil || d.session.BaseURL == "" || d.item.ID == "" {
		return
	}
	target := !detailIsPlayed(d)
	d.playedBusy, d.playedErr = true, ""
	session, itemID := d.session, d.item.ID
	go logging.Guard("togglePlayed", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		reported, err := mediaserver.SetPlayed(ctx, session, itemID, target)
		s.update(func() {
			d.playedBusy = false
			if err != nil {
				d.playedErr = "标记已看失败：" + mediaErrorText(err)
				return
			}
			if d.detail != nil {
				d.detail.Played = reported
			}
		})
	})
}

// detailEpisodesView is the season picker plus the selected
// season's episode cards, SenPlayer style: a 季 N dropdown (current
// season checked) over a horizontally scrolling row of still cards.
// Tapping a card plays that episode, as before.
func (s *shell) detailEpisodesView(d *mediaDetailState, item mediaserver.Item) {
	if item.Type != "Series" && item.Type != "Season" && item.Type != "Episode" {
		return
	}
	switch {
	case d.epErr != "":
		ui.Text("选集").Style(style.FontSize(18), style.FontWeight(style.Bold), style.TextColor(colText))
		ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
			ui.Text("剧集加载失败："+d.epErr).Style(style.FontSize(13), style.TextColor(colAccentLt))
			ui.Button("重试").OnClick(s.action(func() {
				s.loadMediaDetail(d)
			}))
		})
		return
	case len(d.episodes) == 0 && d.busy:
		ui.Text("正在加载剧集…").Style(style.FontSize(14), style.TextColor(colMuted))
		return
	case len(d.episodes) == 0:
		ui.Text("暂无剧集").Style(style.FontSize(14), style.TextColor(colMuted))
		return
	}
	seasons := groupEpisodesBySeason(d.episodes)
	sel := selectedSeason(d, item, seasons)

	// The season menu overlays the episode cards (anchored under
	// the 季 button, out of flow): opening it must not push the
	// cards down or change the page height, or the scroll
	// position jumps and the header content reflows over itself.
	ui.Box().Style(style.Width(style.Fill)).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Gap(14)).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.Align(style.Center)).Children(func() {
				ui.Text(seasonLabel(sel.season)+" ⌄").Style(style.FontSize(19),
					style.FontWeight(style.Bold), style.TextColor(colText),
					style.Padding(4, 2), style.NoShrink(true)).
					Role(ui.RoleButton).Label("选择季").Checked(d.seasonOpen).
					OnClick(s.action(func() { d.seasonOpen = !d.seasonOpen }))
			})
			row := ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX),
				style.Width(style.Fill), style.Gap(14))
			row.Scrollbars(false).Children(func() {
				for i, ep := range sel.episodes {
					index := sel.start + i
					s.detailEpisodeCard(d, item, ep, index)
				}
			})
		})
		if d.seasonOpen {
			// Tap-away layer over the cards, under the menu.
			catch := ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0),
				style.Top(0), style.Bottom(0))
			catch.OnClick(s.action(func() { d.seasonOpen = false }))
			panel := ui.Column().Style(style.Position(style.Absolute), style.Left(0), style.Top(38),
				style.Width(240), style.MaxHeight(252), style.Gap(2),
				style.Padding(8, 8), style.Radius(20), style.Overflow(style.Clip))
			liquidGlassChrome(panel).Children(func() {
				ui.ScrollView().Style(style.Width(style.Fill), style.Shrink(1), style.MinHeight(0)).Scrollbars(false).Children(func() {
					ui.Column().Style(style.Width(style.Fill), style.Gap(2)).Children(func() {
						for _, season := range seasons {
							season := season
							mark := "    "
							if season.season == sel.season {
								mark = "✓ "
							}
							ui.Text(mark+seasonLabel(season.season)).Style(style.FontSize(16),
								style.TextColor(colText), style.Padding(11, 14),
								style.Width(style.Fill)).
								Role(ui.RoleButton).Label(seasonLabel(season.season)).
								Checked(season.season == sel.season).
								OnClick(s.action(func() {
									d.seasonSel, d.seasonPicked, d.seasonOpen = season.season, true, false
								}))
						}
					})
				})
			})
		}
	})
}

// detailEpisodeCard is one episode still card: thumb, E01 title,
// truncated overview. The opened episode keeps its ▶ marker.
func (s *shell) detailEpisodeCard(d *mediaDetailState, item, ep mediaserver.Item, index int) {
	const cardW = 232
	title := episodeCardTitle(ep)
	if ep.ID == item.ID && title != "" {
		title = "▶ " + title
	}
	card := ui.Column().Style(style.Width(cardW), style.NoShrink(true), style.Gap(6))
	card.Key(ep.ID).Role(ui.RoleButton).Label(title).OnClick(s.action(func() {
		s.playFromDetail(d, index)
	}))
	card.Children(func() {
		thumb := ep.ThumbURL
		if thumb == "" {
			thumb = ep.ImageURL
		}
		if thumb != "" {
			mediaArtwork(d.session, thumb, 640).Style(style.Width(cardW),
				style.Height(cardW*9/16), style.Radius(10),
				style.Background(colPlaceholder))
		} else {
			ui.Box().Style(style.Width(cardW), style.Height(cardW*9/16),
				style.Radius(10), style.Background(colPlaceholder),
				style.Align(style.Center), style.Justify(style.Center)).Children(func() {
				ui.Text("▶").Style(style.FontSize(22), style.TextColor(colFaint),
					style.TextAlign(style.Center))
			})
		}
		if title != "" {
			ui.Text(title).Style(style.FontSize(15), style.FontWeight(style.Bold),
				style.TextColor(colText), style.SingleLine(true),
				style.MaxLines(1), style.Width(cardW))
		}
		if overview := episodeOverviewText(ep.Overview); overview != "" {
			ui.Text(overview).Style(style.FontSize(13), style.TextColor(colMuted),
				style.FixedLineHeight(19), style.MaxLines(3), style.Width(cardW))
		}
	})
}
