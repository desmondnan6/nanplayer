package app

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/danmaku"
)

// danmakuTestServer fakes a Dandanplay-compatible service with
// made-up titles only (no real platform responses in the repo).
func danmakuTestServer(t *testing.T, searchBody string) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/api/v2/search/anime"), strings.HasSuffix(r.URL.Path, "/api/v2/search/episodes"):
			io.WriteString(w, searchBody)
		case strings.HasSuffix(r.URL.Path, "/api/v2/comment/103"):
			io.WriteString(w, `{"errorCode":0,"comments":[{"p":"1.5,1,25,16777215","m":"示例弹幕一"},{"p":"3,1,25,16777215","m":"示例弹幕二"}]}`)
		case strings.HasSuffix(r.URL.Path, "/api/v2/comment/201"):
			io.WriteString(w, `{"errorCode":0,"comments":[{"p":"2,1,25,16777215","m":"候选弹幕"}]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func danmakuTestService(t *testing.T, server *httptest.Server) *Service {
	t.Helper()
	_, s := newTestService(t)
	s.newDanmaku = func() (danmakuSource, error) { return danmaku.NewClient(server.URL) }
	return s
}

const danmakuSearchOneSeries = `{"errorCode":0,"animes":[{"animeId":11,"animeTitle":"示例剧","episodes":[` +
	`{"episodeId":101,"episodeTitle":"第1集"},{"episodeId":102,"episodeTitle":"第2集"},{"episodeId":103,"episodeTitle":"第3集"}]}]}`

func TestDanmakuMatch(t *testing.T) {
	s := danmakuTestService(t, danmakuTestServer(t, danmakuSearchOneSeries))
	result, err := s.DanmakuMatch(context.Background(), "示例剧", "第3集")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != DanmakuMatched {
		t.Fatalf("status = %s, want matched (candidates %v)", result.Status, result.Candidates)
	}
	if result.Episode == nil || result.Episode.ID != "103" {
		t.Fatalf("episode = %+v", result.Episode)
	}
	if len(result.Comments) != 2 || result.Comments[0].Text != "示例弹幕一" {
		t.Fatalf("comments = %+v", result.Comments)
	}
	if len(result.Candidates) != 1 {
		t.Fatalf("candidates = %v, want the filtered episode list", result.Candidates)
	}
}

func TestDanmakuMatchEpisodeForms(t *testing.T) {
	s := danmakuTestService(t, danmakuTestServer(t, danmakuSearchOneSeries))
	for _, episode := range []string{"3", "EP03", "第三集"} {
		result, err := s.DanmakuMatch(context.Background(), "示例剧", episode)
		if err != nil {
			t.Fatalf("episode %q: %v", episode, err)
		}
		if result.Status != DanmakuMatched || result.Episode == nil || result.Episode.ID != "103" {
			t.Fatalf("episode %q: status %s episode %+v", episode, result.Status, result.Episode)
		}
	}
}

// A movie's single playlist item is named after the movie, while the
// danmaku service lists it as 正片/第1集； auto-match must still load.
func TestDanmakuMatchMovie(t *testing.T) {
	body := `{"errorCode":0,"animes":[{"animeId":11,"animeTitle":"示例电影","episodes":[` +
		`{"episodeId":103,"episodeTitle":"正片"}]}]}`
	s := danmakuTestService(t, danmakuTestServer(t, body))
	for _, episode := range []string{"示例电影", ""} {
		result, err := s.DanmakuMatchSeries(context.Background(), "示例电影", episode, -1, "")
		if err != nil {
			t.Fatalf("episode %q: %v", episode, err)
		}
		if result.Status != DanmakuMatched || result.Episode == nil || result.Episode.ID != "103" || len(result.Comments) != 2 {
			t.Fatalf("episode %q: status %s episode %+v comments %d", episode, result.Status, result.Episode, len(result.Comments))
		}
	}
}

func TestDanmakuMatchAmbiguous(t *testing.T) {
	body := `{"errorCode":0,"animes":[` +
		`{"animeId":11,"animeTitle":"示例剧","episodes":[{"episodeId":103,"episodeTitle":"第3集"}]},` +
		`{"animeId":12,"animeTitle":"示例剧","episodes":[{"episodeId":201,"episodeTitle":"第3集"}]}]}`
	s := danmakuTestService(t, danmakuTestServer(t, body))
	result, err := s.DanmakuMatch(context.Background(), "示例剧", "第3集")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != DanmakuCandidates || len(result.Candidates) != 2 {
		t.Fatalf("status %s candidates %v, want 2 candidates", result.Status, result.Candidates)
	}
	if len(result.Comments) != 0 {
		t.Fatalf("comments loaded on ambiguous match: %v", result.Comments)
	}
}

func TestDanmakuDirectSeriesLabels(t *testing.T) {
	body := `{"errorCode":0,"animes":[
		{"animeId":"show:qq","animeTitle":"示例剧 (2026) 【电视剧】 from qq","episodes":[{"episodeId":103,"episodeTitle":"【腾讯】 第2集"}]},
		{"animeId":"show:youku","animeTitle":"示例剧 (2026) 【电视剧】 from youku","episodes":[{"episodeId":201,"episodeTitle":"【优酷】 第2集"}]}]}`
	s := danmakuTestService(t, danmakuTestServer(t, body))
	got, err := s.DanmakuMatch(t.Context(), "示例剧", "第二集")
	if err != nil || got.Episode == nil || got.Episode.ID != "103" || len(got.Comments) == 0 {
		t.Fatalf("direct match = %+v, err = %v", got, err)
	}
	for _, name := range []string{"第二集", "S01E02", "风起"} {
		got, err = s.DanmakuMatchSeries(t.Context(), "示例", name, 1, "show:youku")
		if err != nil || got.Episode == nil || got.Episode.ID != "201" || len(got.Comments) != 1 || got.Comments[0].Text != "候选弹幕" {
			t.Fatalf("preferred series for %q = %+v, err = %v", name, got, err)
		}
	}
	got, err = s.DanmakuMatchSeries(t.Context(), "示例剧", "第2集", 1, "other:youku")
	if err != nil || got.Status != DanmakuCandidates || len(got.Comments) != 0 {
		t.Fatalf("lost selection silently switched series: %+v, err = %v", got, err)
	}
	got, err = s.DanmakuMatchSeries(t.Context(), "示例剧", "第4集", 1, "show:youku")
	if err != nil || got.Status != DanmakuEmpty || len(got.Comments) != 0 {
		t.Fatalf("missing episode used playlist position: %+v, err = %v", got, err)
	}
}

func TestDanmakuMatchEmpty(t *testing.T) {
	s := danmakuTestService(t, danmakuTestServer(t, `{"errorCode":0,"animes":[]}`))
	result, err := s.DanmakuMatch(context.Background(), "示例剧", "第3集")
	if err != nil {
		t.Fatal(err)
	}
	if result.Status != DanmakuEmpty {
		t.Fatalf("status = %s, want empty", result.Status)
	}
	if _, err := s.DanmakuMatch(context.Background(), " ", ""); err == nil {
		t.Fatal("empty title accepted")
	}
}

func TestDanmakuSearchAndComments(t *testing.T) {
	s := danmakuTestService(t, danmakuTestServer(t, danmakuSearchOneSeries))
	candidates, err := s.DanmakuSearch(context.Background(), "示例剧", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(candidates) != 3 {
		t.Fatalf("candidates = %v, want 3", candidates)
	}
	comments, err := s.DanmakuComments(context.Background(), candidates[2].ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 2 {
		t.Fatalf("comments = %v", comments)
	}
	if _, err := s.DanmakuSearch(context.Background(), "", "3"); err == nil {
		t.Fatal("empty keyword accepted")
	}
}

func TestDanmakuSearchKeepsTitleAndEpisodeSeparate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		// search/anime takes the bare title as keyword; the episode
		// number is matched locally, never glued onto the title.
		if !strings.HasSuffix(r.URL.Path, "/api/v2/search/anime") || q.Get("keyword") != "示例剧" || q.Has("episode") {
			t.Errorf("search query = %v %s, want the bare title as keyword", q, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		io.WriteString(w, danmakuSearchOneSeries)
	}))
	defer server.Close()
	s := danmakuTestService(t, server)
	candidates, err := s.DanmakuSearch(context.Background(), " 示例剧 ", "第3集")
	if err != nil || len(candidates) != 1 || candidates[0].ID != "103" {
		t.Fatalf("candidates = %v, error = %v, want episode 103 alone", candidates, err)
	}
}

// The aggregated API labels editions "剧名【qiyi】" while the direct
// provider labels them "剧名 (年份) 【电视剧】 from qq" with a
// "【腾讯】 第N集" episode name. Both are the same work: automatic
// matching must strip the platform markers and collapse the
// cross-platform duplicate instead of asking the user to pick.
func TestDanmakuMatchAggregatedPlatformLabels(t *testing.T) {
	episodes := []danmaku.Episode{
		{ID: "api:103", AnimeID: "api:11", Anime: "示例剧【qiyi】", Name: "第3集"},
		{ID: "qq:vid3", AnimeID: "show:qq", Anime: "示例剧 (2026) 【电视剧】 from qq", Name: "【腾讯】 第3集"},
	}
	selected, matched := matchDanmakuEpisodeWithMeta(episodes, "示例剧", "", "第3集", 2, false, "")
	if !matched || selected.ID != "api:103" {
		t.Fatalf("aggregated match = %+v, %v, want api:103", selected, matched)
	}
	if got := danmakuSeriesTitle("示例剧【qiyi】"); got != "示例剧" {
		t.Fatalf("series title = %q", got)
	}
}

// Media-server playback carries the season in the episode name
// ("第1季 第1集 · 标题") while the danmaku candidate carries it in
// the series title ("示例剧 第一季 (2026) 【电视剧】 from bili").
// Automatic matching must compare season + episode, not require the
// bare series title to equal the season-suffixed candidate title.
func TestDanmakuMatchSeasonFromEpisodeName(t *testing.T) {
	episodes := []danmaku.Episode{
		{ID: "bili:s6e1", AnimeID: "show6:bili", Anime: "示例剧 第六季 (2026) 【电视剧】 from bili", Name: "【B站】 第1集"},
		{ID: "bili:s1e1", AnimeID: "show1:bili", Anime: "示例剧 第一季 (2023) 【电视剧】 from bili", Name: "【B站】 第1集"},
		{ID: "bili:s2e1", AnimeID: "show2:bili", Anime: "示例剧 第2季 (2024) 【电视剧】 from bili", Name: "【B站】 第1集"},
	}
	for _, tc := range []struct {
		title, episode, want string
	}{
		{"示例剧", "第1季 第1集 · 开端", "bili:s1e1"},
		{"示例剧", "第2季 第1集 · 续集", "bili:s2e1"},
		{"示例剧 第六季", "第1集", "bili:s6e1"},
		{"示例剧", "S01E01", "bili:s1e1"},
	} {
		selected, matched := matchDanmakuEpisodeWithMeta(episodes, tc.title, "", tc.episode, 0, false, "")
		if !matched || selected.ID != tc.want {
			t.Errorf("match %q %q = %+v, %v, want %s", tc.title, tc.episode, selected, matched, tc.want)
		}
	}
	// No season anywhere: different seasons stay ambiguous for
	// manual selection instead of guessing.
	if _, matched := matchDanmakuEpisodeWithMeta(episodes, "示例剧", "", "第1集", 0, false, ""); matched {
		t.Error("seasonless episode auto-matched across seasons")
	}
	// A seasonless candidate (single-season listing) still matches a
	// known season when it is the only candidate, but an exact-season
	// candidate wins over it.
	seasonless := danmaku.Episode{ID: "bili:plain", AnimeID: "show:bili", Anime: "示例剧 (2023) 【电视剧】 from bili", Name: "【B站】 第1集"}
	selected, matched := matchDanmakuEpisodeWithMeta([]danmaku.Episode{seasonless}, "示例剧", "", "第1季 第1集", 0, false, "")
	if !matched || selected.ID != "bili:plain" {
		t.Errorf("seasonless candidate = %+v, %v", selected, matched)
	}
	selected, matched = matchDanmakuEpisodeWithMeta([]danmaku.Episode{seasonless, episodes[1]}, "示例剧", "", "第1季 第1集", 0, false, "")
	if !matched || selected.ID != "bili:s1e1" {
		t.Errorf("exact season should win = %+v, %v", selected, matched)
	}
}

func TestDanmakuLoadSource(t *testing.T) {
	_, s := newTestService(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `<i><d p="1,1,25,16777215">片源弹幕</d></i>`)
	}))
	defer server.Close()
	comments, err := s.DanmakuLoadSource(context.Background(), server.URL+"/danmaku.xml")
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 1 || comments[0].Text != "片源弹幕" {
		t.Fatalf("comments = %+v", comments)
	}
	if _, err := s.DanmakuLoadSource(context.Background(), "ftp://example.com/x"); err == nil {
		t.Fatal("invalid source address accepted")
	}
}

func TestDanmakuMatcherUnits(t *testing.T) {
	numbers := map[string]int{
		"第3集":        3,
		"第三集":        3,
		"EP03":       3,
		"01 标题":      1,
		"正片":         0,
		"2026-10-10": 0,
	}
	for name, want := range numbers {
		if got := danmakuNumber(name); got != want {
			t.Errorf("danmakuNumber(%q) = %d, want %d", name, got, want)
		}
	}
	if got := danmakuDateKey("2026-10-10期"); got != "20261010" {
		t.Errorf("danmakuDateKey = %q", got)
	}
	// Unnumbered variety installments fall back to the full list.
	episodes := []danmaku.Episode{
		{ID: "1", Anime: "示例综艺", Name: "2026-10-10"},
		{ID: "2", Anime: "示例综艺", Name: "2026-10-17"},
	}
	filtered, fellBack := filterDanmakuEpisodes(episodes, 3)
	if !fellBack || len(filtered) != 2 {
		t.Errorf("variety fallback = %v, %v", filtered, fellBack)
	}
	filtered, fellBack = filterDanmakuEpisodes(episodes, 0)
	if fellBack || len(filtered) != 2 {
		t.Errorf("no-number filter = %v, %v", filtered, fellBack)
	}
}
