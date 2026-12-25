# 多端备份（Apple / 小米 / 鸿蒙）产品设计、嵌入方案与可行性

> **native.8 落地状态**：在 native.7 基础上，真实 UI 已改为小米/Apple 平台工作区（顶部
> tabs 归并登录、云设备、文件、回收站、还原等）；统一备份根目录自动生成
> `pengpaiback\<设备名>` 与 `apple\<设备名>` 别名；WebView2 默认软件渲染把实测内存从
> 约138MB降到约91–94MB。Apple 官方 Mobile Device Support 已在开发机安装，状态 ready。
>
> **native.7 落地状态**：本文的多端概览/设备/Apple/鸿蒙评估设计已集成进真实 `src/web`
> 应用；Apple **USB MVP 适配器已实现**（Go + 上游 idevicebackup2，多台 UDID、增量/
> 完整备份、历史/进度/错误，尚待真机验收；不含加密/还原/内容浏览/Wi-Fi）；
> 小米已支持多手机并发配置并可真机备份/恢复；鸿蒙仍只是评估页，文件导入未实现。
> 安装/API/MVP 边界见 [docs/APPLE-BACKUP-SETUP.md](docs/APPLE-BACKUP-SETUP.md)。
>
> 本文配套 HTML 原型 [design/multiplatform-backup.html](design/multiplatform-backup.html)
> 和技术分析 [docs/apple-backup-feasibility.md](docs/apple-backup-feasibility.md)、
> [docs/harmony-backup-feasibility.md](docs/harmony-backup-feasibility.md)。
> 原型内全部为**演示数据/规划状态**，没有连接真实手机，也不表示 Apple/鸿蒙备份已实现。
> 当前已真实完成的是小米 15 Ultra 的备份与跨设备恢复。

## 1. 设计方向

![多端概览设计](assets/design-multiplatform-overview.png)

当前 native.6 页面是“小米备份工具 + 本地管理”的信息架构。要同时容纳 Apple、小米、鸿蒙，
页面首先应该从“备份记录列表”升级为**多端设备与备份工作台**：

- 左侧导航按任务分组，而不是按小米功能堆叠：
  - 工作台：多端概览、全部设备
  - 设备与备份：小米备份、Apple 备份、鸿蒙接入、备份记录、文件与恢复
  - 策略与自动化：保留策略、定时任务
  - 连接与集成：存储位置、协议与连接、云与设置
  - 运行日志、帮助与反馈
- 概览首屏用平台筛选（全部 / Apple / 小米 / 鸿蒙）和统一设备卡片展示：
  设备型号、平台、连接状态、最近备份、可用空间、下一步动作。
- **能力成熟度必须显式标注**：已支持 / 规划接入 / 评估中 / 需验证。不能把 Apple/鸿蒙
  演示卡片做成看似已完成的备份。原型上每个模拟记录都有“演示/规划预览/需评估”标签，
  底部固定声明“演示数据，不代表已上线功能”。
- 每个平台保留自己的“接入详情页”：
  - [Apple 设计视图](assets/design-multiplatform-apple.png)：USB 首次完整 + Wi-Fi 增量路线、
    信任此电脑 → 选择存储位置 → 首次备份三步接入向导、加密备份、历史版本/增量时间线。
  - [鸿蒙设计视图](assets/design-multiplatform-harmony.png)：照片/文件导入（建议先行）与
    系统全量备份（需评估）两条路线分开展示，并有三平台能力对照矩阵。
- 统一抽象数据模型：Device(platform/id/name/model/os/connection)、Backup(deviceId/time/kind/
  state/bytes/encrypted)、Task、Storage。不同平台适配器只负责产出统一结果，保留策略/
  任务/文件浏览/存储位置/日志等公共能力复用。

打开原型（自包含单文件、无外部资源）：

```text
design/multiplatform-backup.html#overview
design/multiplatform-backup.html#devices
design/multiplatform-backup.html#apple
design/multiplatform-backup.html#harmony
```

原型经 `node --check`、无重复ID/无内联事件/无外部 CDN 检查，并用本机 Edge Chromium
无头模式对 overview/devices/apple/harmony 四个视图分别截图验证。后续落地时可将该
页面拆成 `src/web` 的多端页面，但需等后端适配器接口稳定后再接真实数据。

## 2. 总体嵌入架构（建议）

