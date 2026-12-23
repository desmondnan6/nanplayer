package main

import (
	"math"
	"testing"

	"github.com/arixbit/xiaomu-mobile/internal/catalog"
	"github.com/egoist/mygo/ui"
)

func TestScrollEpisodeStripKeepsTwoEarlierChips(t *testing.T) {
	const chip, gap, view = 60, episodeGap, 5*60 + 4*episodeGap
	widths := make([]float32, 24)
	for i := range widths {
		widths[i] = chip
	}
	offset := episodeStripOffset(19, widths, gap, view)
	want := float32(17) * (chip + gap)
	if offset != want {
		t.Fatalf("equal chips should park the selection two places in, got %v want %v", offset, want)
	}
}

func TestEpisodeNumbersKeepTheirStandardWidth(t *testing.T) {
	for _, page := range []struct {
		name  string
		width int
		open  bool
	}{
		{name: "phone strip", width: 390},
		{name: "phone grid", width: 390, open: true},
		{name: "tablet strip", width: 834},
		{name: "tablet grid", width: 834, open: true},
		{name: "landscape panel", width: 240, open: true},
	} {
		t.Run(page.name, func(t *testing.T) {
			render := func(names []string) *ui.Tester {
				return ui.NewTester(func() {
					showEpisodeChoices(names, 0, page.open, nil, nil, float32(page.width), 0, false, func(int) {})
				}, float32(page.width), 300)
			}
			rect := func(tt *ui.Tester, label string) ui.Rect {
				t.Helper()
				box, ok := tt.Find(label)
				if !ok {
					t.Fatalf("missing episode %q", label)
				}
				return box
			}
			full := render([]string{"第1集", "第2集", "第3集", "第4集", "第5集", "第6集"})
			first, fifth := rect(full, "1"), rect(full, "5")
			if first.Y != fifth.Y || math.Abs(float64(first.W-fifth.W)) > 0.1 {
				t.Fatalf("five numbers should fit on one row in equal chips: first %+v fifth %+v", first, fifth)
			}
			if page.open && rect(full, "6").Y <= first.Y {
				t.Fatal("episode 6 should begin the second row of the grid")
			}
			few := render([]string{"第1集", "第2集"})
			exact := render([]string{"第1集", "第2集", "第3集", "第4集", "第5集"})
			if short, standard := rect(few, "1"), rect(exact, "1"); short.W != standard.W {
				t.Fatalf("a partial row stretched the first episode: %.1f, want %.1f", short.W, standard.W)
			}
		})
	}
}

func TestEpisodeGridReclaimsStripPeekWidth(t *testing.T) {
	const width, inset = 390, 16
	const contentEnd = width - inset
	names := []string{"1", "2", "3", "4", "5", "6", "7"}
	open := ui.NewSignal(false)
	tt := ui.NewTester(func() {
		ui.Dynamic(func() { showEpisodeChoices(names, 0, open.Get(), nil, nil, width-2*inset, inset, false, func(int) {}) })
	}, width, 180)
	fifth, fifthOK := tt.Find("5")
	sixth, sixthOK := tt.Find("6")
	// MyGo 1.0 Find returns the full box, including its clipped part.
	sixth = sixth.Intersect(ui.Rect{X: inset, W: width - 2*inset, H: 180})
	if !fifthOK || !sixthOK || sixth.Y != fifth.Y || sixth.W <= 0 || sixth.W >= fifth.W ||
		math.Abs(float64(sixth.X+sixth.W-contentEnd)) > 0.1 {
		t.Fatalf("the strip should show the first five chips and only a peek of the sixth: fifth %+v sixth %+v", fifth, sixth)
	}
	y := fifth.Y + fifth.H/2
	tt.FingerDown(ui.Point{X: 280, Y: y})
	tt.FingerMove(ui.Point{X: 260, Y: y})
	tt.FingerMove(ui.Point{X: 190, Y: y})
	tt.FingerUp(ui.Point{X: 190, Y: y})
	if scrolled, ok := tt.Find("6"); !ok || math.Abs(float64(scrolled.W-fifth.W)) > 0.1 {
		t.Fatalf("swiping should reveal the full sixth episode: %+v", scrolled)
	}

	open.Set(true)
	tt.Frame()
	expandedFifth, fifthOK := tt.Find("5")
	expandedSixth, sixthOK := tt.Find("6")
	right := expandedFifth.X + expandedFifth.W + episodeChipPadX + 1
	if !fifthOK || !sixthOK || expandedFifth.W <= fifth.W || math.Abs(float64(right-contentEnd)) > 0.1 ||
		expandedSixth.Y <= expandedFifth.Y {
		t.Fatalf("five expanded chips should fill the row, with the sixth on the next row: fifth %+v sixth %+v", expandedFifth, expandedSixth)
	}
}

