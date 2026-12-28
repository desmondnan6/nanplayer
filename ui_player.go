// The player page （播放页）. Playback starts fullscreen landscape;
// exiting fullscreen lands on the portrait page: a back button and a
// slim bar (play, progress, danmaku, fullscreen) over the 16:9 stage,
// title, danmaku capsule, episodes and sources below. Fullscreen:
// play stays in the center, with 10-second skips beside it and the
// lock on the right. Danmaku auto-loads on play; the stage button
// toggles once comments are loaded and opens matching before that.
// Both players use playback.Open. Live channels use the same stage
// without episodes, sources or danmaku.
package main

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
	"path"
	"runtime"
	"strings"
	"time"

	mpv "github.com/arixbit/mygo-player"
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/videoplayer"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/danmaku"
	"github.com/arixbit/xiaomu-mobile/internal/fileserver"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
	"github.com/arixbit/xiaomu-mobile/internal/playback"
	"github.com/arixbit/xiaomu-mobile/internal/store"
	"github.com/arixbit/xiaomu-mobile/internal/subtitle"
)

const (
	panelNone = iota
	panelDanmaku
	panelEpisodes
	panelSpeed
	panelMore
	panelEnhance
)

type playerState struct {
	// What is playing (VOD).
	title                          string
	pic                            string
	detail                         catalog.Detail
	sources                        []detailSource
	srcIdx                         int
	lineIdx                        int
	epIdx                          int
	epsOpen                        bool
	srcOpen                        bool
	lineOpen                       bool
	epRevealed                     int
	scroll, drawerScroll, epScroll *ui.ScrollState
	fav                            bool
	fromTab                        int
	resumeLookupCancel             context.CancelFunc
	closing                        bool

	// Live playback (no episodes, no history, no danmaku match).
	live     bool
	liveName string
	liveURL  string
	liveHdrs map[string]string

	fileClient     fileserver.Client
	fileServerName string

	// Direct playback （网络链接 / 本地文件）: one URL or local path,
	// no episodes, no server history.
	directURL string
	localPath string

	mediaSession  *mediaserver.Session
	mediaSeriesID string
	resumeTarget  float64
	// mediaAudioIndex pins a transcode/remux to one server audio
	// stream (-1 = server default); direct play switches in mpv.
	mediaAudioIndex int
	// mediaSourceID pins a chosen 资源版本 ("" = server-best);
	// reset when the episode changes.
	mediaSourceID string
	// Detail-page subtitle preset: picked stream (matched by
	// language/title in-file, by index for external) or disabled.
	presetSubPicked bool
	presetSubOff    bool
	presetSubIndex  int
	presetSubLang   string
	presetSubTitle  string
	extSubLoaded    map[int]bool
	// Decode mode for this session (settingDecodeMode) and whether
	// the current episode already retried in software after an mpv
	// startup failure.
	decodeMode       decodeMode
	softFallbackUsed bool
	// iOS mpv retry ladder index (ui_player_iosfallback.go) and the last
	// engine's sanitized log tail for the failure screen.
	iosAttempt int
	playDiag   string
	// openWatchdogUsed: the 12s open watchdog already spent its one
	// safe-route retry for this episode (ui_player_iosfallback.go).
	openWatchdogUsed bool
	// openProg is the current engine's open evidence (reset on
	// every attach; vp.Ready is stale across handoffs and covers
	// Buffering). watchdogSeq invalidates older timers when a
	// re-arm supersedes them; watchdogPending means a timer
	// expired in the background and must re-arm on foreground.
	// doviMarkerGen/Armed guard the crash marker (iosfallback).
	openProg        openProgress
	watchdogSeq     uint64
	watchdogPending bool
	doviMarkerGen   uint64
	doviMarkerArmed bool
	// 顺序播放 / 片头片尾 prefs, loaded at launch, toggled in the
	// playback menu and persisted.
	autoNext         bool
	autoSkipIntro    bool
	introSkipSecs    float64
	autoSkippedTo    time.Duration // last auto-skip target, per episode
	introSkipDone    bool
	aspectMode       int // 0 适应 1 填充 2 拉伸
	aspectToastUntil time.Time
	rotateDeg        int
	speedSample      bufferDownloadSample
	streamInfoLabel  string
	streamInfoAt     time.Time
	autoSubtitle     bool
	subPrefLang      string
	subAutoDone      bool
	batteryLabel     string
	batteryAt        time.Time
	batteryBusy      bool
	subPrefs         subtitlePrefs
	assrtToken       string
	subQuery         string
	subStatus        string
	subBusy          bool
	subCandidates    []subtitle.Candidate

	needsSourceDetail bool // selected source has no loaded detail yet

	// Engine wiring.
	opened         *playback.Opened
	player         videoEngine
	vp             videoplayer.State
	bufferAfter    time.Time // zero when playback is not requested
	bufferSpeed    bufferDownloadSample
	opening        bool
	openErr        string
	recorder       *playback.Recorder
	startPos       float64
	forceStartZero bool // ↻ from detail: ignore resume point once
	seeked         bool
	rate           float64
	seekPos        float64
	seekValue      *ui.Signal[float64]
	seekDragging   bool
	dmLayer        ui.Element
	episodeCtx     context.Context
	cancel         context.CancelFunc
	releaseAwake   func()

	needsQuarkLogin bool

	// Chrome.
	fullscreen         bool
	locked             bool
	panel              int
	controlsUntil      time.Time
	controlsChanged    *ui.Signal[struct{}]
	pictureTap         pictureTap
	pictureInput       pictureGesture
	levels             playbackLevels
	levelsReady        bool
	brightnessAdjusted bool
	volumeAdjusted     bool
	volume             float64
	backgroundPaused   bool

	// openGeneration and engineGeneration prevent cancelled requests and old
	// native callbacks from taking ownership of the current playback.
	openGeneration    uint64
	engineGeneration  uint64
	openedReady       bool
	recoveryRequested bool

	// Danmaku.
	dmPrefs      danmakuPrefs
	dmRaw        []danmaku.Comment
	dmScreen     danmaku.Screen
	dmStatus     string
	dmSource     danmaku.Episode
	dmSuggested  *danmaku.Episode
	dmCandidates []danmaku.Episode
	dmQuery      string
	dmEp         string
	dmQueryKey   string
	dmSearching  bool
	dmPicking    bool
	dmOffset     float64 // seconds, session-only
	dmCounts     map[string]int
	dmCounting   int

	dmListTitle   string // query that produced the list, independent of later edits
	dmSeriesTitle string // manual choice, scoped to this player
	dmSeriesID    string

	// anchorPos was vp.Position at anchorAt. Between the player's
	// few-times-a-second reports, danmaku keeps moving from this.
	anchorPos       time.Duration
	anchorAt        time.Time
	clockRateAdjust float64
	dmMeasureFn     func(string) float32
	dmMeasureSize   float32
	dmMeasureOp     uint8
	dmLayouts       map[string]*dmLayoutEntry
	dmLayoutSize    float32
	dmLayoutOp      uint8
	dmLayoutGen     uint32
}

// detailSource is one site's offer of the title being played. The
// film-source UI is gone; the player keeps the type for its internal
// episode resolution (pan shares resolve through it).
type detailSource struct {
	configID int64
	entry    library.Entry
	videoID  string
	label    string
	latency  time.Duration
	fastest  bool
}

const (
	settingAutoSkipIntro = "playback.autoSkipIntroOutro"
	settingIntroSkipSecs = "playback.introSkipSeconds"
	settingAutoSubtitle  = "playback.autoSubtitle"
	settingSubPrefLang   = "subtitle.preferredLang"
)

// loadPlaybackPrefs reads the decode/顺序播放/片头片尾 preferences.
// Defaults: decode auto (platform hardware), auto-next on,
// auto-skip off, no fixed intro length.
func (s *shell) loadPlaybackPrefs(p *playerState) {
	p.decodeMode = s.decodeMode()
	p.autoNext = true
	p.autoSubtitle = true
	if s.svc == nil {
		return
	}
	get := func(key string, out any) { _, _ = s.svc.GetSetting(key, out) }
	get(settingAutoNext, &p.autoNext)
	get(settingAutoSkipIntro, &p.autoSkipIntro)
	get(settingIntroSkipSecs, &p.introSkipSecs)
	get(settingAutoSubtitle, &p.autoSubtitle)
	get(settingSubPrefLang, &p.subPrefLang)
	get(settingAspectMode, &p.aspectMode)
	if p.aspectMode < 0 || p.aspectMode > 2 {
		p.aspectMode = 0
	}
	if p.introSkipSecs < 0 || p.introSkipSecs > 600 {
		p.introSkipSecs = 0
	}
}

func (s *shell) launchPlayer(p *playerState) {
	p.rate = 1
	if p.mediaAudioIndex == 0 {
		p.mediaAudioIndex = -1
	}
	p.controlsUntil = time.Now().Add(4 * time.Second)
	s.player = p
	s.loadPlaybackPrefs(p)
	s.loadDanmakuPrefs(p)
	s.loadSubtitlePrefs(p)
	// 点播放直接全屏横屏，不默认竖屏半屏；返回键先退全屏回竖屏页，
	// 再按一次关闭播放（goBack 已按此顺序处理）。
	s.enterFullscreen(p)
	s.openCurrentEpisode(p)
}

// openLivePlayer starts one live channel in the player page.
func (s *shell) openLivePlayer(ch liveChannelRow) {
	if len(ch.Streams) == 0 {
		s.live.notice = "这个频道没有可播的地址"
		return
	}
	s.launchPlayer(&playerState{
		live: true, liveName: ch.Name, title: ch.Name,
		liveURL: ch.Streams[0].URL, liveHdrs: ch.Streams[0].Headers, fromTab: tabLive,
	})
}

// openDirectPlayer plays one network URL or local file path from the
// resource library's 网络链接 / 本地文件 cards.
func (s *shell) openDirectPlayer(title, directURL, localPath string) {
	s.launchPlayer(&playerState{
		title: title, directURL: directURL, localPath: localPath, fromTab: tabPrivate,
		detail: catalog.Detail{Sources: []catalog.Source{{Name: "直链", Episodes: []catalog.Episode{{ID: directURL + localPath, Name: title}}}}},
	})
}

// openMediaPlayerSelected starts playback honoring the detail
// page's 版本/音轨/字幕 choices.
func (s *shell) openMediaPlayerSelected(d *mediaDetailState, seriesID, title string, episodes []catalog.Episode, index int, restart bool) {
	p := &playerState{
		title: title, mediaSession: &d.session, mediaSeriesID: seriesID,
		detail: catalog.Detail{Sources: []catalog.Source{{Name: d.session.Product.DisplayName(), Episodes: episodes}}},
		epIdx:  index, epRevealed: -1, fromTab: s.tab, mediaAudioIndex: -1,
	}
	if d.detail != nil && d.sourceIdx >= 0 && d.sourceIdx < len(d.detail.Sources) {
		p.mediaSourceID = d.detail.Sources[d.sourceIdx].ID
	}
	if d.audioPicked {
		p.mediaAudioIndex = d.audioSel
	}
	p.presetSubOff = d.subOff
	p.forceStartZero = restart
	// Start where the detail button promised: max(local, server).
	// Only for the detail item itself — tapping another episode
	// card must not inherit this item's resume point.
	if !restart && index >= 0 && index < len(episodes) && episodes[index].ID == d.item.ID {
		p.startPos = detailResumeSeconds(d)
	}
	if d.subPicked {
		p.presetSubPicked = true
		p.presetSubIndex = d.subSel
		for _, st := range detailStreams(d, "subtitle") {
			if st.Index == d.subSel {
				p.presetSubLang, p.presetSubTitle = st.Language, st.Title
			}
		}
	}
	s.launchPlayer(p)
}

func (s *shell) openMediaPlayer(session mediaserver.Session, seriesID, title string, episodes []catalog.Episode, index int) {
	s.launchPlayer(&playerState{
		title: title, mediaSession: &session, mediaSeriesID: seriesID,
		detail: catalog.Detail{Sources: []catalog.Source{{Name: session.Product.DisplayName(), Episodes: episodes}}},
		epIdx:  index, epRevealed: -1, fromTab: s.tab,
	})
}

func (p *playerState) currentSource() (detailSource, bool) {
	if p.srcIdx < 0 || p.srcIdx >= len(p.sources) {
		return detailSource{}, false
	}
	return p.sources[p.srcIdx], true
}

func (p *playerState) currentLine() (catalog.Source, bool) {
	if p.lineIdx < 0 || p.lineIdx >= len(p.detail.Sources) {
		return catalog.Source{}, false
	}
	return p.detail.Sources[p.lineIdx], true
}

func (p *playerState) currentEpisode() (catalog.Episode, bool) {
	line, ok := p.currentLine()
	if !ok || p.epIdx < 0 || p.epIdx >= len(line.Episodes) {
		return catalog.Episode{}, false
	}
	return line.Episodes[p.epIdx], true
}

func (p *playerState) ownsPlayerRequest(ctx context.Context, generation uint64) bool {
	return p.episodeCtx == ctx && p.openGeneration == generation
}

func (p *playerState) beginPlayerRequest() context.Context {
	p.openGeneration++
	if p.cancel != nil {
		p.cancel()
	}
	ctx, cancel := context.WithCancel(context.Background())
	p.episodeCtx = ctx
	p.cancel = cancel
	p.opening = true
	p.openErr = ""
	p.openedReady = false
	p.recoveryRequested = false
	p.needsQuarkLogin = false
	return ctx
}

func (p *playerState) openFailed(err error) {
	provider, _ := pan.AuthRequiredProvider(err)
	p.needsQuarkLogin = provider == pan.ProviderQuark
	p.openErr = playerErrorText(err)
	if p.needsQuarkLogin && quarkWebLogin != nil {
		p.openErr = "登录夸克网盘后继续播放本集"
		if pan.DefaultCredentials().Has(provider) {
			p.openErr = "夸克网盘未接受已保存的授权，请重新登录"
		}
	}
	if errors.Is(err, mediaserver.ErrNoPlayableSource) || errors.Is(err, mediaserver.ErrUnauthorized) ||
		errors.Is(err, mediaserver.ErrNotVideo) {
		p.openErr = err.Error()
	}
}

// openCurrentEpisode resolves the current episode (or live stream)
// to a proxy URL and starts the engine.
func (s *shell) openCurrentEpisode(p *playerState) {
	s.openEpisode(p, false)
}

func (s *shell) episodeRequest(p *playerState, ep catalog.Episode) (playback.EpisodeRequest, string) {
	src, _ := p.currentSource()
	line, _ := p.currentLine()
	var assets string
	if s.svc != nil {
		assets = s.svc.JarAssets()
	}
	req := playback.EpisodeRequest{
		ConfigID: src.configID, Platform: library.CurrentPlatform(),
		Entry: src.entry, Line: line.Name, Episode: ep, Assets: assets,
	}
	if src.entry.Config != nil {
		req.Parsers = src.entry.Config.Parsers
	}
	return req, src.videoID
}

