package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// bumpVersion returns v with its last numeric segment incremented,
// so the tests stay valid when Version moves.
func bumpVersion(v string) string {
	parts := strings.Split(v, ".")
	n, _ := strconv.Atoi(parts[len(parts)-1])
	parts[len(parts)-1] = strconv.Itoa(n + 1)
	return strings.Join(parts, ".")
}

// releaseServer fakes the GitHub releases endpoint with made-up
// release data only. It also records the request headers.
func releaseServer(t *testing.T, status int, payload any, gotHeaders *http.Header) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotHeaders != nil {
			*gotHeaders = r.Header.Clone()
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(payload)
	}))
	t.Cleanup(server.Close)
	return server
}

func updateTestService(t *testing.T, server *httptest.Server) *Service {
	t.Helper()
	_, s := newTestService(t)
	s.updateURL = server.URL + "/repos/arixbit/xiaomu-mobile/releases"
	return s
}

func TestCheckUpdateHasUpdate(t *testing.T) {
	t.Run("APK only", func(t *testing.T) { checkUpdateHasUpdate(t, false) })
	t.Run("APK and IPA", func(t *testing.T) { checkUpdateHasUpdate(t, true) })
}

func checkUpdateHasUpdate(t *testing.T, withIPA bool) {
	t.Helper()
	latest := bumpVersion(Version)
	assets := []map[string]any{
		{"name": "nanplayer-v" + latest + ".ipa", "browser_download_url": "https://example.com/dl/xiaomu-" + latest + ".ipa"},
		{"name": "nanplayer-v" + latest + ".apk", "browser_download_url": githubDownload + latest + "/nanplayer-v" + latest + ".apk"},
		{"name": "SHA256SUMS", "browser_download_url": "https://example.com/dl/SHA256SUMS"},
	}
	if !withIPA {
		assets = assets[1:]
	}
	var headers http.Header
	server := releaseServer(t, http.StatusOK, []map[string]any{{"tag_name": "v" + Version}, {
		"tag_name": "v" + bumpVersion(latest), "draft": true,
	}, {"tag_name": "v9.9.9-dev"}, {
		"tag_name":   "v" + latest,
		"prerelease": true,
		"name":       "小幕 v" + latest,
		"body":       "修了几个问题。",
		"html_url":   "https://example.com/releases/v" + latest,
		"assets":     assets,
	}}, &headers)
	s := updateTestService(t, server)

	info, err := s.CheckUpdate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasUpdate {
		t.Fatalf("HasUpdate = false, want true (latest %s, current %s)", latest, Version)
	}
	if info.LatestVersion != latest {
		t.Fatalf("LatestVersion = %q, want %q", info.LatestVersion, latest)
	}
	if info.Notes != "修了几个问题。" {
		t.Fatalf("Notes = %q", info.Notes)
	}
	if info.DownloadURL != githubDownload+latest+"/nanplayer-v"+latest+".apk" {
		t.Fatalf("DownloadURL = %q, want the APK asset", info.DownloadURL)
	}
	if info.ReleaseURL != githubReleases+"/tag/v"+latest {
		t.Fatalf("ReleaseURL = %q", info.ReleaseURL)
	}
	if got := headers.Get("Accept"); got != "application/vnd.github+json" {
		t.Fatalf("Accept header = %q", got)
	}
	if got := headers.Get("User-Agent"); got != "xiaomu-mobile/"+Version {
		t.Fatalf("User-Agent header = %q", got)
	}
}

func TestCheckUpdateNoAPKAssetFallsBackToReleasePage(t *testing.T) {
	latest := bumpVersion(Version)
	server := releaseServer(t, http.StatusOK, []map[string]any{{
		"tag_name": "v" + latest,
		"html_url": "https://example.com/releases/v" + latest,
		"assets":   []map[string]any{},
	}}, nil)
	s := updateTestService(t, server)

	info, err := s.CheckUpdate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !info.HasUpdate || info.HasPackage || info.DownloadURL != info.ReleaseURL {
		t.Fatalf("info = %+v, want HasUpdate with DownloadURL = release page", info)
	}
}

