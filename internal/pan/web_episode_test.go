package pan

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/config"
)

func useTestDrive(t *testing.T, h http.HandlerFunc) {
	t.Helper()
	srv := httptest.NewServer(h)
	prev := DefaultCredentials()
	SetDefaultCredentials(Credentials{})
	sharedClientsMu.Lock()
	old := sharedClients
	sharedClients = map[Provider]*quarkClient{
		ProviderQuark: NewQuarkClient(ClientOptions{BaseURL: srv.URL, HTTPClient: srv.Client()}),
	}
	sharedClientsMu.Unlock()
	t.Cleanup(func() {
		srv.Close()
		sharedClientsMu.Lock()
		sharedClients = old
		sharedClientsMu.Unlock()
		SetDefaultCredentials(prev)
	})
}

func TestPublicShareEpisodeSelection(t *testing.T) {
	var tokens, saves atomic.Int32
	useTestDrive(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/share/sharepage/token":
			tokens.Add(1)
			var body struct {
				ID string `json:"pwd_id"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || body.ID != "sample" {
				t.Error("invalid share ID from escaped HTML")
			}
			fmt.Fprint(w, `{"data":{"stoken":"test"}}`)
		case "/share/sharepage/detail":
			if r.Header.Get("Cookie") != "" {
				// The authorized listing can issue different file tokens and
				// return a different order than the public episode picker.
				fmt.Fprint(w, `{"data":{"list":[
					{"fid":"extra","file_name":"S01E01.mp4","file_type":1,"share_fid_token":"extra-key"},
					{"fid":"ten","file_name":"S01E10.mp4","file_type":1,"share_fid_token":"member-ten"},
					{"fid":"two","file_name":"S01E02.mp4","file_type":1,"share_fid_token":"member-two"}
				]}}`)
				return
			}
			fmt.Fprint(w, `{"data":{"list":[
				{"fid":"ten","file_name":"S01E10.mp4","file_type":1,"share_fid_token":"ten-key"},
				{"fid":"two","file_name":"S01E02.mp4","file_type":1,"share_fid_token":"two-key"}
			]}}`)
		case "/file/sort":
			fmt.Fprint(w, `{"data":{"list":[]}}`)
		case "/file":
			fmt.Fprint(w, `{"data":{"fid":"tmp"}}`)
		case "/share/sharepage/save":
			saves.Add(1)
			var body struct {
				IDs  []string `json:"fid_list"`
				Keys []string `json:"fid_token_list"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || len(body.IDs) != 1 || body.IDs[0] != "ten" ||
				len(body.Keys) != 1 || body.Keys[0] != "member-ten" || r.Header.Get("Cookie") == "" {
				t.Error("playback did not request the selected file with authorization")
			}
			fmt.Fprint(w, `{"data":{"save_as":{"save_as_top_fids":["saved-ten"]}}}`)
		case "/file/download":
			fmt.Fprint(w, `{"data":[{"download_url":"https://example.com/ten.mp4"}]}`)
		default:
			t.Errorf("unexpected drive request: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			t.Error("drive credential sent to resource site")
		}
		link := ProviderQuark.LoginURL() + "s/sample"
		fmt.Fprintf(w, `<h1>示例剧</h1><a href="%s">分享</a><a onclick="copy('%s')">复制</a>`, link, link)
	}))
	defer site.Close()
	s, err := OpenWebSiteContent(config.Site{Ext: site.URL})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	d, err := s.Detail(ctx, "/voddetail/1.html")
	if err != nil || len(d.Sources) != 1 || len(d.Sources[0].Episodes) != 2 {
		t.Fatalf("anonymous detail: lines=%d, token requests=%d, err=%v", len(d.Sources), tokens.Load(), err)
	}
	eps := d.Sources[0].Episodes
	if eps[0].Name != "S01E02" || eps[1].Name != "S01E10" || tokens.Load() != 1 {
		t.Fatal("expected one share, with naturally ordered files")
	}
	_, err = ResolveEpisode(ctx, eps[1].ID)
	if p, ok := AuthRequiredProvider(err); !ok || p != ProviderQuark || saves.Load() != 0 {
		t.Fatal("anonymous playback must require authorization before saving")
	}
	SetDefaultCredentials(Credentials{QuarkCookie: "session=example"})
	play, err := ResolveEpisode(ctx, eps[1].ID)
	if err != nil || saves.Load() != 1 || play.URL != "https://example.com/ten.mp4" {
		t.Fatalf("selected playback: saves=%d, err=%v", saves.Load(), err)
	}
	missing := EncodeEpisodeID(FileItem{Provider: ProviderQuark, ShareID: "sample", FileID: "gone"})
	var unavailable *QuarkPlaybackError
	if _, err := ResolveEpisode(ctx, missing); !errors.As(err, &unavailable) || saves.Load() != 1 {
		t.Fatal("a missing selection must not save another episode")
	}
}

