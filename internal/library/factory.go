package library

import (
	"context"
	"runtime"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/source"
)

// CurrentPlatform is the platform string capability checks take
// ("android", "ios", or the desktop GOOS on dev machines).
func CurrentPlatform() string { return runtime.GOOS }

// OpenSite opens a site through the platform capability gate, then the
// frozen source.Open dispatch (docs/source-interface.md §1, §3).
// Gated kinds fail with a *Failure carrying the normalized class;
// other errors pass through raw for the aggregation layer to classify.
func OpenSite(ctx context.Context, platform string, site config.Site, assets string) (source.Session, []catalog.Category, error) {
	if failure := KindFailure(platform, site.Kind); failure != nil {
		return nil, nil, failure
	}
	return source.Open(ctx, site, assets)
}

// OpenSiteContent is OpenSite for search/detail, delegating to
// source.OpenContent after the same capability gate.
func OpenSiteContent(ctx context.Context, platform string, site config.Site, assets string) (source.Session, error) {
	if failure := KindFailure(platform, site.Kind); failure != nil {
		return nil, failure
	}
	return source.OpenContent(ctx, site, assets)
}
