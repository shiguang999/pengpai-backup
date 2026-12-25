# Apple iPhone / iPad 备份（USB MVP）使用与开发说明

本功能是自建 Apple 适配器，**不嵌入 `te-xiaoniu-iphone-backup` 闭源 FPK**：Go 后端
调用上游开源 `libimobiledevice` 命令行工具，按 Apple 标准备份目录保存，再由澎湃自己
的页面/任务系统展示。参考包只用于验证路线与格式。

## 已实现范围

- 检测 `idevice_id`、`ideviceinfo`、`idevicebackup2` 三个工具（可配置工具目录/PATH）。
- USB 设备发现/信息（`idevice_id -l`、`ideviceinfo`）与离线已备份设备列表。
- 为**每台不同 UDID** 独立开始增量或完整备份；默认最多 2 台 Apple 设备并行
  （`PENGPAI_APPLE_MAX_CONCURRENT`，范围1–8），同一 UDID 同时只允许一个任务。
- 标准 iOS 备份根：`<统一备份根目录>\apple\<UDID>\`（例如配置 `E:\Pengpai\` 后规范目录为
  `E:\Pengpai\apple\00008110-...\`），与小米 `<根>\pengpaiback` 完全分开。连接/发现设备或
  备份元数据可用后，后端自动创建友好别名 `E:\Pengpai\apple\<设备名>\`（如 `iPhone 15`），
  它是指向真实 UDID 目录的 junction/symlink，不重复占用空间。小米同理：
  `E:\Pengpai\pengpaiback\<设备名>\` → `.guicang-devices\<设备名>--<ID>`。
- Apple 页面列出所有在线/离线设备、真实备份历史/大小/文件数/完整性；概览与全部设备
  混排小米、Apple 真实设备，不展示假设备或假备份。
- Go 任务历史 source=`apple`，记录进度百分比/错误/完成状态；非用户主动停止时
  `idevicebackup2` 的退出码/输出会脱敏后显示。
- 重新扫描的标准文件：`Info.plist`、`Status.plist`、`Manifest.plist`、`Manifest.db`。
  `SnapshotState` 须为 finished 或空；XML plist 可读设备名/型号/系统/加密标记，
  binary plist 无法解析时回退 UDID/零值（不影响 `idevicebackup2` 真正备份）。

**MVP 尚未实现**（页面明确标为不可用/规划中，不伪装）：

- 加密备份创建/密码输入（不会接收或记录 iOS 备份密码）；若检测到已加密备份/密码提示，
  任务会失败并提示先在 iPhone 关闭本机备份加密后重试。
- 从 Apple 备份还原设备、删除备份、内容浏览/导出（Manifest.db SQLite/按文件提取）、
  Wi-Fi/网络设备、iOS 17+ RSD、历史多版本/去重。
- **尚无真 iPhone 在我们后端上的成功备份记录**；工具加载和真实错误路径已在本机验证，
  `idevicebackup2` 参数与标准说明来自上游1.4 CLI help。首次真机部署需按下方清单验收。

## 1. 安装 Apple 工具和 Windows 驱动

### A. Apple 设备驱动/USB 服务（必需，另行安装）

Windows 上 `libimobiledevice` 工具通过 Apple Mobile Device Service / usbmuxd 连接手机。
从 Apple 官方渠道安装 Apple Devices 或 iTunes，确认系统服务
`Apple Mobile Device Service` 正在运行；然后用数据线连接 iPhone，解锁并点「信任」。
不需要安装 fnOS，也不需要运行参考 FPK。

Windows 11/10 已带 winget 时，可直接安装 Apple 官方的 Mobile Device Support 组件
（仅安装驱动/USB 服务，不必安装完整 iTunes）：

```powershell
winget install --id Apple.AppleMobileDeviceSupport --exact `
  --accept-package-agreements --accept-source-agreements
Get-Service 'Apple Mobile Device Service' | Select Name,Status,StartType
```

