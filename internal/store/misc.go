package store

import (
	"database/sql"
	"encoding/json"
	"errors"
)

// LiveSource is one live playlist source (§2.3). Channels themselves
// are parsed in memory; only favorites persist.
type LiveSource struct {
	ID           int64
	ConfigID     int64 // 0 = user-imported standalone
	Name         string
	URL          string
	EPGURL       string
	LogoTemplate string
	Enabled      bool
	SortOrder    int
	CreatedAt    int64
	UpdatedAt    int64
}

// LiveFavorite is one favorited live channel (§2.3).
type LiveFavorite struct {
	ID           int64
	LiveSourceID int64
	ChannelName  string
	GroupName    string
	CreatedAt    int64
	UpdatedAt    int64
}

// AddLiveSource inserts a live source and returns its id.
func (s *Store) AddLiveSource(ls LiveSource) (int64, error) {
	now := s.nowUnix()
	res, err := s.db.Exec(`INSERT INTO live_sources
		(config_id, name, url, epg_url, logo_template, enabled, sort_order, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		nullableID(ls.ConfigID), ls.Name, ls.URL, ls.EPGURL, ls.LogoTemplate,
		boolInt(ls.Enabled), ls.SortOrder, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// AddStandaloneLiveSource saves an address once, preserving its enable state on re-import.
func (s *Store) AddStandaloneLiveSource(name, url string) (bool, error) {
	now := s.nowUnix()
	res, err := s.db.Exec(`INSERT INTO live_sources (name, url, created_at, updated_at)
		SELECT ?, ?, ?, ? WHERE NOT EXISTS (SELECT 1 FROM live_sources WHERE config_id IS NULL AND url = ?)`,
		name, url, now, now, url)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n > 0, err
}

// ListLiveSources returns live sources in display order.
func (s *Store) ListLiveSources() ([]LiveSource, error) {
	return queryAll(s.db, func(r sqlScanner) (LiveSource, error) {
		var ls LiveSource
		var enabled int
		err := r.Scan(&ls.ID, &ls.ConfigID, &ls.Name, &ls.URL, &ls.EPGURL,
			&ls.LogoTemplate, &enabled, &ls.SortOrder, &ls.CreatedAt, &ls.UpdatedAt)
		ls.Enabled = enabled != 0
		return ls, err
	}, `SELECT id, COALESCE(config_id, 0), name, url, epg_url,
		logo_template, enabled, sort_order, created_at, updated_at
		FROM live_sources ORDER BY sort_order, id`)
}

// DeleteLiveSource removes a live source (its favorites cascade).
func (s *Store) DeleteLiveSource(id int64) error {
	return execOne(s.db, "DELETE FROM live_sources WHERE id = ?", id)
}

// SetLiveSourceEnabled toggles a live source.
func (s *Store) SetLiveSourceEnabled(id int64, enabled bool) error {
	return execOne(s.db, "UPDATE live_sources SET enabled = ?, updated_at = ? WHERE id = ?",
		boolInt(enabled), s.nowUnix(), id)
}

// AddLiveFavorite favorites a channel; re-adding the same triple is a
// no-op (UNIQUE constraint).
func (s *Store) AddLiveFavorite(f LiveFavorite) error {
	now := s.nowUnix()
	_, err := s.db.Exec(`INSERT INTO live_favorites
		(live_source_id, channel_name, group_name, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?) ON CONFLICT(live_source_id, channel_name, group_name) DO NOTHING`,
		f.LiveSourceID, f.ChannelName, f.GroupName, now, now)
	return err
}

// RemoveLiveFavorite unfavorites a channel.
func (s *Store) RemoveLiveFavorite(liveSourceID int64, channelName, groupName string) error {
	return execOne(s.db, `DELETE FROM live_favorites
		WHERE live_source_id = ? AND channel_name = ? AND group_name = ?`,
		liveSourceID, channelName, groupName)
}

// ListLiveFavorites returns favorited channels, optionally for one
// source (liveSourceID 0 = all).
func (s *Store) ListLiveFavorites(liveSourceID int64) ([]LiveFavorite, error) {
	q := `SELECT id, live_source_id, channel_name, group_name, created_at, updated_at
		FROM live_favorites`
	var args []any
	if liveSourceID != 0 {
		q += " WHERE live_source_id = ?"
		args = append(args, liveSourceID)
	}
	return queryAll(s.db, func(r sqlScanner) (LiveFavorite, error) {
		var f LiveFavorite
		err := r.Scan(&f.ID, &f.LiveSourceID, &f.ChannelName, &f.GroupName, &f.CreatedAt, &f.UpdatedAt)
		return f, err
	}, q+" ORDER BY id", args...)
}

// MediaServer is the non-secret part of an Emby/Jellyfin session
// (§2.6). Access tokens and passwords
// never enter this table; they live in Secrets.
type MediaServer struct {
	ID         int64
	BaseURL    string
	Product    string // "emby" / "jellyfin"
	ServerID   string
	ServerName string
	Username   string
	UserID     string
	DeviceID   string
	Enabled    bool
	SortOrder  int
	CreatedAt  int64
	UpdatedAt  int64
}

// AddMediaServer inserts a media server and returns its id.
func (s *Store) AddMediaServer(m MediaServer) (int64, error) {
	now := s.nowUnix()
	res, err := s.db.Exec(`INSERT INTO media_servers
		(base_url, product, server_id, server_name, username, user_id, device_id, enabled, sort_order, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		m.BaseURL, m.Product, m.ServerID, m.ServerName, m.Username, m.UserID,
		m.DeviceID, boolInt(m.Enabled), m.SortOrder, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// UpdateMediaServer replaces the connection metadata of a saved account.
func (s *Store) UpdateMediaServer(m MediaServer) error {
	return execOne(s.db, `UPDATE media_servers SET base_url = ?, server_name = ?, username = ?,
		device_id = ?, updated_at = ? WHERE id = ? AND product = ? AND server_id = ? AND user_id = ?`,
		m.BaseURL, m.ServerName, m.Username, m.DeviceID, s.nowUnix(), m.ID, m.Product, m.ServerID, m.UserID)
}

// ListMediaServers returns media servers in display order.
func (s *Store) ListMediaServers() ([]MediaServer, error) {
	return queryAll(s.db, func(r sqlScanner) (MediaServer, error) {
		var m MediaServer
		var enabled int
		err := r.Scan(&m.ID, &m.BaseURL, &m.Product, &m.ServerID, &m.ServerName,
			&m.Username, &m.UserID, &m.DeviceID, &enabled, &m.SortOrder,
			&m.CreatedAt, &m.UpdatedAt)
		m.Enabled = enabled != 0
		return m, err
	}, `SELECT id, base_url, product, server_id, server_name,
		username, user_id, device_id, enabled, sort_order, created_at, updated_at
		FROM media_servers ORDER BY sort_order, id`)
}

// DeleteMediaServer removes a media server row.
func (s *Store) DeleteMediaServer(id int64) error {
	return execOne(s.db, "DELETE FROM media_servers WHERE id = ?", id)
}

// SetMediaServerEnabled toggles a media server.
func (s *Store) SetMediaServerEnabled(id int64, enabled bool) error {
	return execOne(s.db, "UPDATE media_servers SET enabled = ?, updated_at = ? WHERE id = ?",
		boolInt(enabled), s.nowUnix(), id)
}

// SetSetting stores a setting value JSON-encoded (§2.7). Credentials
// (ASSRT token, netdisk cookies, media tokens) must never be stored
// here — they belong in Secrets.
func (s *Store) SetSetting(key string, value any) error {
	return setSetting(s.db, s.nowUnix(), key, value)
}

func setSetting(db sqlExecer, now int64, key string, value any) error {
	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}
	_, err = db.Exec(`INSERT INTO settings(key, value, created_at, updated_at)
		VALUES (?, ?, ?, ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key, string(raw), now, now)
	return err
}

// GetSetting reads a setting into out (a pointer). found is false when
// the key is absent.
func (s *Store) GetSetting(key string, out any) (bool, error) {
	var raw string
	err := s.db.QueryRow("SELECT value FROM settings WHERE key = ?", key).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if out != nil {
		if err := json.Unmarshal([]byte(raw), out); err != nil {
			return true, err
		}
	}
	return true, nil
}

// DeleteSetting removes a setting key.
func (s *Store) DeleteSetting(key string) error {
	_, err := s.db.Exec("DELETE FROM settings WHERE key = ?", key)
	return err
}

// LatencyLimit caps source_latency rows (desktop latencyStoreLimit).
const LatencyLimit = 256

// RecordLatency upserts one source latency measurement and trims the
// table to LatencyLimit rows, oldest first.
func (s *Store) RecordLatency(entryKey string, ms int64, measuredAt int64) error {
	return s.withTx(func(tx *sql.Tx) error {
		now := s.nowUnix()
		if _, err := tx.Exec(`INSERT INTO source_latency(entry_key, ms, measured_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?) ON CONFLICT(entry_key) DO UPDATE SET
			ms = excluded.ms, measured_at = excluded.measured_at, updated_at = excluded.updated_at`,
			entryKey, ms, measuredAt, now, now); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM source_latency WHERE entry_key NOT IN
			(SELECT entry_key FROM source_latency ORDER BY measured_at DESC, entry_key DESC LIMIT ?)`, LatencyLimit)
		return err
	})
}

