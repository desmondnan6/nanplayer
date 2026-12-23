package library

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/proxy"
	"github.com/arixbit/xiaomu-mobile/internal/source"
)

// fakeSession is a scriptable source.Session for aggregation tests.
type fakeSession struct {
	page   catalog.Page
	detail catalog.Detail
	play   catalog.Playback
	err    error
	block  chan struct{} // when set, calls wait for close or ctx done
}

func (s *fakeSession) wait(ctx context.Context) error {
	if s.block == nil {
		return s.err
	}
	select {
	case <-s.block:
		return s.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *fakeSession) Home(ctx context.Context) (catalog.Page, error) {
	return s.page, s.wait(ctx)
}
func (s *fakeSession) Category(ctx context.Context, _ string, _ int) (catalog.Page, error) {
	return s.page, s.wait(ctx)
}
func (s *fakeSession) Search(ctx context.Context, _ string, _ int) (catalog.Page, error) {
	return s.page, s.wait(ctx)
}
func (s *fakeSession) Detail(ctx context.Context, _ string) (catalog.Detail, error) {
	return s.detail, s.wait(ctx)
}
func (s *fakeSession) Play(ctx context.Context, _ string, _ catalog.Episode) (catalog.Playback, error) {
	return s.play, s.wait(ctx)
}
func (s *fakeSession) Close() {}

func fakeEntry(key string, kind config.Kind) Entry {
	return Entry{
		Site: config.Site{
			Key:  key,
			Name: "示例站 " + key,
			Type: 1,
			API:  "https://example.com/" + key,
			Kind: kind,
		},
		Config: &config.Config{URL: "https://example.com/config.json"},
	}
}

func openerFor(sessions map[string]*fakeSession) Opener {
	return func(_ context.Context, site config.Site, _ string, _ bool) (source.Session, []catalog.Category, error) {
		session, ok := sessions[site.Key]
		if !ok {
			return nil, nil, fmt.Errorf("no fake session for %s", site.Key)
		}
		return session, nil, nil
	}
}

func TestScanEntriesMixedResults(t *testing.T) {
	okPage := catalog.Page{Videos: []catalog.Video{{ID: "1", Name: "示例片"}}}
	slow := make(chan struct{})
	sessions := map[string]*fakeSession{
		"ok":   {page: okPage},
		"fail": {err: fmt.Errorf("CMS 请求 https://example.com/fail: HTTP 404")},
		"slow": {block: slow},
	}
	entries := []Entry{
		fakeEntry("ok", config.KindJSON),
		fakeEntry("fail", config.KindJSON),
		fakeEntry("slow", config.KindJSON),
		fakeEntry("jar", config.KindCSP),
		fakeEntry("py", config.KindPython),
	}
	var results []SiteResult
	err := ScanEntries(context.Background(), 7, "ios", entries, Options{
		Query:       "示例",
		Interactive: true,
		Timeout:     200 * time.Millisecond,
		Opener:      openerFor(sessions),
	}, func(result SiteResult) { results = append(results, result) })
	if err != nil {
		t.Fatalf("ScanEntries: %v", err)
	}
	if len(results) != len(entries) {
		t.Fatalf("results = %d, want %d", len(results), len(entries))
	}
	byKey := map[string]SiteResult{}
	for _, result := range results {
		byKey[result.Entry.Site.Key] = result
		if result.Total != len(entries) {
			t.Fatalf("Total = %d, want %d", result.Total, len(entries))
		}
	}
	if got := byKey["ok"]; got.Failure != nil || len(got.Page.Videos) != 1 {
		t.Fatalf("ok result = %+v, want one video, no failure", got)
	}
	if got := byKey["fail"]; got.Failure == nil || got.Failure.Class != ClassNetwork {
		t.Fatalf("fail result = %+v, want network failure", got)
	}
	if got := byKey["slow"]; got.Failure == nil || got.Failure.Class != ClassTimeout {
		t.Fatalf("slow result = %+v, want timeout failure", got)
	}
	if got := byKey["jar"]; got.Failure == nil || got.Failure.Class != ClassPlatform {
		t.Fatalf("jar result = %+v, want platform failure", got)
	}
	if got := byKey["py"]; got.Failure == nil || got.Failure.Class != ClassUnsupported {
		t.Fatalf("py result = %+v, want unsupported failure", got)
	}
	if last := results[len(results)-1]; last.Completed != len(entries) {
		t.Fatalf("last Completed = %d, want %d", last.Completed, len(entries))
	}
}

func TestScanEntriesLogsFailures(t *testing.T) {
	dir := t.TempDir()
	if err := logging.Init(dir, logging.Options{}); err != nil {
		t.Fatalf("logging.Init: %v", err)
	}
	sessions := map[string]*fakeSession{
		"ok":   {page: catalog.Page{Videos: []catalog.Video{{ID: "1", Name: "示例片"}}}},
		"fail": {err: fmt.Errorf("CMS 请求 https://example.com/fail?token=secret: HTTP 500")},
	}
	entries := []Entry{
		fakeEntry("ok", config.KindJSON),
		fakeEntry("fail", config.KindJSON),
		fakeEntry("jar", config.KindCSP),
	}
	err := ScanEntries(context.Background(), 42, "ios", entries, Options{
		Query:       "示例",
		Interactive: true,
		Opener:      openerFor(sessions),
	}, func(SiteResult) {})
	if err != nil {
		t.Fatalf("ScanEntries: %v", err)
	}
	logging.Close()

	data, err := os.ReadFile(filepath.Join(dir, "xiaomu-"+time.Now().Format("2006-01-02")+".log"))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	var failures []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line not JSON: %q", line)
		}
		if record["msg"] == "source request failed" {
			failures = append(failures, record)
		}
		if strings.Contains(line, "secret") {
			t.Fatalf("log line leaks token: %q", line)
		}
	}
	if len(failures) != 1 {
		t.Fatalf("failure log lines = %d, want 1 (gated jar is not a request failure)", len(failures))
	}
	record := failures[0]
	for _, field := range []string{"source", "config_id", "op", "class", "error", "elapsed_ms"} {
		if _, ok := record[field]; !ok {
			t.Fatalf("log record missing %q: %v", field, record)
		}
	}
	if record["source"] != "示例站 fail" || record["class"] != "network" || record["op"] != "Search" {
		t.Fatalf("log record = %v", record)
	}
	if record["config_id"] != float64(42) {
		t.Fatalf("config_id = %v, want 42", record["config_id"])
	}
}

