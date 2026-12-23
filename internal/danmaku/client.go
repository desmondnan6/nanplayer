package danmaku

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/httpx"
)

const maxResponseBytes = 16 << 20

// DefaultAPIAddress is the built-in Dandanplay-compatible danmaku
// service used when the user has not configured one: a public,
// anonymously accessible instance of the open-source
// huangxd-/danmu_api aggregator (multi-platform). It is a danmaku
// service only, never a media source; see docs/danmaku.md for the
// source record. Public instances can disappear without notice, so
// the address is user-editable in settings (a self-hosted danmu_api
// can replace it) and the built-in direct provider stays as a
// silent fallback alongside it.
const DefaultAPIAddress = "https://danmaku-api.152468.xyz"

// apiEpisodePrefix namespaces episode/anime IDs from the compatible
// API when its results are merged with the direct provider's, whose
// IDs already carry a platform prefix (qq:, qiyi:, ...). Comments
// routes on it; it never reaches the wire.
const apiEpisodePrefix = "api:"

// maxBangumiLookups bounds the per-anime episode-list fetches after a
// search/anime hit, so a broad keyword cannot fan out unboundedly.
const maxBangumiLookups = 12

// Episode is a selectable search result from the built-in direct provider or a
// Dandanplay-compatible service.
type Episode struct {
	ID      string
	AnimeID string
	Anime   string
	Name    string
}

// Client fetches danmaku from a Dandanplay-compatible service
// (danmu_api style: search/anime, bangumi, comment) and/or the
// built-in direct provider. With no configured address both run:
// the aggregated API is primary, direct results merge in, and one
// side failing never blocks the other. A user-configured address is
// used on its own, exactly as configured.
type Client struct {
	base   *url.URL
	direct *directProvider
	HTTP   *http.Client
}

var sharedTransport = sync.OnceValue(func() http.RoundTripper {
	transport := httpx.NewTransport()
	transport.ResponseHeaderTimeout = 20 * time.Second
	return httpx.WrapRoundTripper(transport, httpx.TracingOptions{})
})

func newHTTPClient() *http.Client {
	return &http.Client{Transport: sharedTransport(), Timeout: 30 * time.Second}
}

// NewClient accepts a Dandanplay-compatible service root or its /api/v2 address,
// including a path prefix (a danmu_api token prefix works the same way).
// An empty address, or the default public instance, selects that
// instance plus the built-in direct provider as a merged fallback.
func NewClient(address string) (*Client, error) {
	httpClient := newHTTPClient()
	address = strings.TrimSpace(address)
	if address == "" || strings.TrimRight(address, "/") == DefaultAPIAddress {
		base, err := parseBase(DefaultAPIAddress)
		if err != nil {
			return nil, err
		}
		return &Client{base: base, direct: newDirectProvider(httpClient), HTTP: httpClient}, nil
	}
	base, err := parseBase(address)
	if err != nil {
		return nil, err
	}
	return &Client{base: base, HTTP: httpClient}, nil
}

func parseBase(address string) (*url.URL, error) {
	u, err := url.Parse(address)
	if err != nil || u == nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("请输入 http 或 https 弹幕服务地址")
	}
	u.Path = strings.TrimRight(u.Path, "/")
	if !strings.HasSuffix(u.Path, "/api/v2") {
		u = u.JoinPath("api", "v2")
	}
	return u, nil
}

// ValidateAddress reports whether address is an acceptable
// Dandanplay-compatible service address. Empty means the default
// public instance and is valid.
func ValidateAddress(address string) bool {
	address = strings.TrimSpace(address)
	if address == "" {
		return true
	}
	_, err := parseBase(address)
	return err == nil
}

// Search finds episodes by title and an optional episode number. IDs may be
// numbers or strings across services.
func (c *Client) Search(ctx context.Context, title, episode string) ([]Episode, error) {
	if c.base == nil {
		return c.direct.Search(ctx, title, episode)
	}
	if c.direct == nil {
		return c.searchAPI(ctx, title, episode)
	}
	// Default mode: aggregated API + direct provider concurrently.
	// Either side failing or finding nothing is silent as long as
	// the other side answers; playback is never blocked on danmaku.
	type result struct {
		episodes []Episode
		err      error
	}
	apiCh := make(chan result, 1)
	directCh := make(chan result, 1)
	go func() {
		episodes, err := c.searchAPI(ctx, title, episode)
		apiCh <- result{episodes, err}
	}()
	go func() {
		episodes, err := c.direct.Search(ctx, title, episode)
		directCh <- result{episodes, err}
	}()
	api, direct := <-apiCh, <-directCh
	if api.err != nil && direct.err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, api.err
	}
	merged := make([]Episode, 0, len(api.episodes)+len(direct.episodes))
	seen := make(map[string]bool, len(api.episodes)+len(direct.episodes))
	for _, ep := range api.episodes {
		ep.ID = apiEpisodePrefix + ep.ID
		if ep.AnimeID != "" {
			ep.AnimeID = apiEpisodePrefix + ep.AnimeID
		}
		if !seen[ep.ID] {
			seen[ep.ID] = true
			merged = append(merged, ep)
		}
	}
	for _, ep := range direct.episodes {
		if !seen[ep.ID] {
			seen[ep.ID] = true
			merged = append(merged, ep)
		}
	}
	return merged, nil
}

