package importer

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func TestPlaybackSnapshotReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.db")
	keys := secrets.NewMemory()
	open := func() *store.Store {
		st, err := store.OpenWithSecrets(path, keys)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := open()
	const base = "https://example.com/box/config.json"
	body := `{"spider":"./global.jar?token=fixture-global","flags":["vip","extra"],
 "parses":[{"name":"parser","type":"1","url":"../jx?url=","ext":{"header":{"Cookie":"fixture-header"}}}],
 "sites":[{"key":"a","type":3,"api":"csp_A","ext":{"token":"fixture-ext"}},
 {"key":"b","type":3,"api":"csp_B","jar":"../b.jar","searchable":"0"},
 {"key":"c","type":1,"api":"./cms","ext":"plain"}]}`
	opts := Options{SetCurrent: true, Fetch: func(_ context.Context, u string) (config.Response, error) {
		if u != base {
			t.Fatalf("unexpected download")
		}
		return config.Response{Status: 200, Body: []byte(body)}, nil
	}}
	results, err := Import(t.Context(), st, base, opts)
	if err != nil {
		t.Fatal(err)
	}
	id := results[0].ConfigID
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || bytes.Contains(data, []byte("fixture-")) {
		t.Fatal("unprotected playback data")
	}
	st = open()
	defer st.Close()
	_, entries, err := CurrentEntries(st)
	if err != nil || len(entries) != 3 {
		t.Fatalf("reopen: %v", err)
	}
	a, b := entries[0], entries[1]
	if a.Site.Jar != a.Config.Spider || a.Site.Jar != "https://example.com/box/global.jar?token=fixture-global" || b.Site.Jar != "https://example.com/b.jar" || b.Site.SearchEnabled() || !a.Site.SearchEnabled() {
		t.Fatal("incorrect inheritance or override")
	}
	if len(a.Config.Parsers) != 1 || a.Config.Parsers[0].URL != "https://example.com/jx?url=" || !bytes.Contains(a.Config.Parsers[0].Ext, []byte("fixture-header")) || len(a.Site.Flags) != 2 || a.Site.Flags[1] != "extra" || len(a.Config.Flags) != 2 {
		t.Fatal("lost playback context")
	}
	if !strings.Contains(a.Site.Ext, "fixture-ext") || strings.Contains(a.Key(), "fixture-ext") {
		t.Fatal("CSP ext exposure")
	}
	if raw, err := json.Marshal(a.Site); err != nil || bytes.Contains(raw, []byte("vip")) {
		t.Fatal("site flags serialized")
	}
	if entries[2].Key() != base+"\x00c\x00https://example.com/box/cms\x00plain" {
		t.Fatal("changed CMS identity")
	}
	sites, err := st.ListSites(id, false)
	if err != nil || len(sites) != 3 || sites[0].Jar != a.Site.Jar {
		t.Fatal("settings reference unavailable")
	}
	if err := st.SetSiteEnabled(sites[1].ID, false); err != nil {
		t.Fatal(err)
	}
	body = strings.Replace(body, "fixture-global", "fixture-refresh", 1)
	if _, err := Import(t.Context(), st, base, opts); err != nil {
		t.Fatal(err)
	}
	updated, err := Entries(st, id)
	if err != nil || len(updated) != 2 || updated[0].Key() != a.Key() || !strings.Contains(updated[0].Site.Jar, "fixture-refresh") {
		t.Fatal("refresh changed toggle, key or reference")
	}
	body = `{"sites":[{"key":"c","type":1,"api":"./cms","ext":"plain"}]}`
	if _, err := Import(t.Context(), st, base, opts); err != nil {
		t.Fatal(err)
	}
	updated, err = Entries(st, id)
	if err != nil || len(updated) != 1 || len(updated[0].Config.Parsers) != 0 || updated[0].Site.Jar != "" || len(updated[0].Site.Flags) != 0 {
		t.Fatal("stale playback context")
	}
}
