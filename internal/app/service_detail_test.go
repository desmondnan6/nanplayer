package app

import (
	"context"
	"errors"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/importer"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// importTwoSites imports the shared two-site fixture config and
// returns the current config id and its entries.
func importTwoSites(t *testing.T, svc *Service) (int64, []library.Entry) {
	t.Helper()
	svc.fetch = configFetcher(twoSiteConfig)
	results, err := svc.ImportConfig(context.Background(), "https://example.com/config.json", true)
	if err != nil {
		t.Fatalf("ImportConfig: %v", err)
	}
	if len(results) == 0 {
		t.Fatal("ImportConfig returned no results")
	}
	current, err := svc.CurrentConfig()
	if err != nil {
		t.Fatalf("CurrentConfig: %v", err)
	}
	entries, err := importer.Entries(svc.store, current.ID)
	if err != nil {
		t.Fatalf("Entries: %v", err)
	}
	return current.ID, entries
}

func TestDetailUsesInjectedFn(t *testing.T) {
	_, svc := newTestService(t)
	configID, entries := importTwoSites(t, svc)
	if len(entries) == 0 {
		t.Fatal("no entries imported")
	}
	want := catalog.Detail{
		Name: "示例剧", Content: "<p>&nbsp;PNBSP 海边的故事。</p><p>A &amp; B</p>",
		Sources: []catalog.Source{{Name: "线路一"}},
	}
	var gotVideo string
	svc.detailFn = func(_ context.Context, gotConfig int64, _ string, entry library.Entry, videoID string, _ string) (catalog.Detail, error) {
		if gotConfig != configID {
			t.Errorf("configID = %d, want %d", gotConfig, configID)
		}
		gotVideo = videoID
		return want, nil
	}
	detail, err := svc.Detail(context.Background(), configID, entries[0], "v42")
	if err != nil {
		t.Fatalf("Detail: %v", err)
	}
	if detail.Name != want.Name || gotVideo != "v42" || detail.Content != "海边的故事。\nA & B" {
		t.Fatalf("detail = %+v, video = %q", detail, gotVideo)
	}
}

func TestDetailSynopsis(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{raw: "&#160; &amp;nbsp; &pnbsp;", want: ""},
		{raw: "开头PNBSP正文<br />结尾", want: "开头 正文\n结尾"},
		{raw: "<p><strong>标题</strong></p>\r\n<p>下一段</p>", want: "标题\n下一段"},
		{raw: "<p>&amp;nbsp;A &amp;notion</p>", want: "A &notion"},
		{raw: "普通简介，片名《PNBSPX》。\n1 < 2", want: "普通简介，片名《PNBSPX》。\n1 < 2"},
	} {
		if got := detailSynopsis(tc.raw); got != tc.want {
			t.Errorf("detailSynopsis(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}
}

func TestDetailPassesFailureThrough(t *testing.T) {
	_, svc := newTestService(t)
	configID, entries := importTwoSites(t, svc)
	boom := &library.Failure{Class: library.ClassTimeout, Err: errors.New("slow")}
	svc.detailFn = func(context.Context, int64, string, library.Entry, string, string) (catalog.Detail, error) {
		return catalog.Detail{}, boom
	}
	_, err := svc.Detail(context.Background(), configID, entries[0], "v1")
	var failure *library.Failure
	if !errors.As(err, &failure) || failure.Class != library.ClassTimeout {
		t.Fatalf("err = %v, want timeout Failure", err)
	}
}

func TestEntryByKeyRoundTrip(t *testing.T) {
	_, svc := newTestService(t)
	configID, entries := importTwoSites(t, svc)
	for _, entry := range entries {
		got, err := svc.EntryByKey(configID, entry.Key())
		if err != nil {
			t.Fatalf("EntryByKey(%s): %v", entry.Site.Key, err)
		}
		if got.Key() != entry.Key() {
			t.Fatalf("round trip key = %q, want %q", got.Key(), entry.Key())
		}
	}
	if _, err := svc.EntryByKey(configID, "nope"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown key err = %v, want ErrNotFound", err)
	}
	if _, err := svc.EntryByKey(99999, entries[0].Key()); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("unknown config err = %v, want ErrNotFound", err)
	}
}

func TestHistoryForFindsNewestMatch(t *testing.T) {
	a, svc := newTestService(t)
	configID, _ := importTwoSites(t, svc)
	seed := []store.History{
		{Kind: store.HistoryKindSite, Name: "示例剧", ConfigID: configID, SiteKey: "ok", VideoID: "v1", Line: "线路一", Episode: "第2集", Position: 60, Duration: 1000},
		{Kind: store.HistoryKindSite, Name: "示例剧", ConfigID: configID, SiteKey: "ok", VideoID: "v1", Line: "线路一", Episode: "第1集", Position: 900, Duration: 1000},
		{Kind: store.HistoryKindSite, Name: "示例剧", ConfigID: configID, SiteKey: "other", VideoID: "v1", Episode: "第9集", Position: 5, Duration: 1000},
		{Kind: store.HistoryKindSite, Name: "别的剧", ConfigID: configID, SiteKey: "ok", VideoID: "v2", Episode: "第1集", Position: 5, Duration: 1000},
	}
	for _, h := range seed {
		if err := a.Store.SaveHistory(h); err != nil {
			t.Fatalf("SaveHistory: %v", err)
		}
	}
	// SaveHistory upserts by (config, site, video), so the second
	// v1/ok save replaced the first: newest write wins.
	got, found, err := svc.HistoryFor(configID, "ok", "v1")
	if err != nil || !found {
		t.Fatalf("HistoryFor: found=%v err=%v", found, err)
	}
	if got.Episode != "第1集" || got.Position != 900 {
		t.Fatalf("history = %+v, want the last-saved v1/ok row", got)
	}
	if _, found, err := svc.HistoryFor(configID, "ok", "missing"); err != nil || found {
		t.Fatalf("missing video: found=%v err=%v", found, err)
	}
	if _, found, err := svc.HistoryFor(configID+100, "ok", "v1"); err != nil || found {
		t.Fatalf("other config: found=%v err=%v", found, err)
	}
}
