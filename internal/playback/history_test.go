package playback

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func testService(t *testing.T) (*Service, *store.Store, int64) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() })
	configID, err := st.AddConfig(store.Config{Name: "示例配置", URL: "https://example.com/config.json", Enabled: true})
	if err != nil {
		t.Fatalf("AddConfig: %v", err)
	}
	return New(st, ""), st, configID
}

func testRef(configID int64) HistoryRef {
	return HistoryRef{
		ConfigID: configID,
		Entry: library.Entry{
			Site:   config.Site{Key: "example", Name: "示例站", API: "https://example.com/api", Kind: config.KindJSON},
			Config: &config.Config{URL: "https://example.com/config.json"},
		},
		VideoID: "42",
		Name:    "示例片",
		Pic:     "https://example.com/pic.jpg",
		Line:    "线路一",
		Episode: "第3集",
	}
}

func onlyHistory(t *testing.T, st *store.Store) store.History {
	t.Helper()
	rows, err := st.ListHistory(store.HistoryKindSite, 0)
	if err != nil {
		t.Fatalf("ListHistory: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("history rows = %d, want 1", len(rows))
	}
	return rows[0]
}

func TestRecorderWritesAndThrottles(t *testing.T) {
	svc, st, configID := testService(t)
	now := time.Unix(1700000000, 0)
	rec := svc.RecordStart(testRef(configID), 120)
	rec.now = func() time.Time { return now }
	rec.last = now

	row := onlyHistory(t, st)
	if row.Position != 120 || row.Duration != 0 || row.VideoID != "42" || row.Episode != "第3集" || row.Line != "线路一" {
		t.Fatalf("start row = %+v", row)
	}
	if row.ConfigID != configID || row.SiteKey != "example" || row.EntryKey == "" {
		t.Fatalf("start row identity = %+v", row)
	}

	// Progress inside the save gap stays in memory only.
	rec.Progress(150, 1000, false)
	if row := onlyHistory(t, st); row.Position != 120 {
		t.Fatalf("position after throttled Progress = %v, want 120", row.Position)
	}

	// After the gap, Progress reaches the store.
	now = now.Add(historySaveGap)
	rec.Progress(200, 1000, false)
	if row := onlyHistory(t, st); row.Position != 200 || row.Duration != 1000 {
		t.Fatalf("position after gap = %+v, want 200/1000", row)
	}

	// Finish always flushes, even inside the gap.
	rec.Finish(260, 1000, false)
	if row := onlyHistory(t, st); row.Position != 260 {
		t.Fatalf("position after Finish = %v, want 260", row.Position)
	}
	if rec.Finished() {
		t.Fatal("Finished() at 260/1000, want false")
	}

	// Continue-watching includes the unfinished row.
	cw, err := st.ContinueWatching(10)
	if err != nil {
		t.Fatalf("ContinueWatching: %v", err)
	}
	if len(cw) != 1 || cw[0].VideoID != "42" {
		t.Fatalf("continue watching = %+v", cw)
	}
}

func TestRecorderFinishedAndEnded(t *testing.T) {
	svc, st, configID := testService(t)
	rec := svc.RecordStart(testRef(configID), 0)

	// Within EndSlack of the end counts as watched.
	rec.Finish(996, 1000, false)
	if !rec.Finished() {
		t.Fatal("Finished() at 996/1000, want true")
	}
	cw, err := st.ContinueWatching(10)
	if err != nil {
		t.Fatalf("ContinueWatching: %v", err)
	}
	if len(cw) != 0 {
		t.Fatalf("continue watching after finish = %+v, want empty", cw)
	}

	// Natural completion records position as the duration.
	rec2 := svc.RecordStart(testRef(configID), 0)
	rec2.Finish(990, 1000, true)
	if row := onlyHistory(t, st); row.Position != 1000 {
		t.Fatalf("ended position = %v, want 1000", row.Position)
	}
}

func TestRecorderNilStore(t *testing.T) {
	svc := New(nil, "")
	rec := svc.RecordStart(testRef(0), 10)
	rec.Progress(20, 100, false)
	rec.Finish(30, 100, false)
	if rec.Finished() {
		t.Fatal("Finished() at 30/100, want false")
	}
}

func TestJarPosterHistory(t *testing.T) {
	svc, st, id := testService(t)
	ref := testRef(id)
	ref.Entry.Site.Kind = config.KindCSP
	ref.Pic = "jar+https://example.com/p.jpg?w=128"
	svc.RecordStart(ref, 15).Finish(30, 300, false)
	if onlyHistory(t, st).Pic != ref.Pic {
		t.Fatal("lost poster origin in history")
	}
}
