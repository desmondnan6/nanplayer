package mediaserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Detail carries external links from ProviderIds and every media
// source version's streams for the media-info cards.
func TestItemDetailLinksAndMediaSources(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fields := r.URL.Query().Get("Fields")
		for _, want := range []string{"MediaSources", "ProviderIds"} {
			if !strings.Contains(fields, want) {
				t.Errorf("Fields %q missing %s", fields, want)
			}
		}
		fmt.Fprint(w, `{"Id":"m1","Name":"示例电影","Type":"Movie",
			"ProviderIds":{"Douban":"12345","Imdb":"tt0000001","Tmdb":"678","Tvdb":"90","Bangumi":"11","Unknown":"x","Douban2":"../evil"},
			"MediaSources":[
				{"Name":"4K版","Container":"mkv","Size":1000,"MediaStreams":[
					{"Type":"Video","DisplayTitle":"4K HEVC","Codec":"hevc","Width":3840,"Height":2160,
					 "RealFrameRate":23.976,"BitRate":61200000,"VideoRange":"HDR","VideoRangeType":"HDR10",
					 "Profile":"Main 10","Level":153,"AspectRatio":"16:9","IsInterlaced":false,
					 "ColorPrimaries":"bt2020","ColorSpace":"bt2020nc","ColorTransfer":"smpte2084","PixelFormat":"yuv420p10le"},
					{"Type":"Audio","DisplayTitle":"英语 DTS 5.1","DisplayLanguage":"English","Language":"eng",
					 "ChannelLayout":"5.1(side)","Channels":6,"Codec":"dts","BitRate":3784000,
					 "SampleRate":48000,"Profile":"DTS-HD MA","IsExternal":false,"IsDefault":true},
					{"Type":"Subtitle","Title":"简体中文","Language":"chi","Codec":"subrip",
					 "IsExternal":true,"IsDefault":false,"IsForced":true},
					{"Type":"EmbeddedImage","Codec":"mjpeg"}
				]},
				{"Name":"1080版","Container":"mp4","MediaStreams":[
					{"Type":"Video","Codec":"h264","Width":1920,"Height":1080}
				]}
			]}`)
	}))
	defer server.Close()
	detail, err := ItemDetail(t.Context(), Session{
		BaseURL: server.URL, Product: ProductEmby, UserID: "viewer", AccessToken: "test-token",
	}, "m1")
	if err != nil {
		t.Fatal(err)
	}
	wantLinks := []ExternalLink{
		{Name: "豆瓣", URL: "https://movie.douban.com/subject/12345/"},
		{Name: "IMDb", URL: "https://www.imdb.com/title/tt0000001/"},
		{Name: "TMDB", URL: "https://www.themoviedb.org/movie/678"},
		{Name: "TheTVDB", URL: "https://thetvdb.com/dereferrer/series/90"},
		{Name: "Bangumi", URL: "https://bgm.tv/subject/11"},
	}
	if len(detail.Links) != len(wantLinks) {
		t.Fatalf("links = %+v", detail.Links)
	}
	for i, want := range wantLinks {
		if detail.Links[i] != want {
			t.Fatalf("link %d = %+v, want %+v", i, detail.Links[i], want)
		}
	}
	if len(detail.Sources) != 2 || detail.Sources[0].Name != "4K版" || len(detail.Sources[0].Streams) != 3 {
		t.Fatalf("sources = %+v", detail.Sources)
	}
	video := detail.Sources[0].Streams[0]
	if video.Kind != "video" || video.Title != "4K HEVC" || video.Width != 3840 ||
		video.BitRate != 61200000 || video.VideoRange != "HDR" || video.Profile != "Main 10" ||
		video.Level != 153 || video.AspectRatio != "16:9" ||
		video.Interlaced == nil || *video.Interlaced ||
		video.ColorPrimaries != "bt2020" || video.PixelFormat != "yuv420p10le" {
		t.Fatalf("video stream = %+v", video)
	}
	audio := detail.Sources[0].Streams[1]
	if audio.Language != "English" || audio.ChannelLayout != "5.1(side)" || audio.Channels != 6 ||
		audio.SampleRate != 48000 || !audio.Default || audio.External {
		t.Fatalf("audio stream = %+v", audio)
	}
	sub := detail.Sources[0].Streams[2]
	if sub.Kind != "subtitle" || !sub.External || !sub.Forced || sub.Default {
		t.Fatalf("subtitle stream = %+v", sub)
	}
	// Fields the server omitted stay zero/nil, never invented.
	bare := detail.Sources[1].Streams[0]
	if bare.Interlaced != nil || bare.BitRate != 0 || bare.VideoRange != "" || bare.Title != "" {
		t.Fatalf("bare stream = %+v", bare)
	}
}

