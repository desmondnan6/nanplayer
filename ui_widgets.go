// Shared prototype components: chips, option rows, the bottom
// sheet shell, the custom switch, form fields and the stroked SVG
// icons — one implementation per prototype class (.chip, .opt,
// .sheet, .switch, .field, .svgi) reused across pages.
package main

import (
	"fmt"
	"math"
	"strings"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// chip is the prototype .chip: flat pill, accent-soft when on.
// The caller handles the tap via the returned element's OnClick.
func chip(label string, on bool) ui.Element {
	bg, fg, brd := colFlat, colText, colLine
	if on {
		bg, fg, brd = colAccentSft, colAccentLt, colAccentBrd
	}
	// The frame carries the height. A Text given that height keeps its
	// glyphs on the top line and leaves the rest of the stroke empty.
	row := ui.Row().Style(style.Align(style.Center), style.Justify(style.Center), style.Background(bg), style.BorderWidth(1), style.BorderColor(brd), style.Radius(999), style.Padding(5, 12), style.MaxWidth(style.Percent(100)), style.NoShrink(true))
	row.Children(func() {
		ui.Text(label).Style(style.FontSize(12), style.TextColor(fg), style.SingleLine(true), style.MaxLines(1))
	})
	return row
}

// Live channels and search results both include synthetic headers and
// footers. Only materialize visible rows of the current snapshot.
func indexedList(count int, row func(int)) *ui.ListElement[int, int] {
	indices := make([]int, count)
	for i := range indices {
		indices[i] = i
	}
	return ui.List(indices, func(i int) int { return i }, func(i int, _ ui.ListRow) { row(i) }).Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.MinHeight(0))
}

// pageScroll takes the space left by the page header or other fixed controls.
func pageScroll() ui.Element {
	return ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.MinHeight(0))
}

func backControl(label string) ui.Element {
	return ui.Text("‹").Style(style.FontSize(24), style.TextColor(colText), style.TextAlign(style.Center), style.Width(40), style.Height(40), style.Padding(4, 0), style.NoShrink(true), style.Background(colBackBtnBG), style.BorderWidth(1), style.BorderColor(colBackBtnBd), style.Radius(20)).Role(ui.RoleButton).Label(label)
}

// optRow is the prototype .opt: a full-width option line with a
// bottom divider and an accent ✓ shown when selected. right is an
// optional muted note before the check ("" = none).
func optRow(label, right string, on bool) ui.Element {
	row := ui.Row().Style(style.Width(style.Fill), style.Padding(13, 4), style.Gap(8), style.Align(style.Center), style.BorderColor(colOptLine), style.BorderWidth(0, 0, 1, 0))
	row.Children(func() {
		ui.Text(label).Style(style.FontSize(15), style.TextColor(colText), style.Grow(1), style.Basis(0), style.SingleLine(true), style.MaxLines(1))
		if right != "" {
			ui.Text(right).Style(style.FontSize(12), style.TextColor(colMuted), style.NoShrink(true))
		}
		ck := colAccent
		if !on {
			ck = style.Transparent
		}
		ui.Text("✓").Style(style.FontSize(15), style.TextColor(ck), style.NoShrink(true))
	})
	return row
}

// divider is a 1px hairline (menu-card row separators, .mi border).
func divider(col style.Color) {
	ui.Box().Style(style.Width(style.Fill), style.Height(1), style.Background(col))
}

// sheetMaxHeight caps a bottom sheet's panel height for a window
// height and the safe-area insets. The panel is pinned to the
// window's bottom edge and pads its content up by the bottom inset
// (the keyboard, or the gesture bar), so the part that shows above
// that inset is the panel height minus the inset. That visible part
// stays within 82% of the window and clear of the top inset; the
// rest of the form scrolls. Without the keyboard the visible cap
// stays 82% of the window.
func sheetMaxHeight(height, topInset, bottomInset float32) float32 {
	maxHeight := height*0.82 + bottomInset
	if avail := height - topInset - 8; avail < maxHeight {
		maxHeight = avail
	}
	if maxHeight < 0 {
		maxHeight = 0
	}
	return maxHeight
}

