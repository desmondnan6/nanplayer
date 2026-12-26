// Package playback is the wiring between a site's Play result and a
// playable loopback URL: resolve Parse/JX pages and pan shares, pick a
// stream, register it on the local proxy, and record watch history.
// It owns no player; the host hands Opened.URL to the video player.
//
// The proxy listens on 127.0.0.1 over plain HTTP. Whether iOS ATS and
// the Android cleartext allowlist accept it is a device-verification
// item (docs/phase0.md #4); nothing here configures platform policy.
package playback

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/danmaku"
	"github.com/arixbit/xiaomu-mobile/internal/httpx"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
	"github.com/arixbit/xiaomu-mobile/internal/proxy"
	"github.com/arixbit/xiaomu-mobile/internal/resolve"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// Service owns the shared loopback proxy and the history store for one
// app run. The host creates one at startup and closes it on exit.
type Service struct {
	store   *store.Store
	quality string
	sniff   resolve.Sniffer

	mu sync.Mutex
	px *proxy.Proxy

	// playSite fetches one episode's raw Playback; library.PlaySite in
	// production, a fake in tests.
	playSite func(ctx context.Context, configID int64, platform string, entry library.Entry, line string, episode catalog.Episode, assets string) (catalog.Playback, error)
}

// New builds a Service over the history store. quality is the
// preferred stream quality ("auto", "4k", "2k", "1080p", "original";
// the settings playback.quality preference); "" means auto. The proxy
// starts lazily on the first Open, like the desktop's ensureProxy.
func New(st *store.Store, quality string) *Service {
	return &Service{
		store:    st,
		quality:  normalizeQuality(quality),
		playSite: library.PlaySite,
	}
}

func normalizeQuality(q string) string {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "4k", "2k", "1080p", "original":
		return strings.ToLower(strings.TrimSpace(q))
	default:
		return "auto"
	}
}

// SetSniffer installs the web-page sniffer used when a Parse/JX page
// cannot be resolved by inspection or the config's parsers. Mobile
// has no browser sniffer yet; nil (the default) skips that step.
func (s *Service) SetSniffer(sniff resolve.Sniffer) { s.sniff = sniff }

// Close stops the loopback proxy. Opened streams stop working.
func (s *Service) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.px == nil {
		return nil
	}
	err := s.px.Close()
	s.px = nil
	return err
}

func (s *Service) ensureProxy() (*proxy.Proxy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.px != nil {
		return s.px, nil
	}
	px, err := proxy.StartSessions()
	if err != nil {
		return nil, err
	}
	s.px = px
	return px, nil
}

// Opened is one playable stream on the loopback proxy.
type Opened struct {
	URL      string           // 127.0.0.1 URL for the player
	Filename string           // real file name (subtitle lookup, container guess)
	Danmaku  string           // the site's danmaku hint, may be empty
	Streams  []catalog.Stream // all renditions when the source offered several
	Stream   int              // index into Streams, -1 when the source gave one address

	// Media-server track/chapter metadata (Emby/Jellyfin only).
	MediaTracks   []mediaserver.StreamTrack
	MediaChapters []mediaserver.Chapter
	Transcoding   bool // server conversion: audio switch re-negotiates
	// MediaVersions lists the item's media source versions
	// （资源版本）; MediaSourceID is the one playing.
	MediaVersions []mediaserver.MediaSourceInfo
	MediaSourceID string

	svc *Service
	id  string // proxy session id

	// onClose runs once when the stream is closed (stopping a
	// media-server transcode job). It must not block the caller.
	onClose   func()
	closeOnce sync.Once
}

func (o *Opened) proxy() *proxy.Proxy {
	if o == nil || o.svc == nil {
		return nil
	}
	o.svc.mu.Lock()
	defer o.svc.mu.Unlock()
	return o.svc.px
}

// BytesDownloaded reports the bytes received from upstream for this stream.
func (o *Opened) BytesDownloaded() (int64, bool) {
	if px := o.proxy(); px != nil {
		return px.SessionBytesDownloaded(o.id)
	}
	return 0, false
}

