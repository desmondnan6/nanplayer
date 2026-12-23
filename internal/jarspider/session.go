package jarspider

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/httpx"
	"github.com/arixbit/xiaomu-mobile/internal/proxy"
)

// Tests replace only the native bridge, after the regular trust check.
var newBridge = NewBridge

// OpenContent initializes a trusted spider without requesting a home feed.
func OpenContent(ctx context.Context, site config.Site, assets string) (*Session, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if site.Kind != config.KindCSP {
		return nil, fmt.Errorf("jarspider: unsupported site kind %s", site.Kind)
	}
	ref := strings.TrimSpace(site.Jar)
	if ref == "" {
		return nil, fmt.Errorf("jarspider: 站点没有配置 spider jar")
	}
	path, err := fetchJar(ctx, ref, assets)
	if err != nil {
		return nil, err
	}
	return start(ctx, site, path, newBridge)
}

// Open additionally reads categories for browsing.
func Open(ctx context.Context, site config.Site, assets string) (*Session, []catalog.Category, error) {
	s, err := OpenContent(ctx, site, assets)
	if err != nil {
		return nil, nil, err
	}
	return s.loadHome(ctx)
}

func (s *Session) loadHome(ctx context.Context) (*Session, []catalog.Category, error) {
	raw, err := s.call(ctx, "home", map[string]any{"filter": true})
	if err != nil {
		s.Close()
		return nil, nil, err
	}
	var doc struct {
		Class []catalog.Category `json:"class"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		s.Close()
		return nil, nil, fmt.Errorf("jarspider: 读取分类失败：%w", err)
	}
	if page, err := decodePage(raw, 1); err == nil {
		s.home = page
	}
	return s, doc.Class, nil
}

// apiClass turns a TVBox api value ("csp_XPath") into the spider class
// simple name ("XPath"). A value without the prefix is used as-is.
func apiClass(api string) string {
	// Keep the same class boundary as config.isCSP.
	api = strings.TrimSpace(api)
	if i := strings.IndexAny(api, "?#"); i >= 0 {
		api = api[:i]
	}
	name, _, _ := strings.Cut(path.Base(api), ";")
	return strings.TrimPrefix(name, "csp_")
}

// Keep the origin through history and poster cache keys. Only the poster
// downloader unwraps this marker, immediately before the restricted request.
func posterURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if strings.ContainsAny(raw, "|#") || !httpx.PublicHTTPS(raw) {
		return ""
	}
	return "jar+" + raw
}

func decodePage(raw string, page int) (catalog.Page, error) {
	out, err := catalog.DecodePage([]byte(raw), page)
	for i := range out.Videos {
		out.Videos[i].Pic = posterURL(out.Videos[i].Pic)
	}
	return out, err
}

// Home uses homeVideoContent only if homeContent omitted recommendations.
func (s *Session) Home(ctx context.Context) (catalog.Page, error) {
	if len(s.home.Videos) > 0 {
		return s.home, ctx.Err()
	}
	raw, err := s.call(ctx, "homeVideo", map[string]any{})
	if err != nil {
		return catalog.Page{}, err
	}
	return decodePage(raw, 1)
}

// Category reads one page of a category.
func (s *Session) Category(ctx context.Context, id string, page int) (catalog.Page, error) {
	raw, err := s.call(ctx, "category", map[string]any{
		"tid": id, "pg": strconv.Itoa(page), "filter": false, "extend": map[string]string{},
	})
	if err != nil {
		return catalog.Page{}, err
	}
	return decodePage(raw, page)
}

// Search searches this site for a title.
func (s *Session) Search(ctx context.Context, query string, page int) (catalog.Page, error) {
	search := func(quick bool) (catalog.Page, error) {
		raw, err := s.call(ctx, "search", map[string]any{"key": query, "quick": quick, "pg": strconv.Itoa(page)})
		if err != nil {
			return catalog.Page{}, err
		}
		return decodePage(raw, page)
	}
	out, err := search(false)
	// Some spiders implement quick search only. Do not replay the first
	// page on later pages or hide an error behind an empty fallback.
	if page == 1 && len(out.Videos) == 0 && ctx.Err() == nil && s.life.Err() == nil {
		quick, quickErr := search(true)
		if ctx.Err() != nil {
			return catalog.Page{}, ctx.Err()
		}
		if quickErr == nil && len(quick.Videos) > 0 {
			return quick, nil
		}
	}
	return out, err
}

// Detail reads every playback source and episode for the chosen video.
func (s *Session) Detail(ctx context.Context, id string) (catalog.Detail, error) {
	raw, err := s.call(ctx, "detail", map[string]any{"ids": []string{id}})
	if err != nil {
		return catalog.Detail{}, err
	}
	detail, found, err := catalog.DecodeDetail([]byte(raw))
	if err != nil {
		return catalog.Detail{}, fmt.Errorf("jarspider: 读取详情失败：%w", err)
	}
	if !found {
		return catalog.Detail{}, fmt.Errorf("站点没有返回影片详情")
	}
	if len(detail.Sources) == 0 {
		return catalog.Detail{}, fmt.Errorf("此影片没有可播放分集，请换一部影片或站点")
	}
	detail.Pic = posterURL(detail.Pic)
	return detail, nil
}

// Play reads an episode result; the application resolves pages before playback.
func (s *Session) Play(ctx context.Context, source string, episode catalog.Episode) (catalog.Playback, error) {
	raw, err := s.call(ctx, "player", map[string]any{
		"flag": source, "id": episode.ID, "vipFlags": s.flags,
	})
	if err != nil {
		return catalog.Playback{}, err
	}
	play, err := catalog.ReadJarPlayback(raw)
	if err != nil {
		return catalog.Playback{}, err
	}
	if strings.HasPrefix(play.URL, proxy.SpiderPrefix) {
		play.Spider = s
	}
	for _, stream := range play.Streams {
		if strings.HasPrefix(stream.URL, proxy.SpiderPrefix) {
			play.Spider = s
			break
		}
	}
	return play, nil
}

// Proxy dispatches a single request on the same instance as playerContent.
func (s *Session) Proxy(ctx context.Context, params, headers map[string]string) (proxy.SpiderResponse, error) {
	raw, err := s.call(ctx, "proxy", map[string]any{"params": params, "headers": headers})
	if err != nil {
		return proxy.SpiderResponse{}, err
	}
	var resp proxy.SpiderResponse
	if len(raw) > 12<<20 || json.Unmarshal([]byte(raw), &resp) != nil || resp.Body == nil || len(resp.Body) > 8<<20 || resp.Status < 200 || resp.Status > 599 {
		return proxy.SpiderResponse{}, fmt.Errorf("%w：代理响应无效或超过 8 MiB", ErrInvalidResponse)
	}
	return resp, nil
}
