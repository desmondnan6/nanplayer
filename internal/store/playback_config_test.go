package store

import (
	"encoding/base64"
	"path/filepath"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/secrets"
)

func TestPlaybackKeyDegradation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	open := func(keys secrets.Store) *Store {
		st, err := OpenWithSecrets(path, keys)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	keys := secrets.NewMemory()
	const name = "config.playback.key.v1"
	c := Config{URL: "https://example.com/cfg"}
	sites := []Site{{SiteKey: "cms", Kind: "json", Enabled: true, API: "https://example.com/api"}, {SiteKey: "jar", Kind: "csp", Enabled: true, API: "csp_A", Ext: "fixture-ext", Jar: "https://example.com/a.jar"}}
	st := open(keys)
	id, err := st.ImportConfig(c, sites[:1])
	if err != nil {
		t.Fatal(err)
	}
	if _, found, _ := keys.Get(name); found {
		t.Fatal("plain CMS created a key")
	}
	if err := st.ReplaceSites(id, sites); err != nil {
		t.Fatal(err)
	} // pre-snapshot rows
	old, err := st.ListSites(id, false)
	if err != nil || len(old) != 2 {
		t.Fatal(err)
	}
	if err := st.SetSiteEnabled(old[1].ID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ImportConfig(c, sites); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, wantJar string) {
		t.Helper()
		got, err := st.ListSites(id, false)
		if err != nil || len(got) != 2 || got[0].API != sites[0].API || got[1].Enabled || got[1].ID != old[1].ID || got[1].Jar != wantJar {
			t.Fatalf("lost CMS or changed toggle: %v", err)
		}
	}
	check(t, sites[1].Jar)
	var original string
	if found, err := st.GetSetting(playbackKey(id), &original); err != nil || !found {
		t.Fatal("missing snapshot")
	}
	st.Close()
	changed := append([]Site(nil), sites...)
	changed[0].API = "https://example.com/changed"
	changed[1].Jar = "https://example.com/b.jar"
	c.Name = "new name"
	for _, tc := range []struct {
		name        string
		value       string
		unavailable bool
	}{
		{"missing", "", false}, {"unavailable", "", true}, {"invalid", "invalid", false}, {"wrong AES key", base64.StdEncoding.EncodeToString(make([]byte, 32)), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := secrets.NewMemory()
			if tc.value != "" {
				bad.Set(name, tc.value)
			}
			if tc.unavailable {
				st = open(secrets.Unavailable{})
			} else {
				st = open(bad)
			}
			defer st.Close()
			check(t, "")
			if _, err := st.ImportConfig(c, changed); err == nil {
				t.Error("reported success despite unusable key")
			}
			if key, _, _ := bad.Get(name); key != tc.value {
				t.Error("old key overwritten")
			}
			var raw string
			if found, err := st.GetSetting(playbackKey(id), &raw); err != nil || !found || raw != original {
				t.Error("old ciphertext lost")
			}
			check(t, "")
		})
	}
	st = open(keys)
	defer st.Close()
	check(t, sites[1].Jar)
	if err := st.SetSetting(playbackKey(id), "broken"); err != nil {
		t.Fatal(err)
	}
	check(t, "")
	if _, err := st.ImportConfig(c, changed); err == nil {
		t.Fatal("overwrote unreadable snapshot")
	}
	if err := st.DeleteConfig(id); err != nil {
		t.Fatal(err)
	}
	if found, err := st.GetSetting(playbackKey(id), nil); err != nil || found {
		t.Fatal("deleted snapshot retained")
	}
}
