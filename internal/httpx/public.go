package httpx

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
)

var ErrPublicHTTPS = errors.New("JAR 请求仅允许公网 HTTP 或 HTTPS")

// Match the isolated Android broker, including transition, documentation,
// carrier-grade NAT and benchmark address space.
var specialNetworks = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"),
	netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("192.0.2.0/24"),
	netip.MustParsePrefix("192.88.99.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("198.51.100.0/24"), netip.MustParsePrefix("203.0.113.0/24"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("2001::/23"),
	netip.MustParsePrefix("2001:db8::/32"), netip.MustParsePrefix("2002::/16"),
	netip.MustParsePrefix("3fff::/20"),
}

func publicIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.Zone() != "" || (ip.Is6() && ip.As16()[0]&0xe0 != 0x20) {
		return false
	}
	for _, prefix := range specialNetworks {
		if prefix.Contains(ip) {
			return false
		}
	}
	return true
}

// PublicHTTPS allows public http and https URLs. The name is historical.
// It rejects unsafe literals early. Hostnames are checked again after DNS
// resolution by the socket control hook below.
func PublicHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Opaque != "" {
		return false
	}
	host := strings.ToLower(strings.TrimRight(u.Hostname(), "."))
	if ip, err := netip.ParseAddr(host); err == nil {
		return publicIP(ip)
	}
	if !strings.Contains(host, ".") || strings.ContainsAny(host, ":%") || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	for _, suffix := range []string{".local", ".localhost", ".internal", ".arpa", ".lan"} {
		if strings.HasSuffix(host, suffix) {
			return false
		}
	}
	return true
}

// ControlContext receives the actual numeric peer before connect, including
// every fallback address. No second hostname lookup and no proxy/PAC hop.
func checkPublicPeer(_ context.Context, _, address string, _ syscall.RawConn) error {
	peer, err := netip.ParseAddrPort(address)
	if err != nil || !publicIP(peer.Addr()) {
		return ErrPublicHTTPS
	}
	return nil
}

type publicTransport struct{ *http.Transport }

func (t publicTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL == nil || !PublicHTTPS(r.URL.String()) {
		return nil, ErrPublicHTTPS
	}
	if err := guardRedirect(r); err != nil {
		return nil, err
	}
	return t.Transport.RoundTrip(r)
}

func defaultPort(scheme string) string {
	switch {
	case strings.EqualFold(scheme, "https"):
		return "443"
	case strings.EqualFold(scheme, "http"):
		return "80"
	default:
		return ""
	}
}

func effectivePort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	return defaultPort(u.Scheme)
}

func sameHostPort(a, b *url.URL) bool {
	if !strings.EqualFold(a.Hostname(), b.Hostname()) {
		return false
	}
	pa, pb := effectivePort(a), effectivePort(b)
	if pa == pb {
		return true
	}
	return !strings.EqualFold(a.Scheme, b.Scheme) && pa == defaultPort(a.Scheme) && pb == defaultPort(b.Scheme)
}

// guardRedirect strips credentials when a hop leaves the origin or
// downgrades HTTPS to HTTP, and refuses to replay a POST body on those hops.
func guardRedirect(r *http.Request) error {
	if r.Response == nil || r.Response.Request == nil || r.Response.Request.URL == nil || r.URL == nil {
		return nil
	}
	from, to := r.Response.Request.URL, r.URL
	cross := !sameHostPort(from, to)
	schemeChange := !strings.EqualFold(from.Scheme, to.Scheme)
	downgrade := strings.EqualFold(from.Scheme, "https") && strings.EqualFold(to.Scheme, "http")
	if !cross && !schemeChange {
		return nil
	}
	if r.Method == http.MethodPost && (r.Response.StatusCode == http.StatusTemporaryRedirect ||
		r.Response.StatusCode == http.StatusPermanentRedirect) {
		return ErrPublicHTTPS
	}
	if !cross && !downgrade {
		return nil
	}
	for _, name := range []string{
		"Authorization", "Www-Authenticate", "Cookie", "Cookie2",
		"Proxy-Authorization", "Proxy-Authenticate",
	} {
		r.Header.Del(name)
	}
	if ref := r.Header.Get("Referer"); ref != "" {
		u, err := url.Parse(ref)
		foreign := err != nil || !sameHostPort(u, to)
		refDowngrade := err == nil && strings.EqualFold(u.Scheme, "https") && strings.EqualFold(to.Scheme, "http")
		if foreign || refDowngrade {
			r.Header.Del("Referer")
		}
	}
	return nil
}

// NewPublicClient has a separate pool so ordinary LAN connections cannot
// bypass the dial check. RoundTrip checks every redirect as well.
func NewPublicClient(timeout time.Duration) *http.Client {
	d := net.Dialer{Timeout: DefaultDialTimeout, KeepAlive: DefaultKeepAlive, ControlContext: checkPublicPeer}
	t := &http.Transport{DialContext: d.DialContext, ForceAttemptHTTP2: true,
		TLSHandshakeTimeout: DefaultTLSHandshakeTimeout, IdleConnTimeout: DefaultIdleConnTimeout,
		MaxIdleConns: DefaultMaxIdleConns, MaxIdleConnsPerHost: DefaultMaxIdleConnsPerHost,
		DisableCompression: timeout == 0}
	return &http.Client{Transport: publicTransport{t}, Timeout: timeout}
}
