# 阶段 0 验证清单

下表记录 2026-12-04 开工时的验证情况。后续进展截至 2026-12-07：Android 已发布 [v0.0.2 测试版](https://github.com/arixbit/xiaomu-mobile/releases/tag/v0.0.2)，播放手势与弹幕匹配已在一台 Android 手机上人工试用。Android 的 jar 桥和 Goja 宿主已接入，规则兼容性仍按实际规则验证。CI 已构建 Android 安装包和 iOS 模拟器应用，iOS 真机自签链路和跨设备媒体格式矩阵待验证。

开工前验证：全部打勾或给出明确失败结论后，再排 MVP 任务。
状态口径：**本机已验** = 在 Linux 开发机上跑过并有输出；
**待设备** = 必须在真机/Mac 上验，编译通过不算；
**待定** = 等决策（D2–D12）定了再验。

| # | 验证项 | 状态 | 结果 / 备注 |
|---|---|---|---|
| 1 | iOS 免费账号出包冒烟：未签名 IPA → 免费账号重签、装机播 HLS、续签；另验本地通知、background 插件和 camera 权限弹窗 | 出包已验，待设备 | 2026-12-16 在 Mac 上用 `sh scripts/mygo-ios.sh` 生成真机包，见[实包记录](#ios-真机包复核)。自签、安装及运行未验证 |
| 2 | 安卓真机冒烟：`mygo dev -platform android` 跑通 videoplayer 播 HLS（经本地代理带 Referer）、弹幕叠加帧率、长列表滑动、横竖屏、后台恢复 | 待设备 | YiYi 暂无安卓真机（D4 待定）。本机 `mygo doctor` 报无 Android SDK |
| 3 | 格式矩阵：安卓真机 + iPhone 各一台测 HLS、MP4 H.264/HEVC、MKV 失败形态、多音轨默认轨、字幕自研渲染、倍速、seek、后台音频/锁屏控制 | 待设备 | 同上 |
| 4 | 本地代理在手机上跑通：proxy 包复用、iOS ATS 本地豁免、安卓明文白名单（127.0.0.1） | 待设备 | proxy 包在 android/ios GOOS 下编译已过（见第 5 项），运行时待真机 |
| 5 | `internal/` 全量移动 GOOS 构建：桌面 internal/ 23 个包在 `GOOS=android`、`GOOS=ios`（CGO_ENABLED=0）下编译 | **本机已验** | 2026-12-04：两目标均 `go build ./...` 退出 0，23 包全过，含 drpy（modernc.org/quickjs 在依赖图中）；桌面钉扎版与 v0.11.1 两个 mygo 版本都测过。**只是编译通过**，quickjs 在移动端运行时是否可用未验证，不要当结论用。注意：App 入口（main 包）不能这样裸交叉编译——MyGo 移动端需要 cgo 链接与宿主工程，本机实测 `GOOS=android go build` 在 mygo/internal/mobile 与 purego 处失败，必须走 `mygo build -platform` + SDK/Xcode。**2026-12-04 移植**：桌面仓 `internal/` @44ef569 整段移植进本仓（104 文件，仅 import 路径改名 + 依赖合并，见 PR）；移植后桌面 GOOS 下 `go vet ./...`、`go build ./...`、`go test ./internal/...` 23 包全过，android/ios GOOS 编译在本仓复验通过。移动端运行时（尤其 quickjs）仍未验证，待设备 |
| 6 | mygo-player 移动端移植 spike：安卓 libmpv arm64 .so + jniLibs 加载 + SW 渲染播 MKV；再 iOS framework + purego dlopen | 待设备 | 需要安卓真机与 Mac；spike 结果不阻塞 MVP 用 videoplayer 上线 |
| 7 | goja 跑通率：真实 drpy2 规则在 goja 上跑五条链路；QuickJS C 经 native module 最小构建摸底 | **本机已验（真实规则）** | 2026-12-04 fixture 级：桌面 testdata 五链路跑通，ES 探针 17 项全过。2026-12-04 真实规则复测（素材取自 dr_py 公开仓，只在本机临时目录的 goja 沙箱跑，未入仓；宿主 req 用真实 HTTP、pdfh/pdfa/pd 复用桌面语义）：4 条真实规则 × 五链路（init/home/category/detail/search/play），19/20 链路执行完成无引擎报错。规则 A（普通 CMS 型，模板继承）：init/home/category/detail/search 执行完成，category 返回「无数据」占位、search 空列表（站点侧无数据，非引擎错误），play 因无剧集数据未跑。规则 B（带加解密）：init/home 完成且分类真实，category 无数据占位、search 空列表，play 未跑。规则 C（GBK 编码）：五链路全部返回真实数据（分类/列表/详情/播放地址齐全，GBK 解码正常），search 空列表。规则 D（带加解密）：init/home 完成，category/search 报 `Identifier 'd' has already been declared`——规则一级/搜索代码字符串经 eval 执行时 goja 与 QuickJS 的作用域/重声明语义差异，宿主侧需对 eval 片段做作用域包装（引擎语义缺口，已定位）。真实第三方库均可跑：cheerio（ESM bundle，经转译装载）、crypto-js（MD5 正确；AES 口令模式需宿主提供 `crypto.getRandomValues`，补上后加解密往返正确）、jsencrypt（可加载可实例化）、gbk.js（encode/decode 往返正确）。装载层做法已验证：剥离 import 行 + 各库 IIFE 隔离作用域 + ESM export 改全局赋值。QuickJS C：本机 gcc 编出 qjs 并跑通 JS（桌面探针过）；MyGo native module 移动构建仍缺 Android NDK/Xcode，本机做不了，待设备链路。结论：goja + 宿主补 `crypto.getRandomValues` + eval 作用域包装可覆盖主流规则，JS 蜘蛛选型倾向 goja |
| 8 | jar 桥接摸底（安卓真机）：最小 Kotlin 桥加载真实 jar 跑五条链路、setReadOnly、md5 缓存、宿主契约对齐 | 待设备 | 需要安卓真机 |
| 9 | Guard 加固壳 jar 现象记录（只测不承诺） | 待设备 | 需要安卓真机；作为 D10 输入 |
| 10 | 统一源接口冻结（设计交付物） | **已冻结** | 2026-12-04：[docs/source-interface.md](source-interface.md) 已写（以现有 `source.Session` + `catalog` 类型为基线，八种源逐项映射，错误分类/超时取消/能力标记齐）。4 个开放点已按倾向定版（YiYi 2026-12-04），YiYi 2026-12-04 合并 PR #2，冻结生效 |
| 11 | 数据模型 schema v1 冻结（设计交付物） | **已冻结** | 2026-12-04：D11 已定多配置可切换（YiYi 拍板）；[docs/schema-v1.md](schema-v1.md) 已写（configs/sites/history/favorites/settings 等表、迁移规则、备份格式 v1、凭证只进 Secrets）。5 个开放点已按倾向定版（YiYi 2026-12-04），YiYi 2026-12-04 合并 PR #2，冻结生效 |
| 12 | 日志门面与脱敏规则定版 | **已定版待审** | 2026-12-04：[docs/logging.md](logging.md) 已写（slog 门面、按天轮转与保留上限、崩溃落盘、脱敏清单、与 httpx/源接口错误分类衔接）。3 个开放点（保留天数/单文件上限、崩溃堆栈全量、`log.level` 默认）待 YiYi 审 |
| 13 | GitHub Actions 出 iOS 包与安卓包 + SHA256 | 待 CI | 已有 Android 和 iOS 模拟器构建记录。新增未签名真机 IPA、固定签名 APK 与 IPA 的同次附件组合及合并校验，尚未运行远程流程。见[维护者发版步骤](release.md) |
| 14 | MyGo 版本确认：v0.11.1 是否含移动端、框架最低系统版本下限（供 D2） | **本机已验** | 2026-12-04：v0.11.1 module cache 含移动端代码（backend_mobile.go、internal/mobile/{android,ios}、cmd/mygo 的 ios.go/android.go/doctor_mobile.go、docs/mobile、examples/mobile），CLI `mygo 0.11.1` 可装可跑。最低系统版本下限文档未逐条核对，待 D2 定时确认 |

## 本机环境记录（2026-12-04，Linux VM）

- `mygo doctor`：go 1.27.4 ✓、bun ✓、gtk ✓；webkit ✗（桌面 Linux 用，与移动无关）；android 无 SDK（需 Android Studio 或 ANDROID_HOME）；无 Xcode（Linux 本机不可能，iOS 构建走 Mac）。
- 移动构建命令形态：`mygo build -platform ios` → `dist/ios-arm64/<slug>-<version>.ipa`；`-platform android` → `dist/android/<slug>-<version>.apk` + `.aab`；`mygo dev -platform ios|android` 真机/模拟器调试，`mygo devices` 列设备。

## iOS 真机包复核

2026-12-16，macOS arm64、Xcode 27.2、Go 1.27.4、MyGo v1.0.0-beta.13。原配置默认走 `app-store`，该版 `cmd/mygo/ios.go` 中 `buildIOS` 在编译前调用 `signingProfile`，经 `pickProfile` 匹配签名身份和描述文件。设置 `ios.distribution = "unsigned"` 后提前返回空 profile，跳过签名并由 `packIPA` 打包。实测日志为 `Not signing: ios.distribution is unsigned`。

- 首包解压后，`otool -L` 显示 Mobilempv 依赖 `@rpath/Libmpv.framework/Libmpv`，但主程序和 Mobilempv 的 `otool -l` 中 `LC_RPATH` 仅有 `/usr/lib/swift`。加入真机 xcconfig 后复查，Mobilempv 新增 `@executable_path/Frameworks`，与包内 Libmpv 位置一致。这是静态依赖检查，未在设备上复现加载行为。
- 基于 `fa5f6bd` 加本地改动重打 `xiaomu-0.1.5.ipa`，SHA256 为 `5fa87fdd4a79de164443ed44c06f3e7a3b2739e35ddb4acd0c3e8dca3026ed07`，仅用于本次本机验证。主包 `Payload/Xiaomu.app`，标识 `dev.arixbit.xiaomu`，最低 iOS 17.0。主程序、Mobilempv 和 Libmpv 均为 iOS arm64，两个框架的 `minos` 分别为 17.0（Mobilempv）和 16.0（Libmpv）。`codesign -dv` 均报未签名，未见描述文件、签名目录或 entitlement 文件。
