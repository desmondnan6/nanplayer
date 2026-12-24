// SenPlayer-style home hero: a full-bleed backdrop carousel over the
// current server's most-played movies and series, a glass server capsule and a lone
// heart for favorites, then large continue-watching cards.
package main

import (
	"fmt"
	"strings"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/mediaserver"
)

var homeHeroGradient = ui.LinearGradient{Angle: 180, Stops: []ui.GradientStop{
	{At: 0, Color: style.RGBA(11, 21, 48, 0.18)},
	{At: 0.45, Color: style.RGBA(11, 21, 48, 0)},
	{At: 0.76, Color: style.RGBA(11, 21, 48, 0.78)},
	{At: 1, Color: colBG},
}}

// homeHeroItems picks the carousel: the server's most-played
// movies and series (popular, hottest first) when available.
// Fallback is every library's latest items round-robin so one
// library cannot fill the whole carousel. Either way only Movie
// and Series titles enter — never single episodes — deduped,
// artwork-bearing items first, capped at 8 like the reference's
// dot row.
func homeHeroItems(popular []mediaserver.Item, libs []homeLibrary) []mediaserver.Item {
	seen := make(map[string]bool)
	var out []mediaserver.Item
	add := func(item mediaserver.Item) bool {
		if item.Type != "Movie" && item.Type != "Series" {
			return false
		}
		key := item.ID
		if key == "" {
			key = item.Name + "|" + item.Year
		}
		if item.Name == "" || seen[key] {
			return false
		}
		seen[key] = true
		out = append(out, item)
		return true
	}
	for _, item := range popular {
		add(item)
		if len(out) >= 8 {
			break
		}
	}
	if len(out) == 0 {
		for round := 0; len(out) < 8; round++ {
			// Progress means some library still has a round-th item,
			// even if it was an episode or a duplicate — later
			// rounds may still hold movies/series.
			progress := false
			for _, lib := range libs {
				if round >= len(lib.latest) {
					continue
				}
				progress = true
				add(lib.latest[round])
				if len(out) >= 8 {
					break
				}
			}
			if !progress {
				break
			}
		}
	}
	// Stable partition: items with artwork lead, order otherwise kept.
	var withArt, without []mediaserver.Item
	for _, item := range out {
		if item.ImageURL != "" || item.BackdropURL != "" || item.ThumbURL != "" {
			withArt = append(withArt, item)
		} else {
			without = append(without, item)
		}
	}
	return append(withArt, without...)
}

func heroTitle(item mediaserver.Item) string {
	if item.Type == "Episode" && item.SeriesName != "" {
		return item.SeriesName
	}
	return item.Name
}

func heroMetaLine(item mediaserver.Item) string {
	var parts []string
	if item.Year != "" {
		parts = append(parts, item.Year)
	}
	if len(item.Genres) > 0 {
		genres := item.Genres
		if len(genres) > 2 {
			genres = genres[:2]
		}
		parts = append(parts, strings.Join(genres, " / "))
	}
	if item.OfficialRating != "" {
		parts = append(parts, item.OfficialRating)
	}
	return strings.Join(parts, "  ·  ")
}

func heroOverview(item mediaserver.Item) string {
	overview := strings.TrimSpace(item.Overview)
	if overview == "" {
		return ""
	}
	title := heroTitle(item)
	if strings.HasPrefix(overview, "[") {
		return overview
	}
	return "[" + title + "]" + overview
}

