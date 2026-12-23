# 日志门面与脱敏规则定版（阶段 0 第 12 项）

状态：**定版待 YiYi 审**。依据：AGENTS.md 第 6 项（无遥测日志）、方案 v3 §4.5 第 6 项；
形状向桌面已验证口径靠——桌面现有日志实践只有一处结构化日志（`internal/httpx` 的
慢请求 slog），移动端门面直接长在它上面，不另起一套。只写文档，不写实现代码；
实现排在 MVP 阶段按本文件落地。

## 0. 一页结论

- **无遥测**：日志只写本机文件，不收集、不上报、没有远程通道（桌面已定，移动沿用）。
- **门面 = 标准库 `log/slog` + 一层薄封装**：新包 `internal/logging` 提供初始化、
  分级函数、脱敏 helper 和崩溃捕获；各包只调门面，不直接 `slog.New`、不直接写文件。
- **格式与桌面一致**：JSON 行（`slog.NewJSONHandler`），字段命名沿用桌面 httpx 的
  慢请求日志（`method/url/host/status/*_ms/error`），慢请求阈值沿用 500ms。
- **与桌面的差异只有两处**：①桌面写 `os.Stderr`，移动端没有控制台，改写 App 私有
  目录下的日志文件（按天轮转 + 保留上限，见第 3 节）；②桌面没有崩溃落盘，移动端
  补 panic 捕获写盘（见第 4 节）。其余口径（级别、脱敏、字段）与桌面同源。
- **第一版不做导出入口**（YiYi 2026-12-04 裁剪）：日志文件留在 App 私有目录，
  用户报 bug 时由 YiYi 指导用文件管理器/电脑取出（见第 7 节）。

## 1. 桌面现状（事实，移植代码里已有）

- `internal/httpx.TracingRoundTripper` 是桌面唯一的结构化日志点：请求总耗时
  ≥ `DefaultSlowThreshold`（500ms）时打一条 `Warn` 级 JSON 日志到 `os.Stderr`，
  字段：`method`、`url`（脱敏后）、`host`、`status`、`conn_reused`、`bytes`、
  `dns_ms`、`tcp_ms`、`tls_ms`、`ttfb_ms`、`transfer_ms`、`total_ms`，失败时加 `error`。
  注入点已现成：`TracingOptions.Logger`（nil 时用默认 JSON logger，`LevelWarn`）。
- URL 脱敏已有实现：`httpx.SanitizeURL` 只留 `scheme://host/path`，去掉 userinfo、
  query、fragment——注释原话就是防 token/cookie 进日志。移动端直接复用，不重写。
- `cmd/xiaomu/main.go` 只用过一次标准库 `log.Fatal`（启动失败退出）；桌面没有日志
  文件、没有轮转、没有 panic recover。移动端这三样是新增，口径在下面定死。

## 2. 门面 API 形状（冻结草案）

包：`internal/logging`。签名草案（实现时逐字靠拢，字段名不许各包自创）：

```go
package logging

// Options 控制落盘与级别；零值走默认（见第 3 节数值）。
type Options struct {
    Level slog.Level // 默认 Info；settings 的 log.level 可调（见第 6 节）
}

// Init 在 App 启动最早处调用一次：打开当日日志文件、起异步写盘 goroutine、
// 装崩溃捕获。dir 是 App 私有目录下的 logs/（由宿主层给，见第 3 节）。
func Init(dir string, opts Options) error

// 分级函数：各包只调这四个，不直接持有 *slog.Logger 写业务日志。
func Debug(ctx context.Context, msg string, attrs ...slog.Attr)
func Info(ctx context.Context, msg string, attrs ...slog.Attr)
func Warn(ctx context.Context, msg string, attrs ...slog.Attr)
func Error(ctx context.Context, msg string, attrs ...slog.Attr)

// Logger 返回门面背后的 *slog.Logger，仅供已有注入点用（如 httpx 的
// TracingOptions.Logger），业务代码不要绕过分级函数直接用它打日志。
func Logger() *slog.Logger

// 脱敏 helper（见第 5 节）：所有 URL、错误、请求头进日志前必须过这里。
func URL(u *url.URL) slog.Attr   // 值 = httpx.SanitizeURL(u)
func Err(err error) slog.Attr    // 值 = 脱敏后的错误字符串（见 5.3）
func Host(u *url.URL) slog.Attr  // 只记 host

// Guard 包住 goroutine 入口：panic 时写一条 Error（含堆栈）再按原语义
// 重新 panic / 吞掉，边界见第 4 节。
func Guard(name string, fn func())
```

