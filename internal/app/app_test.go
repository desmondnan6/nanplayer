package app

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/httpx"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
)

// TestMain registers an in-memory platform secrets store, mirroring
// package main's mygo.Secrets registration, so Bootstrap's happy
// path stays non-degraded in tests.
func TestMain(m *testing.M) {
	secrets.RegisterPlatform(func() secrets.Store { return secrets.NewMemory() })
	checksumRetryDelay = 0
	probeGitHub = false
	os.Exit(m.Run())
}

func readLogs(t *testing.T, dir string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, logsDirName, "xiaomu-*.log"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("no log files under %s (err=%v)", dir, err)
	}
	var b strings.Builder
	for _, m := range matches {
		data, err := os.ReadFile(m)
		if err != nil {
			t.Fatalf("read %s: %v", m, err)
		}
		b.Write(data)
	}
	return b.String()
}

func TestBootstrapFullChain(t *testing.T) {
	dir := t.TempDir()
	a, err := Bootstrap(dir)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if a.Store == nil {
		t.Fatal("Store is nil")
	}
	if a.Playback == nil {
		t.Fatal("Playback is nil")
	}
	if len(a.Degraded) != 0 {
		t.Fatalf("Degraded = %v, want empty", a.Degraded)
	}
	if _, err := os.Stat(filepath.Join(dir, dbFileName)); err != nil {
		t.Fatalf("db file: %v", err)
	}
	if err := a.Store.SetSetting(logging.LevelSettingKey, "debug"); err != nil {
		t.Fatalf("SetSetting log.level: %v", err)
	}
	if err := a.Store.SetSetting(qualitySettingKey, "1080p"); err != nil {
		t.Fatalf("SetSetting quality: %v", err)
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Second run over the same dir picks up the stored settings.
	b, err := Bootstrap(dir)
	if err != nil {
		t.Fatalf("Bootstrap 2: %v", err)
	}
	logging.Debug(context.Background(), "bootstrap-test-debug-marker")
	if err := b.Close(); err != nil {
		t.Fatalf("Close 2: %v", err)
	}
	logs := readLogs(t, dir)
	if !strings.Contains(logs, "bootstrap-test-debug-marker") {
		t.Fatalf("debug marker missing; log.level from settings not applied:\n%s", logs)
	}
	if !strings.Contains(logs, "app started") {
		t.Fatalf("startup line missing:\n%s", logs)
	}
}

func TestBootstrapDegradedDir(t *testing.T) {
	file := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := Bootstrap(filepath.Join(file, "sub"))
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	if a.Store == nil {
		t.Fatal("Store is nil; want in-memory fallback")
	}
	if a.Playback == nil {
		t.Fatal("Playback is nil")
	}
	if len(a.Degraded) == 0 {
		t.Fatal("Degraded empty; want fallbacks recorded")
	}
	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestBootstrapIdempotent(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 2; i++ {
		a, err := Bootstrap(dir)
		if err != nil {
			t.Fatalf("Bootstrap %d: %v", i, err)
		}
		if err := a.Close(); err != nil {
			t.Fatalf("Close %d: %v", i, err)
		}
		// Second Close is a no-op returning the same result.
		if err := a.Close(); err != nil {
			t.Fatalf("Close again %d: %v", i, err)
		}
	}
}

func TestCloseZeroApp(t *testing.T) {
	var a App
	if err := a.Close(); err != nil {
		t.Fatalf("zero App Close: %v", err)
	}
}

func TestHttpxSlowLogGoesToFile(t *testing.T) {
	dir := t.TempDir()
	a, err := Bootstrap(dir)
	if err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// No Logger in options: the record path must fall back to the
	// logger Bootstrap injected via httpx.SetDefaultLogger.
	client := &http.Client{Transport: httpx.WrapRoundTripper(http.DefaultTransport, httpx.TracingOptions{
		Threshold: time.Nanosecond,
	})}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("GET: %v", err)
	}
	resp.Body.Close()

	if err := a.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if logs := readLogs(t, dir); !strings.Contains(logs, "slow external http request") {
		t.Fatalf("slow-request log missing from file:\n%s", logs)
	}
}
