// Design tokens from the finalized mobile prototype
// (~/workspace/xiaomu/mobile-prototype/index.html + MOTION.md) and the
// desktop palette (xiaomu-desktop cmd/xiaomu/theme.go). Style A:
// Apple-native floating controls with translucent tints.
package main

import (
	"image"
	"image/color"

	"github.com/egoist/mygo/plugins/glass"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const appBackground = "#0b1530"

// Palette (prototype :root + desktop darkBackdrop, verbatim values).
var (
	colBG          = s.Hex(appBackground)
	colText        = s.Hex("#f4f6fb")
	colMuted       = s.RGBA(206, 212, 228, 0.74)
	colFaint       = s.RGBA(168, 176, 198, 0.56)
	colAccent      = s.Hex("#FF5A40") // rgb(255,90,64)
	colAccentLt    = s.RGB(255, 174, 154)
	colAccentSft   = s.RGBA(255, 90, 64, 0.18)
	colAccentBrd   = s.RGBA(255, 90, 64, 0.45) // .chip.on / .ep.on border
	colGold        = s.RGB(252, 206, 98)
	colOK          = s.Hex("#3ecf8e")
	colLine        = s.RGBA(255, 255, 255, 0.09)
	colLineSoft    = s.RGBA(255, 255, 255, 0.07) // --flat-brd, row dividers
	colOptLine     = s.RGBA(255, 255, 255, 0.10) // .opt border-bottom
	colFlat        = s.Hex("#141a2e")
	colFlat2       = s.Hex("#1a2138")
	colPlaceholder = s.Hex("#1a2138")

	// Floating-control tints (prototype --glass-*).
	colGlassPanel  = s.RGBA(13, 17, 28, 0.84)
	colGlassSearch = s.RGBA(9, 14, 28, 0.62)
	colGlassBorder = s.RGBA(255, 255, 255, 0.13)
	colGlassBrd12  = s.RGBA(255, 255, 255, 0.12) // --glass-brd (tabbar)
	colGlassHi     = s.RGBA(255, 255, 255, 0.38) // --glass-hi top inset

	// Sheet / mask / detail-header tints (prototype .sheet/.mask/.dhead).
	colMask      = s.RGBA(4, 4, 12, 0.38)
	colSheetTop  = s.RGB(24, 30, 48)
	colSheetBot  = s.RGB(13, 17, 28)
	colSheetBrd  = s.RGBA(255, 255, 255, 0.16)
	colHandle    = s.RGBA(255, 255, 255, 0.50)
	colBackBtnBG = s.RGBA(10, 14, 26, 0.42)
	colBackBtnBd = s.RGBA(255, 255, 255, 0.16)
	colTextSh    = s.RGBA(0, 0, 0, 0.40)

	// Player bar gradients.
	colVideoBG       = s.RGB(0, 0, 0)
	colPlayerControl = s.RGBA(13, 17, 28, 0.45)
	colBarShade      = s.RGBA(0, 0, 0, 0.45)
	colBarShade2     = s.RGBA(0, 0, 0, 0.50)
)

func floatingChrome() (bg, border s.Color) {
	c := ui.Current()
	prefs := c.Preferences()
	bg, border = colGlassSearch, colGlassBorder
	if prefs.ReduceTransparency {
		bg = colFlat
	}
	if prefs.HighContrast {
		border = colGlassHi
	}
	return bg, border
}

func liquidGlassChrome(e ui.Element) ui.Element {
	c := ui.Current()
	bg, border := floatingChrome()
	e = e.Style(s.BorderWidth(1), s.BorderColor(border))
	if c.Preferences().ReduceTransparency {
		return e.Style(s.Background(bg))
	}
	return e.Material(glass.Glass{})
}

// sheetGradient is the bottom-sheet background (prototype .sheet).
var sheetGradient = ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
	{Color: colSheetTop, At: 0},
	{Color: colSheetBot, At: 1},
}}

// Player control-bar gradients (prototype .p-top / .p-bot).
var (
	topBarGradient = ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
		{Color: colBarShade, At: 0},
		{Color: s.Transparent, At: 1},
	}}
	botBarGradient = ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
		{Color: s.Transparent, At: 0},
		{Color: colBarShade2, At: 1},
	}}
)

// The ambient gradient varies only vertically. Sample it once so a scroll
// frame can use a texture instead of evaluating the stops for every pixel.
var backdropStops = [...]ui.GradientStop{
	{Color: colBG, At: 0},
	{Color: s.Hex("#1e2846"), At: 0.42},
	{Color: s.Hex("#4d3047"), At: 0.76},
	{Color: s.Hex("#1b1422"), At: 1},
}

// backdropColor is the page gradient at at, 0 at the top and 1 at the bottom.
func backdropColor(at float32) s.Color {
	if at <= 0 {
		return backdropStops[0].Color
	}
	if at >= 1 {
		return backdropStops[len(backdropStops)-1].Color
	}
	i := 0
	for i+1 < len(backdropStops) && at > backdropStops[i+1].At {
		i++
	}
	from, to := backdropStops[i], backdropStops[i+1]
	return from.Color.Mix(to.Color, (at-from.At)/(to.At-from.At))
}

var backdrop = func() *ui.Bitmap {
	const height = 512
	img := image.NewRGBA(image.Rect(0, 0, 1, height))
	for y := range height {
		c := backdropColor(float32(y) / (height - 1))
		img.SetRGBA(0, y, color.RGBA{R: c.R, G: c.G, B: c.B, A: c.A})
	}
	return ui.NewBitmap(img)
}()

func drawBackdrop(p *ui.Painter, r ui.Rect) {
	p.Image(backdrop, r, ui.FillBox)
}

// appTheme is Xiaomu's always-dark cinema theme, mirroring the
// desktop's appDarkTheme: DarkTheme + brand accent, with the
// prototype's text/surface colors so ui/mobile bars (BottomBar reads
// theme Surface/Accent/TextMuted) match the prototype.
func appTheme() *ui.Theme {
	th := ui.DarkTheme()
	th.Background = colBG
	th.Surface = colGlassPanel
	th.SurfaceHover = colFlat2
	th.SurfacePressed = colFlat2
	th.Border = colGlassBorder
	th.Text = colText
	th.TextMuted = colMuted
	th.Accent = colAccent
	th.AccentHover = s.RGB(255, 106, 80)
	th.AccentPressed = colAccent
	th.AccentText = s.RGB(255, 255, 255)
	th.InactiveAccent = colAccent
	th.Success = colOK
	return th
}
