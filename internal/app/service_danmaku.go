package app

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/arixbit/xiaomu-mobile/internal/danmaku"
)

// Danmaku display settings keys, aligned with the desktop's
// danmakuPreferences JSON field names (cmd/xiaomu/danmaku.go) under
// the danmaku. prefix; danmaku.enabled already existed. Values go
// through Get/SetSetting; rendering stays with the player layer.
// The sole built-in danmaku source is the local aggregator inside
// the app (danmu_api style, no external server; see
// docs/danmaku.md). SettingDanmakuAPI optionally overrides it with
// a user-configured Dandanplay-compatible service; empty means
// the built-in local source.

const (
	SettingDanmakuAPI             = "danmaku.api"
	SettingDanmakuSize            = "danmaku.size"
	SettingDanmakuOpacity         = "danmaku.opacity"
	SettingDanmakuSpeed           = "danmaku.speed"
	SettingDanmakuArea            = "danmaku.area"
	SettingDanmakuDensity         = "danmaku.density"
	SettingDanmakuHideTop         = "danmaku.hide_top"
	SettingDanmakuHideBottom      = "danmaku.hide_bottom"
	SettingDanmakuHideColor       = "danmaku.hide_color"
	SettingDanmakuMergeRepeat     = "danmaku.merge_repeat"
	SettingDanmakuProtectSubtitle = "danmaku.protect_subtitle"
	SettingDanmakuBlocked         = "danmaku.blocked"
)

// danmakuSource is the slice of danmaku.Client the service layer
// uses; tests substitute a fake or a client pointed at httptest.
type danmakuSource interface {
	Search(ctx context.Context, title, episode string) ([]danmaku.Episode, error)
	Comments(ctx context.Context, id string) ([]danmaku.Comment, error)
}

// DanmakuStatus is the automatic-match outcome the player page
// renders （桌面状态：已加载/待选/无弹幕）.
type DanmakuStatus string

const (
	// DanmakuMatched: one episode matched and its comments loaded.
	DanmakuMatched DanmakuStatus = "matched"
	// DanmakuCandidates: search found episodes but none (or more
	// than one) matched automatically; the user picks.
	DanmakuCandidates DanmakuStatus = "candidates"
	// DanmakuEmpty: the search found nothing.
	DanmakuEmpty DanmakuStatus = "empty"
)

// DanmakuResult is one automatic-match outcome. On DanmakuMatched,
// Episode and Comments are set. Candidates always carries the
// (episode-filtered) search list so the page can offer manual
// selection without re-searching, as the desktop keeps its list.
type DanmakuResult struct {
	Status     DanmakuStatus
	Episode    *danmaku.Episode
	Candidates []danmaku.Episode
	Comments   []danmaku.Comment
}

func (s *Service) searchDanmaku(ctx context.Context, title, episode string, filterOnlyPositive bool) (danmakuSource, []danmaku.Episode, error) {
	title = strings.TrimSpace(title)
	if title == "" {
		return nil, nil, fmt.Errorf("请输入要查找弹幕的片名")
	}
	client, err := s.danmakuClient()
	if err != nil {
		return nil, nil, err
	}
	number := danmakuNumber(episode)
	episodeArg := ""
	if number > 0 {
		episodeArg = strconv.Itoa(number)
	}
	episodes, err := client.Search(ctx, title, episodeArg)
	if err != nil {
		return nil, nil, err
	}
	if !filterOnlyPositive || number > 0 {
		episodes, _ = filterDanmakuEpisodes(episodes, number)
	}
	return client, episodes, nil
}

// DanmakuMatch matches a title and episode without a previous selection.
func (s *Service) DanmakuMatch(ctx context.Context, title, episode string) (DanmakuResult, error) {
	return s.DanmakuMatchSeries(ctx, title, episode, -1, "")
}

