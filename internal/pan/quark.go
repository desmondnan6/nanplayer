package pan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/httpx"
)

const (
	quarkBaseURL = "https://drive-pc.quark.cn/1/clouddrive"
	quarkReferer = "https://pan.quark.cn/"
	quarkUA      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) quark-cloud-drive/2.5.20 Chrome/100.0.4896.160 Electron/18.3.5.4-b478491100 Safari/537.36 Channel/pckk_other_ch"

	ucBaseURL = "https://pc-api.uc.cn/1/clouddrive"
	ucReferer = "https://drive.uc.cn/"
	ucUA      = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) uc-cloud-drive/2.5.20 Chrome/100.0.4896.160 Electron/18.3.5.4-b478491100 Safari/537.36 Channel/pckk_other_ch"

	maxShareDepth = 4
	maxShareDirs  = 20
	maxShareFiles = 300
	keepTempFiles = 3
)

// ClientOptions configures a Quark or UC cloud-drive client. Tests inject
// BaseURL and HTTPClient to exercise the full protocol offline.
type ClientOptions struct {
	Provider    Provider
	BaseURL     string
	Referer     string
	UserAgent   string
	Product     string
	HTTPClient  *http.Client
	Credentials *Credentials
}

type quarkClient struct {
	provider   Provider
	baseURL    string
	referer    string
	ua         string
	product    string
	httpClient *http.Client
	credsFn    func() Credentials

	stokenCache tokenCache
	listMu      sync.Mutex
	listToken   string
	listFiles   []FileItem
	tempMu      sync.Mutex
	lastSave    struct {
		dir, fid, share, file, name string
		size                        int64
	}
}

var (
	sharedClientsMu sync.Mutex
	sharedClients   = map[Provider]*quarkClient{}
)

func sharedQuarkClient(p Provider) *quarkClient {
	sharedClientsMu.Lock()
	defer sharedClientsMu.Unlock()
	// Keep the entire save/download operation on one account, including
	// its cached share tokens and temporary file IDs.
	creds := DefaultCredentials()
	if c := sharedClients[p]; c != nil {
		prev := c.credsFn()
		if prev.Cookie(p) == creds.Cookie(p) && prev.EffectiveTempDir() == creds.EffectiveTempDir() {
			return c
		}
	}
	session := Credentials{TempDirName: creds.TempDirName}
	if p == ProviderUC {
		session.UCCookie = creds.UCCookie
	} else {
		session.QuarkCookie = creds.QuarkCookie
	}
	c := NewQuarkClient(ClientOptions{Provider: p})
	// A quality change must not lose the saved file or switch accounts.
	c.credsFn = func() Credentials {
		current := session
		current.PreferredQuality = DefaultCredentials().PreferredQuality
		return current
	}
	sharedClients[p] = c
	return c
}

// NewQuarkClient constructs a Quark or UC cloud-drive protocol client.
func NewQuarkClient(opt ClientOptions) *quarkClient {
	p := opt.Provider
	if p != ProviderUC {
		p = ProviderQuark
	}
	base, ref, ua, prod := quarkBaseURL, quarkReferer, quarkUA, "ucpro"
	if p == ProviderUC {
		base, ref, ua, prod = ucBaseURL, ucReferer, ucUA, "UCBrowser"
	}
	if opt.BaseURL != "" {
		base = strings.TrimRight(opt.BaseURL, "/")
	}
	if opt.Referer != "" {
		ref = opt.Referer
	}
	if opt.UserAgent != "" {
		ua = opt.UserAgent
	}
	if opt.Product != "" {
		prod = opt.Product
	}
	hc, credsFn := resolveClientDeps(opt.HTTPClient, opt.Credentials)
	return &quarkClient{
		provider:   p,
		baseURL:    base,
		referer:    ref,
		ua:         ua,
		product:    prod,
		httpClient: hc,
		credsFn:    credsFn,
	}
}

func (c *quarkClient) querySuffix() string {
	return "pr=" + url.QueryEscape(c.product) + "&fr=pc"
}

func (c *quarkClient) cookie() (string, error) {
	cookie := c.credsFn().Cookie(c.provider)
	if cookie == "" {
		return "", &AuthRequiredError{
			Provider: c.provider,
			Reason:   fmt.Sprintf("播放%s资源需要先登录账号", c.provider.Label()),
		}
	}
	return cookie, nil
}

