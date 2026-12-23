// NanPlayer 入口（原小幕移动版，包名保持不变以便覆盖更新）。
//
// 启动接线在 internal/app.Bootstrap：私有目录 → 日志 → 数据层 →
// 播放服务。UI 骨架在 ui_shell.go / ui_home.go（四页导航壳 + 主页
// 真实数据），页面按方案分期实现，见 docs/phase0.md 与仓库
// AGENTS.md。UI 代码住 package main 而非 internal/：ui 包传递依赖
// mygo 根包，android/ios 的 CGO_ENABLED=0 交叉编译过不了（同
// secrets 适配器放 main 的原因，docs/phase0.md #5）。
package main

import (
	"errors"
	"log"
	"path/filepath"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"

	_ "github.com/arixbit/xiaomu-mobile/apkinstall"
	"github.com/arixbit/xiaomu-mobile/internal/app"
	"github.com/arixbit/xiaomu-mobile/internal/logging"
	"github.com/arixbit/xiaomu-mobile/internal/secrets"
	_ "github.com/arixbit/xiaomu-mobile/locales"
	_ "github.com/arixbit/xiaomu-mobile/playbackcontrols"
)

// mygoSecrets adapts mygo.Secrets (iOS Keychain, Android
// Keystore-encrypted storage) to secrets.Store. It lives in
// package main because internal/... must cross-compile for
// android/ios with CGO_ENABLED=0, which cannot link MyGo's mobile
// glue (docs/phase0.md #5); Bootstrap degrades to an in-memory
// store when the platform store is unreachable.
type mygoSecrets struct{}

func (mygoSecrets) Get(key string) (string, bool, error) {
	value, err := mygo.Secrets.Get(key)
	if errors.Is(err, mygo.ErrSecretNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return string(value), true, nil
}

func (mygoSecrets) Set(key, value string) error {
	return mygo.Secrets.Set(key, []byte(value))
}

func (mygoSecrets) Delete(key string) error {
	return mygo.Secrets.Delete(key)
}

// application holds the wired services for the UI layer.
var application *app.App

func main() {
	defer logging.Crash()

	secrets.RegisterPlatform(func() secrets.Store { return mygoSecrets{} })

	// PathUserData is the app-private data directory (created on
	// first use): on Android the host sets HOME/XDG_CONFIG_HOME to
	// the app's filesDir, on iOS it resolves inside the app
	// container. If it cannot be resolved, Bootstrap falls back to
	// a temp directory instead of failing the launch.
	dir, err := mygo.App.Path(mygo.PathUserData)
	if err != nil {
		dir = ""
	}
	a, err := app.Bootstrap(dir)
	if err != nil {
		log.Fatal(err)
	}
	application = a
	// OnQuit runs after the event loop stops; Close is idempotent,
	// so the deferred call only covers exits that skip OnQuit.
	defer a.Close()
	mygo.App.OnQuit(func() { a.Close() })

	sh := newShell(a)
	mygo.Native("playbackcontrols").On("pictureInPicture", sh.pictureInPictureEvent)
	mygo.App.OnDidResignActive(sh.playbackResigned)
	mygo.App.OnDidBecomeActive(sh.playbackForeground)
	mygo.Power.OnSuspend(sh.playbackSuspended)
	mygo.Power.OnLockScreen(func() { sh.setPlaybackInactive(true) })
	mygo.App.OnActivate(sh.playbackActivated)
	mygo.App.WhenReady(func() {
		if cacheDir, err := mygo.App.Path(mygo.PathCache); err == nil && cacheDir != "" {
			posters.diskDir = filepath.Join(cacheDir, "posters")
		}
		mygo.SystemBars.SetStyle(mygo.BarStyleLight)
		sh.win = mygo.NewWindow(mygo.WindowOptions{
			Title:           "NanPlayer",
			Width:           420,
			Height:          800,
			BackgroundColor: appBackground,
			Content:         ui.View(sh.view),
		})
		sh.win.OnClosed(func() {
			if p := sh.player; p != nil {
				sh.player = nil
				if p.cancel != nil {
					p.cancel()
				}
				sh.teardownEngine(p)
			}
		})
		sh.loadHome()
	})
	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
