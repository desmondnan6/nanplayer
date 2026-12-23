package pan

import (
	"context"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/httpx"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/resolve"
	"github.com/arixbit/xiaomu-mobile/internal/urljoin"
	"golang.org/x/net/html/charset"
)

// WebSiteURL returns the first configured pan site root.
func WebSiteURL(ext string) string {
	if roots := config.PanWebURLs(ext); len(roots) > 0 {
		return roots[0]
	}
	return ""
}

// WebSiteSession natively scrapes standard MacCMS / Wogg-template pan resource sites
// whose detail pages publish cloud-drive share links, then delegates playback to pan.
type WebSiteSession struct {
	baseURL string
	roots   []string
	client  *http.Client
	home    catalog.Page
	cats    []catalog.Category
}

var (
	vodShowHref   = regexp.MustCompile(`(?i)/(?:vodshow|vodtype|show)/([A-Za-z0-9_-]+)`)
	vodDetailHref = regexp.MustCompile(`(?i)/(?:voddetail|detail|vod/detail/id)/([A-Za-z0-9_-]+)`)
)

// OpenWebSiteContent creates a lightweight session for search or detail without
// fetching the homepage first.
func OpenWebSiteContent(site config.Site) (*WebSiteSession, error) {
	roots := config.PanWebURLs(site.Ext)
	if len(roots) == 0 {
		return nil, fmt.Errorf("此网盘站点未提供明文网址，需要专用 Android 爬虫")
	}
	jar, _ := cookiejar.New(nil)
	return &WebSiteSession{
		baseURL: roots[0],
		roots:   roots,
		client:  httpx.NewClientWithJar(15*time.Second, jar),
	}, nil
}

