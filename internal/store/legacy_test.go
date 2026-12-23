package store

import (
	"path/filepath"
	"testing"
)

// The NanPlayer rename moved PathUserData from .../Xiaomu to
// .../NanPlayer, orphaning the old database. MergeLegacyDB must
// restore the logged-in servers without clobbering anything added
// after the rename, and must not re-import on a second run.
func TestMergeLegacyDB(t *testing.T) {
	dir := t.TempDir()
	legacyPath := filepath.Join(dir, "legacy.db")
	legacy, err := Open(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	old := MediaServer{
		BaseURL: "https://example.com", Product: "emby", ServerID: "srv1",
		ServerName: "Old", Username: "chak", UserID: "u1", DeviceID: "dev-old",
		Enabled: true,
	}
	if _, err := legacy.AddMediaServer(old); err != nil {
		t.Fatal(err)
	}
	other := old
	other.ServerID, other.UserID, other.ServerName = "srv2", "u2", "Other"
	if _, err := legacy.AddMediaServer(other); err != nil {
		t.Fatal(err)
	}
	if err := legacy.SetSetting("playback.quality", "1080"); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	cur, err := Open(filepath.Join(dir, "current.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer cur.Close()
	// Re-added after the rename: same server, fresher device id.
	readded := old
	readded.DeviceID = "dev-new"
	if _, err := cur.AddMediaServer(readded); err != nil {
		t.Fatal(err)
	}
	if err := cur.SetSetting("playback.quality", "720"); err != nil {
		t.Fatal(err)
	}

	if err := cur.MergeLegacyDB(legacyPath); err != nil {
		t.Fatal(err)
	}
	servers, err := cur.ListMediaServers()
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 2 {
		t.Fatalf("servers = %d, want 2 (re-added + restored): %+v", len(servers), servers)
	}
	for _, srv := range servers {
		if srv.ServerID == "srv1" && srv.DeviceID != "dev-new" {
			t.Fatalf("re-added server clobbered by legacy copy: %+v", srv)
		}
	}
	var quality string
	if ok, err := cur.GetSetting("playback.quality", &quality); err != nil || !ok || quality != "720" {
		t.Fatalf("quality = %q ok=%v err=%v, want current value kept", quality, ok, err)
	}

	// Second run is a no-op even if the user deleted a restored
	// server in between.
	for _, srv := range servers {
		if srv.ServerID == "srv2" {
			if err := cur.DeleteMediaServer(srv.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := cur.MergeLegacyDB(legacyPath); err != nil {
		t.Fatal(err)
	}
	servers, err = cur.ListMediaServers()
	if err != nil {
		t.Fatal(err)
	}
	if len(servers) != 1 {
		t.Fatalf("servers after second merge = %d, want 1 (no resurrection)", len(servers))
	}
}