func TestScanEntriesScriptConcurrencyCap(t *testing.T) {
	release := make(chan struct{})
	var current, maxSeen atomic.Int64
	entered := make(chan string, 16)
	opener := func(_ context.Context, site config.Site, _ string, _ bool) (source.Session, []catalog.Category, error) {
		return &countingSession{release: release, current: &current, maxSeen: &maxSeen, entered: entered, key: site.Key}, nil, nil
	}
	var entries []Entry
	for i := range 8 {
		entries = append(entries, fakeEntry(fmt.Sprintf("js%d", i), config.KindDRPY2))
	}
	var mu sync.Mutex
	var results []SiteResult
	done := make(chan error, 1)
	go func() {
		done <- ScanEntries(context.Background(), 1, "android", entries, Options{
			Query:       "示例",
			Interactive: true,
			Opener:      opener,
		}, func(result SiteResult) {
			mu.Lock()
			results = append(results, result)
			mu.Unlock()
		})
	}()
	for range source.ScriptLimit {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("script sessions did not start")
		}
	}
	select {
	case key := <-entered:
		t.Fatalf("script session %s started beyond ScriptLimit", key)
	case <-time.After(150 * time.Millisecond):
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("ScanEntries: %v", err)
	}
	if got := maxSeen.Load(); got != source.ScriptLimit {
		t.Fatalf("max concurrent script sessions = %d, want %d", got, source.ScriptLimit)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(results) != len(entries) {
		t.Fatalf("results = %d, want %d", len(results), len(entries))
	}
}

type countingSession struct {
	release chan struct{}
	current *atomic.Int64
	maxSeen *atomic.Int64
	entered chan string
	key     string
}

