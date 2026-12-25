// The UI-facing data service: one method set per prototype page
// （主页 / 片库 / 直播 / 设置）, over store + importer + library +
// douban. Semantics follow the desktop where it has a verified
// behavior (continue-watching filter, follow new-episode marking,
// discovery cache-then-fetch); everything else is a thin orchestration
// of the frozen layers. No UI lives here.
package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/douban"
	"github.com/arixbit/xiaomu-mobile/internal/importer"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// ErrNoStore is returned by write methods when Bootstrap could not
// open any store (the fully degraded mode). Read methods return empty
// results instead, so pages render their empty states.
var ErrNoStore = errors.New("app: store unavailable")

// Settings keys the service layer knows by name. Everything else goes
// through the generic Get/SetSetting; danmaku display keys beyond the
// on/off switch have no frozen names yet (schema-v1 §2.7 lists the
// topics, the desktop keeps a preferences struct), so they are not
// invented here.
const (
	SettingLogLevel        = logging.LevelSettingKey
	SettingPlaybackQuality = qualitySettingKey
	SettingDanmakuEnabled  = "danmaku.enabled"
)

// continueWatchingLimit mirrors the desktop home strip cap.
const continueWatchingLimit = 6

// Service is the data surface the four pages call. It is safe to use
// with a nil store (degraded bootstrap): reads come back empty,
// writes return ErrNoStore.
type Service struct {
	store    *store.Store
	dir      string
	platform string
	secrets  secrets.Store

	// panMu guards panCreds, the in-memory snapshot of the stored
	// pan credentials (mirrored into pan.SetDefaultCredentials).
	panMu    sync.Mutex
	panCreds pan.Credentials

	mediaMu sync.Mutex

	doubanOnce sync.Once

	// Injectable seams; nil means the production wiring. Tests in
	// this package set them to fakes.
	fetch      config.Fetcher
	opener     library.Opener
	detailFn   func(ctx context.Context, configID int64, platform string, entry library.Entry, videoID string, assets string) (catalog.Detail, error)
	douban     *douban.Client
	newDanmaku func() (danmakuSource, error)
	updateURL  string // test override for GitHub releases; empty uses the normal update flow
}

// NewService builds the service over a bootstrapped App.
func NewService(a *App) *Service {
	s := &Service{platform: library.CurrentPlatform()}
	if a != nil {
		s.store = a.Store
		s.dir = a.Dir
		s.secrets = a.Secrets
	}
	return s
}

// --- 主页 ---

// ContinueWatching returns the home resume list, newest first,
// unfinished and not hidden (store semantics, desktop EndSlack).
// limit <= 0 means the desktop strip size. An empty result means the
// page hides the whole section.
func (s *Service) ContinueWatching(limit int) ([]store.History, error) {
	if s.store == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = continueWatchingLimit
	}
	return s.store.ContinueWatchingHome(limit)
}

// ContinueWatchingForAccount is ContinueWatching scoped to the
// currently selected server account (storage server id + user id).
func (s *Service) ContinueWatchingForAccount(limit int, siteKey, mediaUser string) ([]store.History, error) {
	if s.store == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = continueWatchingLimit
	}
	return s.store.ContinueWatchingHomeForAccount(limit, siteKey, mediaUser)
}

// MediaPosition returns the locally saved resume position (seconds)
// for one item on one server account, 0 when none or finished. The
// detail play button labels this when the server reports no resume.
func (s *Service) MediaPosition(siteKey, mediaUser, itemID string) float64 {
	if s.store == nil {
		return 0
	}
	h, err := s.store.MediaHistory(siteKey, mediaUser, itemID)
	if err != nil || (h.Duration > 0 && h.Position >= h.Duration-store.HistoryEndSlackSeconds) {
		return 0
	}
	return h.Position
}

// PlaybackHistory returns every media playback record for the record
// page, newest first, finished titles included.
func (s *Service) PlaybackHistory(limit int) ([]store.History, error) {
	if s.store == nil {
		return nil, nil
	}
	if limit <= 0 {
		limit = 100
	}
	return s.store.ListMediaHistory(limit)
}

// MediaLastUsed maps "siteKey\x00userID" to newest playback time.
func (s *Service) MediaLastUsed() (map[string]int64, error) {
	if s.store == nil {
		return nil, nil
	}
	return s.store.MediaLastUsed()
}

