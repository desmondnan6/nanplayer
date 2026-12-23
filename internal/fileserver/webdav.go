package fileserver

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// WebDAVConfig is one user-added WebDAV server. BaseURL may carry a
// path prefix (e.g. https://example.com/dav). Password stays in
// memory only; it is never logged or put in a URL.
type WebDAVConfig struct {
	BaseURL  string
	Username string
	Password string
}

type webdavClient struct {
	base *url.URL
	user string
	pass string
	hc   *http.Client
}

// NewWebDAV validates the address and returns a client. It does not
// connect; call List to test the server and credentials.
func NewWebDAV(cfg WebDAVConfig) (Client, error) {
	raw := strings.TrimSpace(cfg.BaseURL)
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, errors.New("请填写正确的服务器地址")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("地址里的端口不对，请填 1–65535 之间的数字")
		}
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	u.Path = strings.TrimSuffix(u.Path, "/")
	return &webdavClient{
		base: u, user: strings.TrimSpace(cfg.Username), pass: cfg.Password,
		hc: &http.Client{},
	}, nil
}

func (c *webdavClient) Close() error {
	c.hc.CloseIdleConnections()
	return nil
}

// fileURL builds the absolute URL of a relative entry path, escaping
// each segment.
func (c *webdavClient) fileURL(rel string) string {
	u := *c.base
	segs := []string{}
	if u.Path != "" {
		segs = append(segs, strings.Split(strings.Trim(u.Path, "/"), "/")...)
	}
	if rel = cleanDir(rel); rel != "" {
		segs = append(segs, strings.Split(rel, "/")...)
	}
	escaped := make([]string, len(segs))
	for i, s := range segs {
		escaped[i] = url.PathEscape(s)
	}
	u.Path = "/" + strings.Join(segs, "/")
	u.RawPath = "/" + strings.Join(escaped, "/")
	if u.RawPath == u.Path {
		u.RawPath = ""
	}
	return u.String()
}

