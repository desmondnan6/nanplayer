// Package mediaserver talks to a user-supplied Emby or Jellyfin server.
//
// The two servers share the MediaBrowser API shape, with a documented split
// this client follows instead of assuming the headers are interchangeable:
//
//   - Emby (https://dev.emby.media/doc/restapi/User-Authentication.html and
//     Video-Streaming.html): authorize with X-Emby-Authorization using the
//     Emby scheme, and send the access token in X-Emby-Token. Direct playback
//     is GET /Videos/{id}/stream.{container}?static=true with MediaSourceId
//     and PlaySessionId. static=true serves the original file.
//   - Jellyfin (https://github.com/jellyfin/jellyfin/blob/master/Jellyfin.Server.Implementations/Security/AuthorizationContext.cs
//     and the generated Videos API): the supported header is
//     Authorization: MediaBrowser Client=..., Device=..., DeviceId=..., Version=..., Token=...
//     X-Emby-Token is legacy and may be disabled. Direct playback is the same
//     static stream route; static=true streams the original file without encoding.
//
// Playback is negotiated, not assumed: POST /Items/{id}/PlaybackInfo
// with a DeviceProfile describing the mpv player's real capabilities
// (broad containers/codecs, so most files direct-play), and the server
// answers per source SupportsDirectPlay/DirectStream/Transcoding plus
// a TranscodingUrl (HLS master.m3u8) when it must convert. That URL
// comes back carrying api_key=<token>; it is stripped here and the
// proxy sends the auth headers instead, like every other stream.
// Stopping a transcode is DELETE /Videos/ActiveEncodings keyed by
// DeviceId + PlaySessionId on both servers.
//
// Favorites split the same way: Emby marks POST/DELETE
// /Users/{userId}/FavoriteItems/{itemId}; Jellyfin 10.9+ moved the user
// into the token, POST/DELETE /UserFavoriteItems/{itemId} (the legacy
// /Users/... route still answers on 10.11 but is out of its OpenAPI, so
// it is only a fallback for older Jellyfin). Both return the updated
// UserItemDataDto. Favorite lists are the Items query with
// Filters=IsFavorite, user-scoped by path (Emby) or UserId (Jellyfin).
//
// Login is POST /Users/AuthenticateByName with {"Username","Pw"} on both.
// Library browsing uses each server’s documented views and items routes.
// Responses may be PascalCase (Emby, or Jellyfin with the PascalCase profile)
// or camelCase; decoding accepts either.
//
// Plex (plex.go) maps its documented PMS API onto the same shapes:
// X-Plex-Token header auth with a manually pasted token, library
// sections, metadata/children/allLeaves browsing, hubs search, and
// direct play of the original part key. No transcoder session and
// no favorites (Plex has no per-item favorite flag).
//
// Nothing in this package contains a built-in server address. Callers pass
// the base URL the user typed.
package mediaserver

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/httpx"
)

const clientVersion = "4.9.0.42"

// Client identity follows the platform: some servers gate playback by
// client/device (device limits, client allowlists), and an iPhone
// claiming to be "Emby for Android" is exactly the mismatch those
// policies reject with 403 while browsing still works.
var (
	clientName = "Emby for Android"
	deviceName = "Android"
	userAgent  = "Mozilla/5.0 (Linux; Android 14) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/120.0 Mobile Safari/537.36"
)

func init() {
	if runtime.GOOS == "ios" {
		clientName = "Emby for iOS"
		deviceName = "iPhone"
		userAgent = "Mozilla/5.0 (iPhone; CPU iPhone OS 17_0 like Mac OS X) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/17.0 Mobile/15E148 Safari/604.1"
	}
}

// ClientIdentity is the Client/Device pair sent to servers, for the
// playback failure diagnosis screen.
func ClientIdentity() string { return clientName + " / " + deviceName }

const (
	pageLimit = 40
	bodyLimit = 4 << 20
)

// Product is the server implementation detected from /System/Info/Public.
type Product string

const (
	ProductEmby     Product = "emby"
	ProductJellyfin Product = "jellyfin"
	ProductPlex     Product = "plex"
)

func (p Product) DisplayName() string {
	switch p {
	case ProductEmby:
		return "Emby"
	case ProductJellyfin:
		return "Jellyfin"
	case ProductPlex:
		return "Plex"
	default:
		return ""
	}
}

// StorageServerID separates the products while preserving existing Emby
// credential and watch history keys.
func (p Product) StorageServerID(id string) string {
	if p == ProductJellyfin {
		return "jellyfin:" + id
	}
	if p == ProductPlex {
		return "plex:" + id
	}
	return id
}

// Sort values accepted by both servers' Items query.
const (
	SortName  = "SortName"
	SortIndex = "IndexNumber"
)

var (
	// ErrBadLogin is a rejected username or password.
	ErrBadLogin = errors.New("用户名或密码不正确")
	// ErrUnauthorized means a saved access token was rejected.
	ErrUnauthorized = errors.New("登录已失效，请重新登录这台服务器")
	// ErrNoPlayableSource means the server offered neither a direct
	// stream nor a transcode for this item (transcoding may be
	// disabled for the user, or no source is playable at all).
	ErrNoPlayableSource = errors.New("服务器无法直放或转码这个条目（可能已禁止转码）")
	// ErrNotVideo means the item is a folder or another non-playable type.
	ErrNotVideo = errors.New("这个条目不能直接播放")
)

// Session is a logged-in user on one server. The access token is a secret
// and must stay on the machine that logged in.
type Session struct {
	BaseURL     string
	Product     Product
	ServerName  string
	UserID      string
	Username    string
	AccessToken string
	ServerID    string
	DeviceID    string
}

// PublicInfo is the unauthenticated identity of a server.
type PublicInfo struct {
	ServerName  string
	Version     string
	ProductName string
	ID          string
}

// Item is a library, folder, or video. ImageURL never carries the access token.
type Item struct {
	ID                string
	Name              string
	Type              string
	CollectionType    string
	Year              string
	IndexNumber       int
	ParentIndexNumber int
	SeriesName        string
	SeriesID          string
	ImageURL          string
	Folder            bool
	Playable          bool
	// IsFavorite is the signed-in user's favorite flag from UserData.
	// It is only as fresh as the response that carried it; the detail
	// fetch and the favorite toggle response are authoritative.
	IsFavorite bool
	// Overview and OfficialRating are detail-page metadata, present
	// only when the query asked for them (episode lists do); empty
	// means the server did not say.
	Overview       string
	OfficialRating string // e.g. "TV-MA", "PG-13"; "" when none
	// Home-hero metadata, present when the query asked for it.
	// Zero/empty means the server did not say; never fabricate.
	Rating       float64 // community rating, 0 when none
	CriticRating float64 // critic rating percent (0-100), 0 when none
	Genres       []string
	BackdropURL  string // first backdrop image, or "" when none
	// ThumbURL is the item's Thumb image (an episode still), or ""
	// when the server has none. Never carries the access token.
	ThumbURL string
	// PlayCount is the signed-in user's play count from UserData
	// (Plex viewCount); 0 when never played or not reported.
	PlayCount int
}

// Person is one cast or crew entry on an item detail.
type Person struct {
	Name string
	Role string // character name for actors, often empty otherwise
	Type string // "Director", "Actor", "GuestStar", "Writer", ...
	// ImageURL is the person's primary image, or "" when the server
	// has none. Never carries the access token.
	ImageURL string
}

// MediaInfo is the first media source's technical summary for the
// detail page meta line. Zero fields mean the server did not say.
type MediaInfo struct {
	Width, Height int
	HDR           string // "HDR", "HDR10+", "Dolby Vision", or ""
	FrameRate     float64
	SizeBytes     int64
	Container     string
	VideoCodec    string
	AudioCodec    string
}

// Detail is the full metadata of one item for its detail page.
// Image URLs never carry the access token. Rating is the community
// rating (0 when the server has none).
type Detail struct {
	Item           Item
	Overview       string
	Rating         float64 // community rating, 0 when none
	CriticRating   float64 // critic rating percent (0-100), 0 when none
	OfficialRating string  // e.g. "TV-MA"; "" when the server has none
	// RatingIDs are the ProviderIds external rating lookups can use
	// (see ExternalRatings); empty fields mean the server named none.
	RatingIDs      RatingIDs
	PremiereDate   string // "2026-09-23" shape, or ""
	Genres         []string
	People         []Person
	RuntimeMinutes int
	IsFavorite     bool    // UserData.IsFavorite for the signed-in user
	Played         bool    // UserData.Played for the signed-in user
	ResumeSeconds  float64 // UserData.PlaybackPositionTicks in seconds, 0 when none
	PosterURL      string  // primary image, larger than Item.ImageURL
	BackdropURL    string  // first backdrop image, or "" when none
	BackdropURLs   []string
	Media          MediaInfo
	// Links are external-site links built from the item's
	// ProviderIds (Douban, IMDb, ...); empty when the server
	// reported none we know how to address.
	Links []ExternalLink
	// Sources carries every media source version with its streams,
	// for the detail page's media-info cards. Series/season items
	// usually have none; their episodes do.
	Sources []MediaSourceInfo
	// TrailerURL is the first remote trailer (usually YouTube)
	// the server reported, or "" when none.
	TrailerURL string
}

// ExternalLink is one external-site link for a detail page.
type ExternalLink struct {
	Name string // "豆瓣", "IMDb", ...
	URL  string
}

// MediaSourceInfo is one media source version (a file) with the
// technical stream list the server reported for it.
type MediaSourceInfo struct {
	ID        string // MediaSourceId, for version selection
	Name      string
	Container string
	SizeBytes int64
	Streams   []StreamInfo
}

// StreamInfo is one video/audio/subtitle stream as the server
// reported it (MediaStreams). Zero fields mean the server did not
// say; the UI skips them instead of inventing values.
type StreamInfo struct {
	Index    int    // server stream index
	Kind     string // "video", "audio", or "subtitle"
	Title    string
	Language string
	Codec    string

	// Video.
	Width, Height        int
	FrameRate            float64
	BitRate              int64  // bits per second, any kind
	VideoRange           string // "HDR", "Dolby Vision", "SDR", ...
	VideoRangeType       string // raw server value: "HDR10", "DOVI", "DOVIWithHDR10", ...
	DvProfile            *int   // Dolby Vision profile (5 = no HDR10 base layer), nil if unreported
	ExtendedVideoSubtype string // Emby: e.g. DoviProfile5
	Profile              string // "Main 10", "DTS-HD MA", ...
	Level                float64
	AspectRatio          string // "16:9"
	Interlaced           *bool  // nil when the server did not say
	ColorPrimaries       string
	ColorSpace           string
	ColorTransfer        string
	PixelFormat          string

	// Audio.
	ChannelLayout string // "5.1(side)"
	Channels      int
	SampleRate    int

	External bool
	Default  bool
	Forced   bool
}

// Page is one page of children.
type Page struct {
	Items []Item
	Total int
	Next  int // offset of the next page, or zero at the end
}

