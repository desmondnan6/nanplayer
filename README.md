# NanPlayer

NanPlayer 是基于开源项目 [小幕移动版 Xiaomu Mobile](https://github.com/arixbit/xiaomu-mobile)（MIT 许可证，见 [LICENSE](LICENSE)）二次开发的安卓聚合播放器。

主要改动：聚焦 Emby / Jellyfin / Plex 媒体库与网盘、WebDAV / SMB / FTP 文件服务器、IPTV 直播；SenPlayer 风格首页大图轮播与资源库、详情页与播放页；默认硬解、字幕与弹幕自动开启（弹幕聚合接口可配置）；去除影视源（TVBox）功能。不内置任何片源或默认配置，服务器与账号由使用者自己添加。

---

以下为上游小幕移动版原始 README，保留出处说明：

<p align="center">
  <img src="resources/icon.png" width="120" alt="小幕图标">
</p>

<h1 align="center">小幕移动版 Xiaomu Mobile</h1>

<p align="center">一个入口，聚合你的所有片源。</p>

<p align="center">
  小幕移动版是一款原生手机播放器。导入自备的 TVBox 配置或 IPTV 频道表后，可以跨站搜索、选集、续播和看直播。横屏播放时，可以边看片边选集或调弹幕。小幕不内置片源或默认配置，片源由使用者自己提供。
</p>

<p align="center">
  <a href="https://github.com/arixbit/xiaomu-mobile/releases"><img src="https://img.shields.io/github/v/release/arixbit/xiaomu-mobile?include_prereleases" alt="最新测试版"></a>
  <img src="https://img.shields.io/badge/Android-8.0%2B%20ARM64-3DDC84?logo=android&amp;logoColor=white" alt="Android 8.0+ ARM64">
  <a href="docs/ios-sideload.md"><img src="https://img.shields.io/badge/iOS-self--signing-555555?logo=apple" alt="iOS 自签指南"></a>
  <a href="https://github.com/arixbit/xiaomu-mobile/actions/workflows/ci.yml"><img src="https://github.com/arixbit/xiaomu-mobile/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI 状态"></a>
  <a href="LICENSE"><img src="https://img.shields.io/github/license/arixbit/xiaomu-mobile" alt="开源协议"></a>
</p>

**小幕桌面版**　移动版从桌面版移植了片源解析、本地播放代理和弹幕核心，并为触屏重新设计了界面。两端各自独立安装、运行和发版。想在 macOS、Windows 或 Linux 上使用，见 [小幕桌面版](https://github.com/arixbit/xiaomu-desktop)。

## 功能

- **自备片源**　粘贴配置链接或扫码导入 TVBox 配置，可保存和切换多套配置。
- **跨站搜索**　在主页输入片名，各来源的结果陆续显示，同名影片会合并展示。
- **选集与续播**　在播放页换来源、切线路或选集。首页「继续观看」可以接着上次的进度播放。
- **触屏播放**　横竖屏均支持左右拖动画面调进度，左侧上下滑调亮度，右侧上下滑调音量。右侧长按临时 2 倍速，左侧长按连续回退。前台播放时保持屏幕常亮。横屏提供 10 秒快进、快退和锁屏。
- **画中画**　视频播放时切到桌面或其他应用，系统允许时自动进入小窗。关闭小窗或无法进入时，后台播放会暂停。点返回退出播放页仍会停止播放。
- **弹幕匹配**　可按片名和集数手动搜索，结果显示来源图标与可加载数量。在同一次播放中选好弹幕后，连播和手动换集都会自动查找同一来源的对应分集。没有匹配时可手动改选。
- **Emby / Jellyfin 媒体库**　连接自己的服务器，直接浏览电影、剧集和自定义分类。观看进度会出现在首页「继续观看」。
- **IPTV 直播**　导入自备的 M3U 或 TXT 频道表，按分组浏览和收藏频道。

**快速上手**　在「设置 → 影视源」添加自备配置并切换当前片源，再回到「主页」搜索片名。在「设置 → 直播源」可以添加、启停或删除频道表，也可以在「直播」页直接导入。

**测试版范围**　小幕移动版专注于在线播放，产品范围不含本地视频播放、字幕功能和手动切换音轨。测试版暂不提供备份与恢复界面或日志导出。

**媒体库（开发版）**　在「设置 → 媒体库」添加 Emby 或 Jellyfin 账号，登录后底栏显示「媒体库」，点进去可浏览电影和剧集。「片库」里可以查看追剧和豆瓣榜单。支持直播放。小幕记录的进度显示在首页「继续观看」，点卡片可重新连接原服务器和账号。服务端转码暂未开放。

## 下载与安装

### Android

安卓版本需要 Android 8.0 或以上版本和 ARM64 设备。最新安装包见 [GitHub Releases](https://github.com/arixbit/xiaomu-mobile/releases)。

1. 到 [GitHub Releases](https://github.com/arixbit/xiaomu-mobile/releases) 下载 APK。发布页附有 `SHA256SUMS` 校验文件。
2. 在手机上打开 APK，按系统提示安装。如果系统询问，允许当前浏览器或文件管理器安装此来源的应用。
3. 之后在「设置 → 检查更新」里下载新版本，按系统提示覆盖安装。第一次需要允许小幕安装应用。

安卓版本通过 GitHub 直发 APK。自 `v0.0.2` 起，发布包使用固定签名，以支持后续覆盖升级。

### iPhone 与 iPad

打开 [GitHub Releases](https://github.com/arixbit/xiaomu-mobile/releases)，展开所选版本的 **Assets（附件）**，找 `xiaomu-<版本>.ipa`。如果附件加载完整后没有这个文件，该版本就没有公开的 iPhone / iPad 安装包。普通用户无需编译。

小幕不走 App Store。下载未签名 IPA 后，建议用 Mac 或 Windows 电脑上的 Sideloadly 和自己的免费 Apple 账号签名安装。签名有效期为 7 天，请在到期前续签。详见 [首次安装、更新和免电脑方案的限制](docs/ios-sideload.md)。小幕真机安装、播放与续签待验证。

## 界面预览

### 首页与片库

首页可以接着上次的进度播放，也能浏览实时热门。片库里的「我的追剧」集中显示已追剧目的进度，「豆瓣榜单」可按电影、电视、综艺、动画和纪录片浏览。

<table>
  <tr><th>首页</th><th>片库</th></tr>
  <tr>
    <td width="50%"><a href="docs/screenshots/home.webp?raw=true"><img src="docs/screenshots/home.webp" alt="小幕首页，继续观看展示横版电影剧照，实时热门的海报延伸到毛玻璃导航下方"></a></td>
    <td width="50%"><a href="docs/screenshots/library.webp?raw=true"><img src="docs/screenshots/library.webp" alt="小幕片库，我的追剧展示三张完整卡片和右侧可横滑的第四张，下面是豆瓣榜单"></a></td>
  </tr>
</table>

### 横屏播放与选集

![播放画面里一列火车驶过山湖，弹幕叠在画面上，右侧选集面板高亮第 3 集](docs/screenshots/episodes-landscape.webp)

### 竖屏播放

<table>
  <tr><th>选集与换源</th><th>弹幕匹配</th></tr>
  <tr>
    <td width="50%"><a href="docs/screenshots/episodes-portrait.webp?raw=true"><img src="docs/screenshots/episodes-portrait.webp" alt="竖屏播放页展开选集、可选源和线路，当前第 3 集、示例源 A 和线路一已高亮"></a></td>
    <td width="50%"><a href="docs/screenshots/danmaku-portrait.webp?raw=true"><img src="docs/screenshots/danmaku-portrait.webp" alt="竖屏上方是山湖列车的播放画面，下方展示当前弹幕来源、总数和其他匹配结果"></a></td>
  </tr>
</table>

### Emby 媒体库

在设置里连接 Emby 或 Jellyfin 后，底栏会出现「媒体库」。点进去就能按服务器原有的电影、剧集和自定义分类浏览。

<a href="docs/screenshots/emby-media-library.webp?raw=true"><img src="docs/screenshots/emby-media-library.webp" width="330" alt="小幕 Android 真机展示 Emby 媒体库的动画电影、华语电影、番剧和剧集分类，底栏高亮媒体库"></a>

首页和片库预览使用豆瓣电影 Top 250 的片名与封面，「继续观看」使用横版剧照。榜单顺序和观看进度为示例。媒体库为 Android 真机连接 Emby 后的截图。播放页使用生成的演示画面和示例弹幕。见[封面与剧照来源](docs/screenshots/credits.md)。

## 常见问题

**安装后没有影片？** 小幕的片源由用户自己提供。导入配置后，先确认配置可以访问并含有可用站点，再到主页搜索。

**播放卡住或失败？** 在播放页换一条线路或来源，也可以重新选择当前分集。片源是否可播取决于来源本身和设备支持的媒体格式。

**弹幕没显示？** 先检查播放页的「弹」按钮，再到弹幕匹配页手动搜索。集数留空可搜索全部分集。候选数量会随着请求完成逐项显示。

**怎么更新？** 安卓在「设置 → 检查更新」里直接下载，再按系统提示覆盖安装。第一次可能要允许小幕安装应用。也可从 [GitHub Releases](https://github.com/arixbit/xiaomu-mobile/releases) 手动下载。

**我的数据存在哪？** 配置、历史、收藏和播放偏好保存在本机。搜索、播放和弹幕匹配会访问对应服务。小幕不做遥测。

## 参与开发

欢迎通过 [Issues](https://github.com/arixbit/xiaomu-mobile/issues) 反馈问题，也欢迎提交 PR。报告问题时请写明手机型号、系统版本和复现步骤，省略配置地址、账号和其他凭证。

移动版用 Go 和 [MyGo](https://github.com/egoist/mygo) 构建界面与安装包。iOS 和 Android 优先使用 [mygo-player](https://github.com/arixbit/mygo-player)（libmpv），初始化或打开媒体失败时回退到系统播放器。两种播放器的媒体请求都经本机代理转发。JS 规则由 Goja 执行，Android 的 JAR 蜘蛛通过 Kotlin 桥在隔离服务中运行，仅支持通过宿主 `com.github.catvod.net.OkHttp` 受控访问公网 HTTP 或 HTTPS，使用独立网络栈的插件或加固包可能不兼容。私网、回环和本机地址仍然拒绝。

```sh
go install github.com/egoist/mygo/cmd/mygo@v1.0.0-beta.14
mygo doctor
sh scripts/mygo-android.sh dev -platform android
sh scripts/mygo-android.sh build -platform android
mygo build -platform ios/simulator
sh scripts/mygo-ios.sh
go test ./...
go vet ./...
```

Android 构建需要 SDK、NDK 和 JDK。仓库脚本会应用针对当前 MyGo 版本的 Android 补丁。iOS 构建需要 macOS 与 Xcode。`ios/simulator` 仅用于模拟器。构建真机 IPA 请用仓库脚本 `sh scripts/mygo-ios.sh`，它会加载 `scripts/ios-device.xcconfig`，确保播放器能从应用的 `Frameworks` 目录查找 Libmpv 依赖。`mygo.json` 已设置 `ios.distribution = "unsigned"`。

- [开发与提交约定](AGENTS.md)
- [移动端验证记录](docs/phase0.md)
- [维护者发包指南](docs/release.md)
- [片源接口](docs/source-interface.md)与[本机数据结构](docs/schema-v1.md)
- [CI 与移动端构建记录](https://github.com/arixbit/xiaomu-mobile/actions)

## 致谢

- [小幕桌面版](https://github.com/arixbit/xiaomu-desktop)提供了片源解析、本地代理、弹幕核心与交互参考。
- [MyGo](https://github.com/egoist/mygo)与 Egoist 提供了原生界面和移动端构建工具。
- 弹幕来源标识来自社区图标集，见[平台标识来源与许可](docs/danmaku-platform-marks.md)。

## 详细功能说明

<details>
<summary>展开查看详细功能说明</summary>

- **配置与规则**　点播主要使用用户导入的 TVBox 配置。移动版实现了 XML/JSON CMS、drpy2 JS、XBPQ 等规则，drpy2 的可用性取决于具体规则与宿主依赖。在 Android 上使用自备 JAR 前，请到「设置 → 影视源 → 站点」手动校验并授权，刷新后若包内容或声明的校验值发生变化，需重新确认。iOS 不支持 JAR 蜘蛛。
- **播放与手势**　横拖时先预览目标时间，松手才跳转。左右长按分别临时快进和回退，松手恢复原倍速。横屏打开选集或弹幕设置时，右侧面板与视频并排显示。
- **弹幕**　可以使用片源提供的弹幕，也可按片名和集数匹配。支持弹幕密度、字号、不透明度、延迟偏移和防挡字幕。也可以配置自己的弹弹play兼容服务。
- **直播**　支持自备 M3U 和 TXT 频道列表。

</details>

## 许可证

除另有声明的第三方材料外，小幕移动版采用 [MIT 许可证](LICENSE)。

## 免责声明

小幕只是播放器。它不提供、不收录、不分发任何影视内容。配置和规则由使用者自己提供，使用后果也由使用者自己承担。

## Star History

<a href="https://star-history.com/#arixbit/xiaomu-mobile&amp;Date">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="https://api.star-history.com/svg?repos=arixbit/xiaomu-mobile&amp;type=Date&amp;theme=dark">
    <source media="(prefers-color-scheme: light)" srcset="https://api.star-history.com/svg?repos=arixbit/xiaomu-mobile&amp;type=Date">
    <img alt="小幕移动版 GitHub Star 历史" src="https://api.star-history.com/svg?repos=arixbit/xiaomu-mobile&amp;type=Date">
  </picture>
</a>
