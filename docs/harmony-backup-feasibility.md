# HarmonyOS 手机备份可行性（截至 2026-12-25）

> 范围：为澎湃备份 Windows 桌面版 + Linux 网页版评估「增加华为 HarmonyOS 手机备份」。仅调研与方案建议，未改产品代码、未连接真机、未安装或运行 HiSuite，也没有独立复现解密算法。
>
> 证据标记：**[官方]** = 华为/Android 官方页面；**[社区]** = 第三方仓库、issue 或用户报告，只作可行性线索；**[推断]** = 基于前两者的产品判断。所有链接检索于 2026-12-25。华为开发者文档是动态页，个别细节取自官方页面被检索到的正文。

## 0. 结论先行

1. **现在不能承诺「HarmonyOS 系统全量备份 / 一键还原」。** HarmonyOS 5 及以上（NEXT 血统，含 6、6.1、7）没有 adbd，ADB 路线失效；HDC 是开发者调试通道，不是备份 API；华为官方 HiSuite 只提供 GUI 给用户操作，没有找到面向第三方的公开备份 API、CLI、COM 自动化或插件 SDK。
2. **Windows 端现在可做、且应作为 MVP 的，是「HarmonyOS 文件 / 照片导入」**：通过 USB 的 MTP/PTP 类用户文件传输，把用户可见的照片、视频、文档复制到澎湃备份管理的存储中。它是**导入**，不是系统备份：不含联系人、短信、通话记录、系统设置、应用数据，也不能还原手机系统数据。
3. **HDC 只适合做 Windows 端实验性/高级导入 POC**：可拉取官方示例中的用户媒体目录，以及用 `-b` 拉取「调试证书签名且已启动」应用的沙箱文件；后者对普通用户安装的微信、银行等正式应用不适用，不能包装成通用应用数据备份。
4. **值得做二期预研、但不可直接上线的，是「导入用户自己生成的 HiSuite 备份」**：用户先在 Windows 上运行官方 HiSuite 生成备份并记住密码，再由我们解析/索引。HarmonyOS 4.x 时代的解密项目相对活跃但仍被作者标为 EOL；HarmonyOS 5+ 的新 `.info.json` 格式目前只有极早期、几乎无社区验证的单人项目。技术可行性有线索，生产可用性、HarmonyOS 7 覆盖面和法律风险都未证实。手机端「外部存储备份/NAS 备份」是更难的独立课题：官方仅支持 NTFS 外部存储与华为家庭存储，不支持第三方 NAS，且没有找到能解析该格式的成熟开源实现。
5. **不要为消费级核心功能投入 HiSuite/HDB 私有协议逆向**，也不要用 EDL/fastboot、漏洞或绕过授权。与现有小米路线相比，这不是同等级的成熟度：小米已有真机恢复验证；HarmonyOS 当前只有「文件导入」能诚实交付。

---

## 1. 版本与设备格局（2026-12）

| 版本 | 技术血统 | 2026-12 的地位与代表设备 | 普通 PC 可用通道 | 开发者/备份能力 |
|---|---|---|---|---|
| HarmonyOS 4 / 4.2 / 4.3 及以下 | Android/AOSP + EMUI 谱系 | 存量老设备与老系统；官方 HiSuite 仍提供该分支备份/恢复。新旗舰不再以此为卖点 | USB 文件/照片传输；旧版 HiSuite（HDB/私有通道） | 有 USB/ADB 调试；`adb backup` 不可作为产品依赖；HiSuite 备份为旧 `info.xml`/KoBackup 体系 |
| HarmonyOS 5 / NEXT | 自研内核与运行时，不再兼容 Android AOSP | 仍是 2026 年新系统的基座；较早的 Mate/Pura/nova/MatePad 已在此线或可升级 | USB 用户文件/照片（MTP/PTP 类）；HiSuite 官方 GUI | 无 adbd；HDC 调试；系统备份 API 只面向应用接入/系统触发 |
| HarmonyOS 6 / 6.1 | NEXT 同谱系 | 2026 年大量存量与升级机型；Pura 90 系列出厂 6.1 | 同上；6/7 在华为 Windows PC 上的「传输文件」可看到图库，其他品牌 PC 以实际体验为准 | 同上 |
| HarmonyOS 7 | NEXT 同谱系 | 2026-10-01 随 Mate 90 系列发布，是截至调研日的最新主力旗舰线；12 月仍有 7.0.0.130 SP10 推送 | 同上；官方 HiSuite 17 对 7 有专用连接流程（不需开 USB 调试） | 开发者模式/HDC 仍存在；HiSuite 走其私有受信通道 |

**实际在售/在用的判断（事实 + 推断）：**

