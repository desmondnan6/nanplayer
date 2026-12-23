package main

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
	"github.com/arixbit/xiaomu-mobile/quarklogin"
)

func TestQuarkLoginFailureText(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{context.Canceled, "已取消登录"},
		{quarklogin.ErrWindow, "登录窗口未能返回授权，请重新打开"},
		{&pan.AuthRequiredError{Provider: pan.ProviderQuark, Reason: "private"}, "夸克网盘未接受本次授权，请等官网显示网盘文件后再确认"},
		{context.DeadlineExceeded, "夸克登录或验证超时，请重试"},
		{&json.SyntaxError{}, "夸克网盘返回的账号信息无法识别，未保存授权"},
		{errors.New("private"), "无法连接夸克网盘验证账号，请检查网络后重试"},
	} {
		if got := quarkLoginFailure(tc.err); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestQuarkLoginFromPlayer(t *testing.T) {
	old := quarkWebLogin
	original := pan.DefaultCredentials()
	t.Cleanup(func() { quarkWebLogin = old; pan.SetDefaultCredentials(original) })
	for _, tc := range []struct {
		name          string
		loginErr      error
		switchEpisode bool
		stillInactive bool
	}{
		{name: "authorized"},
		{name: "cancel", loginErr: context.Canceled},
		{name: "invalid", loginErr: errors.New("private error")},
		{name: "episode changed", switchEpisode: true},
		{name: "still in background", stillInactive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pan.SetDefaultCredentials(pan.Credentials{})
			st := secrets.NewMemory()
			s := fakeShell()
			s.svc = app.NewService(&app.App{Secrets: st})
			p := &playerState{epIdx: 1, lineIdx: 1}
			s.player = p
			p.detail.Sources = []catalog.Source{{}, {Name: "示例", Episodes: []catalog.Episode{
				{ID: "first"}, {ID: "selected"},
			}}}
			ctx := p.beginPlayerRequest()
			defer p.cancel()
			release := make(chan struct{})
			quarkWebLogin = func(context.Context) (string, error) {
				<-release
				return "session=example", tc.loginErr
			}
			p.opening = false
			p.openFailed(&pan.AuthRequiredError{Provider: pan.ProviderQuark})
			var resumed string
			tt := ui.NewTester(func() {
				s.changed = ui.NewSignal(struct{}{})
				ui.Dynamic(func() {
					s.changed.Get()
					s.quarkLoginButton(p, func() {
						if ep, ok := p.currentEpisode(); ok {
							resumed = ep.ID
						}
					})
				})
			}, 390, 220)
			if err := tt.Click("登录夸克"); err != nil {
				close(release)
				t.Fatal(err)
			}
			// Opening and closing the Android login Activity pauses the player.
			s.setPlaybackInactive(true)
			if !tc.stillInactive {
				s.setPlaybackInactive(false)
			}
			if tc.switchEpisode {
				p.epIdx = 0
				p.beginPlayerRequest()
				defer p.cancel()
			}
			close(release)
			waitForDriveWrite(t, s, tt)
			authorized := tc.loginErr == nil && !tc.switchEpisode
			want := authorized && !tc.stillInactive
			if want && p.backgroundPaused {
				t.Fatal("the authorized episode will still open paused after login")
			}
			if want != (resumed == "selected") || (!want && resumed != "") ||
				authorized != s.svc.PanProviders()[0].LoggedIn || ctx.Err() != nil && want {
				t.Fatalf("resumed = %q, authorized = %v", resumed, s.svc.PanProviders()[0].LoggedIn)
			}
			if p.openErr == "private error" {
				t.Fatal("displayed raw login error")
			}
		})
	}
}

