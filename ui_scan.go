package main

import (
	"errors"
	"strings"

	"github.com/egoist/mygo/plugins/camera"
	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
)

// scanState is the QR import overlay (D12): camera preview full-screen,
// first code read fills the import field and starts the import.
type scanState struct {
	cam  *camera.Camera
	err  string
	done bool
}

func (s *shell) openScan() {
	if s.win == nil {
		s.settings.notice = "扫码需要打开 NanPlayer 窗口"
		return
	}
	st := &scanState{}
	cam, err := camera.New(s.win, camera.Options{OnCode: func(code camera.Code) {
		text := strings.TrimSpace(code.Text)
		if text == "" {
			return
		}
		s.update(func() {
			if st.done {
				return
			}
			st.done = true
			s.settings.importLiveURL = text
			s.closeScan()
			s.startSettingsLiveImport()
		})
	}})
	if err != nil {
		if errors.Is(err, errors.ErrUnsupported) {
			s.settings.notice = "当前平台不支持扫码，先粘贴地址导入"
			return
		}
		st.err = "相机打不开：" + err.Error()
	}
	st.cam = cam
	s.scan = st
	s.update(func() {})
}

func (s *shell) closeScan() {
	if s.scan == nil {
		return
	}
	if s.scan.cam != nil {
		s.scan.cam.Destroy()
	}
	s.scan = nil
}

func (s *shell) scanView() {
	st := s.scan
	ui.Column().Style(style.Width(style.Fill), style.Height(style.Fill)).Children(func() {
		ui.Row().Style(style.Width(style.Fill), style.Padding(10, 16, 6, 16), style.Gap(10), style.Align(style.Center), style.NoShrink(true)).Children(func() {
			ui.Text("‹ 返回").Style(style.FontSize(16), style.TextColor(colText)).OnClick(s.action(func() {
				s.closeScan()
			}))
			ui.Text("扫码导入").Style(style.FontSize(16), style.FontWeight(600), style.TextColor(colText))
		})
		if st.err != "" {
			ui.Text(st.err).Style(style.FontSize(14), style.TextColor(colMuted), style.Padding(16, 16))
			return
		}
		if st.cam != nil {
			ui.WebView(st.cam).Style(style.Width(style.Fill), style.Height(style.Fill))
		}
		ui.Text("把直播源地址的二维码对准取景框").Style(style.FontSize(13), style.TextColor(colMuted), style.Padding(10, 16))
	})
}
