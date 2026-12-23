package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// LegacyMergeSetting marks that the pre-rename (Xiaomu) database has
// been merged into this one, so a later launch never re-imports rows
// the user has since deleted.
const LegacyMergeSetting = "legacy.xiaomu.merged"

// MergeLegacyDB folds the database at path (the app-private database
// from before the NanPlayer rename, when MyGo's PathUserData joined
// the old app name "Xiaomu" instead of "NanPlayer") into this store.
//
// Rows already present here win: a server the user re-added after the
// rename is kept as-is and the legacy copy is skipped, so merging
// never loses newer data. Legacy rows with no counterpart here are
// inserted, with config/live-source ids remapped to this database's
// ids. Columns are intersected with the legacy schema, so an older
// legacy database (missing newer tables/columns) merges cleanly.
//
// The merge is one transaction and records LegacyMergeSetting; a
// second call is a no-op. The legacy file itself is left untouched —
// the caller renames it away after a successful merge.
func (s *Store) MergeLegacyDB(path string) error {
	var marker string
	err := s.db.QueryRow(`SELECT value FROM settings WHERE key = ?`, LegacyMergeSetting).Scan(&marker)
	if err == nil {
		return nil
	}
	if err != sql.ErrNoRows {
		return fmt.Errorf("store: legacy merge marker: %w", err)
	}
	if _, err := s.db.Exec(`ATTACH DATABASE ? AS legacy`, path); err != nil {
		return fmt.Errorf("store: attach legacy database: %w", err)
	}
	defer s.db.Exec(`DETACH DATABASE legacy`)
	return s.withTx(func(tx *sql.Tx) error {
		m := &legacyMerge{tx: tx}
		if err := m.run(); err != nil {
			return err
		}
		now := s.nowUnix()
		_, err := tx.Exec(
			`INSERT INTO settings(key, value, created_at, updated_at) VALUES(?, 'true', ?, ?)
			 ON CONFLICT(key) DO NOTHING`, LegacyMergeSetting, now, now)
		if err != nil {
			return fmt.Errorf("store: legacy merge marker: %w", err)
		}
		return nil
	})
}

type legacyMerge struct {
	tx         *sql.Tx
	configIDs  map[int64]int64 // legacy config id -> this database's id
	liveIDs    map[int64]int64 // legacy live source id -> this database's id
	legacyCols map[string][]string
}

func (m *legacyMerge) run() error {
	m.configIDs = map[int64]int64{}
	m.liveIDs = map[int64]int64{}
	m.legacyCols = map[string][]string{}
	steps := []func() error{
		m.configs,
		m.sites,
		m.liveSources,
		m.liveFavorites,
		m.mediaServers,
		m.fileServers,
		m.history,
		m.favorites,
		func() error { return m.copyTable("settings") },
		func() error { return m.copyTable("search_history") },
		func() error { return m.copyTable("source_latency") },
		func() error { return m.copyTable("source_memory") },
	}
	for _, step := range steps {
		if err := step(); err != nil {
			return err
		}
	}
	return nil
}