级别使用边界（冻结）：

| 级别 | 用在哪 | 例 |
|---|---|---|
| Debug | 开发期排查，正式包默认关 | 规则解析中间结果、缓存命中细节 |
| Info | 生命周期与关键动作成功 | App 启动/退出、配置加载完成（记配置数不记地址全文）、源打开成功、播放开始 |
| Warn | 降级但不影响主流程 | 慢请求（httpx 现有）、单源超时被放弃、弹幕匹配失败 |
| Error | 用户可见的失败与崩溃 | 播放失败、库迁移失败、panic 捕获 |

规矩：同一件事只打一条；逐源失败在聚合层打（见第 6 节），不在每个适配器里重复打。

## 3. 落盘位置、格式、轮转（冻结数值，依据附后）

- **位置**：App 私有目录下 `logs/`（iOS 放 App 容器内可清理区，不进 Documents、
  不进 iCloud 备份面——与 schema-v1 的存储布局口径一致；安卓放内部存储私有目录）。
  具体路径由宿主层（MyGo 移动宿主）在启动时传给 `logging.Init`，门面不自己拼平台路径。
- **文件名**：`xiaomu-YYYY-MM-DD.log`，按本地日期切分；跨天自动换新文件。
- **格式**：JSON 行，一行一条，与桌面 httpx 的 `slog.NewJSONHandler` 输出同形
  （`time/level/msg` + 结构化字段），桌面已有日志的字段名原样沿用。
- **轮转与上限**：
  - 单文件上限 5 MiB，超限在同日内滚动为 `xiaomu-YYYY-MM-DD.1.log`、`.2.log`…；
  - 保留最近 7 天（含当天），更早的在启动时和跨天时删除；
  - 总量上限约 20 MiB（7 天 × 单日滚动叠加的实际天花板，超限从最旧文件删）。
  - 依据：手机存储敏感，日志只为「用户报 bug 时能回看最近一周」服务；桌面无文件
    轮转可抄，数值按这个用途取小。**待 YiYi 审**：保留天数 7 与单文件 5 MiB 可调。
- **写盘方式**：异步——门面把记录投进有界队列（容量实现时定，建议 1024），
  单 goroutine 顺序写盘；队列满时丢 Debug/Info、保 Warn/Error，不阻塞调用方
  （见第 6 节性能约束）。进程退出前 flush 一次。

## 4. 崩溃落盘（冻结边界）

- **顶层**：`main` 入口 defer 一个 recover：捕获到 panic 时同步写一条 Error
  （`msg="panic"`、字段含 panic 值与 goroutine 堆栈）并 flush，然后按原语义
  重新 panic 退出——不吞崩溃、不假装没事。
- **goroutine 边界**：自起的 goroutine（源扇出、代理、后台检查等）一律用
  `logging.Guard(name, fn)` 包：panic 写 Error 后**吞掉并结束该 goroutine**，
  不拖垮主流程；`name` 进日志字段 `goroutine`。
- **不做的**：不写 minidump、不调系统崩溃上报、不把堆栈上传任何地方。
  堆栈里可能带文件路径与函数名，属可接受范围；但 panic 值若含凭证形态字符串，
  按第 5 节同一套脱敏过一遍再写。
- 桌面没有这套（无 recover），是移动端新增项；边界如上，MVP 落地时按此实现，
  真机崩溃形态待设备验证。

## 5. 脱敏规则（冻结）

### 5.1 绝不记录清单

以下值**任何形态都不进日志**（与 schema-v1 第 4 节凭证边界同一张表）：

- 密码（Emby/Jellyfin 登录密码、任何源的登录口令）；
- token（Emby `AccessToken`、ASSRT token、网盘 refresh token、解析接口的签名参数）；
- cookie（网盘 cookie、源站点的会话 cookie，含 `Cookie` 请求头整体）；
- 完整请求头（`Authorization`、`Cookie`、`Referer` 的完整值等一律不记；
  需要排查时只记「带了哪几个头名」，不记值）；
- 配置完整 URL 中的敏感段：配置地址可能带 token/query，日志里只许出现
  `SanitizeURL` 后的 `scheme://host/path`，query 与 fragment 永不出现；
- 本地文件的完整路径只记文件名与扩展名，不记用户目录结构。

### 5.2 URL 口径