本机已通过该方式安装 `Apple Mobile Device Support 19.4.0.10`，服务为 Running；随后实际
运行中的 app `GET /api/v1/platforms` 从 `driver_missing` 变为 `ready`，
`idevice_id.exe -l` 退出码0（开发机当时没有插 iPhone，所以 connected 为空）。
安装后刷新 Apple 页即可，不需要重启电脑；若仍显示 `driver_missing`，检查服务是否被
组策略/安全软件停止，或在服务管理器手动启动并查看 `driverError`。

### B. 上游 libimobiledevice 工具（二选一）

本仓库**不提交/不内置**第三方二进制。发布目录的 `apple-kit\bin` 或 PATH 找到工具即可：

1. **可选自动获取脚本**（从社区自动构建的 upstream Windows x64 release 直接下载，
   固定版本与 SHA-256，仅放入被 `.gitignore` 忽略的 `apple-kit/bin`，不提交 Git）：

   ```powershell
   powershell.exe -NoProfile -ExecutionPolicy Bypass -File .\build\fetch-apple-tools.ps1
   ```

   脚本抓取 `chrstph-gg/libimobiledevice-suite` 的 `v20261220`（上游 libimobiledevice 1.4.0
   系列），归档 SHA-256 `98acd667…3245d9`。这是第三方社区构建，不是 Apple 官方组件；
   仓库未把其 EXE/DLL 作为自有源码提交。生产分发前请自行核对上游 LGPL/GPL/其他依赖
   许可证与源码提供义务。
   当前开发构建的本地 `dist/` 包可选带上此工具目录；**公开 Git 仓库没有这些二进制**，
   干净克隆需安装系统工具或运行脚本后重新打包。
2. 手工把上游构建的 `idevice_id.exe`、`ideviceinfo.exe`、`idevicebackup2.exe` 及同目录
   所需 DLL 放到 `<程序目录>\apple-kit\bin`（或 `apple-kit`、PATH、环境变量指向的单工具）。
   也可以从 MSYS2 `mingw-w64-x86_64-libimobiledevice` 或自行从上游源码构建。

工具查找顺序：`PENGPAI_APPLE_TOOLS_DIR`/`PENGPAI_APPLE_BIN_DIR` →
`<exeDir>/apple-kit/bin` → `<exeDir>/apple-kit` → `<cwd>/apple-kit/bin` →
`<cwd>/apple-kit` → PATH。单独覆盖变量：`PENGPAI_APPLE_IDEVICE_ID`、
`PENGPAI_APPLE_IDEVICEINFO`、`PENGPAI_APPLE_IDEVICEBACKUP2`。不联网下载。

## 2. 状态判断

| `GET /api/v1/apple/status` 的 status | 含义 | UI |
|---|---|---|
| `ready` | 三个工具齐且 `idevice_id -l` 可联系设备服务；无手机也算 ready | 允许对在线设备发备份，无设备提示连接/信任 |
| `tools_missing` | 缺一个或多个工具，`available=false` | 工具缺失，禁用备份，展示 `installHint` |
| `driver_missing` | 工具已找到但 `idevice_id -l` 退出错误，如 `Unable to retrieve device list!` | 驱动服务未就绪，禁用备份，展示 `driverError`/驱动提示 |

无设备服务时 `idevice_id -l` 可能要5秒左右退出；页面轮询对非就绪状态退避，避免高频
重复调用。`GET /api/v1/platforms` 返回 Xiaomi=supported、Apple=当前上述状态、
Harmony=evaluation。

## 3. 备份 API 与存储

```text
GET  /api/v1/platforms
GET  /api/v1/apple/status      （/devices、/backups 返回同 payload）
POST /api/v1/apple/devices/{UDID}/backup     body 可选 {"full":true|false}
```

POST 沿用既有 CSRF/Origin 写保护，成功 `202 {ok:true, task, full, mode}`。错误 status/code：