func (c *quarkClient) doJSON(ctx context.Context, method, endpoint string, body any, needAuth bool, out any) ([]*http.Cookie, error) {
	var cookie string
	if needAuth {
		var err error
		cookie, err = c.cookie()
		if err != nil {
			return nil, err
		}
	} else {
		cookie = c.credsFn().Cookie(c.provider)
	}
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(b)
	}
	sep := "?"
	if strings.Contains(endpoint, "?") {
		sep = "&"
	}
	reqURL := c.baseURL + endpoint + sep + c.querySuffix()
	req, err := http.NewRequestWithContext(ctx, method, reqURL, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", c.ua)
	req.Header.Set("Referer", c.referer)
	req.Header.Set("Origin", strings.TrimRight(c.referer, "/"))
	req.Header.Set("Accept", "application/json, text/plain, */*")
	if body != nil {
		req.Header.Set("Content-Type", "application/json;charset=UTF-8")
	}
	if cookie != "" {
		req.Header.Set("Cookie", cookie)
	}
	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer httpx.DrainAndClose(resp.Body)
	raw, _, err := httpx.ReadLimit(resp.Body, resp.ContentLength, 8<<20)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return resp.Cookies(), &AuthRequiredError{
			Provider: c.provider,
			Reason:   fmt.Sprintf("%s登录状态无效或已过期（HTTP %d），请重新登录", c.provider.Label(), resp.StatusCode),
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var apiErr struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &apiErr) == nil && apiErr.Message != "" {
			return resp.Cookies(), fmt.Errorf("%s接口返回错误（HTTP %d / %d）：%s", c.provider.Label(), resp.StatusCode, apiErr.Code, apiErr.Message)
		}
		return resp.Cookies(), fmt.Errorf("%s接口返回 HTTP %d", c.provider.Label(), resp.StatusCode)
	}
	var envelope struct {
		Status  int             `json:"status"`
		Code    int             `json:"code"`
		Message string          `json:"message"`
		Data    json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return resp.Cookies(), fmt.Errorf("解析%s响应失败：%w", c.provider.Label(), err)
	}
	if envelope.Code != 0 {
		msg := strings.TrimSpace(envelope.Message)
		if msg == "" {
			msg = fmt.Sprintf("错误码 %d", envelope.Code)
		}
		if envelope.Code == 31001 || envelope.Code == 31002 || envelope.Code == 41008 {
			return resp.Cookies(), &AuthRequiredError{
				Provider: c.provider,
				Reason:   fmt.Sprintf("%s登录状态已失效（%s），请重新登录", c.provider.Label(), msg),
			}
		}
		return resp.Cookies(), fmt.Errorf("%s返回错误：%s", c.provider.Label(), msg)
	}
	if out != nil && len(envelope.Data) > 0 && string(envelope.Data) != "null" {
		if err := json.Unmarshal(envelope.Data, out); err != nil {
			return resp.Cookies(), fmt.Errorf("解析%s数据失败：%w", c.provider.Label(), err)
		}
	}
	return resp.Cookies(), nil
}

// CheckAuth verifies whether the configured cookie is accepted and reports VIP tier.
func (c *quarkClient) CheckAuth(ctx context.Context) (AuthStatus, error) {
	status := AuthStatus{Provider: c.provider}
	var member struct {
		MemberType string `json:"member_type"`
		VIPType    string `json:"vip_type"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/member?fetch_subscribe=true", nil, true, &member); err == nil &&
		(strings.TrimSpace(member.MemberType) != "" || strings.TrimSpace(member.VIPType) != "") {
		status.Valid = true
		mt := strings.ToUpper(strings.TrimSpace(member.MemberType))
		if mt == "" {
			mt = strings.ToUpper(strings.TrimSpace(member.VIPType))
		}
		switch {
		case strings.Contains(mt, "SVIP") || strings.Contains(mt, "SUPER") || strings.Contains(mt, "88VIP"):
			status.VIP = "SVIP"
			status.Summary = c.provider.Label() + "已验证 · SVIP（支持 4K/2K 转码与高速播放）"
		case strings.Contains(mt, "VIP"):
			status.VIP = "VIP"
			status.Summary = c.provider.Label() + "已验证 · VIP"
		default:
			status.VIP = "普通用户"
			status.Summary = c.provider.Label() + "已验证 · 普通账号（高画质转码受限）"
		}
		return status, nil
	}
	if err := c.CheckDriveAccess(ctx); err != nil {
		return status, err
	}
	status.Valid = true
	status.VIP = "已验证"
	status.Summary = c.provider.Label() + " Cookie 验证通过"
	return status, nil
}

// CheckDriveAccess verifies the same drive access needed to start playback.
// A membership response alone does not prove access to files.
func (c *quarkClient) CheckDriveAccess(ctx context.Context) error {
	var list struct {
		List []struct{} `json:"list"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/file/sort?pdir_fid=0&_page=1&_size=1", nil, true, &list); err != nil {
		return err
	}
	if list.List == nil {
		return &AuthRequiredError{Provider: c.provider}
	}
	return nil
}

