# 统一源接口冻结（阶段 0 设计交付物）

本文记录阶段 0 的设计。之后确定的移动端范围已取消本地视频播放、字幕功能和手动切换音轨，正文中的相关条款留作历史记录。

状态：**开放点已按倾向定版（YiYi 2026-12-04），待 YiYi 审后冻结**。冻结前不写 MVP 源层代码。
依据：方案 v3 §4.5 第 1 项；形状向桌面已验证语义靠——本仓 `internal/` 已移植桌面核心，
下面每个类型、方法、错误都指到现有代码，不凭空设计。

## 0. 一页结论

移动端**不新造一套源接口**。桌面核心里已经有一套在跑的统一面：

- `internal/source.Session` 接口（Home / Category / Search / Detail / Play / Close）——
  五个方法、一个关闭，全部带 `context.Context`；
- `internal/catalog` 的结果类型（`Video` / `Page` / `Detail` / `Source` / `Episode` /
  `Playback` / `Stream`）——TVBox 的 `vod_*` 字段、`$$$` 分线、`#` 分集语义都在这里解完；
- `internal/source.Open` / `OpenContent` 按 `config.Site.Kind` 选适配器；
- `internal/library.Scan` 做跨站并发扇出，逐源结果与逐源错误分开投递；
- `internal/source` 的预算槽（Background 4 / Interactive 10 / Script 4）统一限流与取消。

冻结的决定只有三件：①这套面就是移动端的源接口，MVP 按它写，不再加第二套；
②错误分类按第 4 节收敛（现有代码是字符串错误 + 少数哨兵错误，移动端在聚合层归一）；
③八种源里桌面还没有统一面的三种（本地文件、Emby/Jellyfin、IPTV）和移动端新增的 jar，
按第 6 节的映射补齐，补齐方式逐项写明，缺口不藏着。

## 1. 接口定义（冻结签名）

以现有 `internal/source/source.go` 的 `Session` 为准，签名逐字冻结：

```go
// Session is the shared surface of every video source adapter.
type Session interface {
	Home(context.Context) (catalog.Page, error)
	Category(context.Context, string, int) (catalog.Page, error)
	Search(context.Context, string, int) (catalog.Page, error)
	Detail(context.Context, string) (catalog.Detail, error)
	Play(context.Context, string, catalog.Episode) (catalog.Playback, error)
	Close()
}
```

打开方式（现有 `source.Open` / `source.OpenContent`，冻结语义）：

```go
// Open initializes a site and returns its categories.
func Open(ctx context.Context, site config.Site, assets string) (Session, []catalog.Category, error)

// OpenContent opens a site for search or detail without requesting
// optional categories (CMS/pan-web skip the category fetch).
func OpenContent(ctx context.Context, site config.Site, assets string) (Session, error)
```

约定（现有代码行为，冻结）：

- **一个 Session = 一个站点的一次运行期**。调用与 `Close` 串行化（`catalog.Session` 内部有锁）；
  聚合层对每个站点任务开一个 Session、用完即关，不跨任务复用（`library.Scan` 的做法）。
- **分类只在 Open 时读一次**，随 Open 返回；首页推荐走 `Home`，没有首页的源由
  `source.Home` 兜底取前 3 个分类的第一页（现有函数，冻结）。
- **分页从 1 起**，`Page.HasNext` 表示「可能还有下一页」（CMS 按总页数、脚本按返回条数推断，
  现有 `readPage`/`cmsPage` 语义，不承诺精确总数）。
- **`Play` 的第一个 string 参数是线路名**（`Detail.Sources[i].Name`），第二个是该线路里的
  一集；返回的 `Playback` 是「站点给的结果」，还不是最终可播地址——`Parse`/`JX` 为真时
  要再过解析层（桌面 `internal/resolve`），`PanShare` 非空时要再过网盘展开（`pan` 包）。
  播放地址一律先经本地代理登记（架构第 3 项），本地文件直通。
- **所有方法都吃 ctx**，取消即停；不许在 Session 内部另起无 ctx 的长任务。

## 2. 统一结果类型（冻结，全部在 `internal/catalog`）

