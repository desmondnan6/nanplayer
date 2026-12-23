package store

import (
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := Open(filepath.Join(t.TempDir(), "xiaomu.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

// fakeClock lets tests control updated_at ordering deterministically.
func fakeClock(s *Store, start int64) *int64 {
	cur := start
	s.now = func() time.Time { return time.Unix(cur, 0) }
	return &cur
}

func TestOpenMigrateIdempotent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "xiaomu.db")
	s, err := Open(path)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		t.Fatalf("user_version: %v", err)
	}
	if version != SchemaVersion {
		t.Fatalf("user_version = %d, want %d", version, SchemaVersion)
	}
	var meta string
	if err := s.db.QueryRow("SELECT value FROM schema_meta WHERE key = 'schema_version'").Scan(&meta); err != nil {
		t.Fatalf("schema_meta: %v", err)
	}
	if meta != fmt.Sprint(SchemaVersion) {
		t.Fatalf("schema_meta schema_version = %q, want %d", meta, SchemaVersion)
	}
	// downloads is reserved in v1 and must not exist.
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'downloads'").Scan(&n); err != nil {
		t.Fatalf("downloads check: %v", err)
	}
	if n != 0 {
		t.Fatal("downloads table must not be created in v1")
	}
	// Data survives a reopen; migration is a no-op the second time.
	if _, err := s.AddConfig(Config{Name: "示例配置", URL: "https://example.com/config.json", Enabled: true}); err != nil {
		t.Fatalf("AddConfig: %v", err)
	}
	s.Close()

	s2, err := Open(path)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer s2.Close()
	configs, err := s2.ListConfigs()
	if err != nil || len(configs) != 1 {
		t.Fatalf("after reopen configs = %v, err = %v", configs, err)
	}
}