func TestQuarkLoginSettingsAndPlayerEntry(t *testing.T) {
	prev, creds := quarkWebLogin, pan.DefaultCredentials()
	t.Cleanup(func() { quarkWebLogin = prev; pan.SetDefaultCredentials(creds) })
	s := fakeShell()
	s.svc = app.NewService(&app.App{Secrets: secrets.NewMemory()})
	s.serversRead, s.tab, s.settings.panOpen = true, tabSettings, true
	s.settings.pan, s.settings.sheet = s.svc.PanProviders(), setSheetPanLogin
	quarkWebLogin = func(context.Context) (string, error) { return "session=example", nil }
	tt := ui.NewTester(s.view, 390, 844)
	if !tt.HasText("登录夸克") || tt.HasText("保存授权") {
		t.Fatal("Quark should default to the in-app sign-in")
	}
	if err := tt.Click("手动填写 Cookie"); err != nil || !tt.HasText("保存授权") {
		t.Fatal("lost manual credential fallback")
	}
	tt.Key(0, ui.KeyBack)
	if err := tt.Click("添加授权"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("登录夸克"); err != nil {
		t.Fatal(err)
	}
	waitForDriveWrite(t, s, tt)
	if s.settings.sheet != setSheetNone || !tt.HasText("移除授权") || !pan.DefaultCredentials().Has(pan.ProviderQuark) {
		t.Fatal("verified session was not applied to the player and drive list")
	}

	p := &playerState{}
	s.player = p
	p.beginPlayerRequest()
	defer p.cancel()
	p.opening = false
	for _, provider := range []pan.Provider{pan.ProviderQuark, pan.ProviderUC} {
		p.openFailed(&pan.AuthRequiredError{Provider: provider})
		stage := ui.NewTester(func() { s.playerStageNotice(p) }, 390, 220)
		if stage.HasText("登录夸克") != (provider == pan.ProviderQuark) || stage.HasText("重试") != (provider == pan.ProviderUC) {
			t.Fatalf("wrong login action for %v", provider)
		}
	}
}

func stubPanAuth(t *testing.T, fn func(context.Context, *app.Service, pan.Provider) error) {
	t.Helper()
	prev := confirmPanAuth
	if fn == nil {
		fn = func(context.Context, *app.Service, pan.Provider) error { return nil }
	}
	confirmPanAuth = fn
	t.Cleanup(func() { confirmPanAuth = prev })
}

func waitForDriveWrite(t *testing.T, s *shell, tt *ui.Tester) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for s.settings.panWrite != nil && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
		tt.Frame()
	}
	if s.settings.panWrite != nil {
		t.Fatal("credential write did not complete")
	}
}

func TestManualDriveAuthorization(t *testing.T) {
	t.Cleanup(func() { pan.SetDefaultCredentials(pan.Credentials{}) })
	stubPanAuth(t, nil)
	for _, tc := range []struct {
		provider   pan.Provider
		key, value string
	}{
		{pan.ProviderQuark, "pan.quark.cookie", "session=example"},
		{pan.ProviderUC, "pan.uc.cookie", "session=example; flag=1"},
		{pan.ProviderAli, "pan.ali.refresh_token", "example-refresh-token"},
		{pan.ProviderBaidu, "pan.baidu.cookie", "session=example"},
	} {
		t.Run(string(tc.provider), func(t *testing.T) {
			st := secrets.NewMemory()
			s := fakeShell()
			s.svc = app.NewService(&app.App{Secrets: st})
			s.serversRead, s.settings.panOpen, s.tab = true, true, tabSettings
			s.settings.pan = []app.PanProviderState{{Provider: tc.provider, Label: tc.provider.Label()}}
			tt := ui.NewTester(s.view, 390, 844)
			if err := tt.Click("添加授权"); err != nil {
				t.Fatal(err)
			}
			tt.SetClipboard(tc.value)
			if err := tt.Click("从剪贴板粘贴"); err != nil {
				t.Fatal(err)
			}
			if err := tt.Click("保存授权"); err != nil {
				t.Fatal(err)
			}
			waitForDriveWrite(t, s, tt)
			if !tt.HasText("已添加授权") || s.settings.sheet != setSheetNone || s.settings.panCredential != "" {
				t.Fatal("save did not clear the form and refresh the drive list")
			}
			if got, ok, err := st.Get(tc.key); err != nil || !ok || got != tc.value {
				t.Fatal("credential missing under provider key")
			}
			if err := tt.Click("移除授权"); err != nil {
				t.Fatal(err)
			}
			waitForDriveWrite(t, s, tt)
			if _, found, err := st.Get(tc.key); err != nil || found {
				t.Fatal("removed credential still present")
			}
		})
	}
}