| 类型 | 字段（现有） | 语义 |
|---|---|---|
| `ID` | string（JSON 数字不丢精度） | 站点内的条目/分类 ID，跨源不通用 |
| `Category` | `ID, Name` | 分类（`type_id`/`type_name`） |
| `Video` | `ID, Name, Pic, Remarks, Year, Type, Content` | 列表/搜索一条（`vod_*`） |
| `Page` | `Videos []Video, HasNext bool` | 一页结果 |
| `Episode` | `Name, ID` | 一集；`ID` 是传回 `Play` 的不透明串 |
| `Source` | `Name, Episodes []Episode` | 一条线路（`$$$` 分线的一段） |
| `Detail` | `Name, Pic, Content, Year, Type, Sources []Source` | 详情 + 全部线路选集（`#` 分集已拆） |
| `Stream` | `Label, Quality, URL, Headers, Filename, NativePlayable, IsHLS, IsOriginal, Size` | 一集的可选清晰度/版本（网盘 4K 转码、原盘直链等） |
| `Playback` | `URL, Headers, Parse, JX, PlayURL, Danmaku, Filename, PanShare, Streams` | 取播放地址的结果（见下） |

`Playback` 各字段的冻结语义（现有 `catalog.ReadPlayback` / `DecodeDetail` 行为）：

- `URL` + `Headers`：可直接交给播放器（经代理）的地址与请求头；
- `Parse` / `JX` + `PlayURL`：`URL` 是网页地址，要过解析接口（配置里的 `parses`）才出媒体地址；
- `Danmaku`：站点给的弹幕提示串（弹幕包地址/标识），弹幕层据此自动匹配；为空则按片名走直连匹配；
- `Filename`：真实文件名（字幕哈希匹配、容器判断用）；
- `PanShare`：网盘分享链接，要过 `pan.ExpandShare` 展开成 `Streams`；
- `Streams`：多清晰度时由播放层按偏好挑（`pan.PickPreferredStream` 语义）。

**字幕提示**：`Playback` 现在没有字幕字段，桌面靠 `subtitle` 包按文件名哈希/片名在线匹配
（`subtitle.Candidate`）。冻结口径：字幕不进源接口，由播放层在拿到 `Filename` 后调字幕包；
将来某类源能直给字幕轨时，再给 `Playback` 加字段（向后兼容，只加不改）。
**已定**（YiYi 2026-12-04 按倾向定版）：Emby 多音轨/内封字幕轨的信息走
`mediaserver.Playback` 自己的结构（见第 6 节），不塞进 `catalog.Playback`。

## 3. 源的身份与能力标记

源在配置里的身份是 `config.Site`（`Key/Name/Type/API/Ext/Jar/Kind/Searchable`），
`Kind` 由 `config.Classify` 按 type/api/ext/脚本内容判定（现有 10 种 Kind，冻结）：

`xml`、`json`（CMS）、`drpy2`、`fongmi`、`xbpq`、`alist`、`panshare`、`panweb`、
`csp`（jar 类，桌面不支持）、`python`（不支持）、`unknown`。

能力标记冻结为三层，都从现有代码长出来：

1. **站点级**：`Site.SearchEnabled()`（配置的 `searchable` 标志，省略=可搜）——
   跨站搜索扇出前先过它；`Kind.Unsupported()`（csp/python/unknown）——导入时即标
   「不支持」，不进扇出。
2. **平台级**（移动端新增，冻结口径）：`csp`（jar）在安卓是「二期支持」、在 iOS 是
   「平台不支持」——同一个 Kind 在两个平台能力不同，能力判断必须带平台参数，
   不许把 jar 源在 iOS 上静默藏掉，要显示并给出原因（方案 §3.3 已定）。
   `drpy2`/`fongmi` 在 JS 引擎选型落定前标「待验证」（阶段 0 goja 已 fixture 级跑通，
   运行时待真机，见 phase0.md 第 7 项）。
3. **结果级**：`Playback.Parse/JX/PanShare/Streams` 决定播放层下一步走哪条链；
   `Stream.NativePlayable/IsHLS/IsOriginal` 决定播放器能不能直放。

## 4. 错误分类（冻结）

现状（事实）：各包返回的是 `fmt.Errorf` 字符串 + 少数哨兵错误
（`mediaserver.ErrBadLogin/ErrUnauthorized/ErrDirectPlay/ErrNotVideo`、
`pan.AuthRequiredError`、`subtitle.ErrTokenRequired`），没有统一分类。
桌面 UI 靠字符串给用户看原因。移动端冻结如下：