// sheetShell renders the prototype bottom sheet: dim mask, then a
// gradient panel pinned to the bottom with 32px top corners, a
// drag handle and a title row with ✕. body fills the scroll area.
// Tapping the mask or ✕ calls onClose.
//
// The sheet goes in its own overlay so its absolute edges are the
// window's no matter where the caller sits. Callers differ: the
// media and file sheets hang off the page (full window), while the
// settings and live sheets hang off the tab box, whose bottom the
// page padding already lifts above the keyboard. Anchoring to the
// parent made the first kind stay at the window's bottom behind
// the keyboard — only capping its height shrank it into the
// keyboard instead of lifting it. In the overlay the panel stays
// pinned to the window's bottom edge (background edge to edge) and
// reactive padding lifts the content by the bottom inset, so the
// whole form sits above the keyboard and scrolls there; the height
// cap (sheetMaxHeight) follows the same inset. Both are reactive
// styles, so the keyboard resizes the panel without rebuilding the
// page or dropping the focused input, and the engine scrolls the
// focused field into the lifted viewport as the inset grows.
func (s *shell) sheetShell(title string, onClose func(), body func()) {
	// Sheets are single-instance by state: openers close the others
	// (closeOtherSheets), so two panels never stack and intercept
	// each other's taps and typing.
	c := ui.Current()
	ui.Overlay(func() {
		mask := ui.Box().Key("sheet-mask").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Bottom(0), style.Background(colMask))
		mask.OnClick(s.action(func() {
			// While the keyboard is up the panel is animating with
			// the inset; a tap meant for a field can land on the
			// mask as the panel moves and would close the form
			// mid-typing, losing the input. Mask taps only close
			// with the keyboard down; ✕ and system back still work.
			if c.SafeArea().Get().Bottom > 100 {
				return
			}
			onClose()
		}))
		sheet := ui.Column().Key("sheet-panel").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Bottom(0),
			style.MaxHeight(func() style.Length {
				height := c.Size().Get().Height
				if height <= 0 {
					return style.Percent(82)
				}
				return style.Px(sheetMaxHeight(height, c.SafeArea().Get().Top, c.SafeArea().Get().Bottom))
			}),
			style.Padding(func() style.Edges {
				in := c.SafeArea().Get()
				return style.Pad(16, 16+in.Right, 16+in.Bottom, 16+in.Left)
			}),
			style.Gap(10), style.Radius(32, 32, 0, 0))
		liquidGlassChrome(sheet).Children(func() {
			ui.Row().Style(style.Width(style.Fill), style.NoShrink(true), style.Justify(style.Center)).Children(func() {
				ui.Box().Style(style.Width(40), style.Height(5), style.Radius(3), style.Background(colHandle))
			})
			ui.Row().Style(style.Width(style.Fill), style.NoShrink(true), style.Align(style.Center)).Children(func() {
				ui.Text(title).Style(style.FontSize(16), style.FontWeight(style.Bold), style.TextColor(colText), style.Grow(1), style.Basis(0))
				ui.Text("✕").Style(style.FontSize(18), style.TextColor(colMuted), style.Padding(2, 6)).OnClick(s.action(func() {
					onClose()
				}))
			})
			ui.ScrollView().Style(style.Width(style.Fill), style.Shrink(1), style.MinHeight(0)).Children(func() {
				ui.Column().Style(style.Width(style.Fill), style.Gap(8)).Children(body)
			})
		})
	})
}

// switchControl is the prototype .switch: 46×27 capsule, 21px white
// knob, accent when on. The caller handles the toggle.
func switchControl(on bool) ui.Element {
	bg := style.RGBA(255, 255, 255, 0.12)
	if on {
		bg = colAccent
	}
	track := ui.Box().Style(style.Width(46), style.Height(27), style.Radius(999), style.Background(bg), style.BorderWidth(1), style.BorderColor(style.RGBA(255, 255, 255, 0.13)), style.NoShrink(true))
	track.Children(func() {
		x := float32(2)
		if on {
			x = 21 // 2 + 19 travel (prototype translateX(19px))
		}
		ui.Box().Style(style.Width(21), style.Height(21), style.Radius(999), style.Background(style.RGB(255, 255, 255)), style.Shadow(style.BoxShadow{X: 0, Y: 2, Blur: 6, Spread: 0, Color: style.RGBA(0, 0, 0, 0.4)}), style.Position(style.Absolute), style.Left(x), style.Top(2))
	})
	return track
}

