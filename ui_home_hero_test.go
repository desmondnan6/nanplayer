package main

import (
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
)

// The carousel is hot movies/series: popular wins, episodes never
// enter, and the latest fallback also skips episodes (even when a
// whole round of latest items is episodes).
func TestHomeHeroItemsHotMoviesAndSeriesOnly(t *testing.T) {
	popular := []mediaserver.Item{
		{ID: "e1", Name: "某剧第一集", Type: "Episode", ImageURL: "x"},
		{ID: "m1", Name: "热播电影", Type: "Movie", ImageURL: "x", PlayCount: 9},
		{ID: "s1", Name: "热播剧", Type: "Series", ImageURL: "x", PlayCount: 7},
		{ID: "m1", Name: "热播电影", Type: "Movie", ImageURL: "x", PlayCount: 9},
	}
	libs := []homeLibrary{{latest: []mediaserver.Item{
		{ID: "m2", Name: "最新电影", Type: "Movie", ImageURL: "x"},
	}}}
	got := homeHeroItems(popular, libs)
	if len(got) != 2 || got[0].ID != "m1" || got[1].ID != "s1" {
		t.Fatalf("popular hero = %+v, want hot movie+series only", got)
	}

	// No popular data: fall back to latest, still no episodes.
	libs = []homeLibrary{
		{latest: []mediaserver.Item{
			{ID: "e1", Name: "第一集", Type: "Episode", ImageURL: "x"},
			{ID: "m2", Name: "最新电影", Type: "Movie", ImageURL: "x"},
		}},
		{latest: []mediaserver.Item{
			{ID: "e2", Name: "第二集", Type: "Episode", ImageURL: "x"},
			{ID: "s2", Name: "最新剧", Type: "Series", ImageURL: "x"},
		}},
	}
	got = homeHeroItems(nil, libs)
	if len(got) != 2 || got[0].ID != "m2" || got[1].ID != "s2" {
		t.Fatalf("fallback hero = %+v, want latest movie+series only", got)
	}
}
