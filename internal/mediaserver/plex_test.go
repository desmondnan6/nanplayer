package mediaserver

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// fakePlex serves a tiny PMS-shaped library (fixture token, no real
// server): one movie library, one show library, one music library
// that must be filtered out.
func fakePlex(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Plex-Token") != "fixture-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if !strings.Contains(r.Header.Get("Accept"), "application/json") {
			t.Errorf("Accept = %q, want JSON", r.Header.Get("Accept"))
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/identity":
			w.Write([]byte(`{"MediaContainer":{"machineIdentifier":"fixture-machine","friendlyName":"示例 Plex","version":"1.0"}}`))
		case "/library/sections":
			w.Write([]byte(`{"MediaContainer":{"size":3,"Directory":[
				{"key":"1","title":"电影","type":"movie","thumb":"/library/sections/1/thumb/1"},
				{"key":"2","title":"剧集","type":"show"},
				{"key":"3","title":"音乐","type":"artist"}]}}`))
		case "/library/sections/1/all":
			if r.URL.Query().Get("X-Plex-Container-Start") != "0" {
				t.Errorf("container start = %q", r.URL.Query().Get("X-Plex-Container-Start"))
			}
			w.Write([]byte(`{"MediaContainer":{"size":1,"totalSize":1,"Metadata":[
				{"ratingKey":"10","key":"/library/metadata/10","type":"movie","title":"示例电影","year":2024,"viewCount":3,"thumb":"/library/metadata/10/thumb/1","art":"/library/metadata/10/art/1"}]}}`))
		case "/library/sections/2/all":
			if r.URL.Query().Get("sort") != "viewCount:desc" {
				t.Errorf("popular sort = %q", r.URL.Query().Get("sort"))
			}
			w.Write([]byte(`{"MediaContainer":{"size":1,"totalSize":1,"Metadata":[
				{"ratingKey":"20","key":"/library/metadata/20","type":"show","title":"示例剧","year":2023,"viewCount":9,"thumb":"/library/metadata/20/thumb/1"}]}}`))
		case "/library/sections/1/recentlyAdded":
			w.Write([]byte(`{"MediaContainer":{"size":1,"Metadata":[
				{"ratingKey":"10","type":"movie","title":"示例电影","year":2024,"thumb":"/library/metadata/10/thumb/1"}]}}`))
		case "/library/metadata/10":
			w.Write([]byte(`{"MediaContainer":{"size":1,"Metadata":[
				{"ratingKey":"10","type":"movie","title":"示例电影","year":2024,"summary":"简介","rating":8.5,"duration":5400000,
				 "thumb":"/library/metadata/10/thumb/1","art":"/library/metadata/10/art/1",
				 "Genre":[{"tag":"剧情"}],"Director":[{"tag":"导演甲"}],"Role":[{"tag":"演员乙","role":"主角"}],
				 "Media":[{"id":100,"container":"mkv","duration":5400000,"Part":[
				   {"id":1000,"key":"/library/parts/1000/1700000000/file.mkv","container":"mkv","size":12345,"Stream":[
				     {"id":1,"streamType":1,"codec":"hevc"},
				     {"id":2,"streamType":2,"codec":"aac","language":"中文","default":true},
				     {"id":3,"streamType":3,"codec":"srt","language":"中文","key":"/library/streams/3"}]}]}]}]}}`))
		case "/library/metadata/20/children":
			w.Write([]byte(`{"MediaContainer":{"size":1,"totalSize":1,"Metadata":[
				{"ratingKey":"21","type":"season","title":"第 1 季","index":1,"parentRatingKey":"20","thumb":"/library/metadata/21/thumb/1"}]}}`))
		case "/library/metadata/20/allLeaves":
			w.Write([]byte(`{"MediaContainer":{"size":2,"totalSize":2,"Metadata":[
				{"ratingKey":"22","type":"episode","title":"第一集","index":1,"parentIndex":1,"grandparentRatingKey":"20","grandparentTitle":"示例剧","thumb":"/library/metadata/22/thumb/1"},
				{"ratingKey":"23","type":"episode","title":"第二集","index":2,"parentIndex":1,"grandparentRatingKey":"20","grandparentTitle":"示例剧"}]}}`))
		case "/hubs/search":
			if r.URL.Query().Get("query") != "示例" {
				t.Errorf("search query = %q", r.URL.Query().Get("query"))
			}
			w.Write([]byte(`{"MediaContainer":{"size":2,"Hub":[
				{"type":"movie","Metadata":[{"ratingKey":"10","type":"movie","title":"示例电影","year":2024}]},
				{"type":"show","Metadata":[{"ratingKey":"20","type":"show","title":"示例剧","year":2023}]}]}}`))
		case "/library/metadata/10/thumb/1":
			w.Write([]byte("jpeg"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func TestPlexConnectBrowseDetailPlayback(t *testing.T) {
	srv := fakePlex(t)
	ctx := context.Background()
	if _, err := ConnectPlex(ctx, srv.URL, "wrong-token", ""); err == nil ||
		!strings.Contains(err.Error(), "X-Plex-Token 不对") {
		t.Fatalf("bad token err = %v", err)
	}
	sess, err := ConnectPlex(ctx, srv.URL, "fixture-token", "")
	if err != nil {
		t.Fatal(err)
	}
	if sess.Product != ProductPlex || sess.ServerID != "fixture-machine" ||
		sess.ServerName != "示例 Plex" || sess.UserID == "" || sess.DeviceID == "" {
		t.Fatalf("session = %+v", sess)
	}
	if got := sess.Product.StorageServerID(sess.ServerID); got != "plex:fixture-machine" {
		t.Errorf("storage id = %q", got)
	}

	libs, err := Libraries(ctx, sess)
	if err != nil || len(libs) != 2 {
		t.Fatalf("libraries = %+v, %v", libs, err)
	}
	if libs[0].ID != "plexlib:1" || libs[0].Name != "电影" || !libs[0].Folder {
		t.Errorf("library = %+v", libs[0])
	}
	if strings.Contains(libs[0].ImageURL, "fixture-token") {
		t.Errorf("library image URL carries token: %s", libs[0].ImageURL)
	}

	page, err := Children(ctx, sess, libs[0].ID, SortName, 0, 48)
	if err != nil || len(page.Items) != 1 || page.Next != 0 {
		t.Fatalf("children = %+v, %v", page, err)
	}
	movie := page.Items[0]
	if movie.Type != "Movie" || !movie.Playable || movie.Year != "2024" {
		t.Errorf("movie = %+v", movie)
	}

	latest, err := Latest(ctx, sess, libs[0].ID, 12)
	if err != nil || len(latest) != 1 || latest[0].ID != "10" {
		t.Fatalf("latest = %+v, %v", latest, err)
	}

	// Popular merges sections by viewCount: the show (9) beats the
	// movie (3); movies/series only, no episodes.
	popular, err := Popular(ctx, sess, 24)
	if err != nil || len(popular) != 2 || popular[0].ID != "20" || popular[0].Type != "Series" ||
		popular[0].PlayCount != 9 || popular[1].ID != "10" || popular[1].PlayCount != 3 {
		t.Fatalf("popular = %+v, %v", popular, err)
	}

	detail, err := ItemDetail(ctx, sess, "10")
	if err != nil {
		t.Fatal(err)
	}
	if detail.Overview != "简介" || detail.Rating != 8.5 || detail.RuntimeMinutes != 90 ||
		len(detail.Genres) != 1 || len(detail.People) != 2 ||
		detail.PosterURL == "" || detail.BackdropURL == "" {
		t.Errorf("detail = %+v", detail)
	}

	seasons, err := Children(ctx, sess, "20", SortIndex, 0, 48)
	if err != nil || len(seasons.Items) != 1 || seasons.Items[0].Type != "Season" ||
		seasons.Items[0].SeriesID != "20" {
		t.Fatalf("seasons = %+v, %v", seasons, err)
	}
	episodes, err := SeriesEpisodes(ctx, sess, "20")
	if err != nil || len(episodes) != 2 || episodes[1].IndexNumber != 2 ||
		episodes[0].SeriesName != "示例剧" || !episodes[0].Playable {
		t.Fatalf("episodes = %+v, %v", episodes, err)
	}

	hits, err := Search(ctx, sess, "示例", 60)
	if err != nil || len(hits) != 2 || hits[1].Type != "Series" {
		t.Fatalf("search = %+v, %v", hits, err)
	}

	play, err := ResolvePlayback(ctx, sess, "10")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(play.URL, "/library/parts/1000/1700000000/file.mkv") {
		t.Errorf("play URL = %s", play.URL)
	}
	if strings.Contains(play.URL, "fixture-token") {
		t.Errorf("play URL carries token: %s", play.URL)
	}
	if play.Headers["X-Plex-Token"] != "fixture-token" || play.Container != "mkv" || play.Transcoding {
		t.Errorf("playback = %+v", play)
	}
	if len(play.Tracks) != 2 || play.Tracks[0].Kind != "audio" || !play.Tracks[0].Default {
		t.Errorf("tracks = %+v", play.Tracks)
	}
	for _, tr := range play.Tracks {
		if tr.DeliveryURL != "" {
			t.Errorf("track delivery URL must stay empty for Plex: %+v", tr)
		}
	}

	// Favorites: empty list, unsupported toggle, no aggregate failure.
	favs, err := Favorites(ctx, sess, 500)
	if err != nil || len(favs) != 0 {
		t.Errorf("favorites = %+v, %v", favs, err)
	}
	if _, err := SetFavorite(ctx, sess, "10", true); !errors.Is(err, ErrPlexNoFavorites) {
		t.Errorf("set favorite err = %v", err)
	}
	if err := StopTranscoding(ctx, sess, "x"); err != nil {
		t.Errorf("stop transcoding = %v", err)
	}
	// Artwork carries the token as a header, not in the URL.
	data, err := Artwork(ctx, sess, srv.URL+"/library/metadata/10/thumb/1", 1<<20)
	if err != nil || len(data) == 0 {
		t.Errorf("artwork = %d bytes, %v", len(data), err)
	}
}