// searchAPI is the danmu_api / Dandanplay flow: search/anime by
// keyword, then each matched anime's episode list (embedded in the
// search response on some services, otherwise bangumi/{animeId}).
// Services without search/anime fall back to search/episodes, which
// returns the same shape in one call.
func (c *Client) searchAPI(ctx context.Context, title, episode string) ([]Episode, error) {
	episodes, err := c.searchAnime(ctx, title)
	if err == nil {
		return episodes, nil
	}
	if ctx.Err() != nil {
		return nil, err
	}
	fallback, fallbackErr := c.searchEpisodes(ctx, title, episode)
	if fallbackErr != nil {
		return nil, err
	}
	return fallback, nil
}

type apiEpisode struct {
	ID     json.RawMessage `json:"episodeId"`
	Title  string          `json:"episodeTitle"`
	Name   string          `json:"name"`
	Number json.RawMessage `json:"episodeNumber"`
}

func (e apiEpisode) name() string {
	name := strings.TrimSpace(e.Title)
	if name == "" {
		name = strings.TrimSpace(e.Name)
	}
	number := 0
	if raw := strings.Trim(string(e.Number), `"`); raw != "" {
		number, _ = strconv.Atoi(raw)
	}
	if number > 0 && !strings.Contains(name, strconv.Itoa(number)) {
		if name == "" {
			return fmt.Sprintf("第%d集", number)
		}
		return fmt.Sprintf("第%d集 %s", number, name)
	}
	return name
}

type apiAnime struct {
	ID       json.RawMessage `json:"animeId"`
	Title    string          `json:"animeTitle"`
	Episodes []apiEpisode    `json:"episodes"`
}

func (a apiAnime) episodes() []Episode {
	animeID := stringID(a.ID)
	var episodes []Episode
	for _, ep := range a.Episodes {
		id := stringID(ep.ID)
		if !validID(id) {
			continue
		}
		episodes = append(episodes, Episode{ID: id, AnimeID: animeID, Anime: a.Title, Name: ep.name()})
		if len(episodes) == 3000 {
			break
		}
	}
	return episodes
}

func (c *Client) searchAnime(ctx context.Context, title string) ([]Episode, error) {
	u := c.base.JoinPath("search", "anime")
	query := u.Query()
	query.Set("keyword", strings.TrimSpace(title))
	query.Del("anime")
	query.Del("episode")
	u.RawQuery = query.Encode()
	data, err := c.get(ctx, u)
	if err != nil {
		return nil, err
	}
	var response struct {
		ErrorCode int         `json:"errorCode"`
		Animes    *[]apiAnime `json:"animes"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, fmt.Errorf("弹幕搜索响应不是有效 JSON")
	}
	if response.ErrorCode != 0 || response.Animes == nil {
		return nil, fmt.Errorf("弹幕服务没有返回有效的搜索结果")
	}
	animes := *response.Animes
	var episodes []Episode
	var needDetail []apiAnime
	for _, anime := range animes {
		if len(anime.Episodes) > 0 {
			episodes = append(episodes, anime.episodes()...)
		} else if validID(stringID(anime.ID)) && len(needDetail) < maxBangumiLookups {
			needDetail = append(needDetail, anime)
		}
	}
	if len(needDetail) > 0 {
		// Fetch episode lists concurrently, preserving search order.
		details := make([][]Episode, len(needDetail))
		sem := make(chan struct{}, 6)
		var wg sync.WaitGroup
		for i, anime := range needDetail {
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				details[i], _ = c.bangumiEpisodes(ctx, anime)
			}()
		}
		wg.Wait()
		for _, detail := range details {
			episodes = append(episodes, detail...)
			if len(episodes) >= 3000 {
				episodes = episodes[:3000]
				break
			}
		}
		if len(episodes) == 0 && ctx.Err() == nil {
			// Matched titles but no episode list anywhere: let the
			// caller try search/episodes before giving up.
			return nil, fmt.Errorf("弹幕服务没有返回分集列表")
		}
	}
	return episodes, nil
}

// bangumiEpisodes loads one anime's episode list from
// bangumi/{animeId}. Both the wrapped ({"bangumi": {...}}) and flat
// shapes seen across compatible services are accepted. A failure is
// silent: that candidate simply contributes no episodes.
func (c *Client) bangumiEpisodes(ctx context.Context, anime apiAnime) ([]Episode, error) {
	u := c.base.JoinPath("bangumi", stringID(anime.ID))
	query := u.Query()
	query.Del("keyword")
	query.Del("anime")
	query.Del("episode")
	u.RawQuery = query.Encode()
	data, err := c.get(ctx, u)
	if err != nil {
		return nil, err
	}
	var response struct {
		ErrorCode int          `json:"errorCode"`
		Bangumi   *apiAnime    `json:"bangumi"`
		Episodes  []apiEpisode `json:"episodes"`
	}
	if err := json.Unmarshal(data, &response); err != nil || response.ErrorCode != 0 {
		return nil, fmt.Errorf("弹幕分集响应无效")
	}
	detail := anime
	if response.Bangumi != nil {
		detail = *response.Bangumi
		if detail.Title == "" {
			detail.Title = anime.Title
		}
		if stringID(detail.ID) == "" {
			detail.ID = anime.ID
		}
	}
	if len(detail.Episodes) == 0 {
		detail.Episodes = response.Episodes
	}
	return detail.episodes(), nil
}

func (c *Client) searchEpisodes(ctx context.Context, title, episode string) ([]Episode, error) {
	u := c.base.JoinPath("search", "episodes")
	query := u.Query()
	query.Set("anime", strings.TrimSpace(title))
	query.Del("keyword")
	query.Del("episode")
	if episode = strings.TrimSpace(episode); episode != "" {
		query.Set("episode", episode)
	}
	u.RawQuery = query.Encode()
	data, err := c.get(ctx, u)
	if err != nil {
		return nil, err
	}
	var response struct {
		ErrorCode int         `json:"errorCode"`
		Animes    *[]apiAnime `json:"animes"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return nil, fmt.Errorf("弹幕搜索响应不是有效 JSON")
	}
	if response.ErrorCode != 0 || response.Animes == nil {
		return nil, fmt.Errorf("弹幕服务没有返回有效的搜索结果")
	}
	var episodes []Episode
	for _, anime := range *response.Animes {
		episodes = append(episodes, anime.episodes()...)
		if len(episodes) >= 3000 {
			return episodes[:3000], nil
		}
	}
	return episodes, nil
}

