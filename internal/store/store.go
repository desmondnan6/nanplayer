// Package store is the mobile app's local SQLite data layer.
//
// The schema is frozen in docs/schema-v1.md: one SQLite database,
// PRAGMA user_version drives forward-only migrations, the database is
// never wiped, credentials never enter it, and history never stores
// media URLs. Field shapes mirror the desktop app's JSON stores
// (historyEntry/favoriteEntry/sourceMemoryEntry/latencyEntry).
package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"github.com/arixbit/xiaomu-mobile/internal/secrets"
)

// SchemaVersion is the current schema version this build migrates to.
const SchemaVersion = 5

// Store is a handle to the local database.
type Store struct {
	db            *sql.DB
	configSecrets secrets.Store
	now           func() time.Time
}

// Open opens (creating if needed) the database at path and runs any
// pending migrations. A migration failure leaves the database at its
// old version and returns an error; the database is never deleted or
// recreated automatically.
func Open(path string) (*Store, error) {
	if path == ":memory:" {
		return OpenWithSecrets(path, secrets.NewMemory())
	}
	return OpenWithSecrets(path, secrets.Platform())
}

// OpenWithSecrets uses the app credential store for the playback snapshot key.
func OpenWithSecrets(path string, keys secrets.Store) (*Store, error) {
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection: SQLite serializes writers anyway, and this keeps
	// PRAGMA settings (foreign_keys) in force for every statement.
	db.SetMaxOpenConns(1)
	s := &Store{db: db, now: time.Now, configSecrets: keys}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

// Close closes the database.
func (s *Store) Close() error { return s.db.Close() }

// migrations maps a target user_version to the statements that move the
// schema from the previous version to it. Each step runs in one
// transaction together with the user_version bump.
var migrations = map[int][]string{
	1: {schemaV1},
	2: {`UPDATE live_sources
		SET enabled = CASE WHEN config_id IN (SELECT id FROM configs WHERE is_current = 1 AND deleted_at IS NULL)
			THEN enabled ELSE 0 END, config_id = NULL
		WHERE config_id IS NOT NULL`},
	3: {
		`ALTER TABLE history ADD COLUMN thumbnail BLOB`,
		`ALTER TABLE history ADD COLUMN visit_order INTEGER NOT NULL DEFAULT 0`,
	},
	5: {
		`CREATE TABLE IF NOT EXISTS file_servers (
			id INTEGER PRIMARY KEY,
			kind TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL DEFAULT '',
			address TEXT NOT NULL DEFAULT '',
			port INTEGER NOT NULL DEFAULT 0,
			share TEXT NOT NULL DEFAULT '',
			username TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			sort_order INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		)`,
	},
	4: {
		`CREATE TABLE site_episode_progress (
			history_id INTEGER NOT NULL REFERENCES history(id) ON DELETE CASCADE,
			line TEXT NOT NULL,
			episode TEXT NOT NULL,
			position REAL NOT NULL,
			duration REAL NOT NULL,
			PRIMARY KEY (history_id, line, episode)
		)`,
		`INSERT INTO site_episode_progress (history_id, line, episode, position, duration)
			SELECT id, line, episode, position, duration FROM history WHERE kind = 'site' AND (position > 0 OR duration > 0)`,
	},
}

func (s *Store) migrate() error {
	var version int
	if err := s.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return fmt.Errorf("store: read user_version: %w", err)
	}
	if version > SchemaVersion {
		return fmt.Errorf("store: database schema version %d is newer than supported %d", version, SchemaVersion)
	}
	for version < SchemaVersion {
		next := version + 1
		stmts, ok := migrations[next]
		if !ok {
			return fmt.Errorf("store: no migration to version %d", next)
		}
		err := s.withTx(func(tx *sql.Tx) error {
			for _, stmt := range stmts {
				if _, err := tx.Exec(stmt); err != nil {
					return err
				}
			}
			if _, err := tx.Exec(fmt.Sprintf("PRAGMA user_version = %d", next)); err != nil {
				return err
			}
			return setMeta(tx, "schema_version", fmt.Sprint(next))
		})
		if err != nil {
			return fmt.Errorf("store: migrate to version %d: %w", next, err)
		}
		version = next
	}
	// First-start bookkeeping (diagnostics only; user_version is the
	// migration source of truth).
	if _, err := s.db.Exec(
		"INSERT INTO schema_meta(key, value) VALUES('first_started_at', ?) ON CONFLICT(key) DO NOTHING",
		fmt.Sprint(s.now().Unix())); err != nil {
		return fmt.Errorf("store: record first start: %w", err)
	}
	return nil
}

func setMeta(tx *sql.Tx, key, value string) error {
	_, err := tx.Exec(
		"INSERT INTO schema_meta(key, value) VALUES(?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value",
		key, value)
	return err
}

// withTx runs fn in a transaction, rolling back on error.
func (s *Store) withTx(fn func(tx *sql.Tx) error) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Store) nowUnix() int64 { return s.now().Unix() }

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func nullableID(id int64) any {
	if id == 0 {
		return nil
	}
	return id
}

type sqlScanner interface{ Scan(...any) error }
type sqlExecer interface {
	Exec(string, ...any) (sql.Result, error)
}

