# 澎湃备份 · Pengpai Backup

面向 Windows 的原生桌面备份管理工具，附带可在 Linux / Docker 运行的网页管理版。
本仓库是**洁净室重新实现**的跨平台管理工具（Go 后端 + Python 协议适配 + 纯 Go
私有 SMB 服务 + 原创图标/桌面壳），源码与构建不依赖原始闭源 FPK；`references/`
仅单独归档用户提供的对照包。

当前版本：**1.1.36-native.6**（桌面版）/ **pengpai-desktop 1.0.0**。

![澎湃备份重设计桌面管理界面](assets/screenshot-desktop.png)

## 多端备份（Apple / 小米 / 鸿蒙）设计原型

> **原型设计阶段**：当前已实现并真机验证的是小米备份；Apple 与鸿蒙仅完成可行性分析
> 和界面概念，不是已上线功能。原型里全部是演示数据。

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
- **重新设计的完整管理界面**：深青侧栏 + 暖奶油主区，13 个页面（概览、备份记录、
  文件浏览、回收站、自动保留、任务、跨设备还原、云设备、备份位置、设备与 Web 服务、
  目录与设备、小米登录、运行日志）。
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
- **备份位置管理**：默认 `%LOCALAPPDATA%\Pengpai\share\Backup`；可选择/输入绝对
  路径并迁移（逐文件 SHA-256 校验，保留原目录），移除记录或显式删除非当前目录，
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

- Go 后端 `go vet` 干净，**103 个顶层测试**通过；桌面壳 `go vet`/测试通过。
- 打包基础 E2E **36/36**、新功能 API **34/34**、桌面无界面生命周期自检通过。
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
