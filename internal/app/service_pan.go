package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
)

// SettingPanTempDirName is the settings key for the pan temporary
// folder name (pan.Credentials.TempDirName). It is a preference, not
// a credential, so it lives in settings (schema-v1 §4).
const SettingPanTempDirName = "pan.temp_dir_name"

// panAccountProviders mirrors the desktop settings page list
// (cmd/xiaomu/pan_ui.go panAccountProviders), same order.
var panAccountProviders = []pan.Provider{
	pan.ProviderQuark,
	pan.ProviderAli,
	pan.ProviderUC,
	pan.ProviderBaidu,
}

// panSecretKey maps a provider to its Secrets key (schema-v1 §4
// conventions: "pan.<provider>.cookie", Ali keeps a refresh token).
func panSecretKey(p pan.Provider) (string, bool) {
	switch p {
	case pan.ProviderQuark:
		return "pan.quark.cookie", true
	case pan.ProviderUC:
		return "pan.uc.cookie", true
	case pan.ProviderAli:
		return "pan.ali.refresh_token", true
	case pan.ProviderBaidu:
		return "pan.baidu.cookie", true
	default:
		return "", false
	}
}

// PanProviderState is one row of the settings page's cloud-drive
// login section: the provider, its official login page, and whether
// a credential is stored. The credential itself never leaves
// Secrets; LoggedIn only reports presence (the desktop shows
// 未登录/已登录 the same way, pan.Credentials.Masked).
type PanProviderState struct {
	Provider pan.Provider
	Label    string
	LoginURL string
	LoggedIn bool
}

// PanProviders returns the four login-capable providers with their
// login state. Presence only — no network validation; PanCheckAuth
// is the online check.
func (s *Service) PanProviders() []PanProviderState {
	s.panMu.Lock()
	creds := s.panCreds
	s.panMu.Unlock()
	states := make([]PanProviderState, 0, len(panAccountProviders))
	for _, p := range panAccountProviders {
		states = append(states, PanProviderState{
			Provider: p,
			Label:    p.Label(),
			LoginURL: p.LoginURL(),
			LoggedIn: creds.Has(p),
		})
	}
	return states
}

// PanLoginURL returns the provider's official web login page, the
// page the login UI opens (pan.Provider.LoginURL, ported verbatim).
func (s *Service) PanLoginURL(p pan.Provider) string { return p.LoginURL() }

// PanSaveCredential stores one provider credential captured from its
// official login page (a cookie for Quark/UC/Baidu, the refresh
// token for Ali). The value goes to Secrets only — never the
// database, never the logs (docs/logging.md §5.1) — and the pan
// package's process-wide credentials are refreshed so playback
// picks it up immediately, the desktop's persistPanCredentials
// shape with Secrets in place of the JSON file.
func (s *Service) PanSaveCredential(ctx context.Context, p pan.Provider, value string) error {
	key, ok := panSecretKey(p)
	if !ok {
		return fmt.Errorf("暂不支持登录%s", p.Label())
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return fmt.Errorf("%s登录凭证为空，未保存", p.Label())
	}
	if err := s.secretStore().Set(key, value); err != nil {
		return err
	}
	s.panMu.Lock()
	setPanCredential(&s.panCreds, p, value)
	pan.SetDefaultCredentials(s.panCreds)
	s.panMu.Unlock()
	logging.Info(ctx, "pan credential saved", slog.String("provider", string(p)))
	return nil
}

// PanLogout removes one provider's stored credential （退出登录）.
func (s *Service) PanLogout(ctx context.Context, p pan.Provider) error {
	key, ok := panSecretKey(p)
	if !ok {
		return fmt.Errorf("暂不支持登录%s", p.Label())
	}
	if err := s.secretStore().Delete(key); err != nil {
		return err
	}
	s.panMu.Lock()
	s.panCreds.Clear(p)
	pan.SetDefaultCredentials(s.panCreds)
	s.panMu.Unlock()
	logging.Info(ctx, "pan credential removed", slog.String("provider", string(p)))
	return nil
}

// Settings writes run asynchronously. Publish the latest persisted preference
// together with the current account, even if another write finished first.
func (s *Service) refreshPanQuality() error {
	s.panMu.Lock()
	defer s.panMu.Unlock()
	var quality string
	if _, err := s.store.GetSetting(SettingPlaybackQuality, &quality); err != nil {
		return err
	}
	s.panCreds.PreferredQuality = quality
	pan.SetDefaultCredentials(s.panCreds)
	return nil
}

// PanCheckAuth validates the stored credential against the
// provider (the desktop's online check, pan.CheckAuth). It needs
// network; PanProviders is the offline presence check.
func (s *Service) PanCheckAuth(ctx context.Context, p pan.Provider) (pan.AuthStatus, error) {
	return pan.CheckAuth(ctx, p)
}

// secretStore returns the wired Secrets store, or Unavailable when
// the service was built without one.
func (s *Service) secretStore() secrets.Store {
	if s.secrets != nil {
		return s.secrets
	}
	return secrets.Unavailable{}
}

// restorePanCredentials loads stored pan credentials from Secrets
// into the pan package's process-wide credentials at startup (the
// desktop's restorePanCredentials, with Secrets replacing the JSON
// file). Preferences (temp dir name, preferred quality) come from
// settings — they are not credentials (schema-v1 §4). A Secrets
// read failure degrades to "not logged in" for that provider; the
// error is logged without any value.
func (s *Service) restorePanCredentials(ctx context.Context) {
	creds := pan.Credentials{}
	store := s.secretStore()
	for _, p := range panAccountProviders {
		key, _ := panSecretKey(p)
		value, found, err := store.Get(key)
		if err != nil {
			if !errors.Is(err, secrets.ErrUnavailable) {
				logging.Warn(ctx, "pan credential load failed",
					slog.String("provider", string(p)), logging.Err(err))
			}
			continue
		}
		if found {
			setPanCredential(&creds, p, value)
		}
	}
	if s.store != nil {
		var tempDir string
		if ok, err := s.store.GetSetting(SettingPanTempDirName, &tempDir); err == nil && ok {
			creds.TempDirName = tempDir
		}
		var quality string
		if ok, err := s.store.GetSetting(qualitySettingKey, &quality); err == nil && ok {
			creds.PreferredQuality = quality
		}
	}
	s.panMu.Lock()
	s.panCreds = creds
	pan.SetDefaultCredentials(creds)
	s.panMu.Unlock()
}

// setPanCredential writes one provider's credential into the
// snapshot. Ali's access token and drive id are runtime-derived by
// the ali client from the refresh token, so only the refresh token
// is persisted (desktop Credentials.AliToken).
func setPanCredential(c *pan.Credentials, p pan.Provider, value string) {
	switch p {
	case pan.ProviderQuark:
		c.QuarkCookie = value
	case pan.ProviderUC:
		c.UCCookie = value
	case pan.ProviderAli:
		c.AliToken = value
	case pan.ProviderBaidu:
		c.BaiduCookie = value
	}
}