func (s *shell) openEpisode(p *playerState, keepStartPosition bool) {
	ctx := p.beginPlayerRequest()
	generation := p.openGeneration
	p.seeked = false
	p.resumeTarget = 0
	p.vp = videoplayer.State{}
	s.resetEpisodeDanmaku(p)
	var req playback.EpisodeRequest
	var siteVideoID string
	ep, _ := p.currentEpisode()
	if !p.live && p.mediaSession == nil && p.fileClient == nil && p.directURL == "" && p.localPath == "" {
		req, siteVideoID = s.episodeRequest(p, ep)
	}
	if p.fileClient != nil && ep.Name != "" {
		p.title = strings.TrimSuffix(ep.Name, path.Ext(ep.Name))
	}
	startPosition := p.startPos
	go logging.Guard("openEpisode", func() {
		var opened *playback.Opened
		var err error
		switch {
		case p.localPath != "":
			localPath := p.localPath
			opened, err = s.playback.OpenFile(ctx, ep.Name, func(w http.ResponseWriter, r *http.Request) {
				http.ServeFile(w, r, localPath)
			}, nil)
		case p.directURL != "":
			opened, err = s.playback.Open(ctx, catalog.Playback{URL: p.directURL}, nil)
		case p.live:
			opened, err = s.playback.Open(ctx, catalog.Playback{URL: p.liveURL, Headers: p.liveHdrs}, nil)
		case p.fileClient != nil:
			client, filePath := p.fileClient, ep.ID
			opened, err = s.playback.OpenFile(ctx, ep.Name, func(w http.ResponseWriter, r *http.Request) {
				client.ServeFile(w, r, filePath)
			}, nil)
		case p.mediaSession != nil:
			var savedPosition float64
			opened, savedPosition, err = s.playback.OpenMediaWithAudioAndSource(ctx, *p.mediaSession, ep.ID, p.mediaAudioIndex, p.mediaSourceID)
			if !keepStartPosition && savedPosition > startPosition {
				startPosition = savedPosition
			}
			if p.forceStartZero {
				startPosition = 0
				p.forceStartZero = false
			}
		default:
			opened, err = s.playback.OpenEpisode(ctx, req)
			if err == nil && !keepStartPosition && startPosition <= 0 {
				startPosition = s.playback.SiteEpisodePosition(req.ConfigID, req.Entry.Site.Key, siteVideoID, req.Line, req.Episode.Name)
			}
		}
		s.update(func() {
			if s.player != p || !p.ownsPlayerRequest(ctx, generation) {
				if opened != nil {
					opened.Close()
				}
				return
			}
			p.opening = false
			if err != nil {
				if ctx.Err() == nil {
					p.openFailed(err)
					if s.pip.active && s.pip.separateLayer {
						s.setPlaybackInactive(true)
					}
				}
				return
			}
			if !s.applyOpenedEpisode(p, opened, startPosition) {
				return
			}
			if p.mediaSession != nil {
				episode := ep.Name
				if episode == p.title {
					episode = ""
				}
				p.recorder = s.playback.RecordStart(playback.HistoryRef{
					ServerID: p.mediaSession.ServerID, UserID: p.mediaSession.UserID, SeriesID: p.mediaSeriesID, MediaProduct: p.mediaSession.Product,
					VideoID: ep.ID, Name: p.title, Episode: episode,
				}, p.startPos)
				s.loadDanmaku(p, opened)
			} else if p.fileClient != nil || p.directURL != "" || p.localPath != "" {
				s.loadDanmaku(p, opened)
			} else if !p.live {
				src, _ := p.currentSource()
				line, _ := p.currentLine()
				ep, _ := p.currentEpisode()
				p.recorder = s.playback.RecordStart(playback.HistoryRef{
					ConfigID: src.configID, Entry: src.entry, VideoID: src.videoID,
					Name: p.title, Pic: p.pic, Line: line.Name, Episode: ep.Name,
				}, p.startPos)
				s.loadDanmaku(p, opened)
			}
		})
	})
}

var (
	openPlayerVideo   = openVideo
	openVariantVideo  = openVideoVariant
	openFallbackVideo = func(win *mygo.Window, url string, autoplay bool) (videoEngine, error) {
		return openSystemVideo(win, url, autoplay)
	}
)

func (s *shell) applyOpenedEpisode(p *playerState, opened *playback.Opened, startPosition float64) bool {
	p.opened = opened
	p.startPos = startPosition
	s.startEngine(p, opened)
	s.applyAspectMode(p)
	if p.player == nil || p.openErr != "" {
		p.openedReady = false
		p.recoveryRequested = false
		if p.opened == opened {
			p.opened = nil
		}
		if opened != nil {
			opened.Close()
		}
		return false
	}
	p.openedReady = true
	return true
}

// iOS cannot create another GLES context in the background. While its
// sample layer is active, load the next episode into the existing player.

// dvPreDetectOpened classifies the opened stream before any engine
// touches it (iOS only matters; Android detection already works).
func dvPreDetectOpened(opened *playback.Opened) dvPreDetect {
	if opened == nil {
		return dvUnknown
	}
	var versions []mediaVersionStreams
	for _, v := range opened.MediaVersions {
		mv := mediaVersionStreams{id: v.ID}
		for _, st := range v.Streams {
			mv.streams = append(mv.streams, mediaStreamMeta{
				kind: st.Kind, dvProfile: st.DvProfile, subtype: st.ExtendedVideoSubtype,
				rangeType: st.VideoRangeType, videoRange: st.VideoRange,
			})
		}
		versions = append(versions, mv)
	}
	return dvPreDetectOf(versions, opened.MediaSourceID, opened.Filename)
}

// startDoviChannel opens a confirmed-P5 / suspect-DV stream on
// its soft channel. It reports false only when a reusable P5
// soft engine is already attached (startEngine reopens it);
// every other outcome — attached, soft fallback, or visible
// error — is handled here and never falls through to hardware.
func (s *shell) startDoviChannel(p *playerState, opened *playback.Opened, autoplay bool, pre dvPreDetect) bool {
	if old, ok := p.player.(*mpvVideo); !ok || !(pre == dvP5 && old.dvSoft) {
		if p.player != nil {
			p.player.Destroy()
			p.player = nil
		}
	}
	if p.player != nil {
		return false
	}
	// Arm the crash marker only for the confirmed-P5
	// gpu-next channel. The suspect probe runs on the
	// safe gpu renderer; arming there made any probe
	// crash disable restore for no reason.
	start := time.Duration(p.startPos * float64(time.Second))
	ch := channelProbe
	variant := iosProbeVariant(start)
	if pre == dvP5 {
		ch = channelDoviSoft
		variant = iosDoviVariant(start, s.doviRestoreEnabled())
	}
	var markerGen uint64
	if variantNeedsMarker(variant) {
		markerGen = p.armDoviMarker()
	}
	player, err := openVariantVideo(s.win, opened.URL, autoplay, p.live, p.decodeMode, variant)
	if err == nil && isMPVVideo(player) {
		s.attachEngine(p, player, autoplay)
		return true
	}
	if player != nil {
		player.Destroy()
	}
	if variantNeedsMarker(variant) {
		p.clearDoviMarkerGen(markerGen)
	}
	// Synchronous open failure must not fall through to
	// the normal hardware engine below — that would put
	// videotoolbox on P5/suspect frames. One soft gpu
	// fallback, then a visible error with retry.
	fallback := iosWatchdogVariant(ch, start)
	player, err = openVariantVideo(s.win, opened.URL, autoplay, p.live, p.decodeMode, fallback)
	if err == nil && isMPVVideo(player) {
		s.attachEngine(p, player, autoplay)
		return true
	}
	if player != nil {
		player.Destroy()
	}
	p.opening = false
	if err != nil {
		p.openErr = playerErrorText(err)
	} else {
		p.openErr = "播放打开失败，检查网络后重试"
	}
	return true
}

func (s *shell) startEngine(p *playerState, opened *playback.Opened) {
	if s.win == nil {
		p.clearDoviMarker()
		p.openErr = "播放器还没准备好"
		return
	}
	autoplay := !s.playbackInactive && !p.backgroundPaused
	// A fresh episode retries hardware decoding and re-arms the
	// intro/outro auto-skip, even if the last one fell back.
	softRetry := p.softFallbackUsed
	p.softFallbackUsed = false
	p.iosAttempt = 0
	p.openWatchdogUsed = false
	p.playDiag = ""
	p.autoSkippedTo = 0
	p.introSkipDone = false
	p.subAutoDone = false
	p.streamInfoLabel = ""
	// iOS pre-detection: confirmed P5 opens straight into the soft
	// restore channel, suspect DV into a soft probe — videotoolbox
	// must never touch a P5 frame (v0.2.45 crashed in HW first).
	pre := dvUnknown
	if runtime.GOOS == "ios" && !p.live {
		pre = dvPreDetectOpened(opened)
	}
	if (pre == dvP5 || pre == dvSuspect) && s.startDoviChannel(p, opened, autoplay, pre) {
		return
	}
	if video, ok := p.player.(*mpvVideo); ok {
		keepSoft := pre == dvP5 && video.dvSoft
		if keepSoft {
			// Reused P5 soft engine for another P5 episode: keep
			// soft decode + renderer, only re-arm detection. The
			// generic reset would restore hardware decode and
			// put videotoolbox on P5 frames.
			video.resetDolbyVisionKeepSoft(p.decodeMode)
			if s.doviRestoreEnabled() {
				p.armDoviMarker()
			}
		} else {
			// A P5 episode's gpu-next/soft-decode must not leak
			// into the next episode; detection re-arms.
			video.resetDolbyVision(p.decodeMode)
			if softRetry {
				// The reused engine is still in software mode
				// from the fallback; restore the configured mode.
				_ = video.SetHWDec(p.decodeMode.currentHWDecMode())
			}
		}
		video.live = p.live
		video.dvURL = opened.URL
		video.dvOpts = mpvOpenOptions(autoplay, p.live, mygo.Network.Status())
		if err := video.Open(opened.URL, video.dvOpts); err != nil {
			p.clearDoviMarker()
			p.openErr = playerErrorText(err)
			s.setPlaybackInactive(true)
			return
		}
		s.attachEngine(p, video, autoplay)
		return
	}
	if s.pip.separateLayer && s.pip.resigned {
		p.clearDoviMarker()
		p.openErr = "回到前台后重试播放"
		return
	}
	player, err := openPlayerVideo(s.win, opened.URL, autoplay, p.live, p.decodeMode)
	if err != nil {
		p.clearDoviMarker()
		if errors.Is(err, errors.ErrUnsupported) {
			p.openErr = "这个设备上播放器还用不了，在手机上打开试试"
		} else {
			p.openErr = playerErrorText(err)
		}
		return
	}
	s.attachEngine(p, player, autoplay)
}

func isSystemVideo(player videoEngine) bool {
	if _, ok := player.(*systemVideo); ok {
		return true
	}
	type systemMarker interface{ isSystemVideo() bool }
	m, ok := player.(systemMarker)
	return ok && m.isSystemVideo()
}

// downloadedBytes is the proxy session's upstream byte count,
// the download-progress evidence for the open watchdog.
func (p *playerState) downloadedBytes() (int64, bool) {
	if p.opened == nil {
		return 0, false
	}
	return p.opened.BytesDownloaded()
}

// engineOpenedState reports whether this engine produced picture.
// mpv's raw state separates Paused (picture, opened) from
// Buffering (not opened); videoplayer.State merges them.
func engineOpenedState(player videoEngine, st videoplayer.State, playRequested bool) bool {
	if video, ok := player.(*mpvVideo); ok {
		switch video.lastState {
		case mpv.StatePlaying, mpv.StatePaused, mpv.StateEnded:
			return true
		case mpv.StateBuffering, mpv.StateLoading, mpv.StateIdle, mpv.StateError:
			return false
		}
	}
	return st.Playing || st.Ended || (st.Ready && !playRequested)
}

// engineCacheEnd is the furthest cached-range end, buffer
// progress evidence for the open watchdog.
func engineCacheEnd(player videoEngine) time.Duration {
	video, ok := player.(*mpvVideo)
	if !ok || video.cached == nil {
		return 0
	}
	var end time.Duration
	for _, r := range video.cached.Peek() {
		if r.End > end {
			end = r.End
		}
	}
	return end
}

// handoffFailed lands a failed engine handoff on the existing
// error + retry UI instead of a silent black screen.
func (s *shell) handoffFailed(p *playerState, err error) {
	p.opening = false
	if err != nil {
		p.openErr = playerErrorText(err)
	} else {
		p.openErr = "播放打开失败，检查网络后重试"
	}
	s.refresh()
}

// dolbyHandoff recreates the engine as the P5 soft channel after
// in-play detection. Both opens failing lands on the error UI;
// the fallback is soft gpu, never the hardware normal engine
// (videotoolbox must not touch confirmed P5 frames).
func (s *shell) dolbyHandoff(p *playerState, player videoEngine, engineGeneration uint64, pos time.Duration, paused bool) {
	if s.player != p || p.player != player || p.engineGeneration != engineGeneration || p.closing || p.opened == nil {
		return
	}
	play := !paused && p.playRequested() && !s.playbackInactive && !p.backgroundPaused
	variant := iosDoviVariant(pos, s.doviRestoreEnabled())
	var markerGen uint64
	if variantNeedsMarker(variant) {
		markerGen = p.armDoviMarker()
	}
	player.Destroy()
	p.player = nil
	next, err := openVariantVideo(s.win, p.opened.URL, play, p.live, p.decodeMode, variant)
	if err == nil && isMPVVideo(next) {
		p.iosAttempt = 0 // new channel, fresh retry ladder
		s.attachEngine(p, next, play)
		s.refresh()
		return
	}
	if next != nil {
		next.Destroy()
	}
	if variantNeedsMarker(variant) {
		p.clearDoviMarkerGen(markerGen)
	}
	// P5 restore channel failed to open: soft gpu, wrong colours
	// but never hardware on P5 frames, never a dead player.
	fallback := iosWatchdogVariant(channelDoviSoft, pos)
	next, err = openVariantVideo(s.win, p.opened.URL, play, p.live, p.decodeMode, fallback)
	if err == nil && isMPVVideo(next) {
		p.iosAttempt = 0 // new channel, fresh retry ladder
		s.attachEngine(p, next, play)
		s.refresh()
		return
	}
	if next != nil {
		next.Destroy()
	}
	s.handoffFailed(p, err)
}

// probeClearHandoff recreates the normal engine once the probe
// clears the stream as not P5. Failure lands on the error UI.
func (s *shell) probeClearHandoff(p *playerState, player videoEngine, engineGeneration uint64, pos time.Duration, paused bool) {
	if s.player != p || p.player != player || p.engineGeneration != engineGeneration || p.closing || p.opened == nil {
		return
	}
	p.clearDoviMarker() // not P5: probe did its job
	play := !paused && p.playRequested() && !s.playbackInactive && !p.backgroundPaused
	player.Destroy()
	p.player = nil
	next, err := openVariantVideo(s.win, p.opened.URL, play, p.live, p.decodeMode, mpvVariant{start: pos})
	if err == nil && next != nil {
		p.iosAttempt = 0 // new channel, fresh retry ladder
		s.attachEngine(p, next, play)
		s.refresh()
		return
	}
	if next != nil {
		next.Destroy()
	}
	s.handoffFailed(p, err)
}