// SearchHistory returns recent search queries, newest first.
func (s *Service) SearchHistory(limit int) ([]string, error) {
	if s.store == nil {
		return nil, nil
	}
	return s.store.ListSearchHistory(limit)
}

// RecordSearch stores one query (trimmed; empty is a no-op). The
// store caps the list at store.SearchHistoryLimit.
func (s *Service) RecordSearch(query string) error {
	if s.store == nil {
		return ErrNoStore
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil
	}
	return s.store.RecordSearch(query)
}

// ClearSearchHistory removes all recorded queries.
func (s *Service) ClearSearchHistory() error {
	if s.store == nil {
		return ErrNoStore
	}
	return s.store.ClearSearchHistory()
}

// SearchAll fans one keyword out over the current config's searchable
// sites, streaming one library.SiteResult per site (success page or
// normalized Failure), and records the query in search history first
// (best-effort: a history write failure never blocks the search).
// With no current config it returns store.ErrNotFound — the import
// guide state. An empty keyword is a no-op.
func (s *Service) SearchAll(ctx context.Context, keyword string, emit func(library.SiteResult)) error {
	return s.scanSearch(ctx, keyword, true, func(_ int64, r library.SiteResult) { emit(r) })
}

// TitleMatch is one source's matching video in the config that was searched.
type TitleMatch struct {
	ConfigID int64
	Entry    library.Entry
	Video    catalog.Video
	Latency  time.Duration
}

// LookupTitleSources streams one exact title match per source without recording
// a search history entry for opening a discovery poster.
func (s *Service) LookupTitleSources(ctx context.Context, title string, emit func(TitleMatch)) error {
	key := store.NameKey(title)
	if key == "" {
		return nil
	}
	return s.scanSearch(ctx, title, false, func(configID int64, r library.SiteResult) {
		if r.Failure != nil {
			return
		}
		for _, video := range r.Page.Videos {
			if video.ID != "" && store.NameKey(video.Name) == key {
				emit(TitleMatch{ConfigID: configID, Entry: r.Entry, Video: video, Latency: r.Duration})
				return
			}
		}
	})
}

func (s *Service) scanSearch(ctx context.Context, keyword string, record bool, emit func(int64, library.SiteResult)) error {
	if s.store == nil {
		return ErrNoStore
	}
	keyword = strings.TrimSpace(keyword)
	if keyword == "" {
		return nil
	}
	if record {
		_ = s.RecordSearch(keyword)
	}
	configID, entries, err := importer.CurrentEntries(s.store)
	if err != nil {
		return err
	}
	return library.ScanEntries(ctx, configID, s.platform, entries, library.Options{
		Assets:      s.JarAssets(),
		Query:       keyword,
		Interactive: true,
		Opener:      s.opener,
	}, func(r library.SiteResult) { emit(configID, r) })
}

// DoubanFeed serves one discovery list （实时热门 / 豆瓣榜单） with the
// desktop's cache-then-fetch semantics: a fresh cached feed returns
// without network (unless force); a failed fetch returns the stale
// cache alongside the error so the page can show both; a successful
// fetch is saved back (a save failure only logs).
func (s *Service) DoubanFeed(ctx context.Context, kind douban.Kind, force bool) (douban.Feed, error) {
	client := s.doubanClient()
	cached := client.Cached(kind)
	if !force && cached.Fresh(time.Now()) {
		return cached, nil
	}
	feed, err := client.Fetch(ctx, kind)
	if err != nil {
		return cached, err
	}
	if err := client.Save(feed); err != nil {
		logging.Warn(ctx, "douban cache save failed",
			slog.String("kind", string(kind)), logging.Err(err))
	}
	return feed, nil
}

// DoubanNextPage extends the current list without changing its first-page cache.
func (s *Service) DoubanNextPage(ctx context.Context, feed douban.Feed) (douban.Feed, error) {
	if !feed.HasMore() {
		return feed, nil
	}
	page, err := s.doubanClient().FetchPage(ctx, feed.Kind, feed.Next)
	if err != nil {
		return feed, err
	}
	return douban.MergePage(feed, page), nil
}

func (s *Service) doubanClient() *douban.Client {
	s.doubanOnce.Do(func() {
		if s.douban == nil {
			// Desktop layout: <data>/cache/discovery.
			s.douban = douban.New(filepath.Join(s.dir, "cache", "discovery"))
		}
	})
	return s.douban
}

