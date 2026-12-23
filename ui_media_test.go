package main

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/egoist/mygo/plugins/videoplayer"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

func TestLoginNoticeWhenPlatformSecretsUnavailable(t *testing.T) {
	t.Cleanup(func() { secrets.RegisterPlatform(nil) })
	for _, tc := range []struct {
		name      string
		platform  secrets.Store
		temporary bool
	}{
		{"unavailable", secrets.Unavailable{}, true},
		{"available", secrets.NewMemory(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secrets.RegisterPlatform(func() secrets.Store { return tc.platform })
			dir := t.TempDir()
			a, err := app.Bootstrap(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { a.Close() })
			s := newShell(a)
			s.media = &mediaState{form: &store.MediaServer{}}
			s.settings.pan = a.Service.PanProviders()
			for name, view := range map[string]func(){
				"media login": func() { s.mediaLoginSheet(s.media) },
				"drive login": func() { s.panLoginSheet(func(string) error { return nil }) },
			} {
				tt := ui.NewTester(view, 390, 844)
				if got := tt.HasText("系统安全存储暂时不可用。本次登录仅在应用运行期间有效，重启后需重新登录。"); got != tc.temporary {
					t.Errorf("%s notice visible = %t, want %t", name, got, tc.temporary)
				}
			}
			if err := a.Secrets.Set("test.login", "test-value"); err != nil {
				t.Fatal(err)
			}
			if err := a.Close(); err != nil {
				t.Fatal(err)
			}
			b, err := app.Bootstrap(dir)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { b.Close() })
			if _, found, err := b.Secrets.Get("test.login"); err != nil || found == tc.temporary {
				t.Errorf("credential after restart: found = %t, error = %v", found, err)
			}
		})
	}
}

func TestEmbyNavigationBackAndPasswordForm(t *testing.T) {
	s := fakeShell()
	s.tab = tabSettings
	m := &mediaState{servers: []store.MediaServer{{ID: 2, Product: "emby", ServerName: "示例服务器", Username: "demo"}}}
	s.media = m
	tt := ui.NewTester(s.view, 320, 700)
	relogin, reloginFound := tt.Find("重新登录")
	remove, removeFound := tt.Find("移除")
	if !reloginFound || !removeFound || relogin.H > 34 || remove.H > 34 || relogin.Y != remove.Y {
		t.Fatalf("expected compact account actions on one line, got %+v and %+v", relogin, remove)
	}
	if err := tt.Click("移除"); err != nil || m.remove != 2 || !tt.HasText("确认移除") {
		t.Fatalf("remove did not ask for confirmation: %v", err)
	}
	if err := tt.Click("重新登录"); err != nil {
		t.Fatal(err)
	}
	if m.form == nil || !tt.HasText("重新登录 Emby") || !tt.HasText("示例服务器 · demo") {
		t.Fatal("missing saved account login form")
	}
	if err := tt.Click("✕"); err != nil {
		t.Fatal(err)
	}
	if m.form != nil || !tt.HasText("管理媒体库") {
		t.Fatal("closing the login sheet did not return to saved accounts")
	}
	if err := tt.Click("＋ 添加账号"); err != nil {
		t.Fatal(err)
	}
	title, found := tt.Find("添加服务器账号")
	login, loginFound := tt.Find("登录")
	if !found || !loginFound || title.Y < 150 || login.Y < 580 || !tt.HasText("直播源") {
		t.Fatalf("expected an add form over the bottom of settings, got title %v and button %v", title, login)
	}
	tt.Key(0, ui.KeyBack)
	if m.form != nil || !tt.HasText("管理媒体库") {
		t.Fatal("Android back did not return to the account sheet")
	}
	if err := tt.Click("✕"); err != nil || s.media != nil || s.tab != tabSettings {
		t.Fatalf("account sheet did not return to settings: %v", err)
	}
}

func TestEmbyRecordsPositionOnlyAfterResumeSeek(t *testing.T) {
	p := &playerState{
		mediaSession: &mediaserver.Session{},
		startPos:     42,
		vp:           videoplayer.State{Ready: true, Duration: 100 * time.Second},
	}
	if p.canRecordPosition() {
		t.Fatal("position recorded before requesting the resume seek")
	}
	p.seeked, p.resumeTarget = true, 42
	if p.canRecordPosition() {
		t.Fatal("position recorded before the seek landed")
	}
	p.vp.Position, p.resumeTarget = 42*time.Second, 0
	if !p.canRecordPosition() {
		t.Fatal("position was not recordable after the seek landed")
	}
}

