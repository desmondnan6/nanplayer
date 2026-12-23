# 移动版发包

## 在 Mac 上复核真机包

从仓库根目录执行。MyGo 会替换 `dist/ios-arm64`，要保留旧包时请用新工作目录。下面用项目锁定的 Go 和 MyGo 临时编译 CLI，不改全局 Xcode 选择。

```sh
(
  set -eu
  export DEVELOPER_DIR=/Applications/Xcode.app/Contents/Developer
  export GOWORK=off GOTOOLCHAIN=go1.27.4
  tools=$(mktemp -d)
  trap 'rm -rf "$tools"' EXIT
  go mod download github.com/egoist/mygo
  src=$(go list -m -f '{{.Dir}}' github.com/egoist/mygo)
  (cd "$src" && go build -o "$tools/mygo" ./cmd/mygo)
  PATH="$tools:$PATH" sh scripts/mygo-ios.sh
)
```

产物在 `dist/ios-arm64/`，包括未签名真机 IPA 和只含该 IPA 的 `SHA256SUMS`。脚本给原生模块的 Xcode 构建传入 `scripts/ios-device.xcconfig`，关闭签名并补上播放器框架的查找路径。依据见[阶段 0 实包记录](phase0.md#ios-真机包复核)。免费账号安装和续签见[自签说明](ios-sideload.md)。

## 选定同一次构建

1. 发新版本前确认标签和草稿未占用，按 `x.y.z` 同步更新 `mygo.json` 的 `version` 与 `internal/app/service_update.go` 的 `Version`。每次重打都要重新实测。
2. 使用 main 推送或手动选定可信分支的 **Build mobile**。工作流只有读取权限，不创建 Release。Android 沿用仓库 secrets `ANDROID_KEYSTORE_B64`（固定发布签名，别名 `upload`）、`ANDROID_KEYSTORE_PASSWORD` 和可选的 `ANDROID_KEY_PASSWORD`。不需要 Apple 证书或描述文件。没有固定签名时仍有单平台测试包，debug APK 不进入发版组合。
3. 三个平台的附件名都带提交 SHA 和各自构建时的 `run_attempt`。只重跑失败任务时，组合任务按同一运行内上游任务输出的确切名称下载。例如第一次 Android 成功、第二次 iOS 真机成功，第二次组合就用第一次的 APK 和第二次的 IPA。
4. 若上游名称缺失、附件过期或最新尝试没有生成组合包（例如只重跑了模拟器），请在确认已配置发布签名后选择 **Re-run all jobs**，重新实测。不要改用旧组合包。
5. 确认整次运行成功，核对提交。只下载最新尝试的 **xiaomu-release-完整提交SHA-运行尝试次数** 到新目录，解压后应仅有 `xiaomu-<版本>.apk`、`xiaomu-<版本>.ipa` 和 `SHA256SUMS`。不要拼接分开下载的包。Android 更新会从 APK 同目录找 `SHA256SUMS`，每行是 SHA256、两个空格、文件名，不带目录。

```sh
# 在仓库根目录填入该次运行的信息，版本不带 v
run=运行ID
sha=完整40位提交SHA
version=版本号
tested=/绝对路径/该次组合的解压目录
(cd "$tested" && shasum -a 256 -c SHA256SUMS)
```

## 真机实测后才建草稿

保持三个原文件不变。记录运行 ID、提交、校验值、系统版本和结果。Android 核对发布证书指纹与旧版一致，实测安装、旧版覆盖升级、启动、播放和更新入口。iPhone 用免费账号自签、安装、启动、播放、续签并检查更新入口。任何一项未完成或失败都停止。

维护者确认上述结果后，用有该仓库发布权限的 GitHub CLI、jq 和 Bash 显式执行一次。脚本从指定运行重新下载，逐字节对照实测文件，遇到已有标签、Release 或草稿即停止。参数表示人工确认，脚本无法代替设备测试。

```sh
bash scripts/release-draft.sh --devices-tested "$run" "$sha" "$version" "$tested"
```

脚本只创建指向指定提交的 `v<版本>` 草稿。上传中断时先检查现有草稿，勿覆盖附件。公开前由维护者再次检查目标提交、标签、三份附件、校验值和真机记录，补充说明后另行手动发布。预发布也会被应用更新检查发现。

## CNB 镜像同步

CNB 仓库为 `https://cnb.cool/arixbit/xiaomu-releases`。GitHub 保留移动端权威代码和正式 Release，CNB 保存同一批已验证文件的公开下载副本。移动端 Release 使用 `mobile-vX.Y.Z` 标签，桌面端副本使用 `desktop-vX.Y.Z` 标签。

### 移动端发布清单

完成真机复核和 GitHub 草稿准备后，按以下顺序发布。

- [ ] 确认 APK、IPA 和 `SHA256SUMS` 来自同一次已实测组合构建
- [ ] 确认 APK 发布证书指纹与旧版一致
- [ ] 确认 Android 覆盖升级、启动、播放和更新入口已实测
- [ ] 确认 iOS 自签安装、启动、播放、续签和更新入口已实测
- [ ] 由维护者公开 GitHub 正式版 `vX.Y.Z`，匿名下载三件套，与实测原件逐字节核对。预发布只走 GitHub，不推广到稳定清单
- [ ] 创建对应的 CNB `mobile-vX.Y.Z` Release
- [ ] 上传与实测文件逐字节一致的 APK、IPA 和 `SHA256SUMS`
- [ ] 从未登录环境下载 CNB 文件并核对 SHA-256
- [ ] 记录 CNB 每个附件的 `download_count`
- [ ] 验证下述两个域名的版本化路径，再推广稳定清单并核对官网和客户端
- [ ] 保留 GitHub 历史 Release、已有安装包和旧版本下载路径

### 统一下载域名

主域为 `https://dl.arixbit.me`，备用为 `https://xiaomu.arixbit.me`。两个域名使用相同路径。以下用 0.1.11 举例，发版时统一替换版本号。

两个域名的 `/mobile/v0.1.11/<文件名>` 都只做路由。逐件检查首跳为 302，Location 精确指向 `https://cnb.cool/arixbit/xiaomu-releases/-/releases/download/mobile-v0.1.11/<文件名>`。不得把临时 CDN 地址写进清单或日志。

#### 首次接入 0.1.11

1. 首次没有历史移动 stable。将三条路由、移动清单和响应头一起放入完整快照，保留桌面全部文件和规则。按官网 README 运行离线检查，不能单独预置移动路由。
2. 在隔离预览环境用同一快照生成下载站和官网两份输出。核对两端清单字节、匿名跨域、`no-store` 和三条精确 302。匿名下载三件套，逐字节对照实测原件并运行 `shasum -a 256 -c SHA256SUMS`。联测主备切换、同版 GitHub 回退、APK Range 续传、Android 安装和 iOS 下载自签。任何一项失败都停止。
3. 联测通过并获得部署授权后，保存两站旧输出和官网原构建命令。确认目标源码包含完整移动目录后再切换官网构建命令。两站分批公开同一已验证快照，每站一次发布清单、响应头和路由。分站复核上一步，两站就绪后再启用客户端新入口。
4. 首次整体回退优先恢复两站配套的旧输出。若须重建不含移动目录的旧版，先恢复官网原构建命令。复查两站桌面历史、更新和旧下载入口。

#### 后续移动版本

保留全部历史路由及原移动 stable。先按 APK、IPA、SHA256SUMS 顺序追加新版三条路由，分别验证两域的 302、最终文件哈希和原 stable。两端就绪后才更新 stable，在隔离预览复测两份输出和更新回退链路，再推广同一快照。每份候选快照都要做离线检查并核对差异。

#### 移动清单

两域的 `GET /mobile/stable/downloads.json` 均直接返回相同的 UTF-8 JSON。原始文件最多 64 KiB（65,536 字节，含空白和换行）。字段名严格区分大小写，不允许额外字段或重复字段。版本为无 v、无前导零的三段数字，说明可省略，提供时必须是字符串。附件恰好三项，URL 一律写主域。

```json
{
  "version": "0.1.11",
  "notes": "可选更新说明",
  "assets": [
    {"name": "xiaomu-0.1.11.apk", "url": "https://dl.arixbit.me/mobile/v0.1.11/xiaomu-0.1.11.apk"},
    {"name": "xiaomu-0.1.11.ipa", "url": "https://dl.arixbit.me/mobile/v0.1.11/xiaomu-0.1.11.ipa"},
    {"name": "SHA256SUMS", "url": "https://dl.arixbit.me/mobile/v0.1.11/SHA256SUMS"}
  ]
}
```

推广后复查两域清单、官网入口和真机更新。后续版本回退 stable 时仅恢复上一份已验证移动清单，保留全部历史路由。同版切换上游前，先验证 GitHub 三件套可匿名下载且哈希相同，再将该版三条 302 一起改为 `https://github.com/arixbit/xiaomu-mobile/releases/download/v0.1.11/<文件名>`。两种回退均须复核两域。回退清单不会撤回 GitHub 发布。

旧版继续按内置地址更新。接入统一域名的客户端先读主域清单，失败、无效或低于当前安装版时读官网。清单可用时短时向 GitHub 核对分平台发布结果，包括预发布。同版正式发布采用选中域的下载路径。选中预发布时只走 GitHub，即使版本与清单相同。GitHub 不可达时可单独使用有效清单。两域均不可用时沿用 GitHub，iOS 打开发布页。客户端不查 CNB API。

Android 仅接受自有域经上述精确 302 后取得的 APK 和校验文件。自有域直接返回文件或传输失败依次尝试剩余备用域和同版 GitHub，每次重新获取该源的 `SHA256SUMS`。仅同版本、同摘要可续传，校验不符立即停止。
