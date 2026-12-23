# 数据模型 schema v1 冻结（阶段 0 设计交付物）

状态：**开放点已按倾向定版（YiYi 2026-12-04），待 YiYi 审后冻结**。冻结前不写建库代码。
依据：方案 v3 §4.5 第 4、5 项；D11 已定**多配置可切换**（YiYi 2026-12-04）。
字段形状向桌面已验证的存储靠——桌面现在用 JSON 文件存
（`historyEntry`/`favoriteEntry`/`sourceMemoryEntry`/`latencyEntry`），
下面每张表都标注对应桌面结构，不凭空发明字段。

## 0. 一页结论

- 一个 sqlite 库（MyGo sqlite 插件），`PRAGMA user_version` 管版本，迁移只进不退、绝不清库。
- **多配置是一等公民**：`configs` 表存多个配置（地址、名称、启用、排序、当前标记），
  站点缓存、历史、收藏都带 `config_id` 归属；切换配置不删数据。
- **历史/续播键分三类**（沿用桌面 `historyEntry.Kind` 的教训）：站点条目按
  （配置 + 站点 + 条目 + 集）、媒体服务器按（服务器 + 账号 + 条目）、本地文件按文件标识。
  只存「看到哪」，**绝不存媒体地址**（会过期，续播时重新向源要——桌面已验证的做法）。
- **凭证不进库**：Emby token、网盘 cookie/token 只进 Secrets（iOS Keychain /
  安卓 Keystore），库里只存「哪个服务器/哪家网盘 + 账号名」这类非秘密信息。
- 备份格式 v1 只定形状（JSON 带版本号），**v1 不做导入导出入口**（已定裁剪）；
  下载索引表只预留位置，**v1 不做下载**。

## 1. 通用约定

- 时间一律存 Unix 秒（INTEGER）；桌面 JSON 里是 RFC3339，迁移/导入时转换。
- 主键除注明外用 INTEGER 自增；业务唯一性靠 UNIQUE 约束，不靠应用层自觉。
- 所有表带 `created_at`/`updated_at`（Unix 秒），下文不再逐表重复。
- 删除语义：用户删配置时，`configs` 行软删（置 `deleted_at`，见第 3 节定版），
  其站点缓存随删（CASCADE）；历史/收藏**不随删**
  （`config_id` 置 NULL 保留记录，重新导入同一配置地址时按地址认回——见第 3 节）。

## 2. 表结构

### 2.1 `configs` 配置表（多配置）

对应桌面：单配置 URL + depot 的 `Line` 列表。移动端多配置后，每行是一个用户导入的配置。

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | INTEGER PK | |
| `name` | TEXT | 用户可见名（默认取导入时标题/域名，可改） |
| `url` | TEXT UNIQUE | 配置地址（用户自己的，示例一律 `https://example.com/...`） |
| `enabled` | INTEGER 0/1 | 是否启用（停用的配置不进扇出） |
| `sort_order` | INTEGER | 列表排序 |
| `is_current` | INTEGER 0/1 | 当前配置标记；**全表至多一行 =1**（部分唯一索引保证） |
| `notice` | TEXT | 配置自带公告（`config.Config.Notice`）缓存 |
| `last_loaded_at` | INTEGER | 最近一次成功拉取并解析的时间 |
| `last_error` | TEXT | 最近一次拉取失败原因（给用户看，不含凭证） |
| `deleted_at` | INTEGER NULL | 软删标记（删配置时置时间，NULL=未删；见第 3 节） |

当前配置语义（冻结）：首页/搜索/片库默认只看当前配置；切换即时生效、不重拉已缓存站点；
没有当前配置时（首次启动/全删）进导入引导（原型空态）。

### 2.2 `sites` 站点缓存表（源归属）

