package app

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/pan"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
)

func resetPanCredentials(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { pan.SetDefaultCredentials(pan.Credentials{}) })
}

func providerState(t *testing.T, s *Service, p pan.Provider) PanProviderState {
	t.Helper()
	for _, state := range s.PanProviders() {
		if state.Provider == p {
			return state
		}
	}
	t.Fatalf("provider %s missing from PanProviders", p)
	return PanProviderState{}
}

func TestPanProvidersStateTransitions(t *testing.T) {
	resetPanCredentials(t)
	a, s := newTestService(t)
	ctx := context.Background()

	if got := len(s.PanProviders()); got != 4 {
		t.Fatalf("PanProviders = %d providers, want 4", got)
	}
	for _, state := range s.PanProviders() {
		if state.LoggedIn {
			t.Fatalf("%s starts logged in", state.Provider)
		}
		if state.LoginURL == "" || state.Label == "" {
			t.Fatalf("%s missing label/login URL: %+v", state.Provider, state)
		}
	}

	if err := s.PanSaveCredential(ctx, pan.ProviderQuark, "  fake-quark-cookie  "); err != nil {
		t.Fatal(err)
	}
	if !providerState(t, s, pan.ProviderQuark).LoggedIn {
		t.Fatal("quark not logged in after save")
	}
	// Playback reads credentials through the pan package's
	// process-wide snapshot; saving must refresh it.
	if !pan.DefaultCredentials().Has(pan.ProviderQuark) {
		t.Fatal("pan.DefaultCredentials not refreshed after save")
	}
	if value, found, err := a.Secrets.Get("pan.quark.cookie"); err != nil || !found || value != "fake-quark-cookie" {
		t.Fatalf("stored secret = %q, %v, %v", value, found, err)
	}

	if err := s.PanLogout(ctx, pan.ProviderQuark); err != nil {
		t.Fatal(err)
	}
	if providerState(t, s, pan.ProviderQuark).LoggedIn {
		t.Fatal("quark still logged in after logout")
	}
	if pan.DefaultCredentials().Has(pan.ProviderQuark) {
		t.Fatal("pan.DefaultCredentials still holds quark after logout")
	}
	if _, found, _ := a.Secrets.Get("pan.quark.cookie"); found {
		t.Fatal("secret still present after logout")
	}
}

func TestPanQualityChangesWithoutRestart(t *testing.T) {
	resetPanCredentials(t)
	_, s := newTestService(t)
	if err := s.SetSetting(SettingPlaybackQuality, "original"); err != nil {
		t.Fatal(err)
	}
	if pan.DefaultCredentials().EffectiveQuality() != "original" {
		t.Fatal("next episode would still use the startup quality")
	}
	if err := s.PanSaveCredential(t.Context(), pan.ProviderQuark, "session=example"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteSetting(SettingPlaybackQuality); err != nil {
		t.Fatal(err)
	}
	if c := pan.DefaultCredentials(); c.EffectiveQuality() != "auto" || !c.Has(pan.ProviderQuark) {
		t.Fatal("clearing quality should restore auto and preserve login")
	}
}

func TestPanSaveCredentialValidation(t *testing.T) {
	resetPanCredentials(t)
	_, s := newTestService(t)
	ctx := context.Background()
	if err := s.PanSaveCredential(ctx, pan.Provider115, "fake"); err == nil {
		t.Fatal("unsupported provider accepted")
	}
	if err := s.PanSaveCredential(ctx, pan.ProviderQuark, "   "); err == nil {
		t.Fatal("empty credential accepted")
	}
	if err := s.PanLogout(ctx, pan.Provider115); err == nil {
		t.Fatal("logout of unsupported provider accepted")
	}
}

func TestPanLoginURL(t *testing.T) {
	_, s := newTestService(t)
	for _, p := range panAccountProviders {
		if got := s.PanLoginURL(p); got != p.LoginURL() || got == "" {
			t.Fatalf("PanLoginURL(%s) = %q", p, got)
		}
	}
}

// The credential value must never reach the log file
// (docs/logging.md §5.1): save one, flush, and scan every log file.
func TestPanCredentialNotLogged(t *testing.T) {
	resetPanCredentials(t)
	dir := t.TempDir()
	a, err := Bootstrap(dir)
	if err != nil {
		t.Fatal(err)
	}
	const fakeValue = "FAKE-CREDENTIAL-VALUE-9f3a"
	if err := a.Service.PanSaveCredential(context.Background(), pan.ProviderBaidu, fakeValue); err != nil {
		t.Fatal(err)
	}
	if err := a.Service.PanLogout(context.Background(), pan.ProviderBaidu); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	logDir := filepath.Join(dir, logsDirName)
	found := false
	err = filepath.WalkDir(logDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		found = true
		if strings.Contains(string(data), fakeValue) {
			t.Errorf("credential value found in log file %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("no log file written; test would not catch a leak")
	}
}

func TestPanRestoreFromSecrets(t *testing.T) {
	resetPanCredentials(t)
	a, s := newTestService(t)
	mem := secrets.NewMemory()
	if err := mem.Set("pan.ali.refresh_token", "fake-refresh-token"); err != nil {
		t.Fatal(err)
	}
	if err := mem.Set("pan.uc.cookie", "fake-uc-cookie"); err != nil {
		t.Fatal(err)
	}
	s.secrets = mem
	if err := a.Store.SetSetting(SettingPanTempDirName, "示例临时目录"); err != nil {
		t.Fatal(err)
	}
	s.restorePanCredentials(context.Background())

	creds := pan.DefaultCredentials()
	if !creds.Has(pan.ProviderAli) || creds.AliToken != "fake-refresh-token" {
		t.Fatalf("ali credential not restored: %+v", creds)
	}
	if !creds.Has(pan.ProviderUC) {
		t.Fatal("uc credential not restored")
	}
	if creds.Has(pan.ProviderQuark) || creds.Has(pan.ProviderBaidu) {
		t.Fatal("unset providers restored as logged in")
	}
	if creds.TempDirName != "示例临时目录" {
		t.Fatalf("TempDirName = %q", creds.TempDirName)
	}
	if !providerState(t, s, pan.ProviderAli).LoggedIn {
		t.Fatal("PanProviders does not reflect restored login")
	}
}

// Without any Secrets store wired, saving fails with
// ErrUnavailable instead of silently dropping the credential.
func TestPanSaveWithoutSecrets(t *testing.T) {
	resetPanCredentials(t)
	s := &Service{}
	err := s.PanSaveCredential(context.Background(), pan.ProviderQuark, "fake")
	if err == nil {
		t.Fatal("save without secrets store accepted")
	}
	if got := s.PanProviders(); len(got) != 4 {
		t.Fatalf("PanProviders without secrets = %d", len(got))
	}
}