// retryDoviChannel walks the soft-only startup-error retries
// for a P5/probe engine (iosErrorRetries). Exhaustion lands on
// the visible error UI and clears the crash marker; hardware
// and the system player are never tried on these frames.
func (s *shell) retryDoviChannel(p *playerState, ch engineChannel, play bool) {
	pos := time.Duration(p.startPos * float64(time.Second))
	if p.vp.Position > pos {
		pos = p.vp.Position
	}
	retries := iosErrorRetries(ch, pos, s.doviRestoreEnabled())
	for p.iosAttempt < len(retries) {
		variant := retries[p.iosAttempt]
		p.iosAttempt++
		var markerGen uint64
		if variantNeedsMarker(variant) {
			markerGen = p.armDoviMarker()
		}
		next, err := openVariantVideo(s.win, p.opened.URL, play, p.live, p.decodeMode, variant)
		if err == nil && isMPVVideo(next) {
			s.attachEngine(p, next, play)
			s.refresh()
			return
		}
		if next != nil {
			next.Destroy()
		}
		if variantNeedsMarker(variant) {
			p.clearDoviMarkerGen(markerGen)
		}
	}
	// Soft retries exhausted. No hardware, no system
	// player (cannot play P5/MKV): visible error.
	p.clearDoviMarker()
	p.opening = false
	p.openErr = "播放打开失败，检查网络后重试"
	s.refresh()
	return
}

func (s *shell) attachEngine(p *playerState, player videoEngine, autoplay bool) {
	p.engineGeneration++
	engineGeneration := p.engineGeneration
	p.player = player
	// Per-engine open evidence starts clean: vp keeps the old
	// engine's Ready/position across a handoff, so the watchdog
	// and the startup-error ladder must not judge by it.
	posBaseline := p.vp.Position
	if start := time.Duration(p.startPos * float64(time.Second)); start > posBaseline {
		posBaseline = start
	}
	bytes, hasBytes := p.downloadedBytes()
	p.openProg.reset(time.Now(), posBaseline, bytes, hasBytes)
	p.openProg.cacheEnd = engineCacheEnd(player)
	p.watchdogPending = false
	if autoplay {
		p.bufferAfter = time.Now().Add(playerStartBufferDelay)
		if p.volumeAdjusted {
			player.SetVolume(p.playerVolume())
		}
	}
	p.updateScreenAwake(autoplay && !s.pip.resigned, mygo.Power.KeepAwake)
	s.loadPlaybackLevels(p)
	p.applySubtitleStyle()
	win := s.win
	if video, ok := player.(*mpvVideo); ok && runtime.GOOS == "ios" && !video.dvSoft {
		video.onDolbyVisionP5 = func(pos time.Duration, paused bool) {
			s.dolbyHandoff(p, player, engineGeneration, pos, paused)
		}
	}
	if video, ok := player.(*mpvVideo); ok && video.probe {
		video.onProbeClear = func(pos time.Duration, paused bool) {
			s.probeClearHandoff(p, player, engineGeneration, pos, paused)
		}
	}
	if video, ok := player.(*mpvVideo); ok && video.dvSoft {
		markerGen := p.doviMarkerGen
		go func() {
			time.Sleep(15 * time.Second)
			// Only clear this arm, and only if this engine is
			// still live: a newer P5 engine's marker must survive.
			s.update(func() {
				if s.player == p && p.player == player && p.engineGeneration == engineGeneration {
					p.clearDoviMarkerGen(markerGen)
				}
			})
		}()
	}
	// Open watchdog (iOS): an engine that never opens, never
	// progresses and never errors (probe waiting on track-list
	// notifications that stop arriving, demuxer stall) used to
	// sit on 正在打开… forever. After the timeout, retry once
	// on the channel's safe route, then fail visibly with
	// diagnostics. See iosfallback.
	if runtime.GOOS == "ios" && isMPVVideo(player) && !p.live {
		s.armOpenWatchdog(p, player, engineGeneration)
	}
	player.OnState(func(st videoplayer.State) {
		// OnState is on the UI thread. Position-only updates stay local to the slider and overlay.
		if s.player != p || p.player != player || p.engineGeneration != engineGeneration || p.closing {
			return
		}
		// Per-engine open evidence for the watchdog/ladder. This
		// runs before the vp==st early return below: identical
		// buffering states can still carry download progress.
		bytes, hasBytes := p.downloadedBytes()
		p.openProg.note(time.Now(), st.Ready,
			engineOpenedState(player, st, p.playRequested()),
			st.Position, engineCacheEnd(player), bytes, hasBytes)
		// A loadfile command can succeed before the demuxer opens the stream.
		// Fall back once, before playback starts, without reopening the session.
		system := isSystemVideo(player)
		if st.Error != "" {
			if video, ok := player.(*mpvVideo); ok && video.dv.consumeRevert() {
				// checkDolbyVisionP5 already reverted and reopened
				// this stream; destroying the engine here would kill
				// the reopen and fall through to the system player.
				return
			}
		}
		if st.Error != "" {
			// The process is alive to report this error, so it
			// was not a gpu-next crash: the marker must not leak
			// (covers Ready-then-error, which skips the ladder).
			p.clearDoviMarker()
		}
		if st.Error != "" && s.pip.active && s.pip.separateLayer {
			s.setPlaybackInactive(true)
		}
		backgroundEngineError := st.Error != "" && s.playbackInactive && p.backgroundPaused && p.openedReady
		if backgroundEngineError {
			// A native player can fail after the app has been hidden, even when
			// it was already Ready. Keep the proxy session for URL reuse.
			// It did not crash, so the P5 marker must not survive
			// into a later launch if the app dies in background.
			p.clearDoviMarker()
			p.recoveryRequested = true
			p.engineGeneration++
			player.Destroy()
			p.player = nil
		} else if st.Error != "" && !p.openProg.ready {
			if !system && p.opened != nil && !s.playbackInactive {
				play := p.playRequested() && !s.playbackInactive && !p.backgroundPaused
				if video, ok := player.(*mpvVideo); ok {
					if diag := video.diagText(); diag != "" {
						p.playDiag = diag + "\n客户端标识: " + mediaserver.ClientIdentity()
					}
				}
				ch := playerChannel(player)
				player.Destroy()
				p.player = nil
				// iOS: walk the mpv variant ladder (直连/软解/零拷贝)
				// before the system player, which cannot play
				// MKV/P5 at all. See ui_player_iosfallback.go.
				// P5/probe engines get soft-only retries instead:
				// the normal ladder starts with hardware decode,
				// which must never touch P5/suspect frames.
				if runtime.GOOS == "ios" && isMPVVideo(player) && ch != channelNormal {
					s.retryDoviChannel(p, ch, play)
					return
				}
				if runtime.GOOS == "ios" && isMPVVideo(player) {
					variants := iosMPVVariants(p.decodeMode, p.live)
					for p.iosAttempt+1 < len(variants) {
						p.iosAttempt++
						next, err := openVariantVideo(win, p.opened.URL, play, p.live, p.decodeMode, variants[p.iosAttempt])
						if err == nil && isMPVVideo(next) {
							s.attachEngine(p, next, play)
							s.refresh()
							return
						}
						if next != nil {
							next.Destroy()
						}
					}
				}
				// Hardware decoding failed to start: retry once in
				// software (hwdec=no) before the system player.
				// libmpv already falls back per stream for codecs
				// the hardware cannot take; this covers decoder
				// init failures that kill the whole file.
				if runtime.GOOS != "ios" && isMPVVideo(player) && p.decodeMode != decodeSoftware && !p.softFallbackUsed {
					p.softFallbackUsed = true
					if soft, err := openPlayerVideo(win, p.opened.URL, play, p.live, decodeSoftware); err == nil {
						s.attachEngine(p, soft, play)
						s.refresh()
						return
					}
				}
				if fallback, err := openFallbackVideo(win, p.opened.URL, play); err == nil {
					s.attachEngine(p, fallback, play)
					s.refresh()
					return
				}
				// Ladder exhausted: no engine remains, and the
				// P5 crash marker must not leak to the next launch.
				p.clearDoviMarker()
				p.opened.Close()
				p.opened = nil
				p.openedReady = false
				p.recoveryRequested = false
			} else {
				p.clearDoviMarker()
				player.Destroy()
				p.player = nil
				if p.opened != nil {
					p.opened.Close()
					p.opened = nil
					p.openedReady = false
					p.recoveryRequested = false
				}
			}
		}
		// Android can accept Pause only after preparation, which also starts autoplay.
		if p.player != nil && st.Playing && (!p.playRequested() || s.playbackInactive) {
			if p.backgroundPaused {
				player.SetVolume(0)
			}
			player.Pause()
		}
		if p.vp == st {
			return
		}
		// A play request made while Android was preparing could not start it.
		if p.player != nil && system && !p.vp.Ready && st.Ready && !st.Playing && p.playRequested() && !s.playbackInactive {
			player.Play()
		}
		now := time.Now()
		prev := p.vp
		if st.Playing && !prev.Playing && p.playRequested() && !s.playbackInactive && p.rate > 0 && p.rate != 1 {
			player.SetRate(p.rate)
		}
		if system && st.Ready && !prev.Ready && !p.live {
			go logging.Guard("prepareResumeFrame", prepareResumeFrame)
		}
		wasBuffering := p.playRequested() && !p.bufferAfter.IsZero() && !now.Before(p.bufferAfter)
		p.updatePlaybackProgress(st, now)
		p.updateScreenAwake(p.playRequested() && !s.playbackInactive && !s.pip.resigned, mygo.Power.KeepAwake)
		s.syncPiP(p)
		clockJumped := p.syncPlaybackClock(prev, st, now)
		p.seekPos = st.Position.Seconds()
		if p.seekValue != nil && !p.seekDragging {
			p.seekValue.Set(p.seekPos)
		}
		if st.Ready && !p.backgroundPaused && p.needsResumeSeek() {
			p.seekPlayback(player, time.Duration(p.startPos*float64(time.Second)))
			p.resumeTarget = p.startPos
		} else if p.resumeTarget > 0 && st.Position.Seconds() >= p.resumeTarget-min(2, p.resumeTarget/2) {
			p.resumeTarget = 0
		}
		if p.recorder != nil && p.canRecordPosition() {
			p.recorder.Progress(st.Position.Seconds(), st.Duration.Seconds(), st.Ended)
		}
		if st.Ready {
			s.maybeAutoSubtitle(p)
		}
		if st.Ready && st.Playing {
			s.maybeAutoSkip(p, st.Position)
		}
		if st.Ended && p.autoNext && !p.live && !s.playbackInactive && !p.backgroundPaused {
			s.advanceEpisode(p)
		}
		isBuffering := p.playRequested() && !p.bufferAfter.IsZero() && !now.Before(p.bufferAfter)
		if clockJumped || !st.Playing && prev.Position != st.Position {
			p.dmLayer.Repaint()
		}
		if playerLayoutChanged(prev, st) {
			s.refresh()
		} else if p.controlsChanged != nil && !p.seekDragging && (prev.Playing != st.Playing || wasBuffering != isBuffering) {
			p.controlsChanged.Notify()
		}
	})
}

// armOpenWatchdog (re)arms the open watchdog for this engine.
// Each arm bumps watchdogSeq so a superseded timer cannot fire
// against the new window's baselines. Scheduling is iOS-only;
// the seq/pending bookkeeping runs everywhere so foreground
// re-arm logic stays testable and harmless on Android.
func (s *shell) armOpenWatchdog(p *playerState, player videoEngine, engineGeneration uint64) {
	p.watchdogSeq++
	seq := p.watchdogSeq
	p.watchdogPending = false
	p.openProg.rearm(time.Now())
	if runtime.GOOS != "ios" {
		return
	}
	go func() {
		time.Sleep(openWatchdogTimeout)
		s.update(func() {
			if p.watchdogSeq == seq {
				s.openWatchdogFired(p, player, engineGeneration)
			}
		})
	}()
}

// maybeRearmOpenWatchdog re-arms after foreground/resume when the
// current engine still has not opened: a timer that expired in
// the background was deferred, not spent, and a wedged engine
// does not satisfy playbackNeedsRecovery.
func (s *shell) maybeRearmOpenWatchdog(p *playerState) {
	if p == nil || p.closing || p.live || p.player == nil || p.opened == nil ||
		p.openProg.opened || p.openErr != "" || p.vp.Error != "" || !isMPVVideo(p.player) {
		return
	}
	s.armOpenWatchdog(p, p.player, p.engineGeneration)
}

// openWatchdogFired runs on the UI thread openWatchdogTimeout after
// an iOS engine attached/re-armed. Judged by this engine's own
// open evidence (openProg), not vp.Ready: Buffering-then-silence
// and stale Ready from a previous engine both used to pass.
// Progress re-arms another window (slow network); background
// defers to foreground; wedged retries once on the channel's
// safe route, then fails visibly with diagnostics + retry.
func (s *shell) openWatchdogFired(p *playerState, player videoEngine, engineGeneration uint64) {
	same := s.player == p && p.player == player && p.engineGeneration == engineGeneration
	if same {
		// Sample live evidence the notifications may have missed:
		// download bytes, cache range, and mpv's own snapshot.
		now := time.Now()
		bytes, hasBytes := p.downloadedBytes()
		pos, cacheEnd := p.vp.Position, engineCacheEnd(player)
		ready, opened := p.openProg.ready, p.openProg.opened
		if video, ok := player.(*mpvVideo); ok && video.Player != nil {
			snap := video.Snapshot()
			if snap.Position > pos {
				pos = snap.Position
			}
			switch snap.State {
			case mpv.StatePlaying, mpv.StatePaused, mpv.StateEnded:
				ready, opened = true, true
			case mpv.StateBuffering:
				ready = true
			}
			for _, r := range snap.CachedRanges {
				if r.End > cacheEnd {
					cacheEnd = r.End
				}
			}
		}
		p.openProg.sample(now, ready, opened, pos, cacheEnd, bytes, hasBytes)
	}
	switch watchdogDecision(same, p.openProg.opened, p.openProg.progressed(),
		p.vp.Error != "" || p.openErr != "", p.closing,
		p.backgroundPaused || s.playbackInactive) {
	case watchdogNone:
		p.watchdogPending = false
		return
	case watchdogDefer:
		// Background expiry is not spent: foreground re-arms.
		p.watchdogPending = true
		return
	case watchdogRearm:
		s.armOpenWatchdog(p, player, engineGeneration)
		return
	}
	if p.opened == nil || s.win == nil {
		p.watchdogPending = false
		return
	}
	p.watchdogPending = false
	// Whatever channel wedged, its crash marker must not leak into
	// the next launch and disable restore again.
	p.clearDoviMarker()
	if video, ok := player.(*mpvVideo); ok {
		if diag := video.diagText(); diag != "" {
			p.playDiag = diag + "\n客户端标识: " + mediaserver.ClientIdentity()
		}
	}
	play := p.playRequested() && !s.playbackInactive && !p.backgroundPaused
	pos := time.Duration(p.startPos * float64(time.Second))
	if p.vp.Position > pos {
		pos = p.vp.Position
	}
	if p.openProg.pos > pos {
		pos = p.openProg.pos
	}
	ch := playerChannel(player)
	player.Destroy()
	p.player = nil
	p.opening = false
	if !p.openWatchdogUsed {
		p.openWatchdogUsed = true
		variant := iosWatchdogVariant(ch, pos)
		if next, err := openVariantVideo(s.win, p.opened.URL, play, p.live, p.decodeMode, variant); err == nil && isMPVVideo(next) {
			p.iosAttempt = 0 // new channel route, fresh retry ladder
			s.attachEngine(p, next, play)
			s.refresh()
			return
		} else if next != nil {
			next.Destroy()
		}
	}
	p.openErr = "播放打开超时，已自动换路重试仍失败，检查网络后重试"
	s.refresh()
}