// Playback is one resolved stream: direct play of the original file,
// a server remux, or a server transcode (HLS). Headers carry the
// token; the URL never does.
type Playback struct {
	URL           string
	Headers       map[string]string
	Container     string // "m3u8" for an HLS transcode
	MediaSourceID string
	Item          Item
	// Transcoding is true when the server runs an encoding job for
	// this stream; the caller must StopTranscoding when done.
	Transcoding   bool
	PlaySessionID string
	// Tracks lists the chosen source's audio/subtitle streams as the
	// server reported them (MediaStreams). Direct play exposes them
	// inside the file for mpv; a transcode carries only the selected
	// audio, so switching there re-negotiates with AudioStreamIndex.
	Tracks []StreamTrack
	// Chapters are the item's chapter/intro markers, when reported.
	Chapters []Chapter
	// AudioIndex is the server stream index baked into a transcode
	// URL, or -1 when the server default applies.
	AudioIndex int
	// Versions lists every media source version the server offered
	// (资源版本）, MediaSourceID being the chosen one. Empty when
	// the server reported a single anonymous source.
	Versions []MediaSourceInfo
}

// StreamTrack is one audio or subtitle stream of a media source.
type StreamTrack struct {
	Index    int    // server stream index (AudioStreamIndex value)
	Kind     string // "audio" or "subtitle"
	Title    string
	Language string
	Codec    string
	Default  bool
	Forced   bool
	External bool
	// DeliveryURL fetches an external subtitle file from the user's
	// own server; empty for embedded streams. It may carry the
	// server-issued api_key, so it goes only to the player, never logs.
	DeliveryURL string
}

// Chapter is one chapter or intro/outro marker of an item.
type Chapter struct {
	Title        string
	MarkerType   string // e.g. IntroStart/IntroEnd/CreditsStart, may be empty
	StartSeconds float64
}

// Client calls one server.
type Client struct {
	base string
	http *http.Client
}

// NormalizeBaseURL checks a user-typed server address. A missing scheme
// means http. Userinfo, queries, and fragments are rejected so credentials
// cannot hide in the address.
func NormalizeBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("请填写服务器地址")
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("请填写 http 或 https 服务器地址")
	}
	if u.User != nil {
		return "", errors.New("请不要把用户名或密码写在地址里")
	}
	if p := u.Port(); p != "" {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 {
			return "", errors.New("端口不对，请填 1–65535 之间的数字")
		}
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("请只填写服务器地址，不要附带参数")
	}
	p := strings.TrimRight(u.EscapedPath(), "/")
	if strings.Contains(p, "..") {
		return "", errors.New("请填写 http 或 https 服务器地址")
	}
	if p == "/" || p == "." {
		p = ""
	}
	return u.Scheme + "://" + u.Host + p, nil
}

// New returns a client for a normalized base URL.
func New(baseURL string) (*Client, error) {
	base, err := NormalizeBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	httpClient := httpx.NewClient(20 * time.Second)
	c := &Client{base: base, http: httpClient}
	httpClient.CheckRedirect = c.checkRedirect
	return c, nil
}

func (c *Client) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return errors.New("重定向次数过多")
	}
	if req.URL == nil || (req.URL.Scheme != "http" && req.URL.Scheme != "https") {
		return errors.New("重定向到了不支持的地址")
	}
	if len(via) > 0 && via[0].URL != nil && !sameOrigin(via[0].URL, req.URL) {
		// A 307/308 would resend the request body (the login password) to
		// the other address. Refuse instead of following it.
		if req.Body != nil && req.Body != http.NoBody {
			return errors.New("服务器把请求重定向到了其他地址")
		}
		req.Header.Del("Authorization")
		req.Header.Del("X-Emby-Authorization")
		req.Header.Del("X-Emby-Token")
		req.Header.Del("X-Plex-Token")
	}
	return nil
}

func sameOrigin(a, b *url.URL) bool {
	if a == nil || b == nil {
		return false
	}
	return a.Scheme == b.Scheme && strings.EqualFold(a.Hostname(), b.Hostname()) && effectivePort(a) == effectivePort(b)
}

