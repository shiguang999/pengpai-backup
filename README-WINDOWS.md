# 澎湃备份 1.1.36 · Windows 原生移植版

这是一个**不依赖 WSL、Docker 或 Linux 兼容层**的 Windows x64 便携包。
**桌面主程序是带原创图标的 `pengpai-desktop.exe`**：双击即可打开原生窗口和
重新设计的管理界面，可关闭窗口隐藏到系统托盘，第二次启动会唤回已有窗口。
后台仍由 `pengpai-win.exe`、适配原生 Windows CPython 3.12 的协议层和纯 Go
私有 SMB 服务 `pengpai-smbd.exe` 组成。运行包不需要预装 Go/Python/pip；
桌面界面使用系统自带或已安装的 Microsoft Edge WebView2 Runtime。

## 先看清边界

原始 FPK 中的管理核心 `guicang-console-amd64` 是**没有符号表、没有源码的闭源
Go ELF**；`app.tgz` 只包含该二进制、Python 协议源码和内嵌前端。因此不存在
“把原 Go 核心源码重新编译成 Windows EXE”这一步。

本包做的是可验证的替代移植：

- **保留并移植**：原 `protocol/` 的 Python 协议（二维码登录/账号授权、mDNS、
  KCP 监听、AccountPair、DFS RPC、存储配置）。
- **重新编译**：一个新的、标准库 only 的 Go 原生后端 `pengpai-win.exe`，
  提供管理页、备份目录/设备/记录扫描、文件浏览/下载、回收站/恢复、CSRF 防护、
  协议子进程与登录状态管理；native.5 增加了自动保留策略、任务历史、云设备管理与
  Windows 跨设备还原暂存服务；native.6 增加 WebView2 桌面窗口、系统托盘、
  防火墙确认、可改名云设备与可迁移备份位置。
- **恢复对照**：从原 ELF 完整恢复了 124 个嵌入前端资产（哈希全部吻合），
  保存在 `work/recon/ui/web` 供后续兼容性开发参考；它们默认不装入运行包。
  默认管理界面是新写的原生 UI。
- **纯 Go 私有 SMB**：`pengpai-smbd.exe` 不注册系统共享、不需要管理员，采用
  NTLMv2 认证为手机提供 `XiaomiStorage` 写入通道；详细兼容性见下文。

这不是原闭源核心的逐功能复刻。native.5 用私有副本目录实现 Windows 还原共享，
不依赖原版 Linux FUSE；分片校验/合并、导出 ZIP/CSV、通知推送等仍未实现。

## native.9 大号设备切换器、动态就绪徽标与会话胶囊

- **小米/Apple 大号设备切换器**：删除小米工作区旧的窄设备条；两个平台都改用大号富卡片
  分段切换（全部设备 + 每台真实手机，≥76px 高），显示图标/名称/备份数/大小/连接状态。
  点选设备筛选备份记录，切到其他工作区 tab 时选择保持；Apple 设备卡片同步高亮所选设备，
  原备份记录内的小号筛选条由这个大切换器取代。
- **侧栏徽标按工具/服务就绪显示**：小米备份徽标动态显示「就绪/未就绪」
  （`/api/v1/platforms` 的 ready/not_ready，依据 Python 协议运行时+SMB 助手；旧后端回退
  `/capabilities`）；Apple 按工具+驱动 ready/未就绪；鸿蒙尚未实现显示未就绪；不再写死
  「已支持」。概览、设备卡等可见状态也改为就绪/未就绪。
- **会话胶囊按上下文显示**：顶栏 `pill-session` 在概览、全部设备、备份位置、设置、日志、
  任务、保留策略等页面隐藏；仅在小米工作区显示「小米会话：…」；Apple 工作区显示
  `Apple 会话：空闲 / 已连接 N 台 / 备份中 / 未就绪`；鸿蒙显示「鸿蒙会话：未接入」。
  点击胶囊跳到对应平台工作区。
- **扫码改为模态弹窗**：小米登录页移除原来常驻空白的右侧「扫码授权」卡片，会话状态占
  主列；点「开始扫码登录」才弹出 `#qr-dialog`，显示真实二维码/有效期/当前步骤。关闭后
  若会话仍在运行，主按钮变为「查看登录二维码」可重新打开；过期/「重新获取二维码」会
  停止旧会话后重新启动。二维码仅内存/页面，不写日志。
