package jarspider

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/adler32"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/httpx"
)

const maxJarSize = 64 << 20

var (
	ErrUntrusted  = errors.New("请先在设置中确认信任此 JAR 包")
	errCache      = errors.New("JAR 缓存不可用，请重新准备")
	errDownload   = errors.New("下载 JAR 失败")
	errInvalidJar = errors.New("不是有效的 Android DEX 包")
	jarAndroid    = runtime.GOOS == "android"
)

// One current binding per URL, including its declared checksum. Neither URLs
// nor supplied checksums appear in filenames or the on-disk index.
type jarRef struct {
	dir, rawURL, key, signature, wantMD5 string
}
type binding struct {
	Signature, Digest string
	Approved          bool
}
type jarIndex map[string]binding

func (idx jarIndex) approve(digest string, approved bool) {
	for key, b := range idx {
		if b.Digest == digest {
			b.Approved = approved
			idx[key] = b
		}
	}
}

func hashString(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(s))) }

func parseRef(ref, assets string) (jarRef, error) {
	if !jarAndroid {
		return jarRef{}, errors.ErrUnsupported
	}
	if !filepath.IsAbs(assets) {
		return jarRef{}, errCache
	}
	raw, suffix, hasSum := strings.Cut(strings.TrimSpace(ref), ";")
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" {
		return jarRef{}, errors.New("JAR 地址无效")
	}
	var sum string
	if hasSum {
		alg, value, ok := strings.Cut(suffix, ";")
		sum = strings.ToLower(strings.TrimSpace(value))
		if !ok || !strings.EqualFold(alg, "md5") || len(sum) != 2*md5.Size {
			return jarRef{}, errors.New("JAR MD5 格式无效")
		}
		if _, err := hex.DecodeString(sum); err != nil {
			return jarRef{}, errors.New("JAR MD5 格式无效")
		}
	}
	return jarRef{filepath.Join(assets, "jars"), raw, hashString(raw), hashString(raw + "\x00" + sum), sum}, nil
}

func (r jarRef) path(digest string) string {
	return filepath.Join(r.dir, hashString("jar:"+digest)+".jar")
}

func privateDir(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir() && info.Mode().Perm()&0077 == 0
}

func readonly(path string, limit int64) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm() == 0400 && info.Size() > 0 && info.Size() <= limit
}

const indexLimit = 1 << 20

// Callers serialize index updates with cacheMu. Never hold it for network
// requests or for hashing an executable.
var cacheMu sync.Mutex

// Protected by cacheMu. A worker owns its path from fetchJar through
// Destroy, including the wait for a native slot. A refresh also holds a
// reference while checking whether the content file can be reused.
type jarUse struct {
	readers int
	retired string // digest dropped from the last committed URL binding
}

var jarUses = map[string]*jarUse{}

func holdJar(path string) *jarUse {
	use := jarUses[path]
	if use == nil {
		use = &jarUse{}
		jarUses[path] = use
	}
	use.readers++
	return use
}

func releaseJar(path string) {
	cacheMu.Lock()
	use := jarUses[path]
	if use == nil || use.readers == 0 {
		cacheMu.Unlock()
		return
	}
	use.readers--
	if use.readers != 0 {
		cacheMu.Unlock()
		return
	}
	digest := use.retired
	if digest == "" {
		delete(jarUses, path)
		cacheMu.Unlock()
		return
	}
	cacheMu.Unlock()

	// Never sweep the directory. Only unlink the exact regular file whose
	// content and name match the former index entry, after the last reader.
	r := jarRef{dir: filepath.Dir(path)}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	before, err := os.Lstat(path)
	valid := err == nil && privateDir(filepath.Dir(r.dir)) && privateDir(r.dir) && r.path(digest) == path && r.verify(ctx, digest) == nil
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if jarUses[path] != use || use.readers != 0 {
		return
	}
	delete(jarUses, path)
	if valid && use.retired == digest {
		if current, err := os.Lstat(path); err == nil && os.SameFile(before, current) && current.Mode().IsRegular() && current.Mode().Perm() == 0400 {
			_ = os.Remove(path)
		}
	}
}

func (r jarRef) index() jarIndex {
	idx := jarIndex{}
	path := filepath.Join(r.dir, "index.json")
	if privateDir(filepath.Dir(r.dir)) && privateDir(r.dir) && readonly(path, indexLimit) {
		if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &idx) == nil && idx != nil {
			return idx
		}
	}
	return jarIndex{}
}

func (r jarRef) save(idx jarIndex) error {
	data, err := json.Marshal(idx)
	if err != nil || len(data) > indexLimit {
		return errCache
	}
	tmp, err := readOnlyTemp(r.dir)
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, err = tmp.Write(data)
	if closeErr := tmp.Close(); err != nil || closeErr != nil || os.Rename(tmp.Name(), filepath.Join(r.dir, "index.json")) != nil {
		return errCache
	}
	return nil
}

