package subtitle

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSearchASSRTRequiresToken(t *testing.T) {
	if _, err := NewClient("").SearchASSRT(context.Background(), "示例"); !errors.Is(err, ErrTokenRequired) {
		t.Fatalf("err = %v", err)
	}
}

func TestSearchAndDownloadASSRTZip(t *testing.T) {
	var srv *httptest.Server
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/sub/search", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("token") != "user-token" {
			t.Errorf("token not forwarded")
		}
		fmt.Fprint(w, `{"status":0,"sub":{"subs":[{"id":7,"native_name":"示例字幕","subtype":"zip","lang":{"desc":"简体"}}]}}`)
	})
	mux.HandleFunc("/v1/sub/detail", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"status":0,"sub":{"subs":[{"id":7,"filename":"sub.zip","url":%q}]}}`, srv.URL+"/sub.zip")
	})
	mux.HandleFunc("/sub.zip", func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		zw := zip.NewWriter(&buf)
		f, _ := zw.Create("movie.eng.srt")
		f.Write([]byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"))
		f, _ = zw.Create("movie.chs.srt")
		f.Write([]byte("1\n00:00:01,000 --> 00:00:02,000\n你好\n"))
		zw.Close()
		w.Write(buf.Bytes())
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()
	c := NewClient("user-token")
	c.ASSRTBaseURL = srv.URL
	cands, err := c.SearchASSRT(context.Background(), "示例")
	if err != nil || len(cands) != 1 || cands[0].DetailID != 7 {
		t.Fatalf("cands = %+v err=%v", cands, err)
	}
	path, err := c.Download(context.Background(), cands[0], t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	if !strings.HasSuffix(path, ".srt") || !strings.Contains(string(data), "你好") {
		t.Fatalf("downloaded %s: %s", path, data)
	}
}
