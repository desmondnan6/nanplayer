# 在 iPhone 或 iPad 上安装小幕

打开[小幕 GitHub Releases](https://github.com/arixbit/xiaomu-mobile/releases)，选一个版本，展开 **Assets（附件）**，找 `xiaomu-<版本>.ipa`。普通用户只需下载这个文件，不用编译。用电脑安装就把它存到电脑，用手机安装就存到「文件」里。

- **找不到 IPA？** 如果 GitHub 提示加载失败，先刷新重试。附件已完整显示却没有 IPA，说明这个版本没有公开真机包。可以查看其他版本或等待发布。
- `.apk` 给安卓用，`SHA256SUMS` 用来核对文件，`Source code` 是源码。改名也装不了。
- GitHub Actions 里的构建产物供内部验证，即使有 IPA 也不代表已经公开发布。模拟器的 `.app` 只能在 Mac 模拟器上运行。

小幕不走 App Store。未签名 IPA 不能点开直接安装，需要用自己的 Apple 账号签名。免费账号即可，无需购买开发者会员。[当前本地真机包](phase0.md)声明的最低系统版本为 **iOS 17.0**，各签名工具另有系统要求，小幕在真机上的安装、运行、播放、续签和升级仍待验证。下文依据各工具的公开说明整理。

## 有 Mac 或 Windows 电脑，优先用 Sideloadly

1. **准备电脑。** 保留下载的 IPA，从 [Sideloadly 官网](https://sideloadly.io/) 获取对应系统版本。Windows 按官网要求准备网页版安装程序提供的桌面版 iTunes 和 iCloud，注意区分 Microsoft Store 版。
2. **连接设备。** 用能传数据的 USB 线连接并解锁设备。只在自己的可信电脑上确认[「信任此电脑」](https://support.apple.com/en-us/109054)，按提示在设备上输入锁屏密码。打开 Sideloadly，确认选中自己的设备。
3. **签名安装。** 将 IPA 拖进 Sideloadly，填写自己的 Apple 账号，保留默认应用标识，点「Start」。在确认来源可信后按提示登录并完成双重认证。保持连接直到安装完成，再到主屏幕或 App 资源库找「小幕」。
4. **信任签名账号。** 若提示「未受信任的开发者」，打开「设置 → 通用 → VPN 与设备管理 → 开发者 App」，核对是刚才自己的签名账号，再点「信任」或「允许并重新启动」。这一步与信任电脑分开。见[按系统版本区分的信任步骤](https://docs.sidestore.io/docs/installation/install)。
5. **开启开发者模式。** iOS / iPadOS 16 及以上按提示打开「设置 → 隐私与安全性 → 开发者模式」，重启、解锁，再确认开启。找不到开关时先确认签名安装已完成。回到主屏幕打开小幕，确认能进入首页。见 [Apple 开发者模式说明](https://developer.apple.com/documentation/xcode/enabling-developer-mode-on-a-device)。

## 续签和更新都先保留旧版

[Apple 免费账号限制](https://developer.apple.com/help/account/basics/about-your-developer-account/)包括每台设备最多安装 3 个此类 App，安装描述文件从签发起 **7 天**有效。建议设每 6 天一次的提醒。

- **续签**时接回电脑，用原 IPA、同一账号和相同的应用标识（Bundle ID）重复安装，完成后打开确认。过期打不开也先尝试这样恢复。Sideloadly 的自动刷新依赖电脑后台服务和设备连接，使用无线连接时还要在同一网络，别只靠自动刷新。
- **更新**时，在小幕里打开「设置 → 检查更新」，发现新版后点「查看发布页」，到附件里找新版 IPA。下载后沿用原工具、账号和应用标识覆盖安装。先记下重要设置并妥善保留自备配置。卸载可能清掉本机数据，换账号或标识可能出现第二个图标或无法沿用历史。小幕暂不提供备份恢复界面，不能保证数据保留。
- **遇到撤销证书的提示**先停下。更换签名工具或撤销证书可能影响同一证书签过的其他 App。

## 没有电脑，或以后想在手机上续签

先确认所用 App Store 地区能获取所需工具，设备能访问项目下载页和 Apple 登录服务。海外商店页面能打开，不代表本区能下载。

**保护账号和配对数据。** 第三方签名工具可能接触密码、验证码、登录令牌和设备配对记录。配对文件代表设备授予的信任。不要把这些内容、签名证书私钥或含敏感信息的截图发给代签服务、陌生网站或项目维护者。锁屏密码只在系统提示中输入。无法判断工具来源或权限时请停止。

### siboot 直接安装 IPA，首次也有可能不用电脑

按 [siboot 兼容表](https://github.com/FrizzleM/siboot#compatibility)和 [a-Shell 操作说明](https://github.com/FrizzleM/siboot/blob/main/ashell/README.md)，当前路径要求 **iOS / iPadOS 27 或以上**、Wi-Fi、a-Shell 或 a-Shell mini、WireGuard 的 Loopback 本地隧道、开发者模式和本地网络权限。上游明确排除 26 及以下。旧版 rootshell、Open Minis 教程不适用于这条直接装任意 IPA 的路径。

上游安装方式会下载并执行远程脚本。不要盲贴命令，也不要用别人转发的脚本。只有在能审查脚本和下载内容、确认来源并接受风险时才考虑试用。上游称会保存 Apple 返回的登录令牌，本文未独立审计。

若已有可信的 siboot 环境，可按以下顺序验证。

1. 连上 Wi-Fi，按[上游说明](https://github.com/FrizzleM/siboot#how-to-use-it)启用 Loopback，保持 a-Shell 在前台。在「Install」里从「文件」选择小幕 IPA，无需先安装 SideStore。
2. 首次按「Start pairing」在本机配对。在系统「开发者模式」里核对「Pair with siboot」和配对码。若开关此时才出现，按系统要求开启并重启，再回到工具。
3. 用自己的免费 Apple 账号完成签名，按上文信任账号并启动小幕。到期前在 siboot 的「My apps」手动刷新，检查有效期和启动结果。不要假定后台会自动完成。

### SideStore 常规安装，首次需要电脑

[安装前提](https://docs.sidestore.io/docs/installation/prerequisites)列出 **iOS / iPadOS 15.0 或以上**、设备锁屏密码、电脑、USB 线、Wi-Fi 和 Apple 账号。这里按安装页较严格的要求判断，[简介页](https://docs.sidestore.io/docs/intro)仍写 14+。

**先检查本地 VPN 是否可用。** 安装页仍指向 LocalDevVPN，但[作者已说明它从 App Store 下架](https://github.com/jkcoxson/LocalDevVPN)，曾下载过的用户可查看已购记录。安装页另列的 [AltStore PAL](https://altstore.io/) 有地区限制。若没有可用的受支持隧道，建议继续用 Sideloadly。不能直接假设 siboot 的 WireGuard 配置也适用于所装的 SideStore。

1. 按 [SideStore 安装指南](https://docs.sidestore.io/docs/installation/install)，用 USB 连接可信电脑，在 iloader 登录自己的账号，选设备和「Install SideStore (Stable)」，完成首次安装和配对。
2. 在设备上信任签名账号，按系统要求开启开发者模式。连 Wi-Fi 并打开所需本地 VPN，用同一账号登录 SideStore，在「My Apps」点 SideStore 旁的剩余天数，先验证它自身能刷新。
3. 在「My Apps」点「+」选择小幕 IPA。安装、更新、刷新时都要保持 Wi-Fi 和本地 VPN 可用。SideStore 自身也占一个免费名额。到期前分别检查并手动刷新 SideStore 和小幕，确认两者都能打开。
4. [配对文件](https://docs.sidestore.io/docs/advanced/pairing-file)可能在系统升级或重置后失效。配对失效或 SideStore 自身过期时，可能需要重新用电脑配对或安装。参见 [SideStore 常见问题](https://docs.sidestore.io/docs/faq)。

## 如何判断试用是否成功

记录设备型号、系统、工具和小幕版本。首次启动后，用有权访问的自备内容检查画面、声音、拖动和续播。到期前手动续签并核对新有效期，过原到期日后再次启动。若有新版，再覆盖安装并检查设置和历史是否保留。只看到图标或首次能打开，还不能证明后续播放、续签和升级都正常。
