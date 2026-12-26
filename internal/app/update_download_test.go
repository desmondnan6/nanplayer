package app

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"
)

func TestDirectAPK(t *testing.T) {
	ok := "https://github.com/desmondnan6/nanplayer/releases/download/v0.0.5/nanplayer-v0.0.5.apk"
	if !DirectAPK(ok) {
		t.Fatalf("DirectAPK(%q) = false", ok)
	}
	for _, raw := range []string{
		"http://github.com/a/b.apk",
		"https://example.com/xiaomu.apk",
		"https://github.com/arixbit/xiaomu-mobile/releases/tag/v0.0.5",
		"https://user:token@github.com/a/b.apk",
		"https://objects.githubusercontent.com/not-an-apk",
	} {
		if DirectAPK(raw) {
			t.Fatalf("DirectAPK(%q) = true, want false", raw)
		}
	}
	asset := "https://release-assets.githubusercontent.com/github-production-release-asset/xiaomu-0.0.5.apk"
	if DirectAPK(asset) {
		t.Fatalf("unexpected CDN entry %q", asset)
	}
}

func TestDownloadUpdateFollowsGitHubRedirect(t *testing.T) {
	const body = "PK\x03\x04fake-apk"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.Header.Get("User-Agent"), Version) {
			t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
		}
		switch r.URL.Path {
		case "/release/SHA256SUMS":
			if r.URL.RawQuery != "" {
				t.Error("APK query copied to checksum request")
			}
			_, _ = fmt.Fprintf(w, "%x  xiaomu.apk\n", sha256.Sum256([]byte(body)))
			return
		case "/release/xiaomu.apk":
			http.Redirect(w, r, "/blob/object", http.StatusFound)
			return
		}
		w.Header().Set("Content-Length", "12")
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	dest := filepath.Join(t.TempDir(), "updates", "xiaomu.apk")
	var last, total int64
	err := downloadUpdate(context.Background(), srv.URL+"/release/xiaomu.apk?token=secret-token", dest, func(written, size int64) {
		last, total = written, size
	}, srv.Client(), allowLocal, int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != body {
		t.Fatalf("file = %q, err %v", got, err)
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Fatal("partial file left behind")
	}
	if last != int64(len(body)) || total != int64(len(body)) {
		t.Fatalf("progress = %d/%d", last, total)
	}
}

func TestDownloadUpdateRejectsBadPayloads(t *testing.T) {
	var hits int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		switch r.URL.Path {
		case "/SHA256SUMS":
			for _, name := range []string{"evil-redirect.apk", "page.apk", "big.apk", "missing.apk"} {
				_, _ = fmt.Fprintf(w, "%064x  %s\n", 0, name)
			}
		case "/evil-redirect.apk":
			http.Redirect(w, r, "https://example.com/xiaomu.apk", http.StatusFound)
		case "/page.apk":
			_, _ = w.Write([]byte("<html>not an apk</html>"))
		case "/big.apk":
			_, _ = w.Write([]byte("PK\x03\x04" + strings.Repeat("x", 64)))
		case "/missing.apk":
			w.WriteHeader(http.StatusNotFound)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()

	t.Run("redirect leaves github", func(t *testing.T) {
		err := downloadUpdate(context.Background(), srv.URL+"/evil-redirect.apk?token=secret-token", filepath.Join(dir, "a.apk"), nil, srv.Client(), allowLocal, maxUpdateBytes)
		if err == nil || strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "example.com") {
			t.Fatalf("err = %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "a.apk")); !os.IsNotExist(statErr) {
			t.Fatal("refused download still wrote a file")
		}
	})
	t.Run("html is not an apk", func(t *testing.T) {
		err := downloadUpdate(context.Background(), srv.URL+"/page.apk", filepath.Join(dir, "b.apk"), nil, srv.Client(), allowLocal, maxUpdateBytes)
		if err == nil || !strings.Contains(err.Error(), "not an apk") {
			t.Fatalf("err = %v", err)
		}
	})
	t.Run("too large", func(t *testing.T) {
		err := downloadUpdate(context.Background(), srv.URL+"/big.apk", filepath.Join(dir, "c.apk"), nil, srv.Client(), allowLocal, 8)
		if err == nil || !strings.Contains(err.Error(), "too large") {
			t.Fatalf("err = %v", err)
		}
		if _, statErr := os.Stat(filepath.Join(dir, "c.apk.part")); !os.IsNotExist(statErr) {
			t.Fatal("oversized partial file left behind")
		}
	})
	t.Run("http status", func(t *testing.T) {
		err := downloadUpdate(context.Background(), srv.URL+"/missing.apk?token=secret-token", filepath.Join(dir, "f.apk"), nil, srv.Client(), allowLocal, maxUpdateBytes)
		if err == nil || strings.Contains(err.Error(), "secret-token") || !strings.Contains(err.Error(), "HTTP 404") {
			t.Fatalf("err = %v", err)
		}
	})
	before := hits
	if err := DownloadUpdate(context.Background(), "http://github.com/a/b.apk", filepath.Join(dir, "d.apk"), nil); err == nil {
		t.Fatal("http url was accepted")
	}
	if err := DownloadUpdate(context.Background(), "https://example.com/a.apk", filepath.Join(dir, "e.apk"), nil); err == nil {
		t.Fatal("foreign host was accepted")
	}
	if hits != before {
		t.Fatal("refused urls still hit the server")
	}
}

func TestDownloadUpdateRequiresMatchingChecksum(t *testing.T) {
	const apk = "PK\x03\x04demo"
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(apk)))
	entry := hash + "  xiaomu.apk\n"
	cases := []struct {
		name, sums string
		status     int
	}{
		{"manifest unavailable", "", http.StatusNotFound},
		{"manifest redirect to another host", "", http.StatusFound},
		{"different APK bytes", fmt.Sprintf("%064x  xiaomu.apk\n", 0), http.StatusOK},
		{"substring filename", hash + "  other-xiaomu.apk\n", http.StatusOK},
		{"unrelated directory", hash + "  old/xiaomu.apk\n", http.StatusOK},
		{"duplicate filename", entry + entry, http.StatusOK},
		{"invalid hex digest", strings.Repeat("g", 64) + "  xiaomu.apk\n", http.StatusOK},
		{"illegal digest is not skipped", strings.Repeat("g", 64) + "  xiaomu.apk\n" + entry, http.StatusOK},
		{"comments only", "# note\r\n\nnot a sum\n", http.StatusOK},
		{"comment then duplicate", "# note\n" + entry + entry, http.StatusOK},
		{"oversized manifest", entry + strings.Repeat("\n", 64<<10), http.StatusOK},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/SHA256SUMS":
					if tc.status == http.StatusFound {
						http.Redirect(w, r, "https://example.com/SHA256SUMS", tc.status)
						return
					}
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, tc.sums)
				case "/xiaomu.apk":
					_, _ = fmt.Fprint(w, apk)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			dir := t.TempDir()
			dest := filepath.Join(dir, "update.apk")
			err := downloadUpdate(context.Background(), srv.URL+"/xiaomu.apk", dest, nil, srv.Client(), allowLocal, maxUpdateBytes)
			wantErr := ErrUpdateChecksum
			if tc.status != http.StatusOK {
				wantErr = ErrUpdateNotReady
			}
			if !errors.Is(err, wantErr) {
				t.Fatalf("got %v, want %v", err, wantErr)
			}
			files, err := os.ReadDir(dir)
			if err != nil || len(files) != 0 {
				t.Fatalf("rejected download left %v, err %v", files, err)
			}
		})
	}
}