func TestQuarkPlaybackRefusalWithValidLogin(t *testing.T) {
	var expired atomic.Bool
	useTestDrive(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/file/sort":
			if expired.Load() {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"data":{"list":[]}}`)
		case "/file":
			fmt.Fprint(w, `{"data":{"fid":"temp"}}`)
		case "/share/sharepage/token":
			fmt.Fprint(w, `{"data":{"stoken":"example"}}`)
		case "/share/sharepage/detail":
			fmt.Fprint(w, `{"data":{"list":[{"fid":"ten","file_name":"S01E10.mp4","file_type":1,"share_fid_token":"member-ten"}]}}`)
		case "/share/sharepage/save":
			http.Error(w, "forbidden", http.StatusForbidden)
		default:
			t.Errorf("unexpected endpoint: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	})
	SetDefaultCredentials(Credentials{QuarkCookie: "session=example"})
	episode := EncodeEpisodeID(FileItem{Provider: ProviderQuark, ShareID: "sample", FileID: "ten"})
	_, err := ResolveEpisode(t.Context(), episode)
	var refusal *QuarkPlaybackError
	if _, auth := AuthRequiredProvider(err); auth || !errors.As(err, &refusal) || !strings.Contains(err.Error(), "无法转存本集") {
		t.Fatal("a rejected transfer with a valid account must not trigger another login")
	}
	expired.Store(true)
	_, err = ResolveEpisode(t.Context(), episode)
	if p, auth := AuthRequiredProvider(err); !auth || p != ProviderQuark {
		t.Fatal("an expired login must still offer reauthorization")
	}
}

func TestPrivateShareIsNotAnEpisode(t *testing.T) {
	useTestDrive(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	lines, err := ExpandShares(t.Context(), []ShareRef{{Provider: ProviderQuark, ShareID: "locked"}})
	if p, ok := AuthRequiredProvider(err); !ok || p != ProviderQuark || len(lines) != 0 {
		t.Fatalf("private share: lines=%d, err=%v", len(lines), err)
	}
}

func TestPublicShareSurvivesBrokenLines(t *testing.T) {
	useTestDrive(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/share/sharepage/token" {
			fmt.Fprint(w, `{"data":{"stoken":"sample"}}`)
			return
		}
		switch r.URL.Query().Get("pwd_id") {
		case "private":
			w.WriteHeader(http.StatusUnauthorized)
		case "gone":
			w.WriteHeader(http.StatusNotFound)
		default:
			fmt.Fprint(w, `{"data":{"list":[{"file_name":"empty.mp4","file_type":1},{"fid":"real","file_name":"02.mp4","file_type":1}]}}`)
		}
	})
	refs := []ShareRef{
		{Provider: ProviderQuark, ShareID: "gone"},
		{Provider: ProviderQuark, ShareID: "private"},
		{Provider: ProviderQuark, ShareID: "public"},
	}
	lines, err := ExpandShares(t.Context(), refs)
	if err != nil || len(lines) != 1 || len(lines[0].Episodes) != 1 || lines[0].Episodes[0].Name != "02" {
		t.Fatalf("mixed shares: lines=%d, err=%v", len(lines), err)
	}
	_, err = ExpandShares(t.Context(), refs[:2])
	if _, ok := AuthRequiredProvider(err); !ok {
		t.Fatalf("expected actionable auth error, got %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = ExpandShares(ctx, refs); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled lookup: %v", err)
	}
}

func TestWebSiteMirrorSearchAndHome(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/mirror/", "/mirror/vodsearch/示例----------1---.html":
			fmt.Fprint(w, `<a href="/mirror/voddetail/42.html" title="示例剧">示例剧</a>`)
		case "/mirror/voddetail/42.html":
			if !strings.HasSuffix(r.Referer(), "/mirror/") {
				t.Error("wrong mirror referer")
			}
			fmt.Fprintf(w, `<h1>示例剧</h1><a href="%ss/locked">分享</a>`, ProviderQuark.LoginURL())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	useTestDrive(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	site := config.Site{Ext: fmt.Sprintf(`{"site":["%s/dead","%s/mirror/"]}`, srv.URL, srv.URL)}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	s, err := OpenWebSiteContent(site)
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.Search(ctx, "示例", 1)
	if err != nil || len(page.Videos) != 1 || page.Videos[0].Name != "示例剧" {
		t.Fatalf("search: %d cards, err=%v", len(page.Videos), err)
	}
	// The app opens a new session for details.
	s, err = OpenWebSiteContent(site)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Detail(ctx, string(page.Videos[0].ID))
	if _, ok := AuthRequiredProvider(err); !ok {
		t.Fatalf("detail: %v", err)
	}
	s, _, err = OpenWebSite(ctx, site)
	if err != nil {
		t.Fatal(err)
	}
	page, err = s.Home(ctx)
	if err != nil || len(page.Videos) != 1 {
		t.Fatalf("home: %d cards, err=%v", len(page.Videos), err)
	}
}