// The seek bar, controls and danmaku update independently of video layout.
func playerLayoutChanged(prev, st videoplayer.State) bool {
	return prev.Ready != st.Ready || prev.Ended != st.Ended ||
		prev.Width != st.Width || prev.Height != st.Height ||
		prev.Duration != st.Duration || prev.Error != st.Error
}

// advanceEpisode plays the next episode in the line when one ends
// (the desktop's auto-next).
func (s *shell) advanceEpisode(p *playerState) {
	line, ok := p.currentLine()
	if !ok || p.epIdx+1 >= len(line.Episodes) {
		if s.pip.active && s.pip.separateLayer {
			s.setPlaybackInactive(true)
		}
		return
	}
	s.switchPlayerEpisode(p.epIdx + 1)
}

// switchPlayerEpisode flushes the old episode before looking up the new position.
func (s *shell) switchPlayerEpisode(idx int) {
	p := s.player
	if p == nil || p.closing || p.live || p.needsSourceDetail {
		return
	}
	if video, ok := p.player.(*mpvVideo); ok && s.pip.active && s.pip.separateLayer {
		p.engineGeneration++
		_ = video.Stop()
		s.finishEpisode(p, nil, true)
	} else {
		s.teardownEngine(p)
	}
	p.epIdx = idx
	p.startPos = 0
	// Version/audio choices belong to the old item.
	p.mediaSourceID = ""
	p.mediaAudioIndex = -1
	p.extSubLoaded = nil
	s.openCurrentEpisode(p)
}

// switchPlayerSource switches the detail source mid-playback,
// keeping the same-named/numbered episode and its position (the
// desktop rule); the detail reloads from the new source.
func (s *shell) switchPlayerSource(idx int) {
	p := s.player
	if p == nil || p.closing || p.live || idx == p.srcIdx || idx < 0 || idx >= len(p.sources) {
		return
	}
	p.srcIdx = idx
	s.loadPlayerSource(p)
}

func (s *shell) loadPlayerSource(p *playerState) {
	keepEp := ""
	if ep, ok := p.currentEpisode(); ok {
		keepEp = ep.Name
	}
	keepPos := p.vp.Position.Seconds()
	if !p.canRecordPosition() {
		keepPos = p.startPos
	}
	src := p.sources[p.srcIdx]
	ctx := p.beginPlayerRequest()
	p.needsSourceDetail = true
	s.teardownEngine(p)
	go logging.Guard("loadPlayerSource", func() {
		detail, err := s.svc.Detail(ctx, src.configID, src.entry, src.videoID)
		s.update(func() {
			if s.applyPlayerSource(p, ctx, detail, err, keepEp, keepPos) {
				s.openCurrentEpisode(p)
			}
		})
	})
}

func (s *shell) applyPlayerSource(p *playerState, ctx context.Context, detail catalog.Detail, err error, keepEp string, keepPos float64) bool {
	if s.player != p || p.episodeCtx != ctx || ctx.Err() != nil {
		return false
	}
	if err != nil {
		p.opening = false
		p.openErr = detailErrorText(err)
		return false
	}
	p.needsSourceDetail = false
	p.detail = detail
	p.lineIdx, p.epIdx, p.startPos = 0, 0, 0
	if keepEp != "" {
		for li, line := range detail.Sources {
			if ei := episodeIndexByName(line.Episodes, keepEp); ei >= 0 {
				p.lineIdx, p.epIdx, p.startPos = li, ei, keepPos
				break
			}
		}
	}
	p.epRevealed = -1
	return true
}

func (p *playerState) canRecordPosition() bool {
	return !p.backgroundPaused && p.vp.Ready && p.resumeTarget == 0 && !p.needsResumeSeek()
}

func (p *playerState) needsResumeSeek() bool {
	return !p.seeked && p.startPos > 0 &&
		(p.vp.Duration <= 0 || p.startPos < p.vp.Duration.Seconds()-store.HistoryEndSlackSeconds)
}

// teardownEngine stops the engine, flushes history and unmounts
// the proxy session (player first, per playback.Opened's contract).
func (s *shell) teardownEngine(p *playerState) {
	s.teardownEngineWithThumbnail(p, nil)
}

func (s *shell) teardownEngineWithThumbnail(p *playerState, thumbnail []byte) {
	s.cancelPendingPiP()
	s.stopPiPFrames()
	s.configurePiP(nil)
	if s.pip.separateLayer {
		s.pip.active = false
	}
	s.finishEpisode(p, thumbnail, false)
}

func (p *playerState) closeOpened() {
	if p.opened != nil {
		p.opened.Close()
		p.opened = nil
	}
	p.openedReady = false
	p.recoveryRequested = false
}

func (s *shell) finishEpisode(p *playerState, thumbnail []byte, keepEngine bool) {
	p.pictureTap = pictureTap{}
	p.pictureInput = pictureGesture{}
	p.bufferAfter = time.Time{}
	p.bufferSpeed = bufferDownloadSample{}
	p.updateScreenAwake(false, mygo.Power.KeepAwake)
	if p.recorder != nil {
		if p.canRecordPosition() {
			p.recorder.FinishWithThumbnail(p.vp.Position.Seconds(), p.vp.Duration.Seconds(), p.vp.Ended, thumbnail)
		}
		p.recorder = nil
	}
	// The episode ended without crashing, so the P5 marker clears
	// unconditionally: player==nil (ladder exhausted, handoff
	// failed) and PiP keepEngine episode switches used to leak it
	// into the next launch. A newer engine arms a fresh
	// generation afterwards; stale timers carry the old one.
	p.clearDoviMarker()
	p.watchdogPending = false
	p.watchdogSeq++ // invalidate any armed open-watchdog timer
	if p.player != nil && !keepEngine {
		p.engineGeneration++
		p.player.Destroy()
		p.player = nil
	}
	p.closeOpened()
}

func (p *playerState) updateScreenAwake(awake bool, keepAwake func(string, bool) func()) {
	if awake {
		if p.releaseAwake == nil {
			p.releaseAwake = keepAwake("NanPlayer 正在播放", true)
		}
	} else if p.releaseAwake != nil {
		p.releaseAwake()
		p.releaseAwake = nil
	}
}

func (s *shell) closePlayer() {
	p := s.player
	if p == nil || p.closing {
		return
	}
	p.closing = true
	s.configurePiP(nil)
	if p.resumeLookupCancel != nil {
		p.resumeLookupCancel()
	}
	if p.player != nil && p.recorder != nil && p.vp.Ready && p.vp.Error == "" && p.canRecordPosition() &&
		p.vp.Position > 0 && !p.vp.Ended {
		recorder, player := p.recorder, p.player
		width, height := p.vp.Width, p.vp.Height
		go logging.Guard("closePlayer", func() {
			var frame []byte
			defer s.update(func() {
				if s.player == p {
					if p.recorder != recorder {
						frame = nil
					}
					s.finishClosePlayer(p, frame)
				}
			})
			frame = player.resumeFrame(width, height)
		})
		return
	}
	s.finishClosePlayer(p, nil)
}

func (s *shell) finishClosePlayer(p *playerState, thumbnail []byte) {
	if p.cancel != nil {
		p.cancel()
	}
	s.teardownEngineWithThumbnail(p, thumbnail)
	p.restorePlaybackBrightness()
	if p.fullscreen {
		s.exitFullscreen(p)
	}
	s.player = nil
	s.pip.active = false
	s.loadContinueWatching()
}

// --- danmaku ---

func (s *shell) loadDanmakuPrefs(p *playerState) {
	prefs := defaultDanmakuPrefs()
	get := func(key string, out any) { _, _ = s.svc.GetSetting(key, out) }
	get(app.SettingDanmakuEnabled, &prefs.Enabled)
	get(app.SettingDanmakuSize, &prefs.Size)
	get(app.SettingDanmakuOpacity, &prefs.Opacity)
	get(app.SettingDanmakuSpeed, &prefs.Speed)
	get(app.SettingDanmakuArea, &prefs.Area)
	get(app.SettingDanmakuDensity, &prefs.Density)
	get(app.SettingDanmakuHideTop, &prefs.HideTop)
	get(app.SettingDanmakuHideBottom, &prefs.HideBottom)
	get(app.SettingDanmakuHideColor, &prefs.HideColor)
	get(app.SettingDanmakuMergeRepeat, &prefs.MergeRepeat)
	get(app.SettingDanmakuProtectSubtitle, &prefs.ProtectSubtitle)
	get(app.SettingDanmakuBlocked, &prefs.Blocked)
	p.dmPrefs = prefs.normalized()
	rows, gap := danmakuDensityParams(p.dmPrefs.Density)
	p.dmScreen.SetDensity(rows, gap)
}

// Only the search title and series preference survive a change of episode.
func (s *shell) resetEpisodeDanmaku(p *playerState) {
	p.dmStatus = danmakuStatusText("", 0, nil)
	p.dmSource, p.dmSuggested, p.dmCandidates = danmaku.Episode{}, nil, nil
	p.dmListTitle, p.dmQueryKey = "", ""
	p.dmSearching, p.dmPicking = false, false
	p.dmCounts, p.dmCounting = nil, 0
	s.setDanmakuComments(p, nil)
}

func (s *shell) useDanmaku(p *playerState, episode danmaku.Episode, comments []danmaku.Comment, manualTitle string) {
	s.setDanmakuComments(p, comments)
	p.dmSource, p.dmStatus, p.dmSuggested = episode, "", nil
	p.dmSeriesID = episode.AnimeID
	if manualTitle != "" {
		p.dmSeriesTitle = manualTitle
	}
	p.rememberDanmakuCount(episode.ID, len(comments))
}

// An explicit choice takes priority over a site's own track on later episodes.
func (s *shell) loadDanmaku(p *playerState, opened *playback.Opened) {
	if !p.dmPrefs.Enabled {
		p.dmStatus = "弹幕已关闭"
		return
	}
	ep, _ := p.currentEpisode()
	title, epName, preferred := p.danmakuTitle(), ep.Name, p.dmSeriesID
	index := -1
	if line, ok := p.currentLine(); ok && len(line.Episodes) > 1 {
		index = p.epIdx
	} else if epName == title {
		// A movie's only "episode" is named after the movie; passing
		// it as an episode name breaks feature matching (and a title
		// starting with digits would read as an episode number).
		epName = ""
	}
	useSource := p.dmSeriesTitle == "" && opened.Danmaku != ""
	episodeCtx, listTitle := p.episodeCtx, p.dmListTitle
	go logging.Guard("loadDanmaku", func() {
		ctx, cancel := context.WithTimeout(episodeCtx, 60*time.Second)
		defer cancel()
		if useSource {
			if comments, err := s.svc.DanmakuLoadSource(ctx, opened.Danmaku); err == nil && len(comments) > 0 {
				s.update(func() {
					if s.player == p && p.episodeCtx == episodeCtx && p.opened == opened && len(p.dmRaw) == 0 {
						s.setDanmakuComments(p, comments)
						p.dmSource, p.dmStatus = danmaku.Episode{Anime: title, Name: epName}, ""
					}
				})
				return
			}
		}
		result, err := s.svc.DanmakuMatchSeries(ctx, title, epName, index, preferred)
		s.update(func() {
			if s.player != p || p.episodeCtx != episodeCtx || p.opened != opened || len(p.dmRaw) > 0 || p.dmListTitle != listTitle {
				return
			}
			p.dmListTitle = title
			p.dmCandidates = result.Candidates
			p.dmSuggested = result.Episode
			p.dmStatus = danmakuStatusText(result.Status, len(result.Comments), err)
			if err == nil && result.Status == app.DanmakuMatched && len(result.Comments) > 0 {
				s.useDanmaku(p, *result.Episode, result.Comments, "")
			}
		})
	})
}

func (s *shell) setDanmakuComments(p *playerState, comments []danmaku.Comment) {
	p.dmRaw = comments
	p.dmScreen.Reset(filterDanmaku(comments, p.dmPrefs))
	p.dmLayouts = nil
}

// refilterDanmaku reapplies display filters after a prefs change.
func (s *shell) refilterDanmaku(p *playerState) {
	rows, gap := danmakuDensityParams(p.dmPrefs.Density)
	p.dmScreen.SetDensity(rows, gap)
	p.dmScreen.Reset(filterDanmaku(p.dmRaw, p.dmPrefs))
}

// --- view ---

func (s *shell) playerView() {
	p := s.player
	if p.fullscreen {
		s.playerStage(p, true)
		return
	}
	if s.player != p {
		return
	}
	// The page padding has already cleared the status inset, so the
	// 16:9 stage starts on the gradient rather than under the clock.
	s.playerStage(p, false)
	if s.player != p {
		return
	}
	// The indicator is an overlay, so a visible bar slices the
	// danmaku capsule and the section actions on the right.
	pageScroll().TrackScroll(keepScroll(&p.scroll)).Scrollbars(false).Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Padding(0, 0, 28, 0)).Children(func() {
			s.playerBelow(p)
		})
	})
}

