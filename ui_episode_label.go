package main

import (
	"math"
	"strings"
	"unicode/utf8"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
)

const (
	episodeGap          = 8
	episodeMaxColumns   = 5
	episodeChipMinWidth = 44
	episodeNextPeek     = 16
	episodeChipPadX     = 4
	episodeWideChipPadX = 8
	// Horizontal padding (8+8), the 1px border on each side, and 2px of
	// slack so the measured glyphs are not clipped.
	episodeContentExtra float32 = 20
	detailChipH         float32 = 36
)

// portraitEpisodeRowWidth is the width inside the 16pt page margins.
func portraitEpisodeRowWidth() float32 {
	c := ui.Current()
	width := c.Size().Peek().Width
	insets := c.SafeArea().Peek()
	right, left := insets.Right, insets.Left
	inner := width - left - right - 32
	if inner < 160 {
		inner = 160
	}
	return inner
}

// landscapeEpisodeRowWidth is the episode panel's content width. The
// drawer pads 8pt on each side and the safe-area inset on the right.
func landscapeEpisodeRowWidth() float32 {
	c := ui.Current()
	width := c.Size().Peek().Width
	insets := c.SafeArea().Peek()
	right, left := insets.Right, insets.Left
	picture := landscapePictureWidth(width, left, right)
	return max(episodeChipMinWidth, width-picture-right-16)
}

func episodeNames(eps []catalog.Episode) []string {
	names := make([]string, len(eps))
	// Shorten drive filenames only for display. Keep the original names
	// for history and for distinguishing two cuts of the same episode.
	first := make(map[string]int)
	for i, ep := range eps {
		names[i] = ep.Name
		if !strings.HasPrefix(ep.ID, "pan://") {
			continue
		}
		label := strings.ToUpper(seasonEpisodePattern.FindString(ep.Name))
		if label == "" {
			continue
		}
		if j, exists := first[label]; exists {
			names[j] = eps[j].Name
			continue
		}
		first[label] = i
		names[i] = label
	}
	return names
}

func equalEpisodeChipWidth(rowWidth float32) float32 {
	return (rowWidth - float32(episodeMaxColumns-1)*episodeGap) / episodeMaxColumns
}

func measureEpisodeWidths(names []string, standardWidth float32) []float32 {
	c := ui.Current()
	widths := make([]float32, len(names))
	for i, name := range names {
		// Measure the selected style so selection never changes the layout.
		span := ui.Span{Text: episodeChipLabel(name), Style: s.Of(s.FontSize(13), s.FontWeight(700))}
		textWidth := c.ShapeText(span.Text, span.Style, 0).Width
		widths[i] = standardWidth
		if textWidth+2*episodeChipPadX+2 > standardWidth+0.5 {
			widths[i] = float32(math.Ceil(float64(textWidth))) + episodeContentExtra
		}
	}
	return widths
}

// episodeStripOffset parks the selected chip inside the row,
// keeping up to two earlier chips beside it when they fit.
func episodeStripOffset(index int, widths []float32, gap, view float32) float32 {
	if index < 0 || len(widths) == 0 {
		return 0
	}
	if index >= len(widths) {
		index = len(widths) - 1
	}
	var origin float32
	for i := 0; i < index; i++ {
		origin += widths[i] + gap
	}
	start := origin
	included := 0
	for i := index - 1; i >= 0 && included < 2; i-- {
		step := widths[i] + gap
		if origin+widths[index]-(start-step) > view+0.5 {
			break
		}
		start -= step
		included++
	}
	if start < 0 {
		start = 0
	}
	return start
}

// The strip reveals the next chip. The expanded grid uses that space
// for the five regular columns, or lists long titles one per row.
func showEpisodeChoices(names []string, selected int, open bool, scroll *ui.ScrollState, revealed *int, rowWidth, inset float32, disabled bool, onPick func(int)) {
	chipRowWidth := rowWidth
	if !open && len(names) > episodeMaxColumns {
		chipRowWidth -= episodeGap + episodeNextPeek
	}
	standardWidth := equalEpisodeChipWidth(chipRowWidth)
	widths := measureEpisodeWidths(names, standardWidth)
	pick := func(i int, el ui.Element) {
		el.OnClick(func() {
			onPick(i)
		})
	}
	if open {
		ui.Box().Style(s.Columns(s.Repeat(episodeMaxColumns, s.Fr(1))), s.Gap(episodeGap), s.Padding(2, inset), s.Width(rowWidth+2*inset), s.AlignSelf(s.Start)).Children(func() {
			for i, name := range names {
				span, padX, chipWidth := 1, float32(episodeChipPadX), standardWidth
				label := episodeChipLabel(name)
				longDigits := utf8.RuneCountInString(label) > 3 && strings.Trim(label, "0123456789０１２３４５６７８９") == ""
				wideTitle := widths[i] > standardWidth && !isEpisodeNumberLabel(label)
				if longDigits || wideTitle {
					span, padX, chipWidth = episodeMaxColumns, episodeWideChipPadX, rowWidth
				}
				el := episodeChoice(name, i == selected, true, widths[i] > chipWidth, 0, padX, disabled).Style(s.ColumnSpan(int16(span)))
				pick(i, el)
			}
		})
		return
	}
	if scroll != nil && revealed != nil && *revealed != selected {
		*revealed = selected
		scroll.ScrollTo(episodeStripOffset(selected, widths, episodeGap, rowWidth), 0)
	}
	ui.ScrollView().Style(s.Direction(s.Horizontal), s.Overflow(s.ScrollX), s.Width(rowWidth), s.AlignSelf(s.Start), s.Height(detailChipH), s.Gap(episodeGap), s.Margin(0, inset)).Scrollbars(false).TrackScroll(scroll).Children(func() {
		for i, name := range names {
			padX := float32(episodeChipPadX)
			if widths[i] > standardWidth {
				padX = episodeWideChipPadX
			}
			el := episodeChoice(name, i == selected, false, false, widths[i], padX, disabled)
			pick(i, el)
		}
	})
}

func episodeChoice(name string, selected, fill, wrap bool, width, padX float32, disabled bool) ui.Element {
	bg, fg, brd := s.RGBA(255, 255, 255, 0.07), colText, s.RGBA(255, 255, 255, 0.08)
	if selected {
		bg, fg, brd = colAccentSft, colAccentLt, colAccentBrd
	}
	chip := ui.Row().Style(s.Align(s.Center), s.Justify(s.Center), s.Background(bg), s.BorderWidth(1), s.BorderColor(brd), s.Radius(12), s.NoShrink(true))
	if disabled {
		chip.Disabled(true)
	}
	if wrap {
		chip.Style(s.Padding(8, padX))
	} else {
		chip.Style(s.Height(detailChipH), s.Padding(0, padX))
	}
	if fill {
		chip.Style(s.Width(s.Fill))
	} else {
		chip.Style(s.Width(width))
	}
	label := episodeChipLabel(name)
	chip.Children(func() {
		text := ui.Text(label).Style(s.Width(s.Fill), s.FontSize(13), s.TextColor(fg), s.TextAlign(s.Center))
		if selected {
			text.Style(s.FontWeight(s.Bold))
		}
		if !wrap {
			text.Style(s.SingleLine(true), s.MaxLines(1))
		}
	})
	return chip
}