配置解析出的站点快照。对应 `config.Site` + `library.Entry.Key()`。

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | INTEGER PK | |
| `config_id` | INTEGER FK→configs CASCADE | 源归属：属于哪个配置 |
| `site_key` | TEXT | `Site.Key` |
| `name` | TEXT | `Site.Name` |
| `type` | INTEGER | `Site.Type`（0/1/3…） |
| `kind` | TEXT | `Site.Kind`（xml/json/drpy2/xbpq/…，见源接口文档第 3 节） |
| `api` | TEXT | 已解析的绝对地址（相对路径已按配置 URL 解完） |
| `ext` | TEXT | CSP 的非空初始化参数用 SHA-256 标识，其他站点仍用原值 |
| `jar` | TEXT | 新导入的非空 JAR 地址用 SHA-256 标识，原值随加密快照恢复 |
| `searchable` | INTEGER 0/1 | `Site.SearchEnabled()` 的结果 |
| `enabled` | INTEGER 0/1 | 用户启停（默认 1） |
| `missing` | INTEGER 0/1 | 配置更新后已消失的站点标记（默认 0；见下） |
| `sort_order` | INTEGER | 用户排序（默认按配置内顺序） |

UNIQUE(`config_id`, `site_key`, `api`, `ext`)——与桌面 `Entry.Key()` 同一身份口径
（configURL 换成 config_id）。配置重新拉取时按此键对账：新增插入、消失的站点
**不物理删**（历史/收藏还指着它），标 `enabled=0` 并记 `missing=1`
（**已定**，YiYi 2026-12-04 按倾向定版：`missing` 列建表即带）。

### 2.3 `live_sources` 直播源表

对应 `config.Config.Lives`（`iptv.Source`）+ 原型设置页「直播源」。

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | INTEGER PK | |
| `config_id` | INTEGER FK NULL | 来自哪个配置；用户单独导入的直播源为 NULL |
| `name` | TEXT | |
| `url` | TEXT | 播放列表地址（内嵌频道时为空，频道存 `live_channels`） |
| `epg_url` | TEXT | 节目单地址 |
| `logo_template` | TEXT | 台标模板 |
| `enabled` / `sort_order` | INTEGER | 同 sites |

频道本身不落表（拉取后内存解析，`iptv.ParsePlaylist`）；**频道收藏**落表：
`live_favorites`（`live_source_id` + 频道名 + 分组，UNIQUE 三者）。

### 2.4 `history` 历史/续播表

对应桌面 `historyEntry`（字段一一对应，见映射列）。上限沿用桌面：最多 200 条
（`historyLimit`），超限删最旧；保存节流 15s（`historySaveGap`）是写入策略不是表结构。

| 列 | 类型 | 桌面字段 | 说明 |
|---|---|---|---|
| `id` | INTEGER PK | — | |
| `kind` | TEXT | `Kind` | `site` / `media` / `local`（桌面还有 `nas` 历史遗留，移动端不建） |
| `name` | TEXT | `Name` | 片名（展示与按名去重） |
| `pic` | TEXT | `Pic` | 海报地址（可空） |
| `config_id` | INTEGER FK NULL | `ConfigURL` | site 类：所属配置；配置删了置 NULL |
| `site_key` | TEXT | `SiteKey` | site 类：站点 key；media 类：服务器稳定 ID（`ServerID`，无则地址） |
| `entry_key` | TEXT | `EntryKey` | `library.Entry.Key()` 原样存，认回源用 |
| `video_id` | TEXT | `VideoID` | 条目 ID；local 类存文件标识（见下） |
| `media_user` | TEXT | `MediaUser` | media 类：账号 user id（换账号不串进度，桌面教训） |
| `line` | TEXT | `Line` | 线路名（`Detail.Sources[i].Name`） |
| `episode` | TEXT | `Episode` | 集名 |
| `position` | REAL | `Position` | 秒 |
| `duration` | REAL | `Duration` | 秒；`position >= duration-5` 视为看完（桌面 `historyEndSlack`） |
| `home_hidden` | INTEGER 0/1 | `HomeHidden` | 继续观看里手动隐藏 |
| `origin` | TEXT | `Origin` | 来源展示文案（如「本地 · 目录名」） |
| `file_ref` | BLOB NULL | — | local 类：bookmark/SAF URI 原文（见下） |