// Close unmounts the proxy session and runs the close hook (for a
// media-server transcode, telling the server to stop encoding). The
// player must be stopped first. Safe to call more than once.
func (o *Opened) Close() {
	if o == nil {
		return
	}
	o.closeOnce.Do(func() {
		if px := o.proxy(); px != nil {
			px.RemoveSession(o.id)
		}
		if o.onClose != nil {
			o.onClose()
		}
	})
}

// EpisodeRequest identifies one episode to open.
type EpisodeRequest struct {
	ConfigID int64
	Platform string
	Entry    library.Entry
	Line     string
	Episode  catalog.Episode
	Assets   string
	Parsers  []config.Parser
}

// OpenEpisode turns one episode into a playable loopback URL,
// mirroring the desktop resolvePlay: a pan-link episode resolves
// through the pan package without opening the site. JAR episode IDs
// are opaque, including IDs containing share links. Everything else
// goes through library.PlaySite, then Open. Failures are *library
// Failure values, logged once (docs/logging.md §6).
func (s *Service) OpenEpisode(ctx context.Context, req EpisodeRequest) (*Opened, error) {
	start := time.Now()
	var play catalog.Playback
	var err error
	if req.Entry.Site.Kind != config.KindCSP && pan.IsPanLink(req.Episode.ID) {
		play, err = pan.ResolveEpisode(ctx, req.Episode.ID)
		if err != nil {
			return nil, s.fail(ctx, req, err, start)
		}
	} else {
		play, err = s.playSite(ctx, req.ConfigID, req.Platform, req.Entry, req.Line, req.Episode, req.Assets)
		if err != nil {
			// PlaySite already classified and logged this failure.
			return nil, err
		}
	}
	opened, err := s.Open(ctx, play, req.Parsers)
	if err != nil {
		return nil, s.fail(ctx, req, err, start)
	}
	return opened, nil
}

// fail normalizes a playback-layer failure and logs the one Warn line
// per failed source request (docs/logging.md §6).
func (s *Service) fail(ctx context.Context, req EpisodeRequest, err error, start time.Time) error {
	failure := &library.Failure{Class: library.Classify(err), Err: err}
	name := req.Entry.Site.Name
	if name == "" {
		name = req.Entry.Site.Key
	}
	logging.Warn(ctx, "source request failed",
		slog.String("source", name),
		slog.Int64("config_id", req.ConfigID),
		slog.String("op", "Play"),
		slog.String("class", string(failure.Class)),
		logging.Err(failure.Err),
		slog.Int64("elapsed_ms", time.Since(start).Milliseconds()),
	)
	return failure
}

// Open turns a site's raw Playback into a playable loopback URL:
// PanShare links expand through the pan package, Parse/JX pages go
// through the resolver with the config's parsers, and multi-stream
// results pick by quality preference. The media address and its
// headers are registered as an isolated proxy session (headers bound
// to the media origin, filename extension preserved), so the player
// only ever sees 127.0.0.1. Errors are raw; OpenEpisode is the
// classified, logged path.
func (s *Service) Open(ctx context.Context, play catalog.Playback, parsers []config.Parser) (*Opened, error) {
	// Select a CatVod rendition before resolving it: each choice may be
	// a parser page, a share, direct media or a callback on the spider.
	spider := play.Spider
	defer func() {
		if spider != nil {
			spider.Close()
		}
	}()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var streams []catalog.Stream
	var idx int
	if play.Jar && len(play.Streams) > 0 {
		stream, i, _ := pickStream(play, s.quality)
		streams, idx = play.Streams, i
		play.URL, play.Headers, play.Streams = stream.URL, stream.Headers, nil
	}
	resolved, err := s.resolve(ctx, play, parsers)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	resolved.Jar = play.Jar
	if play.Jar {
		resolved.Danmaku = danmaku.JarSource(resolved.Danmaku)
	}
	resolved.Spider = nil
	if strings.HasPrefix(resolved.URL, proxy.SpiderPrefix) {
		resolved.Spider = spider
	}
	opened, err := s.openResolved(ctx, resolved)
	if err != nil {
		return nil, err
	}
	if resolved.Spider != nil {
		spider = nil
	}
	if streams != nil {
		opened.Streams, opened.Stream = streams, idx
	}
	if err := ctx.Err(); err != nil {
		opened.Close()
		return nil, err
	}
	return opened, nil
}