// do sends one request with Basic auth, retrying once with Digest
// auth when the server challenges for it. The body must be
// replayable (nil or a strings.Reader via getBody).
func (c *webdavClient) do(req *http.Request) (*http.Response, error) {
	if c.user != "" || c.pass != "" {
		req.SetBasicAuth(c.user, c.pass)
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusUnauthorized {
		return resp, nil
	}
	challenge := resp.Header.Get("WWW-Authenticate")
	if !strings.HasPrefix(strings.ToLower(challenge), "digest") || c.user == "" {
		return resp, nil
	}
	auth, err := digestAuth(challenge, req.Method, req.URL.RequestURI(), c.user, c.pass)
	if err != nil {
		return resp, nil
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	retry := req.Clone(req.Context())
	if req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		retry.Body = body
	}
	retry.Header.Set("Authorization", auth)
	return c.hc.Do(retry)
}

// digestAuth answers one Digest challenge (MD5 or SHA-256, qop=auth
// or legacy no-qop).
func digestAuth(challenge, method, uri, user, pass string) (string, error) {
	params := map[string]string{}
	rest := strings.TrimSpace(challenge[len("digest"):])
	for rest != "" {
		rest = strings.TrimLeft(rest, ", ")
		if rest == "" {
			break
		}
		key, tail, ok := strings.Cut(rest, "=")
		if !ok {
			break
		}
		key = strings.ToLower(strings.TrimSpace(key))
		tail = strings.TrimLeft(tail, " ")
		var val string
		if strings.HasPrefix(tail, `"`) {
			end := strings.Index(tail[1:], `"`)
			if end < 0 {
				break
			}
			val, rest = tail[1:1+end], tail[1+end+1:]
		} else {
			val, rest, _ = strings.Cut(tail, ",")
			val = strings.TrimSpace(val)
		}
		params[key] = val
	}
	realm, nonce := params["realm"], params["nonce"]
	if nonce == "" {
		return "", errors.New("digest challenge without nonce")
	}
	algo := strings.ToUpper(params["algorithm"])
	hash := func(s string) string {
		if strings.HasPrefix(algo, "SHA-256") {
			sum := sha256.Sum256([]byte(s))
			return hex.EncodeToString(sum[:])
		}
		sum := md5.Sum([]byte(s))
		return hex.EncodeToString(sum[:])
	}
	ha1 := hash(user + ":" + realm + ":" + pass)
	ha2 := hash(method + ":" + uri)
	qop := ""
	for _, q := range strings.Split(params["qop"], ",") {
		if strings.TrimSpace(q) == "auth" {
			qop = "auth"
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, `Digest username=%q, realm=%q, nonce=%q, uri=%q`, user, realm, nonce, uri)
	if qop == "auth" {
		var raw [8]byte
		_, _ = rand.Read(raw[:])
		cnonce := hex.EncodeToString(raw[:])
		nc := "00000001"
		resp := hash(ha1 + ":" + nonce + ":" + nc + ":" + cnonce + ":auth:" + ha2)
		fmt.Fprintf(&b, `, qop=auth, nc=%s, cnonce=%q, response=%q`, nc, cnonce, resp)
	} else {
		resp := hash(ha1 + ":" + nonce + ":" + ha2)
		fmt.Fprintf(&b, `, response=%q`, resp)
	}
	if algo != "" {
		fmt.Fprintf(&b, `, algorithm=%s`, algo)
	}
	if opaque := params["opaque"]; opaque != "" {
		fmt.Fprintf(&b, `, opaque=%q`, opaque)
	}
	return b.String(), nil
}

const propfindBody = `<?xml version="1.0" encoding="utf-8"?>` +
	`<propfind xmlns="DAV:"><prop><displayname/><resourcetype/>` +
	`<getcontentlength/><getlastmodified/></prop></propfind>`

type davMultistatus struct {
	Responses []davResponse `xml:"response"`
}

type davResponse struct {
	Href     string `xml:"href"`
	Propstat []struct {
		Prop struct {
			DisplayName  string `xml:"displayname"`
			ResourceType struct {
				Collection *struct{} `xml:"collection"`
			} `xml:"resourcetype"`
			ContentLength string `xml:"getcontentlength"`
			LastModified  string `xml:"getlastmodified"`
		} `xml:"prop"`
		Status string `xml:"status"`
	} `xml:"propstat"`
}

func (c *webdavClient) List(ctx context.Context, dir string) ([]Entry, error) {
	dir = cleanDir(dir)
	target := c.fileURL(dir)
	if !strings.HasSuffix(target, "/") {
		target += "/"
	}
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", target, strings.NewReader(propfindBody))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Depth", "1")
	req.Header.Set("Content-Type", "application/xml; charset=utf-8")
	resp, err := c.do(req)
	if err != nil {
		return nil, fmt.Errorf("连不上服务器：%w", err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusMultiStatus, http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, ErrUnauthorized
	case http.StatusNotFound:
		return nil, ErrNotFound
	default:
		return nil, fmt.Errorf("服务器返回了 %d", resp.StatusCode)
	}
	var ms davMultistatus
	if err := xml.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(&ms); err != nil {
		return nil, fmt.Errorf("服务器返回的目录列表看不懂：%w", err)
	}
	basePath := strings.TrimSuffix(c.base.Path, "/")
	var entries []Entry
	for _, r := range ms.Responses {
		href := strings.TrimSpace(r.Href)
		if href == "" {
			continue
		}
		// href may be absolute URL or absolute path; reduce to path.
		if u, err := url.Parse(href); err == nil && u.Path != "" {
			href = u.Path
		}
		decoded, err := url.PathUnescape(href)
		if err != nil {
			decoded = href
		}
		rel := strings.Trim(strings.TrimPrefix(decoded, basePath), "/")
		if rel == dir {
			continue // the directory itself
		}
		// Only direct children (Depth: 1 should guarantee this).
		rest := rel
		if dir != "" {
			if !strings.HasPrefix(rel, dir+"/") {
				continue
			}
			rest = strings.TrimPrefix(rel, dir+"/")
		}
		if rest == "" || strings.Contains(rest, "/") {
			continue
		}
		name := path.Base(rel)
		e := Entry{Name: name, Path: rel}
		for _, ps := range r.Propstat {
			if !strings.Contains(ps.Status, "200") && ps.Status != "" {
				continue
			}
			if ps.Prop.DisplayName != "" {
				e.Name = ps.Prop.DisplayName
			}
			e.IsDir = ps.Prop.ResourceType.Collection != nil
			e.Size, _ = strconv.ParseInt(strings.TrimSpace(ps.Prop.ContentLength), 10, 64)
			if t, err := http.ParseTime(strings.TrimSpace(ps.Prop.LastModified)); err == nil {
				e.ModTime = t
			}
		}
		entries = append(entries, e)
	}
	return sortEntries(entries), nil
}

func (c *webdavClient) ServeFile(w http.ResponseWriter, r *http.Request, filePath string) {
	req, err := http.NewRequestWithContext(r.Context(), r.Method, c.fileURL(filePath), nil)
	if err != nil {
		http.Error(w, "bad path", http.StatusBadRequest)
		return
	}
	for _, h := range []string{"Range", "If-Range", "If-Modified-Since", "If-None-Match"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	resp, err := c.do(req)
	if err != nil {
		http.Error(w, "连不上服务器", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	for _, h := range []string{"Content-Type", "Content-Length", "Content-Range",
		"Accept-Ranges", "ETag", "Last-Modified"} {
		for _, v := range resp.Header.Values(h) {
			w.Header().Add(h, v)
		}
	}
	if w.Header().Get("Accept-Ranges") == "" && resp.StatusCode == http.StatusPartialContent {
		w.Header().Set("Accept-Ranges", "bytes")
	}
	w.WriteHeader(resp.StatusCode)
	if r.Method == http.MethodHead {
		return
	}
	rc := http.NewResponseController(w)
	buf := make([]byte, 64<<10)
	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			if _, werr := w.Write(buf[:n]); werr != nil {
				return
			}
			_ = rc.Flush()
		}
		if rerr != nil {
			return
		}
	}
}

func (c *webdavClient) Fetch(ctx context.Context, filePath string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.fileURL(filePath), nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, ErrUnauthorized
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("服务器返回了 %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, limit))
}