// Android requires dynamically loaded code to be read-only before writing
// the first byte. Only the already-open descriptor remains writable.
func readOnlyTemp(dir string) (*os.File, error) {
	f, err := os.CreateTemp(dir, ".prepare-*")
	if err != nil {
		return nil, errCache
	}
	if f.Chmod(0400) != nil {
		f.Close()
		os.Remove(f.Name())
		return nil, errCache
	}
	return f, nil
}

type preparation struct {
	done              chan struct{}
	signature, digest string
	err               error
	cancel            context.CancelFunc
	waiters           int
}

var preparing = map[string]*preparation{}

// Prepare always refreshes, even for a URL without a checksum. Only this
// explicit user action can download code. Concurrent callers share one GET.
func Prepare(ctx context.Context, ref, assets string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	r, err := parseRef(ref, assets)
	if err != nil {
		return "", err
	}
	key := filepath.Join(r.dir, r.key)
	cacheMu.Lock()
	p := preparing[key]
	if p == nil {
		work, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		p = &preparation{done: make(chan struct{}), signature: r.signature, cancel: cancel}
		preparing[key] = p
		go func() {
			defer cancel()
			digest, err := r.download(work)
			cacheMu.Lock()
			defer cacheMu.Unlock()
			if preparing[key] == p {
				delete(preparing, key)
			}
			p.digest, p.err = digest, err
			close(p.done)
		}()
	} else if p.signature != r.signature {
		cacheMu.Unlock()
		return "", errors.New("该 JAR 正在刷新，请稍后重试")
	}
	p.waiters++
	cacheMu.Unlock()
	select {
	case <-p.done:
		return p.digest, p.err
	case <-ctx.Done():
		cacheMu.Lock()
		p.waiters--
		if p.waiters == 0 && preparing[key] == p {
			p.cancel()
			delete(preparing, key)
		}
		cacheMu.Unlock()
		return "", ctx.Err()
	}
}

func (r jarRef) download(ctx context.Context) (string, error) {
	assets := filepath.Dir(r.dir)
	if os.MkdirAll(assets, 0700) != nil || !privateDir(assets) || os.MkdirAll(r.dir, 0700) != nil || !privateDir(r.dir) {
		return "", errCache
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.rawURL, nil)
	if err != nil {
		return "", errDownload
	}
	req.Header.Set("Cache-Control", "no-cache")
	// Avoid HTTP tracing: even a URL path can contain credentials.
	client := &http.Client{Transport: httpx.NewTransport()}
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errDownload
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("下载 JAR 失败（HTTP %d）", resp.StatusCode)
	}
	if resp.ContentLength > maxJarSize {
		return "", errInvalidJar
	}
	tmp, err := readOnlyTemp(r.dir)
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	h, m := sha256.New(), md5.New()
	n, err := io.Copy(io.MultiWriter(tmp, h, m), io.LimitReader(resp.Body, maxJarSize+1))
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", errDownload
	}
	if n > maxJarSize {
		return "", errInvalidJar
	}
	if r.wantMD5 != "" && hex.EncodeToString(m.Sum(nil)) != r.wantMD5 {
		return "", errors.New("JAR MD5 校验失败")
	}
	if !validJar(ctx, tmp, n) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", errInvalidJar
	}
	if tmp.Close() != nil {
		return "", errCache
	}
	digest := hex.EncodeToString(h.Sum(nil))
	path := r.path(digest)
	cacheMu.Lock()
	use := holdJar(path)
	cacheMu.Unlock()
	defer releaseJar(path)
	intact := r.verify(ctx, digest) == nil
	var retired string
	cacheMu.Lock()
	defer func() {
		cacheMu.Unlock()
		if retired != "" {
			releaseJar(retired)
		}
	}()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	idx := r.index()
	old, known := idx[r.key]
	current := binding{Signature: r.signature, Digest: digest}
	if !intact {
		// Replacing missing or corrupt bytes must not restore stale approvals.
		idx.approve(digest, false)
		if err := r.save(idx); err != nil {
			return "", err
		}
		if os.Rename(tmp.Name(), path) != nil {
			return "", errCache
		}
	} else if known {
		// A changed reference or rollback must be confirmed again, even when
		// a different URL still points at that previously trusted version.
		current.Approved = old.Approved && old.Digest == digest && old.Signature == r.signature
	} else {
		for _, v := range idx {
			if v.Digest == digest && v.Approved {
				current.Approved = true
				break
			}
		}
	}
	idx[r.key] = current
	if err := r.save(idx); err != nil {
		return "", err
	}
	use.retired = ""
	if known && old.Digest != digest {
		for _, other := range idx {
			if other.Digest == old.Digest {
				return digest, nil
			}
		}
		retired = r.path(old.Digest)
		holdJar(retired).retired = old.Digest
	}
	return digest, nil
}

// Trusted is only a fast UI hint. fetchJar verifies the bytes on every open.
func Trusted(ref, assets string) bool {
	r, err := parseRef(ref, assets)
	if err != nil {
		return false
	}
	cacheMu.Lock()
	defer cacheMu.Unlock()
	b := r.index()[r.key]
	return b.Signature == r.signature && b.Approved && readonly(r.path(b.Digest), maxJarSize)
}

