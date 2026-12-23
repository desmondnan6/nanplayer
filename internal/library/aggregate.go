package library

import (
	"context"
	"log/slog"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/source"
)

// SiteResult is one site's aggregated outcome: a page on success, a
// normalized Failure otherwise. Completed counts site results emitted
// so far (including capability-gated ones), Total is the number of
// participating sites.
type SiteResult struct {
	Entry     Entry
	Page      catalog.Page
	Next      *Target
	Failure   *Failure
	Duration  time.Duration
	Completed int
	Total     int
}

// ScanEntries fans a home feed (empty Query) or a search out over one
// config's entries, reusing Scan's budget slots, ordering and cache.
// It is the mobile aggregation layer of docs/source-interface.md §7:
// capability-gated sites (jar on iOS, python, unknown) are emitted as
// failures with their reason instead of being silently skipped, and
// every request failure is normalized and logged once (§4,
// docs/logging.md §6). Entries must belong to one config (the current
// config, schema-v1 §2.1); sites that cannot search do not participate
// in a search fan-out, matching Scan's own skip.
func ScanEntries(ctx context.Context, configID int64, platform string, entries []Entry, options Options, emit func(SiteResult)) error {
	seen := map[string]bool{}
	var runnable []Entry
	var gated []SiteResult
	for _, entry := range entries {
		key := entry.Key()
		if seen[key] {
			continue
		}
		seen[key] = true
		if options.Query != "" && !entry.Site.SearchEnabled() {
			continue
		}
		if options.Query != "" && options.Skip[key] {
			continue
		}
		if failure := KindFailure(platform, entry.Site.Kind); failure != nil {
			gated = append(gated, SiteResult{Entry: entry, Failure: failure})
			continue
		}
		runnable = append(runnable, entry)
	}
	total := len(gated) + len(runnable)
	completed := 0
	for _, result := range gated {
		completed++
		result.Completed, result.Total = completed, total
		emit(result)
	}
	if len(runnable) == 0 {
		return ctx.Err()
	}
	// Preserve this document's playback metadata without following depot lines.
	root := *runnable[0].Config
	root.Line, root.Lines, root.Sites = runnable[0].Line, nil, nil
	for _, entry := range runnable {
		root.Sites = append(root.Sites, entry.Site)
	}
	if options.Opener == nil {
		options.Opener = func(ctx context.Context, site config.Site, assets string, content bool) (source.Session, []catalog.Category, error) {
			if content {
				session, err := OpenSiteContent(ctx, platform, site, assets)
				return session, nil, err
			}
			return OpenSite(ctx, platform, site, assets)
		}
	}
	op := "Home"
	if options.Query != "" {
		op = "Search"
	}
	options.platformChecked = true
	return Scan(ctx, &root, options, func(event Event) {
		if event.Result == nil {
			return
		}
		completed++
		result := SiteResult{
			Entry:     event.Result.Target.Entry,
			Page:      event.Result.Page,
			Next:      event.Result.Next,
			Duration:  event.Duration,
			Completed: completed,
			Total:     total,
		}
		if event.Err != nil {
			result.Failure = &Failure{Class: Classify(event.Err), Err: event.Err}
			siteOp := op
			if options.Query == "" && event.Result.Target.Page > 1 {
				siteOp = "Category"
			}
			logSourceFailure(ctx, configID, result.Entry, siteOp, result.Failure, event.Duration)
		}
		emit(result)
	})
}

// DetailSite opens one entry and reads a detail page under the
// interactive budget (8s single-source limit, docs/source-interface.md
// §5). Failures come back as *Failure and are logged once.
func DetailSite(ctx context.Context, configID int64, platform string, entry Entry, videoID string, assets string) (catalog.Detail, error) {
	ctx, cancel := context.WithTimeout(ctx, defaultInteractiveTime)
	defer cancel()
	start := time.Now()
	detail, err := detailSite(ctx, platform, entry, videoID, assets, nil)
	if err != nil {
		failure := &Failure{Class: Classify(err), Err: err}
		logSourceFailure(ctx, configID, entry, "Detail", failure, time.Since(start))
		return catalog.Detail{}, failure
	}
	return detail, nil
}

