package app

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// maxUpdateBytes is a ceiling for one release APK, so a bad response
// cannot fill the phone.
const maxUpdateBytes int64 = 256 << 20

// ErrUpdateChecksum means the release checksum is unavailable, ambiguous,
// or does not match the downloaded APK.
var ErrUpdateChecksum = errors.New("update download: cannot verify APK checksum")

var errNotAPK = errors.New("update download: not an apk")

var errUpdateUnavailable = errors.New("update download: asset unavailable")

const cnbDownload = "https://cnb.cool/arixbit/xiaomu-releases/-/releases/download/mobile-v"

func installerVersion(rawURL, prefix, suffix string) string {
	tail, ok := strings.CutPrefix(rawURL, prefix)
	v, name, found := strings.Cut(tail, "/")
	if !ok || !found || !mobileVersion(v) || name != "nanplayer-v"+v+suffix {
		return ""
	}
	return v
}

// DirectIPA recognizes the stable, versioned IPA entry points,
// including the GitHub Release asset NanPlayer actually publishes.
func DirectIPA(rawURL string) bool {
	return installerVersion(rawURL, primaryOrigin+mobilePath, ".ipa") != "" ||
		installerVersion(rawURL, backupOrigin+mobilePath, ".ipa") != "" ||
		installerVersion(rawURL, githubDownload, ".ipa") != ""
}

func apkSources(rawURL string) (string, []string) {
	sources := []string{primaryOrigin + mobilePath, backupOrigin + mobilePath, githubDownload}
	for i, prefix := range sources {
		if v := installerVersion(rawURL, prefix, ".apk"); v != "" {
			return v, sources[i:]
		}
	}
	return "", nil
}

// DirectAPK reports whether the installer can handle this release URL.
func DirectAPK(rawURL string) bool {
	v, _ := apkSources(rawURL)
	return v != ""
}

// DownloadUpdate verifies a release APK against its SHA256SUMS before
// saving it to dest. Bytes already stored for the same version and digest are
// kept when the transfer fails or is cancelled, and the next call
// continues from that offset. The request always starts at rawURL;
// redirect targets are not stored. A response that ignores Range and
// returns 200 replaces the partial file. progress may be nil; total is
// 0 when the server does not say how big the file is.
// Errors never include the request URL, which can carry a short-lived token.
func DownloadUpdate(ctx context.Context, rawURL, dest string, progress func(written, total int64)) error {
	return downloadRelease(ctx, rawURL, dest, progress, nil)
}

func downloadRelease(ctx context.Context, rawURL, dest string, progress func(written, total int64), transport http.RoundTripper) error {
	v, sources := apkSources(rawURL)
	if v == "" {
		return errors.New("update download: refused url")
	}
	asset := v + "/nanplayer-v" + v + ".apk"
	if transport == nil {
		transport = http.DefaultTransport
	}
	client := &http.Client{Transport: releaseTransport{transport}, CheckRedirect: releaseRedirect(v)}
	var err error
	for _, prefix := range sources {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// Fetch each origin's own sums. Only transport failures can switch sources.
		err = downloadFrom(ctx, prefix+asset, dest, progress, client, maxUpdateBytes, primaryOrigin+mobilePath+asset)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !errors.Is(err, errUpdateUnavailable) {
			break
		}
	}
	return err
}

// The two download domains are routers only. Reject direct responses before
// parsing checksums or interpreting APK range and resume status codes.
type releaseTransport struct{ http.RoundTripper }

func (t releaseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.RoundTripper.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	origin := req.URL.Scheme + "://" + req.URL.Host
	if (origin == "https://raw.githubusercontent.com" || origin == "https://cdn.jsdelivr.net") && resp.StatusCode != http.StatusFound {
		resp.Body.Close()
		return nil, errUpdateUnavailable
	}
	return resp, nil
}

// Follow only the exact release mapping and its upstream's signed CDN hop.
func releaseRedirect(v string) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		u := req.URL
		if len(via) > 2 || req.Response.StatusCode != http.StatusFound || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
			return http.ErrUseLastResponse
		}
		file := v + "/" + path.Base(via[0].URL.Path)
		from := via[len(via)-1].URL.String()
		switch from {
		case primaryOrigin + mobilePath + file, backupOrigin + mobilePath + file:
			location := req.Response.Header.Get("Location")
			if location == cnbDownload+file || location == githubDownload+file {
				return nil
			}
		case cnbDownload + file:
			if u.Host == "asset.cnb.cool" {
				return nil
			}
		case githubDownload + file:
			if u.Host == "release-assets.githubusercontent.com" || u.Host == "objects.githubusercontent.com" {
				return nil
			}
		}
		return http.ErrUseLastResponse
	}
}

