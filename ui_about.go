package main

import (
	"github.com/egoist/mygo"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

const projectURL = "https://github.com/xu619231923-hash/nanplayer"

func (s *shell) aboutPage() {
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(8, 16), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			backControl("返回").OnClick(s.action(s.goBack))
			ui.Text("关于 NanPlayer").Style(style.Grow(1), style.Margin(0, 40, 0, 0), style.TextAlign(style.Center), style.FontSize(17), style.FontWeight(style.Bold), style.TextColor(colText))
		})
		noticeBanner(s.settings.notice, 0, 8)
		pageScroll().Children(func() {
			ui.Column().Style(style.Width(style.Fill), style.Padding(0, 0, 24, 0)).Children(func() {
				s.brandBlock()
				ui.Text("当前版本 v"+appVersion).Style(style.FontSize(13), style.TextColor(colMuted), style.TextAlign(style.Center))
				ui.Text("NanPlayer 是一款免费开源的播放器，不内置片源。\n连接自己的媒体库、网盘或直播源开始播放。").
					Style(style.FontSize(13), style.TextColor(colMuted), style.FixedLineHeight(21), style.TextAlign(style.Center), style.Padding(16, 20))
				menuCard(func() {
					s.updateRow()
					divider(colLineSoft)
					s.aboutLink(iconLayers, "更新日志", "", "/releases")
				})
				menuCard(func() {
					s.aboutLink(iconCode, "项目源码", "GitHub", "")
					divider(colLineSoft)
					s.aboutLink(iconDanmaku, "问题反馈", "GitHub Issues", "/issues")
				})
				ui.Text("反馈时请注明版本和机型，隐去账号和密码。").
					Style(style.FontSize(12), style.TextColor(colMuted), style.FixedLineHeight(19), style.Padding(10, 22))
				ui.Text("© xu619231923-hash  ·  MIT License").Style(style.Padding(24, 0, 0, 0), style.FontSize(12), style.TextColor(colMuted), style.TextAlign(style.Center))
			})
		})
	})
}

func (s *shell) aboutLink(icon iconDraw, label, right, path string) {
	menuRow(icon, label, right).Role(ui.RoleButton).Label(label).OnClick(s.action(func() {
		s.settings.notice = ""
		if err := mygo.Shell.OpenExternal(projectURL + path); err != nil {
			s.settings.notice = "无法打开 GitHub，请稍后再试"
		}
	}))
}

func iconCode(p *ui.Path, r ui.Rect) {
	pathPoly(p, r, false, [2]float32{7, 7}, [2]float32{2, 12}, [2]float32{7, 17})
	pathPoly(p, r, false, [2]float32{17, 7}, [2]float32{22, 12}, [2]float32{17, 17})
	pathSegs(p, r, [4]float32{14, 4, 10, 20})
}
