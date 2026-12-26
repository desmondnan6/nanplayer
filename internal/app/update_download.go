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
	"sync/atomic"
	"time"
)

// maxUpdateBytes is a ceiling for one release APK, so a bad response
// cannot fill the phone.
const maxUpdateBytes int64 = 256 << 20

// ErrUpdateChecksum means the release checksum is ambiguous or does
// not match the downloaded APK.
var ErrUpdateChecksum = errors.New("update download: cannot verify APK checksum")

// ErrUpdateNotReady means the checksum file itself could not be
// fetched (network failure, or the release assets are still being
// uploaded after the tag appeared). Retrying later can succeed,
// unlike a checksum mismatch.
var ErrUpdateNotReady = errors.New("update download: checksum not available yet")

// checksumRetryDelay is the first pause between checksum fetch
// attempts; it doubles each retry. Tests set it to zero.
var checksumRetryDelay = time.Second

// updateStallTimeout bounds how long one source may go without
// delivering data (checksum response or APK bytes) before the
// download switches to the next source. Without it a hanging
// mirror held the UI at 0% for minutes: the checksum fetch alone
// retried four 15s attempts per source before switching.
var updateStallTimeout = 15 * time.Second

// ErrUpdateUnavailable means every source failed at transport level.
var ErrUpdateUnavailable = errors.New("update download: asset unavailable")

// ErrUpdateTimeout means a source stopped delivering data.
var ErrUpdateTimeout = errors.New("update download: source timed out")

var errNotAPK = errors.New("update download: not an apk")

var errUpdateUnavailable = ErrUpdateUnavailable

var errUpdateHTTP404 = errors.New("update download: HTTP 404")

// Mainland networks often cannot reach github.com directly, so the
// same Release asset is also tried through public GitHub proxies.
// The SHA256SUMS check still gates installation, so a proxy cannot
// substitute a different APK.
var mirrorPrefixes = []string{
	"https://gh-proxy.com/",
	"https://ghproxy.net/",
}

