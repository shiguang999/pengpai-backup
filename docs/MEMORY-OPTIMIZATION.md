# Windows 桌面版内存优化（native.8）

用户反馈任务管理器将 Pengpai Backup 归组为约 9 个进程、136.9 MB。native.8 对桌面
WebView2 启动参数做了受控优化，**实测任务管理器口径的内存下降约44–48 MB（约32%–34%）**。

## 根因

按父进程关系采样桌面进程树（Task Manager “内存”对应进程私有工作集 WorkingSetPrivate）：

| 子进程 | 基线私有工作集 | 说明 |
|---|---:|---|
| WebView2 browser 主进程 + GPU | 约86 MB | GPU 进程是最大头，约61–62 MB |
| WebView2 renderer | 约25–27 MB | 页面渲染 |
| WebView2 network/storage utilities、crashpad | 约12 MB | WebView2 自带，不能通过常规 flags 消除 |
| pengpai-desktop.exe | 约4 MB | 原生壳 |
| pengpai-win.exe | 约8 MB | Go 后端 |
| pengpai-smbd.exe | 约1.8–2 MB | 纯 Go SMB 助手（常驻） |

整组基线：**约137.7–139.1 MB / 10 个进程（Task Manager 归组约9个，不计 conhost）**。

## 采用方案

在创建 WebView2 环境期间，仅当用户未设置额外参数时向
`WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS` 追加 **`--disable-gpu`**；保留用户已有参数，
重复项去重，环境建立后立即恢复原环境变量，不泄漏给后端子进程。

- 代码：`desktop/webview_args.go`、`desktop/webview.go`（Go 测试见 `webview_args_test.go`）。
- Opt-out：设置环境变量 `PENGPAI_DESKTOP_KEEP_GPU=1|true|yes|on` 可保留硬件 GPU。
- GPU 进程不会消失，而是转为 ANGLE/WARP 软件渲染（约10.5 MB）；renderer 因软件合成
  略增约5 MB，净节省仍约44–48 MB。
- 启动日志会记录 `webview2 additional browser arguments: "--disable-gpu"`，可用任务
  管理器确认 WebView2 子进程命令行带该参数。

## 实测结果（隔离副本，新 profile）

| 构建 | 进程数 | Task Manager口径合计 |
|---|---:|---:|
| 基线第一次 / 第二次 | 10 / 10 | **139.11 / 137.67 MB** |
| `--disable-gpu` 第一次 / 第二次 | 10 / 10 | **90.81 / 90.76 MB** |
| 最终出厂代码隔离启动 | 10 | **93.70 MB** |

GPU 进程私有工作集约61.4–62.4 MB → 10.4–10.7 MB；renderer 24.6–27.3 → 29.8–32.5。
测试在隔离的包副本和临时 `LOCALAPPDATA` 中进行，没有操作已安装实例/真实数据。

### 部署到本机真实安装后的复核

native.8 最终代码部署到 `D:\Software\Pengpai-Windows-x64` 并启动后，用
`Win32_PerfFormattedData_PerfProc_Process.WorkingSetPrivate` 按实际进程树逐项测量：

- 用户升级前任务管理器截图：**136.9 MB / Pengpai Backup (9)**。
- native.8 启动后：**111.3 MB / 9 个进程（任务管理器分组口径）**，节省约 **25.6 MB
  （约19%）**。其中 browser 主进程26.6MB、WARP GPU进程14.5MB、renderer44.3MB、
  network/storage utilities 6.9/2.6MB、crashpad1.8MB、桌面壳4.8MB、Go后端8.1MB、
  SMB助手1.7MB；conhost 0.8MB通常不计入任务管理器分组。
- 真实 profile 的 renderer 比全新测试 profile 更大（44.3MB vs约30–32MB），所以实机
  节省比例低于隔离新 profile 的32%–34%，但仍从136.9MB降到111.3MB。实际值会随打开
  页面/缓存/运行时间浮动。WebView2 主进程命令行确认带 `--disable-gpu`。

## 尝试但不采用

- 一整套后台网络/同步/扩展禁用 flags：约141 MB，无收益，未采用。
- `--disable-breakpad`/`--disable-crash-reporter`：crashpad 仍在，未采用。
- `--enable-features=NetworkServiceInProcess`：network utility 未消失且变差，未采用。
- WebView2 `TrySuspend` 在隐藏托盘后实测只省约3.4 MB，恢复大页面未做视觉回归，且核心
  备份应用曾修复过白屏问题，因此**没有发布该改动**；vendor 也保持未修改。

## 已知边界

- 进程数仍为10（任务管理器分组约9）：`--disable-gpu` 只是把 GPU 换成 WARP，不会消除
  WebView2 子进程；要显著减少进程数需要放弃 WebView2 或深度定制其运行时，风险/收益不划算。
- 软件合成可能略增 CPU/滚动性能成本，未做帧率基准；如用户更重 GPU 性能可用 opt-out。
- 软件 JSON 格式/导出质量、窗口隐藏到托盘的 WebView2 自减内存由运行时管理，未改动。
- `pengpai-smbd.exe` 空闲时占约1.8–2 MB（1 进程）；懒启动收益太小，本次未改后端生命周期。
- 数字为 Windows WebView2 Runtime 159 环境、新 profile 测量。实际安装后的内存随页面
  历史/缓存/运行时间浮动，请以本机任务管理器实测为准。
