package app

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/jarspider"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
	"github.com/arixbit/xiaomu-mobile/internal/source"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func TestJarServicePaths(t *testing.T) {
	a, s := newTestService(t)
	ctx := t.Context()
	s.fetch = configFetcher(`{"spider":"./demo.jar","flags":["vip"],"parses":[{"url":"/parser"}],"sites":[{"key":"a","type":3,"api":"csp_A","ext":"init"},{"key":"off","type":3,"api":"csp_B","searchable":false}]}`)
	const base = "https://example.com/config"
	results, err := s.ImportConfig(ctx, base, true)
	if err != nil {
		t.Fatal(err)
	}
	id := results[0].ConfigID
	entry, err := s.EntryByKey(id, base+"\x00a\x00csp_A\x00init")
	if err != nil {
		t.Fatal(err)
	}
	ref := entry.Site.Jar
	s.platform = "ios"
	if _, err := s.PrepareJar(ctx, ref); library.Classify(err) != library.ClassPlatform || s.TrustJar(ref, "demo") == nil || s.JarTrusted(ref) {
		t.Fatal("iOS gate")
	}
	s.opener = func(context.Context, config.Site, string, bool) (source.Session, []catalog.Category, error) {
		t.Error("unexpected iOS call")
		return nil, nil, errors.ErrUnsupported
	}
	var resultsSeen int
	if err := s.SearchAll(ctx, "demo", func(r library.SiteResult) {
		resultsSeen++
		if r.Failure == nil || r.Failure.Class != library.ClassPlatform {
			t.Fatal("missing platform failure")
		}
	}); err != nil || resultsSeen != 1 {
		t.Fatal("iOS search")
	}
	s.platform = "android"
	private := filepath.Join(a.Dir, "assets")
	s.opener = func(_ context.Context, site config.Site, assets string, content bool) (source.Session, []catalog.Category, error) {
		if assets != private || site.Key != "a" || site.Jar != ref || !content || len(site.Flags) != 1 {
			t.Error("search context")
		}
		return nil, nil, jarspider.ErrUntrusted
	}
	if err := s.SearchAll(ctx, "demo", func(r library.SiteResult) {
		resultsSeen++
		if r.Failure == nil || !errors.Is(r.Failure.Err, jarspider.ErrUntrusted) || r.Failure.Class != library.ClassAuth {
			t.Fatal("missing trust failure")
		}
	}); err != nil || resultsSeen != 2 {
		t.Fatal("Android search")
	}
	s.opener = func(_ context.Context, site config.Site, assets string, _ bool) (source.Session, []catalog.Category, error) {
		if assets != private || site.Key != "a" {
			t.Error("lookup context")
		}
		return &fakeSession{page: catalog.Page{Videos: []catalog.Video{{Name: "demo", ID: "1"}}}}, nil, nil
	}
	matches := 0
	if err := s.LookupTitleSources(ctx, "demo", func(m TitleMatch) {
		matches++
		if len(m.Entry.Config.Parsers) != 1 || len(m.Entry.Site.Flags) != 1 {
			t.Fatal("lost parsers/flags")
		}
	}); err != nil || matches != 1 {
		t.Fatal("title lookup")
	}
	count := 0
	s.detailFn = func(_ context.Context, _ int64, _ string, e library.Entry, _ string, assets string) (catalog.Detail, error) {
		count++
		if assets != private || e.Site.Jar != ref {
			t.Error("detail context")
		}
		return catalog.Detail{}, nil
	}
	if _, err := s.Detail(ctx, id, entry, "1"); err != nil {
		t.Fatal(err)
	}
	if err := s.AddFavorite(store.Favorite{Name: "demo", ConfigID: id, SiteKey: "a", VideoID: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := s.CheckFavorite(ctx, "demo"); err != nil || count != 2 {
		t.Fatal("favorite context")
	}
}

func TestJarLegacyRefreshKeepsHistoryAndToggle(t *testing.T) {
	_, s := newTestService(t)
	const base = "https://example.com/box"
	id, err := s.store.AddConfig(store.Config{URL: base, Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	sites := []store.Site{
		{SiteKey: "a", API: "csp_A", Kind: "csp", Ext: "init", Enabled: true},
		{SiteKey: "cms", API: "https://example.com/api", Kind: "json", Ext: "plain", Enabled: true},
		{SiteKey: "off", API: "csp_B", Kind: "csp", Ext: "init", Enabled: false},
	}
	if err := s.store.ReplaceSites(id, sites); err != nil {
		t.Fatal(err)
	}
	for _, site := range sites[:2] {
		key := base + "\x00" + site.SiteKey + "\x00" + site.API + "\x00" + site.Ext
		if err := s.store.SaveHistory(store.History{Kind: store.HistoryKindSite, Name: site.SiteKey, ConfigID: id, SiteKey: site.SiteKey, EntryKey: key, VideoID: "1"}); err != nil {
			t.Fatal(err)
		}
	}
	before, err := s.store.ListHistory(store.HistoryKindSite, 0)
	if err != nil || len(before) != 2 {
		t.Fatal("missing history fixture")
	}
	s.fetch = configFetcher(`{"spider":"./new.jar","sites":[{"key":"a","type":3,"api":"csp_A","ext":"init"},{"key":"cms","type":1,"api":"/api","ext":"plain"},{"key":"off","type":3,"api":"csp_B","ext":"init"}]}`)
	if err := s.RefreshConfig(t.Context(), id); err != nil {
		t.Fatal(err)
	}
	after, err := s.store.ListHistory(store.HistoryKindSite, 0)
	if err != nil || len(after) != 2 {
		t.Fatal("lost history")
	}
	for i, row := range after {
		entry, err := s.EntryByKey(id, row.EntryKey)
		if err != nil || row.EntryKey != before[i].EntryKey || entry.Site.Key != row.SiteKey || entry.Site.Kind == config.KindJSON && entry.Key() != row.EntryKey {
			t.Fatalf("history lookup after refresh: %v", err)
		}
	}
	updated, err := s.Sites(id)
	if err != nil || len(updated) != 3 || updated[2].Enabled || updated[2].Missing {
		t.Fatal("lost disabled site")
	}
}

func TestJarTemporarySecretsCannotRefreshFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	keys := secrets.NewMemory()
	original := &App{Secrets: keys}
	st, mode := openStore(path, original)
	if mode != "file" {
		t.Fatal(mode)
	}
	c := store.Config{URL: "https://example.com/config", Name: "old"}
	sites := []store.Site{{SiteKey: "cms", Kind: "json", Enabled: true}, {SiteKey: "a", Kind: "csp", Jar: "https://example.com/a.jar", Enabled: true}}
	id, err := st.ImportConfig(c, sites)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	temporary := &App{Secrets: secrets.NewMemory(), Degraded: []string{degradedSecrets}}
	st, mode = openStore(path, temporary)
	if mode != "file" {
		t.Fatal(mode)
	}
	c.Name = "new"
	if _, err := st.ImportConfig(c, sites); err == nil {
		t.Error("temporary key saved over persistent config")
	}
	c.URL = "https://example.com/new"
	if _, err := st.ImportConfig(c, sites); err == nil {
		t.Error("created unrecoverable snapshot")
	}
	if _, err := st.ImportConfig(c, sites[:1]); err != nil {
		t.Fatal(err)
	}
	st.Close()
	st, _ = openStore(path, original)
	defer st.Close()
	cfg, got, err := st.ConfigSites(id, false)
	if err != nil || cfg.Name != "old" || len(got) != 2 || got[1].Jar != sites[1].Jar {
		t.Fatal("snapshot not preserved")
	}
}
