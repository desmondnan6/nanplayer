package pan

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
)

// DriveEntry is one entry in the user's own cloud drive (not a
// share), for the 资源库 browse page.
type DriveEntry struct {
	ID    string // provider file id (Baidu: fs_id; Path carries the path)
	Name  string
	IsDir bool
	Size  int64
	Path  string // Baidu only: full path
}

// DriveRootID is the root folder id per provider.
func DriveRootID(p Provider) string {
	switch p {
	case ProviderAli:
		return "root"
	case ProviderBaidu:
		return "/"
	default:
		return "0"
	}
}

// ListDrive lists one folder of the user's own drive.
func ListDrive(ctx context.Context, p Provider, dirID string) ([]DriveEntry, error) {
	if !DefaultCredentials().Has(p) {
		return nil, &AuthRequiredError{Provider: p, Reason: fmt.Sprintf("浏览%s需要先添加授权", p.Label())}
	}
	switch p {
	case ProviderQuark, ProviderUC:
		return sharedQuarkClient(p).listDrive(ctx, dirID)
	case ProviderAli:
		return sharedAliClient().listDrive(ctx, dirID)
	case ProviderBaidu:
		return sharedBaiduClient().listDrive(ctx, dirID)
	default:
		return nil, fmt.Errorf("暂不支持浏览%s", p.Label())
	}
}

func sortDriveEntries(entries []DriveEntry) {
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return NaturalLess(entries[i].Name, entries[j].Name)
	})
}

func (c *quarkClient) listDrive(ctx context.Context, dirID string) ([]DriveEntry, error) {
	if dirID == "" {
		dirID = "0"
	}
	var entries []DriveEntry
	for page := 1; page <= 5; page++ {
		endpoint := fmt.Sprintf("/file/sort?pdir_fid=%s&_page=%d&_size=100&_sort=file_type:asc,file_name:asc",
			url.QueryEscape(dirID), page)
		var resp struct {
			List []struct {
				Fid      string `json:"fid"`
				FileName string `json:"file_name"`
				Size     int64  `json:"size"`
				Dir      bool   `json:"dir"`
				FileType int    `json:"file_type"`
			} `json:"list"`
		}
		if _, err := c.doJSON(ctx, http.MethodGet, endpoint, nil, true, &resp); err != nil {
			if len(entries) > 0 {
				break
			}
			return nil, err
		}
		for _, e := range resp.List {
			if e.Fid == "" || e.FileName == "" {
				continue
			}
			entries = append(entries, DriveEntry{
				ID: e.Fid, Name: e.FileName, Size: e.Size,
				IsDir: e.Dir || e.FileType == 0,
			})
		}
		if len(resp.List) < 100 {
			break
		}
	}
	sortDriveEntries(entries)
	return entries, nil
}

func (c *aliClient) listDrive(ctx context.Context, dirID string) ([]DriveEntry, error) {
	accessToken, driveID, err := c.ensureAccessToken(ctx)
	if err != nil {
		return nil, err
	}
	if dirID == "" {
		dirID = "root"
	}
	var entries []DriveEntry
	marker := ""
	for page := 0; page < 5; page++ {
		var resp struct {
			Items []struct {
				FileID string `json:"file_id"`
				Name   string `json:"name"`
				Type   string `json:"type"`
				Size   int64  `json:"size"`
			} `json:"items"`
			NextMarker string `json:"next_marker"`
		}
		err := c.postJSON(ctx, "/adrive/v3/file/list", map[string]any{
			"drive_id":        driveID,
			"parent_file_id":  dirID,
			"limit":           100,
			"marker":          marker,
			"order_by":        "name",
			"order_direction": "ASC",
		}, map[string]string{"Authorization": "Bearer " + accessToken}, &resp)
		if err != nil {
			if len(entries) > 0 {
				break
			}
			return nil, err
		}
		for _, item := range resp.Items {
			if item.FileID == "" || item.Name == "" {
				continue
			}
			entries = append(entries, DriveEntry{
				ID: item.FileID, Name: item.Name, Size: item.Size,
				IsDir: item.Type == "folder",
			})
		}
		marker = resp.NextMarker
		if marker == "" {
			break
		}
	}
	sortDriveEntries(entries)
	return entries, nil
}