// columns returns table's column names in schema ("main" or "legacy"),
// nil when the table does not exist there.
func (m *legacyMerge) columns(schema, table string) ([]string, error) {
	if schema == "legacy" {
		if cols, ok := m.legacyCols[table]; ok {
			return cols, nil
		}
	}
	rows, err := m.tx.Query(fmt.Sprintf(`PRAGMA %s.table_info(%s)`, schema, table))
	if err != nil {
		return nil, fmt.Errorf("store: legacy merge columns %s.%s: %w", schema, table, err)
	}
	defer rows.Close()
	var cols []string
	for rows.Next() {
		var cid int
		var name, typ string
		var notNull, pk int
		var dflt any
		if err := rows.Scan(&cid, &name, &typ, &notNull, &dflt, &pk); err != nil {
			return nil, err
		}
		cols = append(cols, name)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if schema == "legacy" {
		m.legacyCols[table] = cols
	}
	return cols, nil
}

// commonCols is the columns table has in both databases, minus the
// excluded ones (row ids never carry over).
func (m *legacyMerge) commonCols(table string, exclude ...string) ([]string, error) {
	legacy, err := m.columns("legacy", table)
	if err != nil || legacy == nil {
		return nil, err
	}
	main, err := m.columns("main", table)
	if err != nil {
		return nil, err
	}
	inMain := map[string]bool{}
	for _, c := range main {
		inMain[c] = true
	}
	skip := map[string]bool{"id": true}
	for _, c := range exclude {
		skip[c] = true
	}
	var cols []string
	for _, c := range legacy {
		if inMain[c] && !skip[c] {
			cols = append(cols, c)
		}
	}
	return cols, nil
}

// legacyRows reads every legacy row of table as column->value maps,
// including the legacy id when the table has one.
func (m *legacyMerge) legacyRows(table string, cols []string) ([]map[string]any, error) {
	legacy, err := m.columns("legacy", table)
	if err != nil || legacy == nil {
		return nil, err
	}
	sel := cols
	hasID := false
	for _, c := range legacy {
		if c == "id" {
			hasID = true
		}
	}
	if hasID {
		sel = append([]string{"id"}, cols...)
	}
	rows, err := m.tx.Query(fmt.Sprintf(`SELECT %s FROM legacy.%s`, strings.Join(sel, ", "), table))
	if err != nil {
		return nil, fmt.Errorf("store: legacy merge read %s: %w", table, err)
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		vals := make([]any, len(sel))
		ptrs := make([]any, len(sel))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		if err := rows.Scan(ptrs...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(sel))
		for i, c := range sel {
			row[c] = vals[i]
		}
		out = append(out, row)
	}
	return out, rows.Err()
}

// insert writes one row into table over cols, returning the new id.
func (m *legacyMerge) insert(table string, cols []string, row map[string]any, ignore bool) (int64, error) {
	verb := "INSERT"
	if ignore {
		verb = "INSERT OR IGNORE"
	}
	marks := make([]string, len(cols))
	args := make([]any, len(cols))
	for i, c := range cols {
		marks[i] = "?"
		args[i] = row[c]
	}
	res, err := m.tx.Exec(fmt.Sprintf(`%s INTO %s(%s) VALUES(%s)`,
		verb, table, strings.Join(cols, ", "), strings.Join(marks, ", ")), args...)
	if err != nil {
		return 0, fmt.Errorf("store: legacy merge insert %s: %w", table, err)
	}
	return res.LastInsertId()
}

// findID returns the id of the main row matching where, or 0.
func (m *legacyMerge) findID(table, where string, args ...any) (int64, error) {
	var id int64
	err := m.tx.QueryRow(fmt.Sprintf(`SELECT id FROM %s WHERE %s LIMIT 1`, table, where), args...).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("store: legacy merge find %s: %w", table, err)
	}
	return id, nil
}

func rowID(row map[string]any) int64 {
	id, _ := row["id"].(int64)
	return id
}

// remapConfig rewrites row's config_id through the id map; an
// unmapped or absent config becomes NULL.
func (m *legacyMerge) remapConfig(row map[string]any) {
	old, ok := row["config_id"].(int64)
	if !ok {
		row["config_id"] = nil
		return
	}
	if id, ok := m.configIDs[old]; ok {
		row["config_id"] = id
	} else {
		row["config_id"] = nil
	}
}

func (m *legacyMerge) configs() error {
	cols, err := m.commonCols("configs")
	if err != nil || cols == nil {
		return err
	}
	rows, err := m.legacyRows("configs", cols)
	if err != nil {
		return err
	}
	for _, row := range rows {
		id, err := m.findID("configs", "url = ?", row["url"])
		if err != nil {
			return err
		}
		if id == 0 {
			// Never steal the current-config slot from this database.
			row["is_current"] = int64(0)
			if id, err = m.insert("configs", cols, row, false); err != nil {
				return err
			}
		}
		m.configIDs[rowID(row)] = id
	}
	return nil
}

func (m *legacyMerge) sites() error {
	cols, err := m.commonCols("sites")
	if err != nil || cols == nil {
		return err
	}
	rows, err := m.legacyRows("sites", cols)
	if err != nil {
		return err
	}
	for _, row := range rows {
		old, ok := row["config_id"].(int64)
		if !ok {
			continue
		}
		id, ok := m.configIDs[old]
		if !ok {
			continue
		}
		row["config_id"] = id
		if _, err := m.insert("sites", cols, row, true); err != nil {
			return err
		}
	}
	return nil
}