func TestAvailableUpdateByPlatform(t *testing.T) {
	var releases []ghRelease
	if err := json.Unmarshal([]byte(`[
		{"tag_name":"v99.3.0","assets":[{"name":"xiaomu.ipa","browser_download_url":""}]},
		{"tag_name":"v99.2.0","html_url":"https://example.com/new","assets":[
			{"name":"xiaomu.APK","browser_download_url":"https://example.com/new.apk"}]},
		{"tag_name":"v99.1.0","html_url":"https://example.com/both","assets":[
			{"name":"xiaomu.apk","browser_download_url":"https://example.com/both.apk"},
			{"name":"xiaomu.ipa","browser_download_url":"https://example.com/both.ipa"}]}
	]`), &releases); err != nil {
		t.Fatal(err)
	}
	android := availableUpdate(releases, "android", UpdateInfo{})
	if !android.HasPackage || android.LatestVersion != "99.2.0" || android.DownloadURL != githubReleases+"/tag/v99.2.0" {
		t.Fatalf("expected newest Android package, got %+v", android)
	}
	ios := availableUpdate(releases, "ios", UpdateInfo{})
	if !ios.HasPackage || ios.LatestVersion != "99.1.0" || ios.ReleaseURL != githubReleases+"/tag/v99.1.0" || ios.DownloadURL != ios.ReleaseURL {
		t.Fatalf("expected newest release containing an IPA, got %+v", ios)
	}
	if info := availableUpdate(releases[:2], "ios", UpdateInfo{}); info.HasPackage {
		t.Fatalf("APK or missing download URL should not advertise an IPA: %+v", info)
	}
}

func TestCheckUpdateUpToDate(t *testing.T) {
	server := releaseServer(t, http.StatusOK, []map[string]any{{
		"tag_name": "v" + Version,
		"html_url": "https://example.com/releases/v" + Version,
		"assets": []map[string]any{
			{"name": "xiaomu.apk", "browser_download_url": "https://example.com/dl/xiaomu.apk"},
		},
	}}, nil)
	s := updateTestService(t, server)

	info, err := s.CheckUpdate(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if info.HasUpdate {
		t.Fatalf("HasUpdate = true for the running version %s", Version)
	}
	if info.LatestVersion != Version {
		t.Fatalf("LatestVersion = %q, want %q", info.LatestVersion, Version)
	}
}

func TestCheckUpdateFailure(t *testing.T) {
	t.Run("http 500", func(t *testing.T) {
		server := releaseServer(t, http.StatusInternalServerError, nil, nil)
		s := updateTestService(t, server)
		if _, err := s.CheckUpdate(context.Background()); err == nil {
			t.Fatal("want error on HTTP 500")
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
		url := server.URL
		server.Close() // nothing listens there anymore
		_, s := newTestService(t)
		s.updateURL = url
		if _, err := s.CheckUpdate(context.Background()); err == nil {
			t.Fatal("want error when the endpoint is unreachable")
		}
	})
	t.Run("bad json", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("not json"))
		}))
		t.Cleanup(server.Close)
		s := updateTestService(t, server)
		if _, err := s.CheckUpdate(context.Background()); err == nil {
			t.Fatal("want error on malformed JSON")
		}
	})
}

