package main

import (
	"context"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/videoplayer"

	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/config"
	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/playback"
	"github.com/arixbit/xiaomu-mobile/internal/proxy"
)

func TestEpisodeRequestCarriesJarAssets(t *testing.T) {
	dir := t.TempDir()
	svc := app.NewService(&app.App{Dir: dir})
	wantAssets := filepath.Join(dir, "assets")
	if svc.JarAssets() != wantAssets {
		t.Fatalf("JarAssets = %q, want %q", svc.JarAssets(), wantAssets)
	}
	parsers := []config.Parser{{Name: "p1", URL: "https://example.com/p"}}
	s := &shell{svc: svc}
	for _, kind := range []config.Kind{config.KindCSP, config.KindJSON} {
		p := &playerState{
			sources: []detailSource{{
				configID: 7,
				videoID:  "vid-1",
				entry: library.Entry{
					Site:   config.Site{Key: "site-a", Kind: kind, Jar: "https://example.com/demo.jar"},
					Config: &config.Config{Parsers: parsers},
				},
			}},
			detail: catalog.Detail{Sources: []catalog.Source{{Name: "线路一"}}},
		}
		ep := catalog.Episode{Name: "第1集", ID: "ep-1"}
		req, vid := s.episodeRequest(p, ep)
		if req.Assets != wantAssets || req.ConfigID != 7 || req.Line != "线路一" ||
			req.Episode != ep || req.Entry.Site.Kind != kind || len(req.Parsers) != 1 || vid != "vid-1" {
			t.Fatalf("kind %q: req = %+v, vid = %q", kind, req, vid)
		}
	}
	reqNilSvc, _ := (&shell{}).episodeRequest(&playerState{}, catalog.Episode{ID: "ep"})
	if reqNilSvc.Assets != "" {
		t.Fatalf("nil service Assets = %q", reqNilSvc.Assets)
	}
}

type fakeProxySpider struct {
	closed atomic.Int32
}

func (f *fakeProxySpider) Proxy(context.Context, map[string]string, map[string]string) (proxy.SpiderResponse, error) {
	return proxy.SpiderResponse{Status: 200, Mime: "application/octet-stream", Body: []byte("ok")}, nil
}

func (f *fakeProxySpider) Close() { f.closed.Add(1) }