func TestDownloadUpdateIgnoresUnrelatedChecksumLines(t *testing.T) {
	const apk = "PK\x03\x04demo"
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(apk)))
	sums := strings.Join([]string{
		"# release checksums",
		"this line is not a checksum",
		strings.Repeat("z", 40) + "  other.apk",
		hash + "  unrelated.apk",
		hash + " *xiaomu.apk",
		"",
	}, "\n")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS":
			_, _ = fmt.Fprint(w, sums)
		case "/xiaomu.apk":
			_, _ = fmt.Fprint(w, apk)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dest := filepath.Join(t.TempDir(), "update.apk")
	if err := downloadUpdate(context.Background(), srv.URL+"/xiaomu.apk", dest, nil, srv.Client(), allowLocal, maxUpdateBytes); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != apk {
		t.Fatalf("file = %q, err %v", got, err)
	}
}

func TestDownloadUpdateDoesNotCapTransfer(t *testing.T) {
	const apk = "PK\x03\x04demo"
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(apk)))
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/SHA256SUMS" {
			_, _ = fmt.Fprintf(w, "%s  xiaomu.apk\n", hash)
			return
		}
		if _, err := w.Write([]byte(apk[:4])); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
		_, _ = w.Write([]byte(apk[4:]))
	}))
	defer srv.Close()
	base := srv.Client()
	inner := base.Transport
	base.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if _, ok := req.Context().Deadline(); ok && req.URL.Path != "/SHA256SUMS" {
			t.Errorf("transfer request has a deadline: %s", req.URL.EscapedPath())
		}
		return inner.RoundTrip(req)
	})
	dest := filepath.Join(t.TempDir(), "update.apk")
	if err := downloadUpdate(context.Background(), srv.URL+"/xiaomu.apk", dest, nil, base, allowLocal, maxUpdateBytes); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != apk {
		t.Fatalf("file = %q, err %v", got, err)
	}
}

func TestDownloadUpdateCancelStopsTransfer(t *testing.T) {
	const apk = "PK\x03\x04demo"
	started := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%x  xiaomu.apk\n", sha256.Sum256([]byte(apk)))
		case "/xiaomu.apk":
			close(started)
			<-r.Context().Done()
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	errc := make(chan error, 1)
	go func() {
		errc <- downloadUpdate(ctx, srv.URL+"/xiaomu.apk", filepath.Join(dir, "update.apk"), nil, srv.Client(), allowLocal, maxUpdateBytes)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("download did not start")
	}
	cancel()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("cancelled download succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not stop the download")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 0 {
		t.Fatalf("cancelled download left %v, err %v", files, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestDownloadErrorHidesURL(t *testing.T) {
	err := downloadError(&url.Error{Op: "Get", URL: "https://github.com/a.apk?token=secret-token", Err: errors.New("connection refused")})
	if strings.Contains(err.Error(), "secret-token") || strings.Contains(err.Error(), "https://") {
		t.Fatalf("error leaked the url: %v", err)
	}
	if !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("error = %v", err)
	}
}

func TestVersionMatchesManifest(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "mygo.json"))
	if err != nil {
		t.Fatal(err)
	}
	const key = `"version": "`
	i := strings.Index(string(data), key)
	if i < 0 {
		t.Fatal("mygo.json has no version")
	}
	rest := string(data)[i+len(key):]
	got := rest[:strings.Index(rest, `"`)]
	if got != Version {
		t.Fatalf("mygo.json version %s, app.Version %s; release builds show the wrong current version when these differ", got, Version)
	}
}