func (c *quarkClient) shareToken(ctx context.Context, shareID, passcode string) (string, error) {
	key := shareID + "\x00" + passcode
	if tok, ok := c.stokenCache.get(key); ok {
		return tok, nil
	}

	var resp struct {
		Stoken string `json:"stoken"`
	}
	if _, err := c.doJSON(ctx, http.MethodPost, "/share/sharepage/token", map[string]string{
		"pwd_id": shareID, "passcode": passcode,
	}, false, &resp); err != nil {
		return "", err
	}
	if strings.TrimSpace(resp.Stoken) == "" {
		return "", fmt.Errorf("未获取到%s分享令牌，分享可能已失效或需要提取码", c.provider.Label())
	}
	c.stokenCache.set(key, resp.Stoken, 10*time.Minute)
	return resp.Stoken, nil
}

// ExpandShare walks a share link recursively and returns naturally sorted video files.
func (c *quarkClient) ExpandShare(ctx context.Context, ref ShareRef) ([]FileItem, error) {
	stoken, err := c.shareToken(ctx, ref.ShareID, ref.Passcode)
	if err != nil {
		return nil, err
	}
	type dirTask struct {
		fid   string
		depth int
	}
	queue := []dirTask{{fid: "0", depth: 0}}
	visitedDirs := 0
	var files []FileItem

	for len(queue) > 0 && visitedDirs < maxShareDirs && len(files) < maxShareFiles {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		cur := queue[0]
		queue = queue[1:]
		visitedDirs++

		for page := 1; page <= 5 && len(files) < maxShareFiles; page++ {
			endpoint := fmt.Sprintf("/share/sharepage/detail?pwd_id=%s&stoken=%s&pdir_fid=%s&_page=%d&_size=100&_sort=file_type:asc,file_name:asc",
				url.QueryEscape(ref.ShareID), url.QueryEscape(stoken), url.QueryEscape(cur.fid), page)
			var detail struct {
				List []struct {
					Fid           string `json:"fid"`
					FileName      string `json:"file_name"`
					Size          int64  `json:"size"`
					Dir           bool   `json:"dir"`
					FileType      int    `json:"file_type"`
					ShareFidToken string `json:"share_fid_token"`
				} `json:"list"`
			}
			if _, err := c.doJSON(ctx, http.MethodGet, endpoint, nil, false, &detail); err != nil {
				if len(files) > 0 {
					break
				}
				return nil, err
			}
			for _, entry := range detail.List {
				isDir := entry.Dir || entry.FileType == 0
				if isDir {
					if cur.depth+1 < maxShareDepth && entry.Fid != "" {
						queue = append(queue, dirTask{fid: entry.Fid, depth: cur.depth + 1})
					}
					continue
				}
				if !IsVideoFilename(entry.FileName) {
					continue
				}
				files = append(files, FileItem{
					Provider:      c.provider,
					ShareID:       ref.ShareID,
					Passcode:      ref.Passcode,
					FileID:        entry.Fid,
					ShareFidToken: entry.ShareFidToken,
					Name:          entry.FileName,
					Size:          entry.Size,
				})
				if len(files) >= maxShareFiles {
					break
				}
			}
			if len(detail.List) < 100 {
				break
			}
		}
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("此%s分享中没有找到可播放的视频文件", c.provider.Label())
	}
	sortFilesNatural(files)
	// Only a listing made with this account and share token may supply
	// the per-file authorization. Keep at most one bounded listing.
	if c.provider == ProviderQuark && c.credsFn().Has(c.provider) {
		c.listMu.Lock()
		c.listToken, c.listFiles = stoken, slices.Clone(files)
		c.listMu.Unlock()
	}
	return files, nil
}

