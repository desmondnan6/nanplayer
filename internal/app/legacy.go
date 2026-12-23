package app

import (
	"context"
	"os"
	"path/filepath"

	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// legacyDirName is the app name MyGo's PathUserData joined before the
// NanPlayer rename: the data directory was <config>/Xiaomu, it is now
// <config>/NanPlayer. The rename orphaned the old database (logged-in
// servers, history, settings) in the sibling directory; the tokens
// survived in the platform secret store, which keys on the unchanged
// app identifier. mergeLegacyStore folds the old database back in.
//
// Do not change "name" in mygo.json again without adding the previous
// name here: PathUserData follows it, and the data would move again.
const legacyDirName = "Xiaomu"
const currentDirName = "NanPlayer"

// mergeLegacyStore merges the pre-rename database next to dir into st
// once, then renames the legacy files aside so nothing re-imports.
// Any failure degrades: the app still opens on the current database
// and the merge retries on the next launch.
func mergeLegacyStore(dir string, st *store.Store, a *App) {
	if filepath.Base(dir) != currentDirName {
		return
	}
	legacyDB := filepath.Join(filepath.Dir(dir), legacyDirName, dbFileName)
	if _, err := os.Stat(legacyDB); err != nil {
		return
	}
	if err := st.MergeLegacyDB(legacyDB); err != nil {
		a.degraded("legacy-merge")
		logging.Warn(context.Background(), "legacy database merge failed", logging.Err(err))
		return
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		// Best effort: the merge marker in the database already
		// prevents a re-import if a rename fails.
		os.Rename(legacyDB+suffix, legacyDB+suffix+".migrated")
	}
	logging.Info(context.Background(), "legacy database merged")
}