- **版本**：`1.1.36-native.9`。Go 顶层测试148项；协议47、还原自测36、E2E36/36、
  功能34/34；真实隔离后端+Edge/CDP 新交互21/21断言。

## native.8 平台工作区、统一根目录与内存优化

- **左侧固定不滚动**：侧栏精简为4组10个入口，固定视口高度，移除侧栏滚动条；多端概览、
  全部设备、小米备份、Apple 备份、鸿蒙接入、保留策略、备份任务、备份位置、设备与 Web
  服务、运行日志。内容再长也只有右侧主区滚动。
- **小米工作区顶部 tabs**：小米备份页统一收纳「备份记录 / 文件浏览 / 回收站 / 跨设备还原 /
  云设备 / 小米登录」，并显示已发现的全部真实小米设备条（多设备筛选/记录）；原侧栏的
  小米登录、云设备入口已移除。旧 `data-tab`/按钮链接仍映射到对应工作区 tab。
- **Apple 工作区顶部 tabs**：设备绑定 / 备份记录 / 工具与驱动。所有在线与离线 iPhone
  均显示真实卡片，在线且工具/驱动就绪的每台设备可独立发起增量/完整备份；离线设备只读
  历史。工具/驱动状态与错误集中在工具 tab，禁用项明确解释。
- **只配一个备份根目录**：侧栏只保留「备份位置」并合并原目录与设备页；只需填基础路径
  （如 `E:\Pengpai\`）。自动生成：
  - 小米：`E:\Pengpai\pengpaiback\`，每台设备别名如 `\Xiaomi 15 Ultra`；
  - Apple：`E:\Pengpai\apple\`，每台设备别名如 `\iPhone 15`。
  设备别名是指向协议规范目录/UDID 目录的 junction（Linux symlink）；页面树显示真实
  别名/目录，首次备份后自动出现。`GET /api/v1/storage/layout` 是只读布局来源。
  native.7 的 `backupRoot=E:\Pengpai\pengpaiback` 自动归一为根 `E:\Pengpai`，小米数据
  原地不动；旧 `<pengpaiback>\apple` 自动迁移；旧默认/自定义根兼容保留，不删除数据。
- **Apple 驱动修复**：本机通过 `winget install --id Apple.AppleMobileDeviceSupport` 安装
  Apple 官方 Mobile Device Support 19.4.0.10，`Apple Mobile Device Service` Running，
  运行中 app 的 Apple 状态从 `driver_missing` 变为 `ready`；仍需实际连接并信任 iPhone
  才能备份（本机无设备，未做真机备份验收）。详见仓库 docs/APPLE-BACKUP-SETUP.md。
- **内存优化**：桌面 WebView2 默认 `--disable-gpu`（`PENGPAI_DESKTOP_KEEP_GPU=1` 可
  恢复硬件 GPU），隔离实测 Task Manager 口径 137–139MB → 90.8–93.7MB，节省约44–48MB
  （32%–34%），进程数约9不变（GPU 换为 WARP 软件进程）。TrySuspend 实验未发布，vendor
  未改。详见 docs/MEMORY-OPTIMIZATION.md。
- **版本**：`1.1.36-native.8`。新增布局测试后 Go 顶层测试147项；E2E 36/36、功能34/34；
  新工作区 UI 109项 Edge/CDP；协议47、还原自测36不变。

## native.7 多端备份与多手机升级

- **多端页面**：真实 UI 按已批准原型改造为多端工作台（多端概览、全部设备、Apple 备份、
  鸿蒙接入评估），保留原 13 个小米/存储/策略/还原/设置页面。小米记录来自真实扫描/
  状态；Apple 页面来自真实 `/api/v1/apple/status`；鸿蒙页只表达分阶段评估，不伪造数据。
- **Apple USB MVP**：Go 后端新增 Apple 适配器，调用上游 `idevicebackup2` 等工具把每台
  iPhone/iPad 备份到 `<备份位置>\apple\<UDID>\`。支持多台在线/离线设备、增量或完整
  备份、任务进度/错误、备份大小/完整性。需要单独安装 Apple 设备服务/驱动和上游
  libimobiledevice 工具；可用 `build\fetch-apple-tools.ps1` 获取固定版本/SHA 的可选
  工具包（不提交 Git），或手工放到 `apple-kit\bin`。详见 `docs\APPLE-BACKUP-SETUP.md`
  或仓库网页版。
  **尚不含**加密备份/密码输入、还原到 iPhone、内容浏览/导出、Wi-Fi/RSD，且真机备份
  仍待验收；状态 `tools_missing`/`driver_missing` 时界面会禁用并正确提示。
- **多台小米手机**：协议并发上限由硬编码8提升为可配置（`PENGPAI_MAX_PHONES` 默认16、
  `PENGPAI_MAX_STREAMS_PER_PEER`16、`PENGPAI_MAX_DFS_CHANNELS`32）；每台手机独立 DID/
  备份根/通道/RPC，状态按设备去重。SMB 助手支持并发连接。没有真机同时两台备份的现场
  验证记录，部署后建议实测。
- **版本**：后端 `1.1.36-native.7`。升级到新包不会迁移/删除已有小米备份；首次使用 Apple
  时备份根下才会创建 `apple\`。历史 native.6 安装可用新 ZIP 覆盖程序目录、保留数据。

## native.6 桌面版

- **直接双击 EXE**：运行 `pengpai-desktop.exe`。窗口标题为「澎湃备份」，1280×840，
  内嵌重新设计的侧栏管理页面（概览、备份记录、文件浏览、回收站、自动保留、任务、
  跨设备还原、云设备、备份位置、设备与 Web 服务、目录与设备、小米登录、运行日志）。
  每个 EXE 都内嵌原创青绿云朵+珊瑚备份箭头图标及版本资源；`pengpai.ico` 放在同目录。
  `start.cmd` 仅为旧快捷方式保留兼容，会转发给桌面 EXE；不再需要从 BAT 启动。
- **隐藏到系统托盘**：关闭主窗口只是隐藏到托盘，应用与后台继续运行。左键/双击托盘
  图标或菜单「显示主界面」恢复；托盘菜单还有 Web 管理入口、复制 Web 地址、
  重启后台服务、允许手机连接（防火墙）与退出。再次双击 EXE 不会启动第二套后台，
  而是直接唤回已隐藏的原窗口。
- **Web 服务保留但桌面默认关闭**：桌面模式的后台只在本机回环的随机端口为内嵌窗口
  提供页面，不开放固定的本机 Web 管理服务。新配置默认 `webEnabled=false`；需要时在
  「设备与 Web 服务」页开启，才会监听 `http://127.0.0.1:8080/app/pengpai-yueqihe/`，
  页面功能与桌面窗口完全相同；可随时关闭，关闭不会影响桌面窗口。8080 只绑定
  127.0.0.1，**不需要**对它放行防火墙或暴露到公网。