// DanmakuMatchSeries follows a selected series, never its old episode ID.
// The zero-based playlist index is a fallback for episodes with only a title.
func (s *Service) DanmakuMatchSeries(ctx context.Context, title, episode string, index int, preferred string) (DanmakuResult, error) {
	episode = strings.TrimSpace(episode)
	search := episode
	if index >= 0 && danmakuNumber(episode) == 0 && danmakuDateKey(episode) == "" {
		search = strconv.Itoa(index + 1)
	}
	client, episodes, err := s.searchDanmaku(ctx, title, search, true)
	if err != nil {
		return DanmakuResult{}, err
	}
	if len(episodes) == 0 {
		return DanmakuResult{Status: DanmakuEmpty}, nil
	}
	// index < 0 means a single-item playlist (a movie): its episode
	// name is usually the movie title itself, not 第1集/正片, so match
	// it as a feature regardless of the name. A numbered name still
	// wins inside the matcher.
	selected, matched := matchDanmakuEpisodeWithMeta(episodes, strings.TrimSpace(title), "", episode, index, index < 0, preferred)
	if !matched {
		return DanmakuResult{Status: DanmakuCandidates, Candidates: episodes}, nil
	}
	comments, err := client.Comments(ctx, selected.ID)
	if err != nil {
		return DanmakuResult{Status: DanmakuCandidates, Episode: &selected, Candidates: episodes}, err
	}
	return DanmakuResult{
		Status:     DanmakuMatched,
		Episode:    &selected,
		Candidates: episodes,
		Comments:   comments,
	}, nil
}

// DanmakuSearch looks up the title and narrows numbered results when
// the user supplies an episode. A blank episode lists all candidates.
func (s *Service) DanmakuSearch(ctx context.Context, title, episode string) ([]danmaku.Episode, error) {
	_, candidates, err := s.searchDanmaku(ctx, title, episode, false)
	return candidates, err
}

// DanmakuComments loads one candidate episode's comments (the
// desktop's manual selection, loadDanmakuEpisode).
func (s *Service) DanmakuComments(ctx context.Context, id string) ([]danmaku.Comment, error) {
	client, err := s.danmakuClient()
	if err != nil {
		return nil, err
	}
	return client.Comments(ctx, id)
}

// DanmakuLoadSource downloads the danmaku address a site's play
// result carried (playback.Opened.Danmaku). The desktop tries this
// before falling back to search; media cookies and authorization
// headers are not sent to the comment host (danmaku.Load).
func (s *Service) DanmakuLoadSource(ctx context.Context, address string) ([]danmaku.Comment, error) {
	return danmaku.Load(ctx, address)
}

// DanmakuAPIAddressValid reports whether a settings value is an
// acceptable Dandanplay-compatible service address (empty selects
// the built-in local aggregator).
func DanmakuAPIAddressValid(address string) bool {
	return danmaku.ValidateAddress(address)
}

// IsLegacyDanmakuAddress reports whether a stored address is the
// removed legacy built-in source (cleared on sight, never used).
func IsLegacyDanmakuAddress(address string) bool {
	return danmaku.IsLegacyBuiltinAddress(address)
}

// danmakuClient builds the danmaku client for one call, honoring
// the optional custom service address (danmaku.api setting; empty
// selects the built-in local aggregator). A stored address from
// the removed legacy built-in source is migrated away: cleared
// from settings and never contacted again. Tests inject
// s.newDanmaku.
func (s *Service) danmakuClient() (danmakuSource, error) {
	if s.newDanmaku != nil {
		return s.newDanmaku()
	}
	address := ""
	if s.store != nil {
		var api string
		if ok, err := s.store.GetSetting(SettingDanmakuAPI, &api); err == nil && ok {
			address = api
		}
		if danmaku.IsLegacyBuiltinAddress(address) {
			_ = s.store.SetSetting(SettingDanmakuAPI, "")
			address = ""
		}
	}
	return danmaku.NewClient(address)
}