func downloadFrom(ctx context.Context, rawURL, dest string, progress func(written, total int64), client *http.Client, maxBytes int64, mirrorID string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return errors.New("update download: refused url")
	}
	// Resolve the checksum alongside that asset before following any redirects.
	sums := u.JoinPath("..", "SHA256SUMS")
	sums.RawQuery, sums.Fragment = "", ""
	manifestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	want, err := releaseChecksum(manifestCtx, client, sums.String(), path.Base(u.Path))
	cancel()
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	part := dest + ".part"
	idPath := part + ".id"
	id := mirrorID + " " + hex.EncodeToString(want)
	offset := partialOffset(part, idPath, id, maxBytes)
	if err := os.WriteFile(idPath, []byte(id), 0o600); err != nil {
		return err
	}
	for attempt := 0; attempt < 2; attempt++ {
		retry, err := transferUpdate(ctx, client, rawURL, dest, part, idPath, offset, want, progress, maxBytes)
		if !retry {
			return err
		}
		offset = 0
	}
	os.Remove(part)
	os.Remove(idPath)
	return errors.New("update download: cannot resume")
}

// partialOffset is how much of part already belongs to id. Anything
// else is removed so a new release is not appended to an older partial.
func partialOffset(part, idPath, id string, maxBytes int64) int64 {
	body, err := os.ReadFile(idPath)
	info, stErr := os.Stat(part)
	if err != nil || stErr != nil || strings.TrimSpace(string(body)) != id || info.Size() <= 0 || info.Size() > maxBytes {
		os.Remove(part)
		os.Remove(idPath)
		return 0
	}
	return info.Size()
}

// transferUpdate writes one attempt to part. retry means the partial
// could not be continued safely and the caller should fetch the whole
// file once more. A failed or cancelled transfer keeps a non-empty
// partial; a checksum or APK-header failure removes it.
func transferUpdate(ctx context.Context, client *http.Client, rawURL, dest, part, idPath string, offset int64, want []byte, progress func(written, total int64), maxBytes int64) (retry bool, err error) {
	discardPart, discardID := true, true
	var f *os.File
	defer func() {
		if f != nil {
			f.Close()
		}
		if discardPart {
			os.Remove(part)
		}
		if discardID {
			os.Remove(idPath)
		}
	}()
	keep := func() { discardPart, discardID = false, false }

	f, err = os.OpenFile(part, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		if offset > 0 {
			keep()
		}
		return false, err
	}
	// Bound stalled requests without imposing a total APK transfer deadline.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	timer := time.AfterFunc(30*time.Second, cancel)
	defer timer.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		if offset > 0 {
			keep()
		}
		return false, errors.New("update download: refused url")
	}
	req.Header.Set("User-Agent", "xiaomu-mobile/"+Version)
	req.Header.Set("Accept", "application/vnd.android.package-archive, application/octet-stream")
	if offset > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
	}
	resp, err := client.Do(req)
	if err != nil {
		if offset > 0 {
			keep()
		}
		return false, downloadError(err)
	}
	defer resp.Body.Close()

	var total int64
	switch resp.StatusCode {
	case http.StatusRequestedRangeNotSatisfiable:
		if offset == 0 {
			return false, updateHTTPError(resp.StatusCode)
		}
		if err := f.Close(); err != nil {
			keep()
			return false, err
		}
		f = nil
		if err := commitDownloadedAPK(part, dest, want, progress, offset, offset); err == nil {
			return false, nil
		} else if errors.Is(err, ErrUpdateChecksum) || errors.Is(err, errNotAPK) {
			discardID = false
			return true, nil
		} else {
			keep()
			return false, err
		}
	case http.StatusOK:
		if resp.ContentLength > maxBytes {
			return false, errors.New("update download: file is too large")
		}
		// 200 means the body is the whole file, even if Range was sent.
		if err := f.Truncate(0); err != nil {
			keep()
			return false, err
		}
		offset = 0
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			keep()
			return false, err
		}
		if resp.ContentLength > 0 {
			total = resp.ContentLength
		}
	case http.StatusPartialContent:
		start, _, gotTotal, ok := parseByteContentRange(resp.Header.Get("Content-Range"))
		if !ok || start != offset {
			if offset > 0 {
				discardID = false
				return true, nil
			}
			return false, errors.New("update download: bad range")
		}
		if gotTotal > maxBytes {
			return false, errors.New("update download: file is too large")
		}
		total = gotTotal
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			keep()
			return false, err
		}
	default:
		if offset > 0 {
			keep()
		}
		return false, updateHTTPError(resp.StatusCode)
	}

	if offset > maxBytes {
		return false, errors.New("update download: file is too large")
	}
	if progress != nil && offset > 0 {
		progress(offset, total)
	}
	src := &progressReader{
		r:     io.LimitReader(resp.Body, maxBytes+1-offset),
		timer: timer,
		n:     offset,
		total: total,
		last:  offset,
		fn:    progress,
	}
	n, copyErr := io.Copy(f, src)
	if copyErr != nil {
		if st, stErr := f.Stat(); stErr == nil && st.Size() > 0 {
			_ = f.Sync()
			keep()
		}
		var local *os.PathError
		if errors.As(copyErr, &local) {
			return false, local
		}
		return false, errUpdateUnavailable
	}
	written := offset + n
	if written > maxBytes {
		return false, errors.New("update download: file is too large")
	}
	if err := f.Close(); err != nil {
		if written > 0 {
			keep()
		}
		return false, err
	}
	f = nil
	if ctx.Err() != nil {
		keep()
		return false, errUpdateUnavailable
	}
	if err := commitDownloadedAPK(part, dest, want, progress, written, total); err != nil {
		if !errors.Is(err, ErrUpdateChecksum) && !errors.Is(err, errNotAPK) {
			keep()
		}
		return false, err
	}
	return false, nil
}