// switchOptRow is a .opt line whose right side is a switch (the
// prototype settings sheet rows).
func (s *shell) switchOptRow(label string, on *bool, save func(bool)) {
	ui.Row().Style(style.Width(style.Fill), style.Padding(13, 4), style.Gap(8), style.Align(style.Center), style.BorderColor(colOptLine), style.BorderWidth(0, 0, 1, 0)).Children(func() {
		ui.Text(label).Style(style.FontSize(15), style.TextColor(colText), style.Grow(1), style.Basis(0))
		switchControl(*on).OnClick(s.action(func() {
			*on = !*on
			if save != nil {
				save(*on)
			}
		}))
	})
}

// fieldLabel is the prototype .field label (12px muted, above).
func fieldLabel(label string) {
	ui.Text(label).Style(style.FontSize(12), style.TextColor(colMuted))
}

// fieldInput styles a TextInput as the prototype .field input:
// flat2 fill, line border, radius 14, padding 12, 15px.
// inputDrafts keeps one draft signal per bound field across page
// rebuilds. A fresh signal per render rebinds the native input on
// every rebuild, dropping focus and IME composition mid-typing.
// Typing writes through to *value, so a divergence at render time
// is an external reset (form cleared, query cleared) and wins.
var inputDrafts = map[*string]*ui.Signal[string]{}

// passwordInputs marks bound fields that are passwords, and
// inputPrev remembers each field's text at the last change, so a
// whole-string IME commit can be told apart from typing.
var passwordInputs = map[*string]bool{}
var inputPrev = map[*string]string{}

func textInput(value *string) *ui.TextInputElement {
	draft, ok := inputDrafts[value]
	if !ok {
		draft = ui.NewSignal(*value)
		inputDrafts[value] = draft
	} else if draft.Peek() != *value {
		draft.Set(*value)
	}
	inputPrev[value] = draft.Peek()
	return ui.TextInput(draft).OnChange(func() {
		next := draft.Peek()
		if passwordInputs[value] {
			if fixed := dedupeComposingCommit(inputPrev[value], next); fixed != next {
				next = fixed
				inputPrev[value] = next // before Set: its OnChange must not dedupe again
				draft.Set(next)
			}
		}
		inputPrev[value] = next
		*value = next
	})
}

// dedupeComposingCommit fixes an IME quick-phrase commit in a
// password field. The user types the first letter(s) to bring up
// the candidate; those letters are already committed to the field
// (the editor has no composing region to replace), so tapping the
// candidate appends the whole secret after them — mask and eye
// both showed first-letter + whole password, one character too
// many, and login failed. A commit is a multi-character jump in
// one change whose inserted text starts with everything typed so
// far; drop the typed prefix so the candidate replaces it.
// Character-by-character typing (one rune per change, repeated
// first letters included) never matches and is left alone.
func dedupeComposingCommit(prev, next string) string {
	if prev == "" || !strings.HasPrefix(next, prev) {
		return next
	}
	inserted := next[len(prev):]
	if len([]rune(inserted)) <= 1 || !strings.HasPrefix(inserted, prev) {
		return next
	}
	return inserted
}

// syncInput pulls the field's current text from its draft signal into
// the bound value and returns it. Typing writes through OnChange, but
// a whole-string commit (IME quick phrase, clipboard paste, autofill)
// can land in the draft without the bound value following before the
// user taps submit — the mask showed the full text while login sent
// the stale value. Submit handlers read through here so what is
// shown is what is sent.
func syncInput(value *string) string {
	if draft, ok := inputDrafts[value]; ok {
		*value = draft.Peek()
	}
	return *value
}