// playerStage is the video area with danmaku overlay and controls.
// Portrait: 16:9 at the top of the page. Fullscreen: the landscape window.
func (s *shell) playerStage(p *playerState, fullscreen bool) {
	c := ui.Current()
	size := c.Size().Peek()
	width, height := size.Width, size.Height
	insets := c.SafeArea().Peek()
	top, right, bottom, left := insets.Top, insets.Right, insets.Bottom, insets.Left
	blocked := p.opening || p.openErr != "" || p.vp.Error != ""
	split := fullscreen && !blocked && p.hasLandscapeDrawer()
	doubleTap := !blocked && !p.closing && !c.WindowHidden().Peek() &&
		p.player != nil && p.pictureGesturesAvailable()
	if !doubleTap {
		p.pictureTap = pictureTap{}
	}
	gestures := doubleTap && width > 0
	if !gestures && p.player != nil && !p.pictureInput.started.IsZero() {
		p.finishPictureGesture(c.Now(), p.player, false)
	}
	pictureWidth := width
	if split {
		pictureWidth = landscapePictureWidth(width, left, right)
	}
	stage := ui.Box().Style(style.Width(style.Fill), style.Background(colVideoBG), style.Overflow(style.Clip))
	if fullscreen {
		stage.Style(style.Height(style.Fill))
		height -= top
	} else {
		stage.Style(style.AspectRatio(16.0/9.0), style.NoShrink(true))
		height = width * 9 / 16
	}
	stage.Children(func() {
		// Showing or hiding controls must not replace the native video view
		// or the pointer target of an in-progress hold or seek.
		controls := ui.NewSignal(struct{}{})
		p.controlsChanged = controls
		ui.OnCleanup(func() {
			if p.controlsChanged == controls {
				p.controlsChanged = nil
			}
		})
		frameTop, frameBottom := float32(0), float32(0)
		if split {
			frameTop = landscapeHeaderBand
			frameBottom = landscapeFrameBottom(bottom)
		}
		picture := ui.Box().Key("player-picture").Style(style.Position(style.Absolute), style.Left(0), style.Top(frameTop), style.Bottom(frameBottom), style.Width(pictureWidth), style.Overflow(style.Clip))
		var gesture ui.Reader[pictureGesture]
		picture.Children(func() {
			if blocked {
				s.playerStageNotice(p)
			} else if p.player != nil {
				playerVideo(p, pictureWidth, max(0, height-frameTop-frameBottom))
				if p.dmPrefs.Enabled && !p.live {
					p.danmakuOverlay()
				}
			}
			playerScrims()
			if !blocked && !p.locked {
				tap := ui.Box().Key("player-picture-input").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Bottom(0))
				single := func() {
					if split {
						p.panel = panelNone
						p.controlsUntil = c.Now().Add(4 * time.Second)
						s.refresh()
						return
					}
					if c.Now().Before(p.controlsUntil) && p.vp.Playing {
						p.controlsUntil = time.Time{}
					} else {
						p.controlsUntil = c.Now().Add(4 * time.Second)
					}
					controls.Notify()
				}
				if gestures {
					gesture = p.bindPictureGesture(tap, pictureWidth, height-frameTop-frameBottom, p.player, p.applyPictureLevel, single, func() { s.togglePlay(p) })
				} else {
					tap.OnClick(single)
				}
			}
			if !blocked {
				s.skipChapterButton(p)
			}
			tick := ui.NewSignal(struct{}{})
			ui.Dynamic(func() {
				controls.Get()
				tick.Get()
				if gesture != nil && gesture.Get().showing() {
					p.showPictureGesture()
					return
				}
				buffering := !blocked && p.showBuffering(tick.Notify)
				if p.locked {
					s.playerLockButton(p)
					return
				}
				if !blocked && !p.controlsVisible(c.Now()) {
					return
				}
				if !blocked && p.vp.Playing && p.panel == panelNone && p.controlsUntil.After(c.Now()) {
					ui.OnCleanup(c.After(p.controlsUntil.Sub(c.Now()), func() {
						if !p.seekDragging {
							controls.Notify()
						}
					}))
				}
				if !split {
					s.playerTitleRow(p, fullscreen, right, fullscreen)
				}
				if c.Now().Before(p.aspectToastUntil) {
					ui.Row().Style(style.Position(style.Absolute), style.Left(0), style.Right(0),
						style.Top(84), style.Justify(style.Center)).PassThrough(true).Children(func() {
						ui.Text("画幅："+aspectModeName(p.aspectMode)).Style(style.FontSize(15),
							style.FontWeight(style.Bold), style.TextColor(colText),
							style.Background(style.RGBA(13, 17, 28, 0.72)), style.Radius(999),
							style.Padding(8, 18))
					})
				}
				if fullscreen && !blocked {
					s.playerStreamInfo(p)
				} else if p.panel == panelNone {
					s.playerQualityBadge(p)
				}
				if fullscreen && !blocked {
					if !buffering {
						s.playerCenterControls(p)
					}
					s.playerLockButton(p)
				}
			})
		})
		ui.Dynamic(func() {
			controls.Get()
			if s.player != p || blocked || p.locked || (gesture != nil && gesture.Get().showing()) || !p.controlsVisible(c.Now()) {
				return
			}
			if split && p.hasLandscapeDrawer() {
				ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Height(landscapeHeaderBand), style.Background(colVideoBG)).PassThrough(true)
				s.playerTitleRow(p, true, width-pictureWidth, false)
				s.landscapeDrawer(p, pictureWidth)
				if bottom > 120 {
					return // Keep the transport row clear of the drawer while typing.
				}
			}
			s.playerBottomBar(p, fullscreen)
			if fullscreen && p.panel == panelSpeed {
				s.fullscreenPanel(p)
			}
		})
	})
}

func playerScrims() {
	ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Height(64), ui.GradientFill(topBarGradient)).PassThrough(true)
	ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(0), style.Height(72), ui.GradientFill(botBarGradient)).PassThrough(true)
}

// aspectRect is the native surface rect for a 画幅 mode. 适应 sizes
// the surface to the video's own aspect (letterbox painted by the
// stage). 填充/拉伸 must give mpv the full stage as its viewport:
// with a video-aspect surface panscan/keepaspect have nothing to
// crop or stretch, so the picture never changed on device.
func aspectRect(mode int, width, height float32, vw, vh int) ui.Rect {
	if mode == 1 || mode == 2 {
		return ui.Rect{W: width, H: height}
	}
	return fitRect(ui.Rect{W: width, H: height}, vw, vh)
}

func playerVideo(p *playerState, width, height float32) {
	video := p.player.view().PassThrough(true)
	// Native video is composited through its view. Keep the letterbox in the
	// painted stage so it uses the player's black background.
	rect := aspectRect(p.aspectMode, width, height, p.vp.Width, p.vp.Height)
	video.Style(style.Position(style.Absolute), style.Left(rect.X), style.Top(rect.Y), style.Width(rect.W), style.Height(rect.H))
	// The native surface's edge column renders as a faint vertical
	// seam against the black letterbox (seen on device at the
	// picture's right edge). Mask the picture edges with 2 DIP
	// black strips; the cropped sliver is invisible.
	for _, strip := range []struct{ left, top, w, h float32 }{
		{rect.X - 1, rect.Y, 2, rect.H},
		{rect.X + rect.W - 1, rect.Y, 2, rect.H},
		{rect.X, rect.Y - 1, rect.W, 2},
		{rect.X, rect.Y + rect.H - 1, rect.W, 2},
	} {
		ui.Box().Style(style.Position(style.Absolute), style.Left(strip.left), style.Top(strip.top),
			style.Width(strip.w), style.Height(strip.h), style.Background(colVideoBG)).PassThrough(true)
	}
}

func stageCenter() ui.Element {
	return ui.Column().Style(style.Position(style.Absolute), style.Left(16), style.Right(16), style.Top(0), style.Bottom(0), style.Align(style.Center), style.Justify(style.Center), style.Gap(8)).PassThrough(true)
}

func (s *shell) playerStageNotice(p *playerState) {
	stageCenter().Children(func() {
		if p.needsQuarkLogin && quarkWebLogin != nil {
			s.quarkLoginButton(p, func() { s.openCurrentEpisode(p) })
			return
		}
		message := p.openErr
		if p.opening {
			message = "正在打开…"
		} else if message == "" && p.vp.Error != "" {
			message = p.vp.Error
		} else if message == "" {
			message = "播放失败，检查网络后重试"
		}
		ui.Text(message).Style(style.FontSize(15), style.TextColor(colText), style.TextAlign(style.Center), style.MaxLines(3))
		if !p.opening && p.playDiag != "" {
			// Sanitized mpv log tail: screenshot-readable diagnosis.
			ui.Text(p.playDiag).Style(style.FontSize(11), style.TextColor(colMuted), style.TextAlign(style.Center), style.MaxLines(6))
		}
		if !p.opening {
			ui.Button("重试").OnClick(s.action(func() {
				if p.needsSourceDetail {
					s.loadPlayerSource(p)
				} else if p.backgroundPaused {
					s.resumeInterruptedPlayback(p)
				} else {
					s.teardownEngine(p)
					s.openCurrentEpisode(p)
				}
			}))
		}
	})
}

func (p *playerState) controlsVisible(now time.Time) bool {
	return p.panel != panelNone || p.backgroundPaused || !p.vp.Playing || now.Before(p.controlsUntil)
}

func (s *shell) togglePlay(p *playerState) {
	if p.player == nil || p.closing {
		return
	}
	// A tap in the foreground is still usable if the active event was missed.
	s.setPlaybackInactive(false)
	p.controlsUntil = time.Now().Add(4 * time.Second)
	if p.backgroundPaused {
		s.resumeInterruptedPlayback(p)
		return
	}
	if p.playRequested() {
		p.bufferAfter = time.Time{}
		p.player.Pause()
	} else {
		p.bufferAfter = time.Now().Add(playerStartBufferDelay)
		p.player.SetVolume(p.playerVolume())
		p.player.Play()
	}
	p.updateScreenAwake(p.playRequested() && !s.pip.resigned, mygo.Power.KeepAwake)
	s.syncPiP(p)
	s.refresh()
}

func (p *playerState) playbackNeedsRecovery() bool {
	return p.recoveryRequested && p.openedReady && (p.player == nil || p.opened == nil || p.vp.Error != "")
}

// recoverInterruptedPlayback rebuilds only the native engine when the proxy
// session is still owned by this episode. Re-resolve the episode if that
// session is gone or the engine cannot consume its URL.
func (s *shell) recoverInterruptedPlayback(p *playerState) {
	p.recoveryRequested = false
	p.openErr = ""
	p.vp = videoplayer.State{}
	p.seeked = false
	p.resumeTarget = 0
	if p.player != nil {
		p.engineGeneration++
		p.player.Destroy()
		p.player = nil
	}
	if p.opened != nil {
		s.startEngine(p, p.opened)
		if p.player != nil && p.openErr == "" {
			return
		}
		// The session was valid, but this device/window could not rebuild
		// the native player. Keep the error visible and wait for an explicit
		// retry instead of resolving a one-shot source again.
		p.closeOpened()
		return
	}
	s.openEpisode(p, true)
}

func (s *shell) resumeInterruptedPlayback(p *playerState) {
	s.setPlaybackInactive(false)
	p.backgroundPaused = false
	if p.player != nil && p.opened != nil && p.vp.Error == "" {
		p.bufferAfter = time.Now().Add(playerStartBufferDelay)
		if p.vp.Ready && p.startPos > 0 &&
			(p.vp.Position.Seconds()-p.startPos > 1 || p.startPos-p.vp.Position.Seconds() > 1) {
			p.player.Seek(time.Duration(p.startPos * float64(time.Second)))
			p.seeked = true
		}
		p.player.SetVolume(p.playerVolume())
		p.player.Play()
		p.updateScreenAwake(true, mygo.Power.KeepAwake)
		s.syncPiP(p)
		// Resuming an engine that never opened: its watchdog may
		// have expired (deferred) in the background. Re-arm.
		s.maybeRearmOpenWatchdog(p)
		return
	}
	// There is no usable engine/session left, so resolve the same episode.
	s.openEpisode(p, true)
}

func (p *playerState) displayTitle() string {
	if p.live {
		return p.liveName
	}
	if ep, ok := p.currentEpisode(); ok && ep.Name != "" && (p.mediaSession == nil || ep.Name != p.title) {
		return p.title + " · " + ep.Name
	}
	return p.title
}

const (
	landscapeHeaderTop  = 12
	landscapeHeaderSize = 34
	landscapeHeaderBand = landscapeHeaderTop + landscapeHeaderSize
	// landscapeTransportBar matches the fullscreen transport row:
	// 10px top padding, 36px controls, 12px bottom padding.
	landscapeTransportBar = 58
)

// playerTextButton is a small labelled pill in the title row.
func (s *shell) playerTextButton(label string, onClick func()) {
	ui.Text(label).Style(style.FontSize(13), style.FontWeight(style.Bold), style.TextColor(colText),
		style.Background(colPlayerControl), style.BorderWidth(1), style.BorderColor(colGlassBrd12),
		style.Radius(999), style.Padding(6, 10), style.NoShrink(true)).
		Role(ui.RoleButton).Label(label).OnClick(s.action(onClick))
}

func aspectModeName(mode int) string {
	switch mode {
	case 1:
		return "填充"
	case 2:
		return "拉伸"
	default:
		return "适应"
	}
}

// applyAspectMode pushes the 画幅 choice into mpv: 适应 letterboxes,
// 填充 panscans to fill (cropping), 拉伸 drops keepaspect.
func (s *shell) applyAspectMode(p *playerState) {
	v := p.mpv()
	if v == nil {
		return
	}
	switch p.aspectMode {
	case 1:
		_ = v.SetPropertyString("keepaspect", "yes")
		_ = v.SetPanscan(1)
	case 2:
		_ = v.SetPanscan(0)
		_ = v.SetPropertyString("keepaspect", "no")
	default:
		_ = v.SetPanscan(0)
		_ = v.SetPropertyString("keepaspect", "yes")
	}
}

func (s *shell) playerTitleRow(p *playerState, fullscreen bool, right float32, status bool) {
	c := ui.Current()
	left := c.SafeArea().Get().Left
	// The page handles the top inset. Keep the notch clear on the sides.
	// Fullscreen (no drawer) adds the SenPlayer status line above:
	// clock/speed, centered title, battery. The drawer split keeps
	// the single row so back and drawer-close share it.
	col := ui.Column().Style(style.Position(style.Absolute), style.Left(left), style.Right(right), style.Top(0), style.Padding(8, 14, 8, 14), style.Gap(6)).PassThrough(true)
	if fullscreen {
		col.Style(style.Top(landscapeHeaderTop), style.Padding(0, 14))
	}
	col.Children(func() {
		if status {
			s.playerStatusRow(p)
		}
		ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).PassThrough(true).Children(func() {
			if fullscreen {
				back := playerCircleButton(landscapeHeaderSize, "退出全屏", func() {
					ui.Text("‹").Style(style.FontSize(22), style.TextColor(colText))
				})
				back.OnClick(s.action(func() {
					s.exitFullscreen(p)
				}))
				if !p.live && p.mpv() != nil {
					s.playerTextButton("画幅·"+aspectModeName(p.aspectMode), func() {
						p.aspectMode = (p.aspectMode + 1) % 3
						p.aspectToastUntil = time.Now().Add(1400 * time.Millisecond)
						p.controlsUntil = time.Now().Add(4 * time.Second)
						s.applyAspectMode(p)
						if s.svc != nil {
							_ = s.svc.SetSetting(settingAspectMode, p.aspectMode)
						}
						go func() {
							time.Sleep(1500 * time.Millisecond)
							s.update(func() {})
						}()
					})
					s.playerTextButton("旋转", func() {
						p.rotateDeg = (p.rotateDeg + 90) % 360
						if v := p.mpv(); v != nil {
							_ = v.SetVideoRotate(p.rotateDeg)
						}
					})
				}
			} else {
				backControl("返回").OnClick(s.action(func() { s.closePlayer() }))
			}
			if (fullscreen && !status) || p.live {
				ui.Text(p.displayTitle()).Style(style.FontSize(14), style.FontWeight(style.Bold), style.TextColor(colText), ui.TextShadow(0, 1, 4, colTextSh), style.Grow(1), style.Basis(0), style.MinWidth(0), style.SingleLine(true), style.MaxLines(1))
			} else {
				ui.Box().Style(style.Grow(1), style.Basis(0))
			}
			if !p.live {
				if fullscreen {
					s.playerTextButton("音轨", func() { p.togglePanel(panelEnhance) })
					s.playerTextButton("字幕", func() { p.togglePanel(panelEnhance) })
					s.playerTextButton("章节", func() { p.togglePanel(panelEnhance) })
				}
				ui.Text("设置").Style(style.FontSize(13), style.FontWeight(style.Bold), style.TextColor(colText), style.Background(colPlayerControl), style.BorderWidth(1), style.BorderColor(colGlassBrd12), style.Radius(999), style.Padding(6, 12), style.NoShrink(true)).
					Role(ui.RoleButton).Label("播放设置").OnClick(s.action(func() {
					p.togglePanel(panelEnhance)
				}))
			}
		})
	})
}

func (s *shell) playerQualityBadge(p *playerState) {
	c := ui.Current()
	if p.opening || p.openErr != "" || p.vp.Error != "" {
		return
	}
	label := p.qualityBadge()
	if label == "" {
		return
	}
	right := c.SafeArea().Get().Right
	// Below the title row: at Top(12) the badge sat on the 设置
	// button at the row's right end (seen overlapping on device).
	ui.Text(label).Style(style.FontSize(11), style.FontWeight(style.Bold), style.TextColor(colText), style.LetterSpacing(0.4), style.Background(style.RGBA(13, 17, 28, 0.55)), style.Radius(6), style.Padding(3, 8), style.Position(style.Absolute), style.Right(right+14), style.Top(54))
}

