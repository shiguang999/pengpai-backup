# 澎湃备份 Windows 桌面壳（native-win/desktop）

`pengpai-desktop.exe` 是一个独立的 Windows GUI 程序（`-H=windowsgui`，CGO-free），把
`pengpai-win.exe` 提供的本机管理界面嵌进 Microsoft Edge WebView2，并提供系统托盘、
后台进程守护/重启、可选 Web 管理入口和手机连接防火墙授权。

双击 EXE 即可启动，不需要 `.bat`。真正的管理界面仍由 `pengpai-win.exe` 提供，桌面壳只
负责窗口、WebView2、托盘和进程生命周期，不包含任何业务逻辑。

## 1. 构建

要求：Go（本机验证版本 go1.27.4，模块声明 go 1.24）、Windows 10/11 x64；不需要 CGO、
MinGW、windres。WebView2 依赖已经 vendor 在 `vendor/`，构建不需要网络。

```powershell
$go = 'C:\Tools\go\bin\go.exe'  # 任意 Go 1.24+
$env:CGO_ENABLED = '0'
$env:GOOS = 'windows'; $env:GOARCH = 'amd64'
$env:GOPATH = "$env:TEMP\ppdesk-go\gopath"; $env:GOCACHE = "$env:TEMP\ppdesk-go\gocache"
$env:GOSUMDB = 'off'
Push-Location native-win\desktop
& $go build -mod=vendor -trimpath -buildvcs=false `
    -ldflags '-H=windowsgui -s -w' -o ..\..\stage\pengpai-desktop.exe .