// cleanSecret normalizes a password/token that arrived by paste or
// IME quick phrase: those routes commonly append a trailing space or
// newline (the single-line editor turns a newline into a space, one
// more mask dot that is not part of the secret) or carry zero-width
// characters. Ends are trimmed and zero-width characters dropped;
// interior characters, spaces included, are kept as typed.
func cleanSecret(s string) string {
	s = strings.Map(func(r rune) rune {
		switch r {
		case '\u200b', '\u200c', '\u200d', '\ufeff':
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(s)
}

func fieldInput(value *string, placeholder string) *ui.TextInputElement {
	in := textInput(value).Placeholder(placeholder)
	// Stable identity per bound field: without it a rebuild can
	// rebind the focused editor to a sibling field, flipping the
	// keyboard type (number port <-> text password) and restarting
	// the IME mid-typing, which looks like the keyboard crashing.
	in.Key(fmt.Sprintf("field-%p", value))
	in.Style(style.FontSize(15), style.Background(colFlat2), style.BorderWidth(1), style.BorderColor(colLine), style.Radius(14), style.Padding(12, 12), style.Width(style.Fill))
	// No ScrollIntoView on focus: the sheet already lifts above the
	// keyboard via reactive padding and the engine reveals the
	// focused field as the inset grows. Scrolling again on focus
	// fought that animation and made the form jump up and down
	// while the keyboard switched layouts.
	return in
}

// accentButton is the prototype .btn (full-width accent pill).
// No Width(Fill): Fill is the parent's full width, so a caller
// adding horizontal margin (home empty state) pushed the button
// past the screen edge. Column stretch already spans the width
// left by the parent's padding and the button's own margin.
// passwordField is a masked field with an eye toggle: tap to show
// the text plain (checking a quick-phrase/paste entry landed right),
// tap again to mask. shown is the caller's state, reset when the
// form opens so a password never starts out visible.
func (s *shell) passwordField(value *string, placeholder string, shown *bool) *ui.TextInputElement {
	passwordInputs[value] = true
	var in *ui.TextInputElement
	ui.Row().Style(style.Width(style.Fill), style.Gap(8), style.Align(style.Center)).Children(func() {
		in = fieldInput(value, placeholder).Password(!*shown).Keyboard(ui.KeyboardASCII).
			Autocorrect(false).Capitalize(ui.CapitalizeNone).Autofill(ui.AutofillPassword).ReturnKey(ui.ReturnGo)
		in.Style(style.Grow(1), style.Basis(0), style.MinWidth(0))
		label := "显示密码"
		draw := iconEye
		if *shown {
			label = "隐藏密码"
			draw = iconEyeOff
		}
		btn := ui.Box().Style(style.Width(47), style.Height(47), style.NoShrink(true),
			style.Background(colFlat2), style.BorderWidth(1), style.BorderColor(colLine), style.Radius(14),
			style.Align(style.Center), style.Justify(style.Center))
		btn.Role(ui.RoleButton).Label(label).Checked(*shown).OnClick(s.formAction(func() {
			syncInput(value)
			*shown = !*shown
		}))
		btn.Children(func() {
			iconBox(22, colMuted, draw)
		})
	})
	return in
}

func accentButton(label string) ui.Element {
	return ui.Text(label).Style(style.FontSize(15), style.FontWeight(style.Bold), style.TextColor(style.RGB(255, 255, 255)), style.Background(colAccent), style.Radius(999), style.Padding(13, 16), style.TextAlign(style.Center))
}

// ghostButton is the prototype .btn.ghost (flat2 pill with border).
func ghostButton(label string) ui.Element {
	return ui.Text(label).Style(style.FontSize(15), style.TextColor(colText), style.Background(colFlat2), style.BorderWidth(1), style.BorderColor(colLine), style.Radius(999), style.Padding(13, 16), style.TextAlign(style.Center))
}

// formPage is the full-screen form scaffold (add-server, file
// server): back + title header pinned at the top, fields in a
// scroll area below. It replaces the bottom sheet for text forms:
// the sheet's mask swallowed taps meant for fields as the panel
// animated with the keyboard, and its height cap + reactive
// padding made the form bounce while the keyboard switched
// layouts. Here the layout is fixed; only the bottom padding
// follows the keyboard inset (reactive style, no rebuild), so the
// scroll viewport ends above the keyboard and the header and
// fields never move.
func (s *shell) formPage(title string, onClose func(), body func()) {
	c := ui.Current()
	page := ui.Column().Key("form-page").Style(style.Position(style.Absolute), style.Left(0), style.Right(0), style.Top(0), style.Bottom(0), style.TextColor(colText))
	page.Style(style.Padding(func() style.Edges {
		in := c.SafeArea().Get()
		return style.Pad(in.Top, in.Right, in.Bottom, in.Left)
	})).Draw(drawBackdrop)
	page.Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.NoShrink(true), style.Align(style.Center), style.Gap(10), style.Padding(10, 16, 4, 16)).Children(func() {
			backControl("返回").OnClick(s.formAction(onClose))
			ui.Text(title).Style(style.FontSize(18), style.FontWeight(style.Bold), style.TextColor(colText), style.Grow(1), style.Basis(0), style.SingleLine(true), style.MaxLines(1))
		})
		ui.ScrollView().Style(style.Width(style.Fill), style.Grow(1), style.Basis(0), style.MinHeight(0)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(12, 16, 24, 16), style.Gap(8)).Children(body)
		})
	})
}

