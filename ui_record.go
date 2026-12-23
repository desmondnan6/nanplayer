// 记录： every media playback record, newest first, finished titles
// included. Tapping a row resumes it exactly like continue-watching.
package main

import (
	"fmt"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/store"
)

type recordState struct {
	cards  []cwCard
	busy   bool
	loaded bool
	err    string
	read   uint64
	scroll *ui.ScrollState
}

func (s *shell) loadRecord() {
	if s.svc == nil {
		s.record.loaded = true
		return
	}
	s.record.busy = true
	s.record.err = ""
	s.record.read++
	read := s.record.read
	go logging.Guard("loadRecord", func() {
		rows, err := s.svc.PlaybackHistory(100)
		var media []store.History
		for _, row := range rows {
			if row.Kind == store.HistoryKindMedia {
				media = append(media, row)
			}
		}
		cards := cwCards(media)
		s.update(func() {
			if s.record.read != read {
				return
			}
			s.record.busy, s.record.loaded = false, true
			if err != nil {
				s.record.err = "记录没拉到，稍后再试。"
				return
			}
			s.record.cards = cards
		})
	})
}

func (s *shell) recordView() {
	if !s.record.loaded && !s.record.busy {
		s.loadRecord()
	}
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(10, 16, 6, 16), style.Gap(10),
			style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(1)).Children(func() {
				ui.Text("记录").Style(style.FontSize(19), style.FontWeight(style.Bold), style.TextColor(colText))
				if len(s.record.cards) > 0 {
					ui.Text(fmt.Sprintf("共 %d 条播放记录", len(s.record.cards))).Style(
						style.FontSize(12), style.TextColor(colMuted))
				}
			})
			label := "刷新"
			if s.record.busy {
				label = "加载中…"
			}
			chip(label, false).Style(style.MinHeight(38), style.Padding(8, 16)).
				Role(ui.RoleButton).Label("刷新记录").Disabled(s.record.busy).
				OnClick(s.action(s.loadRecord))
		})
		s.showResumeNotice()
		pageScroll().TrackScroll(keepScroll(&s.record.scroll)).Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(6, 16, tabPageBottomPadding, 16), style.Gap(14)).Children(func() {
				switch {
				case s.record.busy && len(s.record.cards) == 0:
					ui.Text("正在加载记录…").Style(style.FontSize(14), style.TextColor(colMuted), style.Padding(12, 0))
				case s.record.err != "":
					ui.Text(s.record.err).Style(style.FontSize(14), style.TextColor(colAccentLt), style.Padding(12, 0))
					ui.Button("重试").OnClick(s.action(s.loadRecord))
				case s.record.loaded && len(s.record.cards) == 0:
					ui.Column().Style(style.Width(style.Fill), style.Padding(32, 0), style.Gap(8), style.Align(style.Center)).Children(func() {
						iconBox(34, colFaint, iconRecord)
						ui.Text("还没有播放记录").Style(style.FontSize(16), style.FontWeight(style.Bold), style.TextColor(colText))
						ui.Text("播放过的影片会出现在这里，点一下接着看。").Style(
							style.FontSize(13), style.TextColor(colMuted), style.TextAlign(style.Center))
					})
				default:
					for _, card := range s.record.cards {
						s.recordRow(card)
					}
				}
			})
		})
	})
}

func (s *shell) recordRow(card cwCard) {
	row := ui.Row().Style(style.Width(style.Fill), style.Gap(12), style.Align(style.Center)).
		Role(ui.RoleButton).Label(card.Title)
	row.Children(func() {
		art := ui.Box().Style(style.Width(148), style.Height(148*9/16), style.Radius(12),
			style.Background(colPlaceholder), style.Overflow(style.Clip), style.NoShrink(true))
		art.Children(func() {
			s.resumeArtwork(card).Style(style.Position(style.Absolute), style.Left(0), style.Right(0),
				style.Top(0), style.Bottom(0), style.Width(style.Fill), style.Height(style.Fill))
			ui.Box().Style(style.Position(style.Absolute), style.Left(8), style.Right(8), style.Bottom(5)).Children(func() {
				progressBar(card.Progress)
			})
		})
		ui.Column().Style(style.Grow(1), style.Basis(0), style.MinWidth(0), style.Gap(4)).Children(func() {
			ui.Text(card.Title).Style(style.FontSize(15), style.FontWeight(style.Bold), style.TextColor(colText),
				style.SingleLine(true), style.MaxLines(1))
			if card.Episode != "" {
				ui.Text(card.Episode).Style(style.FontSize(12.5), style.TextColor(colMuted),
					style.SingleLine(true), style.MaxLines(1))
			}
			if card.Position > 0 {
				label := "看到 " + formatClock(time.Duration(card.Position*float64(time.Second)))
				if card.Duration > 0 {
					label += " / " + formatClock(time.Duration(card.Duration*float64(time.Second)))
				}
				ui.Text(label).Style(style.FontSize(12.5), style.TextColor(colMuted))
			}
			if card.UpdatedAt > 0 {
				ui.Text(time.Unix(card.UpdatedAt, 0).Format("2006-01-02 15:04")).Style(
					style.FontSize(12), style.TextColor(colFaint))
			}
		})
		ui.Text("›").Style(style.FontSize(18), style.TextColor(colMuted), style.NoShrink(true))
	})
	row.OnClick(s.action(func() { s.resumeCard(card) }))
}
