package importer

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "xiaomu.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	return st
}

func testServer(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/config.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"notice": "示例公告",
			"sites": [
				{"key": "a", "name": "示例站A", "type": 1, "api": "https://example.com/a"},
				{"key": "b", "name": "示例站B", "type": 3, "api": "https://example.com/b.js", "ext": "https://example.com/b-rule.js", "searchable": 0}
			],
			"lives": [{"name": "示例直播", "url": "https://example.com/live.m3u", "epg": "https://example.com/epg.xml"}]
		}`))
	})
	mux.HandleFunc("/depot.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"urls": [
			{"name": "线路甲", "url": "/line-a.json"},
			{"name": "线路乙", "url": "/line-b.json"}
		]}`))
	})
	mux.HandleFunc("/line-a.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sites": [{"key": "la", "name": "甲站", "type": 1, "api": "https://example.com/la"}]}`))
	})
	mux.HandleFunc("/line-b.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sites": [{"key": "lb", "name": "乙站", "type": 0, "api": "https://example.com/lb"}]}`))
	})
	mux.HandleFunc("/cms.json", func(w http.ResponseWriter, _ *http.Request) {
		// A bare CMS API response: valid JSON, but not a config.
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code": 1, "list": [{"vod_id": 1, "vod_name": "示例片"}]}`))
	})
	mux.HandleFunc("/empty.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sites": []}`))
	})
	mux.HandleFunc("/live.m3u", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("#EXTM3U\n#EXTINF:-1,示例频道\nhttps://example.com/stream.m3u8\n"))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestImportConfigWithSitesAndLives(t *testing.T) {
	st := openTestStore(t)
	server := testServer(t)

	results, err := Import(context.Background(), st, server.URL+"/config.json", Options{SetCurrent: true})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("results = %d, want 1", len(results))
	}
	result := results[0]
	if result.ConfigID == 0 || result.SiteCount != 2 || result.LiveCount != 1 {
		t.Fatalf("result = %+v, want 2 sites 1 live", result)
	}
	sites, err := st.ListSites(result.ConfigID, false)
	if err != nil {
		t.Fatalf("ListSites: %v", err)
	}
	if len(sites) != 2 || sites[0].SiteKey != "a" || sites[0].Kind != "json" || sites[1].Kind != "drpy2" {
		t.Fatalf("sites = %+v", sites)
	}
	if sites[1].Searchable {
		t.Fatal("site b searchable = true, want false (searchable: 0)")
	}
	lives, err := st.ListLiveSources()
	if err != nil {
		t.Fatalf("ListLiveSources: %v", err)
	}
	if len(lives) != 1 || lives[0].ConfigID != result.ConfigID || lives[0].URL != "https://example.com/live.m3u" {
		t.Fatalf("lives = %+v", lives)
	}
	current, err := st.CurrentConfig()
	if err != nil {
		t.Fatalf("CurrentConfig: %v", err)
	}
	if current.ID != result.ConfigID || current.Notice != "示例公告" {
		t.Fatalf("current = %+v", current)
	}

	// Re-import refreshes in place: same id, no duplicated lives.
	again, err := Import(context.Background(), st, server.URL+"/config.json", Options{})
	if err != nil {
		t.Fatalf("re-Import: %v", err)
	}
	if again[0].ConfigID != result.ConfigID {
		t.Fatalf("re-import id = %d, want %d", again[0].ConfigID, result.ConfigID)
	}
	lives, _ = st.ListLiveSources()
	if len(lives) != 1 {
		t.Fatalf("lives after re-import = %d, want 1", len(lives))
	}
}

func TestImportDepot(t *testing.T) {
	st := openTestStore(t)
	server := testServer(t)

	results, err := Import(context.Background(), st, server.URL+"/depot.json", Options{})
	if err != nil {
		t.Fatalf("Import depot: %v", err)
	}
	if len(results) != 2 {
		t.Fatalf("results = %d, want 2 lines", len(results))
	}
	if results[0].Name != "线路甲" || results[1].Name != "线路乙" {
		t.Fatalf("names = %q, %q", results[0].Name, results[1].Name)
	}
	configs, err := st.ListConfigs()
	if err != nil {
		t.Fatalf("ListConfigs: %v", err)
	}
	if len(configs) != 2 {
		t.Fatalf("configs = %d, want 2", len(configs))
	}
}

func TestImportRejectsBareCMSAndEmpty(t *testing.T) {
	st := openTestStore(t)
	server := testServer(t)
	for _, path := range []string{"/cms.json", "/empty.json"} {
		if _, err := Import(context.Background(), st, server.URL+path, Options{}); !errors.Is(err, ErrNoSites) {
			t.Fatalf("Import %s err = %v, want ErrNoSites", path, err)
		}
	}
	configs, err := st.ListConfigs()
	if err != nil {
		t.Fatalf("ListConfigs: %v", err)
	}
	if len(configs) != 0 {
		t.Fatalf("configs = %d, want 0 after rejected imports", len(configs))
	}
}

func TestImportLiveOnly(t *testing.T) {
	st := openTestStore(t)
	server := testServer(t)

	results, err := Import(context.Background(), st, server.URL+"/live.m3u", Options{})
	if err != nil {
		t.Fatalf("Import live: %v", err)
	}
	if len(results) != 1 || results[0].ConfigID != 0 || results[0].LiveCount != 1 {
		t.Fatalf("results = %+v, want standalone live import", results)
	}
	// Re-importing the same playlist does not duplicate it.
	if _, err := Import(context.Background(), st, server.URL+"/live.m3u", Options{}); err != nil {
		t.Fatalf("re-Import live: %v", err)
	}
	lives, err := st.ListLiveSources()
	if err != nil {
		t.Fatalf("ListLiveSources: %v", err)
	}
	if len(lives) != 1 || lives[0].ConfigID != 0 {
		t.Fatalf("lives = %+v", lives)
	}
}

func TestImportRestoresDeletedConfig(t *testing.T) {
	st := openTestStore(t)
	server := testServer(t)

	first, err := Import(context.Background(), st, server.URL+"/config.json", Options{})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if err := st.DeleteConfig(first[0].ConfigID); err != nil {
		t.Fatalf("DeleteConfig: %v", err)
	}
	second, err := Import(context.Background(), st, server.URL+"/config.json", Options{})
	if err != nil {
		t.Fatalf("re-Import after delete: %v", err)
	}
	if second[0].ConfigID != first[0].ConfigID {
		t.Fatalf("restored id = %d, want original %d", second[0].ConfigID, first[0].ConfigID)
	}
	sites, err := st.ListSites(second[0].ConfigID, false)
	if err != nil {
		t.Fatalf("ListSites: %v", err)
	}
	if len(sites) != 2 {
		t.Fatalf("sites after restore = %d, want 2", len(sites))
	}
}

func TestEntriesRoundTrip(t *testing.T) {
	st := openTestStore(t)
	server := testServer(t)

	results, err := Import(context.Background(), st, server.URL+"/config.json", Options{SetCurrent: true})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	configID, entries, err := CurrentEntries(st)
	if err != nil {
		t.Fatalf("CurrentEntries: %v", err)
	}
	if configID != results[0].ConfigID {
		t.Fatalf("configID = %d, want %d", configID, results[0].ConfigID)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %d, want 2", len(entries))
	}
	if entries[0].Site.Kind != config.KindJSON || entries[0].Config.URL != results[0].URL {
		t.Fatalf("entry[0] = %+v", entries[0])
	}
	if entries[1].Site.SearchEnabled() {
		t.Fatal("entry b should not be searchable")
	}
	wantKey := results[0].URL + "\x00b\x00https://example.com/b.js\x00https://example.com/b-rule.js"
	if got := entries[1].Key(); got != wantKey {
		t.Fatalf("entry key = %q, want %q", got, wantKey)
	}

	// A disabled site drops out of the fan-out entries.
	sites, err := st.ListSites(configID, false)
	if err != nil {
		t.Fatalf("ListSites: %v", err)
	}
	if err := st.SetSiteEnabled(sites[0].ID, false); err != nil {
		t.Fatalf("SetSiteEnabled: %v", err)
	}
	entries, err = Entries(st, configID)
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	if len(entries) != 1 || entries[0].Site.Key != "b" {
		t.Fatalf("entries after disable = %+v", entries)
	}
}

func TestImportDepotSkipsBrokenLines(t *testing.T) {
	st := openTestStore(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/depot.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"urls":[
			{"name":"打不开","url":"/broken"},
			{"name":"挺好分享","url":"/ok.json"},
			{"name":"空的","url":"/empty.json"},
			{"name":"备用","url":"/backup.json"}
		]}`))
	})
	mux.HandleFunc("/broken", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<html><title>403 Forbidden</title></html>"))
	})
	goodLine := func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sites":[{"key":"ok","name":"可用站","type":1,"api":"https://example.com/ok"}]}`))
	}
	mux.HandleFunc("/ok.json", goodLine)
	mux.HandleFunc("/backup.json", goodLine)
	mux.HandleFunc("/empty.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"sites":[]}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	results, err := Import(context.Background(), st, server.URL+"/depot.json", Options{Kind: VOD, SetCurrent: true})
	if err != nil {
		t.Fatalf("Import depot: %v", err)
	}
	if len(results) != 2 || results[0].Name != "挺好分享" || results[0].SiteCount != 1 {
		t.Fatalf("results = %+v", results)
	}
	configs, err := st.ListConfigs()
	if err != nil {
		t.Fatalf("ListConfigs: %v", err)
	}
	if len(configs) != 2 || configs[0].URL != server.URL+"/ok.json" {
		t.Fatalf("configs = %+v", configs)
	}
	current, err := st.CurrentConfig()
	if err != nil {
		t.Fatalf("CurrentConfig: %v", err)
	}
	if current.ID != results[0].ConfigID {
		t.Fatalf("current = %+v, want the loaded line", current)
	}
}

