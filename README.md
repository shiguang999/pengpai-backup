# 澎湃备份 · Pengpai Backup

面向 Windows 的原生桌面备份管理工具，附带可在 Linux / Docker 运行的网页管理版。
本仓库是**洁净室重新实现**的跨平台管理工具（Go 后端 + Python 协议适配 + 纯 Go
私有 SMB 服务 + 原创图标/桌面壳），源码与构建不依赖原始闭源 FPK；`references/`
仅单独归档用户提供的对照包。

当前版本：**1.1.36-native.9**（桌面版）/ **pengpai-desktop 1.0.0**。

![澎湃备份 native.9 真实多端备份工作台界面](assets/screenshot-native9-overview.png)

上图为 native.9 部署到本机后真实后端启动的界面：侧栏就绪/未就绪徽标（小米、Apple 就绪，
鸿蒙未就绪），多端概览不再显示平台会话胶囊；侧栏固定不滚动。实际工作区预览：
[小米工作区（大号设备切换器）](assets/screenshot-native9-xiaomi.png) ·
[Apple 工作区](assets/screenshot-native9-apple.png) ·
[备份位置与目录树](assets/screenshot-native9-locations.png)。
多设备切换效果（隔离真实后端 + 两台小米/三台 iPhone 测试样本）：
[小米大切换器](assets/screenshot-native9-xiaomi-switcher.png) ·
[iPhone 大切换器](assets/screenshot-native9-apple-switcher.png)。

## 多端备份工作台（Apple / 小米 / 鸿蒙）

> **能力边界**：小米备份/恢复已真机验证；Apple 已实现 USB MVP 适配器与真实页面/API，
> 但尚未在真 iPhone 上完成备份验收（需上游工具 + Apple 驱动）；鸿蒙仍为可行性评估页，
> 文件导入/系统备份尚未实现。独立设计原型文件保留演示数据，不用于实际运行。

- native.8 真实 UI 完成“平台工作区”重组：侧栏固定视口不滚动，精简为 4 组 10 个入口。
  **小米备份**用顶部 tabs 收纳备份记录、文件浏览、回收站、跨设备还原、云设备、小米登录，
  并展示真实已发现的多台小米设备条；**Apple 备份**用顶部 tabs 切换设备绑定、备份记录、
  工具与驱动，多台在线/离线 iPhone 各有独立卡片和备份动作；原独立的小米登录/云设备/
  目录与设备不再占侧栏。顶部与底部固定，不伪造进度/设备。
- native.9 进一步重做平台交互：去掉旧的窄设备条，小米/Apple 工作区使用大号富卡片
  设备切换器（≥76px 高，含图标、名称、备份数、连接状态；选择设备筛选记录并在切 tab
  时保持）。侧栏平台徽标按实际就绪状态显示：小米=协议运行时+SMB 助手，Apple=工具+驱动
  服务，未满足显示未就绪，不再写死「已支持」；鸿蒙未实现显示未就绪。顶栏会话胶囊按页面
  上下文：小米工作区才显示小米会话，Apple 显示空闲/已连接 N 台/备份中/未就绪，鸿蒙显示
  未接入，概览/设置等其他页隐藏。小米登录不再常驻空白扫码列：点击「开始扫码登录」直接
  弹出二维码模态窗；关闭后运行中可点「查看登录二维码」再次打开，过期/重新获取走重启流程。
