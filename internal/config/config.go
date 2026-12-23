// Package config loads a TVBox-style config the user points at.
//
// It distinguishes a FongMi depot (a urls list of lines) from a single
// config, accepts JSON with comments and trailing commas, unwraps
// JPEG/PNG bodies that carry prefix**base64, and falls back from HTTP to
// HTTPS. Relative api, ext and spider paths are resolved against the
// config URL. Jars are never downloaded.
package config

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/fileurl"
	"github.com/arixbit/xiaomu-mobile/internal/httpx"
	"github.com/arixbit/xiaomu-mobile/internal/iptv"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/urljoin"
)

const maxBytes = 32 << 20

// Kind is how a site is driven.
type Kind string

const (
	KindXML      Kind = "xml"      // type 0, XML CMS
	KindJSON     Kind = "json"     // type 1, JSON CMS
	KindDRPY2    Kind = "drpy2"    // type 3, drpy2 engine plus a rule
	KindFongMi   Kind = "fongmi"   // type 3, FongMi class spider
	KindXBPQ     Kind = "xbpq"     // csp_XBPQ text rules interpreted natively
	KindAList    Kind = "alist"    // csp_Alist / alist.js over standard AList HTTP API
	KindPanShare Kind = "panshare" // csp_*Share plaintext cloud-drive share lists
	KindPanWeb   Kind = "panweb"   // plaintext-URL Wogg-style cloud-drive resource sites
	KindCSP      Kind = "csp"      // csp_ jar class, Android only
	KindPython   Kind = "python"   // .py spider, not supported
	KindUnknown  Kind = "unknown"
)

// Unsupported reports kinds this prototype does not run.
func (k Kind) Unsupported() bool {
	switch k {
	case KindCSP, KindPython, KindUnknown:
		return true
	default:
		return false
	}
}

// Line is one entry of a depot.
type Line struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Site is one video site with paths already resolved.
type Site struct {
	Flags      []string        `json:"-"`
	Key        string          `json:"key"`
	Name       string          `json:"name"`
	Type       int             `json:"type"`
	API        string          `json:"api"`
	Ext        string          `json:"ext"`
	Jar        string          `json:"jar,omitempty"`
	Kind       Kind            `json:"kind"`
	Searchable json.RawMessage `json:"searchable,omitempty"`
}

// ExtKey keeps arbitrary spider initialization data out of history and favorites.
func (s Site) ExtKey() string {
	if s.Kind == KindCSP && s.Ext != "" {
		return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(s.Ext)))
	}
	return s.Ext
}

// SearchEnabled honors TVBox's optional numeric, string or boolean search flag.
// Omitted flags keep legacy sites searchable.
func (s Site) SearchEnabled() bool {
	value := strings.TrimSpace(string(s.Searchable))
	var text string
	if json.Unmarshal(s.Searchable, &text) == nil {
		value = strings.TrimSpace(text)
	}
	return value != "0" && !strings.EqualFold(value, "false")
}

// Parser is a TVBox web (type 0) or JSON (type 1) playback resolver.
type Parser struct {
	Name string          `json:"name"`
	Type int             `json:"type"`
	URL  string          `json:"url"`
	Ext  json.RawMessage `json:"ext,omitempty"`
}

// Config is a single (non-depot) configuration.
type Config struct {
	Parsers   []Parser      `json:"parses,omitempty"`
	Flags     []string      `json:"flags,omitempty"`
	URL       string        `json:"url"`
	Spider    string        `json:"spider,omitempty"`
	Sites     []Site        `json:"sites"`
	Lives     []iptv.Source `json:"lives,omitempty"`
	Notice    string        `json:"notice,omitempty"`
	FromDepot bool          `json:"-"`
	Line      string        `json:"-"`
	Lines     []Line        `json:"-"` // available choices when this document is a depot
}

// Response is one HTTP response used to load a config.
type Response struct {
	Status      int
	ContentType string
	Body        []byte
	URL         string // final URL after redirects; empty means the request URL
}