// QuarkPlaybackError contains a local message only, never a server response.
type QuarkPlaybackError struct{ message string }

func (e *QuarkPlaybackError) Error() string { return e.message }

// The episode picker can predate login. Re-select by file ID, never by the
// old index or by title, before writing anything to the user's drive.
func (c *quarkClient) selectedFile(ctx context.Context, item FileItem) (FileItem, error) {
	if _, err := c.cookie(); err != nil {
		return FileItem{}, err
	}
	token, ok := c.stokenCache.get(item.ShareID + "\x00" + item.Passcode)
	c.listMu.Lock()
	files := c.listFiles
	if !ok || token != c.listToken || len(files) == 0 || files[0].ShareID != item.ShareID {
		files = nil
	}
	c.listMu.Unlock()
	if files == nil {
		var err error
		files, err = c.ExpandShare(ctx, ShareRef{Provider: c.provider, ShareID: item.ShareID, Passcode: item.Passcode})
		if err != nil {
			return FileItem{}, c.playbackError(ctx, err, "无法读取这条分享")
		}
	}
	for _, f := range files {
		if f.FileID == item.FileID {
			return f, nil
		}
	}
	return FileItem{}, &QuarkPlaybackError{"分享中已找不到所选文件，请返回详情重新选集"}
}

// Some file operations return 403 even though the account is signed in.
// Check account access separately before asking the user to log in again.
func (c *quarkClient) playbackError(ctx context.Context, err error, step string) error {
	if _, auth := AuthRequiredProvider(err); !auth || c.provider != ProviderQuark || !c.credsFn().Has(c.provider) {
		return err
	}
	if accountErr := c.CheckDriveAccess(ctx); accountErr != nil {
		return accountErr
	}
	return &QuarkPlaybackError{"已登录夸克，但" + step + "，请检查文件权限或换一条线路"}
}

func (c *quarkClient) ensureTempDir(ctx context.Context) (fid string, createdNew bool, err error) {
	dirName := c.credsFn().EffectiveTempDir()
	if fid, found, err := c.findTempDirFresh(ctx); err != nil {
		return "", false, err
	} else if found {
		return fid, false, nil
	}
	var created struct {
		Fid string `json:"fid"`
	}
	payload := map[string]any{
		"pdir_fid": "0", "file_name": dirName, "dir_path": "", "dir_init_lock": false,
	}
	if _, err := c.doJSON(ctx, http.MethodPost, "/file", payload, true, &created); err != nil {
		return "", false, fmt.Errorf("创建临时目录 %q 失败：%w", dirName, err)
	}
	if created.Fid == "" {
		return "", false, fmt.Errorf("创建临时目录 %q 未返回目录 ID", dirName)
	}
	return created.Fid, true, nil
}

// With tempMu held, verify the last save before reusing or removing it.
// A file moved out of the folder or renamed by the user is no longer ours.
func (c *quarkClient) hasLastSave(ctx context.Context, dirFid string) (bool, error) {
	last := c.lastSave
	if last.fid == "" || dirFid != last.dir {
		return false, nil
	}
	var listing struct {
		List []struct {
			Fid      string `json:"fid"`
			FileName string `json:"file_name"`
			Size     int64  `json:"size"`
			Dir      bool   `json:"dir"`
		} `json:"list"`
	}
	endpoint := fmt.Sprintf("/file/sort?pdir_fid=%s&_page=1&_size=100", url.QueryEscape(dirFid))
	if _, err := c.doJSON(ctx, http.MethodGet, endpoint, nil, true, &listing); err != nil {
		return false, err
	}
	for _, f := range listing.List {
		if f.Fid == last.fid && !f.Dir &&
			(last.name == "" || f.FileName == last.name) &&
			(last.size <= 0 || f.Size == last.size) {
			return true, nil
		}
	}
	return false, nil
}

