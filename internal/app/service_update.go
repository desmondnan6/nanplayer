// NanPlayer publishes releases on GitHub (xu619231923-hash/nanplayer).
package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Version is the app version. mygo.json's version field is the
// build manifest's copy; keep the two in step when releasing.
const Version = "0.2.15"

// The releases list includes published prereleases used to distribute betas.
const updateLatestURL = "https://api.github.com/repos/xu619231923-hash/nanplayer/releases?per_page=20"

const (
	primaryOrigin  = "https://raw.githubusercontent.com/xu619231923-hash/nanplayer/main"
	backupOrigin   = "https://cdn.jsdelivr.net/gh/xu619231923-hash/nanplayer@main"
	manifestPath   = "/mobile/stable/downloads.json"
	mobilePath     = "/mobile/v"
	githubReleases = "https://github.com/xu619231923-hash/nanplayer/releases"
	githubDownload = githubReleases + "/download/v"
)

// UpdateInfo is the result of a CheckUpdate call.
type UpdateInfo struct {
	HasUpdate     bool
	HasPackage    bool   // release includes an installer for this platform
	LatestVersion string // release tag without the leading "v"
	Notes         string // release body, may be empty
	DownloadURL   string // direct installer link or manual release page
	ReleaseURL    string // release page
}

type ghRelease struct {
	TagName    string         `json:"tag_name"`
	Draft      bool           `json:"draft"`
	Prerelease bool           `json:"prerelease"`
	Body       string         `json:"body"`
	Assets     []releaseAsset `json:"assets"`
}

type releaseAsset struct {
	Name               string `json:"name"`
	BrowserDownloadURL string `json:"browser_download_url"`
}

type downloadManifest struct {
	Version string `json:"version"`
	Notes   string `json:"notes"`
	Assets  []struct {
		Name string `json:"name"`
		URL  string `json:"url"`
	} `json:"assets"`
}

// encoding/json accepts duplicate and case-insensitive keys and replaces
// malformed Unicode. Apply the stricter contract only to our stable manifest.
func (m *downloadManifest) UnmarshalJSON(data []byte) error {
	if !validManifestValue(json.NewDecoder(bytes.NewReader(data)), 0) {
		return fmt.Errorf("invalid download manifest")
	}
	type manifest downloadManifest
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode((*manifest)(m))
}

func validManifestValue(dec *json.Decoder, depth int) bool {
	token, err := dec.Token()
	if err != nil {
		return false
	}
	if s, ok := token.(string); ok {
		return !strings.ContainsRune(s, utf8.RuneError)
	}
	// Root object, assets array, asset object. Each has at most three entries.
	if depth >= 3 || (token != json.Delim('{') && token != json.Delim('[')) {
		return false
	}
	seen := make(map[string]bool)
	for i := 0; dec.More(); i++ {
		if i == 3 {
			return false
		}
		if token == json.Delim('{') {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz") != "" || seen[name] {
				return false
			}
			seen[name] = true
		}
		if !validManifestValue(dec, depth+1) {
			return false
		}
	}
	_, err = dec.Token()
	return err == nil
}

func (s *Service) CheckUpdate(ctx context.Context) (UpdateInfo, error) {
	if s.updateURL != "" {
		return checkGitHub(ctx, s.updateURL, runtime.GOOS, UpdateInfo{}, nil)
	}
	return checkUpdate(ctx, runtime.GOOS, nil)
}

func checkUpdate(ctx context.Context, platform string, transport http.RoundTripper) (UpdateInfo, error) {
	var stable UpdateInfo
	for _, origin := range []string{primaryOrigin, backupOrigin} {
		if ctx.Err() != nil {
			return UpdateInfo{}, ctx.Err()
		}
		var manifest downloadManifest
		if fetchUpdateJSON(ctx, transport, origin+manifestPath, "application/json", 2*time.Second, 64<<10, &manifest) == nil {
			stable = manifest.update(origin, platform)
			if stable.HasPackage {
				break
			}
		}
	}
	info, err := checkGitHub(ctx, updateLatestURL, platform, stable, transport)
	if err == nil {
		return info, nil
	}
	// api.github.com is often unreachable from mainland networks
	// while jsDelivr's GitHub mirror answers; fall back to its tag
	// list so the check still reports the latest version (the
	// installer link is the standard Release asset URL).
	if fallback, ferr := checkJsdelivr(ctx, platform, transport); ferr == nil {
		return fallback, nil
	}
	return info, err
}

const jsdelivrVersionsURL = "https://data.jsdelivr.com/v1/packages/gh/xu619231923-hash/nanplayer"

func checkJsdelivr(ctx context.Context, platform string, transport http.RoundTripper) (UpdateInfo, error) {
	var payload struct {
		Versions []struct {
			Version string `json:"version"`
		} `json:"versions"`
	}
	if err := fetchUpdateJSON(ctx, transport, jsdelivrVersionsURL, "application/json", 8*time.Second, 256<<10, &payload); err != nil {
		return UpdateInfo{}, err
	}
	latest := ""
	for _, v := range payload.Versions {
		if numericReleaseVersion(v.Version) && compareVersions(v.Version, latest) > 0 {
			latest = v.Version
		}
	}
	if latest == "" {
		return UpdateInfo{}, fmt.Errorf("update check: no versions")
	}
	asset := "nanplayer-v" + latest + ".apk"
	if platform == "ios" {
		asset = "nanplayer-v" + latest + ".ipa"
	}
	return UpdateInfo{
		HasUpdate:     compareVersions(latest, Version) > 0,
		HasPackage:    true,
		LatestVersion: latest,
		DownloadURL:   githubDownload + latest + "/" + asset,
		ReleaseURL:    githubReleases + "/tag/v" + latest,
	}, nil
}