func toggleLabel(open bool) string {
	if open {
		return "收起 ›"
	}
	return "全部 ›"
}

func expandableChipStrip(open bool, height, padV float32, choices func()) {
	if open {
		ui.Row().Style(style.Width(style.Fill), style.Wrap(true), style.Gap(8), style.Padding(padV, 16, 0, 16)).Children(choices)
		return
	}
	row := ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX), style.Width(style.Fill), style.Gap(8), style.Padding(padV, 16))
	if height > 0 {
		row.Style(style.Height(height))
	}
	row.Children(choices)
}

func (s *shell) retryBlock(msg string, padV, padH float32, onRetry func()) {
	ui.Column().Style(style.Padding(padV, padH), style.Gap(10)).Children(func() {
		ui.Text(msg).Style(style.FontSize(14), style.TextColor(colMuted))
		ui.Button("重试").OnClick(s.action(func() {
			onRetry()
		}))
	})
}

// loadMoreAhead starts the next page before the grid reaches the bottom
// (clearing the floating tab bar plus a short buffer) and tops up short
// first pages on wide tablet screens without over-fetching on phones.
const loadMoreAhead = 160

func loadMoreSentinel(onLoad func()) {
	probe := ui.Box().Style(style.Width(style.Fill), style.Height(1))
	visible := probe.InView(ui.InViewOptions{Margin: style.Edges{Bottom: loadMoreAhead}})
	fired := false
	ui.Watch(func() bool { return visible.Get() }, func(in, _ bool) {
		if in && !fired {
			fired = true
			onLoad()
		}
	})
}

func (s *shell) paginationFooter(loading bool, errText string, hasMore bool, onLoad func()) {
	switch {
	case loading:
		ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(12, 16)).Children(func() {
			ui.Text("正在加载更多…").Style(style.FontSize(12), style.TextColor(colFaint))
		})
	case errText != "":
		ui.Column().Style(style.Width(style.Fill), style.Align(style.Center), style.Padding(12, 16), style.Gap(8)).Children(func() {
			ui.Text(errText).Style(style.FontSize(13), style.TextColor(colMuted))
			chip("重试", false).Style(style.Padding(6, 16)).Role(ui.RoleButton).OnClick(s.action(onLoad))
		})
	case hasMore:
		loadMoreSentinel(s.action(onLoad))
	}
}

func noticeBanner(msg string, mTop, mBottom float32) {
	if msg == "" {
		return
	}
	ui.Text(msg).Style(style.FontSize(13), style.TextColor(colAccentLt), style.Background(colAccentSft), style.Radius(8), style.Padding(8, 12), style.Margin(mTop, 16, mBottom, 16))
}

type urlImportSheetOpts struct {
	title, label, placeholder, hint, errText string
	dst                                      *string
	busy, showScan                           bool
	onClose, onSubmit                        func()
}

func (s *shell) urlImportSheet(o urlImportSheetOpts) {
	s.sheetShell(o.title, o.onClose, func() {
		fieldLabel(o.label)
		in := fieldInput(o.dst, o.placeholder)
		in.Keyboard(ui.KeyboardURL).ReturnKey(ui.ReturnGo)
		ghostButton("📋 从剪贴板粘贴").OnClick(s.action(func() {
			s.pasteInto(o.dst)
		}))
		if o.showScan {
			ghostButton("📷 扫码导入").OnClick(s.action(func() {
				s.openScan()
			}))
		}
		btnLabel := "导入"
		if o.busy {
			btnLabel = "导入中…"
		}
		accentButton(btnLabel).OnClick(s.action(o.onSubmit))
		in.OnSubmit(s.action(o.onSubmit))
		if o.errText != "" {
			ui.Text(o.errText).Style(style.FontSize(13), style.TextColor(colAccentLt))
		}
		ui.Text(o.hint).Style(style.FontSize(12), style.TextColor(colMuted))
	})
}