// GetLatency returns the last measured latency for a source.
func (s *Store) GetLatency(entryKey string) (ms int64, measuredAt int64, found bool, err error) {
	err = s.db.QueryRow("SELECT ms, measured_at FROM source_latency WHERE entry_key = ?", entryKey).
		Scan(&ms, &measuredAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false, nil
	}
	return ms, measuredAt, err == nil, err
}

// SourceMemoryLimit caps source_memory rows (desktop limit 200).
const SourceMemoryLimit = 200

// SourceMemory is the remembered preferred source/line for one title
// plus per-source success/failure counts as JSON (§2.8).
type SourceMemory struct {
	NameKey           string
	PreferredEntryKey string
	PreferredLine     string
	RecordsJSON       string
	UpdatedAt         int64
}

// PutSourceMemory upserts one title's source memory and trims the
// table to SourceMemoryLimit rows, oldest first.
func (s *Store) PutSourceMemory(m SourceMemory) error {
	if m.RecordsJSON == "" {
		m.RecordsJSON = "{}"
	}
	return s.withTx(func(tx *sql.Tx) error {
		now := s.nowUnix()
		if _, err := tx.Exec(`INSERT INTO source_memory
			(name_key, preferred_entry_key, preferred_line, records, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?) ON CONFLICT(name_key) DO UPDATE SET
			preferred_entry_key = excluded.preferred_entry_key,
			preferred_line = excluded.preferred_line, records = excluded.records,
			updated_at = excluded.updated_at`,
			m.NameKey, m.PreferredEntryKey, m.PreferredLine, m.RecordsJSON, now, now); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM source_memory WHERE name_key NOT IN
			(SELECT name_key FROM source_memory ORDER BY updated_at DESC, name_key DESC LIMIT ?)`, SourceMemoryLimit)
		return err
	})
}

// GetSourceMemory returns one title's source memory.
func (s *Store) GetSourceMemory(nameKey string) (SourceMemory, bool, error) {
	var m SourceMemory
	err := s.db.QueryRow(`SELECT name_key, preferred_entry_key, preferred_line, records, updated_at
		FROM source_memory WHERE name_key = ?`, nameKey).
		Scan(&m.NameKey, &m.PreferredEntryKey, &m.PreferredLine, &m.RecordsJSON, &m.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return SourceMemory{}, false, nil
	}
	return m, err == nil, err
}

// SearchHistoryLimit caps search_history rows. The schema doc leaves
// this to implementation with a leaning of 50; implemented as 50.
const SearchHistoryLimit = 50

// RecordSearch upserts one search query and trims to SearchHistoryLimit.
func (s *Store) RecordSearch(query string) error {
	return s.withTx(func(tx *sql.Tx) error {
		now := s.nowUnix()
		if _, err := tx.Exec(`INSERT INTO search_history(query, searched_at, created_at, updated_at)
			VALUES (?, ?, ?, ?) ON CONFLICT(query) DO UPDATE SET
			searched_at = excluded.searched_at, updated_at = excluded.updated_at`,
			query, now, now, now); err != nil {
			return err
		}
		_, err := tx.Exec(`DELETE FROM search_history WHERE query NOT IN
			(SELECT query FROM search_history ORDER BY searched_at DESC, query DESC LIMIT ?)`, SearchHistoryLimit)
		return err
	})
}

// ListSearchHistory returns recent queries newest first.
func (s *Store) ListSearchHistory(limit int) ([]string, error) {
	q := "SELECT query FROM search_history ORDER BY searched_at DESC, query DESC"
	var args []any
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	return queryAll(s.db, func(r sqlScanner) (string, error) {
		var query string
		return query, r.Scan(&query)
	}, q, args...)
}

// ClearSearchHistory removes all search history.
func (s *Store) ClearSearchHistory() error {
	_, err := s.db.Exec("DELETE FROM search_history")
	return err
}
