package jarspider

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/adler32"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/config"
)

func cacheAssets(t *testing.T) string {
	old := jarAndroid
	jarAndroid = true
	t.Cleanup(func() { jarAndroid = old })
	return filepath.Join(t.TempDir(), "assets")
}

// Synthetic DEX header and one padding byte, with no classes or instructions.
func cacheFixture(t *testing.T, pad byte) []byte {
	var buf bytes.Buffer
	z := zip.NewWriter(&buf)
	f, err := z.Create("classes.dex")
	if err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 113)
	b[112] = pad
	copy(b, "dex\n035\x00")
	binary.LittleEndian.PutUint32(b[32:], uint32(len(b)))
	binary.LittleEndian.PutUint32(b[36:], 112)
	binary.LittleEndian.PutUint32(b[40:], 0x12345678)
	sig := sha1.Sum(b[32:])
	copy(b[12:], sig[:])
	binary.LittleEndian.PutUint32(b[8:], adler32.Checksum(b[12:]))
	if _, err := f.Write(b); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestCacheExplicitRefreshAndTrust(t *testing.T) {
	assets := cacheAssets(t)
	ctx := t.Context()
	a, b := cacheFixture(t, 1), cacheFixture(t, 2)
	var hits atomic.Int32
	var current atomic.Value
	current.Store(a)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Write(current.Load().([]byte))
	}))
	defer srv.Close()
	ref := srv.URL + "/private.jar?token=fixture"
	untrusted := func(ref string) {
		t.Helper()
		if path, err := fetchJar(ctx, ref, assets); path != "" || !errors.Is(err, ErrUntrusted) || Trusted(ref, assets) {
			t.Fatalf("unexpected authorization: %v", err)
		}
	}
	prepare := func(ref string, data []byte) string {
		t.Helper()
		d, err := Prepare(ctx, ref, assets)
		if err != nil || d != fmt.Sprintf("%x", sha256.Sum256(data)) {
			t.Fatalf("digest mismatch: %v", err)
		}
		return d
	}
	untrusted(ref)
	if hits.Load() != 0 {
		t.Fatal("automatic download")
	}
	d := prepare(ref, a)
	untrusted(ref)
	if !errors.Is(Trust(ref, d[:10], assets), ErrUntrusted) {
		t.Fatal("accepted truncated digest")
	}
	if err := Trust(ref, d, assets); err != nil {
		t.Fatal(err)
	}
	path, err := fetchJar(ctx, ref, assets)
	if err != nil || !Trusted(ref, assets) || !readonly(path, maxJarSize) || hits.Load() != 1 {
		t.Fatalf("cache hit: %v", err)
	}
	releaseJar(path)
	index, err := os.ReadFile(filepath.Join(assets, "jars", "index.json"))
	if err != nil || bytes.Contains(index, []byte("fixture")) || strings.Contains(path, d) {
		t.Fatal("unsafe cache metadata")
	}
	mirror := srv.URL + "/mirror"
	prepare(mirror, a)
	if other, err := fetchJar(ctx, mirror, assets); err != nil || other != path {
		t.Fatal("same bytes did not share trust")
	}
	releaseJar(path)
	current.Store(b)
	next := prepare(ref, b)
	untrusted(ref)
	if !errors.Is(Trust(ref, d, assets), ErrUntrusted) {
		t.Fatal("stale consent accepted")
	}
	if err := Trust(ref, next, assets); err != nil {
		t.Fatal(err)
	}
	current.Store(a)
	prepare(ref, a)
	untrusted(ref)
	prepare(ref, a)
	untrusted(ref)
	if err := Trust(ref, d, assets); err != nil {
		t.Fatal(err)
	}
	signed := fmt.Sprintf("%s;md5;%X", ref, md5.Sum(a))
	untrusted(signed)
	prepare(signed, a)
	untrusted(ref)
	untrusted(signed)
	if err := Trust(signed, d, assets); err != nil {
		t.Fatal(err)
	}
	untrusted(ref)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	untrusted(signed)
	prepare(signed, a)
	untrusted(signed)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0400); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(Trust(signed, d, assets), ErrUntrusted) {
		t.Fatal("trusted replacement bytes")
	}
	prepare(signed, a)
	if err := Trust(signed, d, assets); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0400); err != nil {
		t.Fatal(err)
	}
	untrusted(signed)
	prepare(signed, a)
	untrusted(signed)
	if err := Trust(signed, d, assets); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	untrusted(signed)
}