// --- icons (prototype inline SVG, stroke 1.8, round caps/joins) ---

// iconDraw draws one stroked icon path into a 24×24 box scaled to r.
type iconDraw func(p *ui.Path, r ui.Rect)

// iconBox renders a stroked icon at the given size/color.
func iconBox(size float32, col style.Color, draw iconDraw) {
	ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Draw(func(paint *ui.Painter, r ui.Rect) {
		var path ui.Path
		path.Cap(ui.RoundCap).Join(ui.RoundJoin)
		draw(&path, r)
		paint.StrokePath(&path, 1.8*size/24, col)
	})
}

// iconFill renders a filled icon at the given size/color.
func iconFill(size float32, col style.Color, draw iconDraw) {
	ui.Box().Style(style.Width(size), style.Height(size), style.NoShrink(true)).Draw(func(paint *ui.Painter, r ui.Rect) {
		var path ui.Path
		draw(&path, r)
		paint.FillPath(&path, col)
	})
}

// pt maps a prototype SVG coordinate (24×24 viewBox) into r.
func pt(r ui.Rect, x, y float32) (float32, float32) {
	return r.X + x*r.W/24, r.Y + y*r.H/24
}

func pathPoly(p *ui.Path, r ui.Rect, closed bool, pts ...[2]float32) {
	if len(pts) == 0 {
		return
	}
	p.MoveTo(pt(r, pts[0][0], pts[0][1]))
	for _, xy := range pts[1:] {
		p.LineTo(pt(r, xy[0], xy[1]))
	}
	if closed {
		p.Close()
	}
}

func pathRect(p *ui.Path, r ui.Rect, x, y, w, h float32) {
	pathPoly(p, r, true, [2]float32{x, y}, [2]float32{x + w, y}, [2]float32{x + w, y + h}, [2]float32{x, y + h})
}

func pathSegs(p *ui.Path, r ui.Rect, segs ...[4]float32) {
	for _, s := range segs {
		p.MoveTo(pt(r, s[0], s[1]))
		p.LineTo(pt(r, s[2], s[3]))
	}
}

func pathQuad(p *ui.Path, r ui.Rect, cx, cy, x, y float32) {
	x1, y1 := pt(r, cx, cy)
	x2, y2 := pt(r, x, y)
	p.QuadTo(x1, y1, x2, y2)
}

func pathCube(p *ui.Path, r ui.Rect, c1x, c1y, c2x, c2y, ex, ey float32) {
	x1, y1 := pt(r, c1x, c1y)
	x2, y2 := pt(r, c2x, c2y)
	x3, y3 := pt(r, ex, ey)
	p.CubeTo(x1, y1, x2, y2, x3, y3)
}

func iconEye(p *ui.Path, r ui.Rect) {
	p.MoveTo(pt(r, 2.5, 12))
	pathQuad(p, r, 7, 5, 12, 5)
	pathQuad(p, r, 17, 5, 21.5, 12)
	pathQuad(p, r, 17, 19, 12, 19)
	pathQuad(p, r, 7, 19, 2.5, 12)
	cx, cy := pt(r, 12, 12)
	p.Circle(cx, cy, 3*r.W/24)
}

func iconEyeOff(p *ui.Path, r ui.Rect) {
	iconEye(p, r)
	pathSegs(p, r, [4]float32{4, 4, 20, 20})
}

func iconHome(p *ui.Path, r ui.Rect) {
	pathPoly(p, r, true, [2]float32{3, 11}, [2]float32{12, 3}, [2]float32{21, 11},
		[2]float32{21, 20}, [2]float32{15, 20}, [2]float32{15, 14}, [2]float32{9, 14}, [2]float32{9, 20}, [2]float32{3, 20})
}