- **分类在聚合层做，不改各包的返回**。聚合层（`library.Scan` 的后继）把每个源的 error
  归一成六类，UI 只认分类 + 原始原因字符串：

| 分类 | 含义 | 归一依据（现有） |
|---|---|---|
| `network` 网络失败 | 连不上、HTTP 非 2xx、DNS/TLS | httpx/各包的 HTTP 错误、状态码错误 |
| `parse` 解析失败 | 返回不是预期格式、规则解不出 | JSON/XML 解码错误、脚本返回非 JSON |
| `unsupported` 源不支持此操作 | Kind 不支持、无此能力、需转码 | `Kind.Unsupported()`、`ErrDirectPlay`、`ErrNotVideo` |
| `timeout` 超时 | 超过单源时限或 ctx 取消 | `context.DeadlineExceeded`/`Canceled` |
| `auth` 需要登录 | 凭证失效、网盘未登录、缺 token | `ErrBadLogin`、`ErrUnauthorized`、`AuthRequiredError`、`ErrTokenRequired` |
| `platform` 平台不支持 | 本平台跑不了（如 iOS 的 jar） | 平台能力判断（第 3 节第 2 层） |

- **逐源失败原因**：跨站搜索/首页扇出时，每源一个结果槽——成功给 `Page`，
  失败给「分类 + 原因」，一源失败不拖垮其他源（`library.Event.Err` 的现有语义，冻结）。
  UI 在源列表上逐源显示原因（原型搜索页的源行形态与此对应）。
- **哨兵错误保留**，聚合层用 `errors.Is/As` 判类；判不出的归 `network` 或 `parse`
  并保留原文。**已定**（YiYi 2026-12-04 按倾向定版）：归一函数放 `library` 包
  （扇出就在那里）。

## 5. 超时与取消（冻结）

沿用桌面已验证的预算模型（`internal/source/budget.go` + `library` 常量）：

- 并发槽三档：Background 4（首页/追剧刷新/测速）、Interactive 10（用户搜索/详情）、
  Script 4（脚本引擎求值，锁序：先占前两档之一再占 Script）。数值是桌面实测值。
  **已定**（YiYi 2026-12-04 按倾向定版）：移动端先沿用不降（Script 保持 4）；
  复测触发条件：阶段 0 安卓真机冒烟测脚本源并发的帧率/耗时，明显卡顿再降。
- 单源时限：后台 12s、交互 8s（`library` 现有常量），超时即放弃该源并记 `timeout`。
- 取消：`source.WithCancelScope` 的原子取消标记 + ctx 传播，槽位释放不误放行同作用域的新任务；
  取消后等待 worker 退出并释放全部 Session（`Scan` 现有语义）。
- jar（安卓，二期）：Spider 方法同步阻塞，必须在后台线程池 + 软超时放弃结果（方案 §4.4 已定），
  归一到同一套超时语义：超时记 `timeout`，被放弃的调用不阻塞 UI。

## 6. 八种源的映射（逐项对现有代码）