// --- 片库 ---

// FavoriteView is one followed title with the desktop's new-episode
// marking and progress line computed against watch history.
type FavoriteView struct {
	store.Favorite
	// HasNew mirrors the desktop followingHasNew: a checked favorite
	// whose latest episode number is past the watched one.
	HasNew bool
	// Progress mirrors the desktop followingProgress wording
	// ("看到第3集／更新到第5集", "未开始／待检查更新", ...).
	Progress string
}

// Favorites returns the follow list, newest first, with new-episode
// marking computed per title.
func (s *Service) Favorites() ([]FavoriteView, error) {
	if s.store == nil {
		return nil, nil
	}
	favorites, err := s.store.ListFavorites()
	if err != nil {
		return nil, err
	}
	byTitle := s.siteHistoryByTitle()
	views := make([]FavoriteView, 0, len(favorites))
	for _, f := range favorites {
		h, ok := byTitle[store.NameKey(f.Name)]
		views = append(views, FavoriteView{
			Favorite: f,
			HasNew:   favoriteHasNew(f, h, ok),
			Progress: favoriteProgress(f, h, ok),
		})
	}
	return views, nil
}

// AddFavorite follows a title (deduped by normalized name in store).
func (s *Service) AddFavorite(f store.Favorite) error {
	if s.store == nil {
		return ErrNoStore
	}
	return s.store.AddFavorite(f)
}

// RemoveFavorite unfollows a title by name.
func (s *Service) RemoveFavorite(name string) error {
	if s.store == nil {
		return ErrNoStore
	}
	return s.store.RemoveFavorite(name)
}

// IsFavorite reports whether a title is followed.
func (s *Service) IsFavorite(name string) (bool, error) {
	if s.store == nil {
		return false, nil
	}
	return s.store.IsFavorite(name)
}

// CheckFavorite refreshes one followed title's episode count from its
// saved site entry (the desktop follow check's direct path; the
// desktop's search fallback for entry-less favorites is not wired
// yet). An empty detail never erases known episodes. A favorite
// without a saved entry returns an error naming that.
func (s *Service) CheckFavorite(ctx context.Context, name string) error {
	if s.store == nil {
		return ErrNoStore
	}
	favorites, err := s.store.ListFavorites()
	if err != nil {
		return err
	}
	key := store.NameKey(name)
	var fav *store.Favorite
	for i := range favorites {
		if favorites[i].NameKey == key {
			fav = &favorites[i]
			break
		}
	}
	if fav == nil {
		return store.ErrNotFound
	}
	if fav.ConfigID == 0 || fav.SiteKey == "" || fav.VideoID == "" {
		return fmt.Errorf("这部剧还没有保存的站点，暂时无法检查更新")
	}
	entries, err := importer.Entries(s.store, fav.ConfigID)
	if err != nil {
		return err
	}
	var entry *library.Entry
	for i := range entries {
		if entries[i].Site.Key == fav.SiteKey {
			entry = &entries[i]
			break
		}
	}
	if entry == nil {
		return fmt.Errorf("片源中已没有这个站点")
	}
	detailFn := s.detailFn
	if detailFn == nil {
		detailFn = library.DetailSite
	}
	detail, err := detailFn(ctx, fav.ConfigID, s.platform, *entry, fav.VideoID, s.JarAssets())
	if err != nil {
		return err
	}
	count, latest := followingEpisodes(detail)
	if count == 0 {
		return nil // An empty response must not erase known episodes.
	}
	return s.store.UpdateFavoriteCheck(fav.NameKey, count, latest, time.Now().Unix())
}

// siteHistoryByTitle indexes site-kind history by normalized title,
// newest row winning (desktop findByTitle: media/local rows never
// match a follow).
func (s *Service) siteHistoryByTitle() map[string]store.History {
	byTitle := map[string]store.History{}
	if s.store == nil {
		return byTitle
	}
	rows, err := s.store.ListHistory(store.HistoryKindSite, 0)
	if err != nil {
		return byTitle
	}
	for _, row := range rows {
		key := store.NameKey(row.Name)
		if key == "" {
			continue
		}
		if _, seen := byTitle[key]; !seen {
			byTitle[key] = row
		}
	}
	return byTitle
}