func iconStackedPosters(p *ui.Path, r ui.Rect) {
	p.MoveTo(pt(r, 8, 3))
	p.LineTo(pt(r, 18, 3))
	pathQuad(p, r, 20, 3, 20, 5)
	p.LineTo(pt(r, 20, 17))

	p.MoveTo(pt(r, 6, 6))
	p.LineTo(pt(r, 14, 6))
	pathQuad(p, r, 16, 6, 16, 8)
	p.LineTo(pt(r, 16, 19))
	pathQuad(p, r, 16, 21, 14, 21)
	p.LineTo(pt(r, 6, 21))
	pathQuad(p, r, 4, 21, 4, 19)
	p.LineTo(pt(r, 4, 8))
	pathQuad(p, r, 4, 6, 6, 6)
	p.Close()

	pathPoly(p, r, true, [2]float32{9, 11}, [2]float32{13, 13.5}, [2]float32{9, 16})
}

func iconTV(p *ui.Path, r ui.Rect) {
	pathRect(p, r, 2.5, 6, 19, 13)
	pathPoly(p, r, false, [2]float32{8.5, 3}, [2]float32{12, 6}, [2]float32{15.5, 3})
	pathPoly(p, r, true, [2]float32{10, 9.8}, [2]float32{10, 14.2}, [2]float32{13.8, 12})
}

func iconGear(p *ui.Path, r ui.Rect) {
	cx, cy := pt(r, 12, 12)
	p.Circle(cx, cy, 3*r.W/24)
	const teeth = 8
	for i := 0; i < teeth*4; i++ {
		a := float64(i) * math.Pi / (teeth * 2)
		rad := float32(7.4)
		if i%4 == 1 || i%4 == 2 {
			rad = 9.2
		}
		x, y := pt(r, 12+rad*float32(math.Cos(a)), 12+rad*float32(math.Sin(a)))
		if i == 0 {
			p.MoveTo(x, y)
		} else {
			p.LineTo(x, y)
		}
	}
	p.Close()
}

func iconSearch(p *ui.Path, r ui.Rect) {
	cx, cy := pt(r, 11, 11)
	p.Circle(cx, cy, 7*r.W/24)
	pathSegs(p, r, [4]float32{21, 21, 16.5, 16.5})
}

func iconLayers(p *ui.Path, r ui.Rect) {
	pathPoly(p, r, true, [2]float32{12, 3}, [2]float32{21, 8}, [2]float32{12, 13}, [2]float32{3, 8})
	pathPoly(p, r, false, [2]float32{3, 13}, [2]float32{12, 18}, [2]float32{21, 13})
}

func iconCloud(p *ui.Path, r ui.Rect) {
	pathPoly(p, r, false, [2]float32{17.5, 19}, [2]float32{9, 19})
	pathCube(p, r, 5.1, 19, 2, 15.9, 2, 12)
	pathCube(p, r, 2, 8.1, 5.1, 5, 9, 5)
	pathCube(p, r, 12.6, 5, 15.3, 7.1, 15.71, 10)
	p.LineTo(pt(r, 17.5, 10))
	pathCube(p, r, 20, 10, 22, 12, 22, 14.5)
	pathCube(p, r, 22, 17, 20, 19, 17.5, 19)
	p.Close()
}

func iconSliders(p *ui.Path, r ui.Rect) {
	pathSegs(p, r, [4]float32{4, 7, 14, 7}, [4]float32{4, 17, 8, 17}, [4]float32{14, 17, 20, 17})
	for _, c := range [][2]float32{{17, 7}, {11, 17}} {
		cx, cy := pt(r, c[0], c[1])
		p.Circle(cx, cy, 2.2*r.W/24)
	}
}

func iconRefresh(p *ui.Path, r ui.Rect) {
	p.MoveTo(pt(r, 21, 12))
	pathCube(p, r, 21, 17, 17, 21, 12, 21)
	pathCube(p, r, 7, 21, 3, 17, 3, 12)
	pathCube(p, r, 3, 7, 7, 3, 12, 3)
	pathCube(p, r, 14.8, 3, 17.2, 4, 18.4, 5.6)
	pathPoly(p, r, false, [2]float32{21, 3}, [2]float32{21, 9}, [2]float32{15, 9})
}

func iconInfo(p *ui.Path, r ui.Rect) {
	cx, cy := pt(r, 12, 12)
	p.Circle(cx, cy, 9*r.W/24)
	pathSegs(p, r, [4]float32{12, 11, 12, 16}, [4]float32{12, 8, 12, 8.01})
}

// Player glyphs (24×24 view box).