func TestImportDepotFailsWhenEveryLineFails(t *testing.T) {
	st := openTestStore(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/depot.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"urls":[{"name":"打不开","url":"/broken"}]}`))
	})
	mux.HandleFunc("/broken", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<html>403</html>"))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	if _, err := Import(context.Background(), st, server.URL+"/depot.json", Options{Kind: VOD}); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("Import depot err = %v, want the broken line's 403", err)
	}
	configs, err := st.ListConfigs()
	if err != nil {
		t.Fatalf("ListConfigs: %v", err)
	}
	if len(configs) != 0 {
		t.Fatalf("configs = %+v, want none", configs)
	}
}

func TestImportLiveDepotSkipsBrokenLines(t *testing.T) {
	st := openTestStore(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/depot.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"urls":[
			{"name":"打不开","url":"/broken"},
			{"name":"只有影视","url":"/vod.json"},
			{"name":"直播甲","url":"/live-a.json"},
			{"name":"直播乙","url":"/live-b.json"}
		]}`))
	})
	mux.HandleFunc("/broken", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<html><title>403 Forbidden</title></html>"))
	})
	mux.HandleFunc("/vod.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sites":[{"key":"v","name":"影视站","type":1,"api":"https://example.com/vod"}]}`))
	})
	mux.HandleFunc("/live-a.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"lives":[{"name":"甲","url":"https://example.com/a.m3u"}]}`))
	})
	mux.HandleFunc("/live-b.json", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"lives":[{"name":"乙","url":"https://example.com/b.m3u"}]}`))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	results, err := Import(context.Background(), st, server.URL+"/depot.json", Options{Kind: Live})
	if err != nil {
		t.Fatalf("Import live depot: %v", err)
	}
	if len(results) != 2 || results[0].Name != "直播甲" || results[1].Name != "直播乙" {
		t.Fatalf("results = %+v", results)
	}
	lives, err := st.ListLiveSources()
	if err != nil {
		t.Fatalf("ListLiveSources: %v", err)
	}
	if len(lives) != 2 || lives[0].URL != server.URL+"/live-a.json" || lives[1].URL != server.URL+"/live-b.json" {
		t.Fatalf("lives = %+v", lives)
	}
	configs, err := st.ListConfigs()
	if err != nil {
		t.Fatalf("ListConfigs: %v", err)
	}
	if len(configs) != 0 {
		t.Fatalf("live depot import stored VOD configs: %+v", configs)
	}
}

func TestImportLiveDepotFailsWhenEveryLineFails(t *testing.T) {
	st := openTestStore(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/depot.json", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"urls":[{"name":"坏线路","url":"/broken"}]}`))
	})
	mux.HandleFunc("/broken", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte("<html>403</html>"))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)

	if _, err := Import(context.Background(), st, server.URL+"/depot.json", Options{Kind: Live}); err == nil {
		t.Fatal("Import live depot = nil, want the broken line's error")
	}
	lives, err := st.ListLiveSources()
	if err != nil {
		t.Fatalf("ListLiveSources: %v", err)
	}
	if len(lives) != 0 {
		t.Fatalf("lives = %+v, want none", lives)
	}
}