func TestDownloadUpdateResumesSameRelease(t *testing.T) {
	const stop = 100
	apk := "PK\x03\x04" + strings.Repeat("0123456789", 20)
	var mu sync.Mutex
	var stableHits int
	var blobRange []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/release/SHA256SUMS":
			if r.URL.RawQuery != "" {
				t.Errorf("checksum request kept query %q", r.URL.RawQuery)
			}
			_, _ = fmt.Fprintf(w, "%x  xiaomu.apk\n", sha256.Sum256([]byte(apk)))
		case "/release/xiaomu.apk":
			mu.Lock()
			stableHits++
			n := stableHits
			mu.Unlock()
			http.Redirect(w, r, "/blob/object?sig="+strconv.Itoa(n), http.StatusFound)
		case "/blob/object":
			mu.Lock()
			blobRange = append(blobRange, r.Header.Get("Range"))
			mu.Unlock()
			writeAPKRange(w, r, apk)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := srv.Client()
	client.Transport = abortFirstBody(client.Transport, stop, "/blob/object")
	dir := t.TempDir()
	dest := filepath.Join(dir, "update.apk")
	first := srv.URL + "/release/xiaomu.apk?token=first-token"
	err := downloadUpdate(context.Background(), first, dest, nil, client, allowLocal, maxUpdateBytes)
	if err == nil || strings.Contains(err.Error(), "first-token") || strings.Contains(err.Error(), "/blob/") {
		t.Fatalf("interrupted download err = %v", err)
	}
	part, err := os.ReadFile(dest + ".part")
	if err != nil || string(part) != apk[:stop] {
		t.Fatalf("partial = %q, err %v", part, err)
	}
	id, err := os.ReadFile(dest + ".part.id")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(id), "token") || strings.Contains(string(id), "/blob/") || strings.Contains(string(id), "sig=") {
		t.Fatalf("stored resume identity %q", id)
	}
	wantID := fmt.Sprintf("%s %x", mustURL(t, first).Path, sha256.Sum256([]byte(apk)))
	if string(id) != wantID {
		t.Fatalf("identity = %q, want %q", id, wantID)
	}

	var last, total int64
	second := srv.URL + "/release/xiaomu.apk?token=second-token"
	if err := downloadUpdate(context.Background(), second, dest, func(written, size int64) {
		last, total = written, size
	}, client, allowLocal, maxUpdateBytes); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != apk {
		t.Fatalf("file = %q, err %v", got, err)
	}
	if last != int64(len(apk)) || total != int64(len(apk)) {
		t.Fatalf("progress = %d/%d", last, total)
	}
	mu.Lock()
	defer mu.Unlock()
	if stableHits != 2 {
		t.Fatalf("stable release URL hits = %d, want 2", stableHits)
	}
	if len(blobRange) != 2 || blobRange[0] != "" || blobRange[1] != fmt.Sprintf("bytes=%d-", stop) {
		t.Fatalf("blob ranges = %q", blobRange)
	}
	if _, err := os.Stat(dest + ".part"); !os.IsNotExist(err) {
		t.Fatal("partial file left behind")
	}
	if _, err := os.Stat(dest + ".part.id"); !os.IsNotExist(err) {
		t.Fatal("resume identity left behind")
	}
}

