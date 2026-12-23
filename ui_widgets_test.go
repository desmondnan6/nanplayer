package main

import (
	"testing"

	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/store"
)

// The add-server sheet must ride above the keyboard instead of
// hiding its lower fields behind it. The panel is pinned to the
// window's bottom and pads its content up by the bottom inset, so
// the cap is on the panel height: the visible part above the inset
// is the cap minus the inset.
func TestSheetMaxHeightKeyboard(t *testing.T) {
	// No keyboard (gesture inset 16): visible part is 82% of the
	// window, panel cap is that plus the inset it pads over.
	if maxH := sheetMaxHeight(800, 24, 16); maxH != 656+16 {
		t.Fatalf("no keyboard: maxH=%v, want %v", maxH, 656+16)
	}
	// Keyboard up (bottom inset 320): the panel may use the whole
	// window below the top inset, leaving 800-320-24-8 visible
	// above the keyboard for the form to scroll in.
	if maxH, want := sheetMaxHeight(800, 24, 320), float32(800-24-8); maxH != want {
		t.Fatalf("keyboard: maxH=%v, want %v", maxH, want)
	}
}

// The add-server form hangs off the page, not the tab box, so its
// sheet used to stay anchored to the window's bottom behind the
// keyboard: the height cap alone shrank it into the keyboard and
// covered the address field and everything below. With the
// keyboard up the focused field must sit above it and the form
// must scroll to the login button there.
func TestAddServerSheetAboveKeyboard(t *testing.T) {
	const width, height, top, keyboard = 390, 844, 48, 340
	s := fakeShell()
	s.tab = tabPrivate
	s.serversRead = true
	s.media = &mediaState{form: &store.MediaServer{}, useHTTPS: true}
	tt := ui.NewTester(s.view, width, height)
	tt.SetInsets(top, 0, 34, 0)
	if err := tt.Click("服务器地址"); err != nil || !tt.Focused("服务器地址") {
		t.Fatalf("address field did not take focus: %v", err)
	}
	// Keyboard up: bottom inset grows under the focused field.
	tt.SetInsets(top, 0, keyboard, 0)
	above := float32(height - keyboard)
	for _, label := range []string{"添加服务器账号", "服务器地址"} {
		r, ok := tt.Find(label)
		if !ok || r.H <= 0 || r.Y < top || r.Y+r.H > above {
			t.Errorf("%q must be visible above the keyboard: %+v (keyboard top %v)", label, r, above)
		}
	}
	// The rest of the form scrolls within the space above the
	// keyboard, down to the login button.
	tt.Scroll(ui.Point{X: width / 2, Y: above - 60}, 0, 2000)
	for _, label := range []string{"密码", "登录"} {
		r, ok := tt.Find(label)
		if !ok || r.H <= 0 || r.Y < top || r.Y+r.H > above {
			t.Errorf("%q must scroll into view above the keyboard: %+v (keyboard top %v)", label, r, above)
		}
	}
	// Switching focus with the keyboard already up keeps the field
	// fully in view.
	if err := tt.Click("密码"); err != nil || !tt.Focused("密码") {
		t.Fatalf("password field did not take focus: %v", err)
	}
	if r, ok := tt.Find("密码"); !ok || r.Y+r.H > above {
		t.Errorf("focused password field must stay above the keyboard: %+v (keyboard top %v)", r, above)
	}
}