// Try mirrors in order, reserving time for the next one if a host stalls.
// Each attempt has its own base URL so concurrent search requests keep
// the correct Referer even as the next mirror starts.
func (s *WebSiteSession) tryMirrors(ctx context.Context, load func(context.Context, *WebSiteSession) (bool, error)) error {
	var lastErr error
	var empty bool
	for i, root := range s.roots {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		mirror := *s
		mirror.baseURL = root
		var found bool
		var err error
		if deadline, ok := ctx.Deadline(); ok && i+1 < len(s.roots) {
			attempt, cancel := context.WithTimeout(ctx, time.Until(deadline)/2)
			found, err = load(attempt, &mirror)
			cancel()
		} else {
			found, err = load(ctx, &mirror)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if found {
			return nil
		}
		empty = empty || err == nil
		lastErr = err
	}
	if empty {
		return nil
	}
	return lastErr
}

// OpenWebSite opens a plaintext Wogg-style pan site without Android jars.
func OpenWebSite(ctx context.Context, site config.Site) (*WebSiteSession, []catalog.Category, error) {
	s, err := OpenWebSiteContent(site)
	if err != nil {
		return nil, nil, err
	}
	err = s.tryMirrors(ctx, func(ctx context.Context, m *WebSiteSession) (bool, error) {
		doc, finalURL, err := m.fetchDoc(ctx, m.baseURL+"/")
		if err != nil {
			return false, err
		}
		cats, home := parseWebCategories(doc), parseWebCards(doc, finalURL)
		if len(home.Videos) == 0 && len(cats) == 0 {
			return false, fmt.Errorf("网盘站点首页未解析到有效影片")
		}
		s.baseURL, s.cats, s.home = m.baseURL, cats, home
		return true, nil
	})
	if err != nil {
		return nil, nil, err
	}
	if len(s.cats) == 0 {
		s.cats = []catalog.Category{
			{ID: "1", Name: "电影"},
			{ID: "2", Name: "剧集"},
			{ID: "3", Name: "动漫"},
			{ID: "4", Name: "综艺"},
		}
	}
	return s, s.cats, nil
}

func (s *WebSiteSession) fetchDoc(ctx context.Context, target string) (*goquery.Document, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("User-Agent", resolve.UserAgent)
	req.Header.Set("Referer", s.baseURL+"/")
	resp, err := s.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer httpx.DrainAndClose(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, "", fmt.Errorf("网盘站点返回 HTTP %d", resp.StatusCode)
	}
	reader, err := charset.NewReader(io.LimitReader(resp.Body, 4<<20), resp.Header.Get("Content-Type"))
	if err != nil {
		reader = io.LimitReader(resp.Body, 4<<20)
	}
	doc, err := goquery.NewDocumentFromReader(reader)
	if err != nil {
		return nil, "", err
	}
	final := target
	if resp.Request != nil && resp.Request.URL != nil {
		final = resp.Request.URL.String()
	}
	return doc, final, nil
}

func parseWebCategories(doc *goquery.Document) []catalog.Category {
	var cats []catalog.Category
	seen := map[string]bool{}
	doc.Find("nav a[href], .nav a[href], .navbar a[href], header a[href]").Each(func(_ int, a *goquery.Selection) {
		href, _ := a.Attr("href")
		name := strings.TrimSpace(a.Text())
		if name == "" || len([]rune(name)) > 12 || name == "首页" {
			return
		}
		m := vodShowHref.FindStringSubmatch(href)
		if len(m) < 2 {
			return
		}
		id := strings.Split(m[1], "-")[0]
		if id == "" || seen[id] {
			return
		}
		seen[id] = true
		cats = append(cats, catalog.Category{ID: catalog.ID(id), Name: name})
	})
	return cats
}

func parseWebCards(doc *goquery.Document, base string) catalog.Page {
	var videos []catalog.Video
	seen := map[string]bool{}
	add := func(href, name, pic, remarks string) {
		href = strings.TrimSpace(href)
		name = strings.TrimSpace(name)
		if href == "" || name == "" {
			return
		}
		full := urljoin.Join(base, href)
		if seen[full] {
			return
		}
		seen[full] = true
		if pic != "" {
			pic = urljoin.Join(base, pic)
		}
		videos = append(videos, catalog.Video{
			ID:      catalog.ID(full),
			Name:    name,
			Pic:     pic,
			Remarks: strings.TrimSpace(remarks),
		})
	}

	// Standard Wogg / MacCMS module-item cards.
	// Check detail URL selectors in strict priority order so an earlier play-button
	// anchor (e.g. <a href="/vod/play/..." title="立刻播放...">) never shadows the detail link.
	doc.Find(".module-item, .module-card-item, .module-search-item, .vodlist_item, .stui-vodlist__box").Each(func(_ int, item *goquery.Selection) {
		var link *goquery.Selection
		for _, sel := range []string{"a[href*='voddetail']", "a[href*='detail']", "h3 a[href]", "a[title]", "a[href]"} {
			if link = item.Find(sel).First(); link.Length() > 0 {
				break
			}
		}
		href, _ := link.Attr("href")
		name := firstNonEmpty(
			item.Find(".module-item-title, .module-card-item-title, .video-name, .title, h3").First().Text(),
			attr(link, "title"),
			link.Text(),
		)
		pic := firstImgSrc(item.Find("img").First())
		remarks := strings.TrimSpace(item.Find(".module-item-note, .module-item-text, .pic-text, .video-serial").First().Text())
		add(href, name, pic, remarks)
	})

	// Fallback: anchor tags matching detail URL patterns.
	if len(videos) == 0 {
		doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
			href, _ := a.Attr("href")
			if !vodDetailHref.MatchString(href) {
				return
			}
			add(href, firstNonEmpty(attr(a, "title"), a.Text()), firstImgSrc(a.Find("img").First()), "")
		})
	}
	return catalog.Page{Videos: videos, HasNext: len(videos) >= 12}
}

func firstImgSrc(img *goquery.Selection) string {
	return firstNonEmpty(attr(img, "data-original"), attr(img, "data-src"), attr(img, "src"))
}

func attr(sel *goquery.Selection, name string) string {
	v, _ := sel.Attr(name)
	return strings.TrimSpace(v)
}

func (s *WebSiteSession) Home(ctx context.Context) (catalog.Page, error) {
	if len(s.home.Videos) > 0 {
		return s.home, ctx.Err()
	}
	doc, finalURL, err := s.fetchDoc(ctx, s.baseURL+"/")
	if err != nil {
		return catalog.Page{}, err
	}
	return parseWebCards(doc, finalURL), nil
}

func (s *WebSiteSession) Category(ctx context.Context, id string, page int) (catalog.Page, error) {
	if page < 1 {
		page = 1
	}
	candidates := []string{
		fmt.Sprintf("%s/index.php/vod/show/id/%s/page/%d.html", s.baseURL, url.PathEscape(id), page),
		fmt.Sprintf("%s/vodshow/%s--------%d---.html", s.baseURL, url.PathEscape(id), page),
	}
	var lastErr error
	for _, target := range candidates {
		doc, finalURL, err := s.fetchDoc(ctx, target)
		if err != nil {
			lastErr = err
			continue
		}
		p := parseWebCards(doc, finalURL)
		if len(p.Videos) > 0 {
			return p, nil
		}
	}
	if lastErr != nil {
		return catalog.Page{}, lastErr
	}
	return catalog.Page{}, nil
}