func TestDownloadUpdateRestartsWhenRangeIgnored(t *testing.T) {
	const stop = 100
	apk := "PK\x03\x04" + strings.Repeat("0123456789", 20)
	var mu sync.Mutex
	var ranges []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%x  xiaomu.apk\n", sha256.Sum256([]byte(apk)))
		case "/xiaomu.apk":
			mu.Lock()
			ranges = append(ranges, r.Header.Get("Range"))
			mu.Unlock()
			w.Header().Set("Content-Length", strconv.Itoa(len(apk)))
			_, _ = w.Write([]byte(apk))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := srv.Client()
	client.Transport = abortFirstBody(client.Transport, stop, "/xiaomu.apk")
	dest := filepath.Join(t.TempDir(), "update.apk")
	raw := srv.URL + "/xiaomu.apk"
	if err := downloadUpdate(context.Background(), raw, dest, nil, client, allowLocal, maxUpdateBytes); err == nil {
		t.Fatal("interrupted download succeeded")
	}
	if err := downloadUpdate(context.Background(), raw, dest, nil, client, allowLocal, maxUpdateBytes); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != apk {
		t.Fatalf("file = %q, err %v", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ranges) != 2 || ranges[0] != "" || ranges[1] == "" {
		t.Fatalf("ranges = %q, want a resumed request that the server answers with 200", ranges)
	}
}

func TestDownloadUpdateDoesNotAppendAcrossVersions(t *testing.T) {
	const stop = 100
	v1 := "PK\x03\x04" + strings.Repeat("A", 200)
	v2 := "PK\x03\x04" + strings.Repeat("B", 120)
	var mu sync.Mutex
	var v2Range string
	var sawV2 bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/releases/download/v1/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%x  xiaomu.apk\n", sha256.Sum256([]byte(v1)))
		case "/releases/download/v1/xiaomu.apk":
			_, _ = w.Write([]byte(v1))
		case "/releases/download/v2/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%x  xiaomu.apk\n", sha256.Sum256([]byte(v2)))
		case "/releases/download/v2/xiaomu.apk":
			mu.Lock()
			sawV2 = true
			v2Range = r.Header.Get("Range")
			mu.Unlock()
			_, _ = w.Write([]byte(v2))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := srv.Client()
	client.Transport = abortFirstBody(client.Transport, stop, "/releases/download/v1/xiaomu.apk")
	dest := filepath.Join(t.TempDir(), "update.apk")
	if err := downloadUpdate(context.Background(), srv.URL+"/releases/download/v1/xiaomu.apk", dest, nil, client, allowLocal, maxUpdateBytes); err == nil {
		t.Fatal("interrupted download succeeded")
	}
	if err := downloadUpdate(context.Background(), srv.URL+"/releases/download/v2/xiaomu.apk", dest, nil, client, allowLocal, maxUpdateBytes); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != v2 {
		t.Fatalf("file = %q, err %v", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !sawV2 || v2Range != "" {
		t.Fatalf("v2 range = %q, saw = %v", v2Range, sawV2)
	}
}

func TestDownloadUpdateChecksumFailureDropsPartial(t *testing.T) {
	const stop = 100
	apk := "PK\x03\x04" + strings.Repeat("0123456789", 20)
	var mu sync.Mutex
	var ranges []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%064x  xiaomu.apk\n", 0)
		case "/xiaomu.apk":
			mu.Lock()
			ranges = append(ranges, r.Header.Get("Range"))
			mu.Unlock()
			writeAPKRange(w, r, apk)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	client := srv.Client()
	client.Transport = abortFirstBody(client.Transport, stop, "/xiaomu.apk")
	dir := t.TempDir()
	dest := filepath.Join(dir, "update.apk")
	raw := srv.URL + "/xiaomu.apk"
	if err := downloadUpdate(context.Background(), raw, dest, nil, client, allowLocal, maxUpdateBytes); err == nil {
		t.Fatal("interrupted download succeeded")
	}
	part, err := os.Stat(dest + ".part")
	if err != nil || part.Size() != stop {
		t.Fatalf("partial size = %v, err %v", part, err)
	}
	if err := downloadUpdate(context.Background(), raw, dest, nil, client, allowLocal, maxUpdateBytes); !errors.Is(err, ErrUpdateChecksum) {
		t.Fatalf("resumed download err = %v", err)
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Fatalf("checksum failure left %v, err %v", files, err)
	}
	if err := downloadUpdate(context.Background(), raw, dest, nil, client, allowLocal, maxUpdateBytes); !errors.Is(err, ErrUpdateChecksum) {
		t.Fatalf("retry err = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ranges) != 3 || ranges[0] != "" || ranges[1] == "" || ranges[2] != "" {
		t.Fatalf("ranges = %q, want fresh, resumed, then fresh again", ranges)
	}
}

func TestDownloadUpdateCancelKeepsPartialForResume(t *testing.T) {
	const stop = 100
	apk := "PK\x03\x04" + strings.Repeat("0123456789", 20)
	var phase atomic.Int32
	var mu sync.Mutex
	var resumeRange string
	started := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%x  xiaomu.apk\n", sha256.Sum256([]byte(apk)))
		case "/xiaomu.apk":
			if phase.Load() == 0 {
				w.Header().Set("Content-Length", strconv.Itoa(len(apk)))
				_, _ = w.Write([]byte(apk[:stop]))
				w.(http.Flusher).Flush()
				close(started)
				<-r.Context().Done()
				return
			}
			mu.Lock()
			resumeRange = r.Header.Get("Range")
			mu.Unlock()
			writeAPKRange(w, r, apk)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	dir := t.TempDir()
	dest := filepath.Join(dir, "update.apk")
	errc := make(chan error, 1)
	go func() {
		errc <- downloadUpdate(ctx, srv.URL+"/xiaomu.apk", dest, nil, srv.Client(), allowLocal, maxUpdateBytes)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("download did not start")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st, err := os.Stat(dest + ".part")
		if err == nil && st.Size() >= stop {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("cancelled download did not keep the partial file")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-errc:
		if err == nil {
			t.Fatal("cancelled download succeeded")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not stop the download")
	}
	part, err := os.ReadFile(dest + ".part")
	if err != nil || string(part) != apk[:stop] {
		t.Fatalf("partial = %q, err %v", part, err)
	}
	phase.Store(1)
	if err := downloadUpdate(context.Background(), srv.URL+"/xiaomu.apk", dest, nil, srv.Client(), allowLocal, maxUpdateBytes); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != apk {
		t.Fatalf("file = %q, err %v", got, err)
	}
	mu.Lock()
	if resumeRange != fmt.Sprintf("bytes=%d-", stop) {
		t.Fatalf("resume range = %q", resumeRange)
	}
	mu.Unlock()
}

func TestDownloadUpdateCompletePartialDoesNotFetchAgain(t *testing.T) {
	apk := "PK\x03\x04already-complete"
	var mu sync.Mutex
	var ranges []string
	var fullBodies int
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%x  xiaomu.apk\n", sha256.Sum256([]byte(apk)))
		case "/xiaomu.apk":
			mu.Lock()
			ranges = append(ranges, r.Header.Get("Range"))
			if r.Header.Get("Range") == "" {
				fullBodies++
			}
			mu.Unlock()
			if r.Header.Get("Range") != "" {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			_, _ = w.Write([]byte(apk))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	raw := srv.URL + "/xiaomu.apk?token=secret-token"
	dest := filepath.Join(t.TempDir(), "update.apk")
	if err := os.WriteFile(dest+".part", []byte(apk), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest+".part.id", []byte(fmt.Sprintf("%s %x", mustURL(t, raw).Path, sha256.Sum256([]byte(apk)))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := downloadUpdate(context.Background(), raw, dest, nil, srv.Client(), allowLocal, maxUpdateBytes); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != apk {
		t.Fatalf("file = %q, err %v", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if fullBodies != 0 || len(ranges) != 1 || ranges[0] != fmt.Sprintf("bytes=%d-", len(apk)) {
		t.Fatalf("ranges = %q, full bodies = %d", ranges, fullBodies)
	}
}

func TestDownloadUpdateBadPartialRestarts(t *testing.T) {
	apk := "PK\x03\x04good-apk-body"
	bad := "PK\x03\x04not-the-release"
	var mu sync.Mutex
	var ranges []string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/SHA256SUMS":
			_, _ = fmt.Fprintf(w, "%x  xiaomu.apk\n", sha256.Sum256([]byte(apk)))
		case "/xiaomu.apk":
			mu.Lock()
			ranges = append(ranges, r.Header.Get("Range"))
			mu.Unlock()
			if r.Header.Get("Range") != "" {
				w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
				return
			}
			_, _ = w.Write([]byte(apk))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	raw := srv.URL + "/xiaomu.apk"
	dest := filepath.Join(t.TempDir(), "update.apk")
	if err := os.WriteFile(dest+".part", []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest+".part.id", []byte(fmt.Sprintf("%s %x", mustURL(t, raw).Path, sha256.Sum256([]byte(apk)))), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := downloadUpdate(context.Background(), raw, dest, nil, srv.Client(), allowLocal, maxUpdateBytes); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != apk {
		t.Fatalf("file = %q, err %v", got, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(ranges) != 2 || ranges[0] == "" || ranges[1] != "" {
		t.Fatalf("ranges = %q, want a rejected resume and then a full download", ranges)
	}
}

func TestDownloadUpdateManifestFailureKeepsPartial(t *testing.T) {
	prefix := []byte("PK\x03\x04partial-bytes")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer srv.Close()
	raw := srv.URL + "/xiaomu.apk"
	dest := filepath.Join(t.TempDir(), "update.apk")
	if err := os.WriteFile(dest+".part", prefix, 0o600); err != nil {
		t.Fatal(err)
	}
	id := "previous partial"
	if err := os.WriteFile(dest+".part.id", []byte(id), 0o600); err != nil {
		t.Fatal(err)
	}
	err := downloadUpdate(context.Background(), raw, dest, nil, srv.Client(), allowLocal, maxUpdateBytes)
	if !errors.Is(err, ErrUpdateNotReady) {
		t.Fatalf("err = %v", err)
	}
	got, err := os.ReadFile(dest + ".part")
	if err != nil || string(got) != string(prefix) {
		t.Fatalf("partial = %q, err %v", got, err)
	}
	gotID, err := os.ReadFile(dest + ".part.id")
	if err != nil || string(gotID) != id {
		t.Fatalf("identity = %q, err %v", gotID, err)
	}
}

func writeAPKRange(w http.ResponseWriter, r *http.Request, apk string) {
	rg := r.Header.Get("Range")
	if rg == "" {
		w.Header().Set("Content-Length", strconv.Itoa(len(apk)))
		_, _ = w.Write([]byte(apk))
		return
	}
	spec, _, _ := strings.Cut(strings.TrimPrefix(rg, "bytes="), "-")
	start, err := strconv.ParseInt(spec, 10, 64)
	if err != nil || start < 0 || start >= int64(len(apk)) {
		http.Error(w, "bad range", http.StatusBadRequest)
		return
	}
	body := apk[start:]
	w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, len(apk)-1, len(apk)))
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(http.StatusPartialContent)
	_, _ = w.Write([]byte(body))
}

func abortFirstBody(rt http.RoundTripper, n int, path string) http.RoundTripper {
	var once sync.Once
	return roundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := rt.RoundTrip(req)
		if err != nil || resp == nil || req.URL.Path != path {
			return resp, err
		}
		once.Do(func() {
			resp.Body = &abortRead{ReadCloser: resp.Body, left: n}
		})
		return resp, nil
	})
}

type abortRead struct {
	io.ReadCloser
	left int
}

func (a *abortRead) Read(p []byte) (int, error) {
	if a.left <= 0 {
		return 0, io.ErrUnexpectedEOF
	}
	if len(p) > a.left {
		p = p[:a.left]
	}
	n, err := a.ReadCloser.Read(p)
	if n > 0 {
		a.left -= n
	}
	if err != nil {
		return n, err
	}
	if a.left <= 0 {
		return n, io.ErrUnexpectedEOF
	}
	return n, nil
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func allowLocal(host string) bool {
	return host == "127.0.0.1"
}

// Exercise transfer behavior over loopback TLS with a local redirect boundary.
func downloadUpdate(ctx context.Context, rawURL, dest string, progress func(int64, int64), client *http.Client, allow func(string) bool, maxBytes int64) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return err
	}
	c := &http.Client{Transport: client.Transport, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 1 || req.URL.Scheme != "https" || !allow(req.URL.Hostname()) {
			return http.ErrUseLastResponse
		}
		return nil
	}}
	return downloadFrom(ctx, rawURL, dest, progress, c, maxBytes, u.Path)
}

func TestDirectInstallers(t *testing.T) {
	for _, origin := range []string{primaryOrigin, backupOrigin} {
		base := origin + "/mobile/v1.2.3/nanplayer-v1.2.3"
		if !DirectAPK(base+".apk") || !DirectIPA(base+".ipa") || DirectIPA(base+".apk") || DirectAPK(base+".ipa") {
			t.Fatal("wrong installer type")
		}
		for _, change := range [][2]string{
			{"https:", "http:"}, {"https://", "https://user@"}, {"/mobile/", "/mobile:443/"}, {"/mobile/", ".example.com/mobile/"},
			{"/mobile/", "/desktop/"}, {"1.2.3", "01.2.3"}, {"1.2.3", "1.2"}, {"nanplayer-v", "../nanplayer-v"}, {"nanplayer-v1.2.3", "nanplayer-v1.2.4"},
		} {
			bad := strings.ReplaceAll(base, change[0], change[1])
			if DirectAPK(bad+".apk") || DirectIPA(bad+".ipa") {
				t.Errorf("accepted %v", change)
			}
		}
		for _, suffix := range []string{"?", "#frag", "?sig=private", "/extra"} {
			if DirectAPK(base+".apk"+suffix) || DirectIPA(base+".ipa"+suffix) {
				t.Errorf("accepted %s", suffix)
			}
		}
	}
	// NanPlayer publishes on GitHub Releases: both installers count.
	if !DirectIPA(githubDownload+"1.2.3/nanplayer-v1.2.3.ipa") || !DirectAPK(githubDownload+"1.2.3/nanplayer-v1.2.3.apk") {
		t.Fatal("github release installers not recognized")
	}
	for _, prefix := range []string{"https://cnb.cool/arixbit/xiaomu-releases/-/releases/download/mobile-v", "https://github.com/other/repo/releases/download/v"} {
		if DirectIPA(prefix+"1.2.3/nanplayer-v1.2.3.ipa") || DirectAPK(prefix+"1.2.3/nanplayer-v1.2.3.apk") {
			t.Fatal("unexpected upstream entry")
		}
	}
}

func TestDownloadRelease(t *testing.T) {
	const apk = "PK\x03\x04payload"
	const name = "nanplayer-v1.2.3.apk"
	const base = primaryOrigin + "/mobile/v1.2.3/"
	const backup = backupOrigin + "/mobile/v1.2.3/"
	const cnb = githubDownload + "1.2.3/"
	const github = "https://github.com/desmondnan6/nanplayer/releases/download/v1.2.3/"
	sums := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(apk)), name)
	for _, scenario := range []string{"bad sums", "github cdn", "backup", "changed digest", "wrong version", "wrong file", "301", "cdn", "bad redirect", "bad checksum", "manifest offline", "resume", "cancel", "signed error"} {
		t.Run(scenario, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			dest := filepath.Join(t.TempDir(), "update.apk")
			var fallback, triedBackup bool
			assetSumsSeen := 0
			client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				response := func(code int, body string) *http.Response {
					return &http.Response{StatusCode: code, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body)), Request: r}
				}
				switch r.URL.String() {
				case base + "SHA256SUMS", base + name:
					file := filepath.Base(r.URL.Path)
					switch scenario {
					case "backup", "manifest offline":
						return response(503, ""), nil
					}
					redirect := response(302, "")
					target := cnb + file
					switch scenario {
					case "github cdn":
						target = github + file
					case "wrong version":
						target = githubDownload + "1.2.4/" + file
					case "wrong file":
						target = cnb + name
					case "301":
						redirect.StatusCode = 301
					}
					redirect.Header.Set("Location", target)
					return redirect, nil
				case backup + "SHA256SUMS", backup + name:
					triedBackup = true
					switch scenario {
					case "backup", "changed digest":
						if r.Header.Get("Range") != "" {
							t.Fatal("resumed across digests")
						}
						redirect := response(302, "")
						redirect.Header.Set("Location", github+filepath.Base(r.URL.Path))
						return redirect, nil
					default:
						return response(503, ""), nil
					}
				case cnb + "SHA256SUMS", cnb + name:
					if scenario == "changed digest" && assetSumsSeen >= 2 && strings.HasSuffix(r.URL.Path, name) {
						break
					}
					if r.Response == nil {
						// Direct GitHub source fetch (fallback origin):
						// serve sums/APK here instead of the asset hop.
						fallback = true
						if scenario == "github cdn" {
							res := response(302, "")
							res.Header.Set("Location", "https://release-assets.githubusercontent.com/blob?file="+filepath.Base(r.URL.Path))
							return res, nil
						}
						if strings.HasSuffix(r.URL.Path, "SHA256SUMS") {
							if scenario == "signed error" {
								return nil, errors.New("sig=private")
							}
							return response(200, sums), nil
						}
						break
					}
					redirect := response(302, "")
					host := "release-assets.githubusercontent.com"
					if scenario == "bad redirect" {
						host = "release-assets.githubusercontent.com.example.com"
					}
					redirect.Header.Set("Location", "https://"+host+"/"+filepath.Base(r.URL.Path)+"?sig=private")
					return redirect, nil
				case "https://release-assets.githubusercontent.com/SHA256SUMS?sig=private":
					if scenario == "bad sums" {
						return response(200, "invalid"), nil
					}
					assetSumsSeen++
					if scenario == "changed digest" && assetSumsSeen == 1 {
						return response(200, fmt.Sprintf("%064x  %s\n", 0, name)), nil
					}
					return response(200, sums), nil
				case "https://release-assets.githubusercontent.com/" + name + "?sig=private":
					switch scenario {
					case "bad checksum":
						return response(200, apk+"corrupt"), nil
					case "resume", "signed error", "changed digest":
						res := response(200, apk[:4])
						res.Body = io.NopCloser(io.MultiReader(strings.NewReader(apk[:4]), iotest.ErrReader(errors.New("sig=private"))))
						return res, nil
					case "cancel":
						cancel()
						return nil, ctx.Err()
					}
					return response(200, apk), nil
				case "https://release-assets.githubusercontent.com/blob?file=SHA256SUMS":
					return response(200, sums), nil
				case "https://release-assets.githubusercontent.com/blob?file=" + name:
					return response(200, apk), nil
				default:
					if r.URL.String() == "https://github.com/" {
						return response(200, ""), nil
					}
					if strings.HasPrefix(r.URL.String(), "https://gh-proxy.com/") || strings.HasPrefix(r.URL.String(), "https://ghproxy.net/") {
						return response(503, ""), nil
					}
					t.Fatalf("unexpected request %s", r.URL)
				}
				if scenario == "resume" {
					if r.Header.Get("Range") != "bytes=4-" {
						t.Error("missing Range")
					}
					res := response(206, apk[4:])
					res.Header.Set("Content-Range", fmt.Sprintf("bytes 4-%d/%d", len(apk)-1, len(apk)))
					return res, nil
				}
				return response(200, apk), nil
			})}
			err := downloadRelease(ctx, base+name, dest, nil, client.Transport)
			if triedBackup != (fallback || scenario == "backup" || scenario == "changed digest") {
				t.Fatal("wrong backup selection")
			}
			if scenario == "cancel" && err != context.Canceled {
				t.Fatal(err)
			}
			if fallback != (scenario == "301" || scenario == "resume" || scenario == "manifest offline" || scenario == "signed error") {
				t.Fatalf("fallback=%v, err=%v", fallback, err)
			}
			body, readErr := os.ReadFile(dest)
			switch scenario {
			case "github cdn", "301", "backup", "changed digest", "cdn", "resume", "manifest offline":
				if err != nil || string(body) != apk {
					t.Fatalf("body=%q, err=%v", body, err)
				}
			default:
				if err == nil || !os.IsNotExist(readErr) || strings.Contains(err.Error(), "private") {
					t.Fatal("expected safe failure")
				}
				if (scenario == "bad sums" || scenario == "bad checksum") && !errors.Is(err, ErrUpdateChecksum) {
					t.Fatal(err)
				}
				if scenario == "signed error" {
					id, e := os.ReadFile(dest + ".part.id")
					if e != nil || !strings.HasPrefix(string(id), base+name) || strings.Contains(string(id), "private") {
						t.Fatal("missing or unsafe partial id")
					}
				}
			}
		})
	}
}