// qualityBadge is the real picture class, never the mock's fixed 1080P.
// Once the player reports a frame size, that size wins. Before then, a
// source that named the rendition (4K, 原画, 高清) can stand in.
func (p *playerState) qualityBadge() string {
	if text := pixelQualityText(p.vp.Width, p.vp.Height); text != "" {
		return text
	}
	if p.opened == nil || p.opened.Stream < 0 || p.opened.Stream >= len(p.opened.Streams) {
		return ""
	}
	stream := p.opened.Streams[p.opened.Stream]
	if text := canonicalQuality(stream.Quality); text != "" {
		return text
	}
	if stream.IsOriginal {
		return "原画"
	}
	return strings.TrimSpace(stream.Label)
}

var canonicalQualities = map[string]string{
	"original": "原画", "origin": "原画", "raw": "原画",
	"4k": "4K", "uhd": "4K", "2160p": "4K",
	"2k": "2K", "qhd": "2K", "1440p": "2K",
	"fhd": "1080P", "1080p": "1080P", "1080": "1080P",
	"720p": "720P", "720": "720P",
	"480p": "480P", "480": "480P",
}

func canonicalQuality(q string) string {
	return canonicalQualities[strings.ToLower(strings.TrimSpace(q))]
}

// pixelQualityText names a frame by its short side. Only sizes that
// actually sit on a standard step use that step's name.
func pixelQualityText(w, h int) string {
	if w <= 0 || h <= 0 {
		return ""
	}
	lines := min(w, h)
	switch {
	case lines >= 2000:
		return "4K"
	case lines >= 1400 && lines < 1700:
		return "2K"
	case lines >= 1000 && lines <= 1200:
		return "1080P"
	case lines >= 700 && lines <= 780:
		return "720P"
	case lines >= 460 && lines <= 500:
		return "480P"
	default:
		return fmt.Sprintf("%dP", lines)
	}
}

// Player SVGs from Tabler Icons v3.34.1, under resources/icons/tabler/LICENSE.
//
//go:embed resources/icons/tabler/lock.svg
var playerLockedSVG []byte

//go:embed resources/icons/tabler/lock-open.svg
var playerUnlockedSVG []byte

//go:embed resources/icons/tabler/rewind-backward-10.svg
var playerRewindSVG []byte

//go:embed resources/icons/tabler/rewind-forward-10.svg
var playerForwardSVG []byte

var (
	playerLockedIcon   = ui.MustParseSVG(playerLockedSVG)
	playerUnlockedIcon = ui.MustParseSVG(playerUnlockedSVG)
	playerRewindIcon   = ui.MustParseSVG(playerRewindSVG)
	playerForwardIcon  = ui.MustParseSVG(playerForwardSVG)
)

func (s *shell) playerCenterControls(p *playerState) {
	ui.Row().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Bottom(0), style.Align(style.Center), style.Justify(style.Center), style.Gap(28)).PassThrough(true).Children(func() {
		if !p.live {
			s.playerNudge(p, false)
		}
		glyph, label := iconPlay, "播放"
		if p.playRequested() {
			glyph, label = iconPause, "暂停"
		}
		play := playerCircleButton(64, label, func() { iconFill(28, colText, glyph) })
		play.OnClick(s.action(func() {
			s.togglePlay(p)
		}))
		if !p.live {
			s.playerNudge(p, true)
		}
	})
}

func (s *shell) playerLockButton(p *playerState) {
	c := ui.Current()
	right := c.SafeArea().Get().Right
	icon, label := playerUnlockedIcon, "锁屏"
	if p.locked {
		icon, label = playerLockedIcon, "解锁"
	}
	ui.Column().Style(style.Position(style.Absolute), style.Right(16+right), style.Top(0), style.Bottom(0), style.Justify(style.Center)).PassThrough(true).Children(func() {
		lock := playerCircleButton(48, label, func() {
			ui.Icon(icon).Style(style.Width(22), style.Height(22), style.TextColor(colText)).PassThrough(true)
		})
		lock.OnClick(s.action(func() {
			p.locked = !p.locked
			if p.locked {
				p.panel = panelNone
			} else {
				p.controlsUntil = time.Now().Add(4 * time.Second)
			}
		}))
	})
}

// The skip length matches the labels and the 10 drawn in the Tabler SVGs.
const playerNudgeStep = 10 * time.Second

func (s *shell) playerNudge(p *playerState, forward bool) {
	icon, label, delta := playerRewindIcon, "快退10秒", -playerNudgeStep
	if forward {
		icon, label, delta = playerForwardIcon, "快进10秒", playerNudgeStep
	}
	btn := playerCircleButton(48, label, func() {
		ui.Icon(icon).Style(style.Width(28), style.Height(28), style.TextColor(colText)).PassThrough(true)
	})
	btn.OnClick(s.action(func() {
		s.nudgePlayback(p, delta)
	}))
}

func (s *shell) nudgePlayback(p *playerState, delta time.Duration) {
	if p.player == nil {
		return
	}
	p.seekPlayback(p.player, time.Duration(p.seekPos*float64(time.Second))+delta)
	p.controlsUntil = time.Now().Add(4 * time.Second)
}

func (s *shell) playerBottomBar(p *playerState, fullscreen bool) {
	c := ui.Current()
	insets := c.SafeArea().Get()
	right, bottom, left := insets.Right, insets.Bottom, insets.Left
	bar := ui.Row().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(0), style.Padding(10, 16, 12, 16), style.Gap(14), style.Align(style.Center)).PassThrough(true)
	if fullscreen {
		bar.Style(style.Left(left+14), style.Right(right+14), style.Bottom(bottom+12), style.Gap(12))
	}
	bar.Children(func() {
		if fullscreen && !p.live {
			s.playerSkip(p, -1)
		}
		s.playerPlayButton(p)
		if fullscreen && !p.live {
			s.playerSkip(p, 1)
		}
		s.playerSeek(p)
		if !p.live {
			s.playerDanmakuButton(p)
			{
				ui.Text(playerRateText(p.rate)).Style(style.FontSize(13), style.FontWeight(style.Bold), style.TextColor(colText), style.Padding(8, 4), style.NoShrink(true)).Role(ui.RoleButton).Label("倍速").OnClick(s.action(func() {
					s.cycleRate(p)
				}))
				if fullscreen {
					ui.Text("选集").Style(style.FontSize(13), style.FontWeight(style.Bold), style.TextColor(colText), style.Padding(8, 4), style.NoShrink(true)).
						Role(ui.RoleButton).OnClick(s.action(func() {
						p.togglePanel(panelEpisodes)
					}))
				}
				playerGlyphButton("更多", iconMore, true).OnClick(s.action(func() {
					p.togglePanel(panelMore)
				}))
			}
		}
		fsLabel := "全屏"
		if fullscreen {
			fsLabel = "退出全屏"
		}
		playerGlyphButton(fsLabel, iconFullscreen, false).OnClick(s.action(func() {
			if fullscreen {
				s.exitFullscreen(p)
			} else {
				s.enterFullscreen(p)
			}
		}))
	})
}

func (p *playerState) togglePanel(target int) {
	if p.panel == target {
		p.panel = panelNone
	} else {
		p.panel = target
	}
}

func (s *shell) playerPlayButton(p *playerState) {
	glyph, label := iconPlay, "播放"
	if p.playRequested() {
		glyph, label = iconPause, "暂停"
	}
	playerGlyphButton(label, glyph, true).OnClick(s.action(func() {
		s.togglePlay(p)
	}))
}

func (s *shell) playerSkip(p *playerState, dir int) {
	line, _ := p.currentLine()
	n := len(line.Episodes)
	label, glyph := "上一集", iconPrev
	disabled := p.epIdx <= 0
	next := p.epIdx - 1
	if dir > 0 {
		label, glyph = "下一集", iconNext
		disabled = n == 0 || p.epIdx+1 >= n
		next = p.epIdx + 1
	}
	btn := playerGlyphButton(label, glyph, true)
	if disabled {
		btn.Disabled(true).Style(ui.LiveOpacity(0.35))
	} else {
		btn.OnClick(s.action(func() { s.switchPlayerEpisode(next) }))
	}
}

func (s *shell) playerSeek(p *playerState) {
	if p.live {
		ui.Box().Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
		return
	}
	ui.Row().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(10), style.Align(style.Center)).Children(func() {
		hi := max(p.vp.Duration.Seconds(), 1)
		value := ui.NewSignal(p.seekPos)
		p.seekValue = value
		ui.OnCleanup(func() {
			if p.seekValue == value {
				p.seekValue = nil
				p.seekDragging = false
			}
		})
		seek := ui.SliderBase(value, 0, hi).Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Height(22), style.Padding(0, 7, 0, 7)).Label("播放进度")
		cached := videoCacheRanges(p.player)
		ui.Effect(func() {
			value.Get()
			if cached != nil {
				cached.Get()
			}
			seek.Repaint()
		})
		seek.Draw(func(paint *ui.Painter, r ui.Rect) {
			fraction := min(max(value.Peek()/hi, 0), 1)
			x0, x1 := r.X+7, r.X+r.W-7
			width := max(x1-x0, 0)
			trackY := r.Y + (r.H-4)/2
			paint.Fill(ui.Rect{X: x0, Y: trackY, W: width, H: 4}, style.RGBA(255, 255, 255, 0.28), 2)
			fillW := width * float32(fraction)
			paint.Fill(ui.Rect{X: x0, Y: trackY, W: fillW, H: 4}, colAccent, 2)
			// A seek can leave several separate buffered intervals. Tint the
			// played portion too so the user can see where rewind is cached.
			if cached != nil && p.vp.Duration > 0 {
				for _, span := range cached.Peek() {
					start := min(max(span.Start.Seconds()/hi, 0), 1)
					end := min(max(span.End.Seconds()/hi, 0), 1)
					if end > start {
						paint.Fill(ui.Rect{X: x0 + width*float32(start), Y: trackY, W: width * float32(end-start), H: 4}, style.RGBA(255, 255, 255, 0.42), 2)
					}
				}
			}
			paint.Fill(ui.Rect{X: x0 + fillW - 6.5, Y: r.Y + (r.H-13)/2, W: 13, H: 13}, style.RGB(255, 255, 255), 6.5)
		})
		c := ui.Current()
		commit := func() {
			if p.player != nil {
				p.seekPlayback(p.player, time.Duration(value.Peek()*float64(time.Second)))
				p.controlsUntil = c.Now().Add(4 * time.Second)
			}
		}
		// SliderBase updates the preview on every move. Only release should
		// interrupt the current download and seek to the new position.
		seek.OnPointer(func(e ui.PointerEvent) {
			if e.Button != 0 {
				return
			}
			switch e.Kind {
			case ui.PointerPress:
				p.seekDragging = true
			case ui.PointerRelease, ui.PointerCancel:
				if !p.seekDragging {
					return
				}
				p.seekDragging = false
				if e.Kind == ui.PointerRelease {
					commit()
				} else {
					value.Set(p.seekPos)
				}
				if p.controlsChanged != nil {
					p.controlsChanged.Notify()
				}
			}
		})
		seek.OnChange(func() {
			if !p.seekDragging { // Keyboard and accessibility actions.
				commit()
			}
		})
		ui.Text(func() string {
			return formatClock(time.Duration(value.Get()*float64(time.Second))) + "/" + formatClock(p.vp.Duration)
		}).Style(style.FontSize(11), style.TextColor(style.RGBA(255, 255, 255, 0.85)), style.NoShrink(true))
	})
}

func (s *shell) playerDanmakuButton(p *playerState) {
	ready := len(p.dmRaw) > 0
	// Enabled is the auto-danmaku state the user sees: accent while
	// searching/loaded, muted only when actually turned off. Not
	// ready must not look disabled — tapping opens the match panel
	// with the status （正在自动匹配/没找到，手动搜） instead of
	// silently doing nothing.
	color := colMuted
	label := "弹幕已关闭"
	if p.dmPrefs.Enabled {
		color = colAccent
		label = "弹幕"
		if !ready {
			status := strings.TrimSpace(p.dmStatus)
			if status == "" {
				status = "正在自动匹配…"
			}
			label = "弹幕：" + status
		}
	}
	btn := ui.Box().Style(style.Width(36), style.Height(36), style.NoShrink(true)).Role(ui.RoleButton).Label(label)
	btn.Children(func() {
		ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill), style.Align(style.Center), style.Justify(style.Center)).PassThrough(true).Children(func() {
			ui.Text("弹").Style(style.FontSize(14), style.FontWeight(style.Bold), style.TextColor(color))
		})
	})
	btn.OnClick(s.action(func() {
		if ready {
			s.toggleDanmaku(p)
		} else {
			p.togglePanel(panelDanmaku)
		}
	}))
}

func playerGlyphButton(label string, draw iconDraw, filled bool) ui.Element {
	btn := ui.Column().Style(style.Width(36), style.Height(36), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center)).
		Role(ui.RoleButton).Label(label)
	btn.Children(func() {
		if filled {
			iconFill(20, colText, draw)
		} else {
			iconBox(21, colText, draw)
		}
	})
	return btn
}

func playerCircleButton(size float32, label string, glyph func()) ui.Element {
	btn := ui.Column().Style(style.Width(size), style.Height(size), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center), style.Background(colPlayerControl), style.BorderWidth(1), style.BorderColor(colGlassBrd12), style.Radius(size/2)).
		Role(ui.RoleButton).Label(label)
	btn.Style(style.Pressed(style.Background(colAccentBrd), style.BorderColor(colAccent)))
	btn.Children(glyph)
	return btn
}

var playerRateCycle = []float64{1, 1.25, 1.5, 2, 0.5, 0.75}

var playerRateLabels = map[float64]string{0.5: "0.5x", 0.75: "0.75x", 1: "1.0x", 1.25: "1.25x", 1.5: "1.5x", 2: "2.0x"}

func playerRateText(rate float64) string {
	if s, ok := playerRateLabels[rate]; ok {
		return s
	}
	return rateLabel(rate)
}

func (s *shell) cycleRate(p *playerState) {
	next := playerRateCycle[0]
	for i, rate := range playerRateCycle {
		if rate == p.rate {
			next = playerRateCycle[(i+1)%len(playerRateCycle)]
			break
		}
	}
	p.applyPlaybackRate(next)
	p.controlsUntil = time.Now().Add(4 * time.Second)
}

func (p *playerState) applyPlaybackRate(rate float64) {
	p.setPlaybackRate(rate)
	if p.player != nil {
		// A positive native rate resumes playback when paused.
		if !p.playRequested() && !p.vp.Ended {
			p.bufferAfter = time.Now().Add(playerStartBufferDelay)
		}
		p.player.SetRate(rate)
	}
}

func (s *shell) enterFullscreen(p *playerState) {
	p.pictureTap = pictureTap{}
	p.fullscreen = true
	p.controlsUntil = time.Now().Add(4 * time.Second)
	mygo.SystemBars.SetHidden(true)
	mygo.SetOrientations(mygo.OrientationLandscape)
}

func (s *shell) exitFullscreen(p *playerState) {
	if p.player != nil {
		p.finishPictureGesture(time.Now(), p.player, false)
	}
	p.fullscreen = false
	p.pictureTap = pictureTap{}
	p.panel = panelNone
	mygo.SystemBars.SetHidden(false)
	mygo.SetOrientations(mygo.OrientationAny)
}

