package jarspider_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/importer"
	"github.com/arixbit/xiaomu-mobile/internal/jarspider"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/playback"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

type journeyTrace struct {
	created, destroyed atomic.Int32
	paths              sync.Map
}

type journeyBridge struct {
	trace   *journeyTrace
	key, ep string
}

func (b *journeyBridge) Create(path, spec, ext string) (string, error) {
	var site struct{ API, Key string }
	if json.Unmarshal([]byte(spec), &site) != nil ||
		(site.Key != "a" && site.Key != "b") ||
		site.API != strings.ToUpper(site.Key) || ext != "fixture-"+site.Key {
		return "", errors.New("unexpected site initialization")
	}
	b.key = site.Key
	b.trace.paths.Store(site.Key, path)
	b.trace.created.Add(1)
	return site.Key, nil
}

func (b *journeyBridge) Call(handle, method, raw string) (string, error) {
	if handle != b.key {
		return "", errors.New("wrong handle")
	}
	var args struct {
		Flag, ID, Key string
		VipFlags      []string
		Params        map[string]string
		Headers       map[string]string
	}
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		return "", err
	}
	switch method {
	case "search":
		if args.Key == "示例" {
			return `{"list":[{"vod_id":"video","vod_name":"示例"}]}`, nil
		}
	case "detail":
		return `{"list":[{"vod_id":"video","vod_name":"示例","vod_play_from":"线路","vod_play_url":"第一集$ep1#第二集$ep2"}]}`, nil
	case "player":
		if args.Flag == "线路" && len(args.VipFlags) == 1 && args.VipFlags[0] == "vip" &&
			(args.ID == "ep1" || args.ID == "ep2") {
			b.ep = args.ID
			return fmt.Sprintf(`{"url":"proxy://do=list&ep=%s"}`, b.ep), nil
		}
	case "proxy":
		if b.ep != "" && args.Params["ep"] == b.ep {
			switch args.Params["do"] {
			case "list":
				return spiderReply(200, "application/vnd.apple.mpegurl",
					"#EXTM3U\nproxy://do=part&ep="+b.ep+"\n#EXT-X-ENDLIST")
			case "part":
				if args.Headers["Range"] == "bytes=0-2" {
					return spiderReply(206, "video/mp2t", b.ep)
				}
			}
		}
	}
	// The fixture has no categories or home feed.
	return "", errors.New("unexpected spider operation")
}

func spiderReply(status int, mime, body string) (string, error) {
	headers := map[string]string{}
	if status == http.StatusPartialContent {
		headers["Content-Range"] = "bytes 0-2/3"
	}
	raw, err := json.Marshal(struct {
		Status  int
		Mime    string
		Headers map[string]string
		Body    []byte
	}{status, mime, headers, []byte(body)})
	return string(raw), err
}

func (b *journeyBridge) Destroy(string) error {
	b.trace.destroyed.Add(1)
	return nil
}

