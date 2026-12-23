package store

import (
	"database/sql"
	"errors"
)

// History kinds (§2.4). The desktop's legacy "nas" kind is not created
// on mobile.
const (
	HistoryKindSite  = "site"
	HistoryKindMedia = "media"
	HistoryKindLocal = "local"
)

// HistoryLimit caps history rows, mirroring the desktop historyLimit.
const HistoryLimit = 200

// HistoryEndSlackSeconds: position >= duration-5 counts as watched
// (desktop historyEndSlack).
const HistoryEndSlackSeconds = 5

// History is one history/resume row (§2.4). It never carries a media
// URL: resume re-asks the source, exactly like the desktop.
type History struct {
	ID         int64
	Kind       string
	Name       string
	Pic        string
	Thumbnail  []byte // local JPEG, loaded only for home cards
	ConfigID   int64  // 0 = none (NULL)
	SiteKey    string
	EntryKey   string
	VideoID    string
	MediaUser  string
	Line       string
	Episode    string
	Position   float64
	Duration   float64
	HomeHidden bool
	Origin     string
	FileRef    []byte // local kind: bookmark / SAF URI bytes
	CreatedAt  int64
	UpdatedAt  int64
}

const historyCols = `id, kind, name, pic, COALESCE(config_id, 0), site_key, entry_key,
	video_id, media_user, line, episode, position, duration, home_hidden, origin,
	file_ref, created_at, updated_at`

func scanHistory(row sqlScanner) (History, error) {
	var h History
	var hidden int
	err := row.Scan(&h.ID, &h.Kind, &h.Name, &h.Pic, &h.ConfigID, &h.SiteKey,
		&h.EntryKey, &h.VideoID, &h.MediaUser, &h.Line, &h.Episode, &h.Position,
		&h.Duration, &hidden, &h.Origin, &h.FileRef, &h.CreatedAt, &h.UpdatedAt)
	h.HomeHidden = hidden != 0
	return h, err
}