- **防火墙只检查一次、缺了才提示**：每次 exe 启动先只读检查 Windows 防火墙中三条
  实际规则是否仍匹配当前安装目录；全部有效则静默继续，不会重复询问。只有规则缺失、
  路径/端口变化或被手动删除时，才弹出中文确认框说明手机备份需要的入站规则；点
  「是」后由 Windows 弹出管理员确认（UAC），批准后由 `New-NetFirewallRule` 创建：
  1. `澎湃备份 - 手机备份 (SMB TCP 1445)` → `pengpai-smbd.exe`，TCP 本机端口 1445；
  2. `澎湃备份 - 手机传输 (KCP UDP 49520)` → `runtime\python.exe`，UDP 本机端口 49520；
  3. `澎湃备份 - 手机发现 (mDNS UDP 5353)` → `runtime\python.exe`，UDP 本机端口 5353。
  三条均为入站允许，计划覆盖域/专用/公用网络配置（只在可信局域网使用）。拒绝 UAC
  或防火墙未放行时本机管理和浏览器 Web 页仍可打开，但手机可能无法发现/连接；下次
  启动或托盘「允许手机连接（防火墙）…」可重试。无需每次启动确认，规则持续有效到
  被移除或程序路径改变。批准记录在 `<dataDir>\firewall-consent.json`，它只是缓存，
  启动时绝不替代对真实规则的检查。WebView2 初始化失败时窗口会显示中文诊断并提供
  用系统浏览器打开同一本机页面的回退，不会崩溃。