func (s *countingSession) Search(ctx context.Context, _ string, _ int) (catalog.Page, error) {
	n := s.current.Add(1)
	for {
		old := s.maxSeen.Load()
		if n <= old || s.maxSeen.CompareAndSwap(old, n) {
			break
		}
	}
	s.entered <- s.key
	select {
	case <-s.release:
	case <-ctx.Done():
	}
	s.current.Add(-1)
	return catalog.Page{Videos: []catalog.Video{{ID: "1", Name: "示例片"}}}, ctx.Err()
}
func (s *countingSession) Home(ctx context.Context) (catalog.Page, error) {
	return s.Search(ctx, "", 1)
}
func (s *countingSession) Category(ctx context.Context, _ string, _ int) (catalog.Page, error) {
	return s.Search(ctx, "", 1)
}
func (s *countingSession) Detail(context.Context, string) (catalog.Detail, error) {
	return catalog.Detail{}, nil
}
func (s *countingSession) Play(context.Context, string, catalog.Episode) (catalog.Playback, error) {
	return catalog.Playback{}, nil
}
func (s *countingSession) Close() {}

func TestScanEntriesCancel(t *testing.T) {
	block := make(chan struct{})
	sessions := map[string]*fakeSession{"slow": {block: block}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- ScanEntries(ctx, 1, "ios", []Entry{fakeEntry("slow", config.KindJSON)}, Options{
			Query:       "示例",
			Interactive: true,
			Opener:      openerFor(sessions),
		}, func(SiteResult) {})
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("ScanEntries err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ScanEntries did not return after cancel")
	}
}

func TestDetailSite(t *testing.T) {
	want := catalog.Detail{Name: "示例片", Sources: []catalog.Source{{Name: "线路一"}}}
	opener := openerFor(map[string]*fakeSession{"ok": {detail: want}})
	detail, err := detailSite(context.Background(), "ios", fakeEntry("ok", config.KindJSON), "1", "", opener)
	if err != nil {
		t.Fatalf("detailSite: %v", err)
	}
	if detail.Name != want.Name || len(detail.Sources) != 1 {
		t.Fatalf("detail = %+v", detail)
	}

	failOpener := openerFor(map[string]*fakeSession{"bad": {err: fmt.Errorf("站点返回 HTTP 502")}})
	_, err = detailSite(context.Background(), "ios", fakeEntry("bad", config.KindJSON), "1", "", failOpener)
	if Classify(err) != ClassNetwork {
		t.Fatalf("detailSite err = %v, want network class", err)
	}

	// The exported path gates jar on iOS before any network happens.
	_, err = DetailSite(context.Background(), 1, "ios", fakeEntry("jar", config.KindCSP), "1", "")
	var failure *Failure
	if !errors.As(err, &failure) || failure.Class != ClassPlatform {
		t.Fatalf("DetailSite jar err = %v, want platform failure", err)
	}
}

func TestPlaySite(t *testing.T) {
	want := catalog.Playback{URL: "https://example.com/media.m3u8", Filename: "示例片.mkv"}
	opener := openerFor(map[string]*fakeSession{"ok": {play: want}})
	episode := catalog.Episode{Name: "第1集", ID: "ep1"}
	play, err := playSite(context.Background(), "ios", fakeEntry("ok", config.KindJSON), "线路一", episode, "", opener)
	if err != nil {
		t.Fatalf("playSite: %v", err)
	}
	if play.URL != want.URL || play.Filename != want.Filename {
		t.Fatalf("play = %+v", play)
	}

	failOpener := openerFor(map[string]*fakeSession{"bad": {err: fmt.Errorf("站点返回 HTTP 502")}})
	_, err = playSite(context.Background(), "ios", fakeEntry("bad", config.KindJSON), "线路一", episode, "", failOpener)
	if Classify(err) != ClassNetwork {
		t.Fatalf("playSite err = %v, want network class", err)
	}

	// The exported path gates jar on iOS before any network happens.
	_, err = PlaySite(context.Background(), 1, "ios", fakeEntry("jar", config.KindCSP), "线路一", episode, "")
	var failure *Failure
	if !errors.As(err, &failure) || failure.Class != ClassPlatform {
		t.Fatalf("PlaySite jar err = %v, want platform failure", err)
	}
}

