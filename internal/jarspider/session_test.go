package jarspider

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/egoist/mygo/native"
)

type fakeBridge struct {
	created                           []string
	createErr                         error
	destroyed                         chan string
	createGate, callGate, destroyGate chan struct{}
	entered                           chan string
	reply                             func(string, string) (string, error)
	calls                             []string
}

func (f *fakeBridge) Create(jarPath, apiClass, ext string) (string, error) {
	f.created = append(f.created, jarPath+"|"+apiClass+"|"+ext)
	if f.createGate != nil {
		f.entered <- "create"
		<-f.createGate
	}
	return "h1", f.createErr
}

func (f *fakeBridge) Call(handle, method, argsJSON string) (string, error) {
	f.calls = append(f.calls, method+" "+argsJSON)
	if f.callGate != nil {
		f.entered <- method
		<-f.callGate
	}
	if f.reply != nil {
		return f.reply(method, argsJSON)
	}
	switch method {
	case "home":
		return `{"class":[{"type_id":"1","type_name":"电影"}],"list":[{"vod_id":"9","vod_name":"示例片","vod_pic":"https://example.com/p.jpg"}]}`, nil
	case "category", "search":
		return `{"list":[{"vod_id":"9","vod_name":"示例片"}],"pagecount":3}`, nil
	case "detail":
		return `{"list":[{"vod_name":"示例片","vod_pic":"https://127.0.0.1/cover","vod_play_from":"线路A","vod_play_url":"第1集$https://example.com/1.m3u8#第2集$https://example.com/2.m3u8"}]}`, nil
	case "player":
		return `{"parse":0,"url":"https://example.com/1.m3u8","header":{"User-Agent":"UA"}}`, nil
	}
	return "", errors.New("unknown method")
}

func (f *fakeBridge) Destroy(handle string) error {
	f.destroyed <- handle
	if f.destroyGate != nil {
		<-f.destroyGate
	}
	return nil
}

func newFake() *fakeBridge {
	return &fakeBridge{entered: make(chan string, 2), destroyed: make(chan string, 2)}
}
func (f *fakeBridge) factory() (Bridge, error) { return f, nil }

func await[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(time.Second):
		t.Fatal("timed out")
	}
	panic("unreachable")
}

func TestSessionFlow(t *testing.T) {
	fake := newFake()
	assets := cacheAssets(t)
	data := cacheFixture(t, 3)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(data) }))
	defer srv.Close()
	site := config.Site{Key: "k", API: "csp_XPath;v1", Kind: config.KindCSP, Jar: srv.URL + "/demo.jar", Ext: "ext-value", Flags: []string{"vip"}}
	old := newBridge
	newBridge = fake.factory
	defer func() { newBridge = old }()
	ctx := t.Context()
	digest, err := Prepare(ctx, site.Jar, assets)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := OpenContent(ctx, site, assets); !errors.Is(err, ErrUntrusted) || len(fake.created) != 0 {
		t.Fatalf("unexpected untrusted open: %v", err)
	}
	if err := Trust(site.Jar, digest, assets); err != nil {
		t.Fatal(err)
	}
	sess, cats, err := Open(ctx, site, assets)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer sess.Close()
	if len(cats) != 1 || cats[0].Name != "电影" {
		t.Fatalf("cats = %+v", cats)
	}
	if len(fake.created) != 1 || !strings.Contains(fake.created[0], `|{"api":"XPath","key":"k"}|ext-value`) {
		t.Fatalf("created = %v", fake.created)
	}
	home, err := sess.Home(ctx)
	if err != nil || len(home.Videos) != 1 || home.Videos[0].Pic != "jar+https://example.com/p.jpg" {
		t.Fatalf("Home = %+v, %v", home, err)
	}
	page, err := sess.Category(ctx, "1", 2)
	if err != nil || len(page.Videos) != 1 || !page.HasNext {
		t.Fatalf("Category = %+v, %v", page, err)
	}
	detail, err := sess.Detail(ctx, "9")
	if err != nil || detail.Pic != "" || len(detail.Sources) != 1 || len(detail.Sources[0].Episodes) != 2 {
		t.Fatalf("Detail = %+v, %v", detail, err)
	}
	play, err := sess.Play(ctx, "线路A", detail.Sources[0].Episodes[0])
	if err != nil || play.URL != "https://example.com/1.m3u8" || play.Headers["User-Agent"] != "UA" {
		t.Fatalf("Play = %+v, %v", play, err)
	}
	if !strings.Contains(fake.calls[len(fake.calls)-1], `"vipFlags":["vip"]`) {
		t.Fatal(fake.calls)
	}
	sess.Close()
	if await(t, fake.destroyed) != "h1" {
		t.Fatal("wrong handle")
	}
	n := len(fake.calls)
	content, err := OpenContent(ctx, site, assets)
	if err != nil {
		t.Fatal(err)
	}
	defer content.Close()
	if len(fake.calls) != n {
		t.Fatal("content open requested home")
	}
}