func (r jarRef) verify(ctx context.Context, digest string) error {
	path := r.path(digest)
	if !readonly(path, maxJarSize) {
		return ErrUntrusted
	}
	f, err := os.Open(path)
	if err != nil {
		return ErrUntrusted
	}
	defer f.Close()
	h, m := sha256.New(), md5.New()
	buf := make([]byte, 64<<10)
	for size := 0; ; {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, err := f.Read(buf)
		size += n
		if size > maxJarSize {
			return ErrUntrusted
		}
		h.Write(buf[:n])
		if r.wantMD5 != "" {
			m.Write(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return ErrUntrusted
		}
	}
	// A path replaced during hashing must never be handed to the bridge.
	opened, err := f.Stat()
	current, statErr := os.Lstat(path)
	if err != nil || statErr != nil || !os.SameFile(opened, current) || current.Mode().Perm() != 0400 {
		return ErrUntrusted
	}
	if hex.EncodeToString(h.Sum(nil)) != digest || r.wantMD5 != "" && hex.EncodeToString(m.Sum(nil)) != r.wantMD5 {
		return ErrUntrusted
	}
	return nil
}

// Trust confirms the exact bytes the user saw. A concurrent refresh cannot
// redirect confirmation to another package.
func Trust(ref, digest, assets string) error {
	r, err := parseRef(ref, assets)
	if err != nil {
		return err
	}
	cacheMu.Lock()
	b := r.index()[r.key]
	if b.Signature != r.signature || b.Digest != digest {
		cacheMu.Unlock()
		return ErrUntrusted
	}
	path := r.path(digest)
	holdJar(path)
	cacheMu.Unlock()
	defer releaseJar(path)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := r.verify(ctx, digest); err != nil {
		return err
	}
	cacheMu.Lock()
	defer cacheMu.Unlock()
	idx := r.index()
	if idx[r.key] != b {
		return ErrUntrusted
	}
	idx.approve(digest, true)
	return r.save(idx)
}

// fetchJar transfers one reference to the worker on success.
func fetchJar(ctx context.Context, ref, assets string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	r, err := parseRef(ref, assets)
	if err != nil {
		return "", err
	}
	cacheMu.Lock()
	b := r.index()[r.key]
	if b.Signature != r.signature || !b.Approved {
		cacheMu.Unlock()
		return "", ErrUntrusted
	}
	path := r.path(b.Digest)
	holdJar(path)
	cacheMu.Unlock()
	transfer := false
	defer func() {
		if !transfer {
			releaseJar(path)
		}
	}()
	err = r.verify(ctx, b.Digest)
	cacheMu.Lock()
	defer cacheMu.Unlock()
	idx := r.index()
	if idx[r.key] != b {
		return "", ErrUntrusted
	}
	if err != nil {
		if errors.Is(err, ErrUntrusted) {
			idx.approve(b.Digest, false)
			_ = r.save(idx)
		}
		return "", err
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	transfer = true
	return path, nil
}

// Validate the primary Android DEX, including the ZIP CRC and DEX header
// checksums. DEX uses SHA-1 internally; authorization always uses SHA-256.
func validJar(ctx context.Context, data io.ReaderAt, size int64) bool {
	z, err := zip.NewReader(data, size)
	if err != nil {
		return false
	}
	var dex *zip.File
	for _, f := range z.File {
		if f.Name == "classes.dex" {
			if dex != nil || !f.Mode().IsRegular() || f.UncompressedSize64 < 112 || f.UncompressedSize64 > maxJarSize {
				return false
			}
			dex = f
		}
	}
	if dex == nil {
		return false
	}
	rc, err := dex.Open()
	if err != nil {
		return false
	}
	defer rc.Close()
	var hdr [112]byte
	if _, err := io.ReadFull(rc, hdr[:]); err != nil || string(hdr[:4]) != "dex\n" || hdr[7] != 0 {
		return false
	}
	switch string(hdr[4:7]) {
	case "035", "037", "038", "039", "040", "041":
	default:
		return false
	}
	u32 := binary.LittleEndian.Uint32
	headerSize := uint32(112)
	if string(hdr[4:7]) == "041" {
		headerSize = 120
	}
	if dex.UncompressedSize64 < uint64(headerSize) || u32(hdr[36:]) != headerSize || uint64(u32(hdr[32:])) != dex.UncompressedSize64 || u32(hdr[40:]) != 0x12345678 {
		return false
	}
	checksum, sig := adler32.New(), sha1.New()
	checksum.Write(hdr[12:])
	sig.Write(hdr[32:])
	w := io.MultiWriter(checksum, sig)
	for {
		if ctx.Err() != nil {
			return false
		}
		_, err := io.CopyN(w, rc, 256<<10)
		if err == io.EOF {
			break
		}
		if err != nil {
			return false
		}
	}
	return checksum.Sum32() == u32(hdr[8:]) && bytes.Equal(sig.Sum(nil), hdr[12:32])
}
