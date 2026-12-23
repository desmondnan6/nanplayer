// Package pan implements native, Android-free cloud-drive share parsing,
// credential storage and playback stream resolution for Xiaomu.
package pan

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/httpx"
)

// Provider identifies a cloud drive supported or recognized by Xiaomu.
type Provider string

const (
	ProviderQuark   Provider = "quark"
	ProviderUC      Provider = "uc"
	ProviderAli     Provider = "ali"
	Provider115     Provider = "115"
	ProviderTianYi  Provider = "tianyi"
	ProviderThunder Provider = "thunder"
	ProviderBaidu   Provider = "baidu"
	Provider123     Provider = "123"
)

var providerMeta = map[Provider]struct{ label, loginURL string }{
	ProviderQuark:   {"夸克网盘", "https://pan.quark.cn/"},
	ProviderUC:      {"UC网盘", "https://drive.uc.cn/"},
	ProviderAli:     {"阿里云盘", "https://www.alipan.com/"},
	Provider115:     {"115网盘", "https://115.com/"},
	ProviderTianYi:  {"天翼云盘", "https://cloud.189.cn/"},
	ProviderThunder: {"迅雷云盘", "https://pan.xunlei.com/"},
	ProviderBaidu:   {"百度网盘", "https://pan.baidu.com/"},
	// Recognized so share links get a clear "not supported yet"
	// answer; 123 has no public share-playback API to resolve with,
	// so there is deliberately no native resolver (Supported false).
	Provider123: {"123云盘", "https://www.123pan.com/"},
}

// Label returns the human-readable Chinese display name of a provider.
func (p Provider) Label() string {
	if m, ok := providerMeta[p]; ok {
		return m.label
	}
	return string(p)
}

// Supported reports whether this build has a native resolver for the provider.
func (p Provider) Supported() bool {
	return p == ProviderQuark || p == ProviderUC || p == ProviderAli || p == ProviderBaidu
}

// LoginURL returns the official web login page for provider.
func (p Provider) LoginURL() string {
	if p == ProviderThunder {
		return ""
	}
	return providerMeta[p].loginURL
}

// AuthRequiredError signals that playback or listing requires the user to
// sign in to Provider via its official web login page.
type AuthRequiredError struct {
	Provider Provider
	Reason   string
}

func (e *AuthRequiredError) Error() string {
	if strings.TrimSpace(e.Reason) != "" {
		return e.Reason
	}
	return fmt.Sprintf("播放此%s资源需要先登录账号", e.Provider.Label())
}

// AuthRequiredProvider extracts the provider from an error chain if login is needed.
func AuthRequiredProvider(err error) (Provider, bool) {
	var authErr *AuthRequiredError
	if errors.As(err, &authErr) && authErr != nil {
		return authErr.Provider, true
	}
	return "", false
}

// ShareRef is one parsed cloud-drive share link.
type ShareRef struct {
	Provider Provider
	ShareID  string
	Passcode string
	RawURL   string
}

// Key uniquely identifies a share link regardless of query noise.
func (r ShareRef) Key() string {
	return string(r.Provider) + ":" + r.ShareID
}

// Credentials holds user-authorized cloud-drive sessions saved locally.
// Credentials must never be logged or committed.
type Credentials struct {
	QuarkCookie      string `json:"quark_cookie,omitempty"`
	UCCookie         string `json:"uc_cookie,omitempty"`
	AliToken         string `json:"ali_token,omitempty"` // refresh_token from alipan web login
	AliAccessToken   string `json:"ali_access_token,omitempty"`
	AliDriveID       string `json:"ali_drive_id,omitempty"`
	BaiduCookie      string `json:"baidu_cookie,omitempty"`
	P115Cookie       string `json:"p115_cookie,omitempty"`
	TempDirName      string `json:"temp_dir_name,omitempty"`
	PreferredQuality string `json:"preferred_quality,omitempty"` // auto, 4k, 2k, 1080p, original
}

// DefaultTempDirName is the dedicated temporary folder created inside the user's
// drive for share playback and cleaned up automatically.
const DefaultTempDirName = "NanPlayer临时播放"

