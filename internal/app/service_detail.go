// Detail-page wiring on the service layer: fetch one title's detail
// from one entry, resolve a stored history/favorite row back to its
// entry, and look up the resume row for a title. The detail and
// player pages (package main) call these; the aggregation layer
// keeps owning budgets, classification and logging.
package app

import (
	"context"
	stdhtml "html"
	"regexp"
	"strings"

	"golang.org/x/net/html"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/importer"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// Detail reads one video's detail page from one entry (the detail
// page's load and its source switch). Failures are *library.Failure
// values, classified and logged by the aggregation layer.
func (s *Service) Detail(ctx context.Context, configID int64, entry library.Entry, videoID string) (catalog.Detail, error) {
	detailFn := s.detailFn
	if detailFn == nil {
		detailFn = library.DetailSite
	}
	detail, err := detailFn(ctx, configID, s.platform, entry, videoID, s.JarAssets())
	if err == nil {
		detail.Content = detailSynopsis(detail.Content)
	}
	return detail, err
}

var brokenSynopsisSpace = regexp.MustCompile(`(?i)&?\b(?:pnbsp\b;?|nbsp;)`)

// Sources may send HTML or remnants of a non-breaking space as plain text.
func detailSynopsis(raw string) string {
	if strings.Contains(raw, "<") && strings.Contains(raw, ">") {
		tokens := html.NewTokenizer(strings.NewReader(raw))
		var text strings.Builder
		for kind := tokens.Next(); kind != html.ErrorToken; kind = tokens.Next() {
			switch kind {
			case html.TextToken:
				text.Write(tokens.Text())
			case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
				tag, _ := tokens.TagName()
				switch string(tag) {
				case "p", "br", "div", "li":
					text.WriteByte('\n')
				}
			}
		}
		raw = text.String()
	} else {
		raw = stdhtml.UnescapeString(raw)
	}
	raw = brokenSynopsisSpace.ReplaceAllString(raw, " ")
	lines := strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == '\r' })
	clean := lines[:0]
	for _, line := range lines {
		if words := strings.Fields(line); len(words) > 0 {
			clean = append(clean, strings.Join(words, " "))
		}
	}
	return strings.Join(clean, "\n")
}

// EntryByKey resolves a stored entry key (history/favorite rows
// carry it) back to the live entry of its config, so continue
// watching and the follow strip can reopen the exact site. It
// returns store.ErrNotFound when the config or the site is gone
// (deleted config, site removed or disabled by a refresh).
func (s *Service) EntryByKey(configID int64, entryKey string) (library.Entry, error) {
	if s.store == nil {
		return library.Entry{}, ErrNoStore
	}
	entries, err := importer.Entries(s.store, configID)
	if err != nil {
		return library.Entry{}, err
	}
	for _, entry := range entries {
		// Older CSP history used the raw initialization string as its suffix.
		if entry.Site.Kind == config.KindCSP && entry.Config.URL+"\x00"+entry.Site.Key+"\x00"+entry.Site.API+"\x00"+entry.Site.Ext == entryKey {
			return entry, nil
		}
		if entry.Key() == entryKey {
			return entry, nil
		}
	}
	return library.Entry{}, store.ErrNotFound
}

// ResumeTitleSources offers previously watched sources, then searches the active config.
func (s *Service) ResumeTitleSources(ctx context.Context, title string, emit func(TitleMatch)) {
	key := store.NameKey(title)
	if s.store == nil || key == "" {
		return
	}
	rows, _ := s.store.ListHistory(store.HistoryKindSite, 0)
	for _, row := range rows {
		if ctx.Err() != nil {
			return
		}
		if store.NameKey(row.Name) != key || row.EntryKey == "" || row.VideoID == "" {
			continue
		}
		if entry, err := s.EntryByKey(row.ConfigID, row.EntryKey); err == nil {
			emit(TitleMatch{ConfigID: row.ConfigID, Entry: entry, Video: catalog.Video{ID: catalog.ID(row.VideoID), Name: row.Name}})
		}
	}
	_ = s.LookupTitleSources(ctx, title, emit)
}

// HistoryFor returns the newest site-kind history row for one
// video on one site — the detail page's resume point and the
// player's continue position. found is false when the title was
// never played from that site.
func (s *Service) HistoryFor(configID int64, siteKey, videoID string) (store.History, bool, error) {
	if s.store == nil {
		return store.History{}, false, nil
	}
	rows, err := s.store.ListHistory(store.HistoryKindSite, 0)
	if err != nil {
		return store.History{}, false, err
	}
	for _, h := range rows { // newest first
		if h.ConfigID == configID && h.SiteKey == siteKey && h.VideoID == videoID {
			return h, true, nil
		}
	}
	return store.History{}, false, nil
}