- **一个备份根目录，自动生成所有子目录**：只需设置基础目录（如 `E:\Pengpai\`）。后端
  自动创建/使用 `<base>\pengpaiback`（小米）和 `<base>\apple`（Apple），再按设备显示名
  创建透明目录别名：`<base>\pengpaiback\Xiaomi 15 Ultra`、`<base>\apple\iPhone 15`。
  别名是指向协议/标准 iOS 所需的规范目录（`.guicang-devices\<设备>--<ID>` 与 UDID 目录）
  的 junction（Linux symlink），不破坏手机协议也不重复占用空间。原“目录与设备/设置备份
  位置”合为一个「备份位置」页，实时显示根目录/平台目录/设备目录树并只提供一个根路径输入。
  native.7 保存的 `E:\Pengpai\pengpaiback` 自动解释为根 `E:\Pengpai`，现有小米备份原地
  保留并出现友好目录别名；旧 `<pengpaiback>\apple` 备份按需迁移；旧默认/自定义兼容根
  不被删除。`GET /api/v1/storage/layout` 返回真实布局，详见
  [docs/APPLE-BACKUP-SETUP.md](docs/APPLE-BACKUP-SETUP.md)。
- Apple USB MVP 已实现：`GET /api/v1/platforms`、`/api/v1/apple/status` 与
  `POST /api/v1/apple/devices/{UDID}/backup`；每台不同 iPhone 独立目录/任务，可对多台
  并行发起（默认上限2，可配），支持增量与完整备份、设备/历史扫描、任务进度/错误。
  安装工具、驱动、存储布局、MVP 边界和真机验收见
  [docs/APPLE-BACKUP-SETUP.md](docs/APPLE-BACKUP-SETUP.md)。
- 小米多手机：协议并发上限提升为可配置（默认16 peers/16 streams per peer/32 DFS
  channels），每台 DID 独立目录/通道/RPC，状态按设备去重；新测试同时接收12个 UDP peer
  并验证双设备隔离。真机两台同时备份建议部署后实测。
- 独立可交互 HTML 原型：[design/multiplatform-backup.html](design/multiplatform-backup.html)
  （单文件、离线打开；`#overview` / `#devices` / `#apple` / `#harmony` 四个视图）。
- 设计预览：[多端概览](assets/design-multiplatform-overview.png) ·
  [Apple 规划页](assets/design-multiplatform-apple.png) ·
  [鸿蒙评估页](assets/design-multiplatform-harmony.png)。
- 产品/嵌入架构与分阶段方案：[MULTIPLATFORM-BACKUP-PROPOSAL.md](MULTIPLATFORM-BACKUP-PROPOSAL.md)。
- `te-xiaoniu-iphone-backup-1.0.zip` 分析：[docs/apple-backup-feasibility.md](docs/apple-backup-feasibility.md)。
  它是 fnOS x86_64 专用闭源 Linux FPK（实际版本1.0.33），**不能直接嵌入 Windows/Go
  应用**；建议用上游开源 libimobiledevice/idevicebackup2 自建 Apple 适配器，先做 USB PoC。
- 鸿蒙分析：[docs/harmony-backup-feasibility.md](docs/harmony-backup-feasibility.md)。
  HarmonyOS 5/6/7 无 adb、HDC 不是备份 API；建议先做 Windows MTP/PTP 照片文件导入，
  HiSuite 原生格式导入作为二期研究，不承诺系统全量备份/一键还原。
- 设计交互/响应式/审计说明：[docs/ui-multiplatform-design-notes.md](docs/ui-multiplatform-design-notes.md)。

## 功能概览

- **EXE 直接启动**：`pengpai-desktop.exe` 内嵌 WebView2 窗口，不再依赖 BAT；关闭窗口
  隐藏到系统托盘，再次启动唤回已有窗口，不会重复启动后台。
- **原创品牌图标**：深青云朵 + 珊瑚备份箭头，多尺寸 ICO 嵌入 EXE（资源管理器、窗口、
  托盘一致）。
- **重新设计的完整管理界面**：深青侧栏 + 暖奶油主区。native.8 精简并固定侧栏不滚动，
  10 个一级入口（多端概览、全部设备、小米备份、Apple 备份、鸿蒙接入、保留策略、备份任务、
  备份位置、设备与 Web 服务、运行日志）；小米登录/云设备等归入小米工作区 tabs，备份
  记录/目录树/设备别名合并进备份位置页。真实 Apple/小米设备与备份混排，不显示演示数据。