func TestCompareVersions(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"0.0.2", "0.0.1", 1},
		{"0.0.1", "0.0.1", 0},
		{"0.0.1", "0.0.2", -1},
		{"0.1", "0.0.9", 1},
		{"1.0.0", "0.9.9", 1},
		{"0.0", "0.0.0", 0},
		{"", "0.0.1", -1},
	}
	for _, tc := range cases {
		if got := compareVersions(tc.a, tc.b); got != tc.want {
			t.Errorf("compareVersions(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func manifestFixture(v string) string {
	return fmt.Sprintf(`{"version":"%[1]s","notes":"stable","assets":[
        {"name":"nanplayer-v%[1]s.apk","url":"https://raw.githubusercontent.com/xu619231923-hash/nanplayer/main/mobile/v%[1]s/nanplayer-v%[1]s.apk"},
        {"name":"nanplayer-v%[1]s.ipa","url":"https://raw.githubusercontent.com/xu619231923-hash/nanplayer/main/mobile/v%[1]s/nanplayer-v%[1]s.ipa"},
        {"name":"SHA256SUMS","url":"https://raw.githubusercontent.com/xu619231923-hash/nanplayer/main/mobile/v%[1]s/SHA256SUMS"}]}`, v)
}

func TestManifestValidation(t *testing.T) {
	for _, v := range []string{"0.0.1", "v99.1.2", "99.1", "99.01.2", "99.1.2-beta", "99.1.2.3"} {
		var m downloadManifest
		if json.Unmarshal([]byte(manifestFixture(v)), &m) != nil || m.update(primaryOrigin, "ios").HasPackage {
			t.Errorf("accepted %s", v)
		}
	}
	for name, mutate := range map[string]func(*downloadManifest){
		"missing":   func(m *downloadManifest) { m.Assets = m.Assets[:2] },
		"extra":     func(m *downloadManifest) { m.Assets = append(m.Assets, m.Assets[0]) },
		"duplicate": func(m *downloadManifest) { m.Assets[0] = m.Assets[1] },
		"signed":    func(m *downloadManifest) { m.Assets[1].URL += "?sig=private" },
		"backup": func(m *downloadManifest) {
			m.Assets[2].URL = strings.Replace(m.Assets[2].URL, primaryOrigin, backupOrigin, 1)
		},
		"wrong version": func(m *downloadManifest) { m.Assets[0].URL = strings.Replace(m.Assets[0].URL, Version, "0.0.1", 1) },
		"wrong name":    func(m *downloadManifest) { m.Assets[0].Name = "other.apk" },
	} {
		var m downloadManifest
		if err := json.Unmarshal([]byte(manifestFixture(Version)), &m); err != nil {
			t.Fatal(err)
		}
		mutate(&m)
		if m.update(primaryOrigin, "android").HasPackage {
			t.Error(name)
		}
	}
}

func TestManifestSelection(t *testing.T) {
	v := bumpVersion(Version)
	next := bumpVersion(v)
	stable := manifestFixture(v)
	official := fmt.Sprintf(`[{"tag_name":"v%[1]s","body":"official","assets":[
        {"name":"nanplayer-v%[1]s.apk","browser_download_url":"https://github.com/xu619231923-hash/nanplayer/releases/download/v%[1]s/nanplayer-v%[1]s.apk"},
        {"name":"nanplayer-v%[1]s.ipa","browser_download_url":"https://github.com/xu619231923-hash/nanplayer/releases/download/v%[1]s/nanplayer-v%[1]s.ipa"}]}]`, v)
	sameBeta := strings.Replace(official, `"body"`, `"prerelease":true,"body"`, 1)
	beta := fmt.Sprintf(`[{"tag_name":"v%[1]s","prerelease":true,"assets":[{"name":"nanplayer-v%[1]s.apk","browser_download_url":"https://github.com/xu619231923-hash/nanplayer/releases/download/v%[1]s/nanplayer-v%[1]s.apk"}]},`, next) + official[1:]
	apk := "/mobile/v" + v + "/nanplayer-v" + v + ".apk"
	ipa := "/mobile/v" + v + "/nanplayer-v" + v + ".ipa"
	for _, tc := range []struct {
		name, platform, primary, backup, github, want, notes string
	}{
		{"same beta android", "android", stable, "", sameBeta, githubDownload + v + "/nanplayer-v" + v + ".apk", "official"},
		{"same beta ios", "ios", stable, "", sameBeta, githubReleases + "/tag/v" + v, "official"},
		{"primary", "android", stable, "", official, primaryOrigin + apk, "official"},
		{"ios", "ios", stable, "", official, primaryOrigin + ipa, "official"},
		{"offline", "ios", "", stable, "", backupOrigin + ipa, "stable"},
		{"duplicate", "android", strings.Replace(stable, `"version"`, `"version":"0.0.1","version"`, 1), stable, official, backupOrigin + apk, "official"},
		{"duplicate asset field", "ios", strings.Replace(stable, `"url"`, `"url":"bad","u\u0072l"`, 1), stable, official, backupOrigin + ipa, "official"},
		{"case", "ios", strings.Replace(stable, `"name"`, `"Name"`, 1), stable, official, backupOrigin + ipa, "official"},
		{"unknown", "ios", strings.Replace(stable, `"notes"`, `"extra"`, 1), stable, official, backupOrigin + ipa, "official"},
		{"nested", "ios", strings.Replace(stable, `"name"`, `"extra":[[[{}]]],"name"`, 1), stable, official, backupOrigin + ipa, "official"},
		{"null", "ios", strings.Replace(stable, `"stable"`, `null`, 1), stable, official, backupOrigin + ipa, "official"},
		{"bad utf8", "ios", strings.Replace(stable, "stable", "\xff", 1), stable, official, backupOrigin + ipa, "official"},
		{"bad surrogate", "ios", strings.Replace(stable, "stable", `\ud800`, 1), stable, official, backupOrigin + ipa, "official"},
		{"invalid", "android", stable + "{}", stable, official, backupOrigin + apk, "official"},
		{"stale", "android", manifestFixture("0.0.1"), stable, official, backupOrigin + apk, "official"},
		{"oversized", "ios", stable + strings.Repeat(" ", (64<<10)-len(stable)+1), stable, official, backupOrigin + ipa, "official"},
		{"beta", "android", stable, "", beta, githubDownload + next + "/nanplayer-v" + next + ".apk", ""},
		{"other platform beta", "ios", stable, "", beta, primaryOrigin + ipa, "official"},
		{"manual", "ios", "bad", "bad", official, githubReleases + "/tag/v" + v, "official"},
		{"github", "android", "bad", "bad", beta, githubDownload + next + "/nanplayer-v" + next + ".apk", ""},
		{"empty", "android", stable, "", "[]", "", ""},
		{"draft", "android", stable, "", `[{"draft":true,"tag_name":"v99.1.0"}]`, "", ""},
		{"all offline", "android", "", "", "", "", ""},
		{"jsdelivr fallback", "android", "bad", "bad", "", githubDownload + v + "/nanplayer-v" + v + ".apk", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			urls := []string{primaryOrigin + manifestPath, backupOrigin + manifestPath, updateLatestURL}
			bodies := []string{tc.primary, tc.backup, tc.github}
			if tc.primary == stable {
				urls = append(urls[:1], urls[2])
				bodies = append(bodies[:1], tc.github)
			}
			if tc.github == "" && tc.name != "offline" {
				// GitHub API unreachable: jsDelivr tag list is the fallback.
				urls = append(urls, jsdelivrVersionsURL)
				body := ""
				if tc.name == "jsdelivr fallback" {
					body = `{"versions":[{"version":"` + v + `"}]}`
				}
				bodies = append(bodies, body)
			}
			transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if len(urls) == 0 || r.URL.String() != urls[0] || r.Method != "GET" {
					t.Fatal("unexpected update request")
				}
				code := 200
				if bodies[0] == "" {
					code = 503
				}
				resp := &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(bodies[0]))}
				urls, bodies = urls[1:], bodies[1:]
				return resp, nil
			})
			info, err := checkUpdate(context.Background(), tc.platform, transport)
			if len(urls) != 0 || (err != nil) != (tc.name == "all offline") || info.DownloadURL != tc.want || info.Notes != tc.notes || info.HasUpdate != (tc.want != "") || info.HasPackage != info.HasUpdate || (info.HasUpdate && info.ReleaseURL != githubReleases+"/tag/v"+info.LatestVersion) {
				t.Fatalf("info=%+v err=%v remaining=%d", info, err, len(urls))
			}
		})
	}
}

func TestManifestShortWaitAndCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == backupOrigin+manifestPath {
			t.Fatal("current primary should skip backup")
		}
		if r.URL.String() == primaryOrigin+manifestPath {
			current := strings.Replace(manifestFixture(Version), `"notes":"stable",`, "", 1)
			current += strings.Repeat(" ", (64<<10)-len(current))
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(current))}, nil
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	info, err := checkUpdate(ctx, "ios", transport)
	if err != nil || info.LatestVersion != Version || info.HasUpdate {
		t.Fatalf("slow GitHub: %+v err=%v", info, err)
	}
	stop := roundTripFunc(func(r *http.Request) (*http.Response, error) { cancel(); return nil, ctx.Err() })
	if _, err := checkUpdate(ctx, "ios", stop); err != context.Canceled {
		t.Fatalf("cancellation: %v", err)
	}
}