Pop-Location
```

- `pengpai-desktop.syso` 必须和 `main.go` 同目录（Go 会自动把 `*.syso` 链接进 EXE）。
  当前由图标 agent 提供（145,594 字节）；已验证生成的 EXE 带自定义图标（从 EXE 提取的
  32x32 图标为云朵向上箭头）。
- 不要把 `pengpai-desktop.exe` 编译进 `native-win/src` 的包目录；它是独立模块。
- **不要重新运行 `go mod vendor`**：`vendor/github.com/jchv/go-webview2/pkg/edge/chromium.go`
  带有本地补丁（见 `vendor/PATCHES.md`），重新 vendor 会覆盖它。

### 发布目录（EXE 同级）

```
pengpai-desktop.exe      ← 本程序（GUI 子系统，带图标）
pengpai.ico              ← 运行时窗口/托盘图标（缺失时退回系统默认图标，不崩溃）
pengpai-win.exe          ← 后台服务，桌面壳自动启动它
pengpai-smbd.exe         ← 手机 SMB 写入 helper（防火墙规则 1 的程序）
runtime\python.exe       ← 协议运行时（防火墙规则 2/3 的程序）
protocol\ , runtime\ , public-root.json , licenses\ ...   ← 后台原有文件，保持原样
```

`pengpai-win.exe` 默认从桌面壳 EXE 所在目录查找，也可用 `--backend <path>` 覆盖（开发/测试）。

## 2. 命令行参数

| 参数 | 说明 |
| --- | --- |
| `--data-dir <dir>` | 数据目录；默认 `%LOCALAPPDATA%\Pengpai`。相对路径会转成绝对路径。 |
| `--smoke-test` | 无界面生命周期自检（见第 6 节），不创建窗口/托盘/WebView2，不修改防火墙。 |
| `--no-tray` | 不创建托盘图标（调试用）。此时关闭主窗口 = 退出；最小化按系统默认行为。 |
| `--debug` | 打开 WebView2 DevTools 与默认右键菜单。 |
| `--backend <exe>` | 覆盖后台程序路径（默认同目录 `pengpai-win.exe`）。 |
| `--no-firewall` | 调试/自动化：跳过启动时的防火墙提示，托盘菜单仍可手动触发。 |
| `--version` | 打印版本。 |

桌面壳始终把解析后的绝对 `--data-dir` 传给后台，命令行固定为：

```
pengpai-win.exe --desktop --listen 127.0.0.1:0 --no-browser --data-dir <abs dataDir>
```

## 3. 窗口、WebView2 与托盘

- 主窗口：标题「澎湃备份」，默认 1280x840（外框），最小 980x680，在主显示器工作区居中；
  工作区较小时自动缩小并保留最小尺寸。Per-monitor-V2 DPI 感知。
- WebView2：vendored `github.com/jchv/go-webview2`（纯 Go COM 绑定），
  `WebView2Loader.dll` 由 `webviewloader` 内嵌在 EXE 里并从内存加载（本机实测报告
  Runtime 版本 `159.0.4402.78`，与已安装版本一致），不需要在发布目录放 DLL。
- 用户数据目录：默认 `%LOCALAPPDATA%\Pengpai\desktop-webview`（不写安装目录）。若该目录
  因权限/沙箱无法创建，会退回 `%TEMP%\Pengpai\desktop-webview` 并写日志；正常桌面环境
  始终使用前者。
- 关闭主窗口（WM_CLOSE）→ 隐藏到托盘，不退出；最小化（SC_MINIMIZE）在启用托盘时也隐藏
  到托盘。第一次隐藏会弹一次托盘气泡提示。`--no-tray` 时关闭即退出。
- 托盘图标：`Shell_NotifyIconW`，tooltip 固定「澎湃备份」，图标来自 EXE 同目录
  `pengpai.ico`（`LoadImageW(LR_LOADFROMFILE)`），缺失时退回 `LoadIcon(IDI_APPLICATION)`。
  双击托盘 = 显示主界面；右键菜单（中文）：

  ```
  后台服务：运行中 · 端口 56780      （禁用状态行）
  手机连接（防火墙）：已允许/未配置/正在配置…   （禁用状态行）
  ──────────
  显示主界面
  打开 Web 管理          （仅 runtime.webEnabled && 回环 webUrl 时可用；可用时为粗体默认项）
  复制 Web 管理地址      （同上；复制 webUrl 到剪贴板）
  ──────────
  重启后台服务
  允许手机连接（防火墙）…
  ──────────
  退出
  ```

  托盘图标被 Explorer 重建时监听 `TaskbarCreated` 自动重新添加。
- 单实例：固定名称的会话级互斥量 `Local\PengpaiDesktopSingleton`，在任何窗口创建、日志打开、
  后台启动之前获取。`CreateMutexW` 直接调用并读取 `GetLastError` 判断 `ERROR_ALREADY_EXISTS`
  （`x/sys/windows.CreateMutex` 的包装在句柄非 0 时会丢掉该错误，不能使用）。第二次启动用
  `FindWindowW("PengpaiDesktopMainWindow", "澎湃备份")` 找到已运行实例的主窗口（托盘隐藏/最小化
  也能找到；隐藏托盘消息窗口使用独立类名/标题 `PengpaiDesktopTrayHost`，不会被误显示），
  `PostMessage` 注册的 `PengpaiDesktopShowWindow` 消息并直接 `ShowWindow(SW_SHOW/SW_RESTORE)` +
  `SetForegroundWindow`，然后立即退出 0。不创建窗口、不写日志、不启动后台。已运行实例的 WndProc
  收到注册消息后调用 `showMain()`（恢复、前置并聚焦 WebView2）。若刚启动暂时找不到窗口会重试约 1s，
  最后再向所有顶层窗口广播注册消息。
- WebView2 初始化失败：不崩溃。后台就绪后弹原生 MessageBox（含失败诊断与后台地址），
  询问是否用默认浏览器打开；托盘「显示主界面」会显示一个原生绘制诊断文字的窗口，
  「打开 Web 管理」/「复制 Web 管理地址」仍可用。`--no-tray` 且 WebView2 失败时直接显示
  原生诊断窗口（可关闭退出）。
- 页面加载策略：后台未就绪/重启中显示内置「正在启动/重启后台服务…」页；后台就绪后
  `Navigate(runtime.url)`；后台最终停止显示内置错误页（含诊断与托盘提示）。只允许加载
  `http(s)` 且 host 为回环地址（127.0.0.0/8、::1、localhost）的 URL；非回环 URL 会被拒绝
  并写日志。启动/重启时 `runtime.url` 变化（端口变化）会自动重新导航。

## 4. 后台生命周期契约

所有文件都在 `<dataDir>` 下：

| 文件 | 方向 | 说明 |
| --- | --- | --- |
| `desktop-runtime.json` | 后台写、壳读 | `{pid,port,url,webEnabled,webListening,webUrl}`，原子写入；壳要求 `pid == 子进程 pid` 且 `url` 非空、回环。 |
| `desktop-quit.signal` | 壳写、后台读 | 纯文本；后台退出码 0。壳在子进程退出后删除。 |
| `desktop-restart.signal` | 后台或壳写 | 后台退出码 75 并保留信号；壳等子进程退出（最多 10s，超时 `taskkill /PID /T /F`），删除信号，启动新子进程。 |
| `firewall-consent.json` | 壳写 | 仅在提权脚本验证 3 条防火墙规则后写入；按 exe 路径/协议/端口校验。 |
| `desktop-shell.log`、`desktop-backend.out.log` | 壳写 | 诊断日志（后台 stdout/stderr 重定向到后者，每次启动截断）。 |

状态机（`supervisor.go`，单 goroutine 事件循环 + 300ms tick）：

1. 启动前删除残留的 quit/restart 信号与 runtime 文件；隐藏子进程（`CREATE_NO_WINDOW` +
   `HideWindow`），`stdout/stderr` 写入 `desktop-backend.out.log`。
2. 子进程通过 `CreateJobObject` + `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE` 绑定到作业对象：
   壳被强杀时内核自动终止后台及其子进程（已验证）。
3. 15s 内等待匹配 pid 的 runtime 文件；成功→ `running`；超时→ `taskkill /T /F` 后按意外退出处理。
4. `running` 时每 1s 重新读取 runtime 文件（Web 管理开关切换后 1s 内刷新托盘可用状态），
   每 300ms 检查 `desktop-restart.signal`。
5. 重启请求（托盘「重启后台服务」= 壳写 restart 信号；或后台自己写）：等待退出最多 10s，
   超时 taskkill，删除信号，启动新子进程并加载新的 runtime URL。连续重启保护：连续 5 次
   未就绪的重启后停止自动重启并报错；就绪后计数清零。
6. 意外退出：自动重试一次；若再次退出或启动超时/返回非回环 URL → `crashed`，托盘气泡 +
   内置错误页提示，菜单「重启后台服务」可手动恢复。后台稳定运行 60s 后自动重试额度复位。
7. 退出（托盘「退出」/ `--no-tray` 关闭窗口 / WM_ENDSESSION）：置 quitting、隐藏窗口、
   写 `desktop-quit.signal`、最多等 10s，超时 `taskkill /PID /T /F`；删除信号、移除托盘图标、
   销毁窗口、退出。后台先退出时壳等待其退出事件再清理，不会留下孤儿。
8. 任何时刻只存在一个后台子进程：新子进程只在旧子进程 wait 返回（或 taskkill 后确认超时）
   之后启动；重启信号在启动新子进程前删除。

`--data-dir` 与 `--backend` 会原样参与单实例互斥量、日志、信号和 runtime 路径。

## 5. 手机连接防火墙授权（新需求）

手机在同一局域网备份需要 3 条 **入站允许** 规则（`firewall.go`）：

| 程序（绝对路径，基于 EXE 所在目录） | 协议 | 本地端口 | 用途 |
| --- | --- | --- | --- |
| `<exeDir>\pengpai-smbd.exe` | TCP | 1445 | SMB 备份写入 |
| `<exeDir>\runtime\python.exe` | UDP | 49520 | KCP 数据传输 |
| `<exeDir>\runtime\python.exe` | UDP | 5353 | mDNS 设备发现 |

8080 上的可选 Web 管理只监听回环地址，**不需要**也不添加防火墙规则。

流程：

- **每次启动**后台首次就绪后（窗口已显示）都先用**非提权**只读 PowerShell 查询真实防火墙
  状态（`Get-NetFirewallRule` + ApplicationFilter + PortFilter，校验方向/动作/配置文件/
  启用/程序/协议/端口是否与当前安装的 exe 路径、端口完全匹配）。**不信任 consent 缓存来
  跳过检查**：即使 `firewall-consent.json` 存在且有效，只要真实规则缺失、被修改/删除或
  无法验证，就重新弹出中文 Yes/No MessageBox（逐条说明将添加的程序、协议、端口和用途，
  并说明选择「否」本机仍可用但手机可能连不上、下次启动会再问）。只有实时检测到 3 条规则
  全部匹配时才静默继续，并刷新 consent 缓存。用户已批准的规则在断网重连/重启应用后仍然
  有效，只要真实规则匹配就不会重复询问。
- 选择「是」→ 后台 goroutine 中 `ShellExecuteExW(verb="runas", file=system32\WindowsPowerShell\v1.0\powershell.exe, params="-NoProfile -NonInteractive -ExecutionPolicy Bypass -WindowStyle Hidden -EncodedCommand <base64 UTF-16LE>")`，
  由用户完成 UAC。脚本对每条规则先 `Remove-NetFirewallRule -Name`（存在则替换）再
  `New-NetFirewallRule -Direction Inbound -Action Allow -Profile Any -Program <explicit> -Protocol <TCP|UDP> -LocalPort <exact> -Enabled True -Description <中文>`，
  随后重新读取 3 条规则逐项校验并写 `firewall-apply-result.json`（UTF-8 无 BOM）；全部通过且
  退出码 0 才由壳写入 `firewall-consent.json`（记录 exe 目录、规则、验证时间）。
- UAC 取消（ShellExecuteEx 返回 `ERROR_CANCELLED`/1223）、PowerShell 失败、校验不通过、
  超时（5 分钟）：弹中文说明对话框，**程序继续运行**，不写 consent，下次启动再问。
- 选择「否」：不写 consent，托盘气泡提醒手机可能连不上，下次启动再问。
- 托盘菜单「允许手机连接（防火墙）…」始终可用，手动重跑提示（已验证时文案变为“重新创建/修复”）。
- 找不到 `pengpai-smbd.exe` 或 `runtime\python.exe` 时不会提权，只弹警告并记录日志。
- 测试/自动化：`--smoke-test` 完全不进入防火墙代码；`--no-firewall` 跳过启动提示。
  脚本/编码/consent/结果解析都是纯函数，由 `firewall_test.go` 做 dry-run 断言，从不执行
  PowerShell 或修改防火墙。

## 6. 测试与自检

```powershell
# 纯 Go 测试（runtime URL/路径/权限判断 + 防火墙命令构造/consent 纯逻辑）
Push-Location native-win\desktop
go test -mod=vendor -count=1 ./...
go vet ./...        # 通过（Win32 指针转换已用 ptrFromUintptr 规避 unsafeptr 误报）
Pop-Location

