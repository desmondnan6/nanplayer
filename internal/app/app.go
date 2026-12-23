// Package app wires the host startup sequence: app-private dir →
// logging → store → settings (log level, playback quality) → playback
// service → httpx slow-log injection (docs/logging.md §6). Every step
// degrades instead of failing the launch: a player whose database
// cannot open still opens, on an in-memory store.
package app

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/arixbit/xiaomu-mobile/internal/httpx"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/playback"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// On-disk layout under the app-private dir.
const (
	dbFileName  = "xiaomu.db"
	logsDirName = "logs"
)

// qualitySettingKey is the settings key playback.New documents
// ("playback.quality"; "" means auto).
const qualitySettingKey = "playback.quality"

// App holds the wired-up services for one app run. The UI layer
// (later tasks) reads Store and Playback from here.
type App struct {
	// Dir is the app-private data directory in use.
	Dir string
	// Store is the local database. It is in-memory backed when the
	// file database could not open, and nil only if even that failed;
	// callers must nil-check.
	Store *store.Store
	// Playback is the playback wiring service (proxy starts lazily).
	Playback *playback.Service
	// Secrets is the credential store (schema-v1 §4): the platform
	// store when reachable, an in-memory store when degraded.
	Secrets secrets.Store
	// Service is the UI-facing data service (home/library/live/settings).
	Service *Service
	// Degraded lists the startup fallbacks taken, as short step
	// labels (no paths, no credentials), for logs and diagnostics.
	Degraded []string

	closeOnce sync.Once
	closeErr  error
}

// Bootstrap runs the startup sequence over dir (the app-private
// directory from the MyGo host). An empty dir falls back to a temp
// directory. Bootstrap returns an error only in shapes the caller
// cannot degrade from; today every step degrades, so the error is
// always nil and fallbacks are reported in App.Degraded.
func Bootstrap(dir string) (*App, error) {
	a := &App{}
	if dir == "" {
		dir = filepath.Join(os.TempDir(), "xiaomu")
		a.degraded("private-dir")
	}
	a.Dir = dir
	if err := os.MkdirAll(dir, 0o700); err != nil {
		a.degraded("create-dir")
	}

	// Logging first, at the default level: the configured level lives
	// in the store, which is not open yet. A failed Init leaves the
	// facade in its no-op state; logging calls stay safe.
	logOK := logging.Init(filepath.Join(dir, logsDirName), logging.Options{Level: slog.LevelInfo}) == nil
	if !logOK {
		a.degraded("log-init")
	}

	a.Secrets = openSecrets(a)
	st, storeMode := openStore(filepath.Join(dir, dbFileName), a)
	a.Store = st
	if st != nil && storeMode == "file" {
		mergeLegacyStore(dir, st, a)
	}

	level := slog.LevelInfo
	quality := ""
	if st != nil {
		var ls string
		if ok, err := st.GetSetting(logging.LevelSettingKey, &ls); err == nil && ok {
			level = logging.ParseLevel(ls)
		}
		var qs string
		if ok, err := st.GetSetting(qualitySettingKey, &qs); err == nil && ok {
			quality = qs
		}
	}

	if logOK && level != slog.LevelInfo {
		// The facade has no dynamic level setter; re-Init is its
		// existing mechanism — it closes the old facade and resumes
		// the same day's file. A failed re-Init keeps the old facade.
		if err := logging.Init(filepath.Join(dir, logsDirName), logging.Options{Level: level}); err != nil {
			a.degraded("log-level")
		}
	}
	if logOK {
		// After the final Init, so the injected logger is the live
		// facade's (docs/logging.md §6).
		httpx.SetDefaultLogger(logging.Logger())
	}

	a.Playback = playback.New(st, quality)
	a.Service = NewService(a)
	// Pan credentials live in Secrets (schema-v1 §4); load them into
	// the pan package so playback resolves shares signed-in.
	a.Service.restorePanCredentials(context.Background())

	logging.Info(context.Background(), "app started",
		slog.String("store", storeMode),
		slog.String("log_level", level.String()),
		slog.Bool("degraded", len(a.Degraded) > 0))
	return a, nil
}

// openStore opens the file database, falling back to an in-memory
// store, then to no store. The file database is never deleted or
// recreated on failure (store.Open's own contract).
func openStore(path string, a *App) (*store.Store, string) {
	// The fallback login store lasts one run. Only a memory database may
	// use it for a playback encryption key.
	keys := a.Secrets
	if a.TemporaryCredentials() {
		keys = secrets.Unavailable{}
	}
	st, err := store.OpenWithSecrets(path, keys)
	if err == nil {
		return st, "file"
	}
	a.degraded("store-file")
	st, err = store.OpenWithSecrets(":memory:", a.Secrets)
	if err == nil {
		return st, "memory"
	}
	a.degraded("store-memory")
	return nil, "none"
}

const degradedSecrets = "secrets"

// openSecrets returns the platform credential store, probing it
// once: an unreachable store (no registration, or a platform
// without one) degrades to an in-memory store so logins still work
// for the run — they just do not survive a restart.
func openSecrets(a *App) secrets.Store {
	platform := secrets.Platform()
	if _, _, err := platform.Get("xiaomu.probe"); err != nil {
		a.degraded(degradedSecrets)
		return secrets.NewMemory()
	}
	return platform
}

// TemporaryCredentials reports whether logins are kept only for this run.
func (a *App) TemporaryCredentials() bool {
	return slices.Contains(a.Degraded, degradedSecrets)
}

// degraded records a startup fallback and, once logging is up, logs
// it. step is a fixed label, never a path or an error string.
func (a *App) degraded(step string) {
	a.Degraded = append(a.Degraded, step)
	logging.Warn(context.Background(), "startup degraded", slog.String("step", step))
}

// Close tears down in reverse dependency order: playback (stops the
// proxy), store, then logging (flushes). Idempotent.
func (a *App) Close() error {
	a.closeOnce.Do(func() {
		var errs []error
		if a.Playback != nil {
			errs = append(errs, a.Playback.Close())
		}
		if a.Store != nil {
			errs = append(errs, a.Store.Close())
		}
		logging.Close()
		a.closeErr = errors.Join(errs...)
	})
	return a.closeErr
}