func (m *legacyMerge) liveSources() error {
	cols, err := m.commonCols("live_sources")
	if err != nil || cols == nil {
		return err
	}
	rows, err := m.legacyRows("live_sources", cols)
	if err != nil {
		return err
	}
	for _, row := range rows {
		id, err := m.findID("live_sources", "url = ? AND name = ?", row["url"], row["name"])
		if err != nil {
			return err
		}
		if id == 0 {
			m.remapConfig(row)
			if id, err = m.insert("live_sources", cols, row, false); err != nil {
				return err
			}
		}
		m.liveIDs[rowID(row)] = id
	}
	return nil
}

func (m *legacyMerge) liveFavorites() error {
	cols, err := m.commonCols("live_favorites")
	if err != nil || cols == nil {
		return err
	}
	rows, err := m.legacyRows("live_favorites", cols)
	if err != nil {
		return err
	}
	for _, row := range rows {
		old, ok := row["live_source_id"].(int64)
		if !ok {
			continue
		}
		id, ok := m.liveIDs[old]
		if !ok {
			continue
		}
		row["live_source_id"] = id
		if _, err := m.insert("live_favorites", cols, row, true); err != nil {
			return err
		}
	}
	return nil
}

// mediaServers restores the logged-in Emby/Jellyfin/Plex servers.
// The token itself lives in the platform secret store under the
// (unchanged) app identifier, so re-inserting the server row is
// enough to be logged in again.
func (m *legacyMerge) mediaServers() error {
	cols, err := m.commonCols("media_servers")
	if err != nil || cols == nil {
		return err
	}
	rows, err := m.legacyRows("media_servers", cols)
	if err != nil {
		return err
	}
	for _, row := range rows {
		var id int64
		if row["server_id"] != "" && row["user_id"] != "" {
			id, err = m.findID("media_servers",
				"product = ? AND server_id = ? AND user_id = ?",
				row["product"], row["server_id"], row["user_id"])
		} else {
			id, err = m.findID("media_servers",
				"product = ? AND base_url = ? AND username = ?",
				row["product"], row["base_url"], row["username"])
		}
		if err != nil {
			return err
		}
		if id == 0 {
			if _, err := m.insert("media_servers", cols, row, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *legacyMerge) fileServers() error {
	cols, err := m.commonCols("file_servers")
	if err != nil || cols == nil {
		return err
	}
	rows, err := m.legacyRows("file_servers", cols)
	if err != nil {
		return err
	}
	for _, row := range rows {
		id, err := m.findID("file_servers",
			"kind = ? AND address = ? AND port = ? AND share = ? AND username = ?",
			row["kind"], row["address"], row["port"], row["share"], row["username"])
		if err != nil {
			return err
		}
		if id == 0 {
			if _, err := m.insert("file_servers", cols, row, false); err != nil {
				return err
			}
		}
	}
	return nil
}

func (m *legacyMerge) history() error {
	cols, err := m.commonCols("history")
	if err != nil || cols == nil {
		return err
	}
	rows, err := m.legacyRows("history", cols)
	if err != nil {
		return err
	}
	for _, row := range rows {
		m.remapConfig(row)
		if _, err := m.insert("history", cols, row, true); err != nil {
			return err
		}
	}
	return nil
}

func (m *legacyMerge) favorites() error {
	cols, err := m.commonCols("favorites")
	if err != nil || cols == nil {
		return err
	}
	rows, err := m.legacyRows("favorites", cols)
	if err != nil {
		return err
	}
	for _, row := range rows {
		m.remapConfig(row)
		if _, err := m.insert("favorites", cols, row, true); err != nil {
			return err
		}
	}
	return nil
}

// copyTable copies a table whose primary key is a natural key:
// existing rows here win, missing legacy rows are inserted.
func (m *legacyMerge) copyTable(table string) error {
	cols, err := m.commonCols(table)
	if err != nil || cols == nil {
		return err
	}
	rows, err := m.legacyRows(table, cols)
	if err != nil {
		return err
	}
	for _, row := range rows {
		if _, err := m.insert(table, cols, row, true); err != nil {
			return err
		}
	}
	return nil
}