- **设备名默认当前电脑名、可修改**：首次创建设置时云端存储/发现设备名默认取
  `COMPUTERNAME`（例如 `MY-WINDOWS-PC`），不再固定为“飞牛NAS”。在
  「设备与 Web 服务」页可改成 1–32 个字符的任意中文/英文名称或一键恢复电脑名；
  修改写入 `ui-settings.json`，运行中的协议会重新发布名称与 mDNS 广播，云设备页
  刷新后可见。NAS DID、账号绑定、签名密钥和证书不变。
- **备份位置可选择、迁移、移除或删除**：默认仍为
  `%LOCALAPPDATA%\Pengpai\share\Backup`，现有真实备份原位保留。在「备份位置」页：
  「选择文件夹…」调用 Windows 原生文件夹选择框（也可手动填绝对路径），可附显示名；
  默认勾选「同时复制当前备份数据到新位置」，逐文件校验大小与 SHA-256，**保留原目录**，
  不覆盖非空目标。确认后若在桌面版运行会自动优雅重启后台（退出码75→壳启动新后台→
  WebView 重载新地址），新位置生效；普通独立后台则提示重新启动应用。备份会话运行中
  或还原共享活跃时拒绝切换，避免中断写入。保存过的位置可「移除记录」（只从列表移除，
  **不删除磁盘文件**）；对非当前、非默认位置还可显式「删除文件夹」（危险确认 +
  `deleteFiles=true&confirm=true`，递归删除该目录并返回文件数/字节数）；当前和默认
  位置始终受保护。旧 SMB 协议路径、DFS 根目录、还原暂存和回收站都会跟随新目录。
  目录选择框后端使用本机 PowerShell WinForms FolderBrowserDialog，仅在点击时运行。

## native.5 新功能

- **自动保留与清理**：「自动保留」页可设置每个设备、每种备份（全部/应用）保留最新
  N 份（0=永久保留，默认7），每日检查时刻默认 `03:30`；自动清理默认**关闭**。
  手动“预览”只读；清理只把超出保留数的**旧完整备份**移入回收站，不永久删除，
  不碰未完成备份。自动清理到点/当天补跑且每天最多一次。
- **任务历史**：「任务」页显示接收中的手机备份（扫描磁盘实时更新）、清理任务和
  还原共享任务；历史持久化在数据目录 `tasks.json`，最多保留500条。完成/失败/
  取消的任务可删除历史（不删备份文件）；失败清理可重试。手机备份的暂停/继续
  因 SMB 传输无安全暂停机制而明确返回“不支持”；“取消”只结束 NAS 的任务记录，
  不删已收到的文件，也不等于中断手机传输。
- **云设备管理**：「云设备」页通过原协议 `cloud_devices.py` 读取当前小米账号的
  云目录设备（需要本机已有授权，最长约60秒）。可移除**非当前**的历史设备记录；
  删除要求后端版本号一致及显式确认，当前设备受保护。删除云端目录记录不可撤销，
  UI 会二次确认；本机不会自动删除任何云设备。
- **跨设备还原（Windows 实现）**：「跨设备还原」页选择一个有完整备份的来源手机，
  开启后把其完整备份**复制**到 `Backup\.guicang-restore\<来源>\<任务>\` 私有视图，
  再发布原协议 `active.json`。手机在“智能存储/备份恢复”的恢复入口应能看到共享的
  来源备份；恢复过程只读写私有副本，源备份不链接、不改动、不暴露给手机写入。
  用完后点「结束共享」移除指针与暂存副本，普通按设备目录立即恢复。代价是需要
  与所选备份等量的暂存空间，不提供增量/续传；还原期间不要同时做普通备份。

## 快速开始

1. 把整个发布目录解压到普通用户可写的位置（不要直接在 zip 里运行），建议固定目录
   （防火墙规则会记录当前安装目录的完整程序路径）。
2. **双击 `pengpai-desktop.exe`**（或带原创图标的开始菜单/桌面快捷方式）。首次启动
   会显示本机窗口并请求是否允许手机连接：确认前可先看本机界面；点「是」后在 UAC
   确认一次，三条规则放行后不再重复提示。当前规则状态可在托盘查看/重新授权。
3. 在桌面窗口「备份位置」查看当前目录；默认
   `%LOCALAPPDATA%\Pengpai\share\Backup`。要更换位置用「选择文件夹…」并按需迁移，
   应用会自动重启后台使新目录生效。不需要改 BAT 或传 `--share-dir`。
4. 在「小米登录」页点「开始扫码登录」，用手机上的小米账号扫描二维码。我们已在
   用户的小米 15 Ultra 上实际扫码、授权并完成登记；首次使用按页面提示操作即可。
5. 让手机与 Windows 电脑在同一局域网。若手机搜不到/连不上，先确认托盘菜单中
   三条防火墙规则是否已放行；批准过一次后网络断开重连无需再次确认。
6. 需要浏览器/旧链接访问 `http://127.0.0.1:8080/app/pengpai-yueqihe/` 时，在
   「设备与 Web 服务」开启 Web 开关即可（默认关闭），不需要单独启动控制台。