func installerVersion(rawURL, prefix, suffix string) string {
	tail, ok := strings.CutPrefix(rawURL, prefix)
	v, name, found := strings.Cut(tail, "/")
	if !ok || !found || !mobileVersion(v) || !strings.EqualFold(name, "nanplayer-v"+v+suffix) {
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

func apkSources(rawURL string) (string, string, []string) {
	sources := []string{primaryOrigin + mobilePath, backupOrigin + mobilePath, githubDownload}
	for i, prefix := range sources {
		if v := installerVersion(rawURL, prefix, ".apk"); v != "" {
			// Preserve the published filename's case (a release once
			// shipped NanPlayer-vX.apk); mirrors use the same name.
			// Mainland mirrors go last: only tried when every direct
			// source is unreachable.
			out := append([]string{}, sources[i:]...)
			for _, m := range mirrorPrefixes {
				out = append(out, m+githubDownload)
			}
			return v, path.Base(strings.TrimPrefix(rawURL, prefix)), out
		}
	}
	return "", "", nil
}

// DirectAPK reports whether the installer can handle this release URL.
func DirectAPK(rawURL string) bool {
	v, _, _ := apkSources(rawURL)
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
	v, name, sources := apkSources(rawURL)
	if v == "" {
		return errors.New("update download: refused url")
	}
	asset := v + "/" + name
	if transport == nil {
		transport = http.DefaultTransport
	}
	client := &http.Client{Transport: releaseTransport{transport}, CheckRedirect: releaseRedirect(v)}
	sources = orderSources(ctx, transport, sources)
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

// orderSources probes github.com briefly: reachable (proxy on or
// overseas) keeps direct sources first; unreachable (mainland, no
// proxy) puts the mirrors first so the download does not burn a
// long timeout on every direct source.
var probeGitHub = true

func orderSources(ctx context.Context, transport http.RoundTripper, sources []string) []string {
	var mirrors, direct []string
	for _, s := range sources {
		isMirror := false
		for _, m := range mirrorPrefixes {
			if strings.HasPrefix(s, m) {
				isMirror = true
			}
		}
		if isMirror {
			mirrors = append(mirrors, s)
		} else {
			direct = append(direct, s)
		}
	}
	if len(mirrors) == 0 || len(direct) == 0 || !probeGitHub {
		return sources
	}
	probeCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(probeCtx, http.MethodHead, "https://github.com/", nil)
	if err != nil {
		return sources
	}
	resp, err := (&http.Client{Transport: transport}).Do(req)
	if err != nil {
		return append(mirrors, direct...)
	}
	resp.Body.Close()
	return sources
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
		if len(via) > 3 || req.Response.StatusCode != http.StatusFound || u.Scheme != "https" || u.User != nil || u.Fragment != "" {
			return http.ErrUseLastResponse
		}
		file := v + "/" + path.Base(via[len(via)-1].URL.Path)
		from := via[len(via)-1].URL.String()
		switch from {
		case primaryOrigin + mobilePath + file, backupOrigin + mobilePath + file:
			location := req.Response.Header.Get("Location")
			if location == githubDownload+file {
				return nil
			}
		case githubDownload + file:
			if u.Host == "release-assets.githubusercontent.com" || u.Host == "objects.githubusercontent.com" {
				return nil
			}
		default:
			for _, m := range mirrorPrefixes {
				if from == m+githubDownload+file {
					// Proxy may serve directly (no redirect) or hop
					// to GitHub's signed CDN; both are checksum-gated.
					if u.Host == "release-assets.githubusercontent.com" || u.Host == "objects.githubusercontent.com" || strings.HasPrefix(u.String(), m) {
						return nil
					}
				}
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
	sumsURLs := []string{sums.String()}
	if base := path.Base(u.Path); base != strings.ToLower(base) {
		// Historical capitalized-asset releases paired the APK with
		// SHA256SUMS.txt; canonical releases only use SHA256SUMS.
		sumsTxt := u.JoinPath("..", "SHA256SUMS.txt")
		sumsTxt.RawQuery, sumsTxt.Fragment = "", ""
		sumsURLs = append(sumsURLs, sumsTxt.String())
	}
	want, err := fetchChecksum(ctx, client, sumsURLs, path.Base(u.Path))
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
	var timedOut atomic.Bool
	timer := time.AfterFunc(updateStallTimeout, func() {
		timedOut.Store(true)
		cancel()
	})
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
		if timedOut.Load() {
			return false, fmt.Errorf("%w: %w", errUpdateUnavailable, ErrUpdateTimeout)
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
	if progress != nil {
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
		if timedOut.Load() {
			return false, fmt.Errorf("%w: %w", errUpdateUnavailable, ErrUpdateTimeout)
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

// fetchChecksum retries transient fetch failures: on mainland
// networks github.com often needs more than a few seconds, and the
// tag (which the update check can see via jsDelivr) appears minutes
// before CI finishes uploading SHA256SUMS, so an early attempt gets
// a 404. A fetched but invalid checksum file is not retried.
func fetchChecksum(ctx context.Context, client *http.Client, rawURLs []string, name string) ([]byte, error) {
	delay := checksumRetryDelay
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(delay):
			}
			delay *= 2
		}
		attemptCtx, cancel := context.WithTimeout(ctx, updateStallTimeout)
		var sum []byte
		for _, rawURL := range rawURLs {
			sum, err = releaseChecksum(attemptCtx, client, rawURL, name)
			if err == nil || !errors.Is(err, errUpdateUnavailable) {
				break
			}
		}
		timedOut := attemptCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil
		cancel()
		if err == nil {
			return sum, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if timedOut {
			return nil, fmt.Errorf("%w: %w: %w", ErrUpdateNotReady, errUpdateUnavailable, ErrUpdateTimeout)
		}
		// Only a 404 (assets still uploading) is worth retrying on
		// the same source; any other transport failure switches to
		// the next source immediately instead of burning minutes.
		if !errors.Is(err, errUpdateHTTP404) {
			return nil, err
		}
	}
	return nil, err
}

func releaseChecksum(ctx context.Context, client *http.Client, rawURL, name string) ([]byte, error) {
	resp, err := updateAsset(ctx, client, rawURL, "text/plain, application/octet-stream")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUpdateNotReady, err)
	}
	defer resp.Body.Close()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrUpdateNotReady, errUpdateUnavailable)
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
		if len(line) <= width+2 || line[width] != ' ' || (line[width+1] != ' ' && line[width+1] != '*') || !strings.EqualFold(strings.TrimPrefix(line[width+2:], "./"), name) {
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
	if status == http.StatusNotFound {
		return fmt.Errorf("%w: %w", errUpdateUnavailable, errUpdateHTTP404)
	}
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
	reported bool
	timer    *time.Timer
	r        io.Reader
	n        int64
	total    int64
	last     int64
	fn       func(written, total int64)
}

func (p *progressReader) Read(b []byte) (int, error) {
	n, err := p.r.Read(b)
	if n > 0 {
		p.timer.Reset(updateStallTimeout)
		p.n += int64(n)
		if p.fn != nil && (!p.reported || p.n-p.last >= 256<<10 || (p.total > 0 && p.n*100/p.total != p.last*100/p.total)) {
			p.reported = true
			p.last = p.n
			p.fn(p.n, p.total)
		}
	}
	return n, err
}