- **[官方/媒体]** 2026-10-01 华为发布 Mate 90 系列，搭载 HarmonyOS 7；报道列出 6/7 终端设备数已突破 9000 万（厂商口径）。2026-04 Pura 90 系列出厂 HarmonyOS 6.1，Mate 80、Mate 70、Pura 70/80、nova、MatePad 等分批升级。来源：[新华网 2026-10-02](https://www.news.cn/tech/20261002/518302b4f9234a73a2bf167b50a62ec3/c.html)、[新华网 2026-04-27](https://www.news.cn/tech/20260427/389b334788d7422fab7377b885e9b0bc/c.html)、[华为 HarmonyOS 6 支持机型](https://consumer.huawei.com/cn/support/harmonyos/models-6/)、[IT之家 2026-12-07 Mate 90 更新](https://www.ithome.com/1/038/013.htm)。华为官网当前主推 Mate 90 Pro Max、Mate 90 RS、Mate X8、HarmonyOS 7（[官网导航](https://consumer.huawei.com/cn/support/hisuite/)）。
- **[推断]** 2026 年底的中国新增华为手机以 HarmonyOS 5/6/7 为主，4.x 主要是旧机存量。没有可靠的公开存量份额数据，不应在对外文案中写具体比例；产品默认按「新机 = 5+，无 ADB」设计，同时保留 4.x 的 MTP 文件导入。

### 1.1 ADB：4.x 可有，5+ 没有；`adb backup` 两边都不能靠

- **[官方]** 华为支持页把「仅充电模式下允许 ADB 调试」明确限定为 **HarmonyOS 4.X 及以下**，并写明 HarmonyOS 5 及以上跳过此步骤；5+ 仍可在开发者选项中打开 USB 调试，但那是给 HDC 用的。[华为：USB 调试开关排查](https://consumer.huawei.com/cn/support/content/zh-cn00407281/)
- **[社区证据]** 独立项目 Pinky 在 2026-11 对一台 HarmonyOS NEXT 的 USB 描述符检查：只有 `HDC Interface`（ff/50/01）+ MTP（06/01/01），无 ADB 接口（ff/42/01），无 `_adb-tls-*` 服务，也无 Android 运行时。可作为「NEXT 无 adbd」的旁证，不是官方规范。[DIYgod/pinky issue #82](https://github.com/DIYgod/pinky/issues/82)
- **[官方/Android]** Android 12 起 `adb backup` 对 targetSdk ≥ 31 的应用**默认不再导出应用数据**，只有调试包可显式开启。Google 已不把它当作可靠备份接口。[Android 12 behavior changes: adb backup restrictions](https://developer.android.com/about/versions/12/behavior-changes-12#adb-backup-restrictions)
- **[社区/旧证据]** 2022 年 HarmonyOS 2.0 上已有 `adb backup` 无响应的报告；未找到华为承诺在 HarmonyOS 4.x 上支持该命令的文档。[Stack Overflow #73164193](https://stackoverflow.com/q/73164193)
- **判断：** HarmonyOS 4.x 不规划 `adb backup`（可能因版本/应用 target 而异，属不可依赖）；5+ 直接不存在。不存在「装一个 ADB 就能全量备份 NEXT」的路径。

### 1.2 普通用户态：MTP/PTP 只给用户可见文件

- **[官方]** HarmonyOS 5：USB 选「传输文件」时看不到图库，只能访问文件管理 App 的「我的手机」内容；选「传输图片」才能访问图库，查看、复制图片/视频（是否允许删除/改名等写操作随版本和电脑而异，不应作为我们的依赖）。[华为：HarmonyOS 5.x 通过数据线传文件](https://consumer.huawei.com/cn/support/content/zh-cn16059258/)
- **[官方]** 升级 HarmonyOS 6/7 后，在**华为 Windows PC** 上选「传输文件」可同时看到图库和文件管理文件；其他品牌电脑「以实际体验为准」。[华为：升级后找不到图库图片](https://consumer.huawei.com/cn/support/content/zh-cn16028910/)
- **判断：** Windows 可用系统 WPD/MTP 接口实现复制；5.x 必须把「导入照片/视频」与「导入文件」做成两个入口（或引导用户切换 USB 模式），6/7 在非华为 PC 上不能保证图库直接可见。Linux 网页版若部署在 NAS/机房，手机不会插在服务器上，不能假设有 MTP。

### 1.3 HDC：开发者调试工具，不是备份接口

- **[官方]** HDC 是给开发人员做调试、数据传输、日志、安装的命令行工具，支持 Windows/Linux/macOS/HarmonyOS。命令表包含 `list targets`、`tconn`、`shell`、`file send/recv`、`install/uninstall`、`fport`、`jdwp` 等；**没有文档化的 `hdc backup` / `hdc restore`**。[华为 hdc 指南（当前版）](https://developer.huawei.com/consumer/cn/doc/doccenter-capabilities/hdc)
- **[官方]** `hdc file recv` 可拉普通文件，官方示例包括 `/mnt/data/100/media_fuse/Photo/相机/...`；用 `-b <bundle>` 可导出应用沙箱文件，但要求该已安装应用**用调试证书签名且在设备上已启动**。ID 100 是示例用户 ID，不应硬编码。[同上的 `file recv` 节；`hdc` 错误码 E003001](https://developer.huawei.com/consumer/cn/doc/HarmonyOS-Guides/hdc)
- **[官方]** `hdc shell bm` 是包管理工具（安装、卸载、dump、enable/disable、clean 等），`bm dump` 只查包信息，`bm clean` 是清数据，**都不是备份**。[同 hdc 文档的 bm 工具]
- **[官方]** 应用可用 `BackupExtensionAbility` 声明自己哪些数据参与备份；但「应用本身无法触发备份/恢复，仅能配置；触发备份恢复的是数据克隆/应用迁移等系统流程，只有系统应用能触发」。[应用数据备份恢复概述](https://developer.huawei.com/consumer/cn/doc/HarmonyOS-guides/app-file-backup-overview)、[BackupExtensionAbility API](https://developer.huawei.com/consumer/cn/doc/doccenter-references/api/js-apis-application-backupextensionability)
- **[官方，新增但不对消费级开放]** HarmonyOS 7 / API 26.0.1 新增企业批量部署还原：`backupUserData`、`backupBundles` 等，支持企业普通应用与 MDM 应用，需受限权限 `ohos.permission.ENTERPRISE_MANAGE_BACKUP`；API 文档标注为 **PC/2in1**，SDK 示例还注明仅电脑设备、需企业发布证书/Profile/ACL。它是企业受管设备的部署还原能力，不是第三方 Windows 工具调用普通消费者手机的接口。[企业场景数据备份与还原](https://developer.huawei.com/consumer/cn/doc/HarmonyOS-Guides/enterprise-deploy-restore)、[API 参考](https://developer.huawei.com/consumer/en/doc/harmonyos-references/enterprise-foundation)
- **实测边界：** 打开开发者模式 → 开 USB 调试 → PC 端 HDC 首次连接要在手机信任/授权，未授权主机会被拒（官方错误码 E000010「设备禁止被未授权的计算机调试」）。HDC 传的是文件明文，不是华为系统备份容器；产品若落盘必须自行做加密、权限控制与完整性校验。

**HDC 能拿到什么（按证据强弱）：**

| 数据 | 可及性 | 说明 |
|---|---|---|
| 用户图库/相机照片视频 | 官方示例支持 `file recv` 到 media_fuse 路径；需真机验证各版本目录与权限 | 只解决文件复制，不解决相册数据库里的隐藏相册/收藏/回收站/元数据恢复 |
| 文件管理中的用户文档、下载等 | 部分可用，取决于 shell 用户在共享存储的权限与路径 | 未找到官方完整「用户文件根目录」映射；不可承诺全量 |
| 指定应用的沙箱 `files/preferences/rdb` | 仅调试签名且已启动的应用，`-b <bundle>` | 对绝大多数正式发布应用（微信、银行等）不成立；需开发者自行安装调试包，非普通用户备份 |
| 联系人、短信、通话记录、系统设置、桌面布局 | 无公开 HDC 备份接口；只能尝试应用层导出且需该应用调试包 | 不假设能读系统数据库；不围绕 `root`/漏洞设计 |
| 整机系统数据/应用 APK/HAP 数据一键导出与还原 | 不可用 | 属系统备份框架/私有协议，非 HDC |

---

## 2. 官方 PC/手机工具

### 2.1 华为手机助手 HiSuite：官方支持到 HarmonyOS 7，但只有给用户用的 GUI

- **[官方]** 官网当前 Windows 版 **V17.0.0.110，日期 2026-12-23，79.9 MB**，页面列出 HarmonyOS 7 / 6 / 5 / 4.3 及以下。要求 Windows 10/11 x64；HarmonyOS 5+ **不支持 macOS 连接**。未提供官方 Linux 版。[HiSuite 下载页](https://consumer.huawei.com/cn/support/hisuite/)、[HarmonyOS 5+ 手机助手使用指导](https://consumer.huawei.com/cn/support/content/zh-cn16017711/)
- **[官方]** 连接方式随版本加固：HarmonyOS 5 需开发者选项 + USB 调试，并在手机端输入验证码；6.x 可用控制中心扫一扫或手机端「设置 > 系统 > 备份和恢复 > 华为手机助手」；**HarmonyOS 7 + HiSuite 17.0.0.100+** 不需要开 USB 调试，USB 选仅充电，手机点「信任此电脑」并输入 8 位验证码即可。[HarmonyOS 7.0 连接指导](https://consumer.huawei.com/cn/support/content/zh-cn16121199/)
- **[推断]** 官方客户端很可能走了 HDC/ADB 之外的受信专有通道；我们没有该通道的文档或调用授权。HarmonyOS 7 官方备份不要求开 USB 调试，**不能反推第三方也能免调试调用**。

**HiSuite 备份范围（HarmonyOS 5+）：**

- 支持：联系人、信息、通话记录、备忘录、录音（含通话录音）、日程、图库（含隐藏相册）、录音/音乐/文档、文件保密柜（只能恢复到 5+，不能回退到 4.x）、部分系统设置、部分第三方应用及数据。
- 不支持：子用户、隐私空间、SD/NM 卡上的媒体、金融类应用数据；微信、QQ 官方明确建议用各自迁移工具；「升级尝鲜类应用暂不支持」。备份前需最新版 HiSuite。
- 重要体验限制：**HarmonyOS 5+ 的 HiSuite 不支持图片/视频的查看、导入、导出、删除，也不支持单独勾选某个图片/视频备份**；想导照片要用 USB 文件/照片传输。[数据类型](https://consumer.huawei.com/cn/support/content/zh-cn16037438/)、[为何不能单独选图片](https://consumer.huawei.com/cn/support/content/zh-cn16083899/)
- **判断：** 官方 HiSuite 适合「换机/整机恢复」；不适合我们做「选择性相册导入」。两者应拆成不同功能定位。

**格式、加密与本地备份：**

- **[官方]** HiSuite 把备份写到电脑本地目录；可选择给备份设置密码。手机端另有「备份和恢复」：HarmonyOS 5+ 支持备份到 NTFS 外部存储，首次必须设 10–32 位备份密码；自动备份暂不支持，增量媒体备份暂不支持；**备份到 NAS 仅支持华为家庭存储，暂不支持第三方 NAS**（6.1+）。[外部存储备份指导](https://consumer.huawei.com/cn/support/content/zh-cn16024725/)
- **[社区证据，未经官方确认]** HarmonyOS 4.x 时代 HiSuite/KoBackup 为 `info.xml` + 分模块加密文件；旧版用 AES-256-CTR，KoBackup 14.x（backupVersion 31）改为 AES-256-GCM + PBKDF2-HMAC-SHA256。HarmonyOS 5+ HiSuite 备份被报告为 `.info.json` + `files/` 布局：第一层 PBKDF2-HMAC-SHA256 得密钥，AES-256-GCM 解 `backupKey`，每模块再派生密钥，文件为 GCM 密文+16 字节 tag；迭代次数报告从 10000 到 100000 不等。见 [RealityNet/kobackupdec](https://github.com/RealityNet/kobackupdec)、[r33ya/Huawei-KoBackup-Decrypt](https://github.com/r33ya/Huawei-KoBackup-Decrypt)、[Fay-Liang/hisuite-decryptor](https://github.com/Fay-Liang/hisuite-decryptor)。
- **[判断]** 用户设的备份密码是解密前提；社区工具都不绕过密码、锁屏或云账号。手机「外部存储备份」的容器格式、算法未公开，也没有找到经验证能读取它的开源实现；不要假设与 HiSuite PC 备份相同。官方要求的密码与 GCM 线索意味着它不是可直接读取的 ZIP。

### 2.2 其它官方工具

| 工具 | 是什么 | 能否作为我们的集成入口 |
|---|---|---|
| 华为手机助手 HiSuite（海外常称 HiSuite / Huawei Mobile Assistant） | 当前主要的官方 Windows PC 备份/恢复/管理客户端 | **不能程序化调用**：只有 GUI 文档；可用于「引导用户自行操作，然后我们导入其产物」 |
| 手机端「华为备份 / 备份和恢复」 | 手机上的备份 App；5+ 写到 NTFS 外置盘/华为家庭存储；官方旧文说明 PC 备份需装 HiSuite | 不是 PC SDK；不能由第三方唤起系统备份；产物格式未公开 |
| 数据克隆 / Phone Clone | 华为设备间换机迁移（5+ 用「数据克隆」，6/7 有有线+无线双径克隆）；可搬部分三方应用数据，依赖应用适配 | **设备到设备**，不产出给 PC 的普通归档，无桌面 API；只能作为官方推荐的用户替代路径 |
| 独立的「Huawei Backup PC」桌面版 | 本次检索未发现当前独立维护的该名称 PC 产品；海外「HUAWEI Backup」页面指手机端 App，PC 仍指 HiSuite | 不纳入路线图；如销售侧已见到具体安装包，需另行核对签名与来源 |

来源：[数据克隆迁移指导](https://consumer.huawei.com/cn/support/content/zh-cn16025333/)、[双径克隆](https://consumer.huawei.com/cn/support/content/zh-cn16090591/)。

### 2.3 CLI / COM / SDK / 插件 / 法律

- **未找到**华为公开的 HiSuite 备份命令行、COM/OLE 导出对象、REST/Local API、Python/Go SDK，或允许第三方注册的备份插件机制。官方页面从下载到备份步骤只描述 GUI；公开的 HDC 与 `BackupExtensionAbility` 是不同层次：前者是调试传文件，后者是 App 自身参与系统备份的配置，都不能让 PC 发起全量备份。不能因为未找到就断言二进制内部绝无 COM 组件；但**没有公开契约 = 不能当稳定 API 排期**。
- **[社区/灰色证据]** 存在逆向 HiSuite 协议做自动化的商业服务、Unofficial Linux 客户端等，说明技术上有人尝试；但多依赖旧版 ADB 转发或抓包，无 NEXT 通用验证，随 HiSuite 更新易失效。[Redminote11tech/Hisuite-For-Linux](https://github.com/Redminote11tech/Hisuite-For-Linux)（5 stars，2026-10-18 创建，README 自述主要测 Nova 9、仍用 ADB 转发、非完整兼容）。
- **[官方 EULA，需法务确认适用范围]** 华为设备最终用户许可协议禁止未经许可使用华为技术/知识产权开发相关软件，并禁止反向工程、反编译、拆解或制作衍生作品。该页面是「手机、平板电脑用户许可协议」，可能不等同于 HiSuite 安装包的单独协议；但其反映了华为对互操作开发的限制立场。解析用户自有备份同样要做格式逆向，不能仅因「用户有密码、用于自己数据」就认定无风险，尤其项目还声称引用专利。**这不是法律意见；上线前必须由法务审查 HiSuite 安装协议、专利与反规避问题。** [华为 EULA](https://consumer.huawei.com/cn/legal/software-license/eula/)

---

## 3. 开源项目盘点（GitHub API 数据，2026-12-25）

星标/推送日期是当日快照，不是质量背书。完整 API 查询可复现，以下仅列与备份直接相关的项目。

| 项目 | 类型/许可 | Stars / forks | 活跃度 | 支持范围与成熟度 |
|---|---|---:|---|---|
| [RealityNet/kobackupdec](https://github.com/RealityNet/kobackupdec) | HiSuite/KoBackup 解密器，MIT | 357 / 93 | 2019-07 创建；2026-12-01 合并新版支持 | 最知名的取证脚本。README 仍写 2021-01-01 EOL「不再建议日常使用」，但 2026 年有人补了 HiSuite/LocalBackup 14.7（backupVersion 31）PMS 分卷 AES-GCM 支持。需要用户密码，不支持 HiSuite 自生成密码。**不是 HarmonyOS 5+ `.info.json` 解析器**。 |
| [r33ya/Huawei-KoBackup-Decrypt](https://github.com/r33ya/Huawei-KoBackup-Decrypt) | Python 解密器，无声明许可 | 0 / 0 | 2026-08-28 创建/推送 | 声称实测 MatePad Pro（MRO-W10）HarmonyOS 4.2、KoBackup 14.7 的 v31 AES-GCM。新项目、无星标，仅覆盖旧 KoBackup v4。 |
| [Fay-Liang/hisuite-decryptor](https://github.com/Fay-Liang/hisuite-decryptor) | HarmonyOS 5+ HiSuite 解密/媒体恢复，MIT | 1 / 0 | 2026-09-29 创建，仅 1 次提交 | 约有 11 KB `decrypt.py`、4 KB `restore.py`，无测试。声称支持 `.info.json`、`encryptionType=2`、PBKDF2 迭代 1万/2万/5万/10万、模块密钥、`.dec` 与 TAR、备忘录/图库。**唯一较具体的「HiSuite 5+ 可解密」公开实现；单人、单提交、无第三方验证，属于 PoC 线索而非生产依赖。** README 称依据公开专利，但未给公开号，本次也未核实专利内容。 |
| [JerryXie599/lovely-carve-harmonyos](https://github.com/JerryXie599/lovely-carve-harmonyos) | LovelyCarve 取证插件，AGPL-3.0，仅发布二进制 | 0 / 0 | 2026-11-21 创建；2026-12-04 更新 SDK 0.4 | README 声称可读未加密 `encryptionType=0` 与双层 PBKDF2+AES-256-GCM 的 `encryptionType=2` `.info.json + files/` 容器，以及通话/短信/备忘录/图库数据库。无源码、无星标，不能用于封闭商业产品，也未独立验证。见 [仓库说明](https://github.com/JerryXie599/lovely-carve-harmonyos)。 |
| [irsl/Huawei-Hisuite-KobackupCipherTool](https://github.com/irsl/Huawei-Hisuite-KobackupCipherTool) | Java 逆向加解密工具，无声明许可 | 63 / 23 | 仅 2021-06-01 | 早期 HiSuite/KoBackup 包研究，历史价值；不是现成产品库。 |
| [nnemirovsky/hisuite-gcm-extractor](https://github.com/nnemirovsky/hisuite-gcm-extractor) | 近期 HiSuite/KoBackup AES-GCM 解密 CLI，MIT | 1 / 0 | 2026-08 创建；2026-11-18 推送 | 要求备份目录+密码；手机辅助命令依赖 **adb** 读共享存储/联系人，偏向 Android 旧机，不是 NEXT 方案。 |
| [codematrixer/awesome-hdc](https://github.com/codematrixer/awesome-hdc) | HDC 命令资料，Apache-2.0 | 350 / 32 | 最后推送 2024-10-25 | 有 bm/文件传输/调试命令资料，不是备份工具，且可能落后于 2026 的 HDC 版本。 |
| [Redminote11tech/Hisuite-For-Linux](https://github.com/Redminote11tech/Hisuite-For-Linux) | 非官方 Linux HiSuite 仿制，NOASSERTION | 5 / 2 | 2026-10-18 创建/推送 | 声称可加密备份/恢复，README 自述主要测 Nova 9、用 ADB forwarding、无独立 HDB 传输、非完整兼容。不能算 HarmonyOS 5+/7 方案。 |

**未发现：** 成熟的 `libhuawei`（仓库检索 0 结果）、官方/半官方的 HarmonyOS NEXT 本地备份库、或维护活跃且被广泛使用的 NEXT PC 备份客户端。GitHub 上大量 `huawei backup` 命中是无关同名项目，已剔除。**EDL/fastboot** 属于刷机/救援/取证模式，不是正常用户态备份路径，认证、变砖和数据完整性风险高，不建议也不纳入比较。

---

## 4. 给澎湃备份的路线选项

| 选项 | 技术可行性 | 用户操作/授权 | 能拿到什么 | 风险/结论 |
|---|---|---|---|---|
| **A. 原生集成官方本地备份**（调用 HiSuite 引擎） | 无公开 API/CLI/COM/SDK；官方只给 GUI。HarmonyOS 7 还走仅官方客户端可用的免调试受信通道 | 用户手动点 HiSuite、输验证码；我们无法自动完成 | 理论上官方支持的联系人/短信/图片/应用数据等 | 合作前不可行。不要做「伪 API」或 UI 自动化当核心，版本更新即坏 |
| **B. HDC 开发者模式拉文件** | 官方 HDC 明确支持，Windows/Linux 客户端都有；但只覆盖文件，不是备份 | 开发者模式 + USB 调试 + 主机授权；普通用户门槛高 | 用户媒体（需验证路径）；仅调试签名且已启动应用的沙箱 `-b` | 可做**实验性导入**，不是全量；不可读普通正式 App 数据；Linux 网页版当前无手机运行时（README 75–77 行），先做 Windows |
| **C. MTP/PTP 用户文件导入** | Windows 内置 USB/WPD 能力，最稳 | 解锁、USB 选「传输文件/传输图片」、手机确认 | 图库/文件管理里用户可见照片、视频、文档；**无 app data/联系人/短信/设置** | **推荐立即做**，MVP 就叫「HarmonyOS 文件/照片导入」；5.x 分两个模式 |
| **D. 导入用户自己的 HiSuite / 系统备份** | HiSuite 侧格式有极早期社区 PoC；手机外部存储备份格式无成熟实现；NAS 仅华为家庭存储 | 用户自己用官方 HiSuite 备份并记密码；再选备份目录导入 | 取决于格式覆盖；可能含联系人/短信/图片/部分 app 数据，但需逐模块验证 | **二期预研**，先证明单版本可解密/提取并做法务审查。不是「一键」，不是即时可上线；别把 PoC 当 SDK |
| **E. 逆向 HiSuite/HDB 协议直接控制手机** | 技术上有人做过商业服务/旧 ADB 桥接；无公开规范，NEXT 证据薄弱 | 绕过官方客户端，重新实现连接与备份 | 理想状态接近官方 HiSuite | **不推荐核心路线**：专利/许可/反规避风险、维护成本高、无法保证新系统兼容；只可在法务明确批准下做小规模探针 |

### 4.1 推荐分阶段 MVP

**Phase 0（现在可立项，Windows 优先）—「HarmonyOS 文件 / 照片导入」**

- 通过 MTP/WPD 检测华为设备，读取用户解锁并确认后的手机存储；先支持照片/视频/文档复制到指定备份位置、保留原相对目录、SHA-256 清单和重复文件合并（复用现有产品能力）。
- 5.x：把「导入照片视频」与「导入文件」分成两个向导，明确提示用户切到「传输图片」或「传输文件」；6/7：按实际暴露的 WPD 存储枚举；非华为 PC 不强承诺图库可见。
- 明确文案：**「文件/照片导入：只复制手机中可见文件，不包含微信聊天记录、应用数据、联系人、短信或系统设置，不能还原系统。」**不要放在「系统全量备份」卡片里，不要复用小米「完整恢复」承诺。
- 只支持 Windows 桌面版先上线；Linux 网页版当前并不含手机备份运行时（[README](../README.md) 75–77 行），最多后续做「上传/从 NAS 目录导入」，不要暗示 Linux 服务器可直接插 USB。

**Phase 1（并行小 POC，实验开关，不承诺）—「开发者模式 HDC 导入」**

- 用官方 Command Line Tools 的 hdc，先查许可证是否能随产品分发；否则仅检测用户已有环境并引导安装，不静默下载/打包。
- 只做只读 `list targets` + `file recv`；范围先限定官方示例的媒体目录和用户显式选择的文件和目录。所有 `-b` 沙箱能力标为「仅开发者调试包」，不接普通用户主流程；禁止 `bm clean` 或清数据类命令。
- 在真实 HarmonyOS 5 / 6 / 7 各至少一台上验证路径、权限、锁屏态、中文文件名、无空间/中断处理、HDC 版本差异；路径不写死 `100`。不得宣称读取了微信等正式应用数据。
- 若这个 POC 的稳定性或价值不足，直接砍掉，不让它阻塞 C。 Linux/无头版暂不做。

**Phase 2（研究立项，先过 Go/No-Go）—「导入 HiSuite 备份（实验）」**

- 用户路径：Windows 上自行运行官方 HiSuite（版本需匹配）→ 备份到本机/NAS 同步盘 → 在澎湃选择该备份目录、输入用户自己设的备份密码。我们不自动操作 HiSuite。
- 先取得 4–5 份有合法授权的「干净实验室备份」（至少覆盖 HarmonyOS 5/6/7，不同 HiSuite 17.x、是否加密、是否含三方应用），逐项验证 `.info.json` 的模块清单/加密参数/分卷/TAR/数据库恢复；验证前只能写「研究中原型」。
- 自研独立解析器，不直接依赖仅 1 星、单提交代码；不引入 AGPL 二进制；对 GCM tag 先验证后落盘、防路径穿越/符号链接、限制解压大小/内存、密码不落日志/网络、失败不产出半成品、输出可审计清单。若未来开源参考 MIT 项目，仍需保留版权许可和法务意见。
- 对 4.x 旧备份可作为兼容子集，但优先级低于 5/6/7（新机主流）；`kobackupdec` 等旧工具可做格式对照，不应直接把取证工具拼进发行包。
- 手机「备份和恢复 → 外部存储（NTFS）」是单独格式，先只调研不排期；「自动备份到第三方 NAS」官方不支持，只能建议用户手动官方备份后把文件同步到 NAS，或等后续解析能力。
- 若无法稳定区分解密结果、无法获得法务/专利意见，或每次 HiSuite 小版本都变格式，则止步于 C；商业价值仍成立，但只叫「文件/照片导入」。

**长期唯一能做「系统全量备份」的路径：华为合作/授权。** 可尝试通过商务或开发者关系询问 HiSuite 备份合作、企业方案或官方 SDK；本次未找到公开的第三方合作计划或申请入口。不要在没有书面授权前排期或宣传。

### 4.2 与现有小米、Apple 路线对比

| 维度 | 小米（现有） | 华为 HarmonyOS 5+ | Apple（te-xiaoniu） |
|---|---|---|---|
| 已有交付 | 仓库 README 记载真机小米 15 Ultra 恢复完成、源备份哈希不变（[README](../README.md) 38–40 行）；按任务背景走既有逆向协议 | 无接入；无真机验证；只能参考公开资料 | 由另一条调研线分析，本备忘录不下结论 |
| 新功能成熟度 | 已有可复用协议运行时，Windows 端已可用；Linux 网页版目前不含手机备份运行时 | 仅有 MTP 可直接开发；HDC/解密均需新 POC | 独立归档/解析路线，不可与 HarmonyOS 或小米代码/协议互套 |
| 诚实标签 | 可延续现有「手机备份/还原」能力与已验证范围 | MVP 只能叫「文件/照片导入」；「系统备份/还原」在华为合作或 Phase 2 验证前不可用 | 按其专项结论标注 |

**产品层建议：** 把「多端备份」拆成「已验证的整机恢复（小米）」和「文件导入（HarmonyOS）」两类，不用同一套绿色「已完成备份」徽标暗示同等恢复能力；Apple 结论由专项补齐。UI 帮助页可以推荐华为用户用「数据克隆」换机、用 HiSuite 做官方备份、用 USB 导照片——这些是官方路径，不是我们的自动化能力。

---

## 5. 用户端真相对照表（建议直接作为 UI 文案依据）

| 用户以为能做的 | 真实状态（2026-12-25） | 归属 |
|---|---|---|
| 把华为 HarmonyOS 5/6/7 手机里的照片、视频、文档导入澎湃备份并统一管理 | **可做**：Windows USB MTP/PTP 复制用户可见文件；5.x 照片要用「传输图片」，文件用「传输文件」 | **现在可做**（工程开发 + 真机验证后） |
| 用开发者模式让澎湃更完整地读取华为手机 | **仅实验**：HDC 可传文件，需开发者模式/USB 调试/授权；只适合高级用户；不是全量 | **需 POC，非核心承诺** |
| 一键备份华为手机的联系人、短信、通话记录、备忘录、应用数据和设置 | **澎湃自己做不了**；官方 HiSuite 可手工做部分，普通接口无权限 | **需研究与合作；当前不提供** |
| 一键调用华为手机助手备份/恢复，不需要用户点 HiSuite | **不可行**：无公开 API/CLI/COM/SDK，只有 GUI 与官方客户端受信通道 | **无华为合作则不做** |
| 像小米一样「澎湃发起 → 手机备份 → 跨设备还原」 | **不可行**：NEXT 无 ADB，HDC 不是备份协议，现有小米协议不能复用 | **无华为合作则不做** |
| 手机直接自动备份到我的 NAS | **官方不支持第三方 NAS**；只有华为家庭存储（6.1+）。可手工用 HiSuite 备份到电脑，再把产物同步到 NAS | **不做原生宣称；可写操作指南** |
| 导入我用 HiSuite 生成的整机备份，查看/检索照片、备忘录等 | **研究中原型才有线索**：5+ 格式有 1 星单人项目和取证插件报告，未证 HarmonyOS 7/HiSuite 17，不太可能开箱即用；必须输入用户备份密码并做安全审计 | **需研究**（Phase 2，实验标签） |
| 导入手机「备份和恢复」写到 NTFS 外置盘的备份 | **官方有备份，但第三方解析未验证**；需备份密码，算法/格式未公开，未发现成熟解析器 | **长期研究，不排期** |
| 微信/QQ 聊天记录完整备份 | **不支持**：华为官方明确要求用微信/QQ 自带迁移；HDC 的 `-b` 不适用于正式发布版微信 | **明确不支持，引导官方工具** |
| 华为官方 HiSuite 能全量备份所有 App | **只能部分应用**，金融类、隐私空间、子用户、SD 卡等除外；不能单独选择照片/视频 | **官方能力边界，不是我方功能** |
| 老 HarmonyOS 4.x 手机全量备份 | 官方 HiSuite 可；旧备份有社区解密项目但仍非稳定产品能力；`adb backup` 不可靠；我们能稳定承诺的仍只是文件/照片导入 | **低优先级兼容** |

---

## 6. 来源索引（重点）

**华为官方**

1. [华为手机助手下载（Windows V17.0.0.110，2026-12-23；支持 HarmonyOS 7/6/5/4.3）](https://consumer.huawei.com/cn/support/hisuite/)
2. [HarmonyOS 5 及以上手机助手使用指导](https://consumer.huawei.com/cn/support/content/zh-cn16017711/)
3. [HarmonyOS 7.0 连接华为手机助手操作指导](https://consumer.huawei.com/cn/support/content/zh-cn16121199/)
4. [HarmonyOS 5+ 手机助手支持的数据类型](https://consumer.huawei.com/cn/support/content/zh-cn16037438/)
5. [HarmonyOS 5+ 无法用手机助手单独选择/导出图片视频](https://consumer.huawei.com/cn/support/content/zh-cn16083899/)
6. [HarmonyOS 5+ 外部存储备份指导：NTFS、备份密码、仅华为家庭存储 NAS](https://consumer.huawei.com/cn/support/content/zh-cn16024725/)
7. [升级后 USB 传输照片/文件行为（5/6/7）](https://consumer.huawei.com/cn/support/content/zh-cn16028910/)
8. [USB 调试开关排查：ADB 开关仅 4.X 及以下适用](https://consumer.huawei.com/cn/support/content/zh-cn00407281/)
9. [hdc 指南与命令列表](https://developer.huawei.com/consumer/cn/doc/doccenter-capabilities/hdc)
10. [应用数据备份恢复概述：仅系统应用可触发，应用仅配置](https://developer.huawei.com/consumer/cn/doc/HarmonyOS-guides/app-file-backup-overview)
11. [企业场景数据备份与还原：API 26.0.1，企业应用受限权限，PC/2in1](https://developer.huawei.com/consumer/cn/doc/HarmonyOS-Guides/enterprise-deploy-restore)
12. [企业备份 API 参考（英文）](https://developer.huawei.com/consumer/en/doc/harmonyos-references/enterprise-foundation)
13. [华为手机、平板最终用户软件许可协议（反向工程等限制）](https://consumer.huawei.com/cn/legal/software-license/eula/)
14. [数据克隆迁移到 HarmonyOS 5+ 官方指导](https://consumer.huawei.com/cn/support/content/zh-cn16025333/)
15. [HarmonyOS 6 支持机型](https://consumer.huawei.com/cn/support/harmonyos/models-6/)

**媒体/Android 官方**

- [新华网：Mate 90 系列搭载 HarmonyOS 7 发布（2026-10-02）](https://www.news.cn/tech/20261002/518302b4f9234a73a2bf167b50a62ec3/c.html)
- [新华网：Pura 90 出厂 HarmonyOS 6.1、6.1 适配机型（2026-04-27）](https://www.news.cn/tech/20260427/389b334788d7422fab7377b885e9b0bc/c.html)
- [IT之家：Mate 90 系列 HarmonyOS 7.0.0.130 SP10 升级（2026-12-07）](https://www.ithome.com/1/038/013.htm)
- [Android 12：ADB backup restrictions](https://developer.android.com/about/versions/12/behavior-changes-12#adb-backup-restrictions)

**社区/开源（证据级别低于官方）**

- [RealityNet/kobackupdec](https://github.com/RealityNet/kobackupdec) — 旧 HiSuite/KoBackup 解密，EOL 说明与 2026 v31 更新
- [Fay-Liang/hisuite-decryptor](https://github.com/Fay-Liang/hisuite-decryptor) — HarmonyOS 5+ `.info.json` PoC，1 star
- [JerryXie599/lovely-carve-harmonyos](https://github.com/JerryXie599/lovely-carve-harmonyos) — AGPL 取证插件 README
- [r33ya/Huawei-KoBackup-Decrypt](https://github.com/r33ya/Huawei-KoBackup-Decrypt) — HarmonyOS 4.2 KoBackup 14.7 样本
- [DIYgod/pinky issue #82](https://github.com/DIYgod/pinky/issues/82) — NEXT 无 ADB 的 USB 描述符检查（2026-11）
- [Stack Overflow #73164193](https://stackoverflow.com/q/73164193) — HarmonyOS 2.0 `adb backup` 旧报告
- 仓库星标/fork/推送日期来自 GitHub REST Search API 与 Repos API，查询日 2026-12-25。

**调研局限：** 未接真机，未验证 HiSuite 17.0.0.110 在 HarmonyOS 7 上的实际备份产物，未运行任何社区解密脚本。把本文件当作「立项与风险判断」依据；任何 Phase 1/2 开工前应先用合法自有设备与备份完成小型、可复现的技术验证和法务审查。
