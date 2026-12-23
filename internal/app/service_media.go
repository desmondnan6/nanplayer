package app

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func (s *Service) MediaServers() ([]store.MediaServer, error) {
	if s.store == nil {
		return nil, ErrNoStore
	}
	rows, err := s.store.ListMediaServers()
	var servers []store.MediaServer
	for _, row := range rows {
		if row.Enabled && mediaserver.Product(row.Product).DisplayName() != "" {
			servers = append(servers, row)
		}
	}
	return servers, err
}

func mediaTokenKey(row store.MediaServer) string {
	return "media." + mediaserver.Product(row.Product).StorageServerID(row.ServerID) + "." + row.UserID + ".token"
}

// SaveMediaServer logs in and either adds the account or replaces its saved session.
func (s *Service) SaveMediaServer(ctx context.Context, base, username, password string, existing store.MediaServer) (store.MediaServer, error) {
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	rows, err := s.MediaServers()
	if err != nil {
		return store.MediaServer{}, err
	}
	if existing.ID != 0 {
		row, err := s.mediaServer(existing.ID)
		if err != nil {
			return store.MediaServer{}, err
		}
		if row.Product != existing.Product || row.ServerID != existing.ServerID || row.UserID != existing.UserID {
			return store.MediaServer{}, store.ErrNotFound
		}
		existing = row
		base, username = existing.BaseURL, existing.Username
	} else if normalized, err := mediaserver.NormalizeBaseURL(base); err == nil {
		for _, row := range rows {
			if row.BaseURL == normalized && strings.EqualFold(row.Username, strings.TrimSpace(username)) {
				existing.DeviceID = row.DeviceID
				break
			}
		}
	}
	session, err := mediaserver.Connect(ctx, base, username, password, existing.DeviceID)
	if err != nil {
		return store.MediaServer{}, err
	}
	return s.saveMediaSession(ctx, rows, session, existing)
}

// SavePlexServer validates a manually pasted X-Plex-Token and either
// adds the Plex server or replaces its saved token. The token lives
// in Secrets under the same media.*.token key as Emby/Jellyfin.
func (s *Service) SavePlexServer(ctx context.Context, base, token string, existing store.MediaServer) (store.MediaServer, error) {
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	rows, err := s.MediaServers()
	if err != nil {
		return store.MediaServer{}, err
	}
	if existing.ID != 0 {
		row, err := s.mediaServer(existing.ID)
		if err != nil {
			return store.MediaServer{}, err
		}
		if row.Product != string(mediaserver.ProductPlex) ||
			row.Product != existing.Product || row.ServerID != existing.ServerID || row.UserID != existing.UserID {
			return store.MediaServer{}, store.ErrNotFound
		}
		existing = row
		base = existing.BaseURL
	} else if normalized, err := mediaserver.NormalizeBaseURL(base); err == nil {
		for _, row := range rows {
			if row.Product == string(mediaserver.ProductPlex) && row.BaseURL == normalized {
				existing.DeviceID = row.DeviceID
				break
			}
		}
	}
	session, err := mediaserver.ConnectPlex(ctx, base, token, existing.DeviceID)
	if err != nil {
		return store.MediaServer{}, err
	}
	return s.saveMediaSession(ctx, rows, session, existing)
}