func (c *quarkClient) saveShareFile(ctx context.Context, item FileItem) (string, error) {
	c.tempMu.Lock()
	defer c.tempMu.Unlock()
	tempDirFid, createdNew, err := c.ensureTempDir(ctx)
	if err != nil {
		return "", err
	}
	cleanedBeforeSave := false
	if !createdNew {
		found, err := c.hasLastSave(ctx, tempDirFid)
		if err != nil {
			return "", err
		}
		if found && item.ShareID == c.lastSave.share && item.FileID == c.lastSave.file {
			return c.lastSave.fid, nil
		}
		if found && c.deleteAndPurge(ctx, []string{c.lastSave.fid}) == nil {
			c.lastSave.fid = ""
			cleanedBeforeSave = true
		}
	}

	stoken, err := c.shareToken(ctx, item.ShareID, item.Passcode)
	if err != nil {
		return "", err
	}
	payload := map[string]any{
		"fid_list":       []string{item.FileID},
		"fid_token_list": []string{item.ShareFidToken},
		"to_pdir_fid":    tempDirFid,
		"pwd_id":         item.ShareID,
		"stoken":         stoken,
		"pdir_fid":       "0",
		"scene":          "link",
	}
	attemptSave := func() (string, error) {
		var saveResp struct {
			TaskID string `json:"task_id"`
			SaveAs struct {
				SaveAsTopFids []string `json:"save_as_top_fids"`
			} `json:"save_as"`
		}
		if _, err := c.doJSON(ctx, http.MethodPost, "/share/sharepage/save", payload, true, &saveResp); err != nil {
			return "", err
		}
		if len(saveResp.SaveAs.SaveAsTopFids) > 0 {
			return saveResp.SaveAs.SaveAsTopFids[0], nil
		}
		if saveResp.TaskID != "" {
			return c.waitSaveTask(ctx, saveResp.TaskID)
		}
		return "", fmt.Errorf("转存%s文件未返回新文件 ID", c.provider.Label())
	}

	savedFid, err := attemptSave()
	if cleanedBeforeSave && err != nil && isCapacityLimitErr(err) {
		// Quota accounting can lag a confirmed deletion.
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
		savedFid, err = attemptSave()
	}
	if err != nil {
		if isCapacityLimitErr(err) {
			return "", formatCapacityLimitErr(c.provider, item.Size)
		}
		return "", fmt.Errorf("转存%s文件失败：%w", c.provider.Label(), err)
	}
	if savedFid == "" {
		return "", fmt.Errorf("转存%s文件未返回新文件 ID", c.provider.Label())
	}
	c.lastSave.dir, c.lastSave.fid = tempDirFid, savedFid
	c.lastSave.share, c.lastSave.file = item.ShareID, item.FileID
	c.lastSave.name, c.lastSave.size = item.Name, item.Size
	return savedFid, nil
}

func isCapacityLimitErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "capacity limit") ||
		strings.Contains(msg, "space not enough") ||
		strings.Contains(msg, "容量不足") ||
		strings.Contains(msg, "空间不足")
}

func formatCapacityLimitErr(p Provider, size int64) error {
	sizeHint := ""
	if size > 0 {
		sizeHint = fmt.Sprintf("（本集约 %s）", formatByteSize(size))
	}
	if p == ProviderQuark {
		return &QuarkPlaybackError{"夸克网盘剩余空间不足，无法转存本集" + sizeHint}
	}
	return fmt.Errorf("%s剩余空间不足%s。请先到%s清空回收站或释放空间，也可换体积更小的版本或其他网盘线路", p.Label(), sizeHint, p.Label())
}

func formatByteSize(size int64) string {
	const (
		gb = 1024 * 1024 * 1024
		mb = 1024 * 1024
	)
	if size >= gb {
		return fmt.Sprintf("%.1f GB", float64(size)/float64(gb))
	}
	return fmt.Sprintf("%.0f MB", float64(size)/float64(mb))
}

type quarkTaskResp struct {
	Status  int    `json:"status"`
	Message string `json:"message"`
	SaveAs  struct {
		SaveAsTopFids []string `json:"save_as_top_fids"`
	} `json:"save_as"`
}

