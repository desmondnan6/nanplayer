package httpx

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestPublicHTTPSPolicy(t *testing.T) {
	for _, raw := range []string{"https://user@example.com", "https://localhost", "http://localhost/a", "https://x.lan.", "https://localhost.local", "http://example.local/a", "https://127.1", "http://127.0.0.1/a", "http://10.1.2.3/a", "https://[fc00::1]", "https://[::ffff:127.0.0.1]", "https://169.254.169.254", "http://169.254.169.254/latest", "https://100.64.0.1", "https://[2002::1]", "https://[64:ff9b::1]", "ftp://example.com/a"} {
		if PublicHTTPS(raw) {
			t.Errorf("accepted %s", raw)
		}
	}
	for _, raw := range []string{"https://example.com/a", "http://example.com/a", "http://example.com:8080/a", "http://1.1.1.1/a"} {
		if !PublicHTTPS(raw) {
			t.Fatalf("public URL refused: %s", raw)
		}
	}
	client := NewPublicClient(time.Second)
	defer client.CloseIdleConnections()
	transport := client.Transport.(publicTransport)
	if transport.Proxy != nil || transport.DialTLSContext != nil {
		t.Fatal("unexpected dial path")
	}
	for _, address := range []string{"127.0.0.1:443", "10.1.2.3:443", "192.168.0.1:443", "[::1]:443", "[fe80::1]:443", "[::ffff:172.16.0.1]:443"} {
		conn, err := transport.DialContext(t.Context(), "tcp", address)
		if conn != nil {
			conn.Close()
		}
		if !errors.Is(err, ErrPublicHTTPS) {
			t.Fatalf("%s: %v", address, err)
		}
	}
}

func TestPublicRedirectBlocked(t *testing.T) {
	// Redirect a synthetic public origin using a local TLS fixture. Only
	// the first dial is replaced. Subsequent private targets must fail before dial.
	for _, target := range []string{"https://127.0.0.1/private", "http://10.1.2.3/downgrade", "http://169.254.169.254/latest"} {
		first := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target, 302) }))
		client := NewPublicClient(time.Second)
		tr := client.Transport.(publicTransport)
		tr.TLSClientConfig = first.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
		tr.TLSClientConfig.ServerName = "example.com"
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if addr != "example.com:443" {
				t.Error("redirect reached dialer")
				return nil, errors.New("unexpected peer")
			}
			return (&net.Dialer{}).DialContext(ctx, network, first.Listener.Addr().String())
		}
		_, err := client.Get("https://example.com/start")
		first.Close()
		client.CloseIdleConnections()
		if !errors.Is(err, ErrPublicHTTPS) {
			t.Fatal(err)
		}
	}
}

func TestPublicDowngradeStripsHeaders(t *testing.T) {
	var cleartext http.Header
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cleartext = r.Header.Clone()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer plain.Close()
	var kept string
	tlsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/down":
			http.Redirect(w, r, "http://cdn.example.com/landed", http.StatusFound)
		case "/post":
			http.Redirect(w, r, "http://cdn.example.com/landed", http.StatusTemporaryRedirect)
		case "/same":
			kept = r.Header.Get("Authorization")
			w.WriteHeader(http.StatusNoContent)
		case "/same-port":
			http.Redirect(w, r, "https://example.com:443/same", http.StatusFound)
		default:
			http.Redirect(w, r, "/same", http.StatusFound)
		}
	}))
	defer tlsSrv.Close()

	client := NewPublicClient(2 * time.Second)
	defer client.CloseIdleConnections()
	tr := client.Transport.(publicTransport)
	tr.TLSClientConfig = tlsSrv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	tr.TLSClientConfig.ServerName = "example.com"
	plainAddr := plain.Listener.Addr().String()
	tlsAddr := tlsSrv.Listener.Addr().String()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		switch addr {
		case "example.com:443":
			return (&net.Dialer{}).DialContext(ctx, network, tlsAddr)
		case "cdn.example.com:80":
			return (&net.Dialer{}).DialContext(ctx, network, plainAddr)
		default:
			t.Errorf("unexpected dial %s", addr)
			return nil, errors.New("unexpected peer")
		}
	}
	req, err := http.NewRequest(http.MethodGet, "https://example.com/down", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer secret")
	req.Header.Set("Cookie", "sid=1")
	req.Header.Set("Referer", "https://example.com/watch?token=1")
	req.Header.Set("User-Agent", "fixture")
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if cleartext.Get("Authorization") != "" || cleartext.Get("Cookie") != "" || cleartext.Get("Referer") != "" {
		t.Fatalf("sensitive header survived downgrade: %v", cleartext)
	}
	if cleartext.Get("User-Agent") != "fixture" {
		t.Fatalf("User-Agent = %q", cleartext.Get("User-Agent"))
	}

	same, err := http.NewRequest(http.MethodGet, "https://example.com/start", nil)
	if err != nil {
		t.Fatal(err)
	}
	same.Header.Set("Authorization", "Bearer keep")
	resp, err = client.Do(same)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if kept != "Bearer keep" {
		t.Fatalf("same-origin auth = %q", kept)
	}

	kept = ""
	samePort, err := http.NewRequest(http.MethodGet, "https://example.com/same-port", nil)
	if err != nil {
		t.Fatal(err)
	}
	samePort.Header.Set("Authorization", "Bearer keep-port")
	resp, err = client.Do(samePort)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if kept != "Bearer keep-port" {
		t.Fatalf("same-origin explicit default port auth = %q", kept)
	}

	body := strings.NewReader("secret")
	post, err := http.NewRequest(http.MethodPost, "https://example.com/post", body)
	if err != nil {
		t.Fatal(err)
	}
	post.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("secret")), nil }
	post.ContentLength = int64(len("secret"))
	post.Header.Set("Authorization", "Bearer secret")
	cleartext = nil
	_, err = client.Do(post)
	if !errors.Is(err, ErrPublicHTTPS) {
		t.Fatal(err)
	}
	if cleartext != nil {
		t.Fatal("307 POST reached cleartext")
	}
}
