package fileserver

import (
	"context"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeWebDAV serves a tiny tree under /dav with Basic auth
// (user/pass are fixtures, not real credentials).
func fakeWebDAV(t *testing.T) *httptest.Server {
	t.Helper()
	video := []byte("0123456789abcdef")
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		user, pass, ok := r.BasicAuth()
		if !ok || user != "fixture-user" || pass != "fixture-pass" {
			w.Header().Set("WWW-Authenticate", `Basic realm="dav"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == "PROPFIND" && (r.URL.Path == "/dav/" || r.URL.Path == "/dav"):
			if r.Header.Get("Depth") != "1" {
				t.Errorf("Depth = %q, want 1", r.Header.Get("Depth"))
			}
			w.Header().Set("Content-Type", "application/xml; charset=utf-8")
			w.WriteHeader(http.StatusMultiStatus)
			io.WriteString(w, `<?xml version="1.0"?>
<d:multistatus xmlns:d="DAV:">
 <d:response><d:href>/dav/</d:href><d:propstat><d:prop>
  <d:displayname>dav</d:displayname>
  <d:resourcetype><d:collection/></d:resourcetype>
 </d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
 <d:response><d:href>/dav/%E7%94%B5%E5%BD%B1/</d:href><d:propstat><d:prop>
  <d:displayname>电影</d:displayname>
  <d:resourcetype><d:collection/></d:resourcetype>
 </d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
 <d:response><d:href>/dav/ep10.mkv</d:href><d:propstat><d:prop>
  <d:displayname>ep10.mkv</d:displayname><d:resourcetype/>
  <d:getcontentlength>16</d:getcontentlength>
  <d:getlastmodified>Wed, 01 Jan 2025 00:00:00 GMT</d:getlastmodified>
 </d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
 <d:response><d:href>/dav/ep2.mkv</d:href><d:propstat><d:prop>
  <d:displayname>ep2.mkv</d:displayname><d:resourcetype/>
  <d:getcontentlength>16</d:getcontentlength>
 </d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
 <d:response><d:href>/dav/ep2.jpg</d:href><d:propstat><d:prop>
  <d:displayname>ep2.jpg</d:displayname><d:resourcetype/>
  <d:getcontentlength>4</d:getcontentlength>
 </d:prop><d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response>
</d:multistatus>`)
		case r.Method == http.MethodGet && r.URL.Path == "/dav/ep2.mkv":
			http.ServeContent(w, r, "ep2.mkv", time.Time{}, strings.NewReader(string(video)))
		case r.Method == http.MethodGet && r.URL.Path == "/dav/ep2.jpg":
			io.WriteString(w, "jpeg")
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestWebDAVListAndRange(t *testing.T) {
	srv := fakeWebDAV(t)
	client, err := NewWebDAV(WebDAVConfig{
		BaseURL: srv.URL + "/dav", Username: "fixture-user", Password: "fixture-pass",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	entries, err := client.List(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("entries = %+v, want 4", entries)
	}
	// Directory first, then natural order ep2 before ep10.
	if !entries[0].IsDir || entries[0].Name != "电影" || entries[0].Path != "电影" {
		t.Errorf("first entry = %+v, want 电影 dir", entries[0])
	}
	if entries[1].Name != "ep2.jpg" && entries[1].Name != "ep2.mkv" {
		t.Errorf("second entry = %+v", entries[1])
	}
	var ep2 *Entry
	for i := range entries {
		if entries[i].Name == "ep2.mkv" {
			ep2 = &entries[i]
		}
		if entries[i].Name == "ep10.mkv" && entries[i].PosterPath != "" {
			t.Errorf("ep10 poster = %q, want empty", entries[i].PosterPath)
		}
	}
	if ep2 == nil || ep2.PosterPath != "ep2.jpg" || ep2.Size != 16 {
		t.Fatalf("ep2 = %+v, want poster ep2.jpg size 16", ep2)
	}
	// Range playback through ServeFile.
	req := httptest.NewRequest(http.MethodGet, "/s/x/ep2.mkv", nil)
	req.Header.Set("Range", "bytes=4-7")
	rec := httptest.NewRecorder()
	client.ServeFile(rec, req, "ep2.mkv")
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "4567" {
		t.Errorf("range = %d %q, want 206 4567", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("Content-Range"); got != "bytes 4-7/16" {
		t.Errorf("Content-Range = %q", got)
	}
	// Poster fetch.
	data, err := client.Fetch(context.Background(), "ep2.jpg", 1<<20)
	if err != nil || string(data) != "jpeg" {
		t.Errorf("fetch = %q, %v", data, err)
	}
}

func TestWebDAVWrongPassword(t *testing.T) {
	srv := fakeWebDAV(t)
	client, err := NewWebDAV(WebDAVConfig{
		BaseURL: srv.URL + "/dav", Username: "fixture-user", Password: "wrong",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.List(context.Background(), ""); !errors.Is(err, ErrUnauthorized) {
		t.Errorf("err = %v, want ErrUnauthorized", err)
	}
}

func TestWebDAVDigestAuth(t *testing.T) {
	const user, pass, realm, nonce = "fixture-user", "fixture-pass", "dav", "abc123"
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Digest ") {
			w.Header().Set("WWW-Authenticate",
				fmt.Sprintf(`Digest realm=%q, nonce=%q, qop="auth", algorithm=MD5`, realm, nonce))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		ha1 := md5hex(user + ":" + realm + ":" + pass)
		ha2 := md5hex(r.Method + ":" + r.URL.RequestURI())
		// Extract cnonce/nc/response from the header.
		get := func(key string) string {
			i := strings.Index(auth, key+"=")
			if i < 0 {
				return ""
			}
			rest := auth[i+len(key)+1:]
			rest = strings.TrimPrefix(rest, `"`)
			end := strings.IndexAny(rest, `",`)
			if end < 0 {
				return rest
			}
			return rest[:end]
		}
		want := md5hex(ha1 + ":" + nonce + ":" + get("nc") + ":" + get("cnonce") + ":auth:" + ha2)
		if get("response") != want {
			http.Error(w, "bad digest", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusMultiStatus)
		io.WriteString(w, `<?xml version="1.0"?><d:multistatus xmlns:d="DAV:">
<d:response><d:href>/</d:href><d:propstat><d:prop><d:displayname>root</d:displayname>
<d:resourcetype><d:collection/></d:resourcetype></d:prop>
<d:status>HTTP/1.1 200 OK</d:status></d:propstat></d:response></d:multistatus>`)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	client, err := NewWebDAV(WebDAVConfig{BaseURL: srv.URL, Username: user, Password: pass})
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	entries, err := client.List(context.Background(), "")
	if err != nil {
		t.Fatalf("digest list: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("entries = %+v, want empty root", entries)
	}
}

func md5hex(s string) string {
	sum := md5.Sum([]byte(s))
	return hex.EncodeToString(sum[:])
}

func TestSMBConfigValidation(t *testing.T) {
	if _, err := NewSMB(SMBConfig{Host: "example.com", Share: "media"}); err != nil {
		t.Errorf("valid SMB config rejected: %v", err)
	}
	if _, err := NewSMB(SMBConfig{Host: "smb://example.com/media"}); err != nil {
		t.Errorf("smb:// address rejected: %v", err)
	}
	if _, err := NewSMB(SMBConfig{Host: "example.com"}); err == nil {
		t.Error("missing share accepted")
	}
	if _, err := NewSMB(SMBConfig{Host: "example.com", Share: "media", Port: 70000}); err == nil {
		t.Error("bad port accepted")
	}
	if u, d := splitSMBUser(`EXAMPLE\fixture-user`); u != "fixture-user" || d != "EXAMPLE" {
		t.Errorf("splitSMBUser domain\\user = %q %q", u, d)
	}
	if u, d := splitSMBUser("fixture-user@example.com"); u != "fixture-user" || d != "example.com" {
		t.Errorf("splitSMBUser user@domain = %q %q", u, d)
	}
}

func TestSortEntriesFolderPoster(t *testing.T) {
	entries := sortEntries([]Entry{
		{Name: "b.mkv", Path: "b.mkv"},
		{Name: "poster.jpg", Path: "poster.jpg"},
		{Name: "a.mp4", Path: "a.mp4"},
		{Name: "sub", Path: "sub", IsDir: true},
	})
	if entries[0].Name != "sub" || entries[1].Name != "a.mp4" {
		t.Fatalf("order = %+v", entries)
	}
	for _, e := range entries {
		if e.IsVideo() && e.PosterPath != "poster.jpg" {
			t.Errorf("%s poster = %q, want poster.jpg", e.Name, e.PosterPath)
		}
	}
}