func TestDriveAuthorizationReturnCancelAndFailure(t *testing.T) {
	var checks int
	stubPanAuth(t, func(context.Context, *app.Service, pan.Provider) error {
		checks++
		return nil
	})
	s := fakeShell()
	s.svc = app.NewService(&app.App{Secrets: secrets.Unavailable{}})
	s.settings.pan = s.svc.PanProviders()
	s.settings.panOpen, s.settings.sheet = true, setSheetPanLogin
	var opened string
	var openErr error
	tt := ui.NewTester(func() {
		s.changed = ui.NewSignal(struct{}{})
		ui.Dynamic(func() {
			s.changed.Get()
			s.panLoginSheet(func(url string) error {
				opened = url
				return openErr
			})
		})
	}, 390, 844)
	for _, err := range []error{errors.New("no browser"), nil} {
		openErr = err
		if err := tt.Click("打开官方登录页"); err != nil {
			t.Fatal(err)
		}
		if opened != pan.ProviderQuark.LoginURL() || s.settings.sheet != setSheetPanLogin ||
			tt.HasText("无法打开登录页，请稍后重试") != (openErr != nil) {
			t.Fatal("browser handoff lost the form or the browser error")
		}
	}
	if err := tt.Click("保存授权"); err != nil || !tt.HasText("请先填写授权凭证") {
		t.Fatal("missing empty-input feedback")
	}
	if err := tt.Click("授权凭证"); err != nil {
		t.Fatal(err)
	}
	tt.Type("example=only")
	if err := tt.Click("保存授权"); err != nil {
		t.Fatal(err)
	}
	waitForDriveWrite(t, s, tt)
	if checks != 0 || !tt.HasText("无法保存授权，请稍后重试") || s.settings.pan[0].LoggedIn {
		t.Fatal("failed save appeared successful")
	}
	s.goBack()
	if s.settings.sheet != setSheetNone || !s.settings.panOpen || s.settings.panCredential != "" || s.settings.panError != "" {
		t.Fatal("back did not discard the credential and return to the drive list")
	}
}

type waitingPanStore struct {
	*secrets.Memory
	release chan struct{}
	calls   int
}

func (st *waitingPanStore) Set(key, value string) error {
	<-st.release
	st.calls++
	return st.Memory.Set(key, value)
}

func TestDriveWriteWhileLeavingLoginSheet(t *testing.T) {
	t.Cleanup(func() { pan.SetDefaultCredentials(pan.Credentials{}) })
	stubPanAuth(t, nil)
	st := &waitingPanStore{Memory: secrets.NewMemory(), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(st.release) })
	t.Cleanup(release)
	s := fakeShell()
	s.svc = app.NewService(&app.App{Secrets: st})
	s.serversRead, s.tab, s.settings.panOpen = true, tabSettings, true
	s.settings.pan = s.svc.PanProviders()
	s.settings.sheet, s.settings.panCredential = setSheetPanLogin, "session=example"
	tt := ui.NewTester(s.view, 390, 844)
	if err := tt.Click("保存授权"); err != nil || !tt.HasText("正在保存…") {
		t.Fatal("write did not return control to the form")
	}
	tt.Click("正在保存…")
	tt.Key(0, ui.KeyBack)
	if s.settings.panCredential != "" || s.settings.sheet != setSheetNone {
		t.Fatal("back did not leave the form")
	}
	tt.Click("添加授权")
	if s.settings.sheet != setSheetNone {
		t.Fatal("opened another form during a pending write")
	}
	release()
	waitForDriveWrite(t, s, tt)
	if st.calls > 1 || s.settings.sheet != setSheetNone {
		t.Fatal("leaving reopened the form or wrote more than once")
	}
	if _, found, err := st.Get("pan.quark.cookie"); err != nil || found || s.settings.pan[0].LoggedIn {
		t.Fatal("leaving during save kept the credential")
	}
	if s.settings.notice != "" || tt.HasText("已添加授权") {
		t.Fatalf("left form still announced success: %q", s.settings.notice)
	}
}

func TestNormalizeDriveCredential(t *testing.T) {
	for _, tc := range []struct {
		provider       pan.Provider
		raw, want, msg string
	}{
		{pan.ProviderQuark, "Cookie: a=b", "a=b", ""},
		{pan.ProviderQuark, "Cookie: a=b;", "a=b", ""},
		{pan.ProviderQuark, "cookie:a=b;", "a=b", ""},
		{pan.ProviderQuark, "a=b;", "a=b", ""},
		{pan.ProviderQuark, "  Cookie: a=b; c=d;  ", "a=b; c=d", ""},
		{pan.ProviderBaidu, "BDUSS=example; STOKEN=example;", "BDUSS=example; STOKEN=example", ""},
		{pan.ProviderQuark, "a=b", "a=b", ""},
		{pan.ProviderQuark, "not-a-cookie", "", "请填写 Cookie 的名称和值，多个 Cookie 用分号隔开"},
		{pan.ProviderQuark, "Cookie:", "", "请填写 Cookie 的名称和值，多个 Cookie 用分号隔开"},
		{pan.ProviderQuark, "", "", "请先填写授权凭证"},
		{pan.ProviderAli, "example-token", "example-token", ""},
		{pan.ProviderAli, "Cookie: example-token", "", "请只填写 refresh_token 的值"},
	} {
		got, msg := normalizeDriveCredential(tc.provider, tc.raw)
		if got != tc.want || msg != tc.msg {
			t.Errorf("%s %q -> %q %q, want %q %q", tc.provider, tc.raw, got, msg, tc.want, tc.msg)
		}
	}
}