- **内存占用优化**：桌面 WebView2 默认追加 `--disable-gpu`（可用
  `PENGPAI_DESKTOP_KEEP_GPU=1` 恢复硬件 GPU）。隔离全新profile实测任务管理器口径从约
  137–139MB降到 **90.8–93.7MB（省44–48MB/32%–34%）**；部署到真实本机后实测从用户截图
  **136.9MB→111.3MB**（省25.6MB/约19%，真实profile渲染进程更大）。页面/恢复流程未改，
  TrySuspend 实验已回退。方法与边界见 [docs/MEMORY-OPTIMIZATION.md](docs/MEMORY-OPTIMIZATION.md)。
- **Apple iPhone/iPad USB 备份（MVP）**：后端调用上游 libimobiledevice 工具，按标准
  iOS 备份目录保存到 `<备份根目录>\apple\`，规范 UDID 目录与设备名别名并存；支持多台设备、增量/完整备份、历史/
  大小/完整性扫描；MVP 不含加密备份、还原、内容浏览、Wi-Fi/RSD。上游工具通过
  `build/fetch-apple-tools.ps1` 可选下载（固定版本/SHA，不提交二进制）或手动放入
  `apple-kit/bin`，Apple 驱动需单独安装。状态 `tools_missing`/`driver_missing` 会明确
  提示，不会假装备份可用。**与 te-xiaoniu 参考截图相比仍缺内容分类概览/相册/联系人/
  短信等浏览、共享 App、导出 ZIP、还原、Wi‑Fi/加密/历史版本**，详见
  [docs/APPLE-REFERENCE-FEATURE-GAP.md](docs/APPLE-REFERENCE-FEATURE-GAP.md)。
- **多台手机备份**：小米协议由单会话硬上限扩展为可配置多 peer/多通道（默认16台并发
  peers/32通道，独立设备存储）；Apple 每台 UDID 独立任务，可并行不同设备，同设备防重复；
  SMB 助手支持多连接；保留策略/任务历史按设备和平台区分。
- **Web 管理服务默认关闭**：桌面向后端只监听随机回环端口供内嵌窗口使用；在
  「设备与 Web 服务」开启后才监听
  `http://127.0.0.1:8080/app/pengpai-yueqihe/`，也可随时关闭，不影响桌面窗口。
- **防火墙按需确认**：每次启动先只读检查真实入站规则；缺失/路径或端口变化时才中文
  提示，用户同意并通过 UAC 后创建三条定向规则（SMB TCP 1445、KCP UDP 49520、
  mDNS UDP 5353）。规则有效时不重复询问；8080 仅回环，无需放行。
- **Windows 发现排障**：Server 2022 有线网卡 + WiFi 手机无法发现时，见
  [TROUBLESHOOT-WINDOWS-DISCOVERY.md](TROUBLESHOOT-WINDOWS-DISCOVERY.md) 与只读脚本
  `deploy/windows/Test-PengpaiDiscovery.ps1`；1.1.45 本身没有有线/WiFi 发现修复。
- **1.1.45 参考同步**：DFS 重试/MD5/清理安全/诊断协议已合入 native，保留全部 Windows
  适配；差异与未同步项见 [VERSION-1.45-SYNC.md](VERSION-1.45-SYNC.md)。
- **云设备名称可修改**：默认取当前电脑名 `COMPUTERNAME`；可改成 1–32 个字符的名称
  或恢复主机名，运行中协议会重新发布设备名与 mDNS 广播。
