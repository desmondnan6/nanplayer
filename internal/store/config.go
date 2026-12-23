package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
)

// escapeLike escapes LIKE wildcards for use with ESCAPE '\'.
func escapeLike(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(s)
}

// Config is one imported user configuration (schema-v1 §2.1).
type Config struct {
	Playback     *PlaybackConfig // only populated for ImportConfig and ConfigSites
	ID           int64
	Name         string
	URL          string
	Enabled      bool
	SortOrder    int
	IsCurrent    bool
	Notice       string
	LastLoadedAt int64
	LastError    string
	DeletedAt    int64 // 0 = not deleted
	CreatedAt    int64
	UpdatedAt    int64
}

// Site is one cached site snapshot belonging to a config (§2.2). The
// identity (ConfigID, SiteKey, API, Ext) matches library.Entry.Key()
// with the config id standing in for the config URL.
type Site struct {
	ID         int64
	ConfigID   int64
	SiteKey    string
	Name       string
	Type       int
	Kind       string
	API        string
	Ext        string
	Jar        string
	Searchable bool
	Enabled    bool
	Missing    bool
	SortOrder  int
	CreatedAt  int64
	UpdatedAt  int64
}

const configCols = `id, name, url, enabled, sort_order, is_current, notice,
	last_loaded_at, last_error, COALESCE(deleted_at, 0), created_at, updated_at`

func scanConfig(row sqlScanner) (Config, error) {
	var c Config
	var enabled, current int
	err := row.Scan(&c.ID, &c.Name, &c.URL, &enabled, &c.SortOrder, &current,
		&c.Notice, &c.LastLoadedAt, &c.LastError, &c.DeletedAt, &c.CreatedAt, &c.UpdatedAt)
	c.Enabled = enabled != 0
	c.IsCurrent = current != 0
	return c, err
}

const siteCols = `id, config_id, site_key, name, type, kind, api, ext, jar,
	searchable, enabled, missing, sort_order, created_at, updated_at`

func scanSite(row sqlScanner) (Site, error) {
	var s Site
	var searchable, enabled, missing int
	err := row.Scan(&s.ID, &s.ConfigID, &s.SiteKey, &s.Name, &s.Type, &s.Kind,
		&s.API, &s.Ext, &s.Jar, &searchable, &enabled, &missing, &s.SortOrder,
		&s.CreatedAt, &s.UpdatedAt)
	s.Searchable = searchable != 0
	s.Enabled = enabled != 0
	s.Missing = missing != 0
	return s, err
}

// AddConfig inserts a config, or restores a soft-deleted one with the
// same URL (clearing deleted_at, keeping the original id) and relinks
// orphaned history/favorites whose entry_key carries that config URL
// (§3). It returns the config id.
func (s *Store) AddConfig(c Config) (int64, error) {
	var id int64
	err := s.withTx(func(tx *sql.Tx) error {
		var err error
		id, err = addConfigTx(tx, s.nowUnix(), c)
		return err
	})
	return id, err
}

func addConfigTx(tx *sql.Tx, now int64, c Config) (int64, error) {
	var id int64
	var deletedAt sql.NullInt64
	err := tx.QueryRow("SELECT id, deleted_at FROM configs WHERE url = ?", c.URL).Scan(&id, &deletedAt)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		res, err := tx.Exec(`INSERT INTO configs
			(name, url, enabled, sort_order, notice, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			c.Name, c.URL, boolInt(c.Enabled), c.SortOrder, c.Notice, now, now)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	case err != nil:
		return 0, err
	}
	if deletedAt.Valid {
		// Restore: clear the soft delete and relink orphaned rows.
		// entry_key is configURL + "\x00" + siteKey + ... (Entry.Key()).
		// SQLite substr/length stop at the NUL byte, so match the
		// prefix with an escaped LIKE instead.
		if _, err := tx.Exec("UPDATE configs SET deleted_at = NULL, updated_at = ? WHERE id = ?", now, id); err != nil {
			return 0, err
		}
		pattern := escapeLike(c.URL) + "\x00%"
		for _, table := range []string{"history", "favorites"} {
			if _, err := tx.Exec(fmt.Sprintf(
				`UPDATE %s SET config_id = ? WHERE config_id IS NULL AND entry_key LIKE ? ESCAPE '\'`, table),
				id, pattern); err != nil {
				return 0, err
			}
		}
	}
	return id, nil
}

// ImportConfig stores a freshly fetched config and its site snapshot in
// one transaction: add/restore the config, reconcile sites, and record
// the successful load. A failure leaves no half-imported state.
func (s *Store) ImportConfig(c Config, sites []Site) (int64, error) {
	var id int64
	err := s.withTx(func(tx *sql.Tx) error {
		now := s.nowUnix()
		var err error
		id, err = addConfigTx(tx, now, c)
		if err != nil {
			return err
		}
		sites, err = s.savePlayback(tx, now, id, c.Playback, sites)
		if err != nil {
			return err
		}
		if err := replaceSitesTx(tx, now, id, sites); err != nil {
			return err
		}
		_, err = tx.Exec(`UPDATE configs SET name = ?, notice = ?, last_loaded_at = ?,
			last_error = '', updated_at = ? WHERE id = ?`, c.Name, c.Notice, now, now, id)
		return err
	})
	return id, err
}