func TestSessionSearchOnlyAndHomeVideo(t *testing.T) {
	fake := newFake()
	fake.reply = func(method, args string) (string, error) {
		switch method {
		case "search":
			if strings.Contains(args, `"quick":false`) {
				return `{"list":[]}`, nil
			}
		case "home":
			return `{"class":[]}`, nil
		case "homeVideo":
			if args != "{}" {
				return "", errors.New("wrong args")
			}
		default:
			return "", errors.New("unexpected call")
		}
		return `{"list":[{"vod_id":3,"vod_name":"片名"}]}`, nil
	}
	ctx := t.Context()
	s, err := start(ctx, config.Site{}, "fixture", fake.factory)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	page, err := s.Search(ctx, "片", 1)
	if err != nil || len(page.Videos) != 1 || len(fake.calls) != 2 || !strings.HasPrefix(fake.calls[0], "search ") {
		t.Fatalf("%+v %v %v", page, err, fake.calls)
	}
	if _, err = s.Search(ctx, "片", 2); err != nil || len(fake.calls) != 3 || !strings.Contains(fake.calls[2], `"pg":"2"`) {
		t.Fatal(fake.calls)
	}
	if _, _, err := s.loadHome(ctx); err != nil {
		t.Fatal(err)
	}
	page, err = s.Home(ctx)
	if err != nil || len(page.Videos) != 1 {
		t.Fatalf("homeVideo: %+v %v", page, err)
	}
}

func TestSessionCanceledCreateDestroysLateHandle(t *testing.T) {
	fake := newFake()
	fake.createGate = make(chan struct{})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := start(ctx, config.Site{}, "fixture", fake.factory); done <- err }()
	await(t, fake.entered)
	cancel()
	if !errors.Is(await(t, done), context.Canceled) {
		t.Fatal("create ignored cancellation")
	}
	close(fake.createGate)
	if await(t, fake.destroyed) != "h1" {
		t.Fatal("missing destroy")
	}
}