func TestPortraitEpisodesFillTabletContentWidth(t *testing.T) {
	const width, inset = 1024, 16
	detail := catalog.Detail{Sources: []catalog.Source{{Episodes: []catalog.Episode{
		{Name: "一"}, {Name: "二"}, {Name: "三"}, {Name: "四"}, {Name: "五"}, {Name: "六"},
	}}}}
	for _, page := range []string{"player"} {
		t.Run(page, func(t *testing.T) {
			s := fakeShell()
			s.player = &playerState{detail: detail}
			tt := ui.NewTester(s.view, width, 1366)
			stripFifth, fifthOK := tt.Find("五")
			peek, peekOK := tt.Find("六")
			peek = peek.Intersect(ui.Rect{X: inset, W: width - 2*inset, H: 1366})
			if !fifthOK || !peekOK || stripFifth.Y != peek.Y || peek.W <= 0 || peek.W >= stripFifth.W ||
				math.Abs(float64(peek.X+peek.W-(width-inset))) > 0.1 {
				t.Fatalf("the strip should reach the right page margin with a peek of episode six: fifth %+v sixth %+v", stripFifth, peek)
			}
			if err := tt.Click("全部 ›"); err != nil {
				t.Fatal(err)
			}
			first, firstOK := tt.Find("一")
			fifth, fifthOK := tt.Find("五")
			sixth, sixthOK := tt.Find("六")
			right := fifth.X + fifth.W + episodeChipPadX + 1
			if !firstOK || !fifthOK || !sixthOK || first.Y != fifth.Y || sixth.Y <= fifth.Y || sixth.X != first.X ||
				math.Abs(float64(right-(width-inset))) > 0.1 {
				t.Fatalf("the expanded grid should fill the content width in five columns: first %+v fifth %+v sixth %+v", first, fifth, sixth)
			}
		})
	}
}

func TestExpandedLongTitleKeepsNumberedEpisodesInFiveColumns(t *testing.T) {
	const title = "2026年12月10日 年度特辑 纯享完整版 幕后花絮与嘉宾采访"
	const width = 240
	names := []string{"第1集", "第二集", "三", "４", "五", "六", title, "第7集"}
	tt := ui.NewTester(func() {
		showEpisodeChoices(names, 0, true, nil, nil, width, 0, false, func(int) {})
	}, width, 300)
	first, firstOK := tt.Find("1")
	fifth, fifthOK := tt.Find("五")
	sixth, sixthOK := tt.Find("六")
	long, longOK := tt.Find(title)
	last, lastOK := tt.Find("7")
	// The selected label is bold, so its text box can sit 1px lower
	// than its neighbours depending on font metrics; row membership
	// is what matters here.
	if !firstOK || !fifthOK || !sixthOK || math.Abs(float64(first.Y-fifth.Y)) > 1 || sixth.Y <= first.Y+1 ||
		math.Abs(float64(fifth.X+fifth.W+episodeChipPadX+1-width)) > 0.1 {
		t.Fatalf("the first five numbers must fill one row, with the sixth on the next row: first %+v fifth %+v sixth %+v", first, fifth, sixth)
	}
	if !longOK || !lastOK || !(sixth.Y < long.Y && long.Y < last.Y) ||
		long.W < width-2*episodeWideChipPadX-2 || long.H <= first.H || last.W != first.W {
		t.Fatalf("only the long title should fill its own row and wrap: first %+v title %+v last %+v", first, long, last)
	}
}

func TestExpandedNumberLabelsStayInFiveColumnsOnNarrowPanel(t *testing.T) {
	const width = 160
	names := []string{"第一百二十集", "一", "二", "三", "四", "五"}
	tt := ui.NewTester(func() {
		showEpisodeChoices(names, 0, true, nil, nil, width, 0, false, func(int) {})
	}, width, 300)
	second, secondOK := tt.Find("一")
	fifth, fifthOK := tt.Find("四")
	sixth, sixthOK := tt.Find("五")
	if !secondOK || !fifthOK || !sixthOK || second.Y != fifth.Y || sixth.Y <= fifth.Y ||
		math.Abs(float64(fifth.X+fifth.W+episodeChipPadX+1-width)) > 0.1 {
		t.Fatalf("numeric labels should keep five columns on a narrow panel: second %+v fifth %+v sixth %+v", second, fifth, sixth)
	}
}