- **备份位置管理**：新默认根目录 `%LOCALAPPDATA%\Pengpai\share`；只需配置基础路径
  （如 `E:\Pengpai\`），平台/设备目录自动生成，不再分别配置目录与设备。可选择/输入
  绝对根路径并迁移（逐文件 SHA-256 校验，保留原目录），移除记录或显式删除非当前目录，
  当前/默认目录受保护，应用会自动重启后台使新位置生效。
- **保留策略与自动清理**：按设备+类型保留最新 N 份，默认保留 7 份、自动清理关闭；
  清理只移入回收站，不永久删除，不碰未完成备份。
- **任务历史、云设备管理、跨设备还原**：任务覆盖手机接收/清理/还原共享；真实云目录
  可查询并按版本+确认移除历史设备；跨设备还原以 Windows 私有副本实现只读共享视图，
  已在真实小米 15 Ultra 上验证手机恢复完成且源备份哈希不变。
- **Linux / Docker 网页版**：同一 Go 后端与内嵌页面可直接在 Linux 监听
  `127.0.0.1:8080`，提供本机网页管理；见 [DEPLOY-LINUX-DOCKER.md](DEPLOY-LINUX-DOCKER.md)。

## 快速开始（Windows）

从源码构建完整便携包需要 Windows x64、Go 1.27+ 与 Internet 首次下载 Python
嵌入式运行时/依赖。构建入口和说明见 [build/README.md](build/README.md)：

```powershell
powershell -NoProfile -ExecutionPolicy Bypass -File build\build.ps1
```

产物位于 `dist\Pengpai-Windows-x64\`。发布目录运行时不需要安装 Go、Python
或管理员权限；WebView2 使用系统已安装的 Microsoft Edge WebView2 Runtime。

双击 `pengpai-desktop.exe` 即可（`start.cmd` 仅作为旧快捷方式兼容入口）。更完整的
功能、防火墙、数据位置与已知限制见 [README-WINDOWS.md](README-WINDOWS.md)。

## 快速开始（Docker / Linux）

```bash
docker compose up -d --build
# http://127.0.0.1:8080/app/pengpai-yueqihe/
```

或原生 Linux：

```bash
./deploy/linux/build-linux.sh
PENGPAI_SMB=off ./dist-linux/pengpai-web-linux-amd64 \
  --data-dir ./pengpai-data --share-dir ./pengpai-data/share \
  --listen 127.0.0.1:8080 --no-browser
