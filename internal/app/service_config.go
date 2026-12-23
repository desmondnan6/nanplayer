package app

import (
	"context"

	"github.com/arixbit/xiaomu-mobile/internal/importer"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// --- 设置-源管理 ---

// Configs returns the imported configs in display order, each with
// its IsCurrent marker and last fetch error for the settings list.
func (s *Service) Configs() ([]store.Config, error) {
	if s.store == nil {
		return nil, nil
	}
	return s.store.ListConfigs()
}

// CurrentConfig returns the current config, or store.ErrNotFound
// when none is set (first launch / all deleted).
func (s *Service) CurrentConfig() (store.Config, error) {
	if s.store == nil {
		return store.Config{}, store.ErrNotFound
	}
	return s.store.CurrentConfig()
}

// SwitchConfig makes id the current config.
func (s *Service) SwitchConfig(id int64) error {
	if s.store == nil {
		return ErrNoStore
	}
	return s.store.SetCurrentConfig(id)
}

// DeleteConfig soft-deletes a config: its site cache goes,
// history/favorites keep their rows unlinked, and
// re-importing the same URL restores it (store semantics).
func (s *Service) DeleteConfig(id int64) error {
	if s.store == nil {
		return ErrNoStore
	}
	return s.store.DeleteConfig(id)
}

// ImportConfig imports a config address (a depot imports each line
// as its own config) and optionally marks the first one current.
func (s *Service) ImportConfig(ctx context.Context, rawURL string, setCurrent bool) ([]importer.Result, error) {
	if s.store == nil {
		return nil, ErrNoStore
	}
	return importer.Import(ctx, s.store, rawURL, importer.Options{
		Kind:       importer.VOD,
		SetCurrent: setCurrent,
		Fetch:      s.fetch,
	})
}

// RefreshConfig re-fetches one config's address, reconciling its
// site snapshot in place. A fetch failure is recorded on the config
// row (last_error) by the importer and also returned.
func (s *Service) RefreshConfig(ctx context.Context, id int64) error {
	if s.store == nil {
		return ErrNoStore
	}
	configs, err := s.store.ListConfigs()
	if err != nil {
		return err
	}
	for _, cfg := range configs {
		if cfg.ID == id {
			_, err := importer.Import(ctx, s.store, cfg.URL, importer.Options{Kind: importer.VOD, Fetch: s.fetch})
			return err
		}
	}
	return store.ErrNotFound
}

// Sites returns one config's site snapshot in display order,
// including vanished (missing) sites so the page can show them
// disabled; fan-out already excludes them (importer.Entries).
func (s *Service) Sites(configID int64) ([]store.Site, error) {
	if s.store == nil {
		return nil, nil
	}
	return s.store.ListSites(configID, true)
}

// SetSiteEnabled toggles one site's participation in fan-out. The
// toggle survives config refreshes (store semantics).
func (s *Service) SetSiteEnabled(id int64, enabled bool) error {
	if s.store == nil {
		return ErrNoStore
	}
	return s.store.SetSiteEnabled(id, enabled)
}