// JarSource keeps the restricted origin across the string-only player API.
func JarSource(raw string) string {
	if !httpx.PublicHTTPS(raw) {
		return ""
	}
	return "jar+" + raw
}

// Load downloads the comment URL returned in a site's player result.
// Media cookies and authorization headers are not sent to the comment host.
func Load(ctx context.Context, address string) ([]Comment, error) {
	address, restricted := strings.CutPrefix(address, "jar+")
	u, err := url.Parse(strings.TrimSpace(address))
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, fmt.Errorf("片源返回的弹幕地址无效")
	}
	client := &Client{HTTP: newHTTPClient()}
	if restricted {
		client.HTTP = httpx.NewPublicClient(30 * time.Second)
		defer client.HTTP.CloseIdleConnections()
	}
	data, err := client.get(ctx, u)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

// Comments downloads all timed comments for an episode:
// comment/{episodeId} on the compatible API (Dandanplay JSON
// comments, p=time,mode,color,user / m=text), or the direct
// provider for its platform-prefixed IDs.
func (c *Client) Comments(ctx context.Context, id string) ([]Comment, error) {
	if raw, ok := strings.CutPrefix(id, apiEpisodePrefix); ok && c.base != nil {
		id = raw
	} else if c.direct != nil && isDirectID(id) {
		return c.direct.Comments(ctx, id)
	} else if c.base == nil {
		return c.direct.Comments(ctx, id)
	}
	if !validID(id) {
		return nil, fmt.Errorf("弹幕分集 ID 无效")
	}
	u := c.base.JoinPath("comment", id)
	query := u.Query()
	query.Set("format", "json")
	query.Del("keyword")
	query.Del("anime")
	query.Del("episode")
	u.RawQuery = query.Encode()
	data, err := c.get(ctx, u)
	if err != nil {
		return nil, err
	}
	return Parse(data)
}

func isDirectID(id string) bool {
	for _, prefix := range []string{"qq:", "qiyi:", "youku:", "imgo:", "bili:"} {
		if strings.HasPrefix(id, prefix) {
			return true
		}
	}
	return false
}

func (c *Client) get(ctx context.Context, u *url.URL) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("弹幕请求地址无效")
	}
	req.Header.Set("User-Agent", "xiaomu")
	req.Header.Set("Accept", "application/json, application/xml;q=0.9, text/xml;q=0.8")
	response, err := c.HTTP.Do(req)
	if err != nil {
		// A URL can contain a private service token. Keep it out of UI errors.
		var urlError *url.Error
		if errors.As(err, &urlError) {
			err = urlError.Err
		}
		return nil, fmt.Errorf("弹幕请求失败：%w", err)
	}
	defer httpx.DrainAndClose(response.Body)
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("弹幕服务返回 HTTP %d", response.StatusCode)
	}
	data, exceeded, err := httpx.ReadLimit(response.Body, response.ContentLength, maxResponseBytes)
	if err != nil {
		return nil, fmt.Errorf("读取弹幕响应失败：%w", err)
	}
	if exceeded {
		return nil, fmt.Errorf("弹幕响应超过 16 MB")
	}
	return data, nil
}

func stringID(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var number json.Number
	if json.Unmarshal(raw, &number) == nil {
		return string(number)
	}
	return ""
}

func validID(id string) bool {
	return id != "" && id != "null" && id != "." && id != ".." && len(id) <= 200 && !strings.ContainsAny(id, "/\\%?#\x00\r\n")
}