```

按需求，Linux/Docker 版只提供重新设计的管理页面与基础后端 API，不包含 Windows
桌面壳、小米手机协议运行时、SMB 助手与手机备份/还原；完整说明、systemd 安装和
排障见 [DEPLOY-LINUX-DOCKER.md](DEPLOY-LINUX-DOCKER.md)。

## 仓库结构

| 路径 | 说明 |
|---|---|
| `src/` | Go 1.23+ 原生管理后端（标准库 only），含内嵌重设计页面 |
| `protocol/` | 适配 Windows/Linux 的原协议 Python 源码（公开根证书、无账号数据） |
| `smb/` | 纯 Go SMB 助手（vendored softwarity/smbserver）与协议兼容修复 |
| `desktop/` | Windows 桌面壳：WebView2、系统托盘、单实例、防火墙确认（含 vendor） |
| `deploy/linux/` | Linux 构建脚本、systemd unit、安装脚本 |
| `build/` | Windows 便携包构建、E2E/功能冒烟、工具引导脚本 |
| `assets/` + `pengpai.ico` | 原创图标生成脚本、PNG/SVG、Windows 资源 `.syso` |
| `src/web/` | 无外部依赖的 HTML/CSS/JS 重设计管理页面 |
| `Dockerfile`、`docker-compose.yml`、`.dockerignore` | 仅 Linux 网页版的镜像与 Compose |
| `DEPLOY-LINUX-DOCKER.md` | Docker/Linux 部署、持久化与 systemd 说明 |
| `design/multiplatform-backup.html` | Apple/小米/鸿蒙多端备份工作台 HTML 交互原型（演示数据） |
| `MULTIPLATFORM-BACKUP-PROPOSAL.md`、`docs/` | 多端嵌入架构、Apple/鸿蒙可行性、设计说明 |
| `TROUBLESHOOT-WINDOWS-DISCOVERY.md` | Server 2022 有线/WiFi 发现排障、日志位置、端口/防火墙/AP 检查 |
| `VERSION-1.45-SYNC.md` | 1.1.36→1.1.45 差异结论、已同步协议改动与未移植功能边界 |
| `references/` | 用户提供的 1.1.36 与 1.1.45 原始 FPK 参考包（仅作对照/兼容研究，不属于构建输入；含第三方闭源内容） |

## 测试与验证

在 Windows 开发环境已验证：

- Go 后端 `go vet` 干净，**147 个顶层测试**通过（135 既有/适配 + 新增12项统一目录布局、
  别名 junction、平台 root、兼容迁移/扫描去重/API）；桌面壳 `go vet`/测试通过，包含
  WebView2 参数合并/恢复/opt-out 测试。native.9 新增动态平台就绪状态测试，总顶层测试
  **148 项**通过。
- 打包基础 E2E **36/36**、新功能 API **34/34**、桌面无界面生命周期自检通过。
- 协议测试 **47 项通过（1项真实 helper 条件跳过）**，含新增12项多手机并发/双设备隔离；
  还原自测 **36 项**。真实 Web UI 通过 Headless Edge+CDP 多场景测试（真实 Go 后端
  `driver_missing` 状态与新版界面已实机启动截图核对）。Apple 真机备份待验收。
- native.8 新工作区/合并布局 UI 通过 Headless Edge+CDP **109 项**场景（sidebar/小米6 tabs/
  Apple 3 tabs/多设备/单根目录/布局树/空状态/1100宽无横向溢出）。Apple 官方
  Mobile Device Support 已在本机安装，运行中 app 的 Apple 状态实测 `ready`。
- native.9 使用隔离真实 Go 后端（2台合成小米设备、3台离线 iPhone、标准备份夹具）
  通过 Headless Edge+CDP **21 项断言**：动态就绪徽标/无已支持、旧设备条消失、大切换器
  高度与选择筛选、Apple记录筛选/卡片高亮、上下文会话胶囊、二维码首次弹窗及运行中重新
  打开、固定侧栏。真实 QR 截图含登录令牌仅留本地不提交。Apple 官方 Mobile Device
  Support 安装后运行中 app 的 Apple 状态实测 `ready`（本机没有连接 iPhone）。
- 真实 WebView2 窗口可见、托盘图标/隐藏/单实例唤回、关闭/恢复；Swipe Navigation
  与浏览器快捷键导航已关闭，不会出现左右回退箭头。
- 真实用户 UAC 批准后三条防火墙定向规则创建并逐项校验；真实账号默认设备名更新为
  当前电脑名；现有真实备份 11 文件哈希未变。
- 真实手机完成一次跨设备还原；Linux Go 后端（管理网页版）已交叉编译并在 Ubuntu
  24.04 WSL2 中实际运行：`/healthz` 返回 `os=linux`，`/app/pengpai-yueqihe/` 返回
  HTTP 200 与完整重设计页面。`docker compose config` 校验通过；本机 Docker daemon
  当时未启动，因此实际 `docker build` 需在带 daemon 的机器上执行。
- Git 仓库的**干净克隆**（只有提交内容、无预编译 EXE）已实际重新跑通
  `build/build.ps1`：Go 后端、桌面壳、SMB 助手、图标/资源和 ZIP 全部生成成功。

## 隐私与不包含内容

本仓库只提交可为 Windows/Linux 重新构建的洁净室源码、构建/部署脚本、文档、图标和
第三方许可。源码部分**不依赖、也不包含**原始 FPK 或闭源 Go ELF；`references/` 下单独
归档的两个原始 ZIP 是用户明确要求保留的对照参考包，仅供兼容性研究，不参与构建。
除此之外**不包含**：恢复出的原始前端资产、用户真实备份、
`%LOCALAPPDATA%\Pengpai` 数据、本机日志、账号/证书/签名密钥、临时工具缓存、生成的
便携运行包或测试产物。原闭源二进制与第三方商标权利归各自权利人；详见
[THIRD-PARTY-NOTICES.md](THIRD-PARTY-NOTICES.md) 及各组件内的
`LICENSE` 文件。请只在可信局域网内使用管理/备份功能，不要把管理页面映射到公网。