func TestSessionCanceledCallDoesNotRaceDestroy(t *testing.T) {
	fake := newFake()
	fake.callGate = make(chan struct{})
	fake.destroyGate = make(chan struct{})
	defer close(fake.destroyGate)
	s, err := start(t.Context(), config.Site{}, "fixture", fake.factory)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { _, err := s.Detail(ctx, "v"); done <- err }()
	await(t, fake.entered)
	cancel()
	if !errors.Is(await(t, done), context.Canceled) {
		t.Fatal("call ignored cancellation")
	}
	short, stop := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer stop()
	if _, err := s.Detail(short, "next"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	go func() { s.Close(); s.Close(); done <- nil }()
	await(t, done)
	select {
	case <-fake.destroyed:
		t.Fatal("concurrent destroy")
	default:
	}
	close(fake.callGate)
	await(t, fake.destroyed)
	if len(fake.calls) != 1 {
		t.Fatal(fake.calls)
	}
	if _, err := s.Detail(t.Context(), "closed"); err == nil {
		t.Fatal("call on closed session")
	}
}

func TestSessionProxyWire(t *testing.T) {
	fake := newFake()
	fake.reply = func(method, args string) (string, error) {
		if method == "player" {
			return `{"url":"proxy://do=play"}`, nil
		}
		switch {
		case strings.Contains(args, `"do":"large"`):
			return `{"status":200,"body":"` + base64.StdEncoding.EncodeToString(make([]byte, 8<<20+1)) + `"}`, nil
		case strings.Contains(args, `"do":"bad"`):
			return `{"status":200,"body":"!!"}`, nil
		case method == "proxy" && args == `{"headers":{"Range":"bytes=0-1"},"params":{"do":"play"}}`:
			return `{"status":206,"mime":"video/mp2t","body":"AP8=","headers":{"Content-Range":"bytes 0-1/2"}}`, nil
		}
		return "", errors.New("private fixture")
	}
	s, err := start(t.Context(), config.Site{}, "fixture", fake.factory)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	play, err := s.Play(t.Context(), "line", catalog.Episode{ID: "1"})
	if err != nil || play.Spider != s {
		t.Fatal(err)
	}
	res, err := play.Spider.Proxy(t.Context(), map[string]string{"do": "play"}, map[string]string{"Range": "bytes=0-1"})
	if err != nil || res.Status != 206 || string(res.Body) != "\x00\xff" || res.Mime != "video/mp2t" {
		t.Fatal(res, err)
	}
	for _, op := range []string{"large", "bad", "error"} {
		if _, err := s.Proxy(t.Context(), map[string]string{"do": op}, map[string]string{}); err == nil || strings.Contains(err.Error(), "private") {
			t.Fatal(op, err)
		}
	}
}

func TestSessionBlockedDestroyKeepsWorkerBound(t *testing.T) {
	gate := make(chan struct{})
	defer close(gate)
	for range cap(nativeSlots) {
		fake := newFake()
		fake.destroyGate = gate
		s, err := start(t.Context(), config.Site{}, "fixture", fake.factory)
		if err != nil {
			t.Fatal(err)
		}
		s.Close()
		await(t, fake.destroyed)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	fake := newFake()
	if s, err := start(ctx, config.Site{}, "fixture", fake.factory); s != nil || !errors.Is(err, context.DeadlineExceeded) || len(fake.created) > 0 {
		t.Fatal("native worker budget exceeded", err)
	}
}

func TestSessionNativeLibraryFailure(t *testing.T) {
	const msg = "蜘蛛原生库加载失败"
	f := newFake()
	f.createErr = &native.Error{Domain: "java.lang.IllegalStateException", Message: msg}
	if f.createErr.Error() != msg {
		t.Fatal("MyGo changed the host message format")
	}
	_, err := start(t.Context(), config.Site{}, "fixture", f.factory)
	if !errors.Is(err, ErrNativeLibrary) || !errors.Is(err, ErrUnsupportedSpider) {
		t.Fatalf("unexpected native library classification: %v", err)
	}
	for _, text := range []string{"private: " + msg, msg + " private", "java.lang.UnsatisfiedLinkError"} {
		got := bridgeError("创建蜘蛛", &native.Error{Message: text})
		if got.Error() != "jarspider: 创建蜘蛛 失败" || errors.Is(got, ErrUnsupportedSpider) {
			t.Fatal("accepted untrusted exception text")
		}
	}
}

func TestSessionNativeFailureClassification(t *testing.T) {
	f := newFake()
	f.createErr = errors.New("蜘蛛类或依赖缺失")
	if _, err := start(t.Context(), config.Site{}, "fixture", f.factory); !errors.Is(err, ErrUnsupportedSpider) || errors.Is(err, ErrNativeLibrary) {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		msg  string
		want error
	}{
		{"蜘蛛原生库加载失败", ErrNativeLibrary},
		{"蜘蛛调用超时", context.DeadlineExceeded}, {"蜘蛛代理响应格式错误", ErrInvalidResponse},
		{"蜘蛛网络请求失败或被策略拒绝", nil}, {"蜘蛛调用超时 private", nil},
	} {
		b := newFake()
		b.reply = func(string, string) (string, error) { return "private", errors.New(tc.msg) }
		s, err := start(t.Context(), config.Site{}, "fixture", b.factory)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := s.call(t.Context(), "detail", nil)
		s.Close()
		if raw != "" || err == nil || strings.Contains(err.Error(), "private") || (tc.want != nil && !errors.Is(err, tc.want)) {
			t.Fatal(tc.msg, err)
		}
		if strings.Contains(tc.msg, "private") && errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("non-exact message accepted")
		}
		if strings.Contains(tc.msg, "网络") && err.Error() != tc.msg {
			t.Fatal(err)
		}
	}
}

func TestSessionPosterSources(t *testing.T) {
	fake := newFake()
	fake.reply = func(method, args string) (string, error) {
		return `{"list":[{"vod_id":"1","vod_pic":"https://example.com/p.jpg?w=128","vod_play_url":"ep$id"},{"vod_id":"2","vod_pic":"http://example.com/p.jpg"},{"vod_id":"3","vod_pic":"https://127.0.0.1/p.jpg"},{"vod_id":"4","vod_pic":"jar+https://example.com/p.jpg"},{"vod_id":"5","vod_pic":"https://user@example.com/p.jpg"},{"vod_id":"6","vod_pic":"https://example.com/p.jpg|Cookie=fixture"}]}`, nil
	}
	s, err := start(t.Context(), config.Site{}, "fixture", fake.factory)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const want = "jar+https://example.com/p.jpg?w=128"
	page, err := s.Search(t.Context(), "片", 1)
	if err != nil || len(page.Videos) != 6 || page.Videos[0].Pic != want || page.Videos[1].Pic != "jar+http://example.com/p.jpg" {
		t.Fatalf("search poster missing: %+v %v", page, err)
	}
	for _, v := range page.Videos[2:] {
		if v.Pic != "" {
			t.Errorf("unsafe poster accepted for %s", v.ID)
		}
	}
	detail, err := s.Detail(t.Context(), "1")
	if err != nil || detail.Pic != want {
		t.Fatalf("detail poster missing: %v", err)
	}
}