SMB helper 默认绑定 `0.0.0.0:1445`，但会把可连接来源限制为回环地址和本机各
IPv4 网卡直接所在子网；账号为 `pengpai`，口令每次启动随机生成，只写入用户数据
目录里的 `storage-runtime.json`，不进入 URL、就绪文件或日志。可用
`PENGPAI_SMB_BIND`、`PENGPAI_SMB_PORT`、`PENGPAI_SMB_ALLOW`（CIDR 列表或
`any`）覆盖；`PENGPAI_SMB=off` 可只启动本地存储管理与登录，不开 SMB。

桌面版请从托盘菜单「退出」优雅关闭：壳写入退出信号，后台停止协议子进程并停 SMB
helper。关闭主窗口按钮不是退出，只是隐藏到托盘。调试时仍可直接运行
`pengpai-win.exe`（旧控制台模式默认监听 127.0.0.1:8080，按 Ctrl+C 优雅停止）；桌面
模式由壳传入 `--desktop --listen 127.0.0.1:0` 自动管理。

### 数据位置

| 内容 | 默认位置 |
|---|---|
| 持久数据（设置、日志、锁文件） | `%LOCALAPPDATA%\Pengpai` |
| 当前小米身份、协议状态、SMB 配置 | `%LOCALAPPDATA%\Pengpai\protocol`、`storage-runtime.json` |
| 备份文件 | `%LOCALAPPDATA%\Pengpai\share\Backup` |
| 后端日志 | `%LOCALAPPDATA%\Pengpai\pengpai-win.log` |

可用 `--data-dir`、`--share-dir`、`--listen`、`--no-browser`、`--access-token`、
`--csrf=false` 等参数覆盖；`pengpai-win.exe --help` 列出全部参数。`--help` 输出
位于 `src` 的源码中，运行包也会带上同一程序。

### 复用旧备份/身份

- 旧备份：把 `--share-dir` 指到包含旧 `.guicang-devices` 的父目录，在管理页选中
  实际备份根（例如旧 Docker 的 `/vol1/miuybackup` 对应目录）。
- 旧身份：旧 `data/protocol` 可复制为新的 `%LOCALAPPDATA%\Pengpai\protocol`。
  协议层用真实证书做过临时副本验证；本机真机联调中也验证了原生后端反复重启后
  复用同一身份并重新发布。升级前仍建议备份原目录。

## 本机已实际验证

验证在本机 Windows（amd64，系统 Python 3.12.10）完成。自动化测试使用临时目录和
合成数据；另有一段用户配合的**真实小米手机联调**，见下文「真机联调实测」。

- Go 原生后端：Windows PE 编译成功；在含中文和空格的临时路径下启动；`/healthz`、
  管理页、capabilities；创建/选择目录；扫描 `.guicang-devices` 下完整与未完成
  备份；逐层浏览；下载字节一致；路径穿越被拒；缺 CSRF 头的写操作 403；
  移入回收站/恢复；停止会话；日志接口。`go vet` 干净，`go test` 26/26 通过。
  对最终打包产物的端到端冒烟（含实时二维码与局域网 SMB 探测）39/39 通过。
- 打包后的嵌入式 Python：由 Go 后端真实拉起 `ui_bridge.py --resume-only`，产生
  `connecting → login_required → closed`；随后真实联网生成小米登录二维码 PNG
  （`account.xiaomi.com`）。实际 Python 子进程与
  自动启动的 SMB helper 一起通过了 helper 的 NTLMv2 真实登录探测。
