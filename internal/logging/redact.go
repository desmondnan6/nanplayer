package logging

import (
	"log/slog"
	"net/url"
	"regexp"
	"strings"

	"github.com/arixbit/xiaomu-mobile/internal/httpx"
)

// URL returns a "url" attr holding httpx.SanitizeURL(u): scheme, host
// and path only — never query, fragment or userinfo (docs/logging.md §5.2).
func URL(u *url.URL) slog.Attr {
	return slog.String("url", httpx.SanitizeURL(u))
}

// Host returns a "host" attr holding only the URL host — the default
// for media playback addresses (§5.2).
func Host(u *url.URL) slog.Attr {
	if u == nil {
		return slog.String("host", "")
	}
	return slog.String("host", u.Host)
}

// Err returns an "error" attr holding the redacted error string (§5.3).
func Err(err error) slog.Attr {
	if err == nil {
		return slog.String("error", "")
	}
	return slog.String("error", SanitizeText(err.Error()))
}

var (
	// scheme://... up to whitespace or a quote; replaced by its
	// SanitizeURL form so embedded queries never reach disk.
	urlPattern = regexp.MustCompile(`https?://[^\s"'<>]+`)
	// key=value / key: value credential shapes (§5.4).
	secretPattern = regexp.MustCompile(`(?i)\b(token|access_token|refresh_token|password|passwd|pwd|cookie|authorization|api_key|apikey|secret|session|sign)\b(\s*[:=]\s*)[^\s,;&"']+`)
	// Authorization: Bearer xxx
	bearerPattern = regexp.MustCompile(`(?i)\bBearer\s+[^\s,;"']+`)
	// Bare JWT-shaped strings (three base64url segments).
	jwtPattern = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b`)
)

// SanitizeText strips credential-shaped substrings from arbitrary
// text (error strings, panic values, log messages): URLs lose their
// query/fragment, credential key-values become ***, bearer tokens and
// JWTs are masked. It is the shared stripper behind Err() and the
// pre-write fallback scan (§5.3, §5.4).
func SanitizeText(s string) string {
	if s == "" {
		return s
	}
	s = urlPattern.ReplaceAllStringFunc(s, func(m string) string {
		u, err := url.Parse(m)
		if err != nil {
			return "***"
		}
		return httpx.SanitizeURL(u)
	})
	s = bearerPattern.ReplaceAllString(s, "Bearer ***")
	s = secretPattern.ReplaceAllString(s, "$1$2***")
	s = jwtPattern.ReplaceAllString(s, "***")
	return s
}

// sanitizeAttr applies SanitizeText to every string value in an attr
// (recursing into groups) — the pre-write fallback scan (§5.4).
func sanitizeAttr(a slog.Attr) slog.Attr {
	v := a.Value.Resolve()
	switch v.Kind() {
	case slog.KindString:
		if strings.ContainsAny(v.String(), "=:/") || secretPattern.MatchString(v.String()) {
			return slog.String(a.Key, SanitizeText(v.String()))
		}
		return a
	case slog.KindGroup:
		group := v.Group()
		out := make([]slog.Attr, len(group))
		for i, ga := range group {
			out[i] = sanitizeAttr(ga)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(out...)}
	default:
		return a
	}
}