```text
┌──────────────────────────────────────────────────────────────────┐
│ 桌面壳 pengpai-desktop.exe（WebView2） / 可选 Web 127.0.0.1:8080 │
└──────────────────────────────┬───────────────────────────────────┘
                               │ /api/v1（Go 统一 API）
                 ┌─────────────▼─────────────┐
                 │ Go Core 多端控制器          │
                 │ 设备/任务/保留策略/文件/存储│
                 └───┬─────────┬─────────┬───┘
        ┌────────────┘         │         └──────────────┐
        ▼                      ▼                        ▼
 小米适配器（已有）       Apple 适配器（新）       鸿蒙适配器（分阶段）
 Python协议+Go SMB       自有 Go + usbmuxd/       Windows MTP/HDC文件导入
 真实备份/增量/恢复      libimobiledevice          （系统全量备份另做研究）
                         idevicebackup2 等
        │                      │                        │
        ▼                      ▼                        ▼
 `<Backup>` 目录         iOS 标准备份目录 +         `<导入>/照片视频文档`
 `.AllBackup/.AppBackup` 自有索引/可选 restic       用户可见文件
```

- **UI 永远只连接我们的 Go Core**；平台适配器只输出统一 JSON/事件，前端不直接调用
  某个第三方包的管理 UI/私有 API。
- 小米适配器保持现状（已验证），新增 `platform=xiaomi` 标识，不破坏已有记录/回收站/
  还原共享路由。
- 备份存储建议按平台分区，例如默认根下 `xiaomi/`、`apple/`、`harmony-import/`；
  平台迁移/历史需要版本和格式标识。不要未经迁移直接改变现有小米默认目录布局。
- 任务/保留策略/日志可复用；Apple 的加密密码、鸿蒙的备份密码只在用户端保存/安全
  存储，不写明文日志。所有第三方适配器进程使用受限子进程、超时和脱敏输出。

### 建议的平台适配 API（尚未实现，仅接口草案）

```text
GET  /api/v1/platforms
       -> [{id:"xiaomi",status:"supported",capabilities:[...]},
           {id:"apple",status:"planned",...}, {id:"harmony",status:"evaluation",...}]
GET  /api/v1/devices?platform=...
GET  /api/v1/apple/devices
POST /api/v1/apple/devices/{udid}/backup        # 需真机 PoC 后定稿
GET  /api/v1/apple/backups/{id}/contents
POST /api/v1/harmony/import/sources             # 未来 MTP 导入
```

在未实现前 `/platforms` 可只返回能力状态；原型不调用任何这些草案接口。

## 3. `te-xiaoniu-iphone-backup-1.0.zip` 可以用吗？能不能嵌入？

结论：**不能原样用于我们的 Windows 应用，也不能直接嵌入现有 Linux Web 产品。**
它可作为产品功能/备份流程的参考，以及 fnOS x86 NAS 上的独立第三方工具。

事实摘要（完整证据见 Apple 报告）：

- 文件名写 `1.0`，实际内部版本是 **1.0.33**。ZIP 123,564,863 B，SHA-256
  `c7f642a9…a5d05033`；30条 FPK checksums 和 11,436条内层 SHA256SUMS 全部匹配。
- 这是 **fnOS（飞牛 NAS）专用 x86_64 FPK**：Linux ELF `xiaoniu-server` 与
  `engine-sandbox` 为 Go 1.26.4 `GOOS=linux` 静态程序，需要 glibc≥2.36、Linux 命名空间/
  bubblewrap、udev、root 生命周期；没有 Windows PE 服务端。嵌在运行时目录里的
  `wintun.dll` 只是跨平台 Python 包附带的资源，不是 Windows 可执行能力。
- 备份栈包含私有修补的 usbmuxd、libimobiledevice/idevicebackup2、restic、便携
  Python/pymobiledevice3。工作方式大致是：设备配对/信任 → 标准 iOS backup →
  内容读取（Manifest.db/plist）→ restic 版本/去重 → 导出/恢复；Wi-Fi/RSD 为高风险
  兼容层。包内自证记录显示该 native runtime 的真机备份“not tested”。
- 鉴权绑定 fnOS 网关/OpenAPI 本地 socket；产品模式不监听面向普通客户端的 TCP API。
  真正的 UI 被编进 Go ELF（约155个 web 源资产）并耦合 fnOS 的 `@trimjs/web-app`/
  App Auth。`ui/` 目录只有 iframe 配置和两个图标，**无法抽出来当独立前端嵌入**。
- 许可/供应链有红灯：没有第一方 LICENSE/README/源码；包内含修改版 libimobiledevice/
  usbmuxd（LGPL/GPL 系）和 GPL-3.0 的 pymobiledevice3，却未随包提供对应完整源码。
  需要 OSS/法务评审，不能把包直接打包进我们的发布物。