// EffectiveTempDir returns the configured temp folder name or the default.
func (c Credentials) EffectiveTempDir() string {
	if s := strings.TrimSpace(c.TempDirName); s != "" {
		return s
	}
	return DefaultTempDirName
}

// EffectiveQuality returns the normalized preferred quality setting.
func (c Credentials) EffectiveQuality() string {
	switch strings.ToLower(strings.TrimSpace(c.PreferredQuality)) {
	case "4k", "2k", "1080p", "original":
		return strings.ToLower(strings.TrimSpace(c.PreferredQuality))
	default:
		return "auto"
	}
}

// Cookie returns the trimmed credential string for provider.
func (c Credentials) Cookie(p Provider) string {
	switch p {
	case ProviderQuark:
		return sanitizeCookie(c.QuarkCookie)
	case ProviderUC:
		return sanitizeCookie(c.UCCookie)
	case ProviderAli:
		return strings.TrimSpace(c.AliToken)
	case ProviderBaidu:
		return sanitizeCookie(c.BaiduCookie)
	case Provider115:
		return sanitizeCookie(c.P115Cookie)
	default:
		return ""
	}
}

// Clear removes stored authorization for provider.
func (c *Credentials) Clear(p Provider) {
	switch p {
	case ProviderQuark:
		c.QuarkCookie = ""
	case ProviderUC:
		c.UCCookie = ""
	case ProviderAli:
		c.AliToken = ""
		c.AliAccessToken = ""
		c.AliDriveID = ""
	case ProviderBaidu:
		c.BaiduCookie = ""
	case Provider115:
		c.P115Cookie = ""
	}
}

// Has reports whether a non-empty credential is configured for provider.
func (c Credentials) Has(p Provider) bool {
	return c.Cookie(p) != ""
}

func sanitizeCookie(raw string) string {
	raw = strings.TrimSpace(raw)
	raw = strings.ReplaceAll(raw, "\r", "")
	raw = strings.ReplaceAll(raw, "\n", "")
	return raw
}

var (
	defaultCredsMu sync.RWMutex
	defaultCreds   Credentials
)

// DefaultCredentials returns the process-wide user credentials loaded on startup.
func DefaultCredentials() Credentials {
	defaultCredsMu.RLock()
	defer defaultCredsMu.RUnlock()
	return defaultCreds
}

// SetDefaultCredentials updates the process-wide credentials used by pan adapters.
func SetDefaultCredentials(c Credentials) {
	defaultCredsMu.Lock()
	defaultCreds = c
	defaultCredsMu.Unlock()
}

// AuthStatus describes the result of validating one provider's credential.
type AuthStatus struct {
	Provider Provider
	Valid    bool
	VIP      string // e.g. "SVIP", "VIP", "普通用户"
	Summary  string
}

// FileItem is one video file discovered inside a cloud-drive share.
type FileItem struct {
	Provider      Provider
	ShareID       string
	Passcode      string
	FileID        string
	ShareFidToken string
	Name          string
	Size          int64
	// Own marks a file in the user's own drive (资源库 browse),
	// not a share; Path is Baidu's full path for it.
	Own  bool
	Path string
}

// EncodeEpisodeID encodes a FileItem into a self-contained episode ID without secrets.
func EncodeEpisodeID(item FileItem) string {
	q := url.Values{}
	q.Set("sid", item.ShareID)
	q.Set("fid", item.FileID)
	if item.Own {
		q.Set("own", "1")
	}
	if item.Path != "" {
		q.Set("path", item.Path)
	}
	if item.ShareFidToken != "" {
		q.Set("tok", item.ShareFidToken)
	}
	if item.Passcode != "" {
		q.Set("pwd", item.Passcode)
	}
	if item.Name != "" {
		q.Set("name", item.Name)
	}
	if item.Size > 0 {
		q.Set("size", strconv.FormatInt(item.Size, 10))
	}
	return "pan://" + string(item.Provider) + "?" + q.Encode()
}

