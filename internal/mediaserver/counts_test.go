package mediaserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServerCountsEmby(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Items/Counts" {
			t.Errorf("path = %s", r.URL.Path)
		}
		_, _ = w.Write([]byte(`{"MovieCount":120,"SeriesCount":30,"EpisodeCount":900}`))
	}))
	defer srv.Close()
	counts, err := ServerCounts(context.Background(), Session{
		BaseURL: srv.URL, Product: ProductEmby, UserID: "u1", AccessToken: "tok",
	})
	if err != nil {
		t.Fatal(err)
	}
	if counts.Movies != 120 || counts.Series != 30 {
		t.Fatalf("counts = %+v", counts)
	}
}
