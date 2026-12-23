package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/secrets"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func TestFileServerSaveBrowseRemove(t *testing.T) {
	a, svc := newTestService(t)
	a.Secrets = secrets.NewMemory()
	svc.secrets = a.Secrets
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "fixture-user" || pass != "fixture-pass" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusMultiStatus)
		io.WriteString(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
<d:response><d:href>/</d:href><d:propstat><d:prop><d:displayname>root</d:displayname>
<d:resourcetype><d:collection/></d:resourcetype></d:prop>
<d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
<d:response><d:href>/movie.mkv</d:href><d:propstat><d:prop>
<d:displayname>movie.mkv</d:displayname><d:resourcetype/>
<d:getcontentlength>10</d:getcontentlength></d:prop>
<d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`)
	}))
	defer server.Close()

	ctx := context.Background()
	// A wrong password must not leave a saved entry behind.
	if _, err := svc.SaveFileServer(ctx, store.FileServer{
		Kind: "webdav", Address: server.URL, Username: "fixture-user",
	}, "wrong"); err == nil {
		t.Fatal("wrong password saved")
	}
	if rows, _ := svc.FileServers(); len(rows) != 0 {
		t.Fatalf("rows after failed save = %+v", rows)
	}
	saved, err := svc.SaveFileServer(ctx, store.FileServer{
		Kind: "webdav", Address: server.URL, Username: "fixture-user",
	}, "fixture-pass")
	if err != nil {
		t.Fatal(err)
	}
	if saved.ID == 0 || saved.Name == "" {
		t.Fatalf("saved = %+v", saved)
	}
	// Password is in Secrets, not in the row.
	if v, found, _ := a.Secrets.Get(filePasswordKey(saved)); !found || v != "fixture-pass" {
		t.Errorf("secret = %q found=%v", v, found)
	}
	_, client, err := svc.FileClient(saved.ID)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := client.List(ctx, "")
	client.Close()
	if err != nil || len(entries) != 1 || entries[0].Name != "movie.mkv" {
		t.Fatalf("entries = %+v, %v", entries, err)
	}
	if err := svc.RemoveFileServer(saved.ID); err != nil {
		t.Fatal(err)
	}
	if rows, _ := svc.FileServers(); len(rows) != 0 {
		t.Fatalf("rows after remove = %+v", rows)
	}
	if _, found, _ := a.Secrets.Get(filePasswordKey(saved)); found {
		t.Error("password secret survived removal")
	}
}