# 无界面生命周期自检：启动后台 → 等 runtime（匹配 pid）→ GET /healthz → 写 quit 信号 → 等退出
pengpai-desktop.exe --smoke-test --backend <path-to-pengpai-win.exe> --data-dir <空临时目录>
```

`--smoke-test` 输出 JSON（stdout，可能因 GUI 子系统无控制台而不可见），同时写入
`<dataDir>\desktop-smoke.json`；退出码 0/1 为准。字段：`ok, readyMs, pid, port, url,
webEnabled, webListening, webUrl, healthUrl, healthStatus, quitGraceful, quitExitCode, quitMs, error`。
未指定 `--data-dir` 时使用 `%TEMP%` 下自动临时目录并在成功后删除；失败时保留目录便于排查。
若指定了正在被存活后台使用的数据目录，会拒绝运行（避免误删 runtime/信号）。
自检不会修改防火墙。

`testdata/fakebackend` 是一个仅用于联调的假后台（`go build -o fakebackend.exe ./testdata/fakebackend`），
实现同一 runtime/信号/healthz 契约，还支持 `PENGPAI_FAKE_WEB=1`、`PENGPAI_FAKE_EXIT_AFTER_MS`、
`PENGPAI_FAKE_NO_RUNTIME=1` 等测试开关。

### 已在本机验证（2026-12-24，DSH 沙箱内）

- `go vet ./...` 通过；`go test ./...` 通过（runtime + firewall dry-run）。
- 假后台 smoke：`ok=true, readyMs=123, healthStatus=200, quitGraceful=true, quitExitCode=0, quitMs=17`。
- 真实后台（16:05 由当前 `native-win/src` 新构建）：`ok=true, readyMs=213,
  healthStatus=200, quitGraceful=true, quitExitCode=0, quitMs=194`，runtime URL 为
  `http://127.0.0.1:62404/app/pengpai-yueqihe/`；更早一次为 1556ms/196ms。