// saveMediaSession persists a logged-in session: metadata in the
// store, token in Secrets, de-duplicated by product+server+user.
// Callers hold mediaMu.
func (s *Service) saveMediaSession(ctx context.Context, rows []store.MediaServer, session mediaserver.Session, existing store.MediaServer) (store.MediaServer, error) {
	if existing.ID != 0 && (existing.Product != string(session.Product) || existing.ServerID != session.ServerID || existing.UserID != session.UserID) {
		return store.MediaServer{}, errors.New("服务器或账号与原记录不同，请单独添加")
	}
	for _, row := range rows {
		if row.Product == string(session.Product) && row.ServerID == session.ServerID && row.UserID == session.UserID {
			existing = row
			break
		}
	}
	if err := ctx.Err(); err != nil {
		return store.MediaServer{}, err
	}
	row := store.MediaServer{
		ID: existing.ID, BaseURL: session.BaseURL, Product: string(session.Product),
		ServerID: session.ServerID, ServerName: session.ServerName, Username: session.Username,
		UserID: session.UserID, DeviceID: session.DeviceID, Enabled: true, SortOrder: existing.SortOrder,
	}
	key := mediaTokenKey(row)
	secret := s.secretStore()
	oldToken, found, err := secret.Get(key)
	if err != nil {
		return store.MediaServer{}, errors.New("无法读取系统凭证")
	}
	if err := secret.Set(key, session.AccessToken); err != nil {
		return store.MediaServer{}, errors.New("无法保存系统凭证")
	}
	if row.ID == 0 {
		row.ID, err = s.store.AddMediaServer(row)
	} else {
		err = s.store.UpdateMediaServer(row)
	}
	if err != nil {
		if found {
			return store.MediaServer{}, errors.Join(err, secret.Set(key, oldToken))
		}
		return store.MediaServer{}, errors.Join(err, secret.Delete(key))
	}
	return row, nil
}

func (s *Service) MediaSession(id int64) (mediaserver.Session, error) {
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	row, err := s.mediaServer(id)
	if err != nil {
		return mediaserver.Session{}, err
	}
	return s.mediaSession(row)
}

func (s *Service) mediaServer(id int64) (store.MediaServer, error) {
	rows, err := s.MediaServers()
	if err != nil {
		return store.MediaServer{}, err
	}
	for _, row := range rows {
		if row.ID == id {
			return row, nil
		}
	}
	return store.MediaServer{}, store.ErrNotFound
}

func (s *Service) mediaSession(row store.MediaServer) (mediaserver.Session, error) {
	token, found, err := s.secretStore().Get(mediaTokenKey(row))
	if err != nil {
		return mediaserver.Session{}, errors.New("无法读取系统凭证")
	}
	if !found || strings.TrimSpace(token) == "" {
		return mediaserver.Session{}, mediaserver.ErrUnauthorized
	}
	return mediaserver.Session{
		BaseURL: row.BaseURL, Product: mediaserver.Product(row.Product), ServerName: row.ServerName, Username: row.Username,
		ServerID: row.ServerID, UserID: row.UserID, DeviceID: row.DeviceID, AccessToken: token,
	}, nil
}

func (s *Service) RemoveMediaServer(ctx context.Context, id int64) error {
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	row, err := s.mediaServer(id)
	if err != nil {
		return err
	}
	secret := s.secretStore()
	key := mediaTokenKey(row)
	session, err := s.mediaSession(row)
	if err != nil && !errors.Is(err, mediaserver.ErrUnauthorized) {
		return err
	}
	if err := secret.Delete(key); err != nil {
		return errors.New("无法删除系统凭证")
	}
	if err := s.store.DeleteMediaServer(id); err != nil {
		if session.AccessToken != "" {
			return errors.Join(err, secret.Set(key, session.AccessToken))
		}
		return err
	}
	if session.AccessToken != "" {
		logoutCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_ = mediaserver.Logout(logoutCtx, session)
	}
	return nil
}

// MediaSessionForHistory restores the exact server account recorded when an item played.
func (s *Service) MediaSessionForHistory(serverKey, userID string) (mediaserver.Session, error) {
	s.mediaMu.Lock()
	defer s.mediaMu.Unlock()
	rows, err := s.MediaServers()
	if err != nil {
		return mediaserver.Session{}, err
	}
	for _, row := range rows {
		if row.UserID == userID && mediaserver.Product(row.Product).StorageServerID(row.ServerID) == serverKey {
			return s.mediaSession(row)
		}
	}
	return mediaserver.Session{}, store.ErrNotFound
}