func (s *shell) homeHero(insets ui.Insets) {
	c := ui.Current()
	width := c.Size().Peek().Width
	height := width * 1.42
	if height < 480 {
		height = 480
	}
	if height > 680 {
		height = 680
	}
	items := homeHeroItems(s.home.heroItems, s.home.mediaLibs)
	hero := ui.Box().Style(style.Width(style.Fill), style.Height(height),
		style.Background(colBG), style.Overflow(style.Clip), style.NoShrink(true))
	if len(items) > 0 {
		index := s.home.heroIndex % len(items)
		if index < 0 {
			index += len(items)
		}
		item := items[index]
		// SenPlayer hero uses the portrait poster full-screen;
		// landscape backdrops crop/blur badly at this height.
		art := item.ImageURL
		if art == "" {
			art = item.BackdropURL
		}
		if art == "" {
			art = item.ThumbURL
		}
		hero.Role(ui.RoleButton).Label(heroTitle(item))
		hero.OnPointer(func(ev ui.PointerEvent) {
			switch ev.Kind {
			case ui.PointerPress:
				s.home.heroTouchX, s.home.heroTouchY, s.home.heroSwiped = ev.X, ev.Y, false
			case ui.PointerRelease:
				dx, dy := ev.X-s.home.heroTouchX, ev.Y-s.home.heroTouchY
				if dx > 48 && dx > dy && dx > -dy {
					s.home.heroSwiped = true
					s.action(func() { s.home.heroIndex = (index - 1 + len(items)) % len(items) })()
				} else if dx < -48 && -dx > dy && -dx > -dy {
					s.home.heroSwiped = true
					s.action(func() { s.home.heroIndex = (index + 1) % len(items) })()
				}
			}
		})
		hero.OnClick(s.action(func() {
			if s.home.heroSwiped {
				s.home.heroSwiped = false
				return
			}
			s.openHomeItem(item)
		}))
		hero.Children(func() {
			if art != "" {
				mediaArtwork(s.home.mediaSession, strings.Replace(strings.Replace(art, "maxHeight=480", "maxHeight=1600", 1), "quality=80", "quality=90", 1), 1600).Style(
					style.Position(style.Absolute), style.Left(0), style.Right(0),
					style.Top(0), style.Bottom(0), style.Width(style.Fill), style.Height(style.Fill))
			}
			ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0),
				style.Top(0), style.Bottom(0), ui.GradientFill(homeHeroGradient)).PassThrough(true)
			s.heroTopControls(insets)
			ui.Column().Style(style.Position(style.Absolute), style.Left(20+insets.Left),
				style.Right(20+insets.Right), style.Bottom(16), style.Align(style.Center), style.Gap(7)).Children(func() {
				ui.Text(heroTitle(item)).Style(style.FontSize(34), style.FontWeight(style.Bold),
					style.TextColor(colText), style.TextAlign(style.Center), style.MaxLines(2),
					ui.TextShadow(0, 2, 10, style.RGBA(0, 0, 0, 0.55)))
				if meta := heroMetaLine(item); meta != "" {
					ui.Text(meta).Style(style.FontSize(14), style.TextColor(colText),
						style.TextAlign(style.Center), style.SingleLine(true), style.MaxLines(1))
				}
				if overview := heroOverview(item); overview != "" {
					ui.Text(overview).Style(style.FontSize(13.5), style.TextColor(colMuted),
						style.TextAlign(style.Center), style.MaxLines(2), style.Width(style.Fill))
				}
				if item.Rating > 0 || item.CriticRating > 0 {
					ui.Row().Style(style.Gap(14), style.Align(style.Center), style.Justify(style.Center)).Children(func() {
						if item.Rating > 0 {
							ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
								ui.Text("社区").Style(style.FontSize(11), style.FontWeight(style.Bold),
									style.TextColor(colText), style.Padding(3, 7),
									style.Background(style.RGBA(255, 255, 255, 0.16)), style.Radius(5))
								ui.Text(fmt.Sprintf("★ %.1f", item.Rating)).Style(style.FontSize(14),
									style.FontWeight(style.Bold), style.TextColor(colGold))
							})
						}
						if item.CriticRating > 0 {
							ui.Row().Style(style.Gap(5), style.Align(style.Center)).Children(func() {
								ui.Text("影评人").Style(style.FontSize(11), style.FontWeight(style.Bold),
									style.TextColor(colText), style.Padding(3, 7),
									style.Background(style.RGBA(255, 255, 255, 0.16)), style.Radius(5))
								ui.Text(fmt.Sprintf("%.0f%%", item.CriticRating)).Style(style.FontSize(14),
									style.FontWeight(style.Bold), style.TextColor(colGold))
							})
						}
					})
				}
				if len(items) > 1 {
					ui.Row().Style(style.Gap(7), style.Align(style.Center), style.Padding(4, 0, 0, 0)).Children(func() {
						for i := range items {
							dotCol := style.RGBA(255, 255, 255, 0.35)
							size := float32(7)
							if i == index {
								dotCol, size = colText, 8
							}
							dot := ui.Box().Key(i).Style(style.Width(size), style.Height(size), style.Radius(999),
								style.Background(dotCol), style.NoShrink(true)).
								Role(ui.RoleButton).Label(fmt.Sprintf("轮播第%d张", i+1))
							dot.OnClick(s.action(func() { s.home.heroIndex = i }))
						}
					})
				}
			})
		})
		return
	}
	// No carousel yet: brand hero with the same top controls, so the
	// page still opens like the reference while loading / signed out.
	hero.Children(func() {
		ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0),
			style.Top(0), style.Bottom(0), ui.GradientFill(homeHeroGradient)).PassThrough(true)
		s.heroTopControls(insets)
		ui.Column().Style(style.Position(style.Absolute), style.Left(24+insets.Left),
			style.Right(24+insets.Right), style.Bottom(36), style.Align(style.Center), style.Gap(8)).Children(func() {
			ui.Text("NanPlayer").Style(style.FontSize(34), style.FontWeight(style.Bold),
				style.TextColor(colText), style.TextAlign(style.Center))
			switch {
			case len(s.private.servers) == 0:
				ui.Text("添加 Emby / Jellyfin / Plex 服务器，海报墙会出现在这里。").Style(
					style.FontSize(14), style.TextColor(colMuted), style.TextAlign(style.Center))
			case s.home.mediaBusy:
				ui.Text("正在加载海报…").Style(style.FontSize(14), style.TextColor(colMuted),
					style.TextAlign(style.Center))
			case s.home.mediaErr != "":
				ui.Text(s.home.mediaErr).Style(style.FontSize(14), style.TextColor(colAccentLt),
					style.TextAlign(style.Center))
			default:
				ui.Text("这个服务器还没有电影或电视剧。").Style(style.FontSize(14), style.TextColor(colMuted),
					style.TextAlign(style.Center))
			}
		})
	})
}

