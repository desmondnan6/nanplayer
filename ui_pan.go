package main

import (
	"context"
	"errors"
	"runtime"
	"time"

	"github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"

	"github.com/arixbit/xiaomu-mobile/internal/library"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/pan"
	"github.com/arixbit/xiaomu-mobile/quarklogin"
)

// Set only on platforms with an isolated, interactive Quark login window.
var quarkWebLogin func(context.Context) (string, error)

func init() {
	if runtime.GOOS == "android" {
		quarkWebLogin = quarklogin.Login
	}
}

func (s *shell) quarkLoginButton(p *playerState, resume func()) {
	busy := s.settings.panWrite != nil
	message := p.openErr
	if busy {
		message = "正在等待夸克授权…"
	}
	ui.Text(message).Style(style.FontSize(15), style.TextColor(colText), style.TextAlign(style.Center), style.MaxLines(2))
	ui.Button("登录夸克").Disabled(busy).OnClick(s.action(func() {
		request := p.episodeCtx
		s.startQuarkLogin(request, func(message string) {
			if s.player != p || p.closing || request != p.episodeCtx {
				return
			}
			if message != "" {
				p.openErr = message
				return
			}
			// Android paused the player while the login Activity was on top.
			// Keep normal background/lock-screen pauses intact.
			if s.playbackInactive {
				p.needsQuarkLogin = false
				p.openErr = "已登录夸克，点重试继续播放"
				return
			}
			p.backgroundPaused = false
			resume()
		})
	}))
}

// Share the settings write lock. A cancelled form or episode cannot start
// another playback request when the native dialog eventually comes back.
func (s *shell) startQuarkLogin(parent context.Context, finish func(string)) {
	if s.settings.panWrite != nil || quarkWebLogin == nil {
		return
	}
	c := ui.Current()
	ctx, cancel := context.WithTimeout(parent, 5*time.Minute)
	done := make(chan func(), 1)
	s.settings.panWrite, s.settings.panCancel = done, cancel
	go logging.Guard("quarkLogin", func() {
		message := "无法完成夸克登录，请稍后重试"
		defer func() {
			done <- func() {
				defer cancel()
				s.settings.panCancel = nil
				s.settings.pan = s.svc.PanProviders()
				if errors.Is(ctx.Err(), context.Canceled) {
					return
				}
				if errors.Is(ctx.Err(), context.DeadlineExceeded) {
					message = "夸克登录超时，请重新登录"
				}
				finish(message)
			}
			c.Post(s.action(s.finishPanWrite))
		}()
		value, err := quarkWebLogin(ctx)
		switch {
		case err != nil || value == "":
			message = quarkLoginFailure(err)
		case ctx.Err() != nil:
			return
		case s.svc.PanSaveCredential(ctx, pan.ProviderQuark, value) != nil:
			message = "无法保存授权，请稍后重试"
		default:
			message = ""
		}
	})
}

// Display the failed step without exposing the provider's raw response.
func quarkLoginFailure(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "已取消登录"
	case errors.Is(err, errors.ErrUnsupported):
		return "当前系统无法隔离登录窗口，请到设置手动授权"
	case err == nil || errors.Is(err, quarklogin.ErrWindow):
		return "登录窗口未能返回授权，请重新打开"
	}
	switch library.Classify(err) {
	case library.ClassAuth:
		return "夸克网盘未接受本次授权，请等官网显示网盘文件后再确认"
	case library.ClassTimeout:
		return "夸克登录或验证超时，请重试"
	case library.ClassNetwork:
		return "无法连接夸克网盘验证账号，请检查网络后重试"
	default:
		return "夸克网盘返回的账号信息无法识别，未保存授权"
	}
}