func iconPlay(p *ui.Path, r ui.Rect) {
	pathPoly(p, r, true, [2]float32{7, 4.5}, [2]float32{7, 19.5}, [2]float32{20, 12})
}

func iconPause(p *ui.Path, r ui.Rect) {
	pathRect(p, r, 6, 4.5, 4, 15)
	pathRect(p, r, 14, 4.5, 4, 15)
}

func iconPrev(p *ui.Path, r ui.Rect) {
	pathRect(p, r, 6, 5, 2.4, 14)
	pathPoly(p, r, true, [2]float32{20, 5.5}, [2]float32{20, 18.5}, [2]float32{9.5, 12})
}

func iconNext(p *ui.Path, r ui.Rect) {
	pathRect(p, r, 15.6, 5, 2.4, 14)
	pathPoly(p, r, true, [2]float32{4, 5.5}, [2]float32{4, 18.5}, [2]float32{14.5, 12})
}

func iconFullscreen(p *ui.Path, r ui.Rect) {
	pathSegs(p, r,
		[4]float32{4, 9, 4, 4}, [4]float32{4, 4, 9, 4},
		[4]float32{20, 9, 20, 4}, [4]float32{20, 4, 15, 4},
		[4]float32{4, 15, 4, 20}, [4]float32{4, 20, 9, 20},
		[4]float32{20, 15, 20, 20}, [4]float32{20, 20, 15, 20},
	)
}

func iconDanmaku(p *ui.Path, r ui.Rect) {
	pathRect(p, r, 3, 5, 18, 14)
	pathSegs(p, r, [4]float32{7, 10, 13, 10}, [4]float32{7, 14, 17, 14})
}

func iconMore(p *ui.Path, r ui.Rect) {
	for _, x := range []float32{5, 12, 19} {
		cx, cy := pt(r, x, 12)
		p.Circle(cx, cy, 1.8*r.W/24)
	}
}

func iconStar(p *ui.Path, r ui.Rect) {
	pathPoly(p, r, true,
		[2]float32{12, 3.5}, [2]float32{14.6, 8.8}, [2]float32{20.5, 9.7},
		[2]float32{16.2, 13.8}, [2]float32{17.2, 19.6}, [2]float32{12, 16.9},
		[2]float32{6.8, 19.6}, [2]float32{7.8, 13.8}, [2]float32{3.5, 9.7}, [2]float32{9.4, 8.8},
	)
}

// iconHeart is the favorites heart (filled via iconFill).
func iconHeart(p *ui.Path, r ui.Rect) {
	p.MoveTo(pt(r, 12, 20.5))
	pathCube(p, r, 5, 15.5, 2.5, 11.8, 2.5, 8.2)
	pathCube(p, r, 2.5, 5.2, 4.8, 3, 7.6, 3)
	pathCube(p, r, 9.6, 3, 11.2, 4.1, 12, 5.6)
	pathCube(p, r, 12.8, 4.1, 14.4, 3, 16.4, 3)
	pathCube(p, r, 19.2, 3, 21.5, 5.2, 21.5, 8.2)
	pathCube(p, r, 21.5, 11.8, 19, 15.5, 12, 20.5)
	p.Close()
}

// iconRecord is a clock with a counter-clockwise arrow (history).
func iconRecord(p *ui.Path, r ui.Rect) {
	cx, cy := pt(r, 12, 12)
	p.Circle(cx, cy, 8.2*r.W/24)
	pathSegs(p, r, [4]float32{12, 7.5, 12, 12}, [4]float32{12, 12, 15.5, 14})
}

// iconFolder is the local-files folder.
func iconFolder(p *ui.Path, r ui.Rect) {
	pathPoly(p, r, true, [2]float32{3, 6}, [2]float32{9, 6}, [2]float32{11, 8.5},
		[2]float32{21, 8.5}, [2]float32{21, 19}, [2]float32{3, 19})
}

// iconLink is a browser window with a chain link (network URL).
func iconLink(p *ui.Path, r ui.Rect) {
	pathRect(p, r, 3, 4.5, 18, 13)
	pathSegs(p, r, [4]float32{3, 8.5, 21, 8.5})
	cx, cy := pt(r, 15, 15)
	p.Circle(cx, cy, 3.4*r.W/24)
	pathSegs(p, r, [4]float32{12.6, 17.4, 17.4, 12.6})
}