func (s *shell) toggleDanmaku(p *playerState) {
	p.dmPrefs.Enabled = !p.dmPrefs.Enabled
	s.saveSetting(app.SettingDanmakuEnabled, p.dmPrefs.Enabled)
	if p.dmPrefs.Enabled && len(p.dmRaw) == 0 && p.opened != nil {
		s.loadDanmaku(p, p.opened)
	}
}

// playerBelow is the portrait page under the stage: title, the
// danmaku capsule, episodes and either sources or danmaku matching.
func (s *shell) playerBelow(p *playerState) {
	if p.live {
		ui.Text("直播").Style(style.FontSize(13), style.TextColor(colMuted), style.Padding(14, 16, 0, 16))
		return
	}
	ui.Row().Style(style.Width(style.Fill), style.Padding(14, 16, 2, 16), style.Gap(10), style.Align(style.Center)).Children(func() {
		ui.Text(p.title).Style(style.FontSize(17), style.FontWeight(style.Bold), style.TextColor(colText), style.Grow(1), style.Basis(0), style.MinWidth(0), style.SingleLine(true), style.MaxLines(1))
		s.playerDanmakuCapsule(p)
	})
	s.playerEpisodes(p)
	if p.panel == panelDanmaku || p.panel == panelMore {
		s.portraitDanmaku(p)
	} else if p.panel == panelEnhance {
		s.portraitEnhance(p)
	} else {
		s.playerSources(p)
	}
}

func (s *shell) playerDanmakuCapsule(p *playerState) {
	ready := len(p.dmRaw) > 0
	on := ready && p.dmPrefs.Enabled
	fg, border := colMuted, style.RGBA(255, 255, 255, 0.16)
	if on {
		fg, border = colAccent, colAccent
	}
	chip := ui.Column().Style(style.Width(30), style.Height(30), style.NoShrink(true), style.Align(style.Center), style.Justify(style.Center), style.Background(style.RGBA(255, 255, 255, 0.08)), style.BorderWidth(1), style.BorderColor(border), style.Radius(15)).
		Role(ui.RoleButton).Label("弹幕设置")
	if ready && !on {
		chip.Style(ui.LiveOpacity(0.55))
	}
	chip.Children(func() {
		ui.Text("弹").Style(style.FontSize(13), style.FontWeight(style.Bold), style.TextColor(fg))
	})
	chip.OnClick(s.action(func() {
		p.panel = panelDanmaku
	}))
}

func (s *shell) playerEpisodes(p *playerState) {
	line, _ := p.currentLine()
	s.playerSection("选集", p.epsOpen, func() { p.epsOpen = !p.epsOpen })
	if len(line.Episodes) == 0 {
		ui.Text("这个源没有剧集").Style(style.FontSize(13), style.TextColor(colMuted), style.Padding(4, 16, 0, 16))
		return
	}
	showEpisodeChoices(episodeNames(line.Episodes), p.epIdx, p.epsOpen, keepScroll(&p.epScroll), &p.epRevealed, portraitEpisodeRowWidth(), 16, p.needsSourceDetail, func(i int) {
		defer s.refresh()
		if i != p.epIdx {
			s.switchPlayerEpisode(i)
		}
	})
}

func (s *shell) playerSection(title string, open bool, toggle func()) {
	ui.Row().Style(style.Width(style.Fill), style.Padding(14, 16, 8, 16), style.Align(style.Center)).Children(func() {
		ui.Text(title).Style(style.FontSize(13), style.FontWeight(style.Bold), style.TextColor(colText))
		ui.Box().Style(style.Grow(1), style.Basis(0))
		ui.Text(toggleLabel(open)).Style(style.FontSize(11), style.TextColor(colMuted)).OnClick(s.action(func() {
			toggle()
		}))
	})
}

func (s *shell) playerSources(p *playerState) {
	if len(p.sources) == 0 && len(p.detail.Sources) <= 1 {
		return
	}
	if len(p.sources) > 0 {
		s.playerSection("可选源", p.srcOpen, func() { p.srcOpen = !p.srcOpen })
		expandableChipStrip(p.srcOpen, 0, 2, func() {
			for i, src := range p.sources {
				label := src.label
				if ms := latencyText(src.latency); ms != "" {
					label += " " + ms
				}
				chip(label, i == p.srcIdx).OnClick(s.action(func() {
					if i != p.srcIdx {
						s.switchPlayerSource(i)
					}
				}))
			}
		})
	}
	if p.needsSourceDetail || len(p.detail.Sources) <= 1 {
		return
	}
	s.playerSection("线路", p.lineOpen, func() { p.lineOpen = !p.lineOpen })
	expandableChipStrip(p.lineOpen, 0, 2, func() {
		for i, line := range p.detail.Sources {
			chip(line.Name, i == p.lineIdx).OnClick(s.action(func() {
				if i != p.lineIdx {
					s.selectPlayerLine(p, i)
				}
			}))
		}
	})
}

func (s *shell) selectPlayerLine(p *playerState, idx int) {
	if p.closing {
		return
	}
	keep := ""
	if ep, ok := p.currentEpisode(); ok {
		keep = ep.Name
	}
	p.lineIdx = idx
	p.epIdx = 0
	if line, ok := p.currentLine(); ok {
		if ei := episodeIndexByName(line.Episodes, keep); ei >= 0 {
			p.epIdx = ei
		}
	}
	p.epRevealed = -1
	p.startPos = 0
	s.teardownEngine(p)
	s.openCurrentEpisode(p)
}

// --- panels ---

func (p *playerState) hasLandscapeDrawer() bool {
	return p.panel == panelEpisodes || p.panel == panelDanmaku || p.panel == panelMore || p.panel == panelEnhance
}

func landscapePictureWidth(width, left, right float32) float32 {
	usable := max(0, width-left-right)
	// Give the search fields and segmented settings room on compact phones.
	panel := max(usable*0.35, min(224, usable*0.45))
	return left + usable - panel
}

func landscapeFrameBottom(bottom float32) float32 {
	if bottom > 120 {
		return bottom + 8
	}
	return bottom + 12 + landscapeTransportBar
}

func (s *shell) landscapeDrawer(p *playerState, pictureWidth float32) {
	c := ui.Current()
	insets := c.SafeArea().Get()
	right, bottom := insets.Right, insets.Bottom
	const gutter = 8
	title := danmakuMatchTitle
	if p.panel == panelEpisodes {
		title = "播放列表"
	}
	if p.panel == panelEnhance {
		title = "播放设置"
	}
	ui.Row().Style(style.Position(style.Absolute), style.Left(pictureWidth), style.Right(0), style.Top(0), style.Height(landscapeHeaderBand), style.Padding(landscapeHeaderTop, gutter+right, 0, gutter), style.Align(style.Start)).Children(func() {
		s.panelHeader(p, title, landscapeHeaderSize)
	})
	// The body lines up with the picture. Its black is only a light veil;
	// the header band above stays solid black with the title row.
	drawer := ui.Column().Key(p.panel).Style(style.Position(style.Absolute), style.Left(pictureWidth), style.Right(0), style.Top(landscapeHeaderBand), style.Bottom(landscapeFrameBottom(bottom)), style.Padding(8, gutter+right, 4, gutter), style.Overflow(style.Clip)).
		Role(ui.RoleGroup).Label(title)
	// Flush to the right edge: highlight border on the left only,
	// so the drawer's content keeps its safe-area alignment.
	liquidGlassChrome(drawer).Style(style.BorderWidth(0, 0, 0, 1)).Children(func() {
		pageScroll().TrackScroll(keepScroll(&p.drawerScroll)).Scrollbars(false).Children(func() {
			ui.Column().Style(style.Width(style.Fill)).Children(func() { s.panelBody(p) })
		})
	})
}

// fullscreenPanel keeps the standalone speed selector over the picture.
func (s *shell) fullscreenPanel(p *playerState) {
	c := ui.Current()
	insets := c.SafeArea().Get()
	right, bottom := insets.Right, insets.Bottom
	catch := ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Bottom(0))
	catch.OnClick(s.action(func() { p.panel = panelNone }))
	panel := ui.Column().Style(style.Position(style.Absolute), style.Right(right+14), style.Top(64), style.Bottom(bottom+78), style.Width(340), style.MaxWidth(style.Percent(86)), style.Padding(8, 12, 12, 12), style.Gap(8), style.Radius(24), style.Overflow(style.Clip))
	liquidGlassChrome(panel).Children(func() {
		s.panelHeader(p, "倍速", 30)
		pageScroll().Scrollbars(false).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(func() {
				s.panelBody(p)
			})
		})
	})
}

const danmakuMatchTitle = "弹幕匹配"

// portraitDanmaku takes the sources' place below the episode list.
func (s *shell) portraitDanmaku(p *playerState) {
	c := ui.Current()
	insets := c.SafeArea().Peek()
	right, left := insets.Right, insets.Left
	ui.Column().Key("portrait-danmaku").Style(style.Width(style.Fill), style.Margin(10, 0, 0, 0), style.BorderColor(colLineSoft), style.Padding(8, 16+right, 12, 16+left), style.Gap(10), style.BorderWidth(1, 0, 0, 0)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Text(danmakuMatchTitle).Style(style.FontSize(14), style.FontWeight(style.Bold), style.TextColor(colText), style.Grow(1), style.Basis(0))
			close := ui.Column().Style(style.Width(30), style.Height(30), style.Align(style.Center), style.Justify(style.Center), style.Background(style.RGBA(10, 14, 26, 0.56)), style.BorderWidth(1), style.BorderColor(colGlassBrd12), style.Radius(15)).
				Role(ui.RoleButton).Label("关闭弹幕").Focusable()
			close.Children(func() { ui.Text("✕").Style(style.FontSize(13), style.TextColor(colMuted)) })
			close.OnClick(s.action(func() {
				p.panel = panelNone
			}))
		})
		s.danmakuMatchBody(p, false)
	})
}

func (s *shell) panelHeader(p *playerState, title string, buttonSize float32) {
	ui.Row().Style(style.Width(style.Fill), style.Height(landscapeHeaderSize), style.NoShrink(true), style.Align(style.Center)).Children(func() {
		ui.Text(title).Style(style.FontSize(14), style.FontWeight(style.Bold), style.TextColor(colText), style.Grow(1), style.Basis(0))
		close := playerCircleButton(buttonSize, "关闭面板", func() {
			ui.Text("✕").Style(style.FontSize(14), style.TextColor(colText))
		})
		close.OnClick(s.action(func() {
			p.panel = panelNone
		}))
	})
}

// playlistVersions renders the SenPlayer-style version cards at
// the top of the playlist drawer: thumbnail, name, and the
// 2160P · 24FPS · 时长 · 大小 meta line, current version
// highlighted and tappable to switch (keeping position).
func (s *shell) playlistVersions(p *playerState) {
	if p.opened == nil || len(p.opened.MediaVersions) == 0 {
		return
	}
	for i, src := range p.opened.MediaVersions {
		src := src
		selected := src.ID == p.opened.MediaSourceID
		bg := style.RGBA(255, 255, 255, 0.06)
		border := colGlassBrd12
		if selected {
			bg = style.RGBA(255, 255, 255, 0.16)
			border = colAccent
		}
		meta := versionMeta(src)
		if selected && p.vp.Duration > 0 {
			if meta != "" {
				meta += " · "
			}
			meta += formatClock(p.vp.Duration)
		}
		card := ui.Row().Style(style.Width(style.Fill), style.Gap(10), style.Align(style.Center),
			style.Padding(8), style.Background(bg), style.BorderWidth(1), style.BorderColor(border),
			style.Radius(12), style.Margin(0, 0, 8, 0)).
			Role(ui.RoleButton).Label("资源版本" + versionLabel(src, i)).Checked(selected)
		card.Children(func() {
			if p.pic != "" {
				posterImage(p.pic, 360).Style(style.Width(72), style.Height(44), style.NoShrink(true), style.Radius(8))
			} else {
				ui.Box().Style(style.Width(72), style.Height(44), style.NoShrink(true), style.Radius(8),
					style.Background(style.RGBA(255, 255, 255, 0.10)))
			}
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(3)).Children(func() {
				ui.Text(versionLabel(src, i)).Style(style.FontSize(14), style.FontWeight(style.Bold),
					style.TextColor(colText), style.SingleLine(true), style.MaxLines(1))
				if meta != "" {
					ui.Text(meta).Style(style.FontSize(12), style.TextColor(colMuted),
						style.SingleLine(true), style.MaxLines(1))
				}
			})
			if selected {
				ui.Text("✓").Style(style.FontSize(15), style.TextColor(colAccent), style.NoShrink(true))
			}
		})
		card.OnClick(s.action(func() {
			if !selected {
				s.switchMediaVersion(p, src.ID)
			}
		}))
	}
}

func (s *shell) panelBody(p *playerState) {
	switch p.panel {
	case panelDanmaku, panelMore:
		s.danmakuMatchBody(p, true)
	case panelEnhance:
		s.enhanceBody(p)
	case panelEpisodes:
		s.playlistVersions(p)
		line, _ := p.currentLine()
		if len(line.Episodes) == 0 {
			ui.Text("这个源没有剧集").Style(style.FontSize(13), style.TextColor(colMuted))
		} else {
			if p.opened != nil && len(p.opened.MediaVersions) > 0 {
				enhanceSection("选集")
			}
			showEpisodeChoices(episodeNames(line.Episodes), p.epIdx, true, nil, nil, landscapeEpisodeRowWidth(), 0, p.needsSourceDetail, func(i int) {
				if i != p.epIdx {
					p.panel = panelNone
					s.switchPlayerEpisode(i)
					s.refresh()
				}
			})
		}
		if len(p.sources) > 1 || len(p.detail.Sources) > 1 {
			s.playerSources(p)
		}
	case panelSpeed:
		for _, rate := range playerRateCycle {
			rate := rate
			optRow(playerRateText(rate), "", rate == p.rate).OnClick(s.action(func() {
				p.applyPlaybackRate(rate)
				p.panel = panelNone
			}))
		}
	}
}

func (p *playerState) danmakuTitle() string {
	if p.dmSeriesTitle != "" {
		return p.dmSeriesTitle
	}
	return p.title
}

func (p *playerState) syncDanmakuQuery() {
	if p.live {
		return
	}
	ep, ok := p.currentEpisode()
	key := p.title
	if ok {
		key += "\n" + ep.Name
	}
	if key == "" || key == p.dmQueryKey {
		return
	}
	p.dmQueryKey = key
	p.dmQuery = p.danmakuTitle()
	n := p.epIdx + 1
	if ok {
		if got := episodeNumberOf(ep.Name); got > 0 {
			n = got
		}
	}
	if n < 1 {
		n = 1
	}
	p.dmEp = fmt.Sprintf("%d", n)
}