func TestDriveAuthorizationRejectsUnusableCredential(t *testing.T) {
	t.Cleanup(func() { pan.SetDefaultCredentials(pan.Credentials{}) })
	var checks int
	stubPanAuth(t, func(context.Context, *app.Service, pan.Provider) error {
		checks++
		return errors.New("rejected")
	})
	st := secrets.NewMemory()
	s := fakeShell()
	s.svc = app.NewService(&app.App{Secrets: st})
	s.serversRead, s.settings.panOpen, s.tab = true, true, tabSettings
	s.settings.pan = s.svc.PanProviders()
	tt := ui.NewTester(s.view, 390, 844)
	if err := tt.Click("添加授权"); err != nil {
		t.Fatal(err)
	}
	tt.SetClipboard("a=b")
	if err := tt.Click("从剪贴板粘贴"); err != nil {
		t.Fatal(err)
	}
	if err := tt.Click("保存授权"); err != nil {
		t.Fatal(err)
	}
	waitForDriveWrite(t, s, tt)
	if checks != 1 || tt.HasText("已添加授权") || !tt.HasText("这个授权无法使用，请检查后再试") || s.settings.sheet != setSheetPanLogin {
		t.Fatal("unusable credential was presented as added")
	}
	if _, found, err := st.Get("pan.quark.cookie"); err != nil || found || s.settings.pan[0].LoggedIn {
		t.Fatal("rejected credential stayed stored")
	}
}

func TestDriveAuthorizationAcceptsCommonCookiePaste(t *testing.T) {
	t.Cleanup(func() { pan.SetDefaultCredentials(pan.Credentials{}) })
	for _, raw := range []string{
		"Cookie: session=example",
		"Cookie: session=example;",
		"cookie:session=example;",
		"session=example;",
	} {
		t.Run(raw, func(t *testing.T) {
			stubPanAuth(t, nil)
			st := secrets.NewMemory()
			s := fakeShell()
			s.svc = app.NewService(&app.App{Secrets: st})
			s.serversRead, s.settings.panOpen, s.tab = true, true, tabSettings
			s.settings.pan = s.svc.PanProviders()
			tt := ui.NewTester(s.view, 390, 844)
			if err := tt.Click("添加授权"); err != nil {
				t.Fatal(err)
			}
			tt.SetClipboard(raw)
			if err := tt.Click("从剪贴板粘贴"); err != nil {
				t.Fatal(err)
			}
			if err := tt.Click("保存授权"); err != nil {
				t.Fatal(err)
			}
			waitForDriveWrite(t, s, tt)
			if got, ok, err := st.Get("pan.quark.cookie"); err != nil || !ok || got != "session=example" {
				t.Fatalf("stored %q ok=%v err=%v", got, ok, err)
			}
			if !tt.HasText("已添加授权") || s.settings.sheet != setSheetNone {
				t.Fatal("usable pasted cookie was not added")
			}
		})
	}
}

func TestStoredDriveCredentialMustCheckOut(t *testing.T) {
	t.Cleanup(func() { pan.SetDefaultCredentials(pan.Credentials{}) })
	svc := app.NewService(&app.App{Secrets: secrets.NewMemory()})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := confirmStoredPanAuth(ctx, svc, pan.ProviderQuark); err == nil {
		t.Fatal("missing credential accepted")
	}
	if err := svc.PanSaveCredential(context.Background(), pan.ProviderQuark, "a=b"); err != nil {
		t.Fatal(err)
	}
	if err := confirmStoredPanAuth(ctx, svc, pan.ProviderQuark); err == nil {
		t.Fatal("credential accepted without a completed check")
	}
}