- Python 协议离线测试：18/18 通过。合成身份下 UDP listener 绑定、收到合法 KCP
  init；Windows mDNS 与系统 DNS Client 等共享 5353 端口时仍能绑定，并实测对
  `_lyra-mdns._udp` 组播查询返回 278 字节应答。
- 真实证书的临时副本：Windows 上 `native_udp_server.py` 验证链、创建
  `runtime-ready.json`、控制 socket 改用回环 TCP、收到合法 KCP 初始化并干净退出。
- SMB helper：纯 Go、无需管理员，最终回归 58/58 通过。独立客户端验证 SMB 2.0.2/
  2.1/3.0（AES-CMAC 签名）、NTLMv2 登录、12 MiB 读写哈希一致、600 文件目录、
  4 并发、中文/空格路径、重命名/截断/追加；错误密码、错误用户、匿名/guest、
  错误共享名、未签名请求均被拒；目录穿越和 junction 逃逸被拒。在本机物理局域网
  地址上做来源白名单后认证读写成功。协议层配合真实 helper 已实测
  `native_udp_server --storage-config` 达到 `dfs_ready:true`、`storage-status`
  返回 ready，并干净退出。
- 手机上已实测初始化备份，数据连续写入 Windows 磁盘。真机暴露出的三个兼容点
  均已修复：Wi‑Fi 晚就绪时 SMB 来源白名单漏子网；小米客户端在 SMB 2.1 下非标准
  使用 AES-128-CMAC（原始 NTLM 会话密钥）签名；SMB 请求带 DFS 的 `Backup\` 前缀。
  默认 helper 现在先验证标准签名，再只对 MAC 确实有效的 AES-CMAC 客户端启用会话级
  兼容签名；服务根为备份目录的父目录，而 DFS/配置逻辑根仍是 `Backup`，全部由
  `os.Root` 限定在共享父目录内。
- 另有 SMB3.1.1/签名/AES-GCM 加密的替代 helper 研究原型，位于
  `smbgo/`，**没有集成进默认运行包**；两次真机尝试均在 TREE_CONNECT
  签名校验失败，仅作为后续研究/其他客户端回退，不作为本版手机可用路径。

### 真机联调实测（小米 15 Ultra）

- 原生 Windows 页面生成的二维码被真机扫描，随后授权、设备登记、云端发布成功。
- 修复后协议日志 `state=connected/authenticated=true, peer_started=1, dfs_ready=true`；
  SMB 日志显示手机会话打开、SMB 原始签名兼容模式 pin 成功、`TREE_CONNECT` 返回 0。
- 真机按 `Backup\.guicang-devices\Xiaomi 15 Ultra--<12位设备ID>\.AllBackup\<时间戳>\`
  写出真实备份并在 `13:18:17` 完成：通话记录 245,330 B、联系人 670,802 B、短信
  6,007,873 B、彩信 215,530,561 B，另有 `descript.xml` 3,063 B 和 `end` 0 B；
  总计 222,457,629 B。原生后端识别为完整记录（6 个文件），文件大小稳定且大文件
  Range 下载成功。

### native.5 扩展功能验证

- Go 全套 `go vet` 干净、`go test ./...` 通过（新增自动保留/任务 14 个顶层测试、
  云设备 17 个、跨设备还原 6 个；现有测试无回归）。
- 打包后的 `native.5` 经 `feature_smoke.py` **34/34** 通过：保留策略预览/清理移到
  回收站（不永久删）、按设备/类型保留最新1份、未完成备份不清理、任务接收/完成/
  取消/删除历史不影响文件、缺 CSRF 拒绝、云删除须确认、无授权时安全返回需要登录、
  跨设备还原暂存为独立副本、源文件哈希不变、active.json 正确发布/清理、第二共享冲突。
- 还原协议自测 `restore_selftest.py` **36项**通过；原 Python 协议 Windows 套件
  **18/18** 仍通过。UI 的 JavaScript 语法检查与 jsdom+模拟后端交互 **233/233** 通过。
- 真实账号上已实际验证：任务历史识别已完成备份 222,457,629 字节；保留预览默认
  7 份时待清理 0（不会误删）；云目录只读查询返回当前设备及3条历史设备记录；
  还原源列表显示该手机的备份。
- **真实跨设备还原已真机验收**：手机恢复页显示13:12原备份与15:14新备份，点开13:12
  后服务端观察到新的手机 SMB 会话及暂存副本中的 `restoring` 标记；用户点击恢复并
  确认手机显示“恢复完成”。因此测试时暂存了两条完整备份共229,374,877字节；结束后
  指针和暂存副本全部删除，任务记为 `completed`。两条原始备份11个文件哈希始终一致。

### native.6 桌面版验证

- Go 后端 `go vet` 干净、**103 个顶层测试**全部通过（63 旧 + 40 新）；桌面壳
  `go vet`/`go test` 通过（运行时、防火墙干跑、单实例逻辑）。
- 第一次完整打包 `native.6` 经原基础 E2E **36/36**、新功能 API **34/34**；桌面壳
  无界面 `--smoke-test`：`ok=true`、后台就绪约 0.3–1 秒、`/healthz` 200、优雅退出码0、
  Web 服务默认 `enabled=false/listening=false`。
- 以完整权限在隔离临时数据目录启动真实桌面 EXE：日志显示 `webview2 runtime
  159.0.4402.78`、`webview2 initialized`、`tray icon added`、主窗口标题「澎湃备份」，
  后台随机回环端口就绪，WebView 实际请求到重设计页面同步调用的 `/preferences`、
  `/backup-locations` 等新 API。1280×840 的 Edge 无头截图确认深青侧栏、暖奶油主区、
  原创图标、13 页导航与概览统计卡均正常渲染；桌面壳真实窗口的只读 PrintWindow 也
  捕获到带新图标的标题栏（WebView2 层不透出 PrintWindow 属预期，已用同源无头截图
  核对内容）。关闭主窗口后进程仍存活且窗口句柄隐藏=成功进托盘。
- **单实例唤回已实测**：关闭隐藏第一个窗口后再次启动同一 EXE，第二个进程立即退出0、
  进程表仍只有1个壳+1个后台、原窗口重新可见且标题恢复「澎湃备份」；旧问题
  （CreateMutex 包装器丢失 ERROR_ALREADY_EXISTS）已通过直接调用 CreateMutexW 修复。
- **防火墙提示按需触发已实测**：无规则的全新环境启动真实壳，日志确认先执行
  “startup read-only check of actual inbound rules (consent cache is not trusted for
  skipping)”，随后因缺失显示中文 Yes/No 提示。**用户随后真实点击「是」并通过 UAC**；
  `17:30:31` 日志记录三条规则 created and verified，管理员权限读取 Windows 防火墙
  确认 `Pengpai-Phone-SMB-TCP-1445`（TCP1445，`pengpai-smbd.exe`）、
  `Pengpai-Phone-Python-UDP-49520` 与 `Pengpai-Phone-Python-UDP-5353`
  （`runtime\python.exe`）均 Enabled/Inbound/Allow，程序与端口匹配；
  `firewall-consent.json` 写入 verifiedAt/exeDir/三条规则。以后启动只读核验实际规则，
  有效时不再确认；规则移除或程序路径变化才会再提示。
- **空白窗口修复（实际用户启动后的热修复）**：首版把主窗口先隐藏、再创建 WebView2，
  Chromium 子窗口因此缺少 `WS_VISIBLE`，出现“标题栏正常、内容全白，但页面资源与
  API 已加载”的现象。已改为先显示父窗口再创建 WebView2，并在导航/托盘恢复/窗口
  显示时显式 `PutIsVisible(true)`、`Resize`、`Focus`，隐藏到托盘时成对 `Hide`。
  修复后实际枚举 `Chrome_WidgetWin_0` 子窗口为 `visible=True` 且带 `WS_VISIBLE`，
  对真实桌面窗口的 `PrintWindow` 捕获到完整重设计界面（非白屏）。
- **去掉左右圆形箭头**：网页本身没有这两个按钮，它们是 WebView2/Chromium 的
  Swipe Navigation 前进/后退叠加层。桌面壳已设置
  `PutIsSwipeNavigationEnabled(false)` 并关闭浏览器快捷键导航，启动日志验证
  `swipeNavigationEnabled=false browserAcceleratorKeysEnabled=false`；网页内导航
  只用左侧栏，不会因触控板横滑显示左右箭头或误退出页面。
- **托盘菜单灰显说明**：托盘前两行（后台状态、防火墙状态）按设计为灰色只读信息；
  `打开 Web 管理/复制 Web 地址` 只在 Web 服务已开启时可用，关闭时显示灰色；其余
  `显示主界面/重启后台服务/允许手机连接/退出` 为黑色可点击。已用隔离实例打开菜单
  并以 `PrintWindow` 核对实际启用状态。
- 默认设备名在隔离后端验证为当前主机名；改名 API、Web 开关、备份位置跨中文
  空格路径的 SHA-256 校验迁移、exit75 自动重启到新目录、当前目录删除保护均通过
  root 的实际进程/HTTP 试验。
- **最终包真实数据部署验证**：在用户的 `%LOCALAPPDATA%\Pengpai` 启动最终桌面 EXE，
  自动生成 `ui-settings.json`，`displayName/defaultDisplayName/computerName` 均为
  `<当前电脑名>`；授权协议以 `published {name:"<当前电脑名>",dfsReady:true}`
  运行，真实只读云目录返回当前设备名 `<当前电脑名>`（另有2条历史记录，未删除）。
  原有两条真实备份仍为 complete=2、11文件、229,374,877字节，逐文件哈希全部一致；
  默认 `webEnabled=false`、8080 无监听。真实启动日志确认因防火墙规则缺失显示中文
  确认框；用户点击「是」并通过 UAC 后，三条真实规则已创建并逐项校验成功，应用窗口、
  托盘图标、WebView2 和授权协议保持运行正常。

## 尚未验证 / 已知限制

- **备份写入和跨设备还原已完成单台真机实测**：尚未做多种手机型号/系统版本兼容
  矩阵，也未逐一核验手机恢复后的联系人/短信内容是否与备份完全逐项一致；本次
  真机结果以用户确认手机显示“恢复完成”为准。
- Windows 防火墙提示、用户同意、UAC 与三条真实规则创建/校验已经真实验收；规则生效后
  的手机 mDNS/KCP/SMB 跨设备连通还可继续按实际网络复测（规则已存在，不需要重复确认）。
  外部 AP 的组播隔离/客户端隔离未测；mDNS 与系统共享 5353 不是独占，其他响应者
  可能影响发现。
- SMB 主 helper 协议能力为 SMB 2.0.2/2.1/3.0（签名必需、无 SMB3 加密）；对上述
  小米客户端的非标准 SMB2.1 CMAC 已做会话级兼容，其他未知客户端/型号不保证。
  原版 Samba 的 `smbclient` 兼容测试不能直接外推到 Windows。Windows
  redirector 的 `net use /tcpport` 在这个非管理员测试环境未测通（连接未到达
  helper）；不把它算作已验证客户端。
- 已实现保留清理、任务历史与单账号云目录查询/移除、跨设备还原的 Windows
  暂存/共享路径；未实现原核心的分片校验/合并、通知推送、多账号切换与账号隔离存储、
  内容级还原、ZIP/CSV 导出和完整云端设备生命周期管理。手机在 Windows 暂存副本
  中把 `restoring` 创建为空目录（原版 FUSE 是零字节标记文件），恢复仍成功；该任务
  在用户点「结束共享」时转为 `completed`，不会自动探测手机结果。
- 原前端已恢复，但它请求的是闭源 Go 核心的 `/api/v1` 形状；默认不启用它。
  `--web-dir` 仅供后续兼容开发，不应把原 UI 能显示静态 HTML 当作 API 兼容。
- 协议源码和原前端/二进制来自用户提供的第三方 FPK，仅在其原有授权范围内使用；
  本项目不是小米/飞牛官方软件。请只在可信内网使用管理页，不要暴露到公网。

## 从源码重编

源码与可复现构建输入在 `src`、`build`、`protocol`、
`smb`。步骤与固定版本/哈希见 `build/README.md`。
`build/e2e_smoke.py` 是对打包产物运行的端到端冒烟脚本（加
`--live-login` 可复测真实二维码阶段；加 `--web-dir` 可试原前端静态文件）。
