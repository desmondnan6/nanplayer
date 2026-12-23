package logging

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func initForTest(t *testing.T, opts Options) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "logs")
	if err := Init(dir, opts); err != nil {
		t.Fatalf("Init: %v", err)
	}
	t.Cleanup(Close)
	return dir
}

func readAll(t *testing.T, dir string) string {
	t.Helper()
	Close() // flush
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	var sb strings.Builder
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatalf("ReadFile %s: %v", e.Name(), err)
		}
		sb.Write(b)
	}
	return sb.String()
}

func TestLevelFilterAndJSONShape(t *testing.T) {
	dir := initForTest(t, Options{Level: slog.LevelInfo})
	ctx := context.Background()
	Debug(ctx, "should not appear")
	Info(ctx, "app started", slog.Int("configs", 2))
	Warn(ctx, "slow", slog.String("host", "example.com"))
	Error(ctx, "play failed")

	out := readAll(t, dir)
	if strings.Contains(out, "should not appear") {
		t.Errorf("debug record leaked past Info level:\n%s", out)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 3 {
		t.Fatalf("want 3 lines, got %d:\n%s", len(lines), out)
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("line is not JSON: %v", err)
	}
	if rec["level"] != "INFO" || rec["msg"] != "app started" || rec["configs"] != float64(2) {
		t.Errorf("unexpected record: %v", rec)
	}
	if _, ok := rec["time"]; !ok {
		t.Errorf("missing time field: %v", rec)
	}
}

func TestURLRedaction(t *testing.T) {
	dir := initForTest(t, Options{})
	u, _ := url.Parse("https://user:pass@example.com/api/list?token=SECRET123#frag")
	Info(context.Background(), "fetch", URL(u), Host(u))

	out := readAll(t, dir)
	if strings.Contains(out, "SECRET123") || strings.Contains(out, "pass") || strings.Contains(out, "frag") {
		t.Errorf("secret leaked:\n%s", out)
	}
	if !strings.Contains(out, "https://example.com/api/list") {
		t.Errorf("sanitized url missing:\n%s", out)
	}
}

func TestErrStripping(t *testing.T) {
	dir := initForTest(t, Options{})
	err := errors.New("GET https://example.com/x?token=abc123 failed: Authorization: Bearer tok_999 password=hunter2")
	Warn(context.Background(), "source failed", Err(err))

	out := readAll(t, dir)
	for _, bad := range []string{"abc123", "tok_999", "hunter2"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q leaked:\n%s", bad, out)
		}
	}
	if !strings.Contains(out, "***") {
		t.Errorf("expected redaction markers:\n%s", out)
	}
}

func TestFallbackScanOnAttrs(t *testing.T) {
	dir := initForTest(t, Options{})
	// A caller that bypasses the helpers still gets scanned (§5.4).
	Info(context.Background(), "raw", slog.String("note", "cookie=sessionid42 token: xyz789"))

	out := readAll(t, dir)
	if strings.Contains(out, "sessionid42") || strings.Contains(out, "xyz789") {
		t.Errorf("fallback scan missed secrets:\n%s", out)
	}
}

func TestSizeRotation(t *testing.T) {
	dir := initForTest(t, Options{maxFileBytes: 300})
	ctx := context.Background()
	for i := 0; i < 30; i++ {
		Info(ctx, "filler line for rotation test", slog.Int("i", i))
	}
	Close()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) < 2 {
		t.Fatalf("want rolled segments, got %d files", len(entries))
	}
	for _, e := range entries {
		if _, _, ok := parseLogName(e.Name()); !ok {
			t.Errorf("unexpected file name %q", e.Name())
		}
	}
}

