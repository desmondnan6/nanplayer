package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/douban"
	"github.com/arixbit/xiaomu-mobile/internal/importer"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/source"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func newTestService(t *testing.T) (*App, *Service) {
	t.Helper()
	a, err := Bootstrap(t.TempDir())
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	t.Cleanup(func() { a.Close() })
	if a.Service == nil {
		t.Fatal("Bootstrap did not wire Service")
	}
	return a, a.Service
}

// fakeSession is a scriptable source.Session for service tests.
type fakeSession struct {
	page   catalog.Page
	detail catalog.Detail
	err    error
}

func (s *fakeSession) Home(context.Context) (catalog.Page, error) { return s.page, s.err }
func (s *fakeSession) Category(context.Context, string, int) (catalog.Page, error) {
	return s.page, s.err
}
func (s *fakeSession) Search(context.Context, string, int) (catalog.Page, error) {
	return s.page, s.err
}
func (s *fakeSession) Detail(context.Context, string) (catalog.Detail, error) {
	return s.detail, s.err
}
func (s *fakeSession) Play(context.Context, string, catalog.Episode) (catalog.Playback, error) {
	return catalog.Playback{}, s.err
}
func (s *fakeSession) Close() {}

func fakeOpener(sessions map[string]*fakeSession) library.Opener {
	return func(_ context.Context, site config.Site, _ string, _ bool) (source.Session, []catalog.Category, error) {
		session, ok := sessions[site.Key]
		if !ok {
			return nil, nil, fmt.Errorf("no fake session for %s", site.Key)
		}
		return session, nil, nil
	}
}

const twoSiteConfig = `{"sites": [
	{"key": "ok", "name": "示例站OK", "type": 1, "api": "https://example.com/ok"},
	{"key": "fail", "name": "示例站Fail", "type": 1, "api": "https://example.com/fail"}
]}`

func configFetcher(body string) config.Fetcher {
	return func(_ context.Context, u string) (config.Response, error) {
		return config.Response{Status: 200, ContentType: "application/json", Body: []byte(body), URL: u}, nil
	}
}

func TestContinueWatchingFilter(t *testing.T) {
	a, svc := newTestService(t)
	seed := []store.History{
		{Kind: store.HistoryKindSite, Name: "未看完", SiteKey: "a", VideoID: "v1", Position: 100, Duration: 1000},
		{Kind: store.HistoryKindSite, Name: "已看完", SiteKey: "a", VideoID: "v2", Position: 999, Duration: 1000},
		{Kind: store.HistoryKindSite, Name: "已隐藏", SiteKey: "a", VideoID: "v3", Position: 10, Duration: 1000, HomeHidden: true},
		{Kind: store.HistoryKindSite, Name: "时长未知", SiteKey: "a", VideoID: "v4", Position: 10, Duration: 0},
	}
	for _, h := range seed {
		if err := a.Store.SaveHistory(h); err != nil {
			t.Fatalf("SaveHistory %s: %v", h.Name, err)
		}
	}
	got, err := svc.ContinueWatching(0)
	if err != nil {
		t.Fatalf("ContinueWatching: %v", err)
	}
	names := map[string]bool{}
	for _, h := range got {
		names[h.Name] = true
	}
	if len(got) != 2 || !names["未看完"] || !names["时长未知"] {
		t.Fatalf("ContinueWatching = %+v, want 未看完+时长未知 only", got)
	}
}