// heroTopControls: glass server/user capsule on the left (tap to
// switch servers in 资源库), lone glass heart for favorites on the
// right — no big favorites card on the home page any more.
func (s *shell) heroTopControls(insets ui.Insets) {
	account, hasServer := s.currentHomeServer()
	label := "NanPlayer"
	if hasServer {
		label = account.Username
		if label == "" {
			label = account.ServerName
		}
	}
	ui.Row().Style(style.Position(style.Absolute), style.Left(16+insets.Left),
		style.Right(16+insets.Right), style.Top(insets.Top+12),
		style.Align(style.Center), style.Gap(10)).Children(func() {
		capsule := ui.Row().Style(style.Height(44), style.Align(style.Center), style.Gap(8),
			style.Radius(999), style.Padding(0, 16, 0, 12), style.NoShrink(true)).
			Role(ui.RoleButton).Label("当前服务器 " + label)
		liquidGlassChrome(capsule).Children(func() {
			if src := logoImage(); src != nil {
				ui.Image(func() ui.ImageSource { return src }).Style(
					style.Width(24), style.Height(24), style.Radius(6), style.NoShrink(true))
			}
			ui.Text(label).Style(style.FontSize(15), style.FontWeight(style.Bold),
				style.TextColor(colText), style.SingleLine(true), style.MaxLines(1))
		})
		capsule.OnClick(s.action(func() { s.tab = tabPrivate }))
		ui.Box().Style(style.Grow(1), style.Basis(0))
		heart := ui.Box().Style(style.Width(48), style.Height(48), style.Radius(999),
			style.Align(style.Center), style.Justify(style.Center), style.NoShrink(true)).
			Role(ui.RoleButton).Label("我的收藏")
		liquidGlassChrome(heart).Children(func() {
			iconFill(23, colAccent, iconHeart)
		})
		heart.OnClick(s.action(s.openFavorites))
	})
}