func TestSiteResumeDoesNotOverwriteShortProgressBeforeSeek(t *testing.T) {
	p := &playerState{startPos: 1.5, vp: videoplayer.State{Ready: true, Duration: time.Minute}}
	if !p.needsResumeSeek() || p.canRecordPosition() {
		t.Fatal("a short saved position should still seek before recording")
	}
	p.seeked, p.resumeTarget = true, p.startPos
	if p.canRecordPosition() {
		t.Fatal("an old zero report should not overwrite the saved position")
	}
	p.resumeTarget, p.vp.Position = 0, 1500*time.Millisecond
	if !p.canRecordPosition() {
		t.Fatal("the landed position should be recordable")
	}
}

func TestPrivateLibraryTabListsServersAndSwitches(t *testing.T) {
	s := fakeShell()
	s.tab = tabHome
	m := &s.private
	m.servers = []store.MediaServer{
		{ID: 1, Product: "emby", ServerName: "家里的库", Username: "本人"},
		{ID: 2, Product: "jellyfin", ServerName: "第二个库", Username: "访客"},
	}
	m.accountID = 1
	tt := ui.NewTester(s.view, 320, 700)
	if err := tt.Click("资源库"); err != nil {
		t.Fatal(err)
	}
	// Server list, not a poster wall: names, product, user, current mark.
	if s.tab != tabPrivate || !tt.HasText("家里的库") || !tt.HasText("第二个库") ||
		!tt.HasText("Emby") || !tt.HasText("Jellyfin") || !tt.HasText("本人") ||
		!tt.HasText("✓ 当前") || !tt.HasText("本地文件") || !tt.HasText("网络链接") ||
		!tt.HasText("IPTV") || tt.HasText("我的收藏") {
		t.Fatalf("media tab should list signed-in servers, got %v", tt.Texts())
	}
	// Tapping another server switches current and returns home.
	if err := tt.Click("第二个库"); err != nil {
		t.Fatal(err)
	}
	if m.accountID != 2 || s.tab != tabHome {
		t.Fatalf("switching server: account=%d tab=%d", m.accountID, s.tab)
	}
	// Browsing into a folder from home still shows here, back returns
	// to the server list.
	s.tab = tabPrivate
	m.browse = []*mediaPage{
		{item: mediaserver.Item{Name: "第二个库"}},
		{item: mediaserver.Item{ID: "movies", Name: "家庭电影库"}, items: []mediaserver.Item{{Name: "示例影片", Playable: true}}},
	}
	s.refresh()
	tt.Frame()
	if !tt.HasText("示例影片") {
		t.Fatal("private library did not show the current folder")
	}
	tt.Key(0, ui.KeyBack)
	if len(m.browse) != 1 || !tt.HasText("家里的库") || tt.HasText("示例影片") || s.tab != tabPrivate {
		t.Fatal("back did not return from the folder to the server list")
	}
}