func execOne(ex sqlExecer, query string, args ...any) error {
	res, err := ex.Exec(query, args...)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

type sqlQueryer interface {
	Query(string, ...any) (*sql.Rows, error)
}

func queryAll[T any](db sqlQueryer, scan func(sqlScanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

// NameKey normalizes a title for dedupe, mirroring the desktop
// titleKey: trim spaces and 《》, then lowercase.
func NameKey(name string) string {
	return strings.ToLower(strings.Trim(strings.TrimSpace(name), "《》"))
}

// ErrNotFound is returned when a requested row does not exist.
var ErrNotFound = errors.New("store: not found")

const schemaV1 = `
CREATE TABLE configs (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL DEFAULT '',
	url TEXT NOT NULL UNIQUE,
	enabled INTEGER NOT NULL DEFAULT 1,
	sort_order INTEGER NOT NULL DEFAULT 0,
	is_current INTEGER NOT NULL DEFAULT 0,
	notice TEXT NOT NULL DEFAULT '',
	last_loaded_at INTEGER NOT NULL DEFAULT 0,
	last_error TEXT NOT NULL DEFAULT '',
	deleted_at INTEGER,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX configs_one_current ON configs(is_current) WHERE is_current = 1;

CREATE TABLE sites (
	id INTEGER PRIMARY KEY,
	config_id INTEGER NOT NULL REFERENCES configs(id) ON DELETE CASCADE,
	site_key TEXT NOT NULL,
	name TEXT NOT NULL DEFAULT '',
	type INTEGER NOT NULL DEFAULT 0,
	kind TEXT NOT NULL DEFAULT '',
	api TEXT NOT NULL DEFAULT '',
	ext TEXT NOT NULL DEFAULT '',
	jar TEXT NOT NULL DEFAULT '',
	searchable INTEGER NOT NULL DEFAULT 1,
	enabled INTEGER NOT NULL DEFAULT 1,
	missing INTEGER NOT NULL DEFAULT 0,
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	UNIQUE(config_id, site_key, api, ext)
);

CREATE TABLE live_sources (
	id INTEGER PRIMARY KEY,
	config_id INTEGER REFERENCES configs(id) ON DELETE CASCADE,
	name TEXT NOT NULL DEFAULT '',
	url TEXT NOT NULL DEFAULT '',
	epg_url TEXT NOT NULL DEFAULT '',
	logo_template TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE live_favorites (
	id INTEGER PRIMARY KEY,
	live_source_id INTEGER NOT NULL REFERENCES live_sources(id) ON DELETE CASCADE,
	channel_name TEXT NOT NULL,
	group_name TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL,
	UNIQUE(live_source_id, channel_name, group_name)
);

CREATE TABLE history (
	id INTEGER PRIMARY KEY,
	kind TEXT NOT NULL,
	name TEXT NOT NULL DEFAULT '',
	pic TEXT NOT NULL DEFAULT '',
	config_id INTEGER REFERENCES configs(id) ON DELETE SET NULL,
	site_key TEXT NOT NULL DEFAULT '',
	entry_key TEXT NOT NULL DEFAULT '',
	video_id TEXT NOT NULL DEFAULT '',
	media_user TEXT NOT NULL DEFAULT '',
	line TEXT NOT NULL DEFAULT '',
	episode TEXT NOT NULL DEFAULT '',
	position REAL NOT NULL DEFAULT 0,
	duration REAL NOT NULL DEFAULT 0,
	home_hidden INTEGER NOT NULL DEFAULT 0,
	origin TEXT NOT NULL DEFAULT '',
	file_ref BLOB,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX history_site_key ON history(config_id, site_key, video_id) WHERE kind = 'site';
CREATE UNIQUE INDEX history_media_key ON history(site_key, media_user, video_id) WHERE kind = 'media';
CREATE UNIQUE INDEX history_local_key ON history(video_id) WHERE kind = 'local';
CREATE INDEX history_updated ON history(updated_at DESC, id DESC);

CREATE TABLE favorites (
	id INTEGER PRIMARY KEY,
	name TEXT NOT NULL DEFAULT '',
	name_key TEXT NOT NULL UNIQUE,
	pic TEXT NOT NULL DEFAULT '',
	config_id INTEGER REFERENCES configs(id) ON DELETE SET NULL,
	site_key TEXT NOT NULL DEFAULT '',
	entry_key TEXT NOT NULL DEFAULT '',
	video_id TEXT NOT NULL DEFAULT '',
	episode_count INTEGER NOT NULL DEFAULT 0,
	latest_episode TEXT NOT NULL DEFAULT '',
	checked_at INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE media_servers (
	id INTEGER PRIMARY KEY,
	base_url TEXT NOT NULL DEFAULT '',
	product TEXT NOT NULL DEFAULT '',
	server_id TEXT NOT NULL DEFAULT '',
	server_name TEXT NOT NULL DEFAULT '',
	username TEXT NOT NULL DEFAULT '',
	user_id TEXT NOT NULL DEFAULT '',
	device_id TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	sort_order INTEGER NOT NULL DEFAULT 0,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE source_latency (
	entry_key TEXT PRIMARY KEY,
	ms INTEGER NOT NULL,
	measured_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE source_memory (
	name_key TEXT PRIMARY KEY,
	preferred_entry_key TEXT NOT NULL DEFAULT '',
	preferred_line TEXT NOT NULL DEFAULT '',
	records TEXT NOT NULL DEFAULT '{}',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE search_history (
	query TEXT PRIMARY KEY,
	searched_at INTEGER NOT NULL,
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);

CREATE TABLE schema_meta (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
`