// SaveHistory upserts one history row by its kind-specific identity
// (§2.4: site = config+site+video, media = server+account+video,
// local = video_id hash) and trims the table to HistoryLimit rows,
// oldest first. A site row whose config was deleted (config_id NULL)
// is matched on (site_key, video_id) with config_id IS NULL.
func (s *Store) SaveHistory(h History) error {
	return s.withTx(func(tx *sql.Tx) error {
		now := s.nowUnix()
		var visitOrder int64
		if err := tx.QueryRow("SELECT COALESCE(MAX(visit_order), 0) + 1 FROM history").Scan(&visitOrder); err != nil {
			return err
		}
		configArg := nullableID(h.ConfigID)
		var where string
		var args []any
		switch h.Kind {
		case HistoryKindSite:
			if h.ConfigID != 0 {
				where = "kind = 'site' AND config_id = ? AND site_key = ? AND video_id = ?"
				args = []any{h.ConfigID, h.SiteKey, h.VideoID}
			} else {
				where = "kind = 'site' AND config_id IS NULL AND site_key = ? AND video_id = ?"
				args = []any{h.SiteKey, h.VideoID}
			}
		case HistoryKindMedia:
			where = "kind = 'media' AND site_key = ? AND media_user = ? AND video_id = ?"
			args = []any{h.SiteKey, h.MediaUser, h.VideoID}
		case HistoryKindLocal:
			where = "kind = 'local' AND video_id = ?"
			args = []any{h.VideoID}
		default:
			return errors.New("store: unknown history kind " + h.Kind)
		}
		res, err := tx.Exec(`UPDATE history SET name = ?, pic = ?, config_id = ?, entry_key = ?,
			thumbnail = CASE WHEN ? IS NOT NULL THEN ? WHEN episode = ? THEN thumbnail ELSE NULL END,
			line = ?, episode = ?, position = ?, duration = ?, home_hidden = ?, origin = ?,
			file_ref = ?, updated_at = ?, visit_order = ? WHERE `+where,
			append([]any{h.Name, h.Pic, configArg, h.EntryKey, h.Thumbnail, h.Thumbnail, h.Episode, h.Line, h.Episode,
				h.Position, h.Duration, boolInt(h.HomeHidden), h.Origin, h.FileRef, now, visitOrder}, args...)...)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			if _, err := tx.Exec(`INSERT INTO history
				(kind, name, pic, config_id, site_key, entry_key, video_id, media_user,
				 line, episode, position, duration, home_hidden, origin, file_ref, created_at, updated_at, thumbnail, visit_order)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				h.Kind, h.Name, h.Pic, configArg, h.SiteKey, h.EntryKey, h.VideoID,
				h.MediaUser, h.Line, h.Episode, h.Position, h.Duration,
				boolInt(h.HomeHidden), h.Origin, h.FileRef, now, now, h.Thumbnail, visitOrder); err != nil {
				return err
			}
		}
		if h.Kind == HistoryKindSite && (h.Position > 0 || h.Duration > 0) {
			if _, err := tx.Exec(`INSERT INTO site_episode_progress (history_id, line, episode, position, duration)
				SELECT id, ?, ?, ?, ? FROM history WHERE `+where+`
				ON CONFLICT(history_id, line, episode) DO UPDATE
				SET position = excluded.position, duration = excluded.duration`,
				append([]any{h.Line, h.Episode, h.Position, h.Duration}, args...)...); err != nil {
				return err
			}
		}
		_, err = tx.Exec(`DELETE FROM history WHERE id NOT IN
			(SELECT id FROM history ORDER BY updated_at DESC, visit_order DESC, id DESC LIMIT ?)`, HistoryLimit)
		return err
	})
}

// SiteEpisodePosition reads the unfinished progress for an episode on one line.
func (s *Store) SiteEpisodePosition(configID int64, siteKey, videoID, line, episode string) (float64, error) {
	var position float64
	err := s.db.QueryRow(`SELECT ep.position FROM site_episode_progress AS ep
		JOIN history AS h ON h.id = ep.history_id
		WHERE h.kind = 'site' AND h.config_id IS ? AND h.site_key = ? AND h.video_id = ?
			AND ep.line = ? AND ep.episode = ? AND (ep.duration <= 0 OR ep.position < ep.duration - ?)
		ORDER BY h.updated_at DESC, h.visit_order DESC, h.id DESC LIMIT 1`,
		nullableID(configID), siteKey, videoID, line, episode, HistoryEndSlackSeconds).Scan(&position)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return position, err
}

// ListHistory returns history rows newest first. kind "" means all.
func (s *Store) ListHistory(kind string, limit int) ([]History, error) {
	q := "SELECT " + historyCols + " FROM history"
	var args []any
	if kind != "" {
		q += " WHERE kind = ?"
		args = append(args, kind)
	}
	q += " ORDER BY updated_at DESC, visit_order DESC, id DESC"
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	return queryAll(s.db, scanHistory, q, args...)
}

// ContinueWatching returns the home-page resume list: newest first,
// unfinished (position < duration-5, or duration unknown), not hidden.
func (s *Store) ContinueWatching(limit int) ([]History, error) {
	return s.continueWatching("", nil, limit)
}

// ContinueWatchingHome includes media history for accounts still connected.
// The Jellyfin/Plex prefixes are the same ones used to record playback history.
func (s *Store) ContinueWatchingHome(limit int) ([]History, error) {
	return s.continueWatchingHome(limit, "", "")
}

// ContinueWatchingHomeForAccount is ContinueWatchingHome scoped to one
// signed-in account (storage server id + user id), so the home strip
// follows the currently selected server instead of mixing every server.
func (s *Store) ContinueWatchingHomeForAccount(limit int, siteKey, mediaUser string) ([]History, error) {
	return s.continueWatchingHome(limit, siteKey, mediaUser)
}

func (s *Store) continueWatchingHome(limit int, siteKey, mediaUser string) ([]History, error) {
	where := `kind != 'media' OR (position > 0 AND EXISTS (
		SELECT 1 FROM media_servers AS m
		WHERE m.enabled = 1 AND m.user_id = history.media_user AND
			((m.product = 'emby' AND m.server_id = history.site_key) OR
			 (m.product = 'jellyfin' AND 'jellyfin:' || m.server_id = history.site_key) OR
			 (m.product = 'plex' AND 'plex:' || m.server_id = history.site_key))
	))`
	var args []any
	if siteKey != "" || mediaUser != "" {
		where = `kind = 'media' AND site_key = ? AND media_user = ? AND (` + where + `)`
		args = append(args, siteKey, mediaUser)
	}
	rows, err := queryAll(s.db, scanHistory, `SELECT `+historyCols+` FROM history
		WHERE `+where+` ORDER BY updated_at DESC, visit_order DESC, id DESC`, args...)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]bool)
	result := rows[:0]
	for _, h := range rows {
		if key := NameKey(h.Name); h.Kind == HistoryKindSite && key != "" {
			if seen[key] {
				continue
			}
			seen[key] = true
		}
		if h.HomeHidden || h.Duration > 0 && h.Position >= h.Duration-HistoryEndSlackSeconds {
			continue
		}
		if err := s.db.QueryRow("SELECT thumbnail FROM history WHERE id = ? AND episode = ? AND position = ?", h.ID, h.Episode, h.Position).Scan(&h.Thumbnail); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		result = append(result, h)
		if limit > 0 && len(result) == limit {
			break
		}
	}
	return result, nil
}

func (s *Store) continueWatching(filter string, args []any, limit int) ([]History, error) {
	query := `SELECT ` + historyCols + ` FROM history
		WHERE home_hidden = 0 AND (duration <= 0 OR position < duration - ?)` + filter +
		` ORDER BY updated_at DESC, visit_order DESC, id DESC LIMIT ?`
	args = append(append([]any{HistoryEndSlackSeconds}, args...), limit)
	return queryAll(s.db, scanHistory, query, args...)
}

// ListMediaHistory returns every media playback record, newest first,
// including finished titles (the record page, unlike continue-watching).
// Thumbnails load with the rows so cards can show the exit frame.
func (s *Store) ListMediaHistory(limit int) ([]History, error) {
	q := "SELECT " + historyCols + " FROM history WHERE kind = 'media' ORDER BY updated_at DESC, visit_order DESC, id DESC"
	var args []any
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	rows, err := queryAll(s.db, scanHistory, q, args...)
	if err != nil {
		return nil, err
	}
	for i := range rows {
		if err := s.db.QueryRow("SELECT thumbnail FROM history WHERE id = ?", rows[i].ID).Scan(&rows[i].Thumbnail); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
	}
	return rows, nil
}

// MediaLastUsed maps "siteKey\x00userID" to the newest playback time
// on that account, for the resource-library cards' 最近使用 line.
func (s *Store) MediaLastUsed() (map[string]int64, error) {
	rows, err := s.db.Query(`SELECT site_key, media_user, MAX(updated_at) FROM history
		WHERE kind = 'media' GROUP BY site_key, media_user`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int64)
	for rows.Next() {
		var siteKey, user string
		var at int64
		if err := rows.Scan(&siteKey, &user, &at); err != nil {
			return nil, err
		}
		out[siteKey+"\x00"+user] = at
	}
	return out, rows.Err()
}

// MediaHistory returns the saved position for one item on one account.
func (s *Store) MediaHistory(serverID, userID, itemID string) (History, error) {
	return scanHistory(s.db.QueryRow(`SELECT `+historyCols+` FROM history
		WHERE kind = 'media' AND site_key = ? AND media_user = ? AND video_id = ?`,
		serverID, userID, itemID))
}

// DeleteHistory removes one history row.
func (s *Store) DeleteHistory(id int64) error {
	return execOne(s.db, "DELETE FROM history WHERE id = ?", id)
}

// Favorite is one follow/favorite row (§2.5), deduped by NameKey.
type Favorite struct {
	ID            int64
	Name          string
	NameKey       string
	Pic           string
	ConfigID      int64 // 0 = none
	SiteKey       string
	EntryKey      string
	VideoID       string
	EpisodeCount  int
	LatestEpisode string
	CheckedAt     int64
	CreatedAt     int64
	UpdatedAt     int64
}

const favoriteCols = `id, name, name_key, pic, COALESCE(config_id, 0), site_key,
	entry_key, video_id, episode_count, latest_episode, checked_at, created_at, updated_at`

func scanFavorite(row sqlScanner) (Favorite, error) {
	var f Favorite
	err := row.Scan(&f.ID, &f.Name, &f.NameKey, &f.Pic, &f.ConfigID, &f.SiteKey,
		&f.EntryKey, &f.VideoID, &f.EpisodeCount, &f.LatestEpisode, &f.CheckedAt,
		&f.CreatedAt, &f.UpdatedAt)
	return f, err
}

// AddFavorite inserts or updates a favorite, deduped by normalized
// title (desktop titleKey semantics via NameKey).
func (s *Store) AddFavorite(f Favorite) error {
	if f.NameKey == "" {
		f.NameKey = NameKey(f.Name)
	}
	configArg := nullableID(f.ConfigID)
	now := s.nowUnix()
	_, err := s.db.Exec(`INSERT INTO favorites
		(name, name_key, pic, config_id, site_key, entry_key, video_id, episode_count, latest_episode, checked_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(name_key) DO UPDATE SET name = excluded.name, pic = excluded.pic,
			config_id = excluded.config_id, site_key = excluded.site_key,
			entry_key = excluded.entry_key, video_id = excluded.video_id,
			episode_count = excluded.episode_count, latest_episode = excluded.latest_episode,
			checked_at = excluded.checked_at, updated_at = excluded.updated_at`,
		f.Name, f.NameKey, f.Pic, configArg, f.SiteKey, f.EntryKey, f.VideoID,
		f.EpisodeCount, f.LatestEpisode, f.CheckedAt, now, now)
	return err
}

// RemoveFavorite deletes a favorite by normalized title.
func (s *Store) RemoveFavorite(name string) error {
	return execOne(s.db, "DELETE FROM favorites WHERE name_key = ?", NameKey(name))
}

// IsFavorite reports whether a title is favorited.
func (s *Store) IsFavorite(name string) (bool, error) {
	var n int
	err := s.db.QueryRow("SELECT COUNT(*) FROM favorites WHERE name_key = ?", NameKey(name)).Scan(&n)
	return n > 0, err
}

// ListFavorites returns favorites newest first.
func (s *Store) ListFavorites() ([]Favorite, error) {
	return queryAll(s.db, scanFavorite, "SELECT "+favoriteCols+" FROM favorites ORDER BY updated_at DESC, id DESC")
}

// UpdateFavoriteCheck records a follow-check result (episode count,
// latest episode, check time) for one favorite.
func (s *Store) UpdateFavoriteCheck(nameKey string, episodeCount int, latestEpisode string, checkedAt int64) error {
	return execOne(s.db, `UPDATE favorites SET episode_count = ?, latest_episode = ?,
		checked_at = ?, updated_at = ? WHERE name_key = ?`,
		episodeCount, latestEpisode, checkedAt, s.nowUnix(), nameKey)
}