func favoriteHasNew(f store.Favorite, h store.History, hasHistory bool) bool {
	if f.EpisodeCount <= 0 || f.CheckedAt == 0 || !hasHistory {
		return false
	}
	n, err := strconv.Atoi(episodeNumberLabel(h.Episode))
	latest, latestErr := strconv.Atoi(episodeNumberLabel(f.LatestEpisode))
	return err == nil && latestErr == nil && latest > n
}

func favoriteProgress(f store.Favorite, h store.History, hasHistory bool) string {
	progress := "未开始"
	if hasHistory {
		progress = "看到" + h.Episode
		if h.Episode == "" {
			progress = "已有观看记录"
		}
	}
	if f.LatestEpisode != "" && f.EpisodeCount > 0 {
		return progress + "／更新到" + f.LatestEpisode
	}
	return progress + "／待检查更新"
}

// followingEpisodes counts a detail's episodes the desktop way: the
// highest numbered episode across lines wins; unnumbered titles fall
// back to the longest line's last episode.
func followingEpisodes(detail catalog.Detail) (count int, latest string) {
	for _, line := range detail.Sources {
		for _, episode := range line.Episodes {
			if n, err := strconv.Atoi(episodeNumberLabel(episode.Name)); err == nil && n > count {
				count, latest = n, episode.Name
			}
		}
	}
	if count > 0 {
		return count, fmt.Sprintf("第%d集", count)
	}
	for _, line := range detail.Sources {
		if len(line.Episodes) > count {
			count = len(line.Episodes)
			latest = line.Episodes[count-1].Name
		}
	}
	return
}

// episodeNumberLabel extracts the numeric label of an episode name
// ("第12集" → "12", "12" → "12"); anything else returns the name
// unchanged. Ported from the desktop's episodeButtonLabel so follow
// marking parses identically on both ends.
func episodeNumberLabel(name string) string {
	s := strings.TrimSpace(name)
	if s == "" {
		return name
	}
	if isASCIIDigits(s) {
		return trimNumericLabel(s, name)
	}
	rest := s
	if strings.HasPrefix(rest, "第") {
		rest = skipRE2Space(rest[len("第"):])
	}
	digitEnd := 0
	for digitEnd < len(rest) && rest[digitEnd] >= '0' && rest[digitEnd] <= '9' {
		digitEnd++
	}
	if digitEnd == 0 {
		return name
	}
	digits := rest[:digitEnd]
	rest = skipRE2Space(rest[digitEnd:])
	if !strings.HasPrefix(rest, "集") {
		return name
	}
	rest = skipRE2Space(rest[len("集"):])
	if rest != "" && rest != "已完结" && rest != "完结" {
		return name
	}
	return trimNumericLabel(digits, name)
}

func isASCIIDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func skipRE2Space(s string) string {
	i := 0
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\n', '\f', '\r':
			i++
		default:
			return s[i:]
		}
	}
	return ""
}

func trimNumericLabel(digits, original string) string {
	i := 0
	for i < len(digits)-1 && digits[i] == '0' {
		i++
	}
	trimmed := digits[i:]
	// Preserve strconv.Atoi overflow fallback to original name.
	if len(trimmed) > 18 {
		if _, err := strconv.Atoi(trimmed); err != nil {
			return original
		}
	}
	return trimmed
}

// --- 设置-通用 ---

// GetSetting reads one setting into out (a pointer); found is false
// when the key is absent.
func (s *Service) GetSetting(key string, out any) (bool, error) {
	if s.store == nil {
		return false, nil
	}
	return s.store.GetSetting(key, out)
}

// SetSetting stores one setting value (JSON-encoded by the store).
// Credentials never go through here — they belong in Secrets
// (schema-v1 §4).
func (s *Service) SetSetting(key string, value any) error {
	if s.store == nil {
		return ErrNoStore
	}
	if err := s.store.SetSetting(key, value); err != nil {
		return err
	}
	if key == SettingPlaybackQuality {
		return s.refreshPanQuality()
	}
	return nil
}

// DeleteSetting removes one setting key.
func (s *Service) DeleteSetting(key string) error {
	if s.store == nil {
		return ErrNoStore
	}
	if err := s.store.DeleteSetting(key); err != nil {
		return err
	}
	if key == SettingPlaybackQuality {
		return s.refreshPanQuality()
	}
	return nil
}
