package proxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestProxyFlushesRangeBeforeNextBlock(t *testing.T) {
	// The player waits for this whole block before consuming the next one.
	const block = 1024
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Content-Length", "2097152")
		w.Header().Set("Content-Range", "bytes 0-2097151/2097152")
		w.WriteHeader(http.StatusPartialContent)
		io.WriteString(w, strings.Repeat("x", block))
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	p, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	defer close(release)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, p.Wrap(srv.URL+"/file.mp4"), nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Range", "bytes=0-")
	client := http.Client{Timeout: 2 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("waiting for first range block: %v", err)
	}
	defer resp.Body.Close()
	buf := make([]byte, block)
	if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != strings.Repeat("x", block) {
		t.Fatalf("incomplete range block while upstream paused: %v", err)
	}
}

// A live stream without Content-Length must reach the player chunk by
// chunk while upstream is still sending, not wait in the write buffer.
func TestProxyFlushesLiveStreamChunks(t *testing.T) {
	// Longer than the proxy's 64-byte playlist sniff, like a real FLV
	// header plus metadata tag.
	chunk := "FLV\x01\x05\x00\x00\x00\x09" + strings.Repeat("live-chunk", 16)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "video/x-flv")
		io.WriteString(w, chunk)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	p, err := Start(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()

	got := make(chan string, 1)
	go func() {
		resp, err := http.Get(p.Wrap(srv.URL + "/live.flv"))
		if err != nil {
			got <- "error: " + err.Error()
			return
		}
		defer resp.Body.Close()
		buf := make([]byte, len(chunk))
		n, err := io.ReadFull(resp.Body, buf)
		if err != nil {
			got <- "error: " + err.Error()
			return
		}
		got <- string(buf[:n])
	}()
	select {
	case s := <-got:
		if s != chunk {
			t.Fatalf("first chunk = %q, want %q", s, chunk)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("live chunk was not flushed while upstream was still streaming")
	}
}