func TestCacheRejectsUnsafeInput(t *testing.T) {
	assets := cacheAssets(t)
	ctx := t.Context()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.URL.Path {
		case "/long":
			w.Header().Set("Content-Length", fmt.Sprint(maxJarSize+1))
		case "/redirect":
			w.Header().Set("Location", ":invalid")
			w.WriteHeader(302)
		default:
			io.WriteString(w, "not dex")
		}
	}))
	defer srv.Close()
	jarAndroid = false
	if _, err := Prepare(ctx, srv.URL, assets); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatal(err)
	}
	jarAndroid = true
	for _, ref := range []string{"file:///example.jar", srv.URL + ";md5;../../fixture", srv.URL + ";md5;ab", srv.URL + ";md5;" + strings.Repeat("g", 32)} {
		if _, err := Prepare(ctx, ref, assets); err == nil || strings.Contains(err.Error(), "fixture") {
			t.Fatal("unsafe reference")
		}
	}
	if calls.Load() != 0 {
		t.Fatal("invalid input fetched")
	}
	for _, suffix := range []string{"/long?key=fixture", "/redirect?key=fixture", "/invalid?key=fixture", "/bad?key=fixture;md5;" + strings.Repeat("0", 32)} {
		ref := srv.URL + suffix
		if _, err := Prepare(ctx, ref, assets); err == nil || strings.Contains(err.Error(), "fixture") {
			t.Fatal("invalid package or leaked error")
		}
	}
	if files, err := os.ReadDir(filepath.Join(assets, "jars")); err != nil || len(files) != 0 {
		t.Fatal("failed download left files")
	}
	linked := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(assets, linked); err != nil {
		t.Fatal(err)
	}
	if _, err := Prepare(ctx, srv.URL, linked); !errors.Is(err, errCache) {
		t.Fatal("followed symlink")
	}
}

func TestCacheConcurrentPrepare(t *testing.T) {
	assets := cacheAssets(t)
	data := cacheFixture(t, 3)
	started, release := make(chan struct{}), make(chan struct{})
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hits.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			w.Write(data)
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	first, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 2)
	run := func(ctx context.Context) { _, err := Prepare(ctx, srv.URL, assets); done <- err }
	go run(first)
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no request")
	}
	second, stop := context.WithTimeout(t.Context(), 3*time.Second)
	defer stop()
	go run(second)
	r, _ := parseRef(srv.URL, assets)
	for {
		cacheMu.Lock()
		p := preparing[filepath.Join(r.dir, r.key)]
		joined := p != nil && p.waiters == 2
		cacheMu.Unlock()
		if joined {
			break
		}
		if second.Err() != nil {
			t.Fatal("requests did not coalesce")
		}
		time.Sleep(time.Millisecond)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; err != nil || hits.Load() != 1 {
		t.Fatalf("survivor: %v, GETs: %d", err, hits.Load())
	}
}