// A series links TMDB's tv shape; no ProviderIds means no links.
func TestExternalLinksSeriesAndEmpty(t *testing.T) {
	links := externalLinksOf(map[string]string{"tmdb": "42"}, "Series")
	if len(links) != 1 || links[0].URL != "https://www.themoviedb.org/tv/42" {
		t.Fatalf("series links = %+v", links)
	}
	if got := externalLinksOf(nil, "Movie"); len(got) != 0 {
		t.Fatalf("empty provider ids = %+v", got)
	}
	if got := externalLinksOf(map[string]string{"Douban": "12/34"}, "Movie"); len(got) != 0 {
		t.Fatalf("unsafe id must be skipped: %+v", got)
	}
}

// Detail carries the server's OfficialRating and the ProviderIds
// external rating lookups may use.
func TestItemDetailOfficialRatingAndRatingIDs(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fields := r.URL.Query().Get("Fields"); !strings.Contains(fields, "OfficialRating") {
			t.Errorf("Fields %q missing OfficialRating", fields)
		}
		fmt.Fprint(w, `{"Id":"s1","Name":"示例剧","Type":"Series","OfficialRating":"TV-MA",
			"ProviderIds":{"Imdb":"tt0000001","Bangumi":"326"}}`)
	}))
	defer server.Close()
	detail, err := ItemDetail(t.Context(), Session{
		BaseURL: server.URL, Product: ProductEmby, UserID: "viewer", AccessToken: "test-token",
	}, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if detail.OfficialRating != "TV-MA" || detail.Item.OfficialRating != "TV-MA" {
		t.Fatalf("official rating = %q / %q", detail.OfficialRating, detail.Item.OfficialRating)
	}
	if detail.RatingIDs.IMDb != "tt0000001" || detail.RatingIDs.Bangumi != "326" {
		t.Fatalf("rating ids = %+v", detail.RatingIDs)
	}
}

// Episode lists ask for each episode's overview and thumb, for the
// detail page's episode cards.
func TestSeriesEpisodesOverviewAndThumb(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if fields := q.Get("Fields"); !strings.Contains(fields, "Overview") ||
			!strings.Contains(fields, "OfficialRating") {
			t.Errorf("Fields %q missing Overview/OfficialRating", fields)
		}
		if types := q.Get("EnableImageTypes"); !strings.Contains(types, "Thumb") {
			t.Errorf("EnableImageTypes %q missing Thumb", types)
		}
		fmt.Fprint(w, `{"Items":[
			{"Id":"e1","Name":"开端","Type":"Episode","ParentIndexNumber":1,"IndexNumber":1,
			 "Overview":"第一集的简介。","OfficialRating":"TV-MA",
			 "ImageTags":{"Primary":"p1","Thumb":"t1"}},
			{"Id":"e2","Name":"续集","Type":"Episode","ParentIndexNumber":1,"IndexNumber":2}
		],"TotalRecordCount":2}`)
	}))
	defer server.Close()
	episodes, err := SeriesEpisodes(t.Context(), Session{
		BaseURL: server.URL, Product: ProductJellyfin, UserID: "viewer", AccessToken: "test-token",
	}, "s1")
	if err != nil {
		t.Fatal(err)
	}
	if len(episodes) != 2 {
		t.Fatalf("episodes = %+v", episodes)
	}
	if episodes[0].Overview != "第一集的简介。" || episodes[0].OfficialRating != "TV-MA" ||
		!strings.Contains(episodes[0].ThumbURL, "/Items/e1/Images/Thumb") {
		t.Fatalf("episode card data = %+v", episodes[0])
	}
	// Fields the server omitted stay empty, never invented.
	if episodes[1].Overview != "" || episodes[1].ThumbURL != "" || episodes[1].OfficialRating != "" {
		t.Fatalf("bare episode = %+v", episodes[1])
	}
}