func (c *quarkClient) pollTask(ctx context.Context, taskID string, maxRetries int, timeout, interval time.Duration) (quarkTaskResp, error) {
	deadline := time.Now().Add(timeout)
	for retry := 0; retry < maxRetries && time.Now().Before(deadline); retry++ {
		if err := ctx.Err(); err != nil {
			return quarkTaskResp{}, err
		}
		var resp quarkTaskResp
		endpoint := fmt.Sprintf("/task?task_id=%s&retry_index=%d", url.QueryEscape(taskID), retry)
		if _, err := c.doJSON(ctx, http.MethodGet, endpoint, nil, true, &resp); err != nil {
			return quarkTaskResp{}, err
		}
		if resp.Status == 2 || resp.Status == 3 {
			return resp, nil
		}
		select {
		case <-ctx.Done():
			return quarkTaskResp{}, ctx.Err()
		case <-time.After(interval):
		}
	}
	return quarkTaskResp{}, fmt.Errorf("转存%s文件超时，请重试", c.provider.Label())
}

func (c *quarkClient) waitSaveTask(ctx context.Context, taskID string) (string, error) {
	resp, err := c.pollTask(ctx, taskID, 30, 15*time.Second, 350*time.Millisecond)
	if err != nil {
		return "", err
	}
	if resp.Status == 2 {
		if len(resp.SaveAs.SaveAsTopFids) > 0 {
			return resp.SaveAs.SaveAsTopFids[0], nil
		}
		return "", fmt.Errorf("转存完成但未获取到文件 ID")
	}
	if msg := strings.TrimSpace(resp.Message); msg != "" {
		return "", fmt.Errorf("%s返回错误：%s", c.provider.Label(), msg)
	}
	return "", fmt.Errorf("转存%s文件失败", c.provider.Label())
}

func (c *quarkClient) waitTaskDone(ctx context.Context, taskID string) {
	if taskID != "" {
		_, _ = c.pollTask(ctx, taskID, 12, 5*time.Second, 200*time.Millisecond)
	}
}

func (c *quarkClient) deleteFiles(ctx context.Context, fids []string) error {
	if len(fids) == 0 {
		return nil
	}
	payload := map[string]any{
		"action_type":  2,
		"filelist":     fids,
		"exclude_fids": []string{},
	}
	var resp struct {
		TaskID string `json:"task_id"`
	}
	if _, err := c.doJSON(ctx, http.MethodPost, "/file/delete", payload, true, &resp); err != nil {
		return err
	}
	if resp.TaskID != "" {
		c.waitTaskDone(ctx, resp.TaskID)
	}
	return nil
}