可选的嵌入路线：

| 路线 | 判断 | 适用与代价 |
|---|---|---|
| A. 把 FPK 当独立 fnOS 应用部署，我们的 UI 只放链接/说明 | 仅 fnOS x86 NAS 可行 | 不嵌入、不控制其 UI/数据格式；用户可能需另装应用；不是统一体验 |
| B. 尝试当普通 Linux/Docker 服务运行并反代 | 低到中，不推荐 | 要绕过/重写 fnOS 鉴权与生命周期、root/udev/userns、USB 直通、mDNS；闭源升级易坏，许可风险仍在 |
| C. 自建 Apple 适配器（推荐） | 可实现，需真机 PoC | 用上游开源 libimobiledevice/idevicebackup2 或 Apple Devices 驱动服务，做自己的 Go 适配器、存储/索引/UI；先 USB 后 Wi-Fi；不能复制该包前端/后端代码 |

建议 Apple 路线：

1. **0–5天 PoC**：在目标 Windows 电脑用 Apple 官方驱动/Apple Mobile Device Support（或
   自行验证的上游 libimobiledevice 构建），真机检测/信任并完成 `idevicebackup2` 标准
   备份；读取 `Manifest.db` 验证联系人/照片等索引。若 Windows 原生 USB 不通，再评估
   Linux helper + USB 直通，不作为默认承诺。
2. **2–4周 MVP（仅 USB）**：Go AppleService 子进程管理、备份任务/进度/取消、加密开关
   与密码安全处理、备份列表/大小、内容只读浏览与导出；先不承诺海量数据恢复。
3. **后续里程碑**：恢复、Wi-Fi 增量/配对、iOS 17+ RSD 兼容、历史去重/硬链接；每步以
   真机验证为准。Windows 原生与 Wi-Fi/RSD 是风险最高部分，排期不要对外说已实现。

## 4. 鸿蒙能做到什么？

结论：**现在不能承诺 HarmonyOS 全量系统备份/一键还原。先做 Windows MTP 文件/照片导入。**

- HarmonyOS 5+（NEXT 谱系，覆盖 5/6/6.1/7）无 Android adbd，ADB 路线失效；开发者
  HDC 是调试通道，不是系统备份 API。`hdc file recv` 可拉用户可见媒体或调试签名应用的
  沙箱，不能读取普通正式应用的私有数据；没有公开 `hdc backup` 命令。
- 华为官方 HiSuite 17 支持到 HarmonyOS 7，但只有面向用户的 Windows GUI；未发现公开
  第三方备份 API/CLI/COM/插件 SDK。应用侧 BackupExtensionAbility 由系统触发，不是
  第三方 PC 可调用的备份接口；企业 API 需受限的 ENTERPRISE_MANAGE_BACKUP 权限。
- 现实分阶段：
  1. **Phase 0（可立即规划）**：Windows 上通过 MTP/PTP（WPD）导入照片、视频、文档等
     用户可见文件到统一存储；标为“文件导入”，不含联系人/短信/应用数据/系统还原。
  2. **Phase 1（实验）**：HDC 只读媒体/调试应用 POC，不作为普通用户功能或承诺。
  3. **Phase 2（预研）**：导入用户自己用 HiSuite 生成的备份（用户记密码）——HarmonyOS
     5+ 新格式解密只有极早期社区项目线索，未独立验证；旧版 KoBackup 工具已 EOL；
     涉及法律/兼容/隐私高风险，不进入主功能承诺，不做私有协议逆向或绕过授权。

与已有小米路线不同：小米已完成真机备份/恢复；Apple 有清晰开源引擎与标准备份目录路线；
鸿蒙当前只有“文件/照片导入”能诚实交付。UI 原型用“评估中/需验证”标签表达这一点。

## 5. 建议实施顺序与需用户确认的信息

1. 先把原型评审定稿，之后将当前 `src/web` 的多端导航和 Apple/鸿蒙“规划/评估”页接入；
   不改变现有小米功能。
2. 开始 Apple USB 真机 PoC：需要确认一台可连接 Windows 测试电脑的 iPhone/iPad、
   iOS 版本、是否能安装/已安装 Apple Devices 驱动，以及测试数据范围。
3. 鸿蒙先做 MTP 导入原型：需要确认一台 HarmonyOS 机型/版本（5/6/7 或 4.x）和要导入的
   文件类型；不先投入私有备份格式逆向。
4. 任何第三方依赖/许可（libimobiledevice LGPL、pymobiledevice3 GPL 等）在分发前单独评审。
