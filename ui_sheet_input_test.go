package main

import (
	"testing"

	"github.com/egoist/mygo/style"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// Regression: 资源库 … → 管理服务器 → 添加账号, the add-server form
// stacked over the manage sheet and its fields would not take typing
// (focus died when the keyboard inset changed, because build-time
// SafeArea().Get() subscribed the page to inset changes and rebuilt
// it, recreating the overlay sheet and its inputs). Opening, closing
// and reopening must show one sheet and accept typing throughout.
func TestLibrarySheetStackAndTyping(t *testing.T) {
	s := fakeShell()
	s.tab = tabPrivate
	s.private.loaded = true
	tt := ui.NewTester(s.view, 390, 844)
	tt.SetInsets(48, 0, 34, 0)
	click := func(label string) {
		t.Helper()
		if err := tt.Click(label); err != nil {
			t.Fatalf("click %q: %v", label, err)
		}
		tt.Frame()
	}
	click("更多")
	click("管理服务器")
	if _, ok := tt.Find("管理媒体库"); !ok {
		t.Fatal("manage sheet missing")
	}
	typeAddress := func(want string) {
		t.Helper()
		click("服务器地址")
		if !tt.Focused("服务器地址") {
			t.Fatal("address field did not take focus")
		}
		tt.SetInsets(48, 0, 340, 0) // keyboard up
		tt.Frame()
		if !tt.Focused("服务器地址") {
			t.Fatal("address field lost focus when the keyboard opened")
		}
		tt.Type(want)
		if s.media.address != want {
			t.Fatalf("typing did not land: %q, want %q", s.media.address, want)
		}
		tt.SetInsets(48, 0, 34, 0) // keyboard down
		tt.Frame()
	}
	click("＋ 添加账号")
	if _, ok := tt.Find("添加服务器账号"); !ok {
		t.Fatal("add form missing")
	}
	if _, ok := tt.Find("管理媒体库"); ok {
		t.Fatal("manage sheet still rendered under the add form")
	}
	typeAddress("example.org")
	// Close the form (back control, top left), back to manage,
	// reopen: still one sheet, typing still lands.
	click("返回")
	if _, ok := tt.Find("管理媒体库"); !ok {
		t.Fatal("manage sheet missing after closing the form")
	}
	click("＋ 添加账号")
	if _, ok := tt.Find("添加服务器账号"); !ok {
		t.Fatal("add form missing after reopen")
	}
	if _, ok := tt.Find("管理媒体库"); ok {
		t.Fatal("manage sheet still rendered under the reopened form")
	}
	typeAddress("example.net")
}

// Regression: home search typing went nowhere for the same reason —
// the keyboard inset rebuilt the page and dropped the input.
func TestHomeSearchTyping(t *testing.T) {
	s := fakeShell()
	s.tab = tabHome
	s.private.servers = []store.MediaServer{{ID: 1, ServerName: "示例", Product: "emby"}}
	tt := ui.NewTester(s.view, 390, 844)
	tt.SetInsets(48, 0, 34, 0)
	if err := tt.Click("搜索"); err != nil {
		t.Fatalf("click search tab: %v", err)
	}
	tt.Frame()
	if err := tt.Click("搜索影片"); err != nil {
		t.Fatalf("click search field: %v", err)
	}
	tt.Frame()
	tt.SetInsets(48, 0, 340, 0)
	tt.Frame()
	if !tt.Focused("搜索影片") {
		t.Fatal("search field lost focus when the keyboard opened")
	}
	tt.Type("权力的游戏")
	if s.home.searchQuery != "权力的游戏" {
		t.Fatalf("search typing did not land: %q", s.home.searchQuery)
	}
}

// Regression: background page refreshes (hero rotation tick, counts,
// update check) rebuilt the whole page every few seconds; the rebuild
// recreated the form's native inputs, dropped focus and dismissed
// the keyboard mid-typing. The form now lives in its own Dynamic:
// page refreshes must not disturb typing, and the form is a full
// page (no sheet mask to misclick).
func TestFormTypingSurvivesPageRefresh(t *testing.T) {
	s := fakeShell()
	s.tab = tabPrivate
	s.private.loaded = true
	s.openMediaAdd()
	tt := ui.NewTester(s.view, 390, 844)
	tt.SetInsets(48, 0, 34, 0)
	tt.Frame()
	// Regression: opening the form reads the server list; that read
	// must not put the login button into「正在登录…」disabled before
	// the user touches anything.
	if s.media.busy {
		t.Fatal("login busy set by opening the form")
	}
	if _, ok := tt.Find("登录"); !ok {
		t.Fatal("login button missing on fresh form")
	}
	if _, ok := tt.Find("正在登录…"); ok {
		t.Fatal("fresh form shows 正在登录…")
	}
	if err := tt.Click("服务器地址"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.SetInsets(48, 0, 340, 0) // keyboard up
	tt.Frame()
	if !tt.Focused("服务器地址") {
		t.Fatal("address field did not take focus")
	}
	// Background refreshes landing mid-typing.
	for i := 0; i < 3; i++ {
		s.refresh()
		tt.Frame()
	}
	if !tt.Focused("服务器地址") {
		t.Fatal("address field lost focus on page refresh")
	}
	tt.Type("example.org")
	if s.media.address != "example.org" {
		t.Fatalf("typing did not land: %q", s.media.address)
	}
	// Switching fields keeps the keyboard: port takes focus and the
	// typed digits land.
	if err := tt.Click("端口"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	s.refresh()
	tt.Frame()
	if !tt.Focused("端口") {
		t.Fatal("port field lost focus on page refresh")
	}
	tt.Type("443")
	if s.media.port != "443" {
		t.Fatalf("port typing did not land: %q", s.media.port)
	}
}

// Regression: the home empty-state 添加服务器 button overflowed the
// right screen edge (Width(Fill) + horizontal margin). Big buttons
// must stay inside the screen with margins on both sides.
func TestAccentButtonStaysOnScreen(t *testing.T) {
	tt := ui.NewTester(func() {
		ui.Column().Style(style.Width(style.Fill)).Children(func() {
			accentButton("＋ 添加服务器").Style(style.Margin(4, 16))
			ghostButton("次要按钮").Style(style.Margin(4, 16))
		})
	}, 390, 844)
	tt.Frame()
	for _, label := range []string{"＋ 添加服务器", "次要按钮"} {
		r, ok := tt.Find(label)
		if !ok {
			t.Fatalf("%s missing", label)
		}
		if r.X < 16 || r.X+r.W > 390-16 {
			t.Fatalf("%s rect %+v escapes 16px side margins", label, r)
		}
	}
}

// Regression: a password entered by IME quick phrase / paste /
// autofill (one whole-string commit) was rejected while typing it
// character by character worked. Whole-string routes can append a
// trailing space/newline or zero-width characters, and the bound
// value can lag the field's draft; submit must send what the mask
// shows, cleaned of those extras.
func TestPasswordWholeStringCommit(t *testing.T) {
	s := fakeShell()
	s.tab = tabPrivate
	s.private.loaded = true
	s.openMediaAdd()
	tt := ui.NewTester(s.view, 390, 844)
	tt.SetInsets(48, 0, 34, 0)
	tt.Frame()
	if err := tt.Click("密码"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	// One commit, as a quick phrase or paste delivers it, trailing
	// newline included (the editor turns it into a space).
	tt.Type("fixture-pass\n")
	if got := cleanSecret(syncInput(&s.media.pass)); got != "fixture-pass" {
		t.Fatalf("whole-string password = %q, want fixture-pass", got)
	}
	// Draft ahead of the bound value (commit landed, OnChange had
	// not written through when submit was tapped): sync wins.
	inputDrafts[&s.media.pass].Set("fixture-pass ")
	s.media.pass = ""
	if got := cleanSecret(syncInput(&s.media.pass)); got != "fixture-pass" {
		t.Fatalf("synced password = %q, want fixture-pass", got)
	}
	// Eye toggle: show plain, hide again, text untouched either way.
	if s.media.showPass {
		t.Fatal("password starts out shown")
	}
	if err := tt.Click("显示密码"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if !s.media.showPass {
		t.Fatal("eye tap did not show the password")
	}
	if _, ok := tt.Find("隐藏密码"); !ok {
		t.Fatal("eye label did not flip to 隐藏密码")
	}
	if err := tt.Click("隐藏密码"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	if s.media.showPass {
		t.Fatal("second eye tap did not mask the password")
	}
	for in, want := range map[string]string{
		" fixture-pass ":     "fixture-pass",
		"fixture\u200b-pass": "fixture-pass",
		"\ufefffixture-pass": "fixture-pass",
		"fixture pass":       "fixture pass", // interior space kept
	} {
		if got := cleanSecret(in); got != want {
			t.Errorf("cleanSecret(%q) = %q, want %q", in, got, want)
		}
	}
}

// Regression: typing the first letter to summon an IME quick-phrase
// candidate, then tapping it, appended the whole password after that
// letter (one character too many) instead of replacing it.
func TestPasswordCandidateReplacesFirstLetter(t *testing.T) {
	s := fakeShell()
	s.tab = tabPrivate
	s.private.loaded = true
	s.openMediaAdd()
	tt := ui.NewTester(s.view, 390, 844)
	tt.SetInsets(48, 0, 34, 0)
	tt.Frame()
	if err := tt.Click("密码"); err != nil {
		t.Fatal(err)
	}
	tt.Frame()
	tt.Type("f")            // first letter, summons the candidate
	tt.Type("fixture-pass") // candidate commits the whole secret
	if got := syncInput(&s.media.pass); got != "fixture-pass" {
		t.Fatalf("candidate commit = %q, want fixture-pass", got)
	}
	// Character-by-character typing is untouched, repeated first
	// letters included.
	for prev, next := range map[[2]string]string{
		{"", "f"}:               "f",
		{"f", "ff"}:             "ff",
		{"ff", "ffi"}:           "ffi",
		{"f", "fixture-pass"}:   "fixture-pass",   // candidate replaces
		{"fi", "fifixture"}:     "fixture",        // two-letter prefix
		{"x", "xfixture-pass"}:  "xfixture-pass",  // candidate not matching prefix: left alone
		{"f", "fother-secret"}:  "fother-secret",  // inserted not starting with prefix
	} {
		if got := dedupeComposingCommit(prev[0], prev[1]); got != next {
			t.Errorf("dedupeComposingCommit(%q, %q) = %q, want %q", prev[0], prev[1], got, next)
		}
	}
}