func TestRetentionCleanup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	old := time.Now().AddDate(0, 0, -10).Format("2006-01-02")
	recent := time.Now().AddDate(0, 0, -2).Format("2006-01-02")
	for _, name := range []string{"xiaomu-" + old + ".log", "xiaomu-" + recent + ".log", "keep.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := Init(dir, Options{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Close)
	if _, err := os.Stat(filepath.Join(dir, "xiaomu-"+old+".log")); !os.IsNotExist(err) {
		t.Errorf("10-day-old log not removed")
	}
	if _, err := os.Stat(filepath.Join(dir, "xiaomu-"+recent+".log")); err != nil {
		t.Errorf("2-day-old log wrongly removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "keep.txt")); err != nil {
		t.Errorf("non-log file touched: %v", err)
	}
}

func TestTotalSizeCleanup(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "logs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	big := strings.Repeat("x", 5000)
	if err := os.WriteFile(filepath.Join(dir, "xiaomu-"+yesterday+".log"), []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Init(dir, Options{maxTotalBytes: 1000}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Close)
	if _, err := os.Stat(filepath.Join(dir, "xiaomu-"+yesterday+".log")); !os.IsNotExist(err) {
		t.Errorf("over-ceiling oldest file not removed")
	}
}

func TestQueueFullDropsLowKeepsHigh(t *testing.T) {
	f := &facade{opts: Options{queueCap: 4}}
	f.cond = sync.NewCond(&f.mu)
	for i := 0; i < 4; i++ {
		f.enqueue(entry{level: slog.LevelInfo, line: []byte("info\n")})
	}
	// Full: another Info is dropped, a Warn evicts the oldest.
	f.enqueue(entry{level: slog.LevelInfo, line: []byte("info2\n")})
	f.enqueue(entry{level: slog.LevelWarn, line: []byte("warn\n")})
	if f.dropped != 2 {
		t.Errorf("dropped = %d, want 2", f.dropped)
	}
	last := f.queue[len(f.queue)-1]
	if string(last.line) != "warn\n" {
		t.Errorf("warn not queued, last = %q", last.line)
	}
}

func TestGuardCapturesPanic(t *testing.T) {
	dir := initForTest(t, Options{})
	Guard("test-goroutine", func() { panic("boom token=leakme") })
	out := readAll(t, dir)
	if !strings.Contains(out, "\"goroutine\":\"test-goroutine\"") {
		t.Errorf("guard record missing:\n%s", out)
	}
	if strings.Contains(out, "leakme") {
		t.Errorf("panic value not sanitized:\n%s", out)
	}
	if !strings.Contains(out, "stack") {
		t.Errorf("stack missing:\n%s", out)
	}
}

func TestCrashRepanics(t *testing.T) {
	initForTest(t, Options{})
	defer func() {
		if r := recover(); r == nil {
			t.Errorf("Crash swallowed the panic")
		}
	}()
	func() {
		defer Crash()
		panic("top-level boom")
	}()
}

func TestUnwritableDirInitFails(t *testing.T) {
	// A file where the dir should be: Init reports, does not crash.
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := Init(filepath.Join(file, "logs"), Options{}); err == nil {
		t.Errorf("Init into unwritable path should fail")
	}
	// Logging before a successful Init is a no-op, not a crash.
	Info(context.Background(), "no facade")
}

func TestParseLevel(t *testing.T) {
	cases := map[string]slog.Level{
		"debug": slog.LevelDebug, "INFO": slog.LevelInfo,
		"warn": slog.LevelWarn, "error": slog.LevelError,
		"": slog.LevelInfo, "bogus": slog.LevelInfo,
	}
	for in, want := range cases {
		if got := ParseLevel(in); got != want {
			t.Errorf("ParseLevel(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestWriterPanicLogsDirectlyAndCloses(t *testing.T) {
	var fail atomic.Bool
	dir := initForTest(t, Options{now: func() time.Time {
		if fail.Load() {
			panic("clock failed token=sample-secret")
		}
		return time.Now()
	}})
	fail.Store(true)
	Info(context.Background(), "trigger writer")
	<-global.done
	out := readAll(t, dir)
	if !strings.Contains(out, `"goroutine":"logWriter"`) || strings.Contains(out, "sample-secret") {
		t.Fatalf("writer panic record missing or not redacted: %s", out)
	}
	if global.file != nil || !global.closed {
		t.Fatal("failed writer still has an open file or queue")
	}
}