func TestLibraryWithoutServersShowsSetupPrompt(t *testing.T) {
	s := fakeShell()
	s.tab = tabPrivate
	s.serversRead = true
	tt := ui.NewTester(s.view, 320, 700)
	if !tt.HasText("还没添加服务器") {
		t.Fatal("unconfigured media library should prompt to add a server")
	}
	if err := tt.Click("添加来源"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("添加服务器"); err != nil || s.media == nil || !tt.HasText("管理媒体库") {
		t.Fatalf("add server did not open the account sheet: %v", err)
	}
}

func TestSixTabsFitNarrowPhone(t *testing.T) {
	const width, height, bottom = 320, 700, 34
	s := fakeShell()
	s.tab = tabHome
	tt := ui.NewTester(s.view, width, height)
	tt.SetInsets(48, 0, bottom, 0)
	labels := []string{"首页", "资源库", "直播", "记录", "设置", "搜索"}
	var previous ui.Rect
	for _, label := range labels {
		bounds, ok := tt.Find(label)
		if !ok || bounds.W < 44 || bounds.H < 44 {
			t.Fatalf("tab %q does not have a 44-point touch target: %+v", label, bounds)
		}
		if bounds.X < 11 || bounds.X+bounds.W > width-11 || bounds.Y+bounds.H > height-bottom-10 {
			t.Fatalf("tab %q extends outside the safe navigation area: %+v", label, bounds)
		}
		if previous.W != 0 && (bounds.X < previous.X+previous.W+3 || bounds.Y != previous.Y || math.Abs(float64(bounds.W-previous.W)) > 0.01) {
			t.Fatalf("tab %q is not evenly spaced on the same row: %+v after %+v", label, bounds, previous)
		}
		previous = bounds
	}
	if tt.HasText("片库") {
		t.Fatal("film-source library tab should be gone")
	}
}

func TestHomeContinueWatchingFollowsCurrentServer(t *testing.T) {
	s := fakeShell()
	s.private.servers = []store.MediaServer{
		{ID: 1, Product: "emby", ServerID: "server-a", ServerName: "服务器甲", UserID: "a", Username: "账号甲"},
		{ID: 2, Product: "emby", ServerID: "server-b", ServerName: "服务器乙", UserID: "b", Username: "账号乙"},
	}
	// No explicit selection yet: the first signed-in server is current.
	if row, ok := s.currentHomeServer(); !ok || row.ID != 1 {
		t.Fatalf("default current server = %+v, %v", row, ok)
	}
	s.private.accountID = 2
	if row, ok := s.currentHomeServer(); !ok || row.ID != 2 {
		t.Fatalf("switched current server = %+v, %v", row, ok)
	}
	// The strip shows only the current server's history, without a
	// per-card server label.
	s.home.cw = cwCards([]store.History{
		{Kind: store.HistoryKindMedia, SiteKey: "server-b", MediaUser: "b", VideoID: "movie", Name: "乙服的片", Position: 40, Duration: 100},
	})
	tt := ui.NewTester(s.view, 390, 844)
	if !tt.HasText("继续观看") || !tt.HasText("乙服的片") {
		t.Fatal("home did not show the current server's continue-watching")
	}
	if tt.HasText("服务器乙 · 账号乙") || tt.HasText("服务器甲 · 账号甲") {
		t.Fatal("continue-watching cards should not carry a server label any more")
	}
}

func TestMediaLibraryAutoLoadsNextPageWithoutButton(t *testing.T) {
	requested := make(chan string, 4)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested <- r.URL.Query().Get("StartIndex")
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Items":[{"Id":"m25","Name":"第二页影片","Type":"Movie"}],"TotalRecordCount":25}`))
	}))
	t.Cleanup(func() {
		close(release)
		srv.Close()
	})

	s := fakeShell()
	s.tab = tabPrivate
	m := &s.private
	m.servers = []store.MediaServer{{ID: 1, Product: "emby", ServerName: "家庭库", Username: "demo"}}
	m.accountID = 1
	m.session = mediaserver.Session{
		Product:     mediaserver.ProductEmby,
		BaseURL:     srv.URL,
		UserID:      "u1",
		AccessToken: "tok",
		ServerID:    "srv1",
		ServerName:  "家庭库",
	}
	items := make([]mediaserver.Item, 24)
	for i := range items {
		items[i] = mediaserver.Item{ID: fmt.Sprintf("m%d", i+1), Name: fmt.Sprintf("电影 %d", i+1), Type: "Movie", Playable: true}
	}
	m.browse = []*mediaPage{{item: mediaserver.Item{Name: "家庭库"}}, {
		item:  mediaserver.Item{ID: "movies", Name: "电影"},
		items: items,
		next:  24,
	}}
	t.Cleanup(m.stop)

	tt := ui.NewTester(s.view, 1200, 800)
	tt.Frame()
	if tt.HasExactText("加载更多") {
		t.Fatal("media browse should not show a standing 加载更多 button")
	}
	select {
	case start := <-requested:
		if start != "24" {
			t.Fatalf("expected auto-load at StartIndex=24, got %q", start)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("short wide media grid did not auto-load the next page")
	}
	if !tt.HasText("正在加载更多…") {
		t.Fatal("auto-loading media page should show a subtle loading indicator")
	}
}

func mediaTestItemsJSON(kind, prefix string, n, total int) string {
	var b strings.Builder
	b.WriteString(`{"Items":[`)
	for i := range n {
		if i > 0 {
			b.WriteByte(',')
		}
		fmt.Fprintf(&b, `{"Id":"%s%d","Name":"%s %d","Type":"%s"}`, prefix, i+1, prefix, i+1, kind)
	}
	fmt.Fprintf(&b, `],"TotalRecordCount":%d}`, total)
	return b.String()
}