func (s *shell) danmakuMatchBody(p *playerState, landscape bool) {
	p.syncDanmakuQuery()
	loaded := len(p.dmRaw) > 0
	if loaded {
		p.danmakuCurrentCard()
	}
	status := strings.TrimSpace(p.dmStatus)
	if status == "" && !loaded {
		status = "自动匹配中…"
	}
	suggested := p.dmSuggested != nil && !loaded
	if suggested {
		status = "已自动匹配 " + danmakuSourceLabel(*p.dmSuggested)
	}
	if status != "" {
		ui.Row().Key("danmaku-match-status").Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Padding(7, 10), style.Background(style.RGBA(255, 255, 255, 0.06)), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.09)), style.Radius(12), style.Margin(0, 0, 6, 0)).Children(func() {
			iconBox(22, colText, iconDanmaku)
			ui.Text(status).Style(style.FontSize(12.5), style.TextColor(colText), style.Grow(1), style.Basis(0), style.MinWidth(0), style.MaxLines(2))
			if suggested {
				danmakuUseButton("使用自动匹配", p.dmPicking).OnClick(s.action(func() {
					s.pickDanmakuCandidate(p, *p.dmSuggested)
				}))
			}
		})
	}
	var title, episode ui.Element
	fields := ui.Row().Key("danmaku-search").Style(style.Width(style.Fill), style.Gap(6), style.Align(style.Center), style.Margin(0, 0, 4, 0)).Children(func() {
		submit := s.action(func() { s.searchDanmaku(p) })
		title = textInput(&p.dmQuery).OnSubmit(submit).
			Keyboard(ui.KeyboardSearch).ReturnKey(ui.ReturnSearch).
			Placeholder("片名").Style(style.FontSize(12.5), style.Background(style.RGBA(255, 255, 255, 0.07)), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.12)), style.Radius(999), style.Padding(8, 14), style.Grow(1), style.Basis(0), style.MinWidth(0)).Label("片名")

		episode = textInput(&p.dmEp).OnSubmit(submit).Keyboard(ui.KeyboardNumber).
			Placeholder("集").Style(style.FontSize(12.5), style.Background(style.RGBA(255, 255, 255, 0.07)), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.12)), style.Radius(999), style.Padding(8, 8), style.Width(52), style.NoShrink(true), style.TextAlign(style.Center)).Label("集数")

		search := ui.Text("搜索").Style(style.FontSize(12.5), style.TextColor(colText), style.TextAlign(style.Center), style.Background(style.RGBA(255, 255, 255, 0.12)), style.Radius(999), style.Padding(8, 16), style.NoShrink(true)).
			Role(ui.RoleButton)
		search.OnClick(submit)
	})
	c := ui.Current()
	ui.Watch(c.SafeArea().Get, func(insets, _ ui.Insets) {
		if insets.Bottom > 120 && (title.Focused() || episode.Focused()) {
			ui.OnCleanup(c.After(0, func() { fields.ScrollIntoView(ui.ScrollIntoViewOptions{Align: style.Center}) }))
		}
	})
	if p.dmSearching {
		ui.Text("搜索中…").Style(style.FontSize(12.5), style.TextColor(colMuted))
	}
	for i, cand := range p.dmCandidates {
		plat, title := danmakuCandidateLabel(cand)
		row := ui.Row().Key(i).Style(style.Width(style.Fill), style.Align(style.Center), style.Gap(8), style.Padding(6, 10), style.Background(style.RGBA(255, 255, 255, 0.05)), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.08)), style.Radius(12), style.Margin(0, 0, 5, 0))
		ui.Watch(row.InView(ui.InViewOptions{}).Get, func(shown, _ bool) {
			if shown {
				s.countDanmakuCandidate(p, cand.ID)
			}
		})
		row.Children(func() {
			danmakuPlatformMark(plat)
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0)).Children(func() {
				danmakuScrollingTitle(title)
				ui.Text(p.danmakuCandidateCountText(cand.ID)).Style(style.FontSize(11), style.TextColor(colMuted), style.SingleLine(true))
			})
			danmakuUseButton("使用 "+plat+" "+title, p.dmPicking).OnClick(s.action(func() {
				s.pickDanmakuCandidate(p, cand)
			}))
		})
	}
	if landscape {
		ui.Text("弹幕设置").Style(style.FontSize(12), style.TextColor(colMuted), style.Padding(8, 0, 2, 0))
	}
	s.danmakuDensityRow(p)
	s.danmakuSizeRow(p)
	if !landscape {
		s.danmakuOpacityRow(p)
		offset := clampDanmakuOffset(time.Duration(p.dmOffset * float64(time.Second)))
		danmakuValueRow("延迟偏移", fmt.Sprintf("%.1fs", offset.Seconds()))
	}
	protect := "关"
	if p.dmPrefs.ProtectSubtitle {
		protect = "开"
	}
	row := danmakuValueRow("防挡字幕", protect).Style(style.BorderWidth(0))
	row.Role(ui.RoleCheckBox).Label("防挡字幕").Checked(p.dmPrefs.ProtectSubtitle)
	row.OnClick(s.action(func() {
		p.dmPrefs.ProtectSubtitle = !p.dmPrefs.ProtectSubtitle
		s.saveSetting(app.SettingDanmakuProtectSubtitle, p.dmPrefs.ProtectSubtitle)
	}))
}

func danmakuUseButton(label string, busy bool) ui.Element {
	return ui.Text("使用").Style(style.FontSize(12), style.TextColor(style.RGB(255, 255, 255)), style.TextAlign(style.Center), style.Background(colAccent), style.Radius(999), style.Padding(6, 14), style.NoShrink(true)).
		Role(ui.RoleButton).Label(label).Disabled(busy)
}

func danmakuSourceLabel(ep danmaku.Episode) string {
	plat, title := danmakuCandidateLabel(ep)
	if plat == title || plat == "弹幕" {
		return title
	}
	return plat + " · " + title
}

func danmakuCandidateLabel(ep danmaku.Episode) (plat, title string) {
	name := strings.TrimSpace(ep.Name)
	plat = "弹幕"
	if strings.HasPrefix(name, "【") {
		if end := strings.Index(name, "】"); end > len("【") {
			plat = name[len("【"):end]
			name = strings.TrimSpace(name[end+len("】"):])
		}
	}
	switch plat {
	case "腾讯":
		plat = "腾讯视频"
	case "芒果":
		plat = "芒果TV"
	}
	anime := strings.TrimSpace(ep.Anime)
	if metadata := strings.LastIndex(anime, " 【"); metadata >= 0 && strings.Contains(anime[metadata:], "】 from ") {
		anime = anime[:metadata]
	}
	title = strings.TrimSpace(anime + " " + name)
	if title == "" {
		title = plat
	}
	return plat, title
}

func danmakuValueRow(label, value string) ui.Element {
	row := ui.Row().Style(style.Width(style.Fill), style.Padding(6, 0), style.Align(style.Center), style.BorderColor(style.RGBA(255, 255, 255, 0.06)), style.BorderWidth(0, 0, 1, 0))
	row.Children(func() {
		ui.Text(label).Style(style.FontSize(12.5), style.TextColor(colMuted))
		ui.Box().Style(style.Grow(1), style.Basis(0))
		ui.Text(value).Style(style.FontSize(12.5), style.TextColor(colText), style.NoShrink(true))
	})
	return row
}

func (s *shell) danmakuSegmentedRow(label string, labels []string, selected int, onChange func(int)) {
	ui.Row().Style(style.Width(style.Fill), style.Padding(6, 0), style.Align(style.Center), style.BorderColor(style.RGBA(255, 255, 255, 0.06)), style.BorderWidth(0, 0, 1, 0)).Children(func() {
		ui.Text(label).Style(style.FontSize(12.5), style.TextColor(colMuted))
		ui.Box().Style(style.Grow(1), style.Basis(0))
		idx := ui.NewSignal(selected)
		danmakuSegments(label, idx, labels).OnChange(s.action(func() {
			if i := idx.Peek(); i >= 0 && i < len(labels) {
				onChange(i)
			}
		}))
	})
}

func (s *shell) danmakuDensityRow(p *playerState) {
	values := []string{"low", "", "high"}
	idx := 1
	for i, value := range values {
		if value == p.dmPrefs.Density {
			idx = i
		}
	}
	s.danmakuSegmentedRow("密度", []string{"稀疏", "适中", "密集"}, idx, func(i int) {
		p.dmPrefs.Density = values[i]
		s.saveSetting(app.SettingDanmakuDensity, p.dmPrefs.Density)
		s.refilterDanmaku(p)
	})
}

func (s *shell) danmakuSizeRow(p *playerState) {
	sizes := []float64{16, 22, 30}
	idx := 1
	if p.dmPrefs.Size < 19 {
		idx = 0
	} else if p.dmPrefs.Size > 26 {
		idx = 2
	}
	s.danmakuSegmentedRow("字号", []string{"小", "中", "大"}, idx, func(i int) {
		p.dmPrefs.Size = sizes[i]
		s.saveSetting(app.SettingDanmakuSize, p.dmPrefs.Size)
	})
}

func (s *shell) danmakuOpacityRow(p *playerState) {
	ui.Row().Style(style.Width(style.Fill), style.Padding(6, 0), style.Gap(12), style.Align(style.Center), style.BorderColor(style.RGBA(255, 255, 255, 0.06)), style.BorderWidth(0, 0, 1, 0)).Children(func() {
		ui.Text("不透明度").Style(style.FontSize(12.5), style.TextColor(colMuted), style.NoShrink(true))
		percent := ui.NewSignal(p.dmPrefs.Opacity * 100)
		slider := ui.StepSlider(percent, 10, 100, 1).Label("弹幕不透明度").Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
		// Preview during a drag, persist on release, and undo canceled touches.
		saved, held := p.dmPrefs.Opacity, false
		save := func() {
			if p.dmPrefs.Opacity != saved {
				saved = p.dmPrefs.Opacity
				s.saveSetting(app.SettingDanmakuOpacity, saved)
			}
		}
		slider.OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				held = true
			case ui.PointerCancel:
				held = false
				percent.Set(saved * 100)
				p.dmPrefs.Opacity = saved
				p.dmLayer.Repaint()
			case ui.PointerRelease:
				held = false
				save()
			}
		})
		slider.OnChange(func() {
			p.dmPrefs.Opacity = percent.Peek() / 100
			p.dmLayer.Repaint()
			if !held {
				save()
			}
		})
		ui.Textf("%.0f%%", percent).Style(style.FontSize(12.5), style.TextColor(colText), style.Width(38), style.NoShrink(true), style.TextAlign(style.End))
	})
}

func danmakuSegments(label string, selected *ui.Signal[int], labels []string) ui.Element {
	parts := ui.SegmentedBase(selected)
	return parts.Group.Label(label).Style(style.Background(style.RGBA(255, 255, 255, 0.08)), style.Radius(999), style.Padding(2)).Children(func() {
		for i, label := range labels {
			segment := parts.Segment().Style(style.Radius(999), style.Padding(4, 10))
			fg := colMuted
			if i == selected.Peek() {
				segment.Style(style.Background(style.RGBA(255, 255, 255, 0.18)))
				fg = style.RGB(255, 255, 255)
			}
			segment.Children(func() { ui.Text(label).Style(style.FontSize(11), style.TextColor(fg), style.NoWrap(true)) })
		}
	})
}

func (s *shell) searchDanmaku(p *playerState) {
	if p.dmSearching {
		return
	}
	title := strings.TrimSpace(p.dmQuery)
	if title == "" {
		title = p.title
	}
	episode := p.dmEp
	p.dmSearching = true
	ctx := p.episodeCtx
	go logging.Guard("searchDanmaku", func() {
		candidates, err := s.svc.DanmakuSearch(ctx, title, episode)
		s.update(func() {
			if s.player != p || p.episodeCtx != ctx {
				return
			}
			p.dmSearching = false
			p.dmSuggested = nil
			if err != nil {
				p.dmStatus = "搜索失败，检查网络后重试"
				return
			}
			p.dmCandidates, p.dmListTitle = candidates, title
			for id, count := range p.dmCounts {
				if count == danmakuCountUnavailable {
					delete(p.dmCounts, id)
				}
			}
			if len(candidates) == 0 {
				p.dmStatus = danmakuStatusText(app.DanmakuEmpty, 0, nil)
			}
		})
	})
}

func (s *shell) pickDanmakuCandidate(p *playerState, cand danmaku.Episode) {
	if p.dmPicking {
		return
	}
	p.dmPicking = true
	title := p.dmListTitle
	if title == "" {
		title = p.danmakuTitle()
	}
	ctx := p.episodeCtx
	panel := p.panel
	go logging.Guard("pickDanmakuCandidate", func() {
		comments, err := s.svc.DanmakuComments(ctx, cand.ID)
		s.update(func() {
			if s.player != p || p.episodeCtx != ctx {
				return
			}
			p.dmPicking = false
			p.dmSuggested = nil
			if err != nil || len(comments) == 0 {
				p.dmStatus = "弹幕没拉到，检查网络后重试"
				return
			}
			s.useDanmaku(p, cand, comments, title)
			if !p.dmPrefs.Enabled {
				p.dmPrefs.Enabled = true
				s.saveSetting(app.SettingDanmakuEnabled, true)
			}
			if p.panel == panel {
				p.panel = panelNone
				p.controlsUntil = time.Now().Add(4 * time.Second)
			}
		})
	})
}

// --- danmaku overlay ---

// danmakuOverlay draws scrolling comments over the playback area, including
// letterboxing. Screen.Frame derives every position from media time.
func (p *playerState) danmakuOverlay() {
	p.dmLayer = ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Bottom(0)).PassThrough(true).Label("弹幕画面").
		Draw(func(paint *ui.Painter, r ui.Rect) {
			if !p.vp.Ready || p.vp.Error != "" {
				return
			}
			picture := fitRect(r, p.vp.Width, p.vp.Height)
			prefs := p.dmPrefs
			area := danmakuAreaRect(picture, r, float32(prefs.Area), prefs.ProtectSubtitle)
			// Scale the overlay only so saved sizes keep their preset and slider position.
			const mobileFontScale = 0.85
			size := float32(prefs.Size * mobileFontScale)
			if area.W <= 0 || area.H < size*1.4 {
				return
			}
			position := p.estimatedMediaPosition(paint.Now()) + clampDanmakuOffset(time.Duration(p.dmOffset*float64(time.Second)))
			opacity := float32(prefs.Opacity)
			p.dmMeasureSize = size
			p.dmMeasureOp = danmakuOpacityByte(opacity)
			sprites := p.dmScreen.Frame(position, area.W, area.H, size, float32(prefs.Speed), p.measureFn())
			p.paintDanmaku(paint, area, sprites, size, opacity)
			if p.vp.Playing {
				if len(sprites) > 0 {
					paint.AnimationFrame()
				} else if next, ok := p.dmScreen.Next(); ok && next > position {
					rate := max(p.effectivePlaybackRate(), 0.1)
					paint.RepaintAfter(min(time.Second, time.Duration(float64(next-position)/rate)))
				}
			}
		})
}

// fitRect letterboxes a video of w×h pixels inside r.
func fitRect(r ui.Rect, w, h int) ui.Rect {
	if w <= 0 || h <= 0 {
		return r
	}
	scale := min(r.W/float32(w), r.H/float32(h))
	pw, ph := float32(w)*scale, float32(h)*scale
	return ui.Rect{X: r.X + (r.W-pw)/2, Y: r.Y + (r.H-ph)/2, W: pw, H: ph}
}

// danmakuAreaRect lays out comments within the playback bounds and keeps
// subtitle protection aligned with the bottom of the video picture.
func danmakuAreaRect(picture, bounds ui.Rect, fraction float32, protectSubtitle bool) ui.Rect {
	top, limit := bounds.Y+12, bounds.Y+bounds.H-12
	if protectSubtitle {
		band := max(float32(48), picture.H*0.14)
		limit = min(limit, picture.Y+picture.H-band)
	}
	usable := max(float32(0), limit-top)
	return ui.Rect{X: bounds.X, Y: top, W: bounds.W, H: usable * fraction}
}