唯一键（冻结，按 kind 分开）：
- site：UNIQUE(`config_id`, `site_key`, `video_id`)——同片同源只留一条最新进度；
- media：UNIQUE(`site_key`, `media_user`, `video_id`)——对应桌面 `mediaHistoryKey`；
- local：UNIQUE(`video_id`)，其中 `video_id` 存**文件标识的哈希**而非裸路径：
  iOS 用 security-scoped bookmark、安卓用 SAF 文档 URI（裸路径在手机上不可靠）。
  **已定**（YiYi 2026-12-04 按倾向定版）：bookmark/URI 原文存 `file_ref` BLOB 列，
  `video_id` 存其哈希作唯一键。

**绝不存媒体播放地址**（桌面 `historyEntry` 注释原话：地址会过期，续播重新向源要）。
继续观看（原型主页）= `history` 按 `updated_at` 倒序、未看完、未隐藏的前 N 条，
空则整段不显示（原型已定规则，数据面如此）。

### 2.5 `favorites` 收藏/追剧表

对应桌面 `favoriteEntry`；原型里收藏与追剧已合并为「我的追剧」，一张表。

| 列 | 类型 | 桌面字段 | 说明 |
|---|---|---|---|
| `id` | INTEGER PK | — | |
| `name` | TEXT | `Name` | 片名；按规范化片名去重（桌面 `titleKey` 语义，存 `name_key` 列） |
| `name_key` | TEXT UNIQUE | — | 规范化片名（去重键） |
| `pic` | TEXT | `Pic` | |
| `config_id` | INTEGER FK NULL | `ConfigURL` | 收藏时所在配置（可空：源还没加载完也能先收藏） |
| `site_key` / `entry_key` / `video_id` | TEXT | 同名 | 认回源用，可空 |
| `episode_count` | INTEGER | `EpisodeCount` | 最近检查到的总集数 |
| `latest_episode` | TEXT | `LatestEpisode` | 最新一集名 |
| `checked_at` | INTEGER | `Checked` | 最近检查更新时间 |

「有新集」判定沿用桌面 `followingHasNew`：`latest_episode` 的集号 > 历史里看到的集号。
追剧提醒走本地检查 + 本地通知（无远程推送，已定），检查结果只写这张表。

### 2.6 `media_servers` 媒体服务器表（Emby/Jellyfin，v1 预留）

对应 `mediaserver.Session` 的非秘密部分。Emby 和 Jellyfin 在「设置 → 媒体库」共用这张表，沿用 v1 的表结构。同一产品下的服务器 ID 和账号 ID 共同标识连接。Jellyfin 的凭证和观看历史用 `jellyfin:` 前缀区分，Emby 沿用既有键。

| 列 | 类型 | 说明 |
|---|---|---|
| `id` | INTEGER PK | |
| `base_url` | TEXT | `NormalizeBaseURL` 后的地址 |
| `product` | TEXT | `emby` / `jellyfin` |
| `server_id` | TEXT | 服务器稳定 ID（历史键用） |
| `server_name` | TEXT | |
| `username` | TEXT | 登录账号名（非秘密） |
| `user_id` | TEXT | 登录后 user id（历史键用） |
| `device_id` | TEXT | 本机设备标识（登录参数，非秘密） |
| `enabled` / `sort_order` | INTEGER | 多服务器可切换（桌面已有） |

**`AccessToken` 和密码绝不进这张表**，只进 Secrets，键名约定见第 4 节。

### 2.7 `settings` 设置表

键值表：`key TEXT PK, value TEXT`（值一律 JSON 编码的字符串/数字/布尔）。
首批键（对原型设置页 + 桌面现有偏好）：

- 弹幕：开关、密度、字号、不透明度、延迟偏移、防挡字幕、屏蔽词
  （对应 `danmaku.FilterOptions` 与原型弹幕设置面）；
- 播放：倍速记忆、画质偏好（`pan.Credentials.PreferredQuality` 的 auto/4k/2k/1080p/original）、
  网盘临时目录名（`TempDirName`）；