func newMediaBrowseTestShell(t *testing.T, baseURL string) (*shell, *mediaState) {
	t.Helper()
	s := fakeShell()
	s.tab = tabPrivate
	m := &s.private
	m.servers = []store.MediaServer{{ID: 1, Product: "emby", ServerName: "家庭库", Username: "demo"}}
	m.accountID = 1
	m.session = mediaserver.Session{
		Product:     mediaserver.ProductEmby,
		BaseURL:     baseURL,
		UserID:      "u1",
		AccessToken: "tok",
		ServerID:    "srv1",
		ServerName:  "家庭库",
	}
	t.Cleanup(m.stop)
	return s, m
}

func expectMediaRequest(t *testing.T, requested <-chan string, want string) {
	t.Helper()
	select {
	case got := <-requested:
		if got != want {
			t.Fatalf("StartIndex = %q, want %q", got, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for StartIndex=%q", want)
	}
}

func assertNoMediaRequest(t *testing.T, requested <-chan string) {
	t.Helper()
	select {
	case got := <-requested:
		t.Fatalf("unexpected automatic request with StartIndex=%q", got)
	case <-time.After(60 * time.Millisecond):
	}
}

// startBlockingMediaServer records StartIndex for UI-triggered loads and holds
// responses until context cancellation so tests can assert outgoing requests
// without racing against background updates.
func startBlockingMediaServer(t *testing.T) (*httptest.Server, <-chan string) {
	t.Helper()
	requested := make(chan string, 16)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requested <- r.URL.Query().Get("StartIndex")
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	return srv, requested
}

func TestMediaLibraryStopsAutoLoadOnFilteredPagesAndAllowsManualContinue(t *testing.T) {
	// Exercise real mediaserver.Children decoding when the server omits TotalRecordCount,
	// ignores StartIndex, and returns a full page of filtered-out items.
	filteredBody := mediaTestItemsJSON("Audio", "audio", 48, 0)
	dataSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(filteredBody))
	}))
	t.Cleanup(dataSrv.Close)

	dataSession := mediaserver.Session{
		Product:     mediaserver.ProductEmby,
		BaseURL:     dataSrv.URL,
		UserID:      "u1",
		AccessToken: "tok",
		ServerID:    "srv1",
		ServerName:  "家庭库",
	}
	page0, err := mediaserver.Children(context.Background(), dataSession, "mixed", mediaserver.SortName, 0, 48)
	if err != nil {
		t.Fatal(err)
	}
	if len(page0.Items) != 0 || page0.Next != 48 {
		t.Fatalf("unexpected filtered page0: items=%d next=%d", len(page0.Items), page0.Next)
	}

	uiSrv, requested := startBlockingMediaServer(t)
	s, m := newMediaBrowseTestShell(t, uiSrv.URL)
	p := &mediaPage{item: mediaserver.Item{ID: "mixed", Name: "杂项"}}
	p.applyPage(0, page0)
	if !p.pauseAuto || p.next != 48 {
		t.Fatalf("expected pauseAuto=true next=48, got pauseAuto=%t next=%d", p.pauseAuto, p.next)
	}
	m.browse = []*mediaPage{{item: mediaserver.Item{Name: "家庭库"}}, p}

	tt := ui.NewTester(s.view, 390, 844)
	for range 3 {
		s.refresh()
		tt.Frame()
	}
	assertNoMediaRequest(t, requested)
	if !tt.HasText("这一页没有可显示的内容") || !tt.HasExactText("继续加载") || tt.HasText("这里还没有内容") {
		t.Fatal("filtered first page should pause auto-load and offer manual continuation")
	}

	// User manually continues past the filtered page -> requests StartIndex=48.
	if err := tt.Click("继续加载"); err != nil {
		t.Fatal(err)
	}
	expectMediaRequest(t, requested, "48")
	if !tt.HasText("正在加载…") {
		t.Fatal("manual continue on empty page should show loading indicator")
	}
	m.stop()

	// A second filtered page keeps auto-load paused at next=96.
	page1, err := mediaserver.Children(context.Background(), dataSession, "mixed", mediaserver.SortName, 48, 48)
	if err != nil {
		t.Fatal(err)
	}
	p.applyPage(48, page1)
	if !p.pauseAuto || p.next != 96 {
		t.Fatalf("second filtered page should stay paused at next=96, got pauseAuto=%t next=%d", p.pauseAuto, p.next)
	}
	for range 3 {
		s.refresh()
		tt.Frame()
	}
	assertNoMediaRequest(t, requested)
	if !tt.HasExactText("继续加载") {
		t.Fatal("second filtered page should keep manual continuation visible")
	}

	// Once a manual continue lands on playable content, normal auto-pagination resumes.
	p.applyPage(96, mediaserver.Page{
		Items: []mediaserver.Item{{ID: "m97", Name: "第三页影片", Type: "Movie", Playable: true}},
		Next:  97,
	})
	if p.pauseAuto || p.next != 97 {
		t.Fatalf("playable page should resume auto-pagination, got pauseAuto=%t next=%d", p.pauseAuto, p.next)
	}
	s.refresh()
	tt.Frame()
	if !tt.HasText("第三页影片") || tt.HasExactText("继续加载") {
		t.Fatal("playable page should show items and clear manual continuation prompt")
	}
	expectMediaRequest(t, requested, "97")
}