| HTTP | code | 场景 |
|---|---|---|
| 400 | `invalid_udid` / `bad_json` | 非法 UDID 或 JSON |
| 404 | `apple_device_not_found` | 当前未连接该 UDID |
| 409 | `apple_tools_missing` | 工具缺失（附 installHint） |
| 409 | `apple_backup_active` | 同一 UDID 已在备份 |
| 409 | `apple_backup_needs_password` | 检测到加密备份/需要密码 |
| 409 | `no_storage_selected` | 未选备份目录 |
| 429 | `apple_backup_limit` | 并行数达到上限 |
| 503 | `apple_driver_missing` | 设备服务不可用 |

命令构造：`idevicebackup2 -u <UDID> backup [--full] <当前备份根>\apple`；使用
`exec.CommandContext` 无 shell、无密码 stdin，子进程环境剔除 `BACKUP_PASSWORD*`。
不同 UDID 写各自 `<appleRoot>/<UDID>/`，任务互不覆盖。扫描时从目录/XML Info.plist
取元数据，递归统计字节/文件数，不向页面暴露绝对备份路径。

`PENGPAI_APPLE_MAX_CONCURRENT` 控制 Apple 并行任务上限（默认2，最大8）。
`PENGPAI_APPLE_TOOLS_DIR` 等控制工具；超时默认6小时；取消通用任务历史不会强杀
Apple 子进程（MVP 限制），应用关闭时会取消并等待。

## 4. 首次真机验收清单

1. 安装 Apple Devices/iTunes 或确认 Apple Mobile Device Service 运行；放置工具。
2. `GET /api/v1/apple/status` 应 `status=ready, toolsFound=true, driverError` 无；
   直接运行 `apple-kit\bin\idevice_id.exe -l` 应列出 UDID。
3. USB 连接并解锁/信任；页面 Apple 页出现设备卡，显示真实型号/名称/系统版本。
4. 点「增量备份」或「完整备份」；后端日志应显示任务开始/进度/完成，任务历史 source=apple。
5. 检查 `<备份根>\apple\<UDID>\`（或友好别名 `<根>\apple\<设备名>\`）出现 `Manifest.db`、
   `Manifest.plist`、`Status.plist`、`Info.plist`，API `complete=true`、bytes/files 合理；
   不要手动编辑备份。
6. 拔线后刷新应保留离线设备和备份；插第二台 iPhone（不同 UDID）应各自建卡、目录、
   任务，可分别/并行发起；第二台不会覆盖第一台。
7. 加密备份当前不支持：iPhone 设置 → 通用 → 传输或还原 iPhone → 本机备份加密关闭后
   再试；若已有加密备份，页面会明确提示，不输入/记录密码。

## 5. 多台小米手机（已实现/协议验证）

小米协议本来就按 peer/会话/设备 DID 区分，不是只能一台；此前仅受硬编码上限约束。
现在 `protocol/concurrency_limits.py` 支持有界环境变量：

- `PENGPAI_MAX_PHONES`：默认 **16**（1–64），同时在线/连接的 peer 上限（含 PC）。
- `PENGPAI_MAX_STREAMS_PER_PEER`：默认 **16**（1–64）。
- `PENGPAI_MAX_DFS_CHANNELS`：默认 **32**（1–128），跨设备全局 DFS 通道表上限。

每台手机独立 `device_id`、`.guicang-devices/<DID>/` 存储根、DFS 通道和 RPC 归属；
`connection_status` 按设备去重（同一手机重连不重复显示）。SMB 助手本身支持多连接。
新测试真实 loopback 同时接收12个UDP peer，并验证两个不同 DID 同型号机型的目录/路径/
数据端点/RPC 隔离以及释放一台不影响另一台。**真机两台同时备份尚未做硬件实测**，
需要部署后两台手机同时进入备份验证；如遇路由器/手机并发/带宽问题先看日志
`peer_started`/`listener_started`/`denied/limit` 与 `PENGPAI_MAX_*`。