- 界面：主题（v1 只有深色，键预留）、继续观看条数；
- 字幕：ASSRT token **不进此表**（是凭证，进 Secrets，见第 4 节；桌面 `subtitle.Client.ASSRTToken`）。

点播配置的内部缓存用 `config.playback.<配置 ID>`，与站点同事务刷新、删除。
全局 spider、站点 JAR、CSP 初始化参数、parses、flags 用 AES-256-GCM 加密，
密钥存 Secrets 的 `config.playback.key.v1`。快照不可读时仍可读取普通站点。文件库禁用临时密钥，无法加密或验证原快照时，带播放元数据的刷新报错并回滚。
CSP 新历史键使用初始化参数摘要，旧键仍可查回。以上缓存不进备份。

Android 仅在用户主动准备时下载或刷新，私有目录 `assets/jars/` 下保存只读包，
`index.json` 记录地址及引用的摘要、包 SHA-256 和授权状态。换包后须重新确认，
执行前复核本地文件。MD5 仅校验下载内容。换包提交索引后，旧包等最后一个地址和会话释放再回收。

### 2.8 `source_stats` 源测速/记忆表

对应桌面 `source_latency.go` + `source_memory.go`，两张小表或合并一张，冻结为两张：

- `source_latency`：`entry_key TEXT PK, ms INTEGER, measured_at INTEGER`
  （上限 256 条，超限删最旧——桌面 `latencyStoreLimit`）；
- `source_memory`：`name_key TEXT PK, preferred_entry_key TEXT, preferred_line TEXT,
  records TEXT(JSON), updated_at INTEGER`——某片上次成功播的源+线路，
  及每源成功/失败计数（桌面 `sourceMemoryEntry` 原样 JSON 存一列，条数上限 200）。

### 2.9 `search_history` 搜索历史表

对应桌面 `searchHistoryStore`：`query TEXT PK, searched_at INTEGER`，上限实现时定（倾向 50）。

### 2.10 `downloads` 下载索引表（**预留，v1 不建表**）

位置预留：`id, kind, ref_key（同 history 的身份口径）, filename, bytes, state,
local_path（App 私有可清理区相对路径）, created_at`。iOS 不放 Documents（iCloud 备份审查），
放 App 私有目录可清理区（方案 §4.5 第 5 项）。v1 只在文档留位，建表等下载功能排期。

### 2.11 `schema_meta`

`key TEXT PK, value TEXT`：存 `schema_version`（与 `PRAGMA user_version` 双写互校）、
首次启动时间、上次迁移记录。`user_version` 是迁移判断的唯一依据，meta 只作诊断。

## 3. 配置认回与删除语义（多配置特有，冻结）

- 删配置（**已定**，YiYi 2026-12-04 按倾向定版：软删）：`configs` 行置 `deleted_at`，
  配置从列表与扇出消失；`sites`/`live_sources` 级联删（重新拉取可重建）；
  `history`/`favorites` 的 `config_id` 置 NULL，记录保留（片名、海报、进度还在，
  续播时提示源已删），`entry_key` 不变。
- 重新导入**同一地址**的配置：按 `configs.url` 认回旧行——清 `deleted_at` 恢复原 `id`，
  并按 `entry_key` 里的 configURL 把历史/收藏重新挂回——这是 `url UNIQUE` + 软删的理由。
- 站点消失（配置更新后某站没了）：见 2.2，不物理删。

## 4. 凭证边界（冻结）

进 Secrets（iOS Keychain / 安卓 Keystore 加密存储）的只有：

| 凭证 | 来源 | Secrets 键（约定） |
|---|---|---|
| Emby AccessToken | `mediaserver.Session.AccessToken` | `media.<server_id>.<user_id>.token` |
| Jellyfin AccessToken | `mediaserver.Session.AccessToken` | `media.jellyfin:<server_id>.<user_id>.token` |
| 网盘 cookie/token（夸克/UC/阿里/百度/115） | `pan.Credentials` 各字段 | `pan.<provider>.cookie` / `pan.ali.refresh_token` 等 |
| ASSRT token | `subtitle.Client.ASSRTToken` | `subtitle.assrt.token` |

