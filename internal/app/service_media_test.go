package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func TestEmbyAccountRestoreRenewAndRemove(t *testing.T) {
	a, svc := newTestService(t)
	a.Secrets = secrets.NewMemory()
	svc.secrets = a.Secrets
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/System/Info/Public":
			fmt.Fprint(w, `{"Id":"server","Version":"4.8.10.0","ServerName":"示例服务器"}`)
		case "/Users/AuthenticateByName":
			var login struct{ Username, Pw string }
			if err := json.NewDecoder(r.Body).Decode(&login); err != nil {
				t.Error(err)
				http.Error(w, "", http.StatusBadRequest)
				return
			}
			if login.Pw == "incorrect" {
				http.Error(w, "", http.StatusUnauthorized)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"AccessToken": "token-" + login.Username + "-" + login.Pw,
				"User":        map[string]string{"Id": login.Username, "Name": login.Username},
			})
		case "/Sessions/Logout":
			if r.Header.Get("X-Emby-Token") != "token-first-renewed" {
				t.Error("logout did not use the renewed token")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	ctx := context.Background()
	first, err := svc.SaveMediaServer(ctx, server.URL, "first", "initial", store.MediaServer{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := svc.SaveMediaServer(ctx, server.URL, "second", "initial", store.MediaServer{})
	if err != nil {
		t.Fatal(err)
	}
	svc = NewService(a)
	for _, row := range []store.MediaServer{first, second} {
		session, err := svc.MediaSession(row.ID)
		if err != nil || session.AccessToken != "token-"+row.Username+"-initial" || session.DeviceID != row.DeviceID {
			t.Fatalf("could not restore %s: %v", row.Username, err)
		}
	}
	if _, err := svc.SaveMediaServer(ctx, "", "", "incorrect", first); !errors.Is(err, mediaserver.ErrBadLogin) {
		t.Fatalf("bad password error = %v", err)
	}
	renewed, err := svc.SaveMediaServer(ctx, "", "", "renewed", first)
	if err != nil || renewed.ID != first.ID || renewed.DeviceID != first.DeviceID {
		t.Fatalf("renewal changed account or device: %v", err)
	}
	rows, err := svc.MediaServers()
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected two saved accounts, got %d: %v", len(rows), err)
	}
	if err := svc.RemoveMediaServer(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, found, err := a.Secrets.Get(mediaTokenKey(first)); found || err != nil {
		t.Fatalf("removed token still present: %v", err)
	}
	if _, err := svc.MediaSession(first.ID); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("removed account still resolves: %v", err)
	}
	other, err := svc.MediaSession(second.ID)
	if err != nil || other.AccessToken != "token-second-initial" {
		t.Fatalf("removing first account changed second account: %v", err)
	}
}

func TestMediaServerRejectsUnknownProductBeforeLogin(t *testing.T) {
	_, svc := newTestService(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/System/Info/Public" {
			t.Errorf("unexpected request to %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"Id":"server","ProductName":"Other Server"}`)
	}))
	defer server.Close()
	_, err := svc.SaveMediaServer(context.Background(), server.URL, "test", "test", store.MediaServer{})
	if err == nil || !strings.Contains(err.Error(), "无法识别媒体服务器") {
		t.Fatalf("product error = %v", err)
	}
}