func TestAcceptanceJarEpisodeLifecycle(t *testing.T) {
	trace := &journeyTrace{}
	assets, v1, v2 := jarspider.AcceptanceFixture(t, func() (jarspider.Bridge, error) {
		return &journeyBridge{trace: trace}, nil
	})
	var data atomic.Value
	data.Store(v1)
	var downloads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/box/config.json":
			fmt.Fprint(w, `{"spider":"./shared.jar","flags":["vip"],"parses":[{"name":"fixture","type":1,"url":"../parser?url="}],
				"sites":[{"key":"a","type":3,"api":"csp_A","ext":"fixture-a"},
				{"key":"b","type":3,"api":"csp_B","ext":"fixture-b","jar":"../mirror.jar"},
				{"key":"off","type":3,"api":"csp_Off","searchable":0},
				{"key":"cms","type":1,"api":"../cms"}]}`)
		case "/box/shared.jar", "/mirror.jar":
			downloads.Add(1)
			_, _ = w.Write(data.Load().([]byte))
		case "/cms":
			if r.URL.Query().Get("wd") != "示例" {
				t.Error("search requested CMS categories")
			}
			fmt.Fprint(w, `{"list":[{"vod_id":"cms","vod_name":"示例"}]}`)
		default:
			t.Error("unexpected fixture endpoint")
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "journey.db")
	keys := secrets.NewMemory()
	openStore := func() *store.Store {
		t.Helper()
		st, err := store.OpenWithSecrets(dbPath, keys)
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := openStore()
	if _, err := importer.Import(ctx, st, srv.URL+"/box/config.json", importer.Options{SetCurrent: true}); err != nil {
		st.Close()
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	st = openStore()
	defer st.Close()
	id, entries, err := importer.CurrentEntries(st)
	if err != nil || len(entries) != 4 {
		t.Fatalf("restore entries: %v", err)
	}
	a, b := entries[0], entries[1]
	if a.Site.Jar != srv.URL+"/box/shared.jar" || b.Site.Jar != srv.URL+"/mirror.jar" ||
		len(a.Config.Parsers) != 1 || a.Config.Parsers[0].URL != srv.URL+"/parser?url=" {
		t.Fatal("relative JAR or parser reference lost on reopen")
	}
	scan := func(platform string, wantA, wantB library.Class) {
		t.Helper()
		results := map[string]library.Class{}
		err := library.ScanEntries(ctx, id, platform, entries, library.Options{
			Assets: assets, Query: "示例", Interactive: true,
		}, func(r library.SiteResult) {
			if _, exists := results[r.Entry.Site.Key]; exists || r.Entry.Site.Key == "off" {
				t.Error("unexpected duplicate or search-disabled site")
			}
			results[r.Entry.Site.Key] = library.ClassNone
			if r.Failure != nil {
				results[r.Entry.Site.Key] = r.Failure.Class
			} else if len(r.Page.Videos) != 1 {
				t.Error("missing video")
			}
			if r.Total != 3 {
				t.Error("search-disabled site participated")
			}
		})
		aResult, hasA := results["a"]
		bResult, hasB := results["b"]
		cmsResult, hasCMS := results["cms"]
		if err != nil || len(results) != 3 || !hasA || !hasB || !hasCMS ||
			aResult != wantA || bResult != wantB || cmsResult != library.ClassNone {
			t.Fatalf("unexpected %s scan: %v %v", platform, results, err)
		}
	}
	scan("ios", library.ClassPlatform, library.ClassPlatform)
	scan("android", library.ClassAuth, library.ClassAuth)
	if downloads.Load() != 0 || trace.created.Load() != 0 {
		t.Fatal("native work or downloads before consent")
	}
	prepare := func(ref string) string {
		t.Helper()
		digest, err := jarspider.Prepare(ctx, ref, assets)
		if err != nil {
			t.Fatal(err)
		}
		return digest
	}
	first := prepare(a.Site.Jar)
	if err := jarspider.Trust(a.Site.Jar, first, assets); err != nil {
		t.Fatal(err)
	}
	if prepare(b.Site.Jar) != first || !jarspider.Trusted(b.Site.Jar, assets) {
		t.Fatal("identical package did not share approval")
	}
	scan("android", library.ClassNone, library.ClassNone)
	pathA, okA := trace.paths.Load("a")
	pathB, okB := trace.paths.Load("b")
	if !okA || !okB || pathA != pathB {
		t.Fatal("same package opened from different cache files")
	}
	if _, err := library.DetailSite(ctx, id, "ios", a, "video", assets); library.Classify(err) != library.ClassPlatform {
		t.Fatal("trusted JAR not gated on iOS detail")
	}
	detail, err := library.DetailSite(ctx, id, "android", a, "video", assets)
	if err != nil || len(detail.Sources) != 1 || len(detail.Sources[0].Episodes) != 2 {
		t.Fatalf("read JAR detail: %v", err)
	}
	pb := playback.New(st, "")
	defer pb.Close()
	client := &http.Client{Timeout: 3 * time.Second}
	fetch := func(address string, media bool, wantStatus int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, "GET", address, nil)
		if err != nil {
			t.Fatal(err)
		}
		if media {
			req.Header.Set("Range", "bytes=0-2")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil || resp.StatusCode != wantStatus {
			t.Fatalf("proxy status=%d, want=%d: %v", resp.StatusCode, wantStatus, err)
		}
		if media && wantStatus == http.StatusPartialContent && resp.Header.Get("Content-Range") != "bytes 0-2/3" {
			t.Error("lost Range response header")
		}
		return string(body)
	}
	var oldURL, oldPart string
	for _, ep := range detail.Sources[0].Episodes {
		episodeCtx, cancel := context.WithCancel(ctx)
		opened, err := pb.OpenEpisode(episodeCtx, playback.EpisodeRequest{
			ConfigID: id, Platform: "android", Entry: a, Line: detail.Sources[0].Name,
			Episode: ep, Assets: assets, Parsers: a.Config.Parsers,
		})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if oldURL != "" {
			fetch(oldURL, false, http.StatusNotFound)
			fetch(oldPart, false, http.StatusNotFound)
		}
		body := fetch(opened.URL, false, http.StatusOK)
		lines := strings.Split(body, "\n")
		if len(lines) != 3 || !strings.HasPrefix(lines[1], "http://127.0.0.1:") ||
			fetch(lines[1], true, http.StatusPartialContent) != ep.ID {
			cancel()
			opened.Close()
			t.Fatal("wrong episode or proxy playlist")
		}
		oldURL, oldPart = opened.URL, lines[1]
		cancel()
		opened.Close()
	}
	fetch(oldURL, false, http.StatusNotFound)
	fetch(oldPart, false, http.StatusNotFound)
	data.Store(v2)
	if prepare(a.Site.Jar) == first || jarspider.Trusted(a.Site.Jar, assets) ||
		!errors.Is(jarspider.Trust(a.Site.Jar, first, assets), jarspider.ErrUntrusted) {
		t.Fatal("changed package retained old approval")
	}
	scan("android", library.ClassAuth, library.ClassNone)
	deadline := time.Now().Add(3 * time.Second)
	for trace.destroyed.Load() != trace.created.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if trace.created.Load() != 6 || trace.destroyed.Load() != trace.created.Load() {
		t.Fatalf("native handles created=%d destroyed=%d", trace.created.Load(), trace.destroyed.Load())
	}
}