func openTestJarPlayback(t *testing.T, svc *playback.Service) (*playback.Opened, *fakeProxySpider) {
	t.Helper()
	sp := &fakeProxySpider{}
	opened, err := svc.Open(t.Context(), catalog.Playback{
		URL:    "proxy://do=test",
		Jar:    true,
		Spider: sp,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return opened, sp
}

type testSystemEngine struct {
	*testVideoEngine
}

func (*testSystemEngine) isSystemVideo() bool { return true }

func TestPlayerStartupFailureClosesOpenedAndKeepsSystemFallbackSession(t *testing.T) {
	prevOpen, prevFallback := openPlayerVideo, openFallbackVideo
	t.Cleanup(func() {
		openPlayerVideo = prevOpen
		openFallbackVideo = prevFallback
	})

	pb := playback.New(nil, "")
	t.Cleanup(func() { _ = pb.Close() })

	// 1. Immediate startup failure (win == nil): must close opened and release JAR spider.
	{
		opened, sp := openTestJarPlayback(t, pb)
		p := &playerState{}
		s := &shell{player: p}
		if s.applyOpenedEpisode(p, opened, 0) {
			t.Fatal("nil window must fail startup")
		}
		if p.opened != nil || p.openErr == "" || sp.closed.Load() != 1 {
			t.Fatalf("nil window leaked opened: opened=%v err=%q closed=%d", p.opened, p.openErr, sp.closed.Load())
		}
	}

	// 2. Immediate startup failure (openVideo returns error): must close opened and release JAR spider.
	{
		openPlayerVideo = func(*mygo.Window, string, bool, bool, decodeMode) (videoEngine, error) {
			return nil, errors.ErrUnsupported
		}
		opened, sp := openTestJarPlayback(t, pb)
		p := &playerState{}
		s := &shell{win: &mygo.Window{}, player: p}
		if s.applyOpenedEpisode(p, opened, 0) {
			t.Fatal("openVideo failure must fail startup")
		}
		if p.opened != nil || p.openErr == "" || sp.closed.Load() != 1 {
			t.Fatalf("openVideo failure leaked opened: opened=%v err=%q closed=%d", p.opened, p.openErr, sp.closed.Load())
		}
	}

	// 3. Immediate startup failure (background separate-layer PiP resigned): must close opened.
	{
		opened, sp := openTestJarPlayback(t, pb)
		p := &playerState{}
		s := &shell{win: &mygo.Window{}, player: p, pip: pictureInPicture{separateLayer: true, resigned: true}}
		if s.applyOpenedEpisode(p, opened, 0) {
			t.Fatal("resigned separate layer must fail startup")
		}
		if p.opened != nil || p.openErr == "" || sp.closed.Load() != 1 {
			t.Fatalf("resigned PiP leaked opened: opened=%v err=%q closed=%d", p.opened, p.openErr, sp.closed.Load())
		}
	}

	// 4. Primary engine fails before Ready, system fallback SUCCEEDS (keeping opened alive),
	// then fallback system engine fails asynchronously before Ready (releasing engine and opened).
	{
		primary := &testVideoEngine{}
		fallback := &testSystemEngine{testVideoEngine: &testVideoEngine{}}
		openPlayerVideo = func(*mygo.Window, string, bool, bool, decodeMode) (videoEngine, error) {
			return primary, nil
		}
		var fallbackCalls int
		var fallbackURL string
		var closedBeforeFallback int32
		opened, sp := openTestJarPlayback(t, pb)
		openFallbackVideo = func(_ *mygo.Window, url string, _ bool) (videoEngine, error) {
			fallbackCalls++
			fallbackURL = url
			closedBeforeFallback = sp.closed.Load()
			return fallback, nil
		}
		p := &playerState{releaseAwake: func() {}}
		s := &shell{win: &mygo.Window{}, player: p}
		if !s.applyOpenedEpisode(p, opened, 0) {
			t.Fatal("primary startup should succeed")
		}
		if p.opened != opened || sp.closed.Load() != 0 {
			t.Fatal("opened closed prematurely after primary start")
		}
		primary.notify(videoplayer.State{Error: "demuxer error"})
		if !primary.closed || p.player != fallback || p.opened != opened ||
			fallbackURL != opened.URL || closedBeforeFallback != 0 || sp.closed.Load() != 0 {
			t.Fatalf("fallback lost session: primaryClosed=%v player=%v opened=%v closedBefore=%d closedNow=%d",
				primary.closed, p.player == fallback, p.opened == opened, closedBeforeFallback, sp.closed.Load())
		}
		// Fallback system player errors asynchronously before Ready: must destroy engine and close opened, no 2nd fallback.
		fallback.notify(videoplayer.State{Error: "system player failed"})
		if !fallback.closed || p.player != nil || p.opened != nil || p.vp.Error == "" || sp.closed.Load() != 1 || fallbackCalls != 1 {
			t.Fatalf("system fallback async error leaked resources: closed=%v player=%v opened=%v sp=%d calls=%d",
				fallback.closed, p.player, p.opened, sp.closed.Load(), fallbackCalls)
		}
	}

	// 5. Direct system player created successfully, then errors asynchronously before Ready:
	// must destroy engine and close opened immediately.
	{
		sys := &testSystemEngine{testVideoEngine: &testVideoEngine{}}
		openPlayerVideo = func(*mygo.Window, string, bool, bool, decodeMode) (videoEngine, error) {
			return sys, nil
		}
		opened, sp := openTestJarPlayback(t, pb)
		p := &playerState{releaseAwake: func() {}}
		s := &shell{win: &mygo.Window{}, player: p}
		if !s.applyOpenedEpisode(p, opened, 0) {
			t.Fatal("system startup should succeed")
		}
		sys.notify(videoplayer.State{Error: "media error"})
		if !sys.closed || p.player != nil || p.opened != nil || p.vp.Error == "" || sp.closed.Load() != 1 {
			t.Fatalf("direct system async error leaked resources: closed=%v player=%v opened=%v sp=%d",
				sys.closed, p.player, p.opened, sp.closed.Load())
		}
	}

	// 6. Primary engine fails before Ready and system fallback ALSO FAILS:
	// opened MUST be closed immediately since no engine remains.
	{
		primary := &testVideoEngine{}
		openPlayerVideo = func(*mygo.Window, string, bool, bool, decodeMode) (videoEngine, error) {
			return primary, nil
		}
		openFallbackVideo = func(*mygo.Window, string, bool) (videoEngine, error) {
			return nil, errors.New("system player failed")
		}
		opened, sp := openTestJarPlayback(t, pb)
		p := &playerState{releaseAwake: func() {}}
		s := &shell{win: &mygo.Window{}, player: p}
		if !s.applyOpenedEpisode(p, opened, 0) {
			t.Fatal("primary startup should succeed")
		}
		primary.notify(videoplayer.State{Error: "demuxer error"})
		if !primary.closed || p.player != nil || p.opened != nil || p.vp.Error == "" || sp.closed.Load() != 1 {
			t.Fatalf("failed fallback leaked opened: primaryClosed=%v player=%v opened=%v err=%q closed=%d",
				primary.closed, p.player, p.opened, p.vp.Error, sp.closed.Load())
		}
	}

	// 7. Primary engine fails before Ready while playback is inactive (e.g. background/PiP suspended):
	// cannot fall back to system player, so engine and opened session must still be released.
	{
		primary := &testVideoEngine{}
		openPlayerVideo = func(*mygo.Window, string, bool, bool, decodeMode) (videoEngine, error) {
			return primary, nil
		}
		var fallbackCalled bool
		openFallbackVideo = func(*mygo.Window, string, bool) (videoEngine, error) {
			fallbackCalled = true
			return nil, errors.New("unexpected fallback")
		}
		opened, sp := openTestJarPlayback(t, pb)
		p := &playerState{releaseAwake: func() {}}
		s := &shell{win: &mygo.Window{}, player: p, playbackInactive: true}
		if !s.applyOpenedEpisode(p, opened, 0) {
			t.Fatal("primary startup should succeed")
		}
		primary.notify(videoplayer.State{Error: "demuxer error"})
		if fallbackCalled || !primary.closed || p.player != nil || p.opened != nil || p.vp.Error == "" || sp.closed.Load() != 1 {
			t.Fatalf("inactive primary failure leaked resources: fallback=%v closed=%v player=%v opened=%v err=%q sp=%d",
				fallbackCalled, primary.closed, p.player, p.opened, p.vp.Error, sp.closed.Load())
		}
	}
}