// Keep the real request and redirect policy, routing only the wire to loopback.
func TestManifestToDownloadTLS(t *testing.T) {
	v := bumpVersion(Version)
	name := "nanplayer-v" + v + ".apk"
	const apk = "PK\x03\x04payload"
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch "https://" + r.Host + r.URL.RequestURI() {
		case primaryOrigin + manifestPath, updateLatestURL:
			w.WriteHeader(http.StatusServiceUnavailable)
		case backupOrigin + manifestPath:
			io.WriteString(w, manifestFixture(v))
		case backupOrigin + mobilePath + v + "/SHA256SUMS", backupOrigin + mobilePath + v + "/" + name:
			http.Redirect(w, r, githubDownload+v+"/"+filepath.Base(r.URL.Path), http.StatusFound)
		case githubDownload + v + "/SHA256SUMS", githubDownload + v + "/" + name:
			http.Redirect(w, r, "https://release-assets.githubusercontent.com/"+filepath.Base(r.URL.Path)+"?sig=private", http.StatusFound)
		case "https://release-assets.githubusercontent.com/SHA256SUMS?sig=private":
			fmt.Fprintf(w, "%x  %s\n", sha256.Sum256([]byte(apk)), name)
		case "https://release-assets.githubusercontent.com/" + name + "?sig=private":
			io.WriteString(w, apk)
		default:
			t.Error("unexpected request")
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	loopback := mustURL(t, srv.URL)
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		local := r.Clone(r.Context())
		local.Host = r.URL.Host
		local.URL.Host = loopback.Host
		return srv.Client().Transport.RoundTrip(local)
	})
	info, err := checkUpdate(t.Context(), "android", transport)
	if err != nil || !info.HasUpdate {
		t.Fatalf("update: %+v %v", info, err)
	}
	dest := filepath.Join(t.TempDir(), "update.apk")
	if err := downloadRelease(t.Context(), info.DownloadURL, dest, nil, transport); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(dest); err != nil || string(data) != apk {
		t.Fatal("wrong installer", err)
	}
}