规矩：库里、日志里、备份文件里**都不出现**以上值；`pan.Credentials` 的
`TempDirName`/`PreferredQuality` 是偏好不是凭证，进 `settings`。
桌面现在把网盘凭证存 JSON 文件（`pan.LoadCredentials/SaveCredentials`），
移动端改存 Secrets 是移植时的明确改动点，写在这里防止照抄桌面存法。

## 5. 迁移规则（冻结）

- `PRAGMA user_version` 从 1 起，只进不退；每次启动按版本号顺序跑迁移脚本，
  每步一个事务，失败回滚并停在旧版本（App 给明确错误，不清库、不降级打开）。
- 只加表、加列、加索引；删列/改类型必须走「新表搬数据」且保留旧表一个版本周期。
- 绝不清库：任何迁移失败、库损坏都不自动删库重建；损坏时只读打开导出诊断（日志），
  等用户处理。
- 桌面 JSON 数据不自动迁移（不同 App、不同设备）；将来做导入时走备份格式（第 6 节）。

## 6. 备份格式 v1（只定形状，v1 不做入口）

```json
{
  "format": "xiaomu-mobile-backup",
  "version": 1,
  "exported_at": 0,
  "configs": [
    {"name": "示例配置", "url": "https://example.com/config.json",
     "enabled": true, "sort_order": 0, "is_current": true}
  ],
  "history": [
    {"kind": "site", "name": "示例片名", "pic": "",
     "config_url": "https://example.com/config.json", "site_key": "example",
     "entry_key": "", "video_id": "1", "line": "线路一", "episode": "第1集",
     "position": 0, "duration": 0, "updated_at": 0}
  ],
  "favorites": [
    {"name": "示例片名", "pic": "", "config_url": "https://example.com/config.json",
     "site_key": "example", "video_id": "1", "added_at": 0}
  ],
  "live_favorites": [
    {"live_source_name": "示例直播源", "channel_name": "示例频道", "group": "示例分组"}
  ],
  "source_memory": [
    {"name_key": "示例片名", "preferred_entry_key": "", "preferred_line": "",
     "records": {}}
  ],
  "settings": {"danmaku.enabled": true}
}
```

规矩：只带非秘密数据（凭证、token、cookie 永不进备份）；配置用 `url` 认回不带本机 `id`；
`version` 只进不退，导入端拒绝高于自己认识的版本并给出原因。
**已定**（YiYi 2026-12-04 按倾向定版）：`live_favorites`、`source_memory` 进备份
（都是用户数据），字段位已在上例中留好，v1 无入口。

## 7. 与桌面存储的对应速查

| 移动表 | 桌面现状 | 备注 |
|---|---|---|
| configs/sites | 配置 URL + 内存解析（`config.Config`） | 桌面单配置；移动多配置（D11） |
| history | `historyEntry` JSON（200 条） | 字段一一对应，键分三类 |
| favorites | `favoriteEntry` JSON | 追剧检查字段照搬 |
| media_servers | `mediaserver.Session`（桌面存文件） | token 改存 Secrets |
| source_latency/memory | `latencyEntry`/`sourceMemoryEntry` JSON | 上限照搬 |
| settings | 桌面偏好文件 | 键值化 |
| 网盘凭证 | `pan.Credentials` JSON 文件 | **改存 Secrets，不照抄** |

## 定版记录（YiYi 2026-12-04 按倾向定版）

1. `sites` 表带 `missing` 列（配置更新后消失的站点标记）——定版（见 2.2）。
2. 本地文件标识：`video_id` 存哈希 + `file_ref` BLOB 存 bookmark/SAF URI 原文——定版（见 2.4）。
3. 删配置用软删（`deleted_at`，认回天然）——定版（见第 1、3 节）。
4. 备份格式含 `live_favorites`/`source_memory`——定版（见第 6 节）。
5. 历史上限 200 条照搬桌面——定版（见 2.4）。