// PlaySite opens one entry and asks it for one episode's playback
// under the interactive budget (8s single-source limit,
// docs/source-interface.md §5). The result is the site's raw
// catalog.Playback: Parse/JX pages and PanShare links still need the
// playback layer's resolve step before they are media addresses.
// Failures come back as *Failure and are logged once.
func PlaySite(ctx context.Context, configID int64, platform string, entry Entry, line string, episode catalog.Episode, assets string) (catalog.Playback, error) {
	ctx, cancel := context.WithTimeout(ctx, defaultInteractiveTime)
	defer cancel()
	start := time.Now()
	play, err := playSite(ctx, platform, entry, line, episode, assets, nil)
	if err != nil {
		failure := &Failure{Class: Classify(err), Err: err}
		logSourceFailure(ctx, configID, entry, "Play", failure, time.Since(start))
		return catalog.Playback{}, failure
	}
	return play, nil
}

// playSite is PlaySite with an injectable opener (nil = the
// platform-gated OpenSiteContent); tests pass fake sessions.
func playSite(ctx context.Context, platform string, entry Entry, line string, episode catalog.Episode, assets string, opener Opener) (catalog.Playback, error) {
	release, err := source.AcquireInteractive(ctx)
	if err != nil {
		return catalog.Playback{}, err
	}
	defer release()
	if isScriptSite(entry.Site.Kind) {
		releaseScript, err := source.AcquireScript(ctx)
		if err != nil {
			return catalog.Playback{}, err
		}
		defer releaseScript()
	}
	var session source.Session
	if opener != nil {
		session, _, err = opener(ctx, entry.Site, assets, true)
	} else {
		session, err = OpenSiteContent(ctx, platform, entry.Site, assets)
	}
	if err != nil {
		return catalog.Playback{}, err
	}
	play, err := session.Play(ctx, line, episode)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil || play.Spider == nil {
		session.Close()
	}
	if err != nil {
		return catalog.Playback{}, err
	}
	// For proxy:// the playback service takes ownership of this session.
	return play, nil
}

// detailSite is DetailSite with an injectable opener (nil = the
// platform-gated OpenSiteContent); tests pass fake sessions.
func detailSite(ctx context.Context, platform string, entry Entry, videoID string, assets string, opener Opener) (catalog.Detail, error) {
	release, err := source.AcquireInteractive(ctx)
	if err != nil {
		return catalog.Detail{}, err
	}
	defer release()
	if isScriptSite(entry.Site.Kind) {
		releaseScript, err := source.AcquireScript(ctx)
		if err != nil {
			return catalog.Detail{}, err
		}
		defer releaseScript()
	}
	var session source.Session
	if opener != nil {
		session, _, err = opener(ctx, entry.Site, assets, true)
	} else {
		session, err = OpenSiteContent(ctx, platform, entry.Site, assets)
	}
	if err != nil {
		return catalog.Detail{}, err
	}
	defer session.Close()
	return session.Detail(ctx, videoID)
}

// logSourceFailure writes the one Warn line per failed source request
// (docs/logging.md §6): source, config_id, op, class, error, elapsed_ms.
func logSourceFailure(ctx context.Context, configID int64, entry Entry, op string, failure *Failure, elapsed time.Duration) {
	name := entry.Site.Name
	if name == "" {
		name = entry.Site.Key
	}
	logging.Warn(ctx, "source request failed",
		slog.String("source", name),
		slog.Int64("config_id", configID),
		slog.String("op", op),
		slog.String("class", string(failure.Class)),
		logging.Err(failure.Err),
		slog.Int64("elapsed_ms", elapsed.Milliseconds()),
	)
}