// Fetcher loads one URL. Tests supply a map; the CLI uses HTTPFetcher.
type Fetcher func(ctx context.Context, u string) (Response, error)

// HTTPFetcher downloads with a plain user agent. file: URLs are read from
// disk. The client follows redirects.
func HTTPFetcher(client *http.Client) Fetcher {
	return httpFetcher(client, nil)
}

var ipv4ConfigClient = sync.OnceValue(func() *http.Client {
	transport := httpx.NewTransport()
	dial := transport.DialContext
	transport.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) {
		return dial(ctx, "tcp4", addr)
	}
	return &http.Client{Transport: transport, Timeout: 30 * time.Second}
})

func failedIPv6Connection(err error) bool {
	var op *net.OpError
	if !errors.As(err, &op) {
		return false
	}
	addr, ok := op.Addr.(*net.TCPAddr)
	return ok && addr != nil && isIPv6(addr.IP)
}

func isIPv6(ip net.IP) bool {
	return ip.To16() != nil && ip.To4() == nil
}

func getConfigResponse(client *http.Client, req *http.Request, fallback func() *http.Client) (*http.Response, error) {
	if fallback == nil {
		return client.Do(req)
	}
	var connectedIPv6 atomic.Bool
	ctx := req.Context()
	traced := httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		ConnectDone: func(_, addr string, err error) {
			if err == nil {
				host, _, _ := net.SplitHostPort(addr)
				connectedIPv6.Store(isIPv6(net.ParseIP(host)))
			}
		},
	})
	resp, err := client.Do(req.WithContext(traced))
	if err != nil && ctx.Err() == nil && (failedIPv6Connection(err) || (connectedIPv6.Load() && isNetworkTimeout(err))) {
		return fallback().Do(req)
	}
	return resp, err
}

func isNetworkTimeout(err error) bool {
	var networkError net.Error
	return errors.As(err, &networkError) && networkError.Timeout()
}

func httpFetcher(client *http.Client, headers map[string]string) Fetcher {
	return httpFetcherTimeout(client, headers, 30*time.Second)
}