func TestMigrateLiveSourcesKeepsFavoritesAndPreviouslyActiveSources(t *testing.T) {
	s := openTestStore(t)
	current, err := s.AddConfig(Config{Name: "当前", URL: "https://example.com/current", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.AddConfig(Config{Name: "备用", URL: "https://example.com/other", Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetCurrentConfig(current); err != nil {
		t.Fatal(err)
	}
	for i, id := range []int64{current, other, 0} {
		liveID, err := s.AddLiveSource(LiveSource{ConfigID: id, URL: fmt.Sprintf("https://example.com/%d.m3u", i), Enabled: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AddLiveFavorite(LiveFavorite{LiveSourceID: liveID, ChannelName: "示例频道"}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.db.Exec("DROP TABLE site_episode_progress; ALTER TABLE history DROP COLUMN thumbnail; ALTER TABLE history DROP COLUMN visit_order; PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteConfig(current); err != nil {
		t.Fatal(err)
	}
	sources, err := s.ListLiveSources()
	if err != nil || len(sources) != 3 {
		t.Fatalf("sources after upgrade and deleting VOD config = %+v, %v", sources, err)
	}
	for i, source := range sources {
		if source.ConfigID != 0 || source.Enabled != (i != 1) {
			t.Errorf("source %d was not migrated independently: %+v", i, source)
		}
	}
	if favorites, err := s.ListLiveFavorites(0); err != nil || len(favorites) != 3 {
		t.Fatalf("favorites after upgrade = %+v, %v", favorites, err)
	}
}

func TestConfigSoftDeleteAndRestore(t *testing.T) {
	s := openTestStore(t)
	id, err := s.AddConfig(Config{Name: "示例配置", URL: "https://example.com/config.json", Enabled: true})
	if err != nil {
		t.Fatalf("AddConfig: %v", err)
	}
	entryKey := "https://example.com/config.json\x00site-a\x00https://example.com/api\x00"
	if err := s.SaveHistory(History{
		Kind: HistoryKindSite, Name: "示例片名", ConfigID: id,
		SiteKey: "site-a", EntryKey: entryKey, VideoID: "v1", Position: 42,
	}); err != nil {
		t.Fatalf("SaveHistory: %v", err)
	}
	if err := s.AddFavorite(Favorite{Name: "示例片名", ConfigID: id, EntryKey: entryKey}); err != nil {
		t.Fatalf("AddFavorite: %v", err)
	}

	if err := s.DeleteConfig(id); err != nil {
		t.Fatalf("DeleteConfig: %v", err)
	}
	if configs, _ := s.ListConfigs(); len(configs) != 0 {
		t.Fatalf("deleted config still listed: %v", configs)
	}
	hist, err := s.ListHistory("", 0)
	if err != nil || len(hist) != 1 {
		t.Fatalf("history after delete = %v, err = %v", hist, err)
	}
	if hist[0].ConfigID != 0 {
		t.Fatalf("history config_id = %d after delete, want NULL(0)", hist[0].ConfigID)
	}
	if hist[0].EntryKey != entryKey {
		t.Fatal("entry_key must survive config deletion")
	}
	favs, _ := s.ListFavorites()
	if len(favs) != 1 || favs[0].ConfigID != 0 {
		t.Fatalf("favorite after delete = %+v", favs)
	}

	// Re-importing the same URL restores the same id and relinks rows.
	id2, err := s.AddConfig(Config{Name: "示例配置", URL: "https://example.com/config.json", Enabled: true})
	if err != nil {
		t.Fatalf("re-AddConfig: %v", err)
	}
	if id2 != id {
		t.Fatalf("restored id = %d, want original %d", id2, id)
	}
	hist, _ = s.ListHistory("", 0)
	if hist[0].ConfigID != id {
		t.Fatalf("history not relinked: config_id = %d", hist[0].ConfigID)
	}
	favs, _ = s.ListFavorites()
	if favs[0].ConfigID != id {
		t.Fatalf("favorite not relinked: config_id = %d", favs[0].ConfigID)
	}
}

func TestCurrentConfigUnique(t *testing.T) {
	s := openTestStore(t)
	a, _ := s.AddConfig(Config{URL: "https://example.com/a.json", Enabled: true})
	b, _ := s.AddConfig(Config{URL: "https://example.com/b.json", Enabled: true})

	if _, err := s.CurrentConfig(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("CurrentConfig before set: err = %v, want ErrNotFound", err)
	}
	if err := s.SetCurrentConfig(a); err != nil {
		t.Fatalf("SetCurrentConfig(a): %v", err)
	}
	if err := s.SetCurrentConfig(b); err != nil {
		t.Fatalf("SetCurrentConfig(b): %v", err)
	}
	cur, err := s.CurrentConfig()
	if err != nil || cur.ID != b {
		t.Fatalf("current = %+v, err = %v; want b", cur, err)
	}
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM configs WHERE is_current = 1").Scan(&n); err != nil || n != 1 {
		t.Fatalf("is_current rows = %d, err = %v; want exactly 1", n, err)
	}
	// The partial unique index backstops direct writes too.
	if _, err := s.db.Exec("UPDATE configs SET is_current = 1 WHERE id = ?", a); err == nil {
		t.Fatal("partial unique index should reject a second current config")
	}
	// Deleting the current config leaves none current.
	if err := s.DeleteConfig(b); err != nil {
		t.Fatalf("DeleteConfig(b): %v", err)
	}
	if _, err := s.CurrentConfig(); !errors.Is(err, ErrNotFound) {
		t.Fatalf("CurrentConfig after deleting current: err = %v", err)
	}
}

func TestSitesReplaceAndMissing(t *testing.T) {
	s := openTestStore(t)
	id, _ := s.AddConfig(Config{URL: "https://example.com/config.json", Enabled: true})
	siteA := Site{SiteKey: "a", Name: "站点甲", API: "https://example.com/a", Searchable: true, Enabled: true}
	siteB := Site{SiteKey: "b", Name: "站点乙", API: "https://example.com/b", Searchable: true, Enabled: true}
	if err := s.ReplaceSites(id, []Site{siteA, siteB}); err != nil {
		t.Fatalf("ReplaceSites: %v", err)
	}
	// User disables B; next config fetch drops B and adds C.
	sites, _ := s.ListSites(id, false)
	if len(sites) != 2 {
		t.Fatalf("sites = %d, want 2", len(sites))
	}
	var bID int64
	for _, site := range sites {
		if site.SiteKey == "b" {
			bID = site.ID
		}
	}
	if err := s.SetSiteEnabled(bID, false); err != nil {
		t.Fatalf("SetSiteEnabled: %v", err)
	}
	siteC := Site{SiteKey: "c", Name: "站点丙", API: "https://example.com/c", Searchable: false, Enabled: true}
	if err := s.ReplaceSites(id, []Site{siteA, siteC}); err != nil {
		t.Fatalf("ReplaceSites 2: %v", err)
	}
	visible, _ := s.ListSites(id, false)
	if len(visible) != 2 {
		t.Fatalf("visible sites = %d, want 2 (a, c)", len(visible))
	}
	all, _ := s.ListSites(id, true)
	if len(all) != 3 {
		t.Fatalf("all sites = %d, want 3 (b kept as missing)", len(all))
	}
	for _, site := range all {
		if site.SiteKey == "b" && (!site.Missing || site.Enabled) {
			t.Fatalf("vanished site b = %+v, want missing=1 enabled=0", site)
		}
	}
	// B reappears: missing clears, user toggle (disabled) is preserved.
	if err := s.ReplaceSites(id, []Site{siteA, siteB, siteC}); err != nil {
		t.Fatalf("ReplaceSites 3: %v", err)
	}
	all, _ = s.ListSites(id, true)
	for _, site := range all {
		if site.SiteKey == "b" && (site.Missing || site.Enabled) {
			t.Fatalf("reappeared site b = %+v, want missing=0, enabled stays 0", site)
		}
	}
}

func TestImportConfigRollback(t *testing.T) {
	s := openTestStore(t)
	// A site pointing at a nonexistent config inside the same
	// transaction shape ImportConfig uses must roll everything back.
	err := s.withTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec(`INSERT INTO configs(name, url, created_at, updated_at)
			VALUES ('示例', 'https://example.com/x.json', 1, 1)`); err != nil {
			return err
		}
		_, err := tx.Exec(`INSERT INTO sites(config_id, site_key, created_at, updated_at)
			VALUES (9999, 'ghost', 1, 1)`)
		return err
	})
	if err == nil {
		t.Fatal("expected FK failure inside tx")
	}
	if configs, _ := s.ListConfigs(); len(configs) != 0 {
		t.Fatalf("rolled-back config leaked: %v", configs)
	}

	// Success path: config + sites land together.
	id, err := s.ImportConfig(
		Config{Name: "示例配置", URL: "https://example.com/config.json", Enabled: true, Notice: "公告"},
		[]Site{{SiteKey: "a", Name: "站点甲", API: "https://example.com/a", Searchable: true, Enabled: true}},
	)
	if err != nil {
		t.Fatalf("ImportConfig: %v", err)
	}
	configs, _ := s.ListConfigs()
	if len(configs) != 1 || configs[0].ID != id || configs[0].LastLoadedAt == 0 || configs[0].Notice != "公告" {
		t.Fatalf("imported config = %+v", configs)
	}
	if sites, _ := s.ListSites(id, false); len(sites) != 1 {
		t.Fatalf("imported sites = %v", sites)
	}
}

func TestHistoryUpsertByKindAndCap(t *testing.T) {
	s := openTestStore(t)
	cur := fakeClock(s, 1000)
	id, _ := s.AddConfig(Config{URL: "https://example.com/config.json", Enabled: true})

	save := func(h History) {
		t.Helper()
		*cur++
		if err := s.SaveHistory(h); err != nil {
			t.Fatalf("SaveHistory(%+v): %v", h, err)
		}
	}
	// Same site identity twice → one row, latest position.
	save(History{Kind: HistoryKindSite, Name: "示例片名", ConfigID: id, SiteKey: "a", VideoID: "v1", Position: 10, Duration: 100})
	save(History{Kind: HistoryKindSite, Name: "示例片名", ConfigID: id, SiteKey: "a", VideoID: "v1", Position: 55, Duration: 100})
	// Media identity includes the account: two users, two rows.
	save(History{Kind: HistoryKindMedia, Name: "示例片名", SiteKey: "server-1", MediaUser: "u1", VideoID: "m1", Position: 5})
	save(History{Kind: HistoryKindMedia, Name: "示例片名", SiteKey: "server-1", MediaUser: "u2", VideoID: "m1", Position: 6})
	// Local identity is the video_id hash; file_ref keeps the raw ref.
	save(History{Kind: HistoryKindLocal, Name: "本地示例", VideoID: "hash-1", FileRef: []byte("bookmark-bytes"), Position: 7})

	hist, _ := s.ListHistory("", 0)
	if len(hist) != 4 {
		t.Fatalf("history rows = %d, want 4", len(hist))
	}
	for _, h := range hist {
		if h.Kind == HistoryKindSite && h.Position != 55 {
			t.Fatalf("site history position = %v, want latest 55", h.Position)
		}
		if h.Kind == HistoryKindLocal && string(h.FileRef) != "bookmark-bytes" {
			t.Fatalf("local file_ref = %q", h.FileRef)
		}
	}

	// Cap: 200 rows max, oldest dropped.
	for i := 0; i < HistoryLimit+10; i++ {
		save(History{Kind: HistoryKindSite, Name: "示例片名", ConfigID: id,
			SiteKey: "a", VideoID: fmt.Sprintf("cap-%d", i), Position: 1})
	}
	hist, _ = s.ListHistory("", 0)
	if len(hist) != HistoryLimit {
		t.Fatalf("history after cap = %d, want %d", len(hist), HistoryLimit)
	}
	// The newest cap entry is present; the earliest rows are gone.
	found := false
	for _, h := range hist {
		if h.VideoID == fmt.Sprintf("cap-%d", HistoryLimit+9) {
			found = true
		}
		if h.VideoID == "v1" {
			t.Fatal("oldest history row v1 should have been trimmed")
		}
	}
	if !found {
		t.Fatal("newest history row missing after trim")
	}
}

func TestContinueWatchingFilter(t *testing.T) {
	s := openTestStore(t)
	cur := fakeClock(s, 1000)
	id, _ := s.AddConfig(Config{URL: "https://example.com/config.json", Enabled: true})
	save := func(h History) {
		*cur++
		if err := s.SaveHistory(h); err != nil {
			t.Fatalf("SaveHistory: %v", err)
		}
	}
	save(History{Kind: HistoryKindSite, Name: "未看完", ConfigID: id, SiteKey: "a", VideoID: "1", Position: 10, Duration: 100})
	save(History{Kind: HistoryKindSite, Name: "已看完", ConfigID: id, SiteKey: "a", VideoID: "2", Position: 98, Duration: 100})
	save(History{Kind: HistoryKindSite, Name: "已隐藏", ConfigID: id, SiteKey: "a", VideoID: "3", Position: 10, Duration: 100, HomeHidden: true})
	save(History{Kind: HistoryKindSite, Name: "时长未知", ConfigID: id, SiteKey: "a", VideoID: "4", Position: 10, Duration: 0})

	got, err := s.ContinueWatching(10)
	if err != nil {
		t.Fatalf("ContinueWatching: %v", err)
	}
	if len(got) != 2 || got[0].Name != "时长未知" || got[1].Name != "未看完" {
		t.Fatalf("continue watching = %+v", got)
	}
}

func TestContinueWatchingUsesLatestSourceAndItsThumbnail(t *testing.T) {
	s := openTestStore(t)
	fakeClock(s, 100)
	save := func(h History) {
		t.Helper()
		if err := s.SaveHistory(h); err != nil {
			t.Fatal(err)
		}
	}
	first := History{Kind: HistoryKindSite, Name: "《示例剧》", SiteKey: "a", VideoID: "1", Episode: "第1集", Position: 18, Duration: 100, Thumbnail: []byte("A1")}
	second := History{Kind: HistoryKindSite, Name: "示例剧", SiteKey: "b", VideoID: "2", Episode: "第2集", Position: 36, Duration: 100, Thumbnail: []byte("B2")}
	save(first)
	save(second)
	save(History{Kind: HistoryKindSite, Name: "示例电影", SiteKey: "a", VideoID: "3", Position: 6, Duration: 100})
	check := func(site, episode, thumbnail string, position float64) {
		t.Helper()
		rows, err := s.ContinueWatchingHome(2)
		if err != nil || len(rows) != 2 {
			t.Fatalf("home rows = %+v, err = %v", rows, err)
		}
		for _, h := range rows {
			if NameKey(h.Name) == "示例剧" {
				if h.SiteKey != site || h.Episode != episode || string(h.Thumbnail) != thumbnail || h.Position != position {
					t.Fatalf("latest episode, source, position and thumbnail must match: %+v", h)
				}
				return
			}
		}
		t.Fatal("missing resume card")
	}
	check("b", "第2集", "B2", 36)

	// A quick return to an older row still wins inside the same second.
	first.Position, first.Thumbnail = 52, nil
	save(first)
	check("a", "第1集", "A1", 52)
	first.Episode, first.Position = "第3集", 10
	save(first)
	check("a", "第3集", "", 10)
	first.Position = 100
	save(first)
	rows, err := s.ContinueWatchingHome(2)
	if err != nil || len(rows) != 1 || rows[0].Name != "示例电影" {
		t.Fatalf("completed latest source must not resurrect an earlier source: %+v, err = %v", rows, err)
	}
}

func TestContinueWatchingHomeForAccountScopesToCurrentServer(t *testing.T) {
	s := openTestStore(t)
	for _, m := range []MediaServer{
		{BaseURL: "https://example.com", Product: "emby", ServerID: "srv-a", Username: "甲", UserID: "u-a", Enabled: true},
		{BaseURL: "https://example.com", Product: "jellyfin", ServerID: "srv-b", Username: "乙", UserID: "u-b", Enabled: true},
	} {
		if _, err := s.AddMediaServer(m); err != nil {
			t.Fatalf("AddMediaServer: %v", err)
		}
	}
	// The other server's newer rows must not fill the current
	// server's strip: filtering happens before the limit.
	for _, h := range []History{
		{Kind: HistoryKindMedia, Name: "当前服务器的片", SiteKey: "srv-a", MediaUser: "u-a", VideoID: "a1", Position: 10, Duration: 100},
		{Kind: HistoryKindMedia, Name: "别的服务器的片", SiteKey: "jellyfin:srv-b", MediaUser: "u-b", VideoID: "b1", Position: 10, Duration: 100},
		{Kind: HistoryKindMedia, Name: "同服另一账号的片", SiteKey: "srv-a", MediaUser: "u-b", VideoID: "a2", Position: 10, Duration: 100},
	} {
		if err := s.SaveHistory(h); err != nil {
			t.Fatalf("SaveHistory %s: %v", h.Name, err)
		}
	}
	rows, err := s.ContinueWatchingHomeForAccount(6, "srv-a", "u-a")
	if err != nil || len(rows) != 1 || rows[0].Name != "当前服务器的片" {
		t.Fatalf("scoped rows = %+v, err = %v", rows, err)
	}
	rows, err = s.ContinueWatchingHomeForAccount(6, "jellyfin:srv-b", "u-b")
	if err != nil || len(rows) != 1 || rows[0].Name != "别的服务器的片" {
		t.Fatalf("switched rows = %+v, err = %v", rows, err)
	}
}

func TestSiteEpisodeProgressSurvivesSwitchingAndMigration(t *testing.T) {
	s := openTestStore(t)
	first := History{Kind: HistoryKindSite, Name: "示例剧", SiteKey: "source", VideoID: "series", Line: "线路一", Episode: "第1集", Position: 16, Duration: 90}
	save := func(h History) {
		t.Helper()
		if err := s.SaveHistory(h); err != nil {
			t.Fatal(err)
		}
	}
	check := func(line, episode string, want float64) {
		t.Helper()
		position, err := s.SiteEpisodePosition(0, "source", "series", line, episode)
		if err != nil || position != want {
			t.Fatalf("position for %s/%s = %v, %v, want %v", line, episode, position, err, want)
		}
	}
	save(first)
	if _, err := s.db.Exec("DROP TABLE site_episode_progress; PRAGMA user_version = 3"); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(); err != nil {
		t.Fatal(err)
	}
	check(first.Line, first.Episode, 16)

	second := first
	second.Episode, second.Position = "第2集", 29
	save(second)
	check(first.Line, first.Episode, 16)
	check(second.Line, second.Episode, 29)
	check("线路二", first.Episode, 0)

	first.Position, first.Duration = 0, 0
	save(first)
	check(first.Line, first.Episode, 16)
	first.Position, first.Duration = 90, 90
	save(first)
	check(first.Line, first.Episode, 0)
	check(second.Line, second.Episode, 29)
	rows, err := s.ContinueWatchingHome(6)
	if err != nil || len(rows) != 0 {
		t.Fatalf("per-episode history should not create extra home cards: %+v, %v", rows, err)
	}
}

func TestFavoritesDedupe(t *testing.T) {
	s := openTestStore(t)
	if err := s.AddFavorite(Favorite{Name: "《Example Title》", Pic: "https://example.com/p.jpg"}); err != nil {
		t.Fatalf("AddFavorite: %v", err)
	}
	if err := s.AddFavorite(Favorite{Name: "example title", EpisodeCount: 12}); err != nil {
		t.Fatalf("AddFavorite dup: %v", err)
	}
	favs, _ := s.ListFavorites()
	if len(favs) != 1 {
		t.Fatalf("favorites = %d, want 1 after dedupe", len(favs))
	}
	if favs[0].NameKey != "example title" || favs[0].EpisodeCount != 12 {
		t.Fatalf("favorite = %+v", favs[0])
	}
	if ok, _ := s.IsFavorite("EXAMPLE TITLE"); !ok {
		t.Fatal("IsFavorite should match normalized title")
	}
	if err := s.UpdateFavoriteCheck("example title", 13, "第13集", 12345); err != nil {
		t.Fatalf("UpdateFavoriteCheck: %v", err)
	}
	favs, _ = s.ListFavorites()
	if favs[0].LatestEpisode != "第13集" || favs[0].CheckedAt != 12345 {
		t.Fatalf("after check = %+v", favs[0])
	}
	if err := s.RemoveFavorite("Example Title"); err != nil {
		t.Fatalf("RemoveFavorite: %v", err)
	}
	if favs, _ := s.ListFavorites(); len(favs) != 0 {
		t.Fatalf("favorites after remove = %v", favs)
	}
}

func TestSettingsRoundTrip(t *testing.T) {
	s := openTestStore(t)
	if err := s.SetSetting("danmaku.enabled", true); err != nil {
		t.Fatalf("SetSetting: %v", err)
	}
	if err := s.SetSetting("danmaku.opacity", 0.8); err != nil {
		t.Fatalf("SetSetting float: %v", err)
	}
	var enabled bool
	found, err := s.GetSetting("danmaku.enabled", &enabled)
	if err != nil || !found || !enabled {
		t.Fatalf("GetSetting bool = %v found=%v err=%v", enabled, found, err)
	}
	var opacity float64
	if found, err := s.GetSetting("danmaku.opacity", &opacity); err != nil || !found || opacity != 0.8 {
		t.Fatalf("GetSetting float = %v found=%v err=%v", opacity, found, err)
	}
	var missing string
	if found, err := s.GetSetting("no.such.key", &missing); err != nil || found {
		t.Fatalf("GetSetting missing found=%v err=%v", found, err)
	}
}

func TestLatencyAndMemoryCaps(t *testing.T) {
	s := openTestStore(t)
	for i := 0; i < LatencyLimit+5; i++ {
		if err := s.RecordLatency(fmt.Sprintf("entry-%d", i), int64(i), int64(1000+i)); err != nil {
			t.Fatalf("RecordLatency: %v", err)
		}
	}
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM source_latency").Scan(&n); err != nil || n != LatencyLimit {
		t.Fatalf("latency rows = %d err=%v, want %d", n, err, LatencyLimit)
	}
	if _, _, found, _ := s.GetLatency("entry-0"); found {
		t.Fatal("oldest latency should be trimmed")
	}
	if ms, _, found, _ := s.GetLatency(fmt.Sprintf("entry-%d", LatencyLimit+4)); !found || ms != int64(LatencyLimit+4) {
		t.Fatalf("newest latency ms=%d found=%v", ms, found)
	}

	cur := fakeClock(s, 5000)
	for i := 0; i < SourceMemoryLimit+3; i++ {
		*cur++
		if err := s.PutSourceMemory(SourceMemory{
			NameKey: fmt.Sprintf("title-%d", i), PreferredEntryKey: "k", PreferredLine: "线路一",
		}); err != nil {
			t.Fatalf("PutSourceMemory: %v", err)
		}
	}
	if err := s.db.QueryRow("SELECT COUNT(*) FROM source_memory").Scan(&n); err != nil || n != SourceMemoryLimit {
		t.Fatalf("memory rows = %d err=%v, want %d", n, err, SourceMemoryLimit)
	}
	if m, found, _ := s.GetSourceMemory(fmt.Sprintf("title-%d", SourceMemoryLimit+2)); !found || m.PreferredLine != "线路一" {
		t.Fatalf("newest memory = %+v found=%v", m, found)
	}
}

func TestSearchHistoryCap(t *testing.T) {
	s := openTestStore(t)
	cur := fakeClock(s, 1000)
	for i := 0; i < SearchHistoryLimit+7; i++ {
		*cur++
		if err := s.RecordSearch(fmt.Sprintf("query-%d", i)); err != nil {
			t.Fatalf("RecordSearch: %v", err)
		}
	}
	got, err := s.ListSearchHistory(0)
	if err != nil || len(got) != SearchHistoryLimit {
		t.Fatalf("search history = %d err=%v, want %d", len(got), err, SearchHistoryLimit)
	}
	if got[0] != fmt.Sprintf("query-%d", SearchHistoryLimit+6) {
		t.Fatalf("newest query = %q", got[0])
	}
	// Re-searching an old query bumps it to the front without growing.
	*cur++
	if err := s.RecordSearch(fmt.Sprintf("query-%d", SearchHistoryLimit+6)); err != nil {
		t.Fatalf("RecordSearch bump: %v", err)
	}
	got, _ = s.ListSearchHistory(0)
	if len(got) != SearchHistoryLimit {
		t.Fatalf("after bump = %d, want %d", len(got), SearchHistoryLimit)
	}
}

func TestLiveAndMediaServers(t *testing.T) {
	s := openTestStore(t)
	lsID, err := s.AddLiveSource(LiveSource{Name: "示例直播源", URL: "https://example.com/live.m3u", Enabled: true})
	if err != nil {
		t.Fatalf("AddLiveSource: %v", err)
	}
	fav := LiveFavorite{LiveSourceID: lsID, ChannelName: "示例频道", GroupName: "示例分组"}
	if err := s.AddLiveFavorite(fav); err != nil {
		t.Fatalf("AddLiveFavorite: %v", err)
	}
	if err := s.AddLiveFavorite(fav); err != nil { // dup is a no-op
		t.Fatalf("AddLiveFavorite dup: %v", err)
	}
	favs, _ := s.ListLiveFavorites(lsID)
	if len(favs) != 1 {
		t.Fatalf("live favorites = %d, want 1", len(favs))
	}
	if err := s.RemoveLiveFavorite(lsID, "示例频道", "示例分组"); err != nil {
		t.Fatalf("RemoveLiveFavorite: %v", err)
	}
	if err := s.SetLiveSourceEnabled(lsID, false); err != nil {
		t.Fatalf("SetLiveSourceEnabled: %v", err)
	}
	if err := s.DeleteLiveSource(lsID); err != nil {
		t.Fatalf("DeleteLiveSource: %v", err)
	}

	msID, err := s.AddMediaServer(MediaServer{
		BaseURL: "https://example.com:8096", Product: "jellyfin",
		ServerID: "srv-1", Username: "user-a", UserID: "u1", Enabled: true,
	})
	if err != nil {
		t.Fatalf("AddMediaServer: %v", err)
	}
	servers, _ := s.ListMediaServers()
	if len(servers) != 1 || servers[0].ID != msID {
		t.Fatalf("media servers = %+v", servers)
	}
	if err := s.DeleteMediaServer(msID); err != nil {
		t.Fatalf("DeleteMediaServer: %v", err)
	}
}
