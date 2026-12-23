package mediaserver

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/httpx"
)

// RatingIDs are the external ids a detail page can look ratings up
// by, taken from the server's ProviderIds. Empty means the server
// did not name that provider.
type RatingIDs struct {
	IMDb    string // "tt…" shape
	Bangumi string // numeric subject id
}

// ExternalRating is one rating fetched from a public source outside
// the user's server, labeled as what it is. Value is display text
// ("9.2"); a source that cannot be reached or has no rating for the
// item simply contributes nothing — nothing is invented.
type ExternalRating struct {
	Source string // "TVmaze", "Bangumi"
	Value  string
}

// ratingIDsOf picks the lookup-able ids out of ProviderIds. Ids with
// characters outside the provider's own shape are dropped rather
// than sent anywhere.
func ratingIDsOf(ids map[string]string) RatingIDs {
	var out RatingIDs
	for key, value := range ids {
		value = strings.TrimSpace(value)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "imdb":
			if validIMDbID(value) {
				out.IMDb = value
			}
		case "bangumi":
			if validNumericID(value) {
				out.Bangumi = value
			}
		}
	}
	return out
}

func validIMDbID(id string) bool {
	if len(id) < 3 || !strings.HasPrefix(id, "tt") {
		return false
	}
	return validNumericID(id[2:])
}

func validNumericID(id string) bool {
	if id == "" {
		return false
	}
	for _, r := range id {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Public rating sources, both documented no-key APIs:
//
//   - TVmaze (https://www.tvmaze.com/api) looks a show up by IMDb id
//     and reports its community average. TV only; movies have none.
//   - Bangumi (https://bangumi.github.io/api/) reports a subject's
//     score by Bangumi id.
//
// TMDB/OMDb/Trakt need an API key we cannot ship, and IMDb, Rotten
// Tomatoes, Metacritic, Letterboxd and Douban offer no public
// per-title rating API (scraping them would break their terms), so
// those are not fetched; the detail page shows the server's own
// CommunityRating/CriticRating plus whatever these two return.
var (
	tvmazeBase  = "https://api.tvmaze.com"
	bangumiBase = "https://api.bgm.tv"
)

// ExternalRatings fetches the public ratings ids allow, in a fixed
// order. Failures are silent by design: the caller shows what came
// back, and an empty result just means no extra badges.
func ExternalRatings(ctx context.Context, ids RatingIDs) []ExternalRating {
	return externalRatings(ctx, httpx.NewPublicClient(10*time.Second), ids)
}

func externalRatings(ctx context.Context, client *http.Client, ids RatingIDs) []ExternalRating {
	var out []ExternalRating
	if ids.IMDb != "" {
		if value, ok := tvmazeRating(ctx, client, ids.IMDb); ok {
			out = append(out, ExternalRating{Source: "TVmaze", Value: value})
		}
	}
	if ids.Bangumi != "" {
		if value, ok := bangumiRating(ctx, client, ids.Bangumi); ok {
			out = append(out, ExternalRating{Source: "Bangumi", Value: value})
		}
	}
	return out
}

func tvmazeRating(ctx context.Context, client *http.Client, imdbID string) (string, bool) {
	// The lookup answers with a redirect to the show; the client
	// follows it. A show TVmaze does not know is a 404.
	endpoint := tvmazeBase + "/lookup/shows?imdb=" + url.QueryEscape(imdbID)
	var show struct {
		Rating struct {
			Average *float64 `json:"average"`
		} `json:"rating"`
		Externals struct {
			IMDb string `json:"imdb"`
		} `json:"externals"`
	}
	if !getJSON(ctx, client, endpoint, &show) {
		return "", false
	}
	// Only trust the answer when it is the show we asked for.
	if show.Externals.IMDb != "" && show.Externals.IMDb != imdbID {
		return "", false
	}
	return ratingValue(show.Rating.Average)
}

func bangumiRating(ctx context.Context, client *http.Client, subjectID string) (string, bool) {
	endpoint := bangumiBase + "/v0/subjects/" + url.PathEscape(subjectID)
	var subject struct {
		ID     int `json:"id"`
		Rating struct {
			Score *float64 `json:"score"`
		} `json:"rating"`
	}
	if !getJSON(ctx, client, endpoint, &subject) {
		return "", false
	}
	if subject.ID != 0 && fmt.Sprint(subject.ID) != subjectID {
		return "", false
	}
	return ratingValue(subject.Rating.Score)
}

// ratingValue formats a 0–10 score, rejecting absent or implausible
// values instead of displaying them.
func ratingValue(score *float64) (string, bool) {
	if score == nil || *score <= 0 || *score > 10 {
		return "", false
	}
	return fmt.Sprintf("%.1f", *score), true
}

func getJSON(ctx context.Context, client *http.Client, endpoint string, out any) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return false
	}
	req.Header.Set("Accept", "application/json")
	// Bangumi asks API clients to identify themselves.
	req.Header.Set("User-Agent", "NanPlayer/1.0 (media detail ratings)")
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return false
	}
	return json.Unmarshal(body, out) == nil
}