func (s *WebSiteSession) Search(ctx context.Context, query string, page int) (catalog.Page, error) {
	if page < 1 {
		page = 1
	}
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return catalog.Page{}, nil
	}
	var result catalog.Page
	err := s.tryMirrors(ctx, func(ctx context.Context, m *WebSiteSession) (bool, error) {
		var err error
		result, err = m.search(ctx, trimmed, page)
		return len(result.Videos) > 0, err
	})
	return result, err
}

func (s *WebSiteSession) search(ctx context.Context, trimmed string, page int) (catalog.Page, error) {
	q := url.PathEscape(trimmed)
	primary := []string{
		fmt.Sprintf("%s/index.php/vod/search/page/%d/wd/%s.html", s.baseURL, page, q),
		fmt.Sprintf("%s/vodsearch/%s----------%d---.html", s.baseURL, q, page),
	}
	type searchRes struct {
		page catalog.Page
		err  error
	}
	searchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	ch := make(chan searchRes, len(primary))
	for _, target := range primary {
		go func(u string) {
			var result searchRes
			defer func() { ch <- result }()
			defer logging.Recover("searchPanSite", &result.err)
			doc, finalURL, err := s.fetchDoc(searchCtx, u)
			if err != nil {
				result.err = err
				return
			}
			result.page = parseWebCards(doc, finalURL)
		}(target)
	}
	var lastErr error
	for range primary {
		r := <-ch
		if r.err != nil {
			lastErr = r.err
			continue
		}
		if len(r.page.Videos) > 0 {
			cancel()
			return r.page, nil
		}
	}
	fallback := fmt.Sprintf("%s/index.php/vod/search.html?wd=%s&page=%d", s.baseURL, url.QueryEscape(trimmed), page)
	doc, finalURL, err := s.fetchDoc(ctx, fallback)
	if err == nil {
		if p := parseWebCards(doc, finalURL); len(p.Videos) > 0 {
			return p, nil
		}
		return catalog.Page{}, nil
	}
	if lastErr != nil {
		return catalog.Page{}, lastErr
	}
	return catalog.Page{}, err
}

func (s WebSiteSession) Detail(ctx context.Context, id string) (catalog.Detail, error) {
	// Search and detail use separate sessions. The absolute ID retains
	// the mirror that served the search result.
	for _, root := range s.roots {
		if strings.HasPrefix(id, root+"/") {
			s.baseURL = root
			break
		}
	}
	target := urljoin.Join(s.baseURL+"/", id)
	doc, finalURL, err := s.fetchDoc(ctx, target)
	if err != nil {
		return catalog.Detail{}, err
	}
	htmlStr, _ := doc.Html()
	// Also scan anchor hrefs explicitly in case links are split or encoded in attributes.
	var linkTexts strings.Builder
	// goquery re-escapes quotes in onclick="copy('...')". Without decoding
	// them the trailing &#39; becomes part of a second, invalid share ID.
	linkTexts.WriteString(html.UnescapeString(htmlStr))
	doc.Find("a[href]").Each(func(_ int, a *goquery.Selection) {
		if h, ok := a.Attr("href"); ok {
			linkTexts.WriteByte('\n')
			linkTexts.WriteString(h)
			if t := strings.TrimSpace(a.Text()); t != "" {
				linkTexts.WriteByte(' ')
				linkTexts.WriteString(t)
			}
		}
	})
	refs := ExtractShareURLs(linkTexts.String())
	if len(refs) == 0 {
		return catalog.Detail{}, fmt.Errorf("详情页未找到网盘分享链接")
	}
	sources, err := ExpandShares(ctx, refs)
	if err != nil {
		return catalog.Detail{}, err
	}
	name := strings.TrimSpace(doc.Find("h1, .page-title, .video-info-header h1").First().Text())
	pic := firstImgSrc(doc.Find(".module-item-pic img, .video-cover img").First())
	if pic != "" {
		pic = urljoin.Join(finalURL, pic)
	}
	desc := strings.TrimSpace(doc.Find(".video-info-content, .module-info-introduction-content").First().Text())
	return catalog.Detail{
		Name:    name,
		Pic:     pic,
		Content: desc,
		Sources: sources,
	}, nil
}

func (s *WebSiteSession) Play(ctx context.Context, _ string, ep catalog.Episode) (catalog.Playback, error) {
	return ResolveEpisode(ctx, ep.ID)
}

func (s *WebSiteSession) Close() {}
