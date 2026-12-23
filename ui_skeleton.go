package main

import (
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	// Skeleton screens: static placeholder shapes matching the final
	// layout, shown while network data loads (replaces bare "加载中…"
	// text). No shimmer animation — zero redraw cost; shapes mirror the
	// real cells so content does not jump when it arrives.
)

func skelLine(w, h float32) {
	ui.Box().Style(s.Width(w), s.Height(h), s.Radius(4), s.Background(colPlaceholder))
}

func skelLineFill(h float32) {
	ui.Box().Style(s.Width(s.Fill), s.Height(h), s.Radius(4), s.Background(colPlaceholder))
}

// skelPosterGrid mirrors posterCell: 3/4.2 poster + one title line
// + one meta line, using two rows of the same grid.
func skelPosterGrid() {
	posterGrid().Children(func() {
		for i := range 2 * posterGridColumns() {
			ui.Column().Key(i).Style(s.Gap(4)).Children(func() {
				ui.Box().Style(s.Width(s.Fill), s.AspectRatio(3.0/4.2), s.Radius(9), s.Background(colPlaceholder))
				skelLineFill(11)
				skelLine(36, 10)
			})
		}
	})
}

// skelCWStrip mirrors cwCardView: 16:9 still + title + episode +
// progress bar, sized for 2.5 per row.
func skelCWStrip() {
	c := ui.Current()
	width := c.Size().Peek().Width
	insets := c.SafeArea().Peek()
	right, left := insets.Right, insets.Left
	w := (width-left-right-16)/2.5 - 10
	if w < 110 {
		w = 110
	}
	if w > 200 {
		w = 200
	}
	ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Width(s.Fill), s.Gap(10), s.Padding(4, 16, 4, 16)).Children(func() {
		for i := 0; i < 3; i++ {
			ui.Column().Key(i).Style(s.Width(w), s.NoShrink(true), s.Gap(4)).Children(func() {
				ui.Box().Style(s.Width(w), s.Height(w*9/16), s.Radius(9), s.Background(colPlaceholder))
				skelLine(w*0.8, 12)
				skelLine(w*0.5, 10)
				ui.Box().Style(s.Width(w), s.Height(3), s.Radius(2), s.Background(colPlaceholder))
			})
		}
	})
}

func skelChoiceChips(count int, width, height, radius float32) {
	for i := range count {
		ui.Box().Key(i).Style(s.Width(width), s.Height(height), s.Radius(radius), s.Background(colPlaceholder), s.NoShrink(true))
	}
}

// skelLiveRows mirrors liveChannelRow cards: wide logo slot + name/now
// lines in a radius-18 card.
func skelLiveRows() {
	for i := 0; i < 6; i++ {
		ui.Row().Key(i).Style(s.Margin(8, 16, 0, 16), s.Padding(12, 12), s.Gap(10), s.Align(s.Center), s.Background(colFlat), s.BorderWidth(1), s.BorderColor(colLineSoft), s.Radius(18)).Children(func() {
			ui.Box().Style(s.Width(liveLogoW), s.Height(liveLogoH), s.Background(colPlaceholder), s.NoShrink(true))
			ui.Column().Style(s.Grow(1), s.Basis(0), s.Gap(6)).Children(func() {
				ui.Box().Style(s.Width(s.Percent(45)), s.Height(14), s.Radius(4), s.Background(colPlaceholder))
				ui.Box().Style(s.Width(s.Percent(30)), s.Height(11), s.Radius(4), s.Background(colPlaceholder))
			})
		})
	}
}