// DecodeEpisodeID parses a pan:// episode ID created by EncodeEpisodeID.
func DecodeEpisodeID(raw string) (FileItem, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || !strings.EqualFold(u.Scheme, "pan") || u.Host == "" {
		return FileItem{}, false
	}
	q := u.Query()
	sid := q.Get("sid")
	fid := q.Get("fid")
	own := q.Get("own") == "1"
	if fid == "" || (sid == "" && !own) {
		return FileItem{}, false
	}
	size, _ := strconv.ParseInt(q.Get("size"), 10, 64)
	return FileItem{
		Provider:      Provider(strings.ToLower(u.Host)),
		ShareID:       sid,
		Passcode:      q.Get("pwd"),
		FileID:        fid,
		ShareFidToken: q.Get("tok"),
		Name:          q.Get("name"),
		Size:          size,
		Own:           own,
		Path:          q.Get("path"),
	}, true
}

var (
	shareURLPattern = regexp.MustCompile(`(?i)(?:push://|push:)?(https?://(?:pan\.quark\.cn/s/[A-Za-z0-9_-]+|drive\.uc\.cn/s/[A-Za-z0-9_-]+|(?:www\.)?(?:alipan|aliyundrive)\.com/s/[A-Za-z0-9_-]+|(?:115|115cdn|anxia)\.com/s/[A-Za-z0-9_-]+|cloud\.189\.cn/(?:t/[A-Za-z0-9_-]+|web/share\?code=[A-Za-z0-9_-]+)|pan\.xunlei\.com/s/[A-Za-z0-9_-]+|pan\.baidu\.com/(?:s/[A-Za-z0-9_-]+|share/init\?[^\s"'<>]*surl=[A-Za-z0-9_-]+)|(?:www\.)?(?:123pan|123684|123865|123912|123592)\.com/s/[A-Za-z0-9_-]+(?:\.html)?)[^\s"'<>]*)`)
	passcodePattern = regexp.MustCompile(`(?i)(?:提取码|密码|访问码|pwd|code)\s*[:：=]?\s*([A-Za-z0-9]{4,8})`)
)

// ParseShareURL parses a single cloud-drive share link (optionally prefixed with push://
// or followed by a passcode note such as "提取码: abcd").
func ParseShareURL(raw string) (ShareRef, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ShareRef{}, false
	}
	s = strings.TrimPrefix(s, "push://")
	s = strings.TrimPrefix(s, "push:")
	s = strings.TrimSpace(s)

	m := shareURLPattern.FindStringSubmatch(s)
	if len(m) < 2 {
		return ShareRef{}, false
	}
	cleanURL := strings.TrimRight(m[1], ".,;:!?)]}，。；：！？】）》")
	u, err := url.Parse(cleanURL)
	if err != nil || u.Host == "" {
		return ShareRef{}, false
	}
	host := strings.ToLower(u.Hostname())
	var provider Provider
	var shareID string
	switch host {
	case "pan.quark.cn":
		provider = ProviderQuark
	case "drive.uc.cn":
		provider = ProviderUC
	case "alipan.com", "www.alipan.com", "aliyundrive.com", "www.aliyundrive.com":
		provider = ProviderAli
	case "115.com", "115cdn.com", "anxia.com":
		provider = Provider115
	case "pan.xunlei.com":
		provider = ProviderThunder
	case "cloud.189.cn":
		provider = ProviderTianYi
		shareID = firstNonEmpty(shareIDFromPath(u.Path, "/t/"), u.Query().Get("code"))
	case "123pan.com", "www.123pan.com", "123684.com", "www.123684.com",
		"123865.com", "www.123865.com", "123912.com", "www.123912.com",
		"123592.com", "www.123592.com":
		provider = Provider123
		shareID = strings.TrimSuffix(shareIDFromPath(u.Path, "/s/"), ".html")
	case "pan.baidu.com":
		provider = ProviderBaidu
		shareID = shareIDFromPath(u.Path, "/s/")
		if shareID == "" {
			if surl := strings.TrimSpace(u.Query().Get("surl")); surl != "" {
				shareID = baiduFullShareID(surl)
			}
		}
	default:
		return ShareRef{}, false
	}
	if shareID == "" && provider != ProviderTianYi && provider != ProviderBaidu {
		shareID = shareIDFromPath(u.Path, "/s/")
	}
	if shareID == "" {
		return ShareRef{}, false
	}
	pwd := firstNonEmpty(u.Query().Get("pwd"), u.Query().Get("password"))
	if pwd == "" {
		// Match passcode annotations only outside the URL itself so query keys
		// like cloud.189.cn's ?code=<shareID> are not mistaken for passcodes.
		outside := strings.Replace(s, cleanURL, " ", 1)
		if pm := passcodePattern.FindStringSubmatch(outside); len(pm) >= 2 {
			pwd = pm[1]
		}
	}
	return ShareRef{
		Provider: provider,
		ShareID:  shareID,
		Passcode: pwd,
		RawURL:   cleanURL,
	}, true
}