func TestImportDepotStopsOnFatalError(t *testing.T) {
	server := testServer(t)
	for _, failure := range []string{"cancel", "store"} {
		t.Run(failure, func(t *testing.T) {
			st := openTestStore(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			fetch := config.HTTPFetcher(nil)
			opts := Options{Kind: VOD, Fetch: func(ctx context.Context, u string) (config.Response, error) {
				if u == server.URL+"/line-b.json" {
					if failure == "cancel" {
						cancel()
						return config.Response{}, ctx.Err()
					}
					if err := st.Close(); err != nil {
						t.Fatal(err)
					}
				}
				return fetch(ctx, u)
			}}
			_, err := Import(ctx, st, server.URL+"/depot.json", opts)
			if err == nil || (failure == "cancel" && !errors.Is(err, context.Canceled)) {
				t.Fatalf("Import after %s = %v", failure, err)
			}
		})
	}
}

func TestImportDepotBlockedLine(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/depot", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"urls":[{"name":"超时","url":"/slow"},{"name":"可用","url":"/ok"}]}`))
	})
	mux.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	mux.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"sites":[{"key":"ok","name":"站点","type":1,"api":"https://example.com/vod"}],"lives":[{"name":"频道","url":"https://example.com/live.m3u"}]}`))
	})
	server := httptest.NewServer(mux)
	defer server.Close()

	for name, kind := range map[string]Kind{"vod": VOD, "live": Live} {
		t.Run(name, func(t *testing.T) {
			st := openTestStore(t)
			ctx, cancel := context.WithTimeout(context.Background(), 600*time.Millisecond)
			defer cancel()
			results, err := Import(ctx, st, server.URL+"/depot", Options{Kind: kind, SetCurrent: true})
			if err != nil || len(results) != 1 || results[0].URL != server.URL+"/ok" {
				t.Fatalf("healthy line after timeout: results=%+v err=%v", results, err)
			}
			if kind == Live {
				lives, err := st.ListLiveSources()
				if err != nil || len(lives) != 1 || lives[0].URL != results[0].URL {
					t.Fatalf("live sources=%+v err=%v", lives, err)
				}
			} else if current, err := st.CurrentConfig(); err != nil || current.ID != results[0].ConfigID {
				t.Fatalf("current=%+v err=%v", current, err)
			}
		})
	}
}

func TestImportSingleLineKeepsRootDeadline(t *testing.T) {
	st := openTestStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	root, _ := ctx.Deadline()
	fetch := func(ctx context.Context, u string) (config.Response, error) {
		if deadline, ok := ctx.Deadline(); !ok || !deadline.Equal(root) {
			t.Fatalf("single line deadline=%v want %v", deadline, root)
		}
		if strings.HasSuffix(u, "/depot") {
			return config.Response{Status: 200, Body: []byte(`{"urls":[{"name":"唯一","url":"/slow"}]}`)}, nil
		}
		<-ctx.Done()
		return config.Response{}, ctx.Err()
	}
	_, err := Import(ctx, st, "https://example.com/depot", Options{Kind: VOD, Fetch: fetch})
	if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != context.DeadlineExceeded {
		t.Fatalf("root deadline: err=%v ctx=%v", err, ctx.Err())
	}
}