// homeContinueSection is the large-card continue-watching strip with
// the count entry into the record page, SenPlayer style.
func (s *shell) homeContinueSection() {
	if !showContinueSection(s.home.cw) {
		return
	}
	ui.Row().Style(style.Width(style.Fill), style.Padding(18, 16, 6, 16), style.Align(style.Center)).Children(func() {
		ui.Text("继续观看").Style(style.FontSize(19), style.FontWeight(style.Bold),
			style.TextColor(colText), style.Grow(1), style.Basis(0))
		ui.Text(fmt.Sprintf("%d ›", len(s.home.cw))).Style(style.FontSize(14), style.TextColor(colMuted),
			style.Padding(4, 4)).Role(ui.RoleButton).Label("全部记录").OnClick(s.action(func() {
			s.tab = tabRecord
			s.loadRecord()
		}))
	})
	ui.ScrollView().Style(style.Direction(style.Horizontal), style.Overflow(style.ScrollX),
		style.Width(style.Fill), style.Gap(12), style.Padding(4, 16, 6, 16)).Children(func() {
		for _, card := range s.home.cw {
			s.cwCardView(card)
		}
	})
}

// cwCardView: one large 16:9 card — still, ▶ position / duration and
// the progress bar over the artwork, title and episode below.
func (s *shell) cwCardView(card cwCard) {
	c := ui.Current()
	width := c.Size().Peek().Width
	insets := c.SafeArea().Peek()
	w := (width - insets.Left - insets.Right) * 0.72
	if w < 220 {
		w = 220
	}
	if w > 340 {
		w = 340
	}
	col := ui.Column().Style(style.Width(w), style.NoShrink(true), style.Gap(5)).
		Role(ui.RoleButton).Label(card.Title)
	col.Children(func() {
		art := ui.Box().Style(style.Width(w), style.Height(w*9/16), style.Radius(14),
			style.Background(colPlaceholder), style.Overflow(style.Clip))
		art.Children(func() {
			s.resumeArtwork(card).Style(style.Position(style.Absolute), style.Left(0), style.Right(0),
				style.Top(0), style.Bottom(0), style.Width(style.Fill), style.Height(style.Fill))
			ui.Box().Style(style.Position(style.Absolute), style.Left(0), style.Right(0),
				style.Bottom(0), style.Height(56), ui.GradientFill(botBarGradient)).PassThrough(true)
			if card.Position > 0 {
				label := "▶ " + formatClock(time.Duration(card.Position*float64(time.Second)))
				if card.Duration > 0 {
					label += " / " + formatClock(time.Duration(card.Duration*float64(time.Second)))
				}
				ui.Text(label).Style(style.Position(style.Absolute), style.Left(12), style.Bottom(12),
					style.FontSize(13), style.FontWeight(style.Bold), style.TextColor(colText),
					ui.TextShadow(0, 1, 4, style.RGBA(0, 0, 0, 0.6)))
			}
			ui.Box().Style(style.Position(style.Absolute), style.Left(12), style.Right(12), style.Bottom(5)).Children(func() {
				progressBar(card.Progress)
			})
		})
		ui.Text(card.Title).Style(style.FontSize(14), style.FontWeight(style.Bold), style.TextColor(colText),
			style.SingleLine(true), style.MaxLines(1))
		if card.Episode != "" {
			ui.Text(card.Episode).Style(style.FontSize(12), style.TextColor(colMuted),
				style.SingleLine(true), style.MaxLines(1))
		}
	})
	col.OnClick(s.action(func() { s.resumeCard(card) }))
}