// resolveOwnFile plays a file already in the user's Ali drive.
func (c *aliClient) resolveOwnFile(ctx context.Context, item FileItem) (catalog.Playback, error) {
	accessToken, driveID, err := c.ensureAccessToken(ctx)
	if err != nil {
		return catalog.Playback{}, err
	}
	var preview struct {
		VideoPreviewPlayInfo struct {
			LiveTranscodingTaskList []struct {
				TemplateID string `json:"template_id"`
				URL        string `json:"url"`
			} `json:"live_transcoding_task_list"`
		} `json:"video_preview_play_info"`
	}
	err = c.postJSON(ctx, "/v2/file/get_video_preview_play_info", map[string]any{
		"drive_id":        driveID,
		"file_id":         item.FileID,
		"category":        "live_transcoding",
		"template_id":     "",
		"get_preview_url": true,
	}, map[string]string{"Authorization": "Bearer " + accessToken}, &preview)
	if err != nil {
		return catalog.Playback{}, err
	}
	baseHeaders := map[string]string{"User-Agent": aliUA, "Referer": aliReferer}
	var all, hd []catalog.Stream
	for _, task := range preview.VideoPreviewPlayInfo.LiveTranscodingTaskList {
		u := strings.TrimSpace(task.URL)
		if u == "" {
			continue
		}
		q := strings.ToLower(strings.TrimSpace(task.TemplateID))
		stream := catalog.Stream{
			Label: transcodeLabel(q, 0, 0), Quality: q, URL: u,
			Headers: maps.Clone(baseHeaders), Filename: "stream.m3u8",
			NativePlayable: true, IsHLS: true,
		}
		all = append(all, stream)
		if !isLowTranscodeQuality(q) {
			hd = append(hd, stream)
		}
	}
	streams := hd
	if len(streams) == 0 {
		streams = all
	}
	sort.SliceStable(streams, func(i, j int) bool {
		return resolutionRank(streams[i].Quality) > resolutionRank(streams[j].Quality)
	})
	if len(streams) == 0 {
		return catalog.Playback{}, fmt.Errorf("未获取到阿里云盘播放地址，请稍后重试")
	}
	return buildPlayback(streams, c.credsFn().EffectiveQuality()), nil
}

func (c *baiduClient) listDrive(ctx context.Context, dirPath string) ([]DriveEntry, error) {
	if dirPath == "" {
		dirPath = "/"
	}
	list, err := c.listDirFiles(ctx, dirPath)
	if err != nil {
		return nil, err
	}
	var entries []DriveEntry
	for _, e := range list {
		name := e.ServerFilename
		if name == "" {
			name = path.Base(e.Path)
		}
		if name == "" || e.Path == "" {
			continue
		}
		entries = append(entries, DriveEntry{
			ID: string(e.FsID), Name: name, Size: e.Size,
			IsDir: e.IsDir == 1, Path: e.Path,
		})
	}
	sortDriveEntries(entries)
	return entries, nil
}

// resolveOwnFile plays a file already in the user's Baidu drive.
func (c *baiduClient) resolveOwnFile(ctx context.Context, item FileItem) (catalog.Playback, error) {
	cookie, err := c.cookie()
	if err != nil {
		return catalog.Playback{}, err
	}
	filename := item.Name
	if filename == "" {
		filename = path.Base(item.Path)
	}
	size := item.Size
	var streamURL, streamUA string
	var locateErr, metaErr error
	if u, err := c.locateDownload(ctx, item.Path); err == nil && u != "" {
		streamURL, streamUA = u, baiduLocateUA
	} else {
		locateErr = err
		if dlink, metaName, metaSize, err2 := c.filemetasDlink(ctx, item.Path, item.FileID); err2 == nil && dlink != "" {
			streamURL, streamUA = dlink, baiduDlinkUA
			if filename == "" {
				filename = metaName
			}
			if size == 0 {
				size = metaSize
			}
		} else {
			metaErr = err2
		}
	}
	if streamURL == "" {
		return catalog.Playback{}, fmt.Errorf("未获取到百度网盘播放地址：%w", errors.Join(locateErr, metaErr))
	}
	headers := map[string]string{
		"User-Agent": streamUA,
		"Referer":    baiduReferer,
		"Cookie":     cookie,
	}
	return buildPlayback([]catalog.Stream{newOriginalStream(streamURL, filename, size, headers)}, "auto"), nil
}