func shareIDFromPath(p, prefix string) string {
	i := strings.Index(p, prefix)
	if i < 0 {
		return ""
	}
	rest := p[i+len(prefix):]
	if j := strings.IndexAny(rest, "/?#"); j >= 0 {
		rest = rest[:j]
	}
	return strings.TrimSpace(rest)
}

// ExtractShareURLs extracts unique cloud-drive share links from text or HTML.
func ExtractShareURLs(text string) []ShareRef {
	matches := shareURLPattern.FindAllStringSubmatchIndex(text, -1)
	if len(matches) == 0 {
		return nil
	}
	seen := make(map[string]int, len(matches))
	var out []ShareRef
	for _, loc := range matches {
		end := loc[1]
		tailEnd := min(len(text), end+48)
		snippet := text[loc[0]:tailEnd]
		ref, ok := ParseShareURL(snippet)
		if !ok {
			continue
		}
		if idx, dup := seen[ref.Key()]; dup {
			if out[idx].Passcode == "" && ref.Passcode != "" {
				out[idx].Passcode = ref.Passcode
			}
			continue
		}
		seen[ref.Key()] = len(out)
		out = append(out, ref)
	}
	return out
}

// IsPanLink reports whether raw is a pan:// episode ID, push:// link, or cloud share URL.
func IsPanLink(raw string) bool {
	if _, ok := DecodeEpisodeID(raw); ok {
		return true
	}
	_, ok := ParseShareURL(raw)
	return ok
}

var videoExts = map[string]bool{
	".mp4":  true,
	".mkv":  true,
	".mov":  true,
	".m4v":  true,
	".m3u8": true,
	".ts":   true,
	".avi":  true,
	".flv":  true,
	".webm": true,
	".wmv":  true,
	".rmvb": true,
	".mpg":  true,
	".mpeg": true,
	".m2ts": true,
	".iso":  false,
}

var nativePlayableExts = map[string]bool{
	".mp4":  true,
	".mov":  true,
	".m4v":  true,
	".m3u8": true,
}

var mpvPlayableExts = map[string]bool{
	".mkv":  true,
	".webm": true,
	".flv":  true,
	".ts":   true,
	".m2ts": true,
	".avi":  true,
	".wmv":  true,
	".mpg":  true,
	".mpeg": true,
	".rmvb": true,
}

// IsVideoFilename reports whether name has a common video file extension.
func IsVideoFilename(name string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	return videoExts[ext]
}

// IsNativePlayableFilename reports whether Xiaomu's built-in player natively
// supports the container format on the current platform.
func IsNativePlayableFilename(name string) bool {
	return isNativePlayableFilenameFor(name, runtime.GOOS, runtime.GOARCH)
}

func isNativePlayableFilenameFor(name, goos, goarch string) bool {
	ext := strings.ToLower(path.Ext(strings.TrimSpace(name)))
	if nativePlayableExts[ext] {
		return true
	}
	// The Android arm64 APK opens media with the bundled libmpv first.
	mpv := goos == "darwin" || (goos == "android" && goarch == "arm64") ||
		(goos == "windows" && (goarch == "amd64" || goarch == "arm64"))
	return mpv && mpvPlayableExts[ext]
}

// ContainerLabel returns a short uppercase container label such as "MKV" or "MP4".
func ContainerLabel(filename string) string {
	ext := strings.TrimPrefix(strings.ToUpper(path.Ext(strings.TrimSpace(filename))), ".")
	if ext == "" {
		return "原画"
	}
	return ext
}