// GitHub remains authoritative for withdrawals and platform-specific betas.
// Keep the entire check within the previous 4 + 11 second budget.
func checkGitHub(ctx context.Context, endpoint, platform string, stable UpdateInfo, transport http.RoundTripper) (UpdateInfo, error) {
	if ctx.Err() != nil {
		return UpdateInfo{}, ctx.Err()
	}
	timeout := 11 * time.Second
	if stable.HasPackage {
		timeout = 2 * time.Second
	}
	var releases []ghRelease
	err := fetchUpdateJSON(ctx, transport, endpoint, "application/vnd.github+json", timeout, 4<<20, &releases)
	if ctx.Err() != nil {
		return UpdateInfo{}, ctx.Err()
	}
	if err != nil {
		if stable.HasPackage {
			return stable, nil
		}
		return UpdateInfo{}, err
	}
	return availableUpdate(releases, platform, stable), nil
}

func fetchUpdateJSON(ctx context.Context, transport http.RoundTripper, endpoint, accept string, timeout time.Duration, limit int64, dst any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("update check: invalid endpoint")
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", "xiaomu-mobile/"+Version)
	client := &http.Client{Transport: transport, Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("update check: request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("update check: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit || json.Unmarshal(data, dst) != nil {
		return fmt.Errorf("update check: invalid response")
	}
	return nil
}

func mobileVersion(version string) bool {
	if strings.Count(version, ".") != 2 || !numericReleaseVersion(version) {
		return false
	}
	for part := range strings.SplitSeq(version, ".") {
		if len(part) > 1 && part[0] == '0' {
			return false
		}
	}
	return true
}

func (m downloadManifest) update(origin, platform string) UpdateInfo {
	v := m.Version
	if !mobileVersion(v) || compareVersions(v, Version) < 0 || len(m.Assets) != 3 {
		return UpdateInfo{}
	}
	dir := mobilePath + v + "/"
	apk, ipa := "nanplayer-v"+v+".apk", "nanplayer-v"+v+".ipa"
	missing := map[string]bool{apk: true, ipa: true, "SHA256SUMS": true}
	for _, a := range m.Assets {
		if !missing[a.Name] || a.URL != primaryOrigin+dir+a.Name {
			return UpdateInfo{}
		}
		delete(missing, a.Name)
	}
	name := apk
	if platform == "ios" {
		name = ipa
	}
	return UpdateInfo{HasUpdate: compareVersions(v, Version) > 0, HasPackage: true, LatestVersion: v,
		Notes: m.Notes, ReleaseURL: githubReleases + "/tag/v" + v, DownloadURL: origin + dir + name}
}

// A newer release for just one platform must not hide an available
// update for the other. Keep the release page as a manual fallback.
func availableUpdate(releases []ghRelease, platform string, stable UpdateInfo) UpdateInfo {
	suffix := ".apk"
	if platform == "ios" {
		suffix = ".ipa"
	}
	var latest, available UpdateInfo
	for _, rel := range releases {
		version := strings.TrimPrefix(strings.TrimSpace(rel.TagName), "v")
		if rel.Draft || !numericReleaseVersion(version) {
			continue
		}
		page := githubReleases + "/tag/" + strings.TrimSpace(rel.TagName)
		info := UpdateInfo{
			HasUpdate:     compareVersions(version, Version) > 0,
			LatestVersion: version,
			Notes:         rel.Body,
			DownloadURL:   page,
			ReleaseURL:    page,
		}
		for _, a := range rel.Assets {
			if a.BrowserDownloadURL == "" {
				continue
			}
			name := strings.ToLower(a.Name)
			// Nonstandard historical assets still have the manual release page.
			if platform != "ios" && strings.EqualFold(a.Name, "nanplayer-v"+version+".apk") && installerVersion(a.BrowserDownloadURL, githubDownload, ".apk") == version {
				info.DownloadURL = a.BrowserDownloadURL
			}
			if strings.HasSuffix(name, suffix) {
				info.HasPackage = true
			}
		}
		if !rel.Prerelease && info.HasPackage && stable.HasPackage && version == stable.LatestVersion {
			info.DownloadURL = stable.DownloadURL
			info.ReleaseURL = stable.ReleaseURL
			if info.Notes == "" {
				info.Notes = stable.Notes
			}
		}
		if latest.LatestVersion == "" || compareVersions(version, latest.LatestVersion) > 0 {
			latest = info
		}
		if info.HasUpdate && info.HasPackage && compareVersions(version, available.LatestVersion) > 0 {
			available = info
		}
	}
	if available.HasUpdate {
		return available
	}
	return latest
}

func numericReleaseVersion(version string) bool {
	parts := strings.Split(version, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return false
	}
	for _, part := range parts {
		if strings.Trim(part, "0123456789") != "" {
			return false
		}
		if _, err := strconv.Atoi(part); err != nil {
			return false
		}
	}
	return true
}

// compareVersions compares dotted numeric versions ("0.0.2" vs
// "0.0.1"); missing or non-numeric segments count as 0. Returns
// -1, 0 or 1.
func compareVersions(a, b string) int {
	as := strings.Split(a, ".")
	bs := strings.Split(b, ".")
	for i := 0; i < len(as) || i < len(bs); i++ {
		av, bv := 0, 0
		if i < len(as) {
			av, _ = strconv.Atoi(strings.TrimSpace(as[i]))
		}
		if i < len(bs) {
			bv, _ = strconv.Atoi(strings.TrimSpace(bs[i]))
		}
		if av != bv {
			if av < bv {
				return -1
			}
			return 1
		}
	}
	return 0
}