func TestPlaySiteLogsFailure(t *testing.T) {
	dir := t.TempDir()
	if err := logging.Init(dir, logging.Options{}); err != nil {
		t.Fatalf("logging.Init: %v", err)
	}
	// The exported PlaySite gates jar on iOS before any network
	// happens; the failure is classified and logged once.
	_, err := PlaySite(context.Background(), 9, "ios", fakeEntry("jar", config.KindCSP), "线路一", catalog.Episode{Name: "第1集", ID: "ep1"}, "")
	if err == nil {
		t.Fatal("PlaySite jar on iOS succeeded")
	}
	logging.Close()

	data, err := os.ReadFile(filepath.Join(dir, "xiaomu-"+time.Now().Format("2006-01-02")+".log"))
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	var failures []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("log line not JSON: %q", line)
		}
		if record["msg"] == "source request failed" {
			failures = append(failures, record)
		}
	}
	if len(failures) != 1 {
		t.Fatalf("failure log lines = %d, want 1", len(failures))
	}
	record := failures[0]
	for _, field := range []string{"source", "config_id", "op", "class", "error", "elapsed_ms"} {
		if _, ok := record[field]; !ok {
			t.Fatalf("log record missing %q: %v", field, record)
		}
	}
	if record["op"] != "Play" || record["class"] != "platform" || record["config_id"] != float64(9) {
		t.Fatalf("log record = %v", record)
	}
}

func TestScanEntriesAndroidJarPreservesDocument(t *testing.T) {
	entry := fakeEntry("jar", config.KindCSP)
	entry.Config.Parsers = []config.Parser{{Name: "demo"}}
	entry.Config.Flags = []string{"vip"}
	entry.Site.Flags = entry.Config.Flags
	entry.Config.Sites = []config.Site{{Key: "other"}}
	entry.Config.Lines = []config.Line{{URL: "https://example.com/other"}}
	var results []SiteResult
	err := ScanEntries(t.Context(), 1, "android", []Entry{entry}, Options{Query: "片", Opener: openerFor(map[string]*fakeSession{"jar": {page: catalog.Page{Videos: []catalog.Video{{ID: "1"}}}}}), Fetch: func(context.Context, string) (config.Response, error) {
		t.Error("followed depot line")
		return config.Response{}, errors.New("unexpected fetch")
	}}, func(result SiteResult) { results = append(results, result) })
	if err != nil || len(results) != 1 || results[0].Failure != nil {
		t.Fatal(results, err)
	}
	doc := results[0].Entry.Config
	if len(doc.Parsers) != 1 || doc.Parsers[0].Name != "demo" || len(doc.Flags) != 1 || doc.Flags[0] != "vip" || len(doc.Sites) != 1 || doc.Sites[0].Key != "jar" || entry.Config.Sites[0].Key != "other" {
		t.Fatal(doc)
	}
}

type jarPlaySession struct {
	fakeSession
	closed int
}

func (s *jarPlaySession) Close() { s.closed++ }
func (s *jarPlaySession) Proxy(context.Context, map[string]string, map[string]string) (proxy.SpiderResponse, error) {
	return proxy.SpiderResponse{}, nil
}

func TestPlaySiteJarOwnership(t *testing.T) {
	s := &jarPlaySession{}
	s.play = catalog.Playback{URL: "proxy://do=play", Spider: s}
	open := func(context.Context, config.Site, string, bool) (source.Session, []catalog.Category, error) {
		return s, nil, nil
	}
	call := func() (catalog.Playback, error) {
		return playSite(t.Context(), "android", fakeEntry("jar", config.KindCSP), "line", catalog.Episode{}, "", open)
	}
	play, err := call()
	if err != nil || s.closed != 0 || play.Spider != s {
		t.Fatal(play, err, s.closed)
	}
	play.Spider.Close()
	s.err = errors.New("failed")
	if _, err := call(); err == nil || s.closed != 2 {
		t.Fatal(err, s.closed)
	}
	s.err = nil
	s.play = catalog.Playback{URL: "https://example.com/media.mp4"}
	if _, err := call(); err != nil || s.closed != 3 {
		t.Fatal(err, s.closed)
	}
}