// DisplayEpisodeName returns a clean episode title derived from a filename.
func DisplayEpisodeName(filename string) string {
	base := path.Base(strings.ReplaceAll(strings.TrimSpace(filename), "\\", "/"))
	ext := path.Ext(base)
	if ext != "" && IsVideoFilename(base) {
		base = strings.TrimSuffix(base, ext)
	}
	base = strings.TrimSpace(base)
	if base == "" {
		return filename
	}
	return base
}

// NaturalLess compares strings with embedded decimal numbers in numeric order,
// so "S01E2" sorts before "S01E10" and "第2集" before "第10集".
func NaturalLess(a, b string) bool {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		da := isDigit(a[i])
		db := isDigit(b[j])
		if da && db {
			naStart, nbStart := i, j
			for i < len(a) && isDigit(a[i]) {
				i++
			}
			for j < len(b) && isDigit(b[j]) {
				j++
			}
			sa := strings.TrimLeft(a[naStart:i], "0")
			sb := strings.TrimLeft(b[nbStart:j], "0")
			if len(sa) != len(sb) {
				return len(sa) < len(sb)
			}
			if sa != sb {
				return sa < sb
			}
			// Same numeric value: shorter leading-zero representation first.
			if (i - naStart) != (j - nbStart) {
				return (i - naStart) < (j - nbStart)
			}
			continue
		}
		ca, cb := toLowerASCII(a[i]), toLowerASCII(b[j])
		if ca != cb {
			return ca < cb
		}
		i++
		j++
	}
	return len(a) < len(b)
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func toLowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + ('a' - 'A')
	}
	return c
}

// PickPreferredStream chooses the best stream index according to the user's
// quality preference and native player compatibility.
func PickPreferredStream(streams []catalog.Stream, preference string) int {
	if len(streams) == 0 {
		return -1
	}
	pref := strings.ToLower(strings.TrimSpace(preference))
	if pref == "original" {
		for i, s := range streams {
			if s.IsOriginal {
				return i
			}
		}
	}
	// Match explicit quality target if available and natively playable.
	if pref == "4k" || pref == "2k" || pref == "1080p" {
		target := pref
		if pref == "1080p" {
			target = "super"
		}
		for i, s := range streams {
			if strings.EqualFold(s.Quality, target) && s.NativePlayable {
				return i
			}
		}
	}
	// Default: prefer natively playable original stream first, then highest
	// natively playable stream.
	for i, s := range streams {
		if s.IsOriginal && s.NativePlayable {
			return i
		}
	}
	for i, s := range streams {
		if s.NativePlayable {
			return i
		}
	}
	return 0
}

type cachedStoken struct {
	token   string
	expires time.Time
}

type tokenCache struct {
	mu    sync.Mutex
	items map[string]cachedStoken
}

func (c *tokenCache) get(key string) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if v, ok := c.items[key]; ok && time.Now().Before(v.expires) {
		return v.token, true
	}
	return "", false
}

func (c *tokenCache) set(key, tok string, ttl time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items == nil {
		c.items = map[string]cachedStoken{}
	}
	c.items[key] = cachedStoken{token: tok, expires: time.Now().Add(ttl)}
}

func resolveClientDeps(hc *http.Client, creds *Credentials) (*http.Client, func() Credentials) {
	if hc == nil {
		hc = httpx.NewClient(20 * time.Second)
	}
	if creds != nil {
		fixed := *creds
		return hc, func() Credentials { return fixed }
	}
	return hc, DefaultCredentials
}

func sortFilesNatural(files []FileItem) {
	sort.SliceStable(files, func(i, j int) bool { return NaturalLess(files[i].Name, files[j].Name) })
}

func newOriginalStream(streamURL, filename string, size int64, headers map[string]string) catalog.Stream {
	return catalog.Stream{
		Label:          "原画 " + ContainerLabel(filename),
		Quality:        "original",
		URL:            streamURL,
		Headers:        headers,
		Filename:       filename,
		NativePlayable: IsNativePlayableFilename(filename),
		IsOriginal:     true,
		Size:           size,
	}
}

func buildPlayback(streams []catalog.Stream, quality string) catalog.Playback {
	primary := streams[PickPreferredStream(streams, quality)]
	return catalog.Playback{
		URL:      primary.URL,
		Headers:  maps.Clone(primary.Headers),
		Filename: primary.Filename,
		Streams:  streams,
	}
}
