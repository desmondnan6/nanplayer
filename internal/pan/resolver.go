package pan

import (
	"context"
	"fmt"
	"sync"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
)

// CheckAuth verifies the configured credentials for provider.
func CheckAuth(ctx context.Context, p Provider) (AuthStatus, error) {
	switch p {
	case ProviderQuark, ProviderUC:
		return sharedQuarkClient(p).CheckAuth(ctx)
	case ProviderAli:
		return sharedAliClient().CheckAuth(ctx)
	case ProviderBaidu:
		return sharedBaiduClient().CheckAuth(ctx)
	case Provider115:
		if DefaultCredentials().Has(p) {
			return AuthStatus{Provider: p, Valid: true, VIP: "已登录", Summary: p.Label() + "已登录"}, nil
		}
		return AuthStatus{Provider: p}, &AuthRequiredError{Provider: p}
	default:
		return AuthStatus{Provider: p}, fmt.Errorf("暂未内置 %s 解析驱动", p.Label())
	}
}

// ExpandShare expands one share link into naturally sorted video files.
func ExpandShare(ctx context.Context, ref ShareRef) ([]FileItem, error) {
	switch ref.Provider {
	case ProviderQuark, ProviderUC:
		return sharedQuarkClient(ref.Provider).ExpandShare(ctx, ref)
	case ProviderAli:
		return sharedAliClient().ExpandShare(ctx, ref)
	case ProviderBaidu:
		return sharedBaiduClient().ExpandShare(ctx, ref)
	default:
		return nil, fmt.Errorf("暂不支持直接解析%s分享链接（当前已内置夸克、UC、阿里云盘、百度网盘）", ref.Provider.Label())
	}
}

// ExpandShares expands one or more share links concurrently into catalog play lines.
// Public shares can list files without an account. A login prompt is not
// an episode: keep successful lines and surface auth errors if none load.
func ExpandShares(ctx context.Context, refs []ShareRef) ([]catalog.Source, error) {
	if len(refs) == 0 {
		return nil, fmt.Errorf("没有找到可用的网盘分享链接")
	}
	type result struct {
		files []FileItem
		err   error
	}
	results := make([]result, len(refs))
	sem := make(chan struct{}, 3)
	var wg sync.WaitGroup
	// Bound the number of live workers even for large public share lists.
launch:
	for i, ref := range refs {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			break launch
		}
		wg.Go(func() {
			defer func() { <-sem }()
			defer logging.Recover("expandPanShare", &results[i].err)
			results[i].files, results[i].err = ExpandShare(ctx, ref)
		})
	}
	wg.Wait()

	var sources []catalog.Source
	counts := map[Provider]int{}
	var firstErr, authErr error
	for i, r := range results {
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			if _, ok := AuthRequiredProvider(r.err); ok && authErr == nil {
				authErr = r.err
			}
			continue
		}
		eps := make([]catalog.Episode, 0, len(r.files))
		for _, f := range r.files {
			if f.FileID == "" {
				continue
			}
			eps = append(eps, catalog.Episode{
				Name: DisplayEpisodeName(f.Name),
				ID:   EncodeEpisodeID(f),
			})
		}
		if len(eps) == 0 {
			continue
		}
		p := refs[i].Provider
		counts[p]++
		lineName := p.Label()
		if counts[p] > 1 {
			lineName = fmt.Sprintf("%s · %d", lineName, counts[p])
		}
		sources = append(sources, catalog.Source{Name: lineName, Episodes: eps})
	}
	if len(sources) == 0 {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if authErr != nil {
			return nil, authErr
		}
		if firstErr != nil {
			return nil, firstErr
		}
		return nil, fmt.Errorf("网盘分享链接中没有可播放视频")
	}
	return sources, nil
}

func resolvePlaybackItem(ctx context.Context, item FileItem) (catalog.Playback, error) {
	if item.Own {
		switch item.Provider {
		case ProviderQuark, ProviderUC:
			return sharedQuarkClient(item.Provider).ResolveSavedFile(ctx, item.FileID, item.Name, item.Size)
		case ProviderAli:
			return sharedAliClient().resolveOwnFile(ctx, item)
		case ProviderBaidu:
			return sharedBaiduClient().resolveOwnFile(ctx, item)
		default:
			return catalog.Playback{}, fmt.Errorf("暂不支持浏览%s", item.Provider.Label())
		}
	}
	switch item.Provider {
	case ProviderQuark, ProviderUC:
		return sharedQuarkClient(item.Provider).ResolvePlayback(ctx, item)
	case ProviderAli:
		return sharedAliClient().ResolvePlayback(ctx, item)
	case ProviderBaidu:
		return sharedBaiduClient().ResolvePlayback(ctx, item)
	default:
		return catalog.Playback{}, fmt.Errorf("暂不支持%s在线解析", item.Provider.Label())
	}
}

// ResolveEpisode resolves a pan:// episode ID or direct share URL into playback streams.
func ResolveEpisode(ctx context.Context, episodeID string) (catalog.Playback, error) {
	if item, ok := DecodeEpisodeID(episodeID); ok {
		if item.Own {
			return resolvePlaybackItem(ctx, item)
		}
		if item.Provider == ProviderQuark {
			client := sharedQuarkClient(item.Provider)
			file, err := client.selectedFile(ctx, item)
			if err != nil {
				return catalog.Playback{}, err
			}
			return client.ResolvePlayback(ctx, file)
		}
		return resolvePlaybackItem(ctx, item)
	}
	if ref, ok := ParseShareURL(episodeID); ok {
		if ref.Provider.Supported() && !DefaultCredentials().Has(ref.Provider) {
			return catalog.Playback{}, &AuthRequiredError{
				Provider: ref.Provider,
				Reason:   fmt.Sprintf("播放%s资源需要先登录账号", ref.Provider.Label()),
			}
		}
		files, err := ExpandShare(ctx, ref)
		if err != nil {
			return catalog.Playback{}, err
		}
		return resolvePlaybackItem(ctx, files[0])
	}
	return catalog.Playback{}, fmt.Errorf("无法识别的网盘分集地址")
}