| # | 源 | 现有实现 | 对接口的映射 | 缺口 |
|---|---|---|---|---|
| 1 | 本地文件 | 桌面 `cmd/xiaomu` 直接处理，无 internal 包 | **不走 Session**：本地文件是「条目」不是「站点」，播放入口统一对待（架构第 5 项），续播键按文件标识（schema 文档） | 移动端要新写文件选择/书签层；接口层无缺口 |
| 2 | Emby/Jellyfin | `mediaserver` 包（`Client`/`Session`/`Item`/`Page`/`Playback`，函数式 API） | **不硬套 Session**：它的分页是 offset（`Page.Next`）、层级是库→文件夹→条目、播放是 `DirectPlay`，与站点语义不同；移动端按它自己的 API 适配成「服务器源」，结果在 UI 层与 `Video` 对齐展示 | 无 Search 函数（要补或用 Children 过滤）；凭证存 Secrets（schema 文档）；Emby 和 Jellyfin 经底部「媒体库」浏览，沿用独立服务器会话，支持直播放和本机续播 |
| 3 | CMS（XML/JSON） | `catalog` 包 `OpenCMS`/`cmsSession`，`catalog.Session` | 原样实现 Session 五方法 | 无 |
| 4 | XBPQ | `xbpq.Session`（`Open` 返回分类） | 原样实现 Session 五方法 | 无 |
| 5 | drpy2 JS | `catalog.Session` 经 `drpy.Engine`（`init/home/homeVod/category/search/detail/play` 五链路） | 原样实现 Session 五方法 | 引擎：桌面 quickjs 不支持移动 GOOS；移动端换 goja（fixture 已跑通）或 QuickJS C，**运行时待真机验证**，接口不变 |
| 6 | jar（安卓） | 无（`KindCSP` 标不支持，桌面从不下载 jar） | 二期新增 Kotlin 桥适配器，实现同一 Session 五方法，Go 侧收 JSON 字符串解成 catalog 类型（方案 §4.4） | 全部待建；iOS 标 `platform` 不支持并显示原因 |
| 7 | IPTV | `iptv` 包（`Playlist/Channel/Stream/Source` + EPG），`config.Lives` 承载 | **不走 Session**：直播是「频道列表」不是「条目分页」；`config.LivePlaylist` 拉取解析，播放走 `Channel.Streams`（多线路），节目单走 `iptv.EPG` | 移动端 UI 层新写；频道收藏进 schema（见 schema 文档） |
| 8 | 网盘/AList | `alist.Session`（实现 Session 五方法）；`pan` 的 `ShareListSession`/`WebSiteSession`/`ShareSession`（实现 Session）；`pan` 客户端层 `ExpandShare/ResolvePlayback` | AList 与网盘站点原样实现 Session；分享链接经 `Playback.PanShare` → `pan.ExpandShare` 展开 | 网盘登录（WebView/cookie）在手机上的接法待趟，**二期**（方案已定）；凭证存 Secrets |

补充（现有代码里还有两类，冻结归属）：

- **FongMi 类蜘蛛**（`fongmi.Session`，Kind `fongmi`）：实现 Session 五方法，
  与 drpy2 同属脚本源，跟 JS 引擎选型一起走（二期）。
- **网页嗅探**（`resolve` 包）：不是源，是 `Playback.Parse` 之后的解析层，二期，
  不进本接口。

## 7. 聚合层（跨站搜索/首页）冻结语义

- 扇出单位是「配置里的一个站点」（多配置下先选当前配置，见 schema 文档）；
  `library.Scan` 的流式投递（`Event` 串行回调、逐源结果/错误/耗时、计数）是冻结形态，
  移动端 UI 按事件增量渲染，不等全部完成。
- 结果归属靠 `library.Entry`（Site + Config + Line）与 `Entry.Key()`
  （configURL+siteKey+api+ext）区分同 ID 不同源——**移动端沿用这个键**，
  schema 里历史/收藏的源归属与之对齐。
- 搜索缓存（`library.SearchCache`）、站点健康冷却（`Options.Skip/SkipDocs` 与
  `Event.Cooling/SkippedHealth`）是聚合层内部行为，冻结「有此行为」，参数实现时定。

## 8. 本文档不冻结的

- 播放器抽象（架构第 2 项）与代理路由（第 3 项）：按 AGENTS.md 粒度已定，
  细化在 MVP 播放层任务里，不在本文件。
- JS 引擎选型（goja vs QuickJS C）：阶段 0 真机/真规则结果定了再选，接口不受影响。
- 各包内部实现与桌面 UI 的会话缓存策略：桌面 `cmd/xiaomu` 的做法不带入，
  移动端按「任务级 Session、用完即关」起步。

## 定版记录（YiYi 2026-12-04 按倾向定版）

1. Emby 的多音轨/内封字幕轨信息不进 `catalog.Playback`、走 `mediaserver.Playback`
   自有结构——定版（见第 2 节）。
2. 错误归一函数放 `library` 包——定版（见第 4 节）。
3. Script 并发槽 4 先沿用不降，阶段 0 安卓真机冒烟复测（帧率/耗时）后再定——定版（见第 5 节）。
4. 本地文件与 IPTV 不套 Session 接口、只在播放入口统一——定版（见第 6 节）：
   本地文件是条目不是站点，播放入口统一对待；IPTV 是频道列表语义，不走条目分页。