func TestSearchHistoryRoundTripAndCap(t *testing.T) {
	_, svc := newTestService(t)
	for _, q := range []string{"示例片", "  示例片  ", "另一部"} {
		if err := svc.RecordSearch(q); err != nil {
			t.Fatalf("RecordSearch %q: %v", q, err)
		}
	}
	got, err := svc.SearchHistory(0)
	if err != nil {
		t.Fatalf("SearchHistory: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("SearchHistory = %v, want 2 deduped entries", got)
	}
	for i := range 55 {
		if err := svc.RecordSearch(fmt.Sprintf("片%d", i)); err != nil {
			t.Fatalf("RecordSearch cap: %v", err)
		}
	}
	got, err = svc.SearchHistory(0)
	if err != nil {
		t.Fatalf("SearchHistory cap: %v", err)
	}
	if len(got) != store.SearchHistoryLimit {
		t.Fatalf("SearchHistory len = %d, want cap %d", len(got), store.SearchHistoryLimit)
	}
	if err := svc.ClearSearchHistory(); err != nil {
		t.Fatalf("ClearSearchHistory: %v", err)
	}
	got, err = svc.SearchHistory(0)
	if err != nil || len(got) != 0 {
		t.Fatalf("after clear = %v, %v; want empty", got, err)
	}
}

func TestFavoritesMarkingAndDedup(t *testing.T) {
	a, svc := newTestService(t)
	now := time.Now().Unix()
	fav := store.Favorite{Name: "示例剧", EpisodeCount: 5, LatestEpisode: "第5集", CheckedAt: now}
	if err := svc.AddFavorite(fav); err != nil {
		t.Fatalf("AddFavorite: %v", err)
	}
	if err := svc.AddFavorite(fav); err != nil {
		t.Fatalf("AddFavorite again: %v", err)
	}
	if err := svc.AddFavorite(store.Favorite{Name: "没看过的剧", EpisodeCount: 2, LatestEpisode: "第2集", CheckedAt: now}); err != nil {
		t.Fatalf("AddFavorite 2: %v", err)
	}
	if err := a.Store.SaveHistory(store.History{
		Kind: store.HistoryKindSite, Name: "示例剧", SiteKey: "a", VideoID: "v1",
		Episode: "第3集", Position: 10, Duration: 100,
	}); err != nil {
		t.Fatalf("SaveHistory: %v", err)
	}
	views, err := svc.Favorites()
	if err != nil {
		t.Fatalf("Favorites: %v", err)
	}
	if len(views) != 2 {
		t.Fatalf("Favorites len = %d, want 2 (deduped)", len(views))
	}
	byName := map[string]FavoriteView{}
	for _, v := range views {
		byName[v.Name] = v
	}
	if got := byName["示例剧"]; !got.HasNew || got.Progress != "看到第3集／更新到第5集" {
		t.Fatalf("示例剧 view = %+v, want HasNew with progress", got)
	}
	if got := byName["没看过的剧"]; got.HasNew || got.Progress != "未开始／更新到第2集" {
		t.Fatalf("没看过的剧 view = %+v, want no HasNew", got)
	}
	if ok, err := svc.IsFavorite("示例剧"); err != nil || !ok {
		t.Fatalf("IsFavorite = %v, %v; want true", ok, err)
	}
	if err := svc.RemoveFavorite("示例剧"); err != nil {
		t.Fatalf("RemoveFavorite: %v", err)
	}
	if ok, _ := svc.IsFavorite("示例剧"); ok {
		t.Fatal("IsFavorite after remove = true, want false")
	}
}

func TestEpisodeNumberLabel(t *testing.T) {
	cases := map[string]string{
		"第12集":    "12",
		"12":      "12",
		"第03集":    "3",
		"第5集 已完结": "5",
		"预告":      "预告",
		"第1集 预告片": "第1集 预告片",
		"":        "",
	}
	for in, want := range cases {
		if got := episodeNumberLabel(in); got != want {
			t.Errorf("episodeNumberLabel(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckFavorite(t *testing.T) {
	_, svc := newTestService(t)
	svc.fetch = configFetcher(twoSiteConfig)
	results, err := svc.ImportConfig(context.Background(), "https://example.com/config.json", true)
	if err != nil {
		t.Fatalf("ImportConfig: %v", err)
	}
	configID := results[0].ConfigID
	if err := svc.AddFavorite(store.Favorite{
		Name: "示例剧", ConfigID: configID, SiteKey: "ok", VideoID: "v1",
	}); err != nil {
		t.Fatalf("AddFavorite: %v", err)
	}
	if err := svc.AddFavorite(store.Favorite{Name: "无站点剧"}); err != nil {
		t.Fatalf("AddFavorite entry-less: %v", err)
	}
	episodes := make([]catalog.Episode, 0, 8)
	for i := 1; i <= 8; i++ {
		episodes = append(episodes, catalog.Episode{Name: fmt.Sprintf("第%d集", i)})
	}
	svc.detailFn = func(_ context.Context, _ int64, _ string, _ library.Entry, _ string, _ string) (catalog.Detail, error) {
		return catalog.Detail{Sources: []catalog.Source{{Name: "线路1", Episodes: episodes}}}, nil
	}
	if err := svc.CheckFavorite(context.Background(), "示例剧"); err != nil {
		t.Fatalf("CheckFavorite: %v", err)
	}
	views, err := svc.Favorites()
	if err != nil {
		t.Fatalf("Favorites: %v", err)
	}
	for _, v := range views {
		if v.Name == "示例剧" && (v.EpisodeCount != 8 || v.LatestEpisode != "第8集" || v.CheckedAt == 0) {
			t.Fatalf("checked favorite = %+v, want 8/第8集/checked", v.Favorite)
		}
	}
	if err := svc.CheckFavorite(context.Background(), "无站点剧"); err == nil {
		t.Fatal("CheckFavorite entry-less = nil error, want error")
	}
	// An empty detail must not erase known episodes.
	svc.detailFn = func(_ context.Context, _ int64, _ string, _ library.Entry, _ string, _ string) (catalog.Detail, error) {
		return catalog.Detail{}, nil
	}
	if err := svc.CheckFavorite(context.Background(), "示例剧"); err != nil {
		t.Fatalf("CheckFavorite empty detail: %v", err)
	}
	views, _ = svc.Favorites()
	for _, v := range views {
		if v.Name == "示例剧" && v.EpisodeCount != 8 {
			t.Fatalf("empty detail erased count: %+v", v.Favorite)
		}
	}
}

func TestManageLiveSourcesIndependentlyOfVOD(t *testing.T) {
	_, svc := newTestService(t)
	ctx := context.Background()
	const mixed = `{"sites":[{"key":"demo","type":1,"api":"https://example.com/api"}],"lives":[{"name":"测试直播","url":"https://example.com/list.m3u"}]}`
	svc.fetch = func(_ context.Context, u string) (config.Response, error) {
		body := mixed
		if strings.HasSuffix(u, ".m3u") {
			body = "#EXTM3U\n#EXTINF:-1,示例频道\nhttps://example.com/channel.m3u8\n"
		}
		return config.Response{Status: 200, Body: []byte(body), URL: u}, nil
	}
	vod, err := svc.ImportConfig(ctx, "https://example.com/config.json", true)
	if err != nil || len(vod) != 1 || vod[0].LiveCount != 0 {
		t.Fatalf("VOD import = %+v, %v", vod, err)
	}
	if err := svc.ImportLiveSources(ctx, "https://example.com/mixed.json"); err != nil {
		t.Fatal(err)
	}
	configs, err := svc.Configs()
	if err != nil || len(configs) != 1 || configs[0].ID != vod[0].ConfigID || !configs[0].IsCurrent {
		t.Fatalf("live import changed the VOD configs: %+v, %v", configs, err)
	}
	sources, err := svc.LiveSources()
	if err != nil || len(sources) != 1 || !sources[0].Enabled || sources[0].ConfigID != 0 {
		t.Fatalf("live sources = %+v, %v", sources, err)
	}
	liveID := sources[0].ID
	result, err := svc.LiveChannels(ctx)
	if err != nil || len(result.Groups) != 1 || len(result.Groups[0].Channels) != 1 {
		t.Fatalf("channels = %+v, %v", result, err)
	}
	if err := svc.SetLiveSourceEnabled(liveID, false); err != nil {
		t.Fatal(err)
	}
	if err := svc.ImportLiveSources(ctx, "https://example.com/mixed.json"); err != nil {
		t.Fatal(err)
	}
	if err := svc.DeleteConfig(vod[0].ConfigID); err != nil {
		t.Fatal(err)
	}
	sources, err = svc.LiveSources()
	if err != nil || len(sources) != 1 || sources[0].ID != liveID || sources[0].Enabled {
		t.Fatalf("saved live source should stay disabled: %+v, %v", sources, err)
	}
	result, err = svc.LiveChannels(ctx)
	if err != nil || len(result.Groups) != 0 {
		t.Fatalf("disabled source loaded channels: %+v, %v", result, err)
	}
	if err := svc.DeleteLiveSource(liveID); err != nil {
		t.Fatal(err)
	}
	if sources, err := svc.LiveSources(); err != nil || len(sources) != 0 {
		t.Fatalf("deleted source still listed: %+v, %v", sources, err)
	}
}

func TestLiveChannelsGroupingFavoritesAndFailure(t *testing.T) {
	a, svc := newTestService(t)
	m3u := "#EXTM3U\n" +
		"#EXTINF:-1 group-title=\"新闻\",频道甲\nhttps://example.com/a.m3u8\n" +
		"#EXTINF:-1 group-title=\"体育\",频道乙\nhttps://example.com/b.m3u8\n" +
		"#EXTINF:-1 group-title=\"新闻\",频道丙\nhttps://example.com/c.m3u8\n"
	svc.fetch = func(_ context.Context, u string) (config.Response, error) {
		if strings.Contains(u, "bad") {
			return config.Response{}, errors.New("connection refused")
		}
		return config.Response{Status: 200, Body: []byte(m3u), URL: u}, nil
	}
	goodID, err := a.Store.AddLiveSource(store.LiveSource{Name: "好源", URL: "https://example.com/live.m3u", Enabled: true})
	if err != nil {
		t.Fatalf("AddLiveSource good: %v", err)
	}
	if _, err := a.Store.AddLiveSource(store.LiveSource{Name: "坏源", URL: "https://example.com/bad.m3u", Enabled: true}); err != nil {
		t.Fatalf("AddLiveSource bad: %v", err)
	}
	if _, err := a.Store.AddLiveSource(store.LiveSource{Name: "停用源", URL: "https://example.com/off.m3u", Enabled: false}); err != nil {
		t.Fatalf("AddLiveSource off: %v", err)
	}
	if err := svc.AddLiveFavorite(goodID, "频道乙", "体育"); err != nil {
		t.Fatalf("AddLiveFavorite: %v", err)
	}
	result, err := svc.LiveChannels(context.Background())
	if err != nil {
		t.Fatalf("LiveChannels: %v", err)
	}
	if len(result.Failed) != 1 || result.Failed[0].SourceName != "坏源" {
		t.Fatalf("Failed = %+v, want the bad source only", result.Failed)
	}
	if len(result.Groups) != 2 || result.Groups[0].Name != "新闻" || result.Groups[1].Name != "体育" {
		t.Fatalf("Groups = %+v, want 新闻 then 体育 (first-seen order)", result.Groups)
	}
	if len(result.Groups[0].Channels) != 2 || len(result.Groups[1].Channels) != 1 {
		t.Fatalf("group sizes = %d/%d, want 2/1", len(result.Groups[0].Channels), len(result.Groups[1].Channels))
	}
	if ch := result.Groups[1].Channels[0]; ch.Channel.Name != "频道乙" || !ch.Favorite || ch.SourceID != goodID {
		t.Fatalf("favorite channel = %+v, want 频道乙 marked favorite", ch)
	}
	favorites, err := svc.LiveFavorites()
	if err != nil || len(favorites) != 1 {
		t.Fatalf("LiveFavorites = %+v, %v; want 1", favorites, err)
	}
	if err := svc.RemoveLiveFavorite(goodID, "频道乙", "体育"); err != nil {
		t.Fatalf("RemoveLiveFavorite: %v", err)
	}
}

func TestConfigSwitchDeleteRefreshRestore(t *testing.T) {
	_, svc := newTestService(t)
	fail := false
	svc.fetch = func(_ context.Context, u string) (config.Response, error) {
		if fail {
			return config.Response{}, errors.New("network down")
		}
		return config.Response{Status: 200, ContentType: "application/json", Body: []byte(twoSiteConfig), URL: u}, nil
	}
	ctx := context.Background()
	first, err := svc.ImportConfig(ctx, "https://example.com/one.json", true)
	if err != nil {
		t.Fatalf("ImportConfig one: %v", err)
	}
	second, err := svc.ImportConfig(ctx, "https://example.com/two.json", false)
	if err != nil {
		t.Fatalf("ImportConfig two: %v", err)
	}
	current, err := svc.CurrentConfig()
	if err != nil || current.ID != first[0].ConfigID {
		t.Fatalf("CurrentConfig = %+v, %v; want first", current, err)
	}
	if err := svc.SwitchConfig(second[0].ConfigID); err != nil {
		t.Fatalf("SwitchConfig: %v", err)
	}
	current, _ = svc.CurrentConfig()
	if current.ID != second[0].ConfigID {
		t.Fatalf("after switch current = %d, want %d", current.ID, second[0].ConfigID)
	}
	fail = true
	if err := svc.RefreshConfig(ctx, second[0].ConfigID); err == nil {
		t.Fatal("RefreshConfig with failing fetch = nil error, want error")
	}
	configs, err := svc.Configs()
	if err != nil {
		t.Fatalf("Configs: %v", err)
	}
	for _, cfg := range configs {
		if cfg.ID == second[0].ConfigID && cfg.LastError == "" {
			t.Fatal("refresh failure did not record last_error")
		}
	}
	fail = false
	if err := svc.RefreshConfig(ctx, second[0].ConfigID); err != nil {
		t.Fatalf("RefreshConfig ok: %v", err)
	}
	if err := svc.DeleteConfig(second[0].ConfigID); err != nil {
		t.Fatalf("DeleteConfig: %v", err)
	}
	configs, _ = svc.Configs()
	if len(configs) != 1 {
		t.Fatalf("after delete configs = %d, want 1", len(configs))
	}
	restored, err := svc.ImportConfig(ctx, "https://example.com/two.json", false)
	if err != nil {
		t.Fatalf("re-import deleted: %v", err)
	}
	if restored[0].ConfigID != second[0].ConfigID {
		t.Fatalf("restored id = %d, want original %d", restored[0].ConfigID, second[0].ConfigID)
	}
}

func TestSiteToggle(t *testing.T) {
	_, svc := newTestService(t)
	svc.fetch = configFetcher(twoSiteConfig)
	results, err := svc.ImportConfig(context.Background(), "https://example.com/config.json", true)
	if err != nil {
		t.Fatalf("ImportConfig: %v", err)
	}
	sites, err := svc.Sites(results[0].ConfigID)
	if err != nil || len(sites) != 2 {
		t.Fatalf("Sites = %+v, %v; want 2", sites, err)
	}
	if err := svc.SetSiteEnabled(sites[0].ID, false); err != nil {
		t.Fatalf("SetSiteEnabled: %v", err)
	}
	sites, _ = svc.Sites(results[0].ConfigID)
	if sites[0].Enabled {
		t.Fatal("site still enabled after toggle off")
	}
}

func TestSearchAllMixedResults(t *testing.T) {
	_, svc := newTestService(t)
	if err := svc.SearchAll(context.Background(), "示例", func(library.SiteResult) {}); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("SearchAll without config err = %v, want ErrNotFound", err)
	}
	svc.fetch = configFetcher(twoSiteConfig)
	if _, err := svc.ImportConfig(context.Background(), "https://example.com/config.json", true); err != nil {
		t.Fatalf("ImportConfig: %v", err)
	}
	svc.opener = fakeOpener(map[string]*fakeSession{
		"ok":   {page: catalog.Page{Videos: []catalog.Video{{ID: "1", Name: "示例片"}}}},
		"fail": {err: fmt.Errorf("CMS 请求 https://example.com/fail: HTTP 404")},
	})
	var results []library.SiteResult
	err := svc.SearchAll(context.Background(), "示例", func(r library.SiteResult) { results = append(results, r) })
	if err != nil {
		t.Fatalf("SearchAll: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d, want 2", len(results))
	}
	byKey := map[string]library.SiteResult{}
	for _, r := range results {
		byKey[r.Entry.Site.Key] = r
	}
	if got := byKey["ok"]; got.Failure != nil || len(got.Page.Videos) != 1 {
		t.Fatalf("ok result = %+v, want one video no failure", got)
	}
	if got := byKey["fail"]; got.Failure == nil {
		t.Fatalf("fail result = %+v, want Failure", got)
	}
	history, err := svc.SearchHistory(0)
	if err != nil || len(history) != 1 || history[0] != "示例" {
		t.Fatalf("SearchHistory = %v, %v; want [示例]", history, err)
	}
}

func TestLookupTitleSourcesStreamsExactMatchesWithoutHistory(t *testing.T) {
	_, svc := newTestService(t)
	svc.fetch = configFetcher(twoSiteConfig)
	configs, err := svc.ImportConfig(context.Background(), "https://example.com/config.json", true)
	if err != nil {
		t.Fatal(err)
	}
	open := fakeOpener(map[string]*fakeSession{
		"ok": {page: catalog.Page{Videos: []catalog.Video{
			{ID: "related", Name: "示例片2"},
			{Name: "示例片"},
			{ID: "matched", Name: "《示例片》"},
			{ID: "duplicate", Name: "示例片"},
		}}},
		"fail": {page: catalog.Page{Videos: []catalog.Video{
			{ID: "wrong-title", Name: "示例片花絮"},
			{ID: "slow-match", Name: "示例片"},
		}}},
	})
	releaseSlow := make(chan struct{})
	svc.opener = func(ctx context.Context, site config.Site, assets string, content bool) (source.Session, []catalog.Category, error) {
		if site.Key == "fail" {
			select {
			case <-releaseSlow:
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		}
		return open(ctx, site, assets, content)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	matches := make(chan TitleMatch, 4)
	done := make(chan error, 1)
	go func() {
		done <- svc.LookupTitleSources(ctx, "示例片", func(match TitleMatch) { matches <- match })
	}()
	select {
	case match := <-matches:
		if match.ConfigID != configs[0].ConfigID || match.Entry.Site.Key != "ok" || match.Video.ID != "matched" {
			t.Fatalf("first match = %+v; want the exact titled video with its config and source", match)
		}
	case <-ctx.Done():
		t.Fatal("the first match should arrive while the slow source is still blocked")
	}
	close(releaseSlow)
	select {
	case match := <-matches:
		if match.ConfigID != configs[0].ConfigID || match.Entry.Site.Key != "fail" || match.Video.ID != "slow-match" {
			t.Fatalf("later match = %+v; want the slow site's exact title", match)
		}
	case <-ctx.Done():
		t.Fatal("the slow source should stream its match after it finishes")
	}
	if err := <-done; err != nil || len(matches) != 0 {
		t.Fatalf("lookup finished with %v and %d unexpected matches", err, len(matches))
	}
	if history, err := svc.SearchHistory(0); err != nil || len(history) != 0 {
		t.Fatalf("opening a discovery poster should leave search history empty: %v, %v", history, err)
	}
}

func TestResumeTitleSourcesKeepsWatchedSourceWhenSearchMisses(t *testing.T) {
	_, svc := newTestService(t)
	svc.fetch = configFetcher(twoSiteConfig)
	configs, err := svc.ImportConfig(context.Background(), "https://example.com/config.json", true)
	if err != nil {
		t.Fatal(err)
	}
	configID := configs[0].ConfigID
	entries, err := importer.Entries(svc.store, configID)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.Site.Key == "ok" {
			if err := svc.store.SaveHistory(store.History{Kind: store.HistoryKindSite, Name: "《示例片》", ConfigID: configID, SiteKey: entry.Site.Key, EntryKey: entry.Key(), VideoID: "watched"}); err != nil {
				t.Fatal(err)
			}
		}
	}
	svc.opener = fakeOpener(map[string]*fakeSession{
		"ok":   {page: catalog.Page{Videos: []catalog.Video{{ID: "unrelated", Name: "其他影片"}}}},
		"fail": {page: catalog.Page{Videos: []catalog.Video{{ID: "alternative", Name: "示例片"}}}},
	})
	var ids []catalog.ID
	svc.ResumeTitleSources(context.Background(), "示例片", func(match TitleMatch) {
		ids = append(ids, match.Video.ID)
	})
	if len(ids) != 2 || ids[0] != "watched" || ids[1] != "alternative" {
		t.Fatalf("resume sources = %v, want watched and alternative", ids)
	}
}

type failTransport struct{}

func (failTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("offline")
}

func TestDoubanFeedCacheSemantics(t *testing.T) {
	_, svc := newTestService(t)
	client := douban.New(t.TempDir())
	client.HTTP = &http.Client{Transport: failTransport{}}
	svc.douban = client
	fresh := douban.Feed{Kind: douban.Hot, Updated: time.Now(), Subjects: []douban.Subject{{ID: "1", Title: "示例片"}}}
	if err := client.Save(fresh); err != nil {
		t.Fatalf("Save fresh: %v", err)
	}
	got, err := svc.DoubanFeed(context.Background(), douban.Hot, false)
	if err != nil || len(got.Subjects) != 1 {
		t.Fatalf("fresh cache feed = %+v, %v; want cached no error", got, err)
	}
	if _, err := svc.DoubanFeed(context.Background(), douban.Hot, true); err == nil {
		t.Fatal("forced feed with offline transport = nil error, want error")
	}
	stale := douban.Feed{Kind: douban.Movie, Updated: time.Now().Add(-24 * time.Hour), Subjects: []douban.Subject{{ID: "2", Title: "旧片"}}}
	if err := client.Save(stale); err != nil {
		t.Fatalf("Save stale: %v", err)
	}
	got, err = svc.DoubanFeed(context.Background(), douban.Movie, false)
	if err == nil || len(got.Subjects) != 1 || got.Subjects[0].Title != "旧片" {
		t.Fatalf("stale feed = %+v, %v; want stale cache plus error", got, err)
	}
}

type doubanPageTransport func(*http.Request) (*http.Response, error)

func (f doubanPageTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestDoubanNextPageUsesOffsetAndPreservesFirstPageCache(t *testing.T) {
	_, svc := newTestService(t)
	client := douban.New(t.TempDir())
	svc.douban = client
	first := douban.Feed{
		Kind: douban.Movie, Updated: time.Now(), Next: 2, Total: 4,
		Subjects: []douban.Subject{{ID: "1", Title: "第一部"}, {ID: "2", Title: "第二部"}},
	}
	if err := client.Save(first); err != nil {
		t.Fatal(err)
	}

	attempts := 0
	client.HTTP = &http.Client{Transport: doubanPageTransport(func(r *http.Request) (*http.Response, error) {
		attempts++
		if start := r.URL.Query().Get("start"); start != "2" {
			t.Errorf("start = %q, want 2", start)
		}
		if attempts == 1 {
			return nil, errors.New("offline")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(
			`{"total":4,"subject_collection_items":[{"id":"2","title":"重复","type":"movie"},{"id":"3","title":"第三部","type":"movie"}]}`,
		))}, nil
	})}

	kept, err := svc.DoubanNextPage(context.Background(), first)
	if err == nil || kept.Next != first.Next || len(kept.Subjects) != 2 {
		t.Fatalf("failed load = %+v, %v; want first page and retryable offset", kept, err)
	}
	merged, err := svc.DoubanNextPage(context.Background(), kept)
	if err != nil || merged.Next != 4 || merged.HasMore() || len(merged.Subjects) != 3 || merged.Subjects[2].ID != "3" {
		t.Fatalf("retry = %+v, %v; want deduplicated final page", merged, err)
	}
	if _, err := svc.DoubanNextPage(context.Background(), merged); err != nil || attempts != 2 {
		t.Fatalf("exhausted feed made a request: attempts=%d, error=%v", attempts, err)
	}
	if cached := client.Cached(douban.Movie); cached.Next != 2 || len(cached.Subjects) != 2 {
		t.Fatalf("first-page cache changed: %+v", cached)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	_, svc := newTestService(t)
	if err := svc.SetSetting(SettingDanmakuEnabled, true); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	var enabled bool
	found, err := svc.GetSetting(SettingDanmakuEnabled, &enabled)
	if err != nil || !found || !enabled {
		t.Fatalf("GetSetting = %v, %v, %v; want true", found, enabled, err)
	}
	if err := svc.DeleteSetting(SettingDanmakuEnabled); err != nil {
		t.Fatalf("DeleteSetting: %v", err)
	}
	found, err = svc.GetSetting(SettingDanmakuEnabled, &enabled)
	if err != nil || found {
		t.Fatalf("after delete found = %v, %v; want false", found, err)
	}
}

func TestServiceNoStoreDegraded(t *testing.T) {
	svc := NewService(&App{})
	if got, err := svc.ContinueWatching(0); err != nil || len(got) != 0 {
		t.Fatalf("ContinueWatching no-store = %v, %v; want empty", got, err)
	}
	if got, err := svc.Favorites(); err != nil || len(got) != 0 {
		t.Fatalf("Favorites no-store = %v, %v; want empty", got, err)
	}
	if err := svc.RecordSearch("示例"); !errors.Is(err, ErrNoStore) {
		t.Fatalf("RecordSearch no-store err = %v, want ErrNoStore", err)
	}
	if err := svc.SwitchConfig(1); !errors.Is(err, ErrNoStore) {
		t.Fatalf("SwitchConfig no-store err = %v, want ErrNoStore", err)
	}
}
