package playback

import (
	"context"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/httpx"
	"github.com/arixbit/xiaomu-mobile/internal/resolve"
)

// The native sniffer has its own unrestricted network stack. Resolve only
// through the guarded client, including parser requests and nested frames.
func resolveJar(ctx context.Context, resolver resolve.Resolver, play catalog.Playback) (catalog.Playback, error) {
	resolver.Sniff = nil
	resolver.Client = httpx.NewPublicClient(12 * time.Second)
	defer resolver.Client.CloseIdleConnections()
	return resolver.Resolve(ctx, play)
}