func TestMediaLibraryStopsAutoLoadOnFilteredFollowupPage(t *testing.T) {
	uiSrv, requested := startBlockingMediaServer(t)
	s, m := newMediaBrowseTestShell(t, uiSrv.URL)
	items := make([]mediaserver.Item, 24)
	for i := range items {
		items[i] = mediaserver.Item{ID: fmt.Sprintf("m%d", i+1), Name: fmt.Sprintf("电影 %d", i+1), Type: "Movie", Playable: true}
	}
	p := &mediaPage{
		item:  mediaserver.Item{ID: "movies", Name: "电影"},
		items: items,
		next:  24,
	}
	p.applyPage(24, mediaserver.Page{Items: nil, Next: 72})
	if !p.pauseAuto || p.next != 72 || len(p.items) != 24 {
		t.Fatalf("filtered follow-up page state = (pause=%t next=%d items=%d)", p.pauseAuto, p.next, len(p.items))
	}
	m.browse = []*mediaPage{{item: mediaserver.Item{Name: "家庭库"}}, p}

	tt := ui.NewTester(s.view, 1200, 800)
	for range 3 {
		s.refresh()
		tt.Frame()
	}
	assertNoMediaRequest(t, requested)
	if !tt.HasText("电影 1") || !tt.HasText("这一页没有新的可显示内容") || !tt.HasExactText("继续加载") {
		t.Fatal("filtered follow-up page should keep existing items, stop auto-load, and show manual continue")
	}

	if err := tt.Click("继续加载"); err != nil {
		t.Fatal(err)
	}
	expectMediaRequest(t, requested, "72")
	if !tt.HasText("正在加载更多…") {
		t.Fatal("manual continue with existing items should show loading footer")
	}
}

func TestMediaLibraryDeduplicatesAndStopsAutoLoadOnRepeatedPages(t *testing.T) {
	uiSrv, requested := startBlockingMediaServer(t)
	s, m := newMediaBrowseTestShell(t, uiSrv.URL)
	items := make([]mediaserver.Item, 24)
	for i := range items {
		items[i] = mediaserver.Item{ID: fmt.Sprintf("m%d", i+1), Name: fmt.Sprintf("电影 %d", i+1), Type: "Movie", Playable: true}
	}
	p := &mediaPage{
		item:  mediaserver.Item{ID: "movies", Name: "电影"},
		items: items,
		next:  24,
	}

	// Server ignores StartIndex and repeats m1..m24 twice (48 items, no TotalRecordCount).
	repeated := make([]mediaserver.Item, 0, 48)
	repeated = append(repeated, items...)
	repeated = append(repeated, items...)
	p.applyPage(24, mediaserver.Page{Items: repeated, Next: 72})
	if !p.pauseAuto || p.next != 72 || len(p.items) != 24 {
		t.Fatalf("repeated page should deduplicate and pause: pause=%t next=%d len=%d", p.pauseAuto, p.next, len(p.items))
	}
	m.browse = []*mediaPage{{item: mediaserver.Item{Name: "家庭库"}}, p}

	tt := ui.NewTester(s.view, 1200, 800)
	for range 3 {
		s.refresh()
		tt.Frame()
	}
	assertNoMediaRequest(t, requested)
	if !tt.HasText("这一页没有新的可显示内容") || !tt.HasExactText("继续加载") {
		t.Fatal("duplicate-only page should pause auto-load and offer manual continuation")
	}

	// Partial duplicates plus a new item deduplicates within and across pages and resumes auto-load.
	p.applyPage(72, mediaserver.Page{
		Items: []mediaserver.Item{
			{ID: "m24", Name: "电影 24", Type: "Movie", Playable: true},
			{ID: "m25", Name: "新片 25", Type: "Movie", Playable: true},
			{ID: "m25", Name: "新片 25", Type: "Movie", Playable: true},
		},
		Next: 120,
	})
	if p.pauseAuto || len(p.items) != 25 || p.items[24].ID != "m25" || p.next != 120 {
		t.Fatalf("partial duplicate page did not append only unique new items: pause=%t len=%d next=%d", p.pauseAuto, len(p.items), p.next)
	}
	s.refresh()
	tt.Frame()
	expectMediaRequest(t, requested, "120")
}