func commitDownloadedAPK(part, dest string, want []byte, progress func(written, total int64), written, total int64) error {
	if err := apkMagic(part); err != nil {
		return err
	}
	sum, err := hashFile(part)
	if err != nil {
		return err
	}
	if !bytes.Equal(sum, want) {
		return ErrUpdateChecksum
	}
	if err := os.Rename(part, dest); err != nil {
		return err
	}
	if progress != nil {
		progress(written, total)
	}
	return nil
}

func hashFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

func parseByteContentRange(h string) (start, end, total int64, ok bool) {
	h = strings.TrimSpace(h)
	const prefix = "bytes "
	if len(h) < len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return 0, 0, 0, false
	}
	rest := strings.TrimSpace(h[len(prefix):])
	span, totalStr, found := strings.Cut(rest, "/")
	if !found || strings.TrimSpace(totalStr) == "*" {
		return 0, 0, 0, false
	}
	sStr, eStr, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, 0, false
	}
	s, err1 := strconv.ParseInt(strings.TrimSpace(sStr), 10, 64)
	e, err2 := strconv.ParseInt(strings.TrimSpace(eStr), 10, 64)
	t, err3 := strconv.ParseInt(strings.TrimSpace(totalStr), 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || s < 0 || e < s || t <= e {
		return 0, 0, 0, false
	}
	return s, e, t, true
}

func updateAsset(ctx context.Context, client *http.Client, rawURL, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, errors.New("update download: refused url")
	}
	req.Header.Set("User-Agent", "xiaomu-mobile/"+Version)
	req.Header.Set("Accept", accept)
	resp, err := client.Do(req)
	if err != nil {
		return nil, downloadError(err)
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, updateHTTPError(resp.StatusCode)
	}
	return resp, nil
}

func releaseChecksum(ctx context.Context, client *http.Client, rawURL, name string) ([]byte, error) {
	resp, err := updateAsset(ctx, client, rawURL, "text/plain, application/octet-stream")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUpdateChecksum, err)
	}
	defer resp.Body.Close()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUpdateChecksum, errUpdateUnavailable)
	}
	if len(data) > limit {
		return nil, ErrUpdateChecksum
	}
	var sum []byte
	for line := range strings.SplitSeq(string(data), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if line == "" {
			continue
		}
		// sha256sum uses two spaces (text) or space and '*' (binary).
		// Lines that are not records for this APK (comments, other
		// files, broken rows) are ignored. A record for this APK with
		// a bad or repeated digest still fails the whole check.
		const width = sha256.Size * 2
		if len(line) <= width+2 || line[width] != ' ' || (line[width+1] != ' ' && line[width+1] != '*') || line[width+2:] != name {
			continue
		}
		decoded, decErr := hex.DecodeString(line[:width])
		if decErr != nil || sum != nil {
			return nil, ErrUpdateChecksum
		}
		sum = decoded
	}
	if sum == nil {
		return nil, ErrUpdateChecksum
	}
	return sum, nil
}

// Transport errors (even nested errors) can contain signed redirect URLs.
func downloadError(err error) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		err = ue.Err
	}
	switch err.Error() {
	case "connection refused", "refused redirect", "too many redirects":
		return fmt.Errorf("%w: %s", errUpdateUnavailable, err.Error())
	}
	return errUpdateUnavailable
}

func updateHTTPError(status int) error {
	if status >= 400 {
		return fmt.Errorf("%w: HTTP %d", errUpdateUnavailable, status)
	}
	return fmt.Errorf("update download: HTTP %d", status)
}

func apkMagic(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var magic [4]byte
	if _, err := io.ReadFull(f, magic[:]); err != nil {
		return errNotAPK
	}
	if magic != [4]byte{'P', 'K', 0x03, 0x04} {
		return errNotAPK
	}
	return nil
}

type progressReader struct {
	timer *time.Timer
	r     io.Reader
	n     int64
	total int64
	last  int64
	fn    func(written, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.timer.Reset(30 * time.Second)
		p.n += int64(n)
		if p.fn != nil && (p.n-p.last >= 256<<10 || (p.total > 0 && p.n*100/p.total != p.last*100/p.total)) {
			p.last = p.n
			p.fn(p.n, p.total)
		}
	}
	return n, err
}