func TestMediaServersKeepProductCredentialsAndHistorySeparate(t *testing.T) {
	a, svc := newTestService(t)
	a.Secrets = secrets.NewMemory()
	svc.secrets = a.Secrets
	server := func(t *testing.T, product mediaserver.Product, token string) *httptest.Server {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/System/Info/Public":
				_ = json.NewEncoder(w).Encode(map[string]string{
					"Id": "shared-id", "ServerName": "示例服务器", "ProductName": product.DisplayName(),
				})
			case "/Users/AuthenticateByName":
				if product == mediaserver.ProductJellyfin && !strings.HasPrefix(r.Header.Get("Authorization"), "MediaBrowser ") {
					t.Error("wrong Jellyfin authorization")
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"AccessToken": token, "User": map[string]string{"Id": "viewer", "Name": "viewer"},
				})
			default:
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(srv.Close)
		return srv
	}

	for _, product := range []mediaserver.Product{mediaserver.ProductEmby, mediaserver.ProductJellyfin} {
		srv := server(t, product, string(product)+"-fixture-token")
		if _, err := svc.SaveMediaServer(t.Context(), srv.URL, "viewer", "fixture-password", store.MediaServer{}); err != nil {
			t.Fatal(err)
		}
		h := store.History{
			Kind: store.HistoryKindMedia, SiteKey: product.StorageServerID("shared-id"),
			MediaUser: "viewer", VideoID: "movie", Name: product.DisplayName(), Position: 45, Duration: 90,
		}
		if err := a.Store.SaveHistory(h); err != nil {
			t.Fatal(err)
		}
	}
	svc = NewService(a)
	rows, err := svc.MediaServers()
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected both products to be saved: %v", err)
	}
	history, err := svc.ContinueWatching(0)
	if err != nil || len(history) != 2 {
		t.Fatalf("home should include both products: %+v, %v", history, err)
	}
	for _, h := range history {
		session, err := svc.MediaSessionForHistory(h.SiteKey, h.MediaUser)
		if err != nil || session.Product.DisplayName() != h.Name || session.AccessToken != string(session.Product)+"-fixture-token" {
			t.Fatalf("could not restore the credentials for %s: %v", h.Name, err)
		}
	}
	if err := a.Store.SetMediaServerEnabled(rows[0].ID, false); err != nil {
		t.Fatal(err)
	}
	history, err = svc.ContinueWatching(0)
	if err != nil || len(history) != 1 || history[0].SiteKey != "jellyfin:shared-id" {
		t.Fatalf("home should hide disconnected history: %+v, %v", history, err)
	}
	if _, err := svc.MediaSessionForHistory("shared-id", "viewer"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("disabled Emby should not reopen through Jellyfin: %v", err)
	}
}

func TestHomeMediaResumeUsesRecordedAccountEpisodeAndPosition(t *testing.T) {
	a, svc := newTestService(t)
	a.Secrets = secrets.NewMemory()
	svc.secrets = a.Secrets
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/System/Info/Public":
			fmt.Fprint(w, `{"Id":"server","ServerName":"示例服务器","ProductName":"Emby Server"}`)
		case "/Users/AuthenticateByName":
			var login struct{ Username string }
			if err := json.NewDecoder(r.Body).Decode(&login); err != nil {
				t.Error(err)
				http.Error(w, "", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"AccessToken": "token-" + login.Username, "User": map[string]string{"Id": login.Username},
			})
		case "/Shows/series-one/Episodes", "/Users/second/Items/episode-two":
			if r.Header.Get("X-Emby-Token") != "token-second" {
				t.Error("resumed using the wrong account")
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			if r.URL.Path == "/Shows/series-one/Episodes" {
				fmt.Fprint(w, `{"Items":[
					{"Id":"episode-one","Name":"第1集","Type":"Episode","IndexNumber":1},
					{"Id":"episode-two","Name":"第2集","Type":"Episode","IndexNumber":2}
				]}`)
			} else {
				fmt.Fprint(w, `{"Id":"episode-two","Name":"第2集","Type":"Episode",
					"MediaSources":[{"Id":"version","Container":"mp4","SupportsDirectPlay":true}]}`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	for _, name := range []string{"first", "second"} {
		if _, err := svc.SaveMediaServer(t.Context(), server.URL, name, "fixture-password", store.MediaServer{}); err != nil {
			t.Fatal(err)
		}
	}
	history := store.History{
		Kind: store.HistoryKindMedia, SiteKey: "server", MediaUser: "second", EntryKey: "series-one",
		Name: "示例剧集", Episode: "第2集", VideoID: "episode-two", Position: 43, Duration: 90,
	}
	if err := a.Store.SaveHistory(history); err != nil {
		t.Fatal(err)
	}
	rows, err := svc.ContinueWatching(0)
	if err != nil || len(rows) != 1 {
		t.Fatalf("home history = %+v, %v", rows, err)
	}
	item := rows[0]
	session, err := svc.MediaSessionForHistory(item.SiteKey, item.MediaUser)
	if err != nil || session.UserID != "second" {
		t.Fatalf("failed to restore the saved account: %v", err)
	}
	episodes, err := mediaserver.SeriesEpisodes(t.Context(), session, item.EntryKey)
	if err != nil || len(episodes) != 2 || episodes[1].ID != item.VideoID {
		t.Fatalf("saved episode is no longer in its ordered list: %+v, %v", episodes, err)
	}
	opened, pos, err := a.Playback.OpenMedia(t.Context(), session, item.VideoID)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	if pos != 43 {
		t.Fatalf("resume position = %v, want 43", pos)
	}
}