func effectivePort(u *url.URL) string {
	if port := u.Port(); port != "" {
		return port
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

// ClassifyProduct reads ProductName from /System/Info/Public.
func ClassifyProduct(productName string) Product {
	n := strings.ToLower(productName)
	switch {
	case strings.Contains(n, "jellyfin"):
		return ProductJellyfin
	case strings.Contains(n, "emby"):
		return ProductEmby
	default:
		return ""
	}
}

// Connect reads the public server info, then logs in. deviceID should be
// stable for a saved server so the token stays bound to the same device;
// an empty id gets a new random one.
func Connect(ctx context.Context, baseURL, username, password, deviceID string) (Session, error) {
	implicit := !strings.Contains(strings.TrimSpace(baseURL), "://")
	c, err := New(baseURL)
	if err != nil {
		return Session{}, err
	}
	info, final, err := c.publicInfoFinal(ctx)
	// Emby installations and reverse proxies may expose the API only at /emby.
	var status httpStatusError
	if ctx.Err() == nil && !strings.HasSuffix(strings.ToLower(c.base), "/emby") &&
		(errors.Is(err, errInvalidResponse) || errors.As(err, &status) && status.code == http.StatusNotFound ||
			err == nil && info.ProductName == "" && info.ID == "") {
		alternate, altErr := New(c.base + "/emby")
		if altErr == nil {
			altInfo, altFinal, altErr := alternate.publicInfoFinal(ctx)
			if altErr == nil && altInfo.product() == ProductEmby {
				c, info, final, err = alternate, altInfo, altFinal, nil
			}
		}
	}
	if err != nil {
		return Session{}, err
	}
	product := info.product()
	if product == "" {
		return Session{}, errors.New("无法识别媒体服务器，请确认 Emby 或 Jellyfin 的地址（Plex 请在添加时选择 Plex）")
	}
	base, _ := url.Parse(c.base)
	landed, _ := url.Parse(final)
	if !sameOrigin(base, landed) {
		upgraded, ok := upgradedBase(c.base, final)
		if !ok {
			return Session{}, errors.New("服务器把请求重定向到了其他地址")
		}
		if implicit {
			c, err = New(upgraded)
			if err != nil {
				return Session{}, err
			}
		}
	} else if resolved, ok := strings.CutSuffix(landed.EscapedPath(), "/System/Info/Public"); ok && resolved != base.EscapedPath() {
		// Keep a same-origin API prefix confirmed by the public probe.
		c, err = New(base.Scheme + "://" + base.Host + resolved)
		if err != nil {
			return Session{}, err
		}
	}
	sess, err := c.Login(ctx, product, deviceID, username, password)
	if err != nil {
		return Session{}, err
	}
	sess.ServerName = info.ServerName
	if sess.ServerID == "" {
		sess.ServerID = info.ID
	}
	if sess.ServerID == "" {
		return Session{}, errors.New("服务器没有返回 ID")
	}
	if sess.ServerName == "" {
		if u, err := url.Parse(c.base); err == nil {
			sess.ServerName = u.Host
		}
	}
	return sess, nil
}

func (info PublicInfo) product() Product {
	if info.ProductName != "" {
		return ClassifyProduct(info.ProductName)
	}
	// Official Emby 4 public responses can omit ProductName entirely.
	if info.ID != "" && info.ServerName != "" && strings.HasPrefix(info.Version, "4.") {
		return ProductEmby
	}
	return ""
}

// PublicInfo calls GET /System/Info/Public.
func (c *Client) PublicInfo(ctx context.Context) (PublicInfo, error) {
	info, _, err := c.publicInfoFinal(ctx)
	return info, err
}

// publicInfoFinal also reports the URL the probe landed on after redirects,
// so Connect can confirm the effective address before sending a password.
func (c *Client) publicInfoFinal(ctx context.Context) (PublicInfo, string, error) {
	var raw struct {
		ServerName  string `json:"servername"`
		Version     string `json:"version"`
		ProductName string `json:"productname"`
		ID          string `json:"id"`
	}
	final, err := c.doFinal(ctx, Session{}, http.MethodGet, "/System/Info/Public", nil, nil, &raw)
	if err != nil {
		return PublicInfo{}, "", err
	}
	return PublicInfo{
		ServerName:  strings.TrimSpace(raw.ServerName),
		Version:     strings.TrimSpace(raw.Version),
		ProductName: strings.TrimSpace(raw.ProductName),
		ID:          strings.TrimSpace(raw.ID),
	}, final, nil
}

// upgradedBase returns the https base to use when the public probe for an
// http base landed on https on the same host. Anything else (a different
// host, a still-http landing, an unexpected final path) keeps the base.
func upgradedBase(base, final string) (string, bool) {
	b, err := url.Parse(base)
	if err != nil || b.Scheme != "http" {
		return "", false
	}
	f, err := url.Parse(final)
	if err != nil || f.Scheme != "https" || !strings.EqualFold(f.Hostname(), b.Hostname()) {
		return "", false
	}
	p := f.EscapedPath()
	if !strings.HasSuffix(p, "/System/Info/Public") {
		return "", false
	}
	p = strings.TrimRight(strings.TrimSuffix(p, "/System/Info/Public"), "/")
	return "https://" + f.Host + p, true
}

// Login calls POST /Users/AuthenticateByName.
func (c *Client) Login(ctx context.Context, product Product, deviceID, username, password string) (Session, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return Session{}, errors.New("请填写用户名")
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		var err error
		deviceID, err = newDeviceID()
		if err != nil {
			return Session{}, err
		}
	}
	probe := Session{BaseURL: c.base, Product: product, DeviceID: deviceID}
	var raw struct {
		AccessToken string `json:"accesstoken"`
		ServerID    string `json:"serverid"`
		User        struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"user"`
	}
	body := map[string]string{"Username": username, "Pw": password}
	if err := c.do(ctx, probe, http.MethodPost, "/Users/AuthenticateByName", nil, body, &raw); err != nil {
		if errors.Is(err, ErrUnauthorized) {
			return Session{}, ErrBadLogin
		}
		return Session{}, err
	}
	token := cleanHeaderValue(raw.AccessToken)
	if token == "" || strings.TrimSpace(raw.User.ID) == "" {
		return Session{}, errors.New("服务器没有返回登录信息")
	}
	name := strings.TrimSpace(raw.User.Name)
	if name == "" {
		name = username
	}
	return Session{
		BaseURL:     c.base,
		Product:     product,
		UserID:      strings.TrimSpace(raw.User.ID),
		Username:    name,
		AccessToken: token,
		ServerID:    strings.TrimSpace(raw.ServerID),
		DeviceID:    deviceID,
	}, nil
}

// Libraries lists video libraries for the signed-in user. Music, photos,
// books, and live TV are omitted.
func Libraries(ctx context.Context, s Session) ([]Item, error) {
	if s.Product == ProductPlex {
		return plexLibraries(ctx, s)
	}
	c, err := sessionClient(s)
	if err != nil {
		return nil, err
	}
	path := "/Users/" + url.PathEscape(s.UserID) + "/Views"
	if s.Product == ProductJellyfin {
		path = "/UserViews"
	}
	items, _, _, err := c.items(ctx, s, path, nil)
	if err != nil && s.Product == ProductEmby {
		// Newer Emby also serves the user-scoped /UserViews route.
		// Never fall back to /Library/MediaFolders: that is an
		// admin-only endpoint, so a normal account always gets 403
		// there and it masks the real Views error.
		q := url.Values{"UserId": {s.UserID}}
		if alt, _, _, altErr := c.items(ctx, s, "/UserViews", q); altErr == nil {
			items, err = alt, nil
		}
	}
	if err != nil {
		return nil, err
	}
	out := make([]Item, 0, len(items))
	for _, it := range items {
		if visibleLibrary(it.CollectionType) {
			out = append(out, it)
		}
	}
	return out, nil
}

// Children lists one page of videos and folders inside parentID.
func Children(ctx context.Context, s Session, parentID, sort string, start, limit int) (Page, error) {
	if s.Product == ProductPlex {
		return plexChildren(ctx, s, parentID, start, limit)
	}
	c, err := sessionClient(s)
	if err != nil {
		return Page{}, err
	}
	if limit <= 0 || limit > 100 {
		limit = pageLimit
	}
	if start < 0 {
		start = 0
	}
	if sort != SortIndex {
		sort = SortName
	}
	q := url.Values{
		"ParentId":               {parentID},
		"SortBy":                 {sort},
		"SortOrder":              {"Ascending"},
		"StartIndex":             {strconv.Itoa(start)},
		"Limit":                  {strconv.Itoa(limit)},
		"Recursive":              {"false"},
		"Fields":                 {"ProductionYear,ChildCount"},
		"IncludeItemTypes":       {"Movie,Series,Season,Episode,Video,Folder,BoxSet,CollectionFolder"},
		"EnableImageTypes":       {"Primary,Thumb,Backdrop"},
		"ImageTypeLimit":         {"1"},
		"EnableTotalRecordCount": {"true"},
		"EnableUserData":         {"true"},
	}
	items, total, count, err := c.items(ctx, s, userItemsPath(s, "", q), q)
	if err != nil {
		return Page{}, err
	}
	// StartIndex counts every server result, including entries we cannot show.
	end := start + count
	page := Page{Items: items, Total: max(total, start+len(items))}
	if count > 0 && (end < total || (total == 0 && count >= limit)) {
		page.Next = end
	}
	return page, nil
}

// Latest lists the most recently added items in one library (parentID),
// newest first. Both Emby and Jellyfin serve /Users/{id}/Items/Latest;
// Jellyfin also accepts /Items/Latest with a UserId query.
func Latest(ctx context.Context, s Session, parentID string, limit int) ([]Item, error) {
	if s.Product == ProductPlex {
		return plexLatest(ctx, s, parentID, limit)
	}
	c, err := sessionClient(s)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 16
	}
	q := url.Values{
		"ParentId":         {parentID},
		"Limit":            {strconv.Itoa(limit)},
		"Fields":           {"ProductionYear,Overview,CommunityRating,CriticRating,OfficialRating,Genres"},
		"IncludeItemTypes": {"Movie,Series,Episode,Video"},
		"EnableImageTypes": {"Primary,Thumb,Backdrop"},
		"ImageTypeLimit":   {"1"},
		"GroupItems":       {"true"},
		"EnableUserData":   {"true"},
	}
	path := "/Users/" + url.PathEscape(s.UserID) + "/Items/Latest"
	if s.Product == ProductJellyfin {
		q.Set("UserId", s.UserID)
		path = "/Items/Latest"
	}
	items, _, _, err := c.items(ctx, s, path, q)
	return items, err
}

// Popular lists the signed-in user's most-played movies and series
// across the whole server, hottest first — the home hero carousel
// source. Episodes are excluded on purpose: the carousel shows
// titles, not single episodes. Emby and Jellyfin both accept
// SortBy=PlayCount (DatePlayed breaks ties toward recently watched).
func Popular(ctx context.Context, s Session, limit int) ([]Item, error) {
	if s.Product == ProductPlex {
		return plexPopular(ctx, s, limit)
	}
	c, err := sessionClient(s)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 100 {
		limit = 16
	}
	q := url.Values{
		"Recursive":        {"true"},
		"SortBy":           {"PlayCount,DatePlayed"},
		"SortOrder":        {"Descending"},
		"Limit":            {strconv.Itoa(limit)},
		"Fields":           {"ProductionYear,Overview,CommunityRating,CriticRating,OfficialRating,Genres"},
		"IncludeItemTypes": {"Movie,Series"},
		"EnableImageTypes": {"Primary,Thumb,Backdrop"},
		"ImageTypeLimit":   {"1"},
		"EnableUserData":   {"true"},
	}
	items, _, _, err := c.items(ctx, s, userItemsPath(s, "", q), q)
	return items, err
}

// Counts is a server's movie/series totals for the resource-library
// card. Zero with an error means the server did not say.
type Counts struct {
	Movies int
	Series int
}

// ServerCounts reads /Items/Counts (Emby and Jellyfin both serve it).
func ServerCounts(ctx context.Context, s Session) (Counts, error) {
	if s.Product == ProductPlex {
		return plexCounts(ctx, s)
	}
	c, err := sessionClient(s)
	if err != nil {
		return Counts{}, err
	}
	var raw struct {
		MovieCount  int `json:"moviecount"`
		SeriesCount int `json:"seriescount"`
	}
	if err := c.do(ctx, s, http.MethodGet, "/Items/Counts", nil, nil, &raw); err != nil {
		return Counts{}, err
	}
	return Counts{Movies: raw.MovieCount, Series: raw.SeriesCount}, nil
}

// Search finds movies and series matching term across the whole server.
func Search(ctx context.Context, s Session, term string, limit int) ([]Item, error) {
	if s.Product == ProductPlex {
		return plexSearch(ctx, s, term, limit)
	}
	c, err := sessionClient(s)
	if err != nil {
		return nil, err
	}
	term = strings.TrimSpace(term)
	if term == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 200 {
		limit = 60
	}
	q := url.Values{
		"SearchTerm":       {term},
		"Recursive":        {"true"},
		"Limit":            {strconv.Itoa(limit)},
		"Fields":           {"ProductionYear"},
		"IncludeItemTypes": {"Movie,Series,Episode,Video"},
		"EnableImageTypes": {"Primary,Thumb,Backdrop"},
		"ImageTypeLimit":   {"1"},
		"EnableUserData":   {"true"},
	}
	items, _, _, err := c.items(ctx, s, userItemsPath(s, "", q), q)
	return items, err
}

// SetFavorite marks or unmarks one item as a favorite on the server and
// returns the favorite state the server reports afterwards — callers
// must show that, not the state they asked for. Both servers answer
// with the updated UserItemDataDto; a response without IsFavorite is
// confirmed by re-reading the item rather than assumed.
func SetFavorite(ctx context.Context, s Session, itemID string, favorite bool) (bool, error) {
	if s.Product == ProductPlex {
		return false, ErrPlexNoFavorites
	}
	c, err := sessionClient(s)
	if err != nil {
		return false, err
	}
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return false, ErrNotVideo
	}
	method := http.MethodPost
	if !favorite {
		method = http.MethodDelete
	}
	path, query := favoritePath(s, itemID)
	var raw struct {
		IsFavorite *bool `json:"isfavorite"`
	}
	err = c.do(ctx, s, method, path, query, nil, &raw)
	if err != nil && s.Product == ProductJellyfin {
		// Jellyfin before 10.9 has no /UserFavoriteItems route; the
		// legacy user-scoped route is the only shape it answers.
		var status httpStatusError
		if errors.As(err, &status) && (status.code == http.StatusNotFound || status.code == http.StatusMethodNotAllowed) {
			raw.IsFavorite = nil
			err = c.do(ctx, s, method, legacyFavoritePath(s, itemID), nil, nil, &raw)
		}
	}
	if err != nil {
		return false, err
	}
	if raw.IsFavorite != nil {
		return *raw.IsFavorite, nil
	}
	detail, err := ItemDetail(ctx, s, itemID)
	if err != nil {
		return false, errors.New("收藏操作已发送，但没能确认服务器上的状态，请稍后重试")
	}
	return detail.IsFavorite, nil
}

// favoritePath is the mark/unmark route for the session's product:
// Jellyfin 10.9+ scopes the user by token, Emby by path.
func favoritePath(s Session, itemID string) (string, url.Values) {
	if s.Product == ProductJellyfin {
		return "/UserFavoriteItems/" + url.PathEscape(itemID), url.Values{"UserId": {s.UserID}}
	}
	return legacyFavoritePath(s, itemID), nil
}

func legacyFavoritePath(s Session, itemID string) string {
	return "/Users/" + url.PathEscape(s.UserID) + "/FavoriteItems/" + url.PathEscape(itemID)
}

// SetPlayed marks an item watched or unwatched for the signed-in
// user, returning the server-reported state. Routes mirror
// SetFavorite's split: Jellyfin 10.9+ /UserPlayedItems, Emby (and
// old Jellyfin) /Users/{id}/PlayedItems.
func SetPlayed(ctx context.Context, s Session, itemID string, played bool) (bool, error) {
	if s.Product == ProductPlex {
		return false, ErrPlexNoFavorites
	}
	c, err := sessionClient(s)
	if err != nil {
		return false, err
	}
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return false, ErrNotVideo
	}
	method := http.MethodPost
	if !played {
		method = http.MethodDelete
	}
	path := "/Users/" + url.PathEscape(s.UserID) + "/PlayedItems/" + url.PathEscape(itemID)
	if s.Product == ProductJellyfin {
		path = "/UserPlayedItems/" + url.PathEscape(itemID)
	}
	var raw struct {
		Played *bool `json:"played"`
	}
	err = c.do(ctx, s, method, path, nil, nil, &raw)
	if err != nil && s.Product == ProductJellyfin {
		var status httpStatusError
		if errors.As(err, &status) && (status.code == http.StatusNotFound || status.code == http.StatusMethodNotAllowed) {
			raw.Played = nil
			legacy := "/Users/" + url.PathEscape(s.UserID) + "/PlayedItems/" + url.PathEscape(itemID)
			err = c.do(ctx, s, method, legacy, nil, nil, &raw)
		}
	}
	if err != nil {
		return false, err
	}
	if raw.Played != nil {
		return *raw.Played, nil
	}
	detail, err := ItemDetail(ctx, s, itemID)
	if err != nil {
		return false, errors.New("已看操作已发送，但没能确认服务器上的状态，请稍后重试")
	}
	return detail.Played, nil
}

// Favorites lists the signed-in user's favorite movies and series on
// one server, name-sorted, paging until the server's total or limit.
// The IsFavorite filter is server-side on both products; the query is
// user-scoped by path on Emby and by UserId on Jellyfin.
func Favorites(ctx context.Context, s Session, limit int) ([]Item, error) {
	if s.Product == ProductPlex {
		// No favorite flag on Plex; contribute nothing instead of
		// failing the cross-server favorites aggregate.
		return nil, nil
	}
	c, err := sessionClient(s)
	if err != nil {
		return nil, err
	}
	if limit <= 0 || limit > 2000 {
		limit = 500
	}
	const pageSize = 100
	var out []Item
	seen := make(map[string]bool)
	for start := 0; len(out) < limit; {
		q := url.Values{
			"Filters":                {"IsFavorite"},
			"Recursive":              {"true"},
			"SortBy":                 {SortName},
			"SortOrder":              {"Ascending"},
			"StartIndex":             {strconv.Itoa(start)},
			"Limit":                  {strconv.Itoa(pageSize)},
			"Fields":                 {"ProductionYear"},
			"IncludeItemTypes":       {"Movie,Series,Season,Episode,Video,MusicVideo"},
			"EnableImageTypes":       {"Primary,Thumb,Backdrop"},
			"ImageTypeLimit":         {"1"},
			"EnableUserData":         {"true"},
			"EnableTotalRecordCount": {"true"},
		}
		items, total, count, err := c.items(ctx, s, userItemsPath(s, "", q), q)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			if seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			// The server-side filter is the truth here even if a
			// copy's UserData lags (Emby keys favorites by provider
			// id, so a returned copy can report IsFavorite=false).
			item.IsFavorite = true
			out = append(out, item)
			if len(out) >= limit {
				break
			}
		}
		start += count
		if count == 0 || (total > 0 && start >= total) || (total == 0 && count < pageSize) {
			break
		}
	}
	return out, nil
}

// ItemDetail fetches the full metadata of one item. Emby serves it at
// /Users/{id}/Items/{itemId}; Jellyfin at /Items/{itemId}?UserId=…
// (userItemsPath picks the shape). Fields asks for the detail-only
// metadata both servers omit from list responses.
func ItemDetail(ctx context.Context, s Session, itemID string) (Detail, error) {
	if s.Product == ProductPlex {
		return plexItemDetail(ctx, s, itemID)
	}
	c, err := sessionClient(s)
	if err != nil {
		return Detail{}, err
	}
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return Detail{}, ErrNotVideo
	}
	q := url.Values{
		"Fields":           {"Overview,People,CommunityRating,CriticRating,OfficialRating,ProductionYear,Genres,RunTimeTicks,ChildCount,MediaSources,PremiereDate,ProviderIds,RemoteTrailers"},
		"EnableImageTypes": {"Primary,Thumb,Backdrop"},
		"ImageTypeLimit":   {"10"},
		"EnableUserData":   {"true"},
	}
	var raw rawItem
	if err := c.do(ctx, s, http.MethodGet, userItemsPath(s, itemID, q), q, nil, &raw); err != nil {
		return Detail{}, err
	}
	return c.mapDetail(raw), nil
}

func (c *Client) mapDetail(raw rawItem) Detail {
	d := Detail{
		Item:           c.mapItem(raw),
		Overview:       strings.TrimSpace(raw.Overview),
		Rating:         raw.CommunityRating,
		CriticRating:   raw.CriticRating,
		OfficialRating: strings.TrimSpace(raw.OfficialRating),
		RatingIDs:      ratingIDsOf(raw.ProviderIds),
		PremiereDate:   premiereDate(raw.PremiereDate),
		IsFavorite:     raw.UserData != nil && raw.UserData.IsFavorite,
		Played:         raw.UserData != nil && raw.UserData.Played,
		ResumeSeconds:  resumeSecondsOf(raw.UserData),
		Media:          mediaInfoOf(raw.MediaSources),
		Links:          externalLinksOf(raw.ProviderIds, raw.Type),
		Sources:        mediaSourcesOf(raw.MediaSources),
		TrailerURL:     trailerURLOf(raw),
	}
	for _, genre := range raw.Genres {
		if genre = strings.TrimSpace(genre); genre != "" {
			d.Genres = append(d.Genres, genre)
		}
	}
	for _, person := range raw.People {
		name := strings.TrimSpace(person.Name)
		if name == "" {
			continue
		}
		one := Person{
			Name: name,
			Role: strings.TrimSpace(person.Role),
			Type: strings.TrimSpace(person.Type),
		}
		if id := strings.TrimSpace(person.ID); id != "" && strings.TrimSpace(person.PrimaryImageTag) != "" {
			one.ImageURL = c.base + "/Items/" + url.PathEscape(id) + "/Images/Primary?maxHeight=360&quality=85"
		}
		d.People = append(d.People, one)
	}
	if raw.RunTimeTicks > 0 {
		// RunTimeTicks is in 100ns units on both servers.
		d.RuntimeMinutes = int(raw.RunTimeTicks / (60 * 10_000_000))
	}
	if d.Item.ID != "" && strings.TrimSpace(raw.ImageTags.Primary) != "" {
		d.PosterURL = c.base + "/Items/" + url.PathEscape(d.Item.ID) + "/Images/Primary?maxHeight=1600&quality=90"
	}
	// Episodes often carry no backdrop of their own; both servers then
	// point at the series backdrop through the parent backdrop fields.
	backdropID := d.Item.ID
	backdropTags := raw.BackdropImageTags
	if len(backdropTags) == 0 && strings.TrimSpace(raw.ParentBackdropItemID) != "" && len(raw.ParentBackdropImageTags) > 0 {
		backdropID = strings.TrimSpace(raw.ParentBackdropItemID)
		backdropTags = raw.ParentBackdropImageTags
	} else if len(backdropTags) == 0 {
		backdropID = ""
	}
	if backdropID != "" {
		for i := range backdropTags {
			d.BackdropURLs = append(d.BackdropURLs,
				c.base+"/Items/"+url.PathEscape(backdropID)+"/Images/Backdrop/"+strconv.Itoa(i)+"?maxWidth=1920&quality=90")
		}
		d.BackdropURL = d.BackdropURLs[0]
	}
	return d
}

// trailerURLOf picks the first remote trailer URL the server named.
func trailerURLOf(raw rawItem) string {
	for _, t := range raw.RemoteTrailers {
		if u := strings.TrimSpace(t.URL); u != "" {
			return u
		}
	}
	return ""
}

// premiereDate keeps the date part of a server premiere timestamp
// ("2026-09-23T00:00:00.0000000Z" -> "2026-09-23").
func premiereDate(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 10 && raw[4] == '-' && raw[7] == '-' {
		return raw[:10]
	}
	return ""
}

// mediaInfoOf summarizes the first media source's streams.
func mediaInfoOf(sources []rawSource) MediaInfo {
	if len(sources) == 0 {
		return MediaInfo{}
	}
	src := sources[0]
	info := MediaInfo{SizeBytes: src.Size, Container: strings.TrimSpace(src.Container)}
	for _, st := range src.MediaStreams {
		switch strings.ToLower(strings.TrimSpace(st.Type)) {
		case "video":
			if info.VideoCodec != "" {
				continue
			}
			info.Width, info.Height = st.Width, st.Height
			info.VideoCodec = strings.TrimSpace(st.Codec)
			info.FrameRate = st.RealFrameRate
			if info.FrameRate == 0 {
				info.FrameRate = st.AverageFrameRate
			}
			info.HDR = hdrLabel(st.VideoRange, st.VideoRangeType)
		case "audio":
			if info.AudioCodec == "" {
				info.AudioCodec = strings.TrimSpace(st.Codec)
			}
		}
	}
	return info
}

// hdrLabel names the dynamic range a video stream declares.
func hdrLabel(videoRange, videoRangeType string) string {
	combined := strings.ToUpper(videoRange + " " + videoRangeType)
	switch {
	case strings.Contains(combined, "DOVI") || strings.Contains(combined, "DOLBY"):
		return "Dolby Vision"
	case strings.Contains(combined, "HDR10+") || strings.Contains(combined, "HDR10PLUS"):
		return "HDR10+"
	case strings.Contains(combined, "HDR"):
		return "HDR"
	case strings.Contains(combined, "HLG"):
		return "HLG"
	}
	return ""
}

// externalLinksOf builds detail-page links from ProviderIds. Only
// providers with a stable public URL shape are linked; an id with
// characters outside [A-Za-z0-9_-] is skipped rather than escaped
// into a guess. Order is fixed, Douban first (SenPlayer order).
func externalLinksOf(ids map[string]string, itemType string) []ExternalLink {
	byKey := make(map[string]string, len(ids))
	for key, value := range ids {
		byKey[strings.ToLower(strings.TrimSpace(key))] = strings.TrimSpace(value)
	}
	valid := func(id string) bool {
		if id == "" {
			return false
		}
		for _, r := range id {
			if r != '-' && r != '_' &&
				(r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
				return false
			}
		}
		return true
	}
	var links []ExternalLink
	add := func(name, key, url string) {
		if id := byKey[key]; valid(id) {
			links = append(links, ExternalLink{Name: name, URL: strings.Replace(url, "{id}", id, 1)})
		}
	}
	add("豆瓣", "douban", "https://movie.douban.com/subject/{id}/")
	add("IMDb", "imdb", "https://www.imdb.com/title/{id}/")
	tmdbKind := "movie"
	switch itemType {
	case "Series", "Season", "Episode":
		tmdbKind = "tv"
	}
	add("TMDB", "tmdb", "https://www.themoviedb.org/"+tmdbKind+"/{id}")
	add("TheTVDB", "tvdb", "https://thetvdb.com/dereferrer/series/{id}")
	add("Bangumi", "bangumi", "https://bgm.tv/subject/{id}")
	return links
}

// mediaSourcesOf maps every media source version with its streams
// for the detail page's media-info cards.
func mediaSourcesOf(sources []rawSource) []MediaSourceInfo {
	var out []MediaSourceInfo
	for _, src := range sources {
		if info := mediaSourceInfoOf(src); len(info.Streams) > 0 {
			out = append(out, info)
		}
	}
	return out
}

// playbackVersionsOf maps every offered version for the player's
// 资源版本 menu, including ones without stream metadata.
func playbackVersionsOf(sources []rawSource) []MediaSourceInfo {
	var out []MediaSourceInfo
	for _, src := range sources {
		if strings.TrimSpace(src.ID) == "" {
			continue
		}
		out = append(out, mediaSourceInfoOf(src))
	}
	return out
}

func mediaSourceInfoOf(src rawSource) MediaSourceInfo {
	info := MediaSourceInfo{
		ID:        strings.TrimSpace(src.ID),
		Name:      strings.TrimSpace(src.Name),
		Container: strings.TrimSpace(src.Container),
		SizeBytes: src.Size,
	}
	for _, st := range src.MediaStreams {
		kind := strings.ToLower(strings.TrimSpace(st.Type))
		if kind != "video" && kind != "audio" && kind != "subtitle" {
			continue
		}
		title := strings.TrimSpace(st.DisplayTitle)
		if title == "" {
			title = strings.TrimSpace(st.Title)
		}
		language := strings.TrimSpace(st.DisplayLanguage)
		if language == "" {
			language = strings.TrimSpace(st.Language)
		}
		frameRate := st.RealFrameRate
		if frameRate == 0 {
			frameRate = st.AverageFrameRate
		}
		videoRange := hdrLabel(st.VideoRange, st.VideoRangeType)
		if videoRange == "" {
			videoRange = strings.TrimSpace(st.VideoRange)
		}
		info.Streams = append(info.Streams, StreamInfo{
			Index: st.Index,
			Kind:  kind, Title: title, Language: language,
			Codec:                strings.TrimSpace(st.Codec),
			Width:                st.Width,
			Height:               st.Height,
			FrameRate:            frameRate,
			BitRate:              st.BitRate,
			VideoRange:           videoRange,
			VideoRangeType:       strings.TrimSpace(st.VideoRangeType),
			DvProfile:            st.DvProfile,
			ExtendedVideoSubtype: strings.TrimSpace(st.ExtendedVideoSubtype),
			Profile:              strings.TrimSpace(st.Profile),
			Level:                st.Level,
			AspectRatio:          strings.TrimSpace(st.AspectRatio),
			Interlaced:           st.IsInterlaced,
			ColorPrimaries:       strings.TrimSpace(st.ColorPrimaries),
			ColorSpace:           strings.TrimSpace(st.ColorSpace),
			ColorTransfer:        strings.TrimSpace(st.ColorTransfer),
			PixelFormat:          strings.TrimSpace(st.PixelFormat),
			ChannelLayout:        strings.TrimSpace(st.ChannelLayout),
			Channels:             st.Channels,
			SampleRate:           st.SampleRate,
			External:             st.IsExternal,
			Default:              st.IsDefault,
			Forced:               st.IsForced,
		})
	}
	return info
}

// SeriesEpisodes lists the playable episodes across the seasons of a series.
func SeriesEpisodes(ctx context.Context, s Session, seriesID string) ([]Item, error) {
	if s.Product == ProductPlex {
		return plexSeriesEpisodes(ctx, s, seriesID)
	}
	c, err := sessionClient(s)
	if err != nil {
		return nil, err
	}
	path := "/Shows/" + url.PathEscape(seriesID) + "/Episodes"
	q := url.Values{
		"UserId":           {s.UserID},
		"IsMissing":        {"false"},
		"Limit":            {strconv.Itoa(pageLimit)},
		"Fields":           {"ProductionYear,Overview,OfficialRating"},
		"ImageTypeLimit":   {"1"},
		"EnableImageTypes": {"Primary,Thumb"},
	}
	episodes := make([]Item, 0)
	seen := make(map[string]bool)
	for start := 0; ; {
		q.Set("StartIndex", strconv.Itoa(start))
		var data json.RawMessage
		if err := c.do(ctx, s, http.MethodGet, path, q, nil, &data); err != nil {
			return nil, err
		}
		page, total, err := decodeItemList(data)
		if err != nil {
			return nil, err
		}
		previous := len(seen)
		for _, raw := range page {
			item := c.mapItem(raw)
			if item.ID == "" || seen[item.ID] {
				continue
			}
			seen[item.ID] = true
			if item.Type == "Episode" && !strings.EqualFold(raw.LocationType, "Virtual") {
				episodes = append(episodes, item)
			}
		}
		start += len(page)
		if len(seen) == previous || (total > 0 && start >= total) || (total == 0 && len(page) < pageLimit) {
			break
		}
	}
	slices.SortStableFunc(episodes, func(a, b Item) int {
		return cmp.Or(cmp.Compare(a.ParentIndexNumber, b.ParentIndexNumber), cmp.Compare(a.IndexNumber, b.IndexNumber))
	})
	return episodes, nil
}

// ResolvePlayback negotiates playback for itemID: direct play when
// the server agrees the player can take the file as-is, otherwise
// the server's remux/transcode stream. It never refuses an item
// merely for needing conversion.
func ResolvePlayback(ctx context.Context, s Session, itemID string) (Playback, error) {
	if s.Product == ProductPlex {
		return plexPlayback(ctx, s, itemID)
	}
	c, err := sessionClient(s)
	if err != nil {
		return Playback{}, err
	}
	return c.resolvePlayback(ctx, s, itemID, -1, "")
}

// ResolvePlaybackWithAudio is ResolvePlayback with a chosen audio
// stream index: direct play is unchanged (mpv switches in-file),
// while a remux/transcode URL is negotiated for that audio track.
func ResolvePlaybackWithAudio(ctx context.Context, s Session, itemID string, audioIndex int) (Playback, error) {
	if s.Product == ProductPlex {
		// Direct play only; mpv switches audio inside the file.
		return plexPlayback(ctx, s, itemID)
	}
	c, err := sessionClient(s)
	if err != nil {
		return Playback{}, err
	}
	return c.resolvePlayback(ctx, s, itemID, audioIndex, "")
}

// ResolvePlaybackWithAudioAndSource additionally pins a chosen
// media source version （资源版本） by MediaSourceId; "" picks the
// server-best version. A pinned version that is gone or unplayable
// falls back to the best playable one, with Playback.MediaSourceID
// naming what actually plays.
func ResolvePlaybackWithAudioAndSource(ctx context.Context, s Session, itemID string, audioIndex int, sourceID string) (Playback, error) {
	if s.Product == ProductPlex {
		return plexPlayback(ctx, s, itemID)
	}
	c, err := sessionClient(s)
	if err != nil {
		return Playback{}, err
	}
	return c.resolvePlayback(ctx, s, itemID, audioIndex, strings.TrimSpace(sourceID))
}

// StopTranscoding tells the server to kill the encoding job for a
// transcoding Playback. Best-effort: the server also reaps idle jobs.
func StopTranscoding(ctx context.Context, s Session, playSessionID string) error {
	if s.Product == ProductPlex {
		return nil // direct play runs no encoding job
	}
	c, err := sessionClient(s)
	if err != nil {
		return err
	}
	q := url.Values{}
	// Same route both servers; parameter casing follows each one's
	// documented spelling (binding is case-insensitive, but match it).
	if s.Product == ProductJellyfin {
		q.Set("deviceId", s.DeviceID)
		if playSessionID != "" {
			q.Set("playSessionId", playSessionID)
		}
	} else {
		q.Set("DeviceId", s.DeviceID)
		if playSessionID != "" {
			q.Set("PlaySessionId", playSessionID)
		}
	}
	return c.do(ctx, s, http.MethodDelete, "/Videos/ActiveEncodings", q, nil, nil)
}

func sessionClient(s Session) (*Client, error) {
	if strings.TrimSpace(s.BaseURL) == "" || strings.TrimSpace(s.UserID) == "" || cleanHeaderValue(s.AccessToken) == "" {
		return nil, ErrUnauthorized
	}
	return New(s.BaseURL)
}

func userItemsPath(s Session, itemID string, q url.Values) string {
	suffix := "/Items"
	if itemID != "" {
		suffix += "/" + url.PathEscape(itemID)
	}
	if s.Product == ProductJellyfin {
		q.Set("UserId", s.UserID)
		return suffix
	}
	return "/Users/" + url.PathEscape(s.UserID) + suffix
}

// Logout revokes the access token. Failure is not fatal for local removal.
func Logout(ctx context.Context, s Session) error {
	if s.Product == ProductPlex {
		return nil // a pasted token is revoked on plex.tv, not here
	}
	if strings.TrimSpace(s.AccessToken) == "" {
		return nil
	}
	c, err := New(s.BaseURL)
	if err != nil {
		return err
	}
	return c.do(ctx, s, http.MethodPost, "/Sessions/Logout", nil, nil, nil)
}

// Artwork fetches an image using credentials scoped to the server's origin.
func Artwork(ctx context.Context, s Session, target string, limit int64) ([]byte, error) {
	c, err := sessionClient(s)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, errors.New("无效的海报地址")
	}
	base, _ := url.Parse(c.base)
	if !sameOrigin(base, req.URL) || req.URL.User != nil {
		return nil, errors.New("海报地址与服务器不一致")
	}
	for name, value := range AuthHeaders(s) {
		req.Header.Set(name, value)
	}
	if s.Product == ProductPlex {
		req.Header.Set("Accept", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, errors.New("无法加载服务器海报")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("海报请求返回 HTTP %d", resp.StatusCode)
	}
	data, exceeded, err := httpx.ReadLimit(resp.Body, resp.ContentLength, limit)
	if err != nil || exceeded {
		return nil, errors.New("无法读取服务器海报")
	}
	return data, nil
}

// AuthHeaders returns the headers a later media or image request must send.
// The token is not placed in the URL.
func AuthHeaders(s Session) map[string]string {
	token := cleanHeaderValue(s.AccessToken)
	h := map[string]string{"User-Agent": userAgent}
	switch s.Product {
	case ProductEmby:
		emby := embyAuthorization(s.UserID, s.DeviceID, token)
		h["Authorization"] = emby
		h["X-Emby-Authorization"] = emby
		if token != "" {
			h["X-Emby-Token"] = token
		}
	case ProductJellyfin:
		h["Authorization"] = jellyfinAuthorization(s.DeviceID, token)
	case ProductPlex:
		if token != "" {
			h["X-Plex-Token"] = token
		}
		if id := cleanHeaderValue(s.DeviceID); id != "" {
			h["X-Plex-Client-Identifier"] = id
		}
		h["X-Plex-Product"] = "NanPlayer"
		h["X-Plex-Device-Name"] = "NanPlayer"
		h["X-Plex-Version"] = clientVersion
	default:
		h["Authorization"] = jellyfinAuthorization(s.DeviceID, token)
		h["X-Emby-Authorization"] = embyAuthorization(s.UserID, s.DeviceID, token)
		if token != "" {
			h["X-Emby-Token"] = token
		}
	}
	return h
}

func authHeaderValue(scheme string, quote func(string) string, userID, deviceID, token string) string {
	parts := make([]string, 0, 6)
	if strings.TrimSpace(userID) != "" {
		parts = append(parts, "UserId="+quote(userID))
	}
	parts = append(parts,
		"Client="+quote(clientName),
		"Device="+quote(deviceName),
		"DeviceId="+quote(deviceID),
		"Version="+quote(clientVersion),
	)
	if token != "" {
		parts = append(parts, "Token="+quote(token))
	}
	return scheme + " " + strings.Join(parts, ", ")
}

func embyAuthorization(userID, deviceID, token string) string {
	if strings.ContainsAny(token, "\",") {
		token = ""
	}
	return authHeaderValue("Emby", quoteEmby, userID, deviceID, token)
}

func jellyfinAuthorization(deviceID, token string) string {
	return authHeaderValue("MediaBrowser", quoteJellyfin, "", deviceID, token)
}

func quoteEmby(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == '"' || r == ',' || r < 32 || r > 126 {
			return '_'
		}
		return r
	}, s)
	return `"` + s + `"`
}

func quoteJellyfin(s string) string {
	// Jellyfin percent-decodes each quoted value. PathEscape leaves
	// unreserved characters unchanged and encodes quotes, commas, and spaces.
	return `"` + url.PathEscape(s) + `"`
}

// resolvePlayback asks PlaybackInfo first. A server that cannot
// answer it (very old, or a proxy in the way) falls back to the item's
// own MediaSources, and a source that still cannot direct-play there
// gets a hand-built HLS transcode URL instead of a refusal. Auth
// failures are never masked by the fallback.
func (c *Client) resolvePlayback(ctx context.Context, s Session, itemID string, audioIndex int, sourceID string) (Playback, error) {
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return Playback{}, ErrNotVideo
	}
	sources, playSessionID, err := c.playbackInfo(ctx, s, itemID, audioIndex)
	if err == nil && len(sources) > 0 {
		if source, ok := pickPlaybackSourceFor(sources, sourceID); ok {
			play, err := c.playbackForSource(s, itemID, source, playSessionID, Item{ID: itemID}, audioIndex)
			if err == nil {
				play.Chapters = c.itemChapters(ctx, s, itemID)
				play.Versions = playbackVersionsOf(sources)
			}
			return play, err
		}
		return Playback{}, noPlayableSourceError(sources)
	}
	if errors.Is(err, ErrUnauthorized) {
		return Playback{}, err
	}
	// Fallback: the item document's MediaSources.
	q := url.Values{"Fields": {"MediaSources,Chapters"}}
	var raw rawItem
	if err := c.do(ctx, s, http.MethodGet, userItemsPath(s, itemID, q), q, nil, &raw); err != nil {
		return Playback{}, err
	}
	item := c.mapItem(raw)
	if item.Folder || (item.Type != "" && !item.Playable) {
		return Playback{}, ErrNotVideo
	}
	if len(raw.MediaSources) == 0 {
		// No source metadata at all: the static stream route is the
		// historical last resort and the server resolves it.
		play, err := c.playbackForSource(s, itemID, mediaSource{ID: itemID, Mode: modeDirect}, "", item, audioIndex)
		play.Chapters = mapChapters(raw.Chapters)
		return play, err
	}
	source, ok := pickPlaybackSourceFor(raw.MediaSources, sourceID)
	if !ok {
		return Playback{}, noPlayableSourceError(raw.MediaSources)
	}
	play, err := c.playbackForSource(s, itemID, source, "", item, audioIndex)
	play.Chapters = mapChapters(raw.Chapters)
	play.Versions = playbackVersionsOf(raw.MediaSources)
	return play, err
}

// playbackInfo posts the device profile and returns the server's
// per-source verdicts plus the play session id.
func (c *Client) playbackInfo(ctx context.Context, s Session, itemID string, audioIndex int) ([]rawSource, string, error) {
	body := map[string]any{
		"UserId":               s.UserID,
		"DeviceProfile":        deviceProfile(s),
		"EnableDirectPlay":     true,
		"EnableDirectStream":   true,
		"EnableTranscoding":    true,
		"AllowVideoStreamCopy": true,
		"AllowAudioStreamCopy": true,
		"AutoOpenLiveStream":   false,
		"MaxStreamingBitrate":  maxStreamingBitrate,
		"StartTimeTicks":       0,
	}
	if audioIndex >= 0 {
		body["AudioStreamIndex"] = audioIndex
	}
	q := url.Values{"UserId": {s.UserID}}
	var raw struct {
		MediaSources  []rawSource `json:"mediasources"`
		PlaySessionID string      `json:"playsessionid"`
		ErrorCode     string      `json:"errorcode"`
	}
	path := "/Items/" + url.PathEscape(itemID) + "/PlaybackInfo"
	if err := c.do(ctx, s, http.MethodPost, path, q, body, &raw); err != nil {
		return nil, "", err
	}
	if raw.ErrorCode != "" && len(raw.MediaSources) == 0 {
		return nil, "", ErrNoPlayableSource
	}
	return raw.MediaSources, strings.TrimSpace(raw.PlaySessionID), nil
}

const maxStreamingBitrate = 200_000_000 // effectively uncapped; the LAN decides

// deviceProfile describes the mpv player honestly but broadly: it
// software-decodes essentially every container/codec a library holds,
// so direct play is claimed widely and the server only converts what
// truly cannot be taken as-is (or what user policy forbids). No codec
// conditions means no HDR/profile/channel-driven transcodes. Subtitle
// profiles never declare Encode, so subtitles alone never force a
// burn-in transcode; the one transcoding profile is HLS/TS H.264 with
// AAC/AC3/EAC3 audio copy where possible.
func deviceProfile(s Session) map[string]any {
	return map[string]any{
		"Name":                             deviceName,
		"Id":                               s.DeviceID,
		"MaxStreamingBitrate":              maxStreamingBitrate,
		"MaxStaticBitrate":                 maxStreamingBitrate,
		"MusicStreamingTranscodingBitrate": 320_000,
		"DirectPlayProfiles": []map[string]any{
			{
				"Container":  "mkv,mp4,m4v,avi,ts,m2ts,mts,webm,mov,wmv,flv,mpeg,mpg,ogv,asf,3gp,wtv,rmvb,rm,divx,f4v,vob,iso,m4a,mp3,flac",
				"Type":       "Video",
				"VideoCodec": "h264,hevc,h265,vp9,vp8,av1,mpeg4,mpeg2video,mpeg1video,vc1,wmv3,wmv2,wmv1,theora,rv40,rv30,h263,flv1,svq3,avs,cavs",
				"AudioCodec": "aac,mp3,ac3,eac3,dts,dtshd,truehd,flac,opus,vorbis,alac,wma,mp2,mp1,pcm,pcm_s16le,pcm_s24le,pcm_bluray,aac_latm,adpcm,amr_nb,amr_wb,gsm,cook,atrac3",
			},
		},
		"TranscodingProfiles": []map[string]any{
			{
				"Container":           "ts",
				"Type":                "Video",
				"AudioCodec":          "aac,ac3,eac3,mp3",
				"VideoCodec":          "h264",
				"Context":             "Streaming",
				"Protocol":            "hls",
				"MaxAudioChannels":    "6",
				"MinSegments":         1,
				"BreakOnNonKeyFrames": true,
			},
			{
				"Container":        "mp4",
				"Type":             "Video",
				"AudioCodec":       "aac",
				"VideoCodec":       "h264",
				"Context":          "Streaming",
				"Protocol":         "http",
				"MaxAudioChannels": "6",
			},
		},
		"CodecProfiles": []map[string]any{},
		"SubtitleProfiles": []map[string]any{
			{"Format": "srt", "Method": "Embed"},
			{"Format": "srt", "Method": "External"},
			{"Format": "subrip", "Method": "Embed"},
			{"Format": "subrip", "Method": "External"},
			{"Format": "vtt", "Method": "Embed"},
			{"Format": "vtt", "Method": "External"},
			{"Format": "ass", "Method": "Embed"},
			{"Format": "ass", "Method": "External"},
			{"Format": "ssa", "Method": "Embed"},
			{"Format": "ssa", "Method": "External"},
			{"Format": "pgs", "Method": "Embed"},
			{"Format": "pgssub", "Method": "Embed"},
			{"Format": "hdmv_pgs_subtitle", "Method": "Embed"},
			{"Format": "dvdsub", "Method": "Embed"},
			{"Format": "dvbsub", "Method": "Embed"},
			{"Format": "mov_text", "Method": "Embed"},
			{"Format": "tx3g", "Method": "Embed"},
			{"Format": "cc", "Method": "Embed"},
		},
	}
}

// playbackForSource turns the chosen source into a stream URL.
func (c *Client) playbackForSource(s Session, itemID string, source mediaSource, playSessionID string, item Item, audioIndex int) (Playback, error) {
	if source.ID == "" {
		source.ID = itemID
	}
	if playSessionID == "" {
		var err error
		playSessionID, err = newDeviceID()
		if err != nil {
			return Playback{}, err
		}
	}
	container := safeContainer(source.Container)
	if container == "" {
		container = safeContainer(extOf(source.Path))
	}
	play := Playback{
		Container:     container,
		MediaSourceID: source.ID,
		Item:          item,
		PlaySessionID: playSessionID,
		Tracks:        source.Tracks,
		AudioIndex:    audioIndex,
	}
	switch source.Mode {
	case modeDirect:
		// An HTTP (.strm/remote) source plays one of three ways, in
		// order: the server-addressed DirectStreamUrl when it gave
		// one; on Jellyfin the Path URL itself (no auth headers —
		// headersForTarget only attaches them same-origin, so the
		// token never reaches a third-party host); otherwise the
		// server's static stream route, which resolves the remote
		// source itself and redirects to it. The last is also the
		// only route when PlaybackInfo hid the Path, and the safer
		// one on Emby, where the Path may be an address only the
		// server can reach. The proxy follows the redirect and
		// drops the credential headers cross-origin.
		target := ""
		if source.DirectStreamURL != "" {
			// api_key stripped, auth rides headers/proxy.
			if resolved, err := c.resolveTranscodingURL(source.DirectStreamURL); err == nil {
				target = resolved
			}
		}
		if target == "" && source.RemoteURL != "" && s.Product == ProductJellyfin {
			target = source.RemoteURL
		}
		if target == "" {
			streamContainer := container
			if source.RemoteURL != "" {
				// The metadata may describe a STRM pointer rather
				// than the video container; let the server name it.
				streamContainer = ""
			}
			target = streamURL(c.base, itemID, streamContainer, source.ID, s, playSessionID, true)
		}
		play.URL = target
	case modeTranscodeURL:
		target, err := c.resolveTranscodingURL(source.TranscodingURL)
		if err != nil {
			return Playback{}, err
		}
		play.URL = target
		play.Transcoding = true
		if strings.EqualFold(source.TranscodingSubProtocol, "hls") || strings.HasSuffix(strings.ToLower(targetPath(target)), ".m3u8") {
			play.Container = "m3u8"
		} else if tc := safeContainer(source.TranscodingContainer); tc != "" {
			play.Container = tc
		}
	case modeRemux:
		// Direct stream without a TranscodingUrl: the non-static
		// stream route remuxes into the profile's container.
		play.URL = streamURL(c.base, itemID, container, source.ID, s, playSessionID, false)
		play.Transcoding = true
	case modeManualHLS:
		play.URL = manualTranscodeURL(c.base, itemID, source.ID, s.DeviceID, playSessionID)
		play.Container = "m3u8"
		play.Transcoding = true
	}
	for i, tr := range play.Tracks {
		if tr.Kind != "subtitle" || !tr.External {
			continue
		}
		if tr.DeliveryURL == "" {
			ext := safeContainer(tr.Codec)
			if ext == "" {
				ext = "srt"
			}
			play.Tracks[i].DeliveryURL = strings.TrimRight(c.base, "/") + "/Videos/" + url.PathEscape(itemID) + "/" + url.PathEscape(source.ID) + "/Subtitles/" + strconv.Itoa(tr.Index) + "/Stream." + ext + "?api_key=" + url.QueryEscape(s.AccessToken)
		} else if u, err := url.Parse(tr.DeliveryURL); err == nil && !u.IsAbs() {
			if base, err := url.Parse(c.base + "/"); err == nil {
				play.Tracks[i].DeliveryURL = base.ResolveReference(u).String()
			}
		}
	}
	if audioIndex >= 0 && source.Mode != modeDirect {
		play.URL = withAudioStreamIndex(play.URL, audioIndex)
	}
	play.Headers = headersForTarget(play.URL, s)
	return play, nil
}

// withAudioStreamIndex pins a remux/transcode URL to one audio track.
func withAudioStreamIndex(raw string, index int) string {
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	q := u.Query()
	q.Set("AudioStreamIndex", strconv.Itoa(index))
	u.RawQuery = q.Encode()
	return u.String()
}

// itemChapters best-effort fetches chapter/intro markers; playback
// never fails because markers are unavailable.
func (c *Client) itemChapters(ctx context.Context, s Session, itemID string) []Chapter {
	q := url.Values{"Fields": {"Chapters"}}
	var raw rawItem
	if err := c.do(ctx, s, http.MethodGet, userItemsPath(s, itemID, q), q, nil, &raw); err != nil {
		return nil
	}
	return mapChapters(raw.Chapters)
}

func mapChapters(raw []rawChapter) []Chapter {
	var out []Chapter
	for _, ch := range raw {
		out = append(out, Chapter{
			Title: strings.TrimSpace(ch.Name), MarkerType: strings.TrimSpace(ch.MarkerType),
			StartSeconds: float64(ch.StartPositionTicks) / 10_000_000,
		})
	}
	return out
}

// resolveTranscodingURL absolutizes a server-returned TranscodingUrl
// and strips the api_key credential it carries; the proxy sends the
// auth headers to this origin instead.
func (c *Client) resolveTranscodingURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", ErrNoPlayableSource
	}
	base, err := url.Parse(c.base + "/")
	if err != nil {
		return "", ErrNoPlayableSource
	}
	ref, err := url.Parse(raw)
	if err != nil || (ref.Scheme != "" && ref.Scheme != "http" && ref.Scheme != "https") {
		return "", ErrNoPlayableSource
	}
	u := base.ResolveReference(ref)
	q := u.Query()
	for key := range q {
		if strings.EqualFold(key, "api_key") || strings.EqualFold(key, "ApiKey") {
			q.Del(key)
		}
	}
	u.RawQuery = q.Encode()
	u.Fragment = ""
	return u.String(), nil
}

func targetPath(raw string) string {
	if u, err := url.Parse(raw); err == nil {
		return u.Path
	}
	return raw
}

// manualTranscodeURL builds the HLS transcode request both servers
// accept when PlaybackInfo gave no TranscodingUrl to use.
func manualTranscodeURL(base, itemID, mediaSourceID, deviceID, playSessionID string) string {
	q := url.Values{}
	q.Set("MediaSourceId", mediaSourceID)
	q.Set("DeviceId", deviceID)
	q.Set("PlaySessionId", playSessionID)
	q.Set("VideoCodec", "h264")
	q.Set("AudioCodec", "aac,ac3,eac3,mp3")
	q.Set("TranscodingMaxAudioChannels", "6")
	q.Set("SegmentContainer", "ts")
	q.Set("MinSegments", "1")
	q.Set("BreakOnNonKeyFrames", "true")
	q.Set("StartTimeTicks", "0")
	return strings.TrimRight(base, "/") + "/Videos/" + url.PathEscape(itemID) + "/master.m3u8?" + q.Encode()
}

func headersForTarget(target string, s Session) map[string]string {
	u, err := url.Parse(target)
	base, errBase := url.Parse(s.BaseURL)
	if err != nil || errBase != nil || !sameOrigin(base, u) {
		return nil
	}
	return AuthHeaders(s)
}

func streamURL(base, itemID, container, mediaSourceID string, s Session, playSessionID string, static bool) string {
	p := "/Videos/" + url.PathEscape(itemID) + "/stream"
	if container != "" {
		p += "." + container
	}
	q := url.Values{}
	if static {
		q.Set("static", "true")
	}
	if mediaSourceID != "" {
		q.Set("MediaSourceId", mediaSourceID)
	}
	if s.DeviceID != "" {
		q.Set("DeviceId", s.DeviceID)
	}
	if s.UserID != "" {
		q.Set("UserId", s.UserID)
	}
	if playSessionID != "" {
		q.Set("PlaySessionId", playSessionID)
	}
	return strings.TrimRight(base, "/") + p + "?" + q.Encode()
}

type sourceMode int

const (
	modeDirect       sourceMode = iota // original file, static stream
	modeRemux                          // direct stream: container change only
	modeTranscodeURL                   // server-supplied TranscodingUrl
	modeManualHLS                      // hand-built master.m3u8 transcode
)

type mediaSource struct {
	ID                     string
	Container              string
	Path                   string
	RemoteURL              string
	DirectStreamURL        string
	Mode                   sourceMode
	Rank                   int
	TranscodingURL         string
	TranscodingSubProtocol string
	TranscodingContainer   string
	Tracks                 []StreamTrack
}

type rawStream struct {
	Index        int    `json:"index"`
	Type         string `json:"type"`
	Codec        string `json:"codec"`
	Language     string `json:"language"`
	Title        string `json:"title"`
	DisplayTitle string `json:"displaytitle"`
	IsDefault    bool   `json:"isdefault"`
	IsForced     bool   `json:"isforced"`
	IsExternal   bool   `json:"isexternal"`
	DeliveryURL  string `json:"deliveryurl"`

	// Video stream technical fields for the detail meta line.
	Width                int     `json:"width"`
	Height               int     `json:"height"`
	RealFrameRate        float64 `json:"realframerate"`
	AverageFrameRate     float64 `json:"averageframerate"`
	VideoRange           string  `json:"videorange"`
	VideoRangeType       string  `json:"videorangetype"`
	DvProfile            *int    `json:"dvprofile"`
	ExtendedVideoSubtype string  `json:"extendedvideosubtype"`

	// Technical fields for the detail page's media-info cards.
	// IsInterlaced is a pointer so "server did not say" stays
	// distinct from an explicit false.
	DisplayLanguage string  `json:"displaylanguage"`
	BitRate         int64   `json:"bitrate"`
	Profile         string  `json:"profile"`
	Level           float64 `json:"level"`
	AspectRatio     string  `json:"aspectratio"`
	IsInterlaced    *bool   `json:"isinterlaced"`
	ColorPrimaries  string  `json:"colorprimaries"`
	ColorSpace      string  `json:"colorspace"`
	ColorTransfer   string  `json:"colortransfer"`
	PixelFormat     string  `json:"pixelformat"`
	ChannelLayout   string  `json:"channellayout"`
	Channels        int     `json:"channels"`
	SampleRate      int     `json:"samplerate"`
}

type rawChapter struct {
	Name               string `json:"name"`
	MarkerType         string `json:"markertype"`
	StartPositionTicks int64  `json:"startpositionticks"`
}

// pickPlaybackSource chooses how to play: direct play beats remux,
// which beats a server transcode URL, which beats a hand-built HLS
// request. A source the server says cannot be played at all (no
// direct, no stream, no transcode) is skipped, never refused outright
// while another version can play.
func pickPlaybackSource(sources []rawSource) (mediaSource, bool) {
	best := mediaSource{Rank: -1}
	found := false
	for _, src := range sources {
		candidate, ok := src.playbackCandidate()
		if !ok || candidate.Rank <= best.Rank {
			continue
		}
		found = true
		best = candidate
	}
	return best, found
}

// pickPlaybackSourceFor honors a pinned version when it is still
// offered and playable, else the best playable source.
func pickPlaybackSourceFor(sources []rawSource, sourceID string) (mediaSource, bool) {
	if sourceID != "" {
		for _, src := range sources {
			if strings.TrimSpace(src.ID) == sourceID {
				if candidate, ok := src.playbackCandidate(); ok {
					return candidate, true
				}
				break
			}
		}
	}
	return pickPlaybackSource(sources)
}

// noPlayableSourceError is reached only when forced direct play is
// impossible too (no file/HTTP source to stream); it names what the
// server actually offered instead of a bare refusal. Protocols are
// deduplicated and truncated: an item with twenty Http versions must
// not flood the message with "Http/Http/Http/…".
func noPlayableSourceError(sources []rawSource) error {
	var protocols []string
	seen := map[string]bool{}
	for _, src := range sources {
		protocol := strings.TrimSpace(src.Protocol)
		if protocol == "" {
			protocol = "未知协议"
		}
		if key := strings.ToLower(protocol); !seen[key] {
			seen[key] = true
			protocols = append(protocols, protocol)
		}
	}
	if len(protocols) == 0 {
		return fmt.Errorf("%w：服务器没有返回媒体源", ErrNoPlayableSource)
	}
	shown := protocols
	suffix := ""
	if len(shown) > 4 {
		shown = shown[:4]
		suffix = fmt.Sprintf(" 等 %d 种", len(protocols))
	}
	return fmt.Errorf("%w：媒体源协议 %s%s 无法直放，服务器也未提供转码", ErrNoPlayableSource, strings.Join(shown, "/"), suffix)
}

type rawSource struct {
	ID                     string      `json:"id"`
	Name                   string      `json:"name"`
	Container              string      `json:"container"`
	Size                   int64       `json:"size"`
	Protocol               string      `json:"protocol"`
	Path                   string      `json:"path"`
	DirectPlay             *bool       `json:"supportsdirectplay"`
	DirectStream           *bool       `json:"supportsdirectstream"`
	Transcoding            *bool       `json:"supportstranscoding"`
	DirectStreamURL        string      `json:"directstreamurl"`
	TranscodingURL         string      `json:"transcodingurl"`
	TranscodingSubProtocol string      `json:"transcodingsubprotocol"`
	TranscodingContainer   string      `json:"transcodingcontainer"`
	MediaStreams           []rawStream `json:"mediastreams"`
}

func (s rawSource) playbackCandidate() (mediaSource, bool) {
	out := mediaSource{
		Tracks:                 mapStreams(s.MediaStreams),
		ID:                     strings.TrimSpace(s.ID),
		Container:              s.Container,
		Path:                   s.Path,
		DirectStreamURL:        strings.TrimSpace(s.DirectStreamURL),
		TranscodingURL:         strings.TrimSpace(s.TranscodingURL),
		TranscodingSubProtocol: strings.TrimSpace(s.TranscodingSubProtocol),
		TranscodingContainer:   strings.TrimSpace(s.TranscodingContainer),
	}
	protocol := strings.ToLower(strings.TrimSpace(s.Protocol))
	remote, isRemote := httpURL(s.Path)
	if isRemote && protocol != "" && protocol != "file" {
		out.RemoteURL = remote
	}
	// The static stream route can serve local files and HTTP sources
	// the server resolves; other protocols (rtsp, udp, ...) only play
	// through a server conversion. An Http source is directable even
	// when its Path is missing or unparseable: PlaybackInfo commonly
	// hides the remote Path (.strm libraries on shared servers), but
	// the server still streams that source by MediaSourceId and
	// redirects to the remote file. A server-addressed
	// DirectStreamUrl is likewise playable whatever the protocol.
	directable := protocol == "" || protocol == "file" ||
		protocol == "http" || protocol == "https" ||
		out.RemoteURL != "" || out.DirectStreamURL != ""
	switch {
	case s.DirectPlay != nil && *s.DirectPlay && directable:
		out.Mode, out.Rank = modeDirect, 40
	case s.DirectPlay == nil && s.DirectStream == nil && s.Transcoding == nil && directable:
		// No verdicts at all (bare item document): historical
		// assumption that the static route works.
		out.Mode, out.Rank = modeDirect, 30
	case out.TranscodingURL != "" && (s.Transcoding == nil || *s.Transcoding):
		out.Mode, out.Rank = modeTranscodeURL, 20
	case s.DirectStream != nil && *s.DirectStream && directable:
		out.Mode, out.Rank = modeRemux, 15
	case s.Transcoding != nil && *s.Transcoding:
		out.Mode, out.Rank = modeManualHLS, 10
	case directable:
		// Forced direct play: the server refused every mode (the
		// common 公益服 shape — transcoding forbidden by policy and
		// the profile verdict still says no). The static stream
		// route serves the original file regardless of that verdict
		// (for an Http/.strm source it redirects to the remote
		// file), and mpv decodes it in hardware or software.
		// Ranked last so any server-approved version wins — among
		// equal ranks pickPlaybackSource keeps the first source;
		// refusing outright only remains for sources with no
		// file/HTTP stream at all.
		out.Mode, out.Rank = modeDirect, 5
	default:
		return mediaSource{}, false
	}
	// A direct-stream verdict with a TranscodingUrl is a remux the
	// server already addressed; it outranks a full transcode URL from
	// another version but not a direct play.
	if out.Mode == modeTranscodeURL && s.DirectStream != nil && *s.DirectStream {
		out.Rank = 25
	}
	return out, true
}
func mapStreams(raw []rawStream) []StreamTrack {
	var out []StreamTrack
	for _, st := range raw {
		kind := strings.ToLower(strings.TrimSpace(st.Type))
		if kind != "audio" && kind != "subtitle" {
			continue
		}
		title := strings.TrimSpace(st.DisplayTitle)
		if title == "" {
			title = strings.TrimSpace(st.Title)
		}
		out = append(out, StreamTrack{
			Index: st.Index, Kind: kind, Title: title,
			Language: strings.TrimSpace(st.Language), Codec: strings.TrimSpace(st.Codec),
			Default: st.IsDefault, Forced: st.IsForced, External: st.IsExternal,
			DeliveryURL: strings.TrimSpace(st.DeliveryURL),
		})
	}
	return out
}

func httpURL(raw string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	u.Fragment = ""
	return u.String(), true
}

func safeContainer(raw string) string {
	raw = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), "."))
	if i := strings.IndexAny(raw, ",; "); i >= 0 {
		raw = raw[:i]
	}
	switch raw {
	case "mkv", "mp4", "m4v", "avi", "ts", "m2ts", "webm", "mov", "wmv", "mpeg", "mpg", "flv", "ogv", "asf", "3gp", "wtv":
		return raw
	default:
		return ""
	}
}

func extOf(p string) string {
	p = strings.TrimSpace(p)
	if i := strings.LastIndex(p, "."); i >= 0 && i > strings.LastIndex(p, "/") {
		return p[i+1:]
	}
	return ""
}

func visibleLibrary(collectionType string) bool {
	switch strings.ToLower(strings.TrimSpace(collectionType)) {
	case "music", "musicvideos", "photos", "books", "livetv", "playlists":
		return false
	default:
		return true
	}
}

type rawItem struct {
	ID                string `json:"id"`
	Name              string `json:"name"`
	Type              string `json:"type"`
	CollectionType    string `json:"collectiontype"`
	ProductionYear    int    `json:"productionyear"`
	IndexNumber       int    `json:"indexnumber"`
	ParentIndexNumber int    `json:"parentindexnumber"`
	SeriesName        string `json:"seriesname"`
	SeriesID          string `json:"seriesid"`
	LocationType      string `json:"locationtype"`
	IsFolder          bool   `json:"isfolder"`
	ImageTags         struct {
		Primary string `json:"primary"`
		Thumb   string `json:"thumb"`
	} `json:"imagetags"`
	BackdropImageTags []string     `json:"backdropimagetags"`
	MediaSources      []rawSource  `json:"mediasources"`
	Chapters          []rawChapter `json:"chapters"`

	// Detail-only fields, present when Fields asks for them.
	Overview                string            `json:"overview"`
	CommunityRating         float64           `json:"communityrating"`
	CriticRating            float64           `json:"criticrating"`
	OfficialRating          string            `json:"officialrating"`
	PremiereDate            string            `json:"premieredate"`
	Genres                  []string          `json:"genres"`
	RunTimeTicks            int64             `json:"runtimeticks"`
	People                  []rawPerson       `json:"people"`
	UserData                *rawUserData      `json:"userdata"`
	ParentBackdropItemID    string            `json:"parentbackdropitemid"`
	ParentBackdropImageTags []string          `json:"parentbackdropimagetags"`
	ProviderIds             map[string]string `json:"providerids"`
	RemoteTrailers          []struct {
		URL string `json:"url"`
	} `json:"remotetrailers"`
}

type rawUserData struct {
	IsFavorite            bool  `json:"isfavorite"`
	Played                bool  `json:"played"`
	PlayCount             int   `json:"playcount"`
	PlaybackPositionTicks int64 `json:"playbackpositionticks"`
}

func resumeSecondsOf(u *rawUserData) float64 {
	if u == nil || u.PlaybackPositionTicks <= 0 {
		return 0
	}
	return float64(u.PlaybackPositionTicks) / 10_000_000
}

type rawPerson struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Role            string `json:"role"`
	Type            string `json:"type"`
	PrimaryImageTag string `json:"primaryimagetag"`
}

func (c *Client) items(ctx context.Context, s Session, path string, query url.Values) (items []Item, total, count int, err error) {
	var raw json.RawMessage
	if err := c.do(ctx, s, http.MethodGet, path, query, nil, &raw); err != nil {
		return nil, 0, 0, err
	}
	list, total, err := decodeItemList(raw)
	if err != nil {
		return nil, 0, 0, err
	}
	out := make([]Item, 0, len(list))
	for _, one := range list {
		it := c.mapItem(one)
		if it.ID == "" || (!it.Folder && !it.Playable) {
			continue
		}
		out = append(out, it)
	}
	return out, total, len(list), nil
}

func (c *Client) mapItem(raw rawItem) Item {
	it := Item{
		ID:                strings.TrimSpace(raw.ID),
		Name:              strings.TrimSpace(raw.Name),
		Type:              strings.TrimSpace(raw.Type),
		CollectionType:    strings.TrimSpace(raw.CollectionType),
		IndexNumber:       raw.IndexNumber,
		ParentIndexNumber: raw.ParentIndexNumber,
		SeriesName:        strings.TrimSpace(raw.SeriesName),
		SeriesID:          strings.TrimSpace(raw.SeriesID),
	}
	if raw.ProductionYear > 0 {
		it.Year = strconv.Itoa(raw.ProductionYear)
	}
	it.IsFavorite = raw.UserData != nil && raw.UserData.IsFavorite
	if raw.UserData != nil {
		it.PlayCount = raw.UserData.PlayCount
	}
	it.Overview = strings.TrimSpace(raw.Overview)
	it.OfficialRating = strings.TrimSpace(raw.OfficialRating)
	it.Rating = raw.CommunityRating
	it.CriticRating = raw.CriticRating
	for _, genre := range raw.Genres {
		if genre = strings.TrimSpace(genre); genre != "" {
			it.Genres = append(it.Genres, genre)
		}
	}
	switch it.Type {
	case "Movie", "Episode", "Video", "MusicVideo":
		it.Playable = true
	case "CollectionFolder", "UserView", "Folder", "Series", "Season", "BoxSet", "AggregateFolder", "Playlist", "ManualPlaylistsFolder":
		it.Folder = true
	default:
		it.Folder = raw.IsFolder
	}
	if it.Playable {
		it.Folder = false
	}
	var imageType string
	switch {
	case strings.TrimSpace(raw.ImageTags.Primary) != "":
		imageType = "Primary"
	case strings.TrimSpace(raw.ImageTags.Thumb) != "":
		imageType = "Thumb"
	case len(raw.BackdropImageTags) > 0:
		imageType = "Backdrop/0"
	}
	if it.ID != "" && imageType != "" {
		it.ImageURL = c.base + "/Items/" + url.PathEscape(it.ID) + "/Images/" + imageType + "?maxHeight=480&quality=80"
	}
	if it.ID != "" && strings.TrimSpace(raw.ImageTags.Thumb) != "" {
		it.ThumbURL = c.base + "/Items/" + url.PathEscape(it.ID) + "/Images/Thumb?maxWidth=640&quality=80"
	}
	backdropID, backdropTags := it.ID, raw.BackdropImageTags
	if len(backdropTags) == 0 && strings.TrimSpace(raw.ParentBackdropItemID) != "" && len(raw.ParentBackdropImageTags) > 0 {
		backdropID = strings.TrimSpace(raw.ParentBackdropItemID)
		backdropTags = raw.ParentBackdropImageTags
	}
	if backdropID != "" && len(backdropTags) > 0 {
		it.BackdropURL = c.base + "/Items/" + url.PathEscape(backdropID) + "/Images/Backdrop/0?maxWidth=1920&quality=90"
	}
	return it
}

func decodeItemList(raw json.RawMessage) ([]rawItem, int, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, 0, nil
	}
	if trimmed[0] == '[' {
		var list []rawItem
		if err := json.Unmarshal(trimmed, &list); err != nil {
			return nil, 0, err
		}
		return list, len(list), nil
	}
	var page struct {
		Items []rawItem `json:"items"`
		Total int       `json:"totalrecordcount"`
	}
	if err := json.Unmarshal(trimmed, &page); err != nil {
		return nil, 0, err
	}
	return page.Items, page.Total, nil
}

func (c *Client) do(ctx context.Context, s Session, method, path string, query url.Values, body any, out any) error {
	_, err := c.doFinal(ctx, s, method, path, query, body, out)
	return err
}

type httpStatusError struct{ code int }

func (e httpStatusError) Error() string { return fmt.Sprintf("服务器返回 HTTP %d", e.code) }

var errInvalidResponse = errors.New("无法解析服务器响应")

// doFinal is do plus the URL the request finally landed on after redirects.
func (c *Client) doFinal(ctx context.Context, s Session, method, path string, query url.Values, body any, out any) (string, error) {
	var rdr io.Reader
	if body != nil {
		buf, err := json.Marshal(body)
		if err != nil {
			return "", err
		}
		rdr = bytes.NewReader(buf)
	}
	endpoint := c.base + "/" + strings.TrimLeft(path, "/")
	if len(query) > 0 {
		endpoint += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, rdr)
	if err != nil {
		return "", err
	}
	if s.Product == ProductPlex {
		req.Header.Set("Accept", "application/json")
	} else {
		req.Header.Set("Accept", "application/json; profile=\"PascalCase\"")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json; profile=\"PascalCase\"")
	}
	for k, v := range AuthHeaders(s) {
		req.Header.Set(k, v)
	}
	// Some Emby servers 403 Go's default User-Agent.
	req.Header.Set("User-Agent", userAgent)
	resp, err := c.http.Do(req)
	if err != nil {
		if resp != nil {
			// Do returns a response with an already-closed body when CheckRedirect rejects it.
			// Unwrap the policy error to avoid exposing the redirect URL.
			if redirectErr := errors.Unwrap(err); redirectErr != nil {
				return "", redirectErr
			}
		}
		if errors.Is(err, context.Canceled) {
			return "", context.Canceled
		}
		return "", errors.New("无法连接服务器")
	}
	defer resp.Body.Close()
	final := endpoint
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	data, exceeded, err := httpx.ReadLimit(resp.Body, resp.ContentLength, bodyLimit)
	if err != nil {
		return "", fmt.Errorf("无法连接服务器")
	}
	if exceeded {
		return "", errors.New("服务器响应过大")
	}
	if s.BaseURL != "" && resp.StatusCode == http.StatusUnauthorized {
		return "", ErrUnauthorized
	}
	if resp.StatusCode == http.StatusForbidden {
		// 403 is not an expired login: some servers forbid specific
		// routes (e.g. /Users/{id}/Views) for restricted accounts.
		// Keep the server's own reason so a screenshot is decisive.
		reason := strings.Join(strings.Fields(string(data)), " ")
		if len(reason) > 120 {
			reason = reason[:120]
		}
		if reason != "" && !strings.HasPrefix(reason, "<") {
			return "", fmt.Errorf("服务器拒绝访问（HTTP 403）：%s（%s）", path, reason)
		}
		return "", fmt.Errorf("服务器拒绝访问（HTTP 403）：%s", path)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", httpStatusError{code: resp.StatusCode}
	}
	if out == nil || len(bytes.TrimSpace(data)) == 0 {
		return final, nil
	}
	if err := json.Unmarshal(bytes.TrimSpace(data), out); err != nil {
		return "", errInvalidResponse
	}
	return final, nil
}

func newDeviceID() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func cleanHeaderValue(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 32 || r == 127 {
			return -1
		}
		return r
	}, strings.TrimSpace(s))
}