// purgeRecycleFids permanently deletes ONLY the specified temporary file IDs
// from the cloud drive recycle bin so quota is released immediately without
// ever touching the user's own unrelated recycle bin items.
func (c *quarkClient) purgeRecycleFids(ctx context.Context, fids []string) {
	if len(fids) == 0 {
		return
	}
	fidSet := make(map[string]bool, len(fids))
	for _, f := range fids {
		if f != "" {
			fidSet[f] = true
		}
	}
	var listResp struct {
		List []struct {
			Fid      string `json:"fid"`
			RecordID string `json:"record_id"`
		} `json:"list"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/file/recycle/list?_page=1&_size=50&_set_pdir_fid=0", nil, true, &listResp); err != nil {
		return
	}
	var records []string
	for _, entry := range listResp.List {
		if fidSet[entry.Fid] && entry.RecordID != "" {
			records = append(records, entry.RecordID)
		}
	}
	if len(records) == 0 {
		return
	}
	_, _ = c.doJSON(ctx, http.MethodPost, "/file/recycle/remove", map[string]any{
		"select_mode": 2,
		"record_list": records,
	}, true, nil)
}

func (c *quarkClient) deleteAndPurge(ctx context.Context, fids []string) error {
	if err := c.deleteFiles(ctx, fids); err != nil {
		return err
	}
	c.purgeRecycleFids(ctx, fids)
	return nil
}

// findTempDirFresh resolves the configured temporary folder directly from the
// drive root without trusting any cached fid, so renaming or moving a previous
// folder can never cause CleanupTemp to delete files from a renamed folder.
func (c *quarkClient) findTempDirFresh(ctx context.Context) (fid string, found bool, err error) {
	dirName := c.credsFn().EffectiveTempDir()
	var root struct {
		List []struct {
			Fid      string `json:"fid"`
			FileName string `json:"file_name"`
			Dir      bool   `json:"dir"`
			FileType int    `json:"file_type"`
		} `json:"list"`
	}
	if _, err := c.doJSON(ctx, http.MethodGet, "/file/sort?pdir_fid=0&_page=1&_size=100&_sort=file_type:asc", nil, true, &root); err != nil {
		return "", false, err
	}
	for _, entry := range root.List {
		if (entry.Dir || entry.FileType == 0) && entry.FileName == dirName && entry.Fid != "" {
			return entry.Fid, true, nil
		}
	}
	return "", false, nil
}

// CleanupTemp only removes a file confirmed by this session's save response.
// An existing folder, even one with the expected name, is not proof of ownership.
func (c *quarkClient) CleanupTemp(ctx context.Context) (int, error) {
	c.tempMu.Lock()
	defer c.tempMu.Unlock()
	if c.lastSave.fid == "" || !c.credsFn().Has(c.provider) {
		return 0, nil
	}
	dirFid, found, err := c.findTempDirFresh(ctx)
	if err != nil {
		return 0, err
	}
	if !found {
		return 0, nil
	}
	if present, err := c.hasLastSave(ctx, dirFid); err != nil || !present {
		return 0, err
	}
	if err := c.deleteAndPurge(ctx, []string{c.lastSave.fid}); err != nil {
		return 0, err
	}
	c.lastSave.fid = ""
	return 1, nil
}

// ResolvePlayback resolves the selected file in the account's temporary folder.
func (c *quarkClient) ResolvePlayback(ctx context.Context, item FileItem) (catalog.Playback, error) {
	savedFid, err := c.saveShareFile(ctx, item)
	if err != nil {
		return catalog.Playback{}, c.playbackError(ctx, err, "无法转存本集")
	}
	play, err := c.ResolveSavedFile(ctx, savedFid, item.Name, item.Size)
	return play, c.playbackError(ctx, err, "无法获取本集播放地址")
}

// ResolveSavedFile fetches playback streams for a file already in the user's drive.
func (c *quarkClient) ResolveSavedFile(ctx context.Context, fid, filename string, size int64) (catalog.Playback, error) {
	baseCookie, err := c.cookie()
	if err != nil {
		return catalog.Playback{}, err
	}
	baseHeaders := map[string]string{
		"User-Agent": c.ua,
		"Referer":    c.referer,
		"Cookie":     baseCookie,
	}

	var streams []catalog.Stream

	// 1. Always fetch the original file direct URL first: cloud-drive playback
	// is for watching the original file (4K HDR, original audio & subtitles).
	var dlResp []struct {
		DownloadURL string `json:"download_url"`
		FileID      string `json:"fid"`
		FileName    string `json:"file_name"`
		Size        int64  `json:"size"`
	}
	var dlErr error
	var originalStream *catalog.Stream
	if cookies, err := c.doJSON(ctx, http.MethodPost, "/file/download", map[string]any{"fids": []string{fid}}, true, &dlResp); err == nil && len(dlResp) > 0 {
		dl := dlResp[0]
		if c.provider == ProviderQuark && ((dl.FileID != "" && dl.FileID != fid) || (size > 0 && dl.Size > 0 && dl.Size != size)) {
			return catalog.Playback{}, &QuarkPlaybackError{"夸克返回的文件与所选分集不符，请重新选集"}
		}
		if dlURL := strings.TrimSpace(dl.DownloadURL); dlURL != "" {
			if filename == "" {
				filename = dl.FileName
			}
			if size == 0 {
				size = dl.Size
			}
			hdr := maps.Clone(baseHeaders)
			hdr["Cookie"] = mergeCookies(baseCookie, cookies)
			stream := newOriginalStream(dlURL, filename, size, hdr)
			originalStream = &stream
			if stream.NativePlayable {
				return buildPlayback([]catalog.Stream{stream}, "auto"), nil
			}
		}
	} else {
		dlErr = err
	}

	quality := c.credsFn().EffectiveQuality()
	if c.provider == ProviderQuark && quality == "original" {
		if dlErr != nil {
			return catalog.Playback{}, dlErr
		}
		if originalStream != nil {
			return catalog.Playback{}, &QuarkPlaybackError{"当前设备不支持播放本集的原画格式"}
		}
		return catalog.Playback{}, &QuarkPlaybackError{"夸克未返回本集的原画地址"}
	}

	// 2. Fallback only when the original URL failed or the current OS backend
	// cannot play the container natively (e.g. MKV on Windows before libmpv).
	// Never request low/normal ("流畅转码" / "标清转码").
	var playResp struct {
		VideoList []struct {
			Resolution string `json:"resolution"`
			VideoInfo  struct {
				URL    string `json:"url"`
				Width  int    `json:"width"`
				Height int    `json:"height"`
			} `json:"video_info"`
		} `json:"video_list"`
	}
	playPayload := map[string]any{
		"fid":         fid,
		"resolutions": "high,super,2k,4k",
		"supports":    "fmp4,m3u8",
	}
	var playErr error
	if cookies, err := c.doJSON(ctx, http.MethodPost, "/file/v2/play", playPayload, true, &playResp); err == nil {
		hdr := maps.Clone(baseHeaders)
		hdr["Cookie"] = mergeCookies(baseCookie, cookies)
		for _, v := range playResp.VideoList {
			u := strings.TrimSpace(v.VideoInfo.URL)
			if u == "" {
				continue
			}
			q := strings.ToLower(strings.TrimSpace(v.Resolution))
			if isLowTranscodeQuality(q) {
				continue
			}
			streams = append(streams, catalog.Stream{
				Label:          transcodeLabel(q, v.VideoInfo.Width, v.VideoInfo.Height),
				Quality:        q,
				URL:            u,
				Headers:        maps.Clone(hdr),
				Filename:       "stream.m3u8",
				NativePlayable: true,
				IsHLS:          true,
			})
		}
	} else {
		playErr = err
	}
	sort.SliceStable(streams, func(i, j int) bool {
		return resolutionRank(streams[i].Quality) > resolutionRank(streams[j].Quality)
	})
	if originalStream != nil {
		streams = append(streams, *originalStream)
	}

	if len(streams) == 0 {
		if err := errors.Join(dlErr, playErr); err != nil {
			return catalog.Playback{}, fmt.Errorf("未获取到%s播放地址：%w", c.provider.Label(), err)
		}
		return catalog.Playback{}, fmt.Errorf("未获取到%s播放地址，请检查账号权限或稍后重试", c.provider.Label())
	}

	return buildPlayback(streams, quality), nil
}

type qualitySpec struct {
	rank  int
	label string
	low   bool
}

var qualitySpecs = map[string]qualitySpec{
	"4k":     {60, "4K 转码", false},
	"uhd":    {60, "4K 转码", false},
	"2k":     {50, "2K 转码", false},
	"qhd":    {50, "2K 转码", false},
	"super":  {40, "1080P 转码", false},
	"fhd":    {40, "1080P 转码", false},
	"1080p":  {40, "1080P 转码", false},
	"high":   {30, "720P 转码", false},
	"hd":     {30, "720P 转码", false},
	"720p":   {30, "720P 转码", false},
	"normal": {20, "标清转码", true},
	"sd":     {20, "标清转码", true},
	"low":    {10, "流畅转码", true},
	"ld":     {5, "LD 转码", true},
}

func isLowTranscodeQuality(q string) bool {
	return qualitySpecs[strings.ToLower(strings.TrimSpace(q))].low
}

func resolutionRank(q string) int {
	if s, ok := qualitySpecs[strings.ToLower(q)]; ok {
		return s.rank
	}
	return 5
}

func transcodeLabel(q string, w, h int) string {
	if s, ok := qualitySpecs[strings.ToLower(q)]; ok {
		return s.label
	}
	if w > 0 && h > 0 {
		return fmt.Sprintf("%dP 转码", h)
	}
	return strings.ToUpper(q) + " 转码"
}

func mergeCookies(base string, extra []*http.Cookie) string {
	if len(extra) == 0 {
		return base
	}
	order := []string{}
	vals := map[string]string{}
	add := func(name, val string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		if _, exists := vals[name]; !exists {
			order = append(order, name)
		}
		vals[name] = strings.TrimSpace(val)
	}
	for _, part := range strings.Split(base, ";") {
		k, v, ok := strings.Cut(part, "=")
		if ok {
			add(k, v)
		}
	}
	for _, ck := range extra {
		if ck != nil && ck.Name != "" {
			add(ck.Name, ck.Value)
		}
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+vals[k])
	}
	return strings.Join(out, "; ")
}
