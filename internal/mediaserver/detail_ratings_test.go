package mediaserver

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRatingIDsOf(t *testing.T) {
	ids := ratingIDsOf(map[string]string{
		"Imdb": " tt0000001 ", "Bangumi": "326", "Tmdb": "42",
	})
	if ids.IMDb != "tt0000001" || ids.Bangumi != "326" {
		t.Fatalf("ids = %+v", ids)
	}
	bad := ratingIDsOf(map[string]string{"Imdb": "../evil", "Bangumi": "12/34"})
	if bad.IMDb != "" || bad.Bangumi != "" {
		t.Fatalf("unsafe ids must be dropped: %+v", bad)
	}
	if got := ratingIDsOf(nil); got != (RatingIDs{}) {
		t.Fatalf("empty ids = %+v", got)
	}
}

// TVmaze (by IMDb id, redirect followed) and Bangumi (by subject
// id) answer; anything else contributes no badge.
func TestExternalRatings(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/lookup/shows", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("imdb") != "tt0000001" {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/shows/1", http.StatusMovedPermanently)
	})
	mux.HandleFunc("/shows/1", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"rating":{"average":9.2},"externals":{"imdb":"tt0000001"}}`)
	})
	mux.HandleFunc("/v0/subjects/326", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":326,"rating":{"score":8.7}}`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	oldTVmaze, oldBangumi := tvmazeBase, bangumiBase
	tvmazeBase, bangumiBase = server.URL, server.URL
	defer func() { tvmazeBase, bangumiBase = oldTVmaze, oldBangumi }()

	got := externalRatings(t.Context(), server.Client(),
		RatingIDs{IMDb: "tt0000001", Bangumi: "326"})
	want := []ExternalRating{{Source: "TVmaze", Value: "9.2"}, {Source: "Bangumi", Value: "8.7"}}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("ratings = %+v, want %+v", got, want)
	}
	// Unknown ids and no ids both yield nothing, never a guess.
	if got := externalRatings(t.Context(), server.Client(),
		RatingIDs{IMDb: "tt9999999", Bangumi: "999"}); len(got) != 0 {
		t.Fatalf("unknown ids = %+v", got)
	}
	if got := externalRatings(t.Context(), server.Client(), RatingIDs{}); len(got) != 0 {
		t.Fatalf("no ids = %+v", got)
	}
}

// A mismatched or implausible answer is not displayed.
func TestExternalRatingsRejectsBadAnswers(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/lookup/shows", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"rating":{"average":9.2},"externals":{"imdb":"tt2222222"}}`)
	})
	mux.HandleFunc("/v0/subjects/326", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":326,"rating":{"score":42}}`)
	})
	server := httptest.NewServer(mux)
	defer server.Close()
	oldTVmaze, oldBangumi := tvmazeBase, bangumiBase
	tvmazeBase, bangumiBase = server.URL, server.URL
	defer func() { tvmazeBase, bangumiBase = oldTVmaze, oldBangumi }()

	if got := externalRatings(t.Context(), server.Client(),
		RatingIDs{IMDb: "tt0000001", Bangumi: "326"}); len(got) != 0 {
		t.Fatalf("bad answers = %+v", got)
	}
}