// httpFetcherTimeout is httpFetcher with a caller-chosen timeout, for
// playlist hosts that are slow but still usable.
func httpFetcherTimeout(client *http.Client, headers map[string]string, timeout time.Duration) Fetcher {
	var fallback func() *http.Client
	if client == nil {
		client = httpx.NewClient(timeout)
		fallback = ipv4ConfigClient
	}
	return func(ctx context.Context, raw string) (Response, error) {
		if strings.HasPrefix(raw, "file://") {
			p, err := fileurl.Path(raw)
			if err != nil {
				return Response{}, err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return Response{}, err
			}
			return Response{Status: 200, Body: b, URL: raw}, nil
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
		if err != nil {
			return Response{}, err
		}
		req.Header.Set("User-Agent", "xiaomu/0.0.1")
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		resp, err := getConfigResponse(client, req, fallback)
		if err != nil {
			return Response{}, err
		}
		defer httpx.DrainAndClose(resp.Body)
		body, _, err := httpx.ReadLimit(resp.Body, resp.ContentLength, maxBytes)
		if err != nil {
			return Response{}, err
		}
		final := raw
		if resp.Request != nil && resp.Request.URL != nil {
			final = resp.Request.URL.String()
		}
		return Response{Status: resp.StatusCode, ContentType: resp.Header.Get("Content-Type"), Body: body, URL: final}, nil
	}
}

// Load fetches pageURL, selects line when the document is a depot, and
// returns the resolved config. line is the depot entry name; empty uses
// the first line.
func Load(ctx context.Context, pageURL, line string, fetch Fetcher) (*Config, error) {
	return load(ctx, pageURL, line, fetch, 0)
}

func load(ctx context.Context, pageURL, line string, fetch Fetcher, depth int) (*Config, error) {
	if depth > 4 {
		return nil, fmt.Errorf("config: depot nested too deep at %s", pageURL)
	}
	cfg, err := Read(ctx, pageURL, fetch)
	if err != nil {
		return nil, err
	}
	if len(cfg.Lines) == 0 {
		return cfg, nil
	}
	picked, err := pickLine(cfg.Lines, line)
	if err != nil {
		return nil, err
	}
	cfg, err = load(ctx, picked.URL, "", fetch, depth+1)
	if err != nil {
		return nil, err
	}
	cfg.FromDepot, cfg.Line = true, picked.Name
	return cfg, nil
}

type readFlight struct {
	done    chan struct{}
	cancel  context.CancelFunc
	waiters int
	cfg     *Config
	err     error
}

type readFlightGroup struct {
	mu       sync.Mutex
	inFlight map[string]*readFlight
}

var sharedReadFlights = &readFlightGroup{}

func (g *readFlightGroup) do(ctx context.Context, key string, fn func(context.Context) (*Config, error)) (*Config, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	g.mu.Lock()
	flight, ok := g.inFlight[key]
	if ok {
		flight.waiters++
		g.mu.Unlock()
	} else {
		fctx, fcancel := context.WithTimeout(context.Background(), 30*time.Second)
		flight = &readFlight{
			done:    make(chan struct{}),
			cancel:  fcancel,
			waiters: 1,
		}
		if g.inFlight == nil {
			g.inFlight = map[string]*readFlight{}
		}
		g.inFlight[key] = flight
		g.mu.Unlock()
		go func() {
			defer func() {
				fcancel()
				g.mu.Lock()
				if g.inFlight[key] == flight {
					delete(g.inFlight, key)
				}
				close(flight.done)
				g.mu.Unlock()
			}()
			defer logging.Recover("readConfig", &flight.err)
			flight.cfg, flight.err = fn(fctx)
		}()
	}

	select {
	case <-flight.done:
		if flight.cfg != nil {
			cp := *flight.cfg
			return &cp, flight.err
		}
		return nil, flight.err
	case <-ctx.Done():
		g.mu.Lock()
		flight.waiters--
		if flight.waiters == 0 {
			flight.cancel()
			if g.inFlight[key] == flight {
				delete(g.inFlight, key)
			}
		}
		g.mu.Unlock()
		return nil, ctx.Err()
	}
}

// Read loads one document without choosing a depot line. Lines and Sites have
// resolved URLs; callers can present the choices before fetching another file.
func Read(ctx context.Context, pageURL string, fetch Fetcher) (*Config, error) {
	if extOf(pageURL) == ".jar" {
		return nil, fmt.Errorf("config: refusing to download jar %s", pageURL)
	}
	if fetch == nil && (strings.HasPrefix(pageURL, "http://") || strings.HasPrefix(pageURL, "https://")) {
		return sharedReadFlights.do(ctx, pageURL, func(fctx context.Context) (*Config, error) {
			return readDoc(fctx, pageURL, HTTPFetcher(nil))
		})
	}
	if fetch == nil {
		fetch = HTTPFetcher(nil)
	}
	return readDoc(ctx, pageURL, fetch)
}

func readDoc(ctx context.Context, pageURL string, fetch Fetcher) (*Config, error) {
	res, err := fetchFallback(ctx, pageURL, fetch)
	if err != nil {
		return nil, err
	}
	base := res.URL
	if base == "" {
		base = pageURL
	}
	body, err := Decode(res.Body)
	if err != nil {
		return nil, fmt.Errorf("config: %s: HTTP %d%s: %w", pageURL, res.Status, contentTypeDetail(res.ContentType), err)
	}
	if !looksLikeJSON(body) {
		what := "返回的内容不是 TVBox 配置 JSON 或 IPTV 频道列表，请检查配置地址"
		if strings.HasPrefix(strings.TrimSpace(string(body)), "<") || strings.Contains(strings.ToLower(res.ContentType), "html") {
			what = "返回的是 HTML 页面，不是 TVBox 配置 JSON，请检查配置地址"
		} else if pl, err := iptv.ParsePlaylist(base, body); err == nil {
			return &Config{URL: base, Lives: []iptv.Source{{Name: "IPTV 直播", EPG: pl.EPG, Channels: pl.Channels}}}, nil
		}
		return nil, fmt.Errorf("config: %s: HTTP %d%s: %s", pageURL, res.Status, contentTypeDetail(res.ContentType), what)
	}
	clean := Strip(body)
	if strings.HasPrefix(strings.TrimSpace(string(clean)), "[") {
		lives, err := iptv.ParseSources(base, clean)
		if err != nil {
			return nil, err
		}
		return &Config{URL: base, Lives: lives}, nil
	}
	var head struct {
		URLs   []Line          `json:"urls"`
		Sites  json.RawMessage `json:"sites"`
		Spider string          `json:"spider"`
		Notice string          `json:"notice"`
		Lives  json.RawMessage `json:"lives"`
	}
	if err := json.Unmarshal(clean, &head); err != nil {
		return nil, fmt.Errorf("config: parse %s: HTTP %d%s: %w", pageURL, res.Status, contentTypeDetail(res.ContentType), err)
	}
	if isDepot(head.URLs, head.Sites) && (len(head.Lives) == 0 || string(head.Lives) == "null") {
		for i := range head.URLs {
			head.URLs[i].URL = urljoin.Join(base, strings.TrimSpace(head.URLs[i].URL))
		}
		return &Config{URL: base, Lines: head.URLs, FromDepot: true}, nil
	}
	return buildConfig(base, clean, head.Spider, head.Notice)
}

func isDepot(urls []Line, sites json.RawMessage) bool {
	if len(urls) == 0 {
		return false
	}
	s := bytesTrim(sites)
	return len(s) == 0 || string(s) == "null"
}

func bytesTrim(b []byte) []byte {
	return []byte(strings.TrimSpace(string(b)))
}

func pickLine(lines []Line, name string) (Line, error) {
	if len(lines) == 0 {
		return Line{}, fmt.Errorf("config: depot has no lines")
	}
	if strings.TrimSpace(name) == "" {
		return lines[0], nil
	}
	var names []string
	for _, ln := range lines {
		if ln.Name == name {
			return ln, nil
		}
		names = append(names, ln.Name)
	}
	return Line{}, fmt.Errorf("config: line %q not found (%s)", name, strings.Join(names, ", "))
}

func buildConfig(base string, clean []byte, spider, notice string) (*Config, error) {
	var raw struct {
		Parsers []Parser        `json:"parses"`
		Flags   []string        `json:"flags"`
		Lives   json.RawMessage `json:"lives"`
		Sites   []struct {
			Key        string          `json:"key"`
			Name       string          `json:"name"`
			Type       int             `json:"type"`
			API        string          `json:"api"`
			Ext        json.RawMessage `json:"ext"`
			Jar        string          `json:"jar"`
			Searchable json.RawMessage `json:"searchable"`
		} `json:"sites"`
	}
	if err := json.Unmarshal(clean, &raw); err != nil {
		return nil, fmt.Errorf("config: parse sites: %w", err)
	}
	cfg := &Config{
		URL:     base,
		Spider:  resolveSpider(base, spider),
		Notice:  notice,
		Parsers: raw.Parsers, Flags: raw.Flags,
	}
	for i := range cfg.Parsers {
		cfg.Parsers[i].URL = urljoin.Join(base, cfg.Parsers[i].URL)
	}
	var err error
	cfg.Lives, err = iptv.ParseSources(base, raw.Lives)
	if err != nil {
		return nil, fmt.Errorf("config: 读取直播配置：%w", err)
	}
	for _, s := range raw.Sites {
		api := resolveMaybe(base, s.API)
		ext := extString(base, s.Ext)
		jar := resolveSpider(base, s.Jar)
		if jar == "" {
			jar = cfg.Spider
		}
		cfg.Sites = append(cfg.Sites, Site{
			Key:        s.Key,
			Name:       s.Name,
			Type:       s.Type,
			API:        api,
			Ext:        ext,
			Jar:        jar,
			Flags:      cfg.Flags,
			Kind:       Classify(s.Type, api, ext, ""),
			Searchable: s.Searchable,
		})
	}
	return cfg, nil
}

func extString(base string, raw json.RawMessage) string {
	s := bytesTrim(raw)
	if len(s) == 0 || string(s) == "null" {
		return ""
	}
	var text string
	if json.Unmarshal(s, &text) == nil {
		return resolveExtString(base, text)
	}
	return string(s)
}

func resolveExtString(base, text string) string {
	if !strings.Contains(text, "$$$") {
		return resolveMaybe(base, text)
	}
	parts := strings.Split(text, "$$$")
	for i, part := range parts {
		parts[i] = resolveMaybe(base, part)
	}
	return strings.Join(parts, "$$$")
}

func resolveSpider(base, v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	parts := strings.Split(v, ";")
	parts[0] = resolveMaybe(base, parts[0])
	return strings.Join(parts, ";")
}

// resolveMaybe rewrites relative paths and leaves csp_ names and ordinary
// strings alone.
func resolveMaybe(base, ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || isCSP(ref) {
		return ref
	}
	if strings.Contains(ref, "://") {
		return ref
	}
	if strings.HasPrefix(ref, "./") || strings.HasPrefix(ref, "../") || strings.HasPrefix(ref, "/") || strings.Contains(ref, "/") || extOf(ref) != "" {
		return urljoin.Join(base, ref)
	}
	return ref
}

func fetchFallback(ctx context.Context, raw string, fetch Fetcher) (Response, error) {
	res, err := fetch(ctx, raw)
	if shouldHTTPSFallback(ctx, res, err) && strings.HasPrefix(strings.ToLower(raw), "http://") {
		alt := "https://" + raw[len("http://"):]
		res2, err2 := fetch(ctx, alt)
		if !failed(res2, err2) {
			return res2, nil
		}
	}
	if err != nil {
		return Response{}, fmt.Errorf("config: get %s: %w", raw, err)
	}
	if res.Status < 200 || res.Status >= 300 {
		return Response{}, fmt.Errorf("config: get %s: HTTP %d%s", raw, res.Status, contentTypeDetail(res.ContentType))
	}
	return res, nil
}

// shouldHTTPSFallback limits http:// -> https:// retries to transport errors
// (such as connection refused/reset on port 80) or explicit HTTPS-upgrade HTTP
// statuses (400/426). Definite server responses like 404/403/502 or canceled
// contexts must not trigger a second slow round trip.
func shouldHTTPSFallback(ctx context.Context, res Response, err error) bool {
	if ctx != nil && ctx.Err() != nil {
		return false
	}
	if err != nil {
		return true
	}
	return res.Status == http.StatusBadRequest || res.Status == http.StatusUpgradeRequired
}

func contentTypeDetail(contentType string) string {
	if contentType == "" {
		return ""
	}
	return fmt.Sprintf(" (Content-Type %q)", contentType)
}

func failed(res Response, err error) bool {
	return err != nil || res.Status < 200 || res.Status >= 300
}

// Classify decides how a site runs. source is an optional snippet of the
// api script; empty means classify from the paths alone.
func Classify(typ int, api, ext, source string) Kind {
	if extOf(api) == ".py" || extOf(ext) == ".py" {
		return KindPython
	}
	if isAListScript(api) {
		return KindAList
	}
	if isCSP(api) {
		name := strings.Split(path.Base(api), ";")[0]
		switch {
		case name == "csp_XBPQ":
			return KindXBPQ
		case strings.EqualFold(name, "csp_Alist"):
			if strings.TrimSpace(ext) != "" {
				return KindAList
			}
			return KindCSP
		case isPanShareCSP(name):
			if hasPlaintextListExt(ext) {
				return KindPanShare
			}
			return KindCSP
		case isPanWebCSP(name):
			if len(PanWebURLs(ext)) != 0 {
				return KindPanWeb
			}
			return KindCSP
		default:
			return KindCSP
		}
	}
	switch typ {
	case 0:
		return KindXML
	case 1:
		return KindJSON
	case 3:
		return classifyJS(api, ext, source)
	default:
		return KindUnknown
	}
}

func isAListScript(api string) bool {
	if extOf(api) != ".js" {
		return false
	}
	base := strings.ToLower(path.Base(stripQuery(api)))
	return base == "alist.js" || base == "alist.min.js"
}

func isPanShareCSP(name string) bool {
	switch strings.ToLower(name) {
	case "csp_quarkshare", "csp_ucshare", "csp_alishare", "csp_baidushare", "csp_p115share", "csp_pushshare":
		return true
	default:
		return false
	}
}

func isPanWebCSP(name string) bool {
	switch strings.ToLower(name) {
	case "csp_wogg", "csp_wobg", "csp_wo4k", "csp_panta", "csp_xpanpan":
		return true
	default:
		return false
	}
}

func hasPlaintextListExt(ext string) bool {
	for _, part := range strings.Split(ext, "$$$") {
		p := strings.TrimSpace(part)
		l := strings.ToLower(p)
		if !(strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") || strings.HasPrefix(l, "file://")) {
			continue
		}
		if strings.Contains(l, "token.json") || strings.Contains(l, "token.txt") {
			continue
		}
		e := extOf(p)
		if e == ".txt" || e == ".json" {
			return true
		}
	}
	return false
}

// PanWebURLs returns the site roots in configuration order. Wogg's site
// array lists mirrors. In legacy $$$ fields only the first site is a root.
func PanWebURLs(ext string) []string {
	ext = strings.TrimSpace(ext)
	var fields struct {
		Site []string `json:"site"`
	}
	mirrors := strings.HasPrefix(ext, "{")
	if mirrors {
		if json.Unmarshal([]byte(ext), &fields) != nil {
			return nil
		}
	} else {
		fields.Site = strings.Split(ext, "$$$")
	}
	var roots []string
	seen := make(map[string]bool)
	for _, part := range fields.Site {
		u, err := url.Parse(strings.TrimSpace(part))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil {
			continue
		}
		u.Path = strings.TrimRight(u.Path, "/")
		switch strings.ToLower(path.Ext(u.Path)) {
		case ".json", ".txt", ".js":
			continue
		}
		root := u.String()
		if !seen[root] {
			roots = append(roots, root)
			seen[root] = true
		}
		if !mirrors {
			break
		}
	}
	return roots
}

func classifyJS(api, ext, source string) Kind {
	if extOf(api) != ".js" && extOf(ext) != ".js" {
		return KindUnknown
	}
	if strings.Contains(source, "extends Spider") {
		return KindFongMi
	}
	base := strings.ToLower(path.Base(stripQuery(api)))
	if strings.Contains(base, "drpy") || strings.Contains(source, "var rule") || strings.Contains(source, "let rule") {
		return KindDRPY2
	}
	// A shared engine plus a separate rule file.
	if extOf(api) == ".js" && extOf(ext) == ".js" {
		return KindDRPY2
	}
	if extOf(api) == ".js" {
		return KindFongMi
	}
	return KindUnknown
}

func isCSP(api string) bool {
	api = strings.TrimSpace(api)
	base := path.Base(stripQuery(api))
	if i := strings.IndexByte(base, ';'); i >= 0 {
		base = base[:i]
	}
	return strings.HasPrefix(base, "csp_") && !strings.Contains(base, ".")
}

func extOf(ref string) string {
	ref = strings.TrimSpace(ref)
	if ref == "" || strings.HasPrefix(ref, "{") || strings.HasPrefix(ref, "[") {
		return ""
	}
	ref = stripQuery(ref)
	if i := strings.IndexByte(ref, ';'); i >= 0 {
		ref = ref[:i]
	}
	if u, err := url.Parse(ref); err == nil && u.Path != "" {
		ref = u.Path
	}
	return strings.ToLower(path.Ext(ref))
}

func stripQuery(ref string) string {
	if i := strings.IndexAny(ref, "?#"); i >= 0 {
		return ref[:i]
	}
	return ref
}