- 重启链路（GUI 进程 + 假后台，外部写 `desktop-restart.signal`）：旧 pid 22996 退出码 75 →
  日志出现 `restarting backend after exit code 75` → 删除信号 → 新 pid 21700/端口 65230 就绪，
  期间只有一个 fakebackend 进程。
- 意外退出自动重试：假后台 1.2s 后退出码 3 → 自动重启一次 → 再次退出码 3 → 进入 crashed
  并记录「后台服务意外退出（退出码 3）」，不再重启。
- 强杀壳（`Stop-Process -Force`）后 fakebackend 同时消失 → Job Object kill-on-close 生效。
- EXE 内嵌图标：`ExtractAssociatedIcon` 提取到自定义云朵向上箭头图标（32x32）。
- 单实例（17:20 构建，隐藏窗口场景）：第一实例启动后主窗口隐藏（`MainWindowTitle=''`、
  handle=0），fakebackend pid 19532。第二实例（同一数据目录）46ms 内退出码 0；第一实例仍存活，
  主窗口变为可见（标题「澎湃备份」，handle 1903626），fakebackend 仍只有 pid 19532；日志仅一条
  启动记录。再用**不同** `--data-dir` 启动第三实例：22ms 退出码 0，第一实例保持存活，第二数据
  目录保持为空（没有日志/后台/窗口）→ 全局单实例互斥量有效。