// OpenMedia resolves a media server item (direct play, remux, or
// server transcode — whichever the server negotiates) and opens the
// stream through the same loopback proxy as site playback. Only the
// proxy receives the token. Closing the opened stream stops the
// server's encoding job when one is running.
func (s *Service) OpenMedia(ctx context.Context, session mediaserver.Session, itemID string) (*Opened, float64, error) {
	return s.OpenMediaWithAudio(ctx, session, itemID, -1)
}

// OpenMediaWithAudio pins a transcode/remux to one server audio
// stream index (-1 = server default); direct play ignores it because
// mpv switches audio inside the file.
func (s *Service) OpenMediaWithAudio(ctx context.Context, session mediaserver.Session, itemID string, audioIndex int) (*Opened, float64, error) {
	return s.OpenMediaWithAudioAndSource(ctx, session, itemID, audioIndex, "")
}

// OpenMediaWithAudioAndSource additionally pins a media source
// version by MediaSourceId ("" = server-best).
func (s *Service) OpenMediaWithAudioAndSource(ctx context.Context, session mediaserver.Session, itemID string, audioIndex int, sourceID string) (*Opened, float64, error) {
	play, err := mediaserver.ResolvePlaybackWithAudioAndSource(ctx, session, itemID, audioIndex, sourceID)
	if err != nil {
		return nil, 0, err
	}
	stop := func() {
		if !play.Transcoding {
			return
		}
		go logging.Guard("stopTranscoding", func() {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			_ = mediaserver.StopTranscoding(ctx, session, play.PlaySessionID)
		})
	}
	if err := ctx.Err(); err != nil {
		stop()
		return nil, 0, err
	}
	var position float64
	if s.store != nil {
		h, err := s.store.MediaHistory(session.Product.StorageServerID(session.ServerID), session.UserID, itemID)
		if err == nil && (h.Duration <= 0 || h.Position < h.Duration-store.HistoryEndSlackSeconds) {
			position = h.Position
		}
	}
	refresh := func(ctx context.Context) (string, map[string]string, error) {
		fresh, err := mediaserver.ResolvePlaybackWithAudioAndSource(ctx, session, itemID, audioIndex, sourceID)
		if err != nil {
			return "", nil, err
		}
		return fresh.URL, fresh.Headers, nil
	}
	opened, err := s.openResolvedRefresh(ctx, catalog.Playback{URL: play.URL, Headers: play.Headers}, refresh)
	if err != nil {
		stop()
		return nil, 0, err
	}
	opened.onClose = stop
	opened.MediaTracks, opened.MediaChapters, opened.Transcoding = play.Tracks, play.Chapters, play.Transcoding
	opened.MediaVersions, opened.MediaSourceID = play.Versions, play.MediaSourceID
	return opened, position, nil
}

// resolve mirrors the desktop resolvePlay post-Play steps: pan share
// expansion, stream passthrough, then page resolution.
func (s *Service) resolve(ctx context.Context, play catalog.Playback, parsers []config.Parser) (catalog.Playback, error) {
	if play.Jar {
		if play.PanShare != "" {
			return catalog.Playback{}, fmt.Errorf("JAR 暂不支持调用网盘账号")
		}
		if !strings.HasPrefix(play.URL, proxy.SpiderPrefix) && !httpx.PublicHTTPS(play.PlayURL+play.URL) {
			return catalog.Playback{}, httpx.ErrPublicHTTPS
		}
	}
	if play.PanShare != "" {
		resolved, err := pan.ResolveEpisode(ctx, play.PanShare)
		if err != nil {
			return catalog.Playback{}, err
		}
		if resolved.Danmaku == "" {
			resolved.Danmaku = play.Danmaku
		}
		return resolved, nil
	}
	if strings.HasPrefix(play.URL, proxy.SpiderPrefix) || (play.Jar && !play.Parse && !play.JX && play.PlayURL == "") {
		return play, nil
	}
	if len(play.Streams) > 0 {
		return play, nil
	}
	resolver := resolve.Resolver{Parsers: parsers, Sniff: s.sniff}
	if play.Jar {
		return resolveJar(ctx, resolver, play)
	}
	return resolver.Resolve(ctx, play)
}