func TestRoutesCannotSupplyReleaseBytes(t *testing.T) {
	const name = "nanplayer-v1.2.3.apk"
	const dir = "1.2.3/"
	const apk = "PK\x03\x04payload"
	sums := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(apk)), name)
	for _, origin := range []string{primaryOrigin, backupOrigin} {
		for _, scenario := range []string{"matching pair", "direct apk", "partial", "complete partial"} {
			t.Run(origin+"/"+scenario, func(t *testing.T) {
				dest := filepath.Join(t.TempDir(), "update.apk")
				if scenario == "complete partial" {
					if err := os.WriteFile(dest+".part", []byte(apk), 0600); err != nil {
						t.Fatal(err)
					}
					id := fmt.Sprintf("%s %x", primaryOrigin+mobilePath+dir+name, sha256.Sum256([]byte(apk)))
					if err := os.WriteFile(dest+".part.id", []byte(id), 0600); err != nil {
						t.Fatal(err)
					}
				}
				var github bool
				transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
					res := &http.Response{Request: r, StatusCode: 200, Header: make(http.Header)}
					body := sums
					switch r.URL.String() {
					case origin + mobilePath + dir + "SHA256SUMS":
						if scenario != "matching pair" {
							res.StatusCode = 302
							res.Header.Set("Location", githubDownload+dir+"SHA256SUMS")
						}
					case origin + mobilePath + dir + name:
						body = apk
						if scenario == "partial" {
							res.StatusCode = 206
							res.Header.Set("Content-Range", fmt.Sprintf("bytes 0-%d/%d", len(apk)-1, len(apk)))
						}
						if scenario == "complete partial" {
							res.StatusCode = 416
						}
					case githubDownload + dir + "SHA256SUMS":
						github = true
						res.StatusCode = 503
					default:
						if r.URL.String() != backupOrigin+mobilePath+dir+"SHA256SUMS" && !strings.HasSuffix(r.URL.Path, "/SHA256SUMS") {
							t.Fatalf("unexpected request %s", r.URL)
						}
						res.StatusCode = 503
					}
					res.Body = io.NopCloser(strings.NewReader(body))
					return res, nil
				})
				err := downloadRelease(t.Context(), origin+mobilePath+dir+name, dest, nil, transport)
				if _, statErr := os.Stat(dest); !os.IsNotExist(statErr) || !errors.Is(err, errUpdateUnavailable) || !github {
					t.Fatalf("accepted route bytes or missed fallback: %v", err)
				}
			})
		}
	}
}

