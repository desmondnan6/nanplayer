package store

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/arixbit/xiaomu-mobile/internal/config"
)

// URLs, parser headers and spider initialization strings can contain secrets.
// Keep a single sealed snapshot per config in settings and only its key in
// the system credential store.
type PlaybackConfig struct {
	Spider  string
	Parsers []config.Parser
	Flags   []string
}

type playbackSnapshot struct {
	PlaybackConfig
	Values map[string]string
}

var (
	errPlaybackKey = errors.New("无法安全保存播放配置，请检查系统安全存储后重试")
	keyMu          sync.Mutex
)

func playbackKey(id int64) string { return fmt.Sprintf("config.playback.%d", id) }

func (s *Store) playbackCipher(create bool) cipher.AEAD {
	const name = "config.playback.key.v1"
	keyMu.Lock()
	defer keyMu.Unlock()
	if s.configSecrets == nil {
		return nil
	}
	encoded, found, err := s.configSecrets.Get(name)
	if err != nil {
		return nil
	}
	if !found && create {
		key := make([]byte, 32)
		if _, err := rand.Read(key); err != nil {
			return nil
		}
		encoded = base64.StdEncoding.EncodeToString(key)
		if s.configSecrets.Set(name, encoded) != nil {
			return nil
		}
	}
	key, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(key) != 32 {
		return nil
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil
	}
	return aead
}

func (s *Store) savePlayback(tx *sql.Tx, now, id int64, p *PlaybackConfig, sites []Site) ([]Site, error) {
	key := playbackKey(id)
	snap := playbackSnapshot{Values: map[string]string{}}
	if p != nil {
		snap.PlaybackConfig = *p
	}
	sites = slices.Clone(sites)
	for i, site := range sites {
		if site.Jar != "" {
			k := fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(site.Jar)))
			snap.Values[k] = site.Jar
			sites[i].Jar = k
		}
		if site.Kind == string(config.KindCSP) && site.Ext != "" {
			k := (config.Site{Kind: config.KindCSP, Ext: site.Ext}).ExtKey()
			// Preserve the row id and enabled toggle when refreshing a pre-snapshot site.
			if _, err := tx.Exec(`UPDATE OR IGNORE sites SET ext=? WHERE config_id=? AND site_key=? AND api=? AND ext=?`, k, id, site.SiteKey, site.API, site.Ext); err != nil {
				return nil, err
			}
			snap.Values[k] = site.Ext
			sites[i].Ext = k
		}
	}
	if len(snap.Values) == 0 && len(snap.Flags) == 0 && len(snap.Parsers) == 0 && snap.Spider == "" {
		_, err := tx.Exec("DELETE FROM settings WHERE key = ?", key)
		return sites, err
	}
	// Never rotate a missing key while any ciphertext still depends on it.
	// A well-formed but wrong key must also fail before replacing this snapshot.
	var old string
	err := tx.QueryRow("SELECT value FROM settings WHERE key=?", key).Scan(&old)
	existing := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	var hasSnapshots bool
	if !existing {
		if err := tx.QueryRow("SELECT EXISTS(SELECT 1 FROM settings WHERE key GLOB 'config.playback.[0-9]*')").Scan(&hasSnapshots); err != nil {
			return nil, err
		}
	}
	aead := s.playbackCipher(!existing && !hasSnapshots)
	if aead == nil || existing && decodePlayback(aead, key, old) == nil {
		return nil, errPlaybackKey
	}
	plain, err := json.Marshal(snap)
	if err != nil {
		return nil, err
	}
	return sites, setSetting(tx, now, key, aead.Seal(nil, nil, plain, []byte(key)))
}

// ConfigSites reads the site set and its matching playback context together.
// Legacy rows have no settings entry and keep their original fields.
func (s *Store) ConfigSites(id int64, includeMissing bool) (Config, []Site, error) {
	var c Config
	var sites []Site
	key := playbackKey(id)
	var raw string
	err := s.withTx(func(tx *sql.Tx) error {
		var err error
		c, err = scanConfig(tx.QueryRow("SELECT "+configCols+" FROM configs WHERE id=? AND deleted_at IS NULL", id))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		q := "SELECT " + siteCols + " FROM sites WHERE config_id=?"
		if !includeMissing {
			q += " AND missing=0"
		}
		sites, err = queryAll(tx, scanSite, q+" ORDER BY sort_order,id", id)
		if err != nil {
			return err
		}
		err = tx.QueryRow("SELECT value FROM settings WHERE key=?", key).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	})
	if err != nil {
		return Config{}, nil, err
	}
	var snap *playbackSnapshot
	if raw != "" {
		snap = decodePlayback(s.playbackCipher(false), key, raw)
	}
	if snap != nil {
		c.Playback = &snap.PlaybackConfig
	} else {
		snap = &playbackSnapshot{}
	}
	for i, site := range sites {
		if strings.HasPrefix(site.Jar, "sha256:") {
			sites[i].Jar = snap.Values[site.Jar]
		}
		if site.Kind == string(config.KindCSP) && strings.HasPrefix(site.Ext, "sha256:") {
			sites[i].Ext = snap.Values[site.Ext]
		}
	}
	return c, sites, nil
}

// A locked or replaced key and damaged ciphertext degrade only the optional
// fields. Never retry decryption with a newly generated key.
func decodePlayback(aead cipher.AEAD, key, raw string) *playbackSnapshot {
	if aead == nil {
		return nil
	}
	var sealed []byte
	if json.Unmarshal([]byte(raw), &sealed) != nil {
		return nil
	}
	plain, err := aead.Open(nil, nil, sealed, []byte(key))
	var snap playbackSnapshot
	if err != nil || json.Unmarshal(plain, &snap) != nil {
		return nil
	}
	return &snap
}