func TestExpandedDigitLabelsOverThreeDigitsUseFullRows(t *testing.T) {
	const width = 390
	names := []string{"1", "02", "第123集", "１２４", "五", "1000", "20260905", "２０２６０９０６"}
	tt := ui.NewTester(func() {
		showEpisodeChoices(names, 0, true, nil, nil, width, 0, false, func(int) {})
	}, width, 300)
	first, found := tt.Find("1")
	if !found {
		t.Fatal("missing first episode")
	}
	for _, label := range []string{"02", "123", "１２４", "五"} {
		if box, ok := tt.Find(label); !ok || math.Abs(float64(box.Y-first.Y)) > 1 {
			t.Fatalf("short episode %q should fit on the first row: %+v", label, box)
		}
	}
	previous := first
	for _, label := range names[5:] {
		box, ok := tt.Find(label)
		if !ok || box.Y <= previous.Y || math.Abs(float64(box.W+2*episodeWideChipPadX+2-width)) > 0.1 || math.Abs(float64(box.H-first.H)) > 2 {
			t.Fatalf("long episode %q should fit on one full-width row: %+v", label, box)
		}
		previous = box
	}
}

func TestDatedEpisodesStayReadableOnPlayer(t *testing.T) {
	dates := []string{
		"2026-03-01", "2026-03-08", "2026-03-15", "2026-03-22",
		"2026-03-29", "2026-04-05", "2026-04-12", "2026-04-19",
	}
	eps := make([]catalog.Episode, len(dates))
	for i, name := range dates {
		eps[i].Name = name
	}
	row := float32(390 - 32)
	five := equalEpisodeChipWidth(row)

	s := fakeShell()
	s.player = &playerState{
		title:  "示例综艺",
		detail: catalog.Detail{Sources: []catalog.Source{{Name: "线路一", Episodes: eps}}},
	}
	player := ui.NewTester(s.view, 390, 844)
	assertWideEpisodeRow(t, player, dates, five, false)
	if err := player.Click("全部 ›"); err != nil || !s.player.epsOpen {
		t.Fatalf("全部 should expand the portrait player episodes: %v", err)
	}
	assertWideEpisodeRow(t, player, dates, five, true)
}

func TestLandscapeEpisodePanelUsesThePanelWidth(t *testing.T) {
	dates := []string{"2026-03-01", "2026-03-08", "2026-03-15", "2026-03-22"}
	eps := make([]catalog.Episode, len(dates))
	for i, name := range dates {
		eps[i].Name = name
	}
	s := fakeShell()
	s.player = &playerState{
		title: "示例综艺", fullscreen: true, rate: 1,
		detail: catalog.Detail{Sources: []catalog.Source{{Episodes: eps}}},
	}
	tt := ui.NewTester(s.view, 844, 390)
	if err := tt.Click("选集"); err != nil {
		t.Fatal(err)
	}
	first, ok := tt.Find(dates[0])
	second, secondOK := tt.Find(dates[1])
	picture := landscapePictureWidth(844, 0, 0)
	panel := float32(844) - picture
	if !ok || !secondOK || first.X < picture || first.W <= panel/5 {
		t.Fatalf("dates in the landscape panel should be wider than a five-column cell: first %+v second %+v picture %v", first, second, picture)
	}
	if second.Y <= first.Y || second.X != first.X || second.W != first.W {
		t.Fatalf("the panel should show dates one per row: %+v %+v", first, second)
	}
}

func assertWideEpisodeRow(t *testing.T, tt *ui.Tester, dates []string, five float32, open bool) {
	t.Helper()
	first, ok := tt.Find(dates[0])
	second, secondOK := tt.Find(dates[1])
	if !ok || !secondOK || first.W <= 0 || second.W <= 0 {
		t.Fatalf("dated episodes should stay readable: %+v %+v", first, second)
	}
	if open {
		if first.W <= five {
			t.Fatalf("opened dates should take more than a five-column cell: %+v five %v", first, five)
		}
		if second.Y <= first.Y || second.X != first.X || second.W != first.W {
			t.Fatalf("opened dates should use one column: first %+v second %+v", first, second)
		}
		return
	}
	if second.Y < first.Y-1 || second.Y > first.Y+1 {
		t.Fatalf("collapsed dates should stay on one scrolling row: %+v %+v", first, second)
	}
	if stride := second.X - first.X; stride <= five+episodeGap+1 {
		t.Fatalf("collapsed dates should be wider than the five-slot stride, stride %v five %v", stride, five)
	}
}