// The tag can be visible (via the jsDelivr fallback check) minutes
// before CI uploads SHA256SUMS; early checksum fetches 404 and must
// be retried, and a persistently missing checksum file reports
// ErrUpdateNotReady rather than a checksum mismatch.
func TestChecksumFetchRetriesUntilAssetsUploaded(t *testing.T) {
	const apk = "PK\x03\x04payload"
	const name = "nanplayer-v1.2.3.apk"
	sums := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(apk)), name)
	for _, tc := range []struct {
		name     string
		missing  int // 404 responses before sums appear; -1 = never
		wantErr  error
		wantFile bool
	}{
		{"appears after retries", 2, nil, true},
		{"never appears", -1, ErrUpdateNotReady, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sumsHits := 0
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				res := &http.Response{Request: r, StatusCode: 200, Header: make(http.Header)}
				switch r.URL.String() {
				case githubDownload + "1.2.3/SHA256SUMS", githubDownload + "1.2.3/SHA256SUMS.txt":
					sumsHits++
					if tc.missing < 0 || sumsHits <= tc.missing {
						res.StatusCode = 404
						res.Body = io.NopCloser(strings.NewReader(""))
						return res, nil
					}
					res.Body = io.NopCloser(strings.NewReader(sums))
				case githubDownload + "1.2.3/" + name:
					res.Body = io.NopCloser(strings.NewReader(apk))
				default:
					// Mirror fallbacks ask for the same sums; they
					// are just as missing in the never-appears case.
					isMirrorSums := false
					for _, m := range mirrorPrefixes {
						if strings.HasPrefix(r.URL.String(), m) && strings.HasSuffix(r.URL.Path, "/v1.2.3/SHA256SUMS") {
							isMirrorSums = true
						}
					}
					if !isMirrorSums {
						t.Fatalf("unexpected request %s", r.URL)
					}
					res.StatusCode = 404
					res.Body = io.NopCloser(strings.NewReader(""))
					return res, nil
				}
				return res, nil
			})
			dest := filepath.Join(t.TempDir(), "update.apk")
			err := downloadRelease(context.Background(), githubDownload+"1.2.3/"+name, dest, nil, transport)
			if tc.wantErr == nil && err != nil {
				t.Fatal(err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err=%v, want %v", err, tc.wantErr)
			}
			if errors.Is(err, ErrUpdateChecksum) {
				t.Fatalf("missing checksum file reported as mismatch: %v", err)
			}
			body, readErr := os.ReadFile(dest)
			if tc.wantFile && (readErr != nil || string(body) != apk) {
				t.Fatalf("body=%q err=%v", body, readErr)
			}
			if !tc.wantFile && !os.IsNotExist(readErr) {
				t.Fatal("installer saved without checksum")
			}
		})
	}
}