func (s *Service) openResolved(ctx context.Context, play catalog.Playback) (*Opened, error) {
	return s.openResolvedRefresh(ctx, play, nil)
}

// openResolvedRefresh additionally wires a 401/403 refresh: the proxy
// re-asks for a fresh playback session (new PlaySessionId/URL) and
// retries once, instead of handing the player a dead 403. Media
// servers reject stale play sessions this way; the iOS retry ladder
// reopens the same loopback URL, so without refresh every retry
// replays the same rejected session.
func (s *Service) openResolvedRefresh(ctx context.Context, play catalog.Playback, refresh func(ctx context.Context) (string, map[string]string, error)) (*Opened, error) {
	px, err := s.ensureProxy()
	if err != nil {
		return nil, fmt.Errorf("代理启动失败：%w", err)
	}
	cfg := proxy.SessionConfig{URL: play.URL, Headers: play.Headers, Filename: play.Filename}
	idx := -1
	var streams []catalog.Stream
	if stream, i, ok := pickStream(play, s.quality); ok {
		cfg = proxy.SessionConfig{URL: stream.URL, Headers: stream.Headers, Filename: stream.Filename}
		idx, streams = i, play.Streams
	}
	cfg.ParserHeaders = play.ParserHeaders
	cfg.Refresh = refresh
	if play.Jar || play.Spider != nil {
		cfg.Lifetime = ctx
	}
	if play.Spider != nil && strings.HasPrefix(cfg.URL, proxy.SpiderPrefix) {
		if _, err := proxy.SpiderParams(cfg.URL); err != nil {
			return nil, err
		}
		cfg.Spider = play.Spider
		cfg.Headers = nil
		cfg.Filename = "stream"
	} else if cfg.Lifetime != nil && !httpx.PublicHTTPS(cfg.URL) {
		return nil, httpx.ErrPublicHTTPS
	} else if err := checkMediaURL(cfg.URL); err != nil {
		return nil, err
	}
	id, localURL := px.RegisterSession(cfg)
	if id == "" {
		return nil, fmt.Errorf("播放代理已关闭")
	}
	return &Opened{
		URL:      localURL,
		Filename: effectiveFilename(cfg.Filename, cfg.URL),
		Danmaku:  play.Danmaku,
		Streams:  streams,
		Stream:   idx,
		svc:      s,
		id:       id,
	}, nil
}

// pickStream mirrors the desktop selectPlaybackStream: an explicit
// URL match wins, else the quality preference decides.
func pickStream(play catalog.Playback, quality string) (catalog.Stream, int, bool) {
	if len(play.Streams) == 0 {
		return catalog.Stream{}, -1, false
	}
	for i, s := range play.Streams {
		if s.URL == play.URL {
			return s, i, true
		}
	}
	idx := pan.PickPreferredStream(play.Streams, quality)
	if idx < 0 || idx >= len(play.Streams) {
		idx = 0
	}
	return play.Streams[idx], idx, true
}

func checkMediaURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("播放地址无效（需要 http/https）")
	}
	return nil
}

// effectiveFilename falls back to the media URL's base name so the
// subtitle layer always has a name to look up by.
func effectiveFilename(filename, rawURL string) string {
	if name := strings.TrimSpace(filename); name != "" {
		return name
	}
	if u, err := url.Parse(rawURL); err == nil {
		if base := path.Base(u.Path); base != "." && base != "/" {
			return base
		}
	}
	return ""
}

// OpenFile opens one file from a user-added WebDAV/SMB/FTP server: the
// fileserver client serves it through the loopback proxy with Range
// forwarding, so credentials never reach the player. onClose (may be
// nil) runs when the stream closes.
func (s *Service) OpenFile(ctx context.Context, filename string, serve func(http.ResponseWriter, *http.Request), onClose func()) (*Opened, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	px, err := s.ensureProxy()
	if err != nil {
		return nil, fmt.Errorf("代理启动失败：%w", err)
	}
	id, localURL := px.RegisterSession(proxy.SessionConfig{
		Filename: filename, Handler: serve, OnClose: onClose,
	})
	if id == "" {
		return nil, fmt.Errorf("播放代理已关闭")
	}
	return &Opened{URL: localURL, Filename: filename, Stream: -1, svc: s, id: id}, nil
}