func TestMediaLibrarySeasonStopsAutoLoadOnNonPlayablePages(t *testing.T) {
	uiSrv, requested := startBlockingMediaServer(t)
	s, m := newMediaBrowseTestShell(t, uiSrv.URL)
	p := &mediaPage{item: mediaserver.Item{ID: "season1", Name: "第一季", Type: "Season"}}
	p.applyPage(0, mediaserver.Page{
		Items: []mediaserver.Item{{ID: "dir1", Name: "花絮目录", Type: "Folder", Folder: true}},
		Next:  48,
	})
	if !p.pauseAuto || p.hasVisibleItems() {
		t.Fatalf("season page with only non-playable entries should pause: pause=%t visible=%t", p.pauseAuto, p.hasVisibleItems())
	}
	m.browse = []*mediaPage{{item: mediaserver.Item{Name: "家庭库"}}, p}

	tt := ui.NewTester(s.view, 390, 844)
	for range 3 {
		s.refresh()
		tt.Frame()
	}
	assertNoMediaRequest(t, requested)
	if !tt.HasText("这一页没有可显示的内容") || !tt.HasExactText("继续加载") {
		t.Fatal("season page with only non-playable entries should pause auto-load and offer manual continue")
	}
}

func TestMediaLibraryRetryPreservesNextIndexOnFailure(t *testing.T) {
	uiSrv, requested := startBlockingMediaServer(t)
	s, m := newMediaBrowseTestShell(t, uiSrv.URL)
	items := make([]mediaserver.Item, 24)
	for i := range items {
		items[i] = mediaserver.Item{ID: fmt.Sprintf("m%d", i+1), Name: fmt.Sprintf("电影 %d", i+1), Type: "Movie", Playable: true}
	}
	p := &mediaPage{
		item:      mediaserver.Item{ID: "movies", Name: "电影"},
		items:     items,
		next:      72,
		pauseAuto: true,
	}
	m.err = "upstream down"
	m.browse = []*mediaPage{{item: mediaserver.Item{Name: "家庭库"}}, p}

	tt := ui.NewTester(s.view, 1200, 800)
	for range 2 {
		s.refresh()
		tt.Frame()
	}
	assertNoMediaRequest(t, requested)
	if !tt.HasExactText("重试") || tt.HasExactText("继续加载") {
		t.Fatal("failed manual continue should show 重试 instead of 继续加载")
	}

	if err := tt.Click("重试"); err != nil {
		t.Fatal(err)
	}
	expectMediaRequest(t, requested, "72")
}

func TestComposeMediaAddress(t *testing.T) {
	for _, tc := range []struct {
		address, port string
		https         bool
		want          string
		wantErr       bool
	}{
		{"example.com", "443", true, "https://example.com:443", false},
		{"example.com", "8096", false, "http://example.com:8096", false},
		{"example.com", "", true, "https://example.com", false},
		{"https://example.com:8096", "443", false, "https://example.com:443", false},
		{"example.com", "0", true, "", true},
		{"example.com", "65536", true, "", true},
		{"example.com", "abc", true, "", true},
		{"example.com:99999", "", true, "", true},
	} {
		got, err := composeMediaAddress(tc.address, tc.port, tc.https)
		if tc.wantErr {
			if err == nil {
				t.Errorf("composeMediaAddress(%q, %q) = %q, want error", tc.address, tc.port, got)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("composeMediaAddress(%q, %q, %v) = %q, %v; want %q", tc.address, tc.port, tc.https, got, err, tc.want)
		}
	}
}