// A release once shipped NanPlayer-vX.apk + SHA256SUMS.txt instead of
// the canonical lowercase names; the updater must still verify and
// download it rather than report a checksum failure.
func TestDownloadCapitalizedAssetAndSumsTxt(t *testing.T) {
	const apk = "PK\x03\x04payload"
	const name = "NanPlayer-v1.2.3.apk"
	sums := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(apk)), name)
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		res := &http.Response{Request: r, StatusCode: 200, Header: make(http.Header)}
		switch r.URL.String() {
		case githubDownload + "1.2.3/SHA256SUMS.txt":
			res.Body = io.NopCloser(strings.NewReader(sums))
		case githubDownload + "1.2.3/" + name:
			res.Body = io.NopCloser(strings.NewReader(apk))
		case githubDownload + "1.2.3/SHA256SUMS":
			res.StatusCode = 404
			res.Body = io.NopCloser(strings.NewReader(""))
		default:
			t.Fatalf("unexpected request %s", r.URL)
		}
		return res, nil
	})
	if !DirectAPK(githubDownload + "1.2.3/" + name) {
		t.Fatal("capitalized asset not recognized")
	}
	dest := filepath.Join(t.TempDir(), "update.apk")
	if err := downloadRelease(context.Background(), githubDownload+"1.2.3/"+name, dest, nil, transport); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(dest)
	if err != nil || string(body) != apk {
		t.Fatalf("body=%q err=%v", body, err)
	}
}

// A source that accepts the connection but never answers must not
// hold the download at 0%: after the stall timeout the next source
// (mirror) is tried. Regression: checksum fetch used to retry four
// 15s attempts per source before switching.
func TestDownloadReleaseSwitchesSourceOnStall(t *testing.T) {
	oldStall, oldDelay := updateStallTimeout, checksumRetryDelay
	updateStallTimeout, checksumRetryDelay = 100*time.Millisecond, 0
	t.Cleanup(func() { updateStallTimeout, checksumRetryDelay = oldStall, oldDelay })
	const apk = "PK\x03\x04payload"
	const name = "nanplayer-v1.2.3.apk"
	sums := fmt.Sprintf("%x  %s\n", sha256.Sum256([]byte(apk)), name)
	var mirrorHits int
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		res := &http.Response{Request: r, StatusCode: 200, Header: make(http.Header)}
		switch {
		case r.URL.String() == "https://github.com/":
			res.Body = io.NopCloser(strings.NewReader(""))
		case strings.HasPrefix(r.URL.String(), githubDownload):
			<-r.Context().Done() // direct source hangs, proxy or not
			return nil, r.Context().Err()
		case strings.HasPrefix(r.URL.String(), "https://gh-proxy.com/"):
			mirrorHits++
			body := apk
			if strings.HasSuffix(r.URL.Path, "/SHA256SUMS") {
				body = sums
			}
			res.Body = io.NopCloser(strings.NewReader(body))
			res.ContentLength = int64(len(body))
		default:
			t.Fatalf("unexpected request %s", r.URL)
		}
		return res, nil
	})
	dest := filepath.Join(t.TempDir(), "update.apk")
	start := time.Now()
	if err := downloadRelease(context.Background(), githubDownload+"1.2.3/"+name, dest, nil, transport); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("stall switch took %v", elapsed)
	}
	if mirrorHits == 0 {
		t.Fatal("mirror source never tried")
	}
	body, err := os.ReadFile(dest)
	if err != nil || string(body) != apk {
		t.Fatalf("body=%q err=%v", body, err)
	}
}

// Non-404 checksum failures switch source immediately; only 404
// (assets still uploading) retries on the same source.
func TestFetchChecksumDoesNotRetryTransportFailure(t *testing.T) {
	oldDelay := checksumRetryDelay
	checksumRetryDelay = 0
	t.Cleanup(func() { checksumRetryDelay = oldDelay })
	hits := 0
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hits++
		return &http.Response{Request: r, StatusCode: 503, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
	})}
	_, err := fetchChecksum(context.Background(), client, []string{githubDownload + "1.2.3/SHA256SUMS"}, "nanplayer-v1.2.3.apk")
	if !errors.Is(err, ErrUpdateUnavailable) {
		t.Fatalf("err=%v", err)
	}
	if hits != 1 {
		t.Fatalf("checksum hits=%d, want 1 (switch source, do not retry)", hits)
	}
}