- 所有 URL 进日志必须过 `httpx.SanitizeURL`（已有实现，冻结复用）：
  只留 `scheme://host/path`。示例：`https://example.com/api/list` 可以记，
  `https://example.com/api/list?token=…` 记成前者。
- 播放地址（媒体直链）同样过脱敏，且默认只记 `host` + 状态码，不记 path 全文
  ——媒体 path 常带签名段。慢请求日志是例外：沿用桌面现有字段（含脱敏后 path），
  因为那是桌面已验证的排查面，且 query 已剥。

### 5.3 错误字符串

- `error` 字段写之前过门面 `Err()`：去掉错误链里可能内嵌的完整 URL query、
  `Authorization`/`Cookie` 片段与 token 形态子串（实现时用同一套剥离规则，
  不许各包自己拼 `err.Error()` 直打）。
- 给用户看的失败原因（`library.Event.Err`、`configs.last_error`）走同一口径：
  分类 + 脱敏原因，不含凭证（schema-v1 已有此约定，此处对齐）。

### 5.4 兜底

- 门面在写盘前做最后一道扫描：字段值里出现 `token=`、`password`、`cookie`
  等敏感键形态时整段替换为 `***`。这是兜底不是许可——调用方仍必须先过 helper。

## 6. 与 httpx / 源接口错误分类的衔接（冻结）

- **httpx**：启动时把 `logging.Logger()` 注入 `TracingOptions.Logger`，
  慢请求日志从桌面 stderr 改走移动日志文件，字段与 500ms 阈值不变。
  httpx 内部仍用 `context.WithoutCancel` 打慢日志（现有语义，冻结）。
- **源接口逐源失败**：聚合层（`library.Scan` 后继）在归一错误分类
  （`network/parse/unsupported/timeout/auth/platform`，见 source-interface.md 第 4 节）
  的同时打一条 Warn，字段固定：
  `source`（站点名）、`config_id`、`op`（Home/Category/Search/Detail/Play）、
  `class`（六分类）、`error`（过 `Err()`）、`elapsed_ms`。
  一源失败一条，不在适配器内部重复打；`timeout` 类由单源时限触发时同样走此字段。
- **播放链路**：播放失败打 Error，字段 `source`、`class`、`error`、`host`
  （媒体 host，不记完整地址）；代理层只记状态码与字节数，不记请求头值。
- **settings 对齐**：级别开关进 schema-v1 的 `settings` 键值表，键名 `log.level`
  （值 `debug/info/warn/error`，默认 `info`），设置页 v1 不做入口，改值走后续版本；
  本文件只冻结键名与默认。

## 7. 性能约束与 v1 导出说明

- **热路径不打日志**：播放帧回调、弹幕渲染、代理转发字节流、列表滚动回调里
  禁止打日志（Debug 也不行）；这类路径只允许计数器，事后汇总打一条。
- **不阻塞**：所有级别走异步队列（第 3 节）；日志写盘失败（磁盘满等）静默降级
  为丢弃，绝不反压业务、不弹错误给用户。
- **v1 无导出入口**：日志只在本机。用户报 bug 时，YiYi 可指导用户用电脑
  （iOS 经 Finder/文件 App 的 App 容器、安卓经文件管理器内部存储）取出
  `logs/` 目录发回；导出入口与打包格式等后续版本再定，本文件不预留 UI。
  桌面 v3 方案里「设置里导出日志」一条已被 v1 裁剪覆盖，以本文件为准。

## 8. 与桌面口径的对齐 / 差异小结

| 项 | 桌面现状 | 移动端定版 |
|---|---|---|
| 结构化日志 | httpx 慢请求 slog JSON → stderr | 同字段、同阈值，改走文件 |
| URL 脱敏 | `httpx.SanitizeURL` | 原样复用 |
| 级别 | 只有 Warn（慢请求） | Debug/Info/Warn/Error 四级，边界见第 2 节 |
| 落盘/轮转 | 无 | 按天轮转 + 保留上限（第 3 节，移动新增） |
| 崩溃落盘 | 无 | panic 捕获写盘（第 4 节，移动新增） |
| 导出 | 无 | v1 无入口，手动取文件（第 7 节） |

## 待 YiYi 审的开放点

1. 保留天数 7 天、单文件 5 MiB、总量约 20 MiB（第 3 节）——倾向按此，
   手机存储敏感可再压。
2. 崩溃堆栈是否记全量 goroutine 堆栈（第 4 节）——倾向记全量，只在本机。
3. `log.level` 默认 `info`、v1 无设置入口（第 6 节）——倾向按此。