### 未能在本沙箱验证 / 已知限制

- **WebView2 嵌入未能在本会话完成可视验证**：从 DSH 沙箱内启动时，WebView2 环境创建成功
  但 `CreateCoreWebView2Controller` 返回 `0x8000FFFF (E_UNEXPECTED)`；用未修改的
  `github.com/jchv/go-webview2` 官方 demo 做同样测试也以完全相同的 nil controller 崩溃，
  且 `%LOCALAPPDATA%` 写入、`Shell_NotifyIconW(NIM_ADD)` 在本沙箱都被拒绝（Access denied）。
  这属于沙箱限制（受限运行环境 WebView2 Mojo 通道 Access denied），不是壳代码特有；需在
  普通桌面权限下由 root 用 CUA 启动最终 EXE 复核 WebView2、托盘图标/菜单、UAC 提示。
  壳对失败已做原生 MessageBox + 浏览器回退 + 原生诊断窗口。
- UAC 提权创建防火墙规则未在本会话实际授权执行（测试只做 dry-run）；脚本与结果校验逻辑
  已审阅/单测，真实 `New-NetFirewallRule` 行为待 root 在普通桌面环境确认。
- 托盘菜单/双击/关闭隐藏/最小化到托盘依赖交互桌面与 Explorer；沙箱内无法验证。
- 仅 Windows 10/11 x64；WebView2 Runtime 必须已安装（本机 159.0.4402.78）。未安装时走
  原生回退提示。
- `--smoke-test` 不测试 WebView2、托盘、单实例弹窗、防火墙提权。
- 未做代码签名/安装器（由发布/构建侧负责）。

## 7. 源码地图

| 文件 | 职责 |
| --- | --- |
| `main.go` | 参数、路径解析、单实例、入口；`--version`。 |
| `app.go` | 窗口类/主窗口/隐藏托盘窗口、WndProc、消息循环、托盘图标/菜单、剪贴板、退出。 |
| `win32.go` | user32/shell32/kernel32 原始绑定、结构体、图标、DPI、剪贴板。 |
| `webview.go` | WebView2 封装（`edge.Chromium.EmbedErr`、设置、导航、尺寸）。 |
| `supervisor.go` | 后台进程状态机、job object、信号、taskkill、自动重试、重启。 |
| `runtime.go` | runtime JSON、回环 URL 校验、health URL、状态类型、文件名常量。 |
| `pages.go` | 启动/错误内置 HTML 页与原生回退文字。 |
| `firewall.go` | 防火墙规则计划、脚本构造、编码、结果/consent 解析校验、提权执行。 |
| `firewall_ui.go` | 启动提示、托盘动作、只读检测脚本、结果对话框。 |
| `smoke.go` | `--smoke-test` 实现。 |
| `*_test.go` | 纯逻辑测试（不访问防火墙/网络/真实数据）。 |
| `testdata/fakebackend/` | 仅测试用假后台。 |
| `vendor/` | 纯 Go 依赖 + 许可证 + 本地补丁（见 `vendor/PATCHES.md`）。 |

第三方组件与许可证见 `THIRD-PARTY-NOTICES.md`。