func TestCacheReclaimsOnlyUnreferencedJar(t *testing.T) {
	assets := cacheAssets(t)
	a, b := cacheFixture(t, 1), cacheFixture(t, 2)
	var data atomic.Value
	data.Store(a)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(data.Load().([]byte)) }))
	defer srv.Close()
	prepare := func(ref string) string {
		d, err := Prepare(t.Context(), ref, assets)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	ref, mirror := srv.URL+"/a", srv.URL+"/mirror"
	r, _ := parseRef(ref, assets)
	old := r.path(prepare(ref))
	prepare(mirror)
	foreign := filepath.Join(r.dir, strings.Repeat("0", 64)+".jar")
	if err := os.WriteFile(foreign, a, 0400); err != nil {
		t.Fatal(err)
	}
	data.Store(b)
	next := r.path(prepare(ref))
	if !readonly(old, maxJarSize) {
		t.Fatal("removed shared package")
	}
	prepare(mirror)
	if _, err := os.Lstat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unreferenced package retained")
	}
	if !readonly(foreign, maxJarSize) || !readonly(next, maxJarSize) {
		t.Fatal("removed unrelated or current file")
	}
	// Even an indexed path may have been replaced with unrelated data.
	if err := os.Remove(next); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(next, []byte("unrelated"), 0400); err != nil {
		t.Fatal(err)
	}
	data.Store(a)
	prepare(mirror)
	prepare(ref)
	if got, err := os.ReadFile(next); err != nil || string(got) != "unrelated" {
		t.Fatal("unlinked unrelated replacement")
	}
}

func TestCacheKeepsRunningReadersAndReactivatedJar(t *testing.T) {
	assets := cacheAssets(t)
	a, b := cacheFixture(t, 4), cacheFixture(t, 5)
	var data atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(data.Load().([]byte)) }))
	defer srv.Close()
	prepare := func(body []byte) {
		data.Store(body)
		d, err := Prepare(t.Context(), srv.URL, assets)
		if err != nil {
			t.Fatal(err)
		}
		if err := Trust(srv.URL, d, assets); err != nil {
			t.Fatal(err)
		}
	}
	acquire := func() string {
		path, err := fetchJar(t.Context(), srv.URL, assets)
		if err != nil {
			t.Fatal(err)
		}
		return path
	}
	prepare(a)
	first, second := acquire(), acquire()
	prepare(b)
	// Cancellation before a worker can start must drop just its own hold.
	func() {
		deadline := time.After(2 * time.Second)
		for range cap(nativeSlots) {
			select {
			case nativeSlots <- struct{}{}:
				defer func() { <-nativeSlots }()
			case <-deadline:
				t.Fatal("native slots unavailable")
			}
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := start(ctx, config.Site{}, first, newFake().factory); !errors.Is(err, context.Canceled) {
			t.Fatal("queued open not canceled")
		}
	}()
	if !readonly(second, maxJarSize) {
		t.Fatal("removed active package")
	}
	prepare(a)
	releaseJar(second)
	if !readonly(second, maxJarSize) {
		t.Fatal("removed reactivated package")
	}
	last := acquire()
	prepare(b)
	if !readonly(last, maxJarSize) {
		t.Fatal("removed package before destroy")
	}
	releaseJar(last)
	if _, err := os.Lstat(last); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("last release failed to reclaim")
	}
}

func TestCacheWorkerReleasesAfterDestroy(t *testing.T) {
	assets := cacheAssets(t)
	var data atomic.Value
	data.Store(cacheFixture(t, 6))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(data.Load().([]byte)) }))
	defer srv.Close()
	ref := srv.URL + "/a"
	digest, err := Prepare(t.Context(), ref, assets)
	if err != nil {
		t.Fatal(err)
	}
	if err := Trust(ref, digest, assets); err != nil {
		t.Fatal(err)
	}
	path, err := fetchJar(t.Context(), ref, assets)
	if err != nil {
		t.Fatal(err)
	}
	fake := newFake()
	fake.destroyGate = make(chan struct{})
	unblock := fake.destroyGate
	defer func() {
		if unblock != nil {
			close(unblock)
		}
	}()
	sess, err := start(t.Context(), config.Site{Key: "a", API: "csp_A", Kind: config.KindCSP}, path, fake.factory)
	if err != nil {
		t.Fatal(err)
	}
	sess.Close()
	await(t, fake.destroyed)
	data.Store(cacheFixture(t, 7))
	if _, err := Prepare(t.Context(), ref, assets); err != nil {
		t.Fatal(err)
	}
	if !readonly(path, maxJarSize) {
		t.Fatal("removed before Destroy returned")
	}
	close(unblock)
	unblock = nil
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("worker did not release the old package after Destroy")
}