// DeleteConfig soft-deletes a config (§3): the row stays (so the URL
// can be recognized on re-import), its site cache and live sources are
// removed, and history/favorites keep their rows with config_id NULL.
func (s *Store) DeleteConfig(id int64) error {
	return s.withTx(func(tx *sql.Tx) error {
		now := s.nowUnix()
		if _, err := tx.Exec("DELETE FROM settings WHERE key = ?", playbackKey(id)); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM sites WHERE config_id = ?", id); err != nil {
			return err
		}
		if _, err := tx.Exec("DELETE FROM live_sources WHERE config_id = ?", id); err != nil {
			return err
		}
		for _, table := range []string{"history", "favorites"} {
			if _, err := tx.Exec(fmt.Sprintf("UPDATE %s SET config_id = NULL WHERE config_id = ?", table), id); err != nil {
				return err
			}
		}
		return execOne(tx, `UPDATE configs SET deleted_at = ?, is_current = 0, updated_at = ?
			WHERE id = ? AND deleted_at IS NULL`, now, now, id)
	})
}

// SetCurrentConfig marks id as the current config, clearing any other.
// At most one row is current (partial unique index backstops this).
func (s *Store) SetCurrentConfig(id int64) error {
	return s.withTx(func(tx *sql.Tx) error {
		if _, err := tx.Exec("UPDATE configs SET is_current = 0 WHERE is_current = 1"); err != nil {
			return err
		}
		return execOne(tx, "UPDATE configs SET is_current = 1, updated_at = ? WHERE id = ? AND deleted_at IS NULL", s.nowUnix(), id)
	})
}

// CurrentConfig returns the current config, or ErrNotFound when none is
// set (first launch / all deleted → import guide).
func (s *Store) CurrentConfig() (Config, error) {
	c, err := scanConfig(s.db.QueryRow(
		"SELECT " + configCols + " FROM configs WHERE is_current = 1 AND deleted_at IS NULL"))
	if errors.Is(err, sql.ErrNoRows) {
		return Config{}, ErrNotFound
	}
	return c, err
}

// ListConfigs returns non-deleted configs in display order.
func (s *Store) ListConfigs() ([]Config, error) {
	return queryAll(s.db, scanConfig, "SELECT "+configCols+" FROM configs WHERE deleted_at IS NULL ORDER BY sort_order, id")
}

// SetConfigEnabled toggles whether a config participates in fan-out.
func (s *Store) SetConfigEnabled(id int64, enabled bool) error {
	return execOne(s.db, "UPDATE configs SET enabled = ?, updated_at = ? WHERE id = ? AND deleted_at IS NULL",
		boolInt(enabled), s.nowUnix(), id)
}

// RecordConfigError stores the latest fetch failure reason for display.
func (s *Store) RecordConfigError(id int64, msg string) error {
	_, err := s.db.Exec("UPDATE configs SET last_error = ?, updated_at = ? WHERE id = ?", msg, s.nowUnix(), id)
	return err
}

// ReplaceSites reconciles a config's site snapshot with a freshly
// parsed set (§2.2): new sites are inserted, vanished sites are marked
// missing=1 and enabled=0 (never physically deleted — history and
// favorites still point at them), reappearing sites get missing=0.
// A site's user enabled toggle is preserved across reappears.
func (s *Store) ReplaceSites(configID int64, sites []Site) error {
	return s.withTx(func(tx *sql.Tx) error {
		return replaceSitesTx(tx, s.nowUnix(), configID, sites)
	})
}

func replaceSitesTx(tx *sql.Tx, now int64, configID int64, sites []Site) error {
	seen := make(map[string]bool, len(sites))
	for _, site := range sites {
		key := site.SiteKey + "\x00" + site.API + "\x00" + site.Ext
		seen[key] = true
		res, err := tx.Exec(`UPDATE sites SET name = ?, type = ?, kind = ?, jar = ?,
			searchable = ?, missing = 0, sort_order = ?, updated_at = ?
			WHERE config_id = ? AND site_key = ? AND api = ? AND ext = ?`,
			site.Name, site.Type, site.Kind, site.Jar, boolInt(site.Searchable),
			site.SortOrder, now, configID, site.SiteKey, site.API, site.Ext)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			continue
		}
		if _, err := tx.Exec(`INSERT INTO sites
			(config_id, site_key, name, type, kind, api, ext, jar, searchable, enabled, missing, sort_order, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?)`,
			configID, site.SiteKey, site.Name, site.Type, site.Kind, site.API, site.Ext,
			site.Jar, boolInt(site.Searchable), boolInt(site.Enabled), site.SortOrder, now, now); err != nil {
			return err
		}
	}
	rows, err := tx.Query("SELECT id, site_key, api, ext FROM sites WHERE config_id = ?", configID)
	if err != nil {
		return err
	}
	var vanished []int64
	for rows.Next() {
		var id int64
		var siteKey, api, ext string
		if err := rows.Scan(&id, &siteKey, &api, &ext); err != nil {
			rows.Close()
			return err
		}
		if !seen[siteKey+"\x00"+api+"\x00"+ext] {
			vanished = append(vanished, id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range vanished {
		if _, err := tx.Exec("UPDATE sites SET missing = 1, enabled = 0, updated_at = ? WHERE id = ?", now, id); err != nil {
			return err
		}
	}
	return nil
}

// ListSites returns a config's sites in display order. Missing sites
// are included only when includeMissing is true.
func (s *Store) ListSites(configID int64, includeMissing bool) ([]Site, error) {
	_, sites, err := s.ConfigSites(configID, includeMissing)
	if errors.Is(err, ErrNotFound) {
		return nil, nil
	}
	return sites, err
}

// SetSiteEnabled toggles a site's user enabled flag.
func (s *Store) SetSiteEnabled(id int64, enabled bool) error {
	return execOne(s.db, "UPDATE sites SET enabled = ?, updated_at = ? WHERE id = ?", boolInt(enabled), s.nowUnix(), id)
}
