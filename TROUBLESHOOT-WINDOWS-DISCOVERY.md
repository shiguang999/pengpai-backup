# Windows Server 2022 有线网卡 / WiFi 手机无法发现：排查指南

适用于把澎湃备份桌面版装在 **Windows Server 2022（网线）**、手机走 **WiFi** 的场景。
“服务器有线 + 手机 WiFi”并不是必然失败：只要两端在同一子网/VLAN，交换机和 AP 允许
二层互通与组播，mDNS 可以发现；后续手机到服务器有线 IP 的 KCP 是 **UDP 49520 单播**，
不依赖组播。若路由器把有线口和 WiFi 划到不同子网/访客网络，或开启 AP/客户端隔离，
则会失败。

## 1. 先收集日志（在出问题的服务器上，不是开发机）

日志位于**启动桌面 EXE 的同一 Windows 用户**的：

```text
%LOCALAPPDATA%\Pengpai\
  pengpai-win.log                 后端、协议启动/退出、SMB 警告、HTTP
  desktop-shell.log               桌面壳、WebView2、后台重启/退出、防火墙检查
  smb.log                         SMB 助手实际监听/会话（若助手能启动）
  ui-settings.json                设备名、备份位置、Web 开关（不含密码）
  protocol\events.jsonl           协议发现/KCP/Peer 等事件（可能较大）
  protocol\connection-status.json 注意：进程异常退出后这里可能保留 waiting 旧快照，
                                   存活状态以 /healthz 或日志里的 process exited 为准
```

如果以管理员或其他账号运行诊断脚本，但应用是普通用户启动的，请显式传入该用户的
`-DataDir C:\Users\<用户>\AppData\Local\Pengpai`。

常用只读检查：

```powershell
Get-Content "$env:LOCALAPPDATA\Pengpai\pengpai-win.log" -Tail 120
Get-Content "$env:LOCALAPPDATA\Pengpai\desktop-shell.log" -Tail 80
Get-Content "$env:LOCALAPPDATA\Pengpai\smb.log" -Tail 80
```

在 `pengpai-win.log` 搜索 `protocol event=`、`network_error`、`process exited`、
`listener_started`、`smb:`、`hosts=`。若看到协议 `state=exited / running=false` 或
`smb: … exit status 2`，手机发现/连接一定失败。

## 2. 一键只读诊断脚本（管理员 PowerShell，建议与应用同账号）

仓库已带脚本 [deploy/windows/Test-PengpaiDiscovery.ps1](deploy/windows/Test-PengpaiDiscovery.ps1)。
它**不会修改防火墙、服务、网卡或应用文件**：

```powershell
powershell.exe -NoProfile -ExecutionPolicy Bypass `
  -File .\deploy\windows\Test-PengpaiDiscovery.ps1 `
  -PhoneIP <手机WiFi详情里的IPv4> `
  -ReportPath C:\Temp\pengpai-discovery.txt
```

可选 `-DataDir`、`-AppDir`（指定实际安装目录）、`-KcpPort`（默认49520）。
脚本会收集系统版本、进程/启动账号、活动网卡和 IP、路由/网关、网络位置、防火墙
三条规则实际程序/端口/Profile、UDP 5353/49520 与 TCP 1445 监听、应用日志摘要，并从
服务器本机对 mDNS 做一次查询。把生成的报告发回即可进一步定位。报告可能包含本机
用户名/IP/安装路径，公开前请自行删减。

## 3. 必查项目（按优先级）

### A. 两端是否真的在同一子网/VLAN

在服务器（管理员 PowerShell）：

```powershell
Get-NetAdapter | Where-Object Status -eq 'Up'
Get-NetIPAddress -AddressFamily IPv4 |
  Where-Object {$_.IPAddress -notlike '127.*' -and $_.IPAddress -notlike '169.254.*'} |
  Select InterfaceAlias,IPAddress,PrefixLength
Get-NetRoute -AddressFamily IPv4 -DestinationPrefix '0.0.0.0/0'
Get-NetConnectionProfile
```

手机：WiFi 详情查看 IPv4 地址、子网掩码、网关。例：服务器有线
`192.168.1.50/24 网关192.168.1.1`，手机 WiFi `192.168.1.88/24 网关192.168.1.1`
→ 同子网。若服务器是 `10.0.0.x`、手机是 `192.168.1.x`，或一边接在光猫、一边接在
另一台路由器的 LAN/WAN 口，则不在同一二层网络；需要把两者接到同一主路由 LAN 或把
二级路由设为 AP/桥接模式，而不是继续调应用。

### B. Windows Server 2022 防火墙实际规则

桌面版首次启动会先检查真实规则，缺失时中文提示；点“是”并通过 UAC 后创建三条：

| 规则名（固定英文 ID） | 程序 | 协议/本机端口 | 方向 |
|---|---|---|---|
| `Pengpai-Phone-SMB-TCP-1445` | `<安装目录>\pengpai-smbd.exe` | TCP 1445 | 入站允许 |
| `Pengpai-Phone-Python-UDP-49520` | `<安装目录>\runtime\python.exe` | UDP 49520 | 入站允许 |
| `Pengpai-Phone-Python-UDP-5353` | `<安装目录>\runtime\python.exe` | UDP 5353 | 入站允许 |

```powershell
$r=Get-NetFirewallRule -Name 'Pengpai-Phone-*' -ErrorAction SilentlyContinue
$r | Select Name,Enabled,Direction,Action,Profile | Format-Table -A
$r | Get-NetFirewallApplicationFilter | Select InstanceID,Program | Format-Table -A
$r | Get-NetFirewallPortFilter | Select InstanceID,Protocol,LocalPort | Format-Table -A
```

常见坑：

- 程序被移动到新目录/复制了另一份安装，但规则仍指向旧路径：打开桌面 EXE，从托盘
  菜单重新点「允许手机连接（防火墙）…」。
- 用计划任务/服务/只跑 `pengpai-win.exe` 启动时不会经过桌面 EXE 的防火墙确认；
  必须预先正确创建上述规则。
- 域组策略可能禁止本机防火墙规则（例如 `AllowLocalFirewallRules=False`）或统一
  下发独立防火墙配置；第三方安全软件/EDR 也可能接管。用 `gpresult /h gpo.html`、
  `Get-NetFirewallProfile`、安全软件控制台检查。`firewall-consent.json` 只是应用
  的缓存，**不能证明 Windows 规则仍然生效**。
- 规则 `Profile` 应为 `Any`（或至少包含服务器有线网卡当前的网络类别）。Server
  默认网络位置可能是 Public；只放行 Private 会失败。
- 8080 Web 页面仅回环，不需要放行；手机备份不靠 8080。

### C. 应用协议/SMB 是否还在运行

桌面版“上次看着正常”不代表现在仍运行。网络切换、休眠唤醒、DHCP 变化后旧版
native.6 的协议进程可能以 `network_error` 退出且不会自动重启；旧版即使 `/healthz`
返回 `status:ok`，`protocol.running` 也可能是 `false`。先看页面状态/`/healthz`，
必要时**从托盘退出整个应用后重新双击**（只重开页面样式/仅重新点击一次会话视版本而定）。
新版 native 会枚举所有活动 LAN IPv4 传给协议，并在非用户主动退出后自动退避恢复；
监测日志中 `hosts=`、`protocol event=error`、`auto-restart`、`recovered`。

端口监听检查（必须协议已启动）：

```powershell
Get-NetUDPEndpoint -LocalPort 5353,49520 | Select LocalAddress,LocalPort,OwningProcess
Get-NetTCPConnection -State Listen -LocalPort 1445 |
  Select LocalAddress,LocalPort,OwningProcess
```

应至少看到 UDP 49520 在服务器有线 IP 上监听（新版可能在多个 LAN IPv4 上监听），
SMB 1445 监听；mDNS 5353 与系统其他服务共享端口是正常设计。

### D. SMB 备份位置不能只放在盘符根目录下一层

本机另发现一个与“发现”独立但会导致备份失败的问题：若把备份位置设为
`E:\pengpaiback`，SMB 助手需要导出其父目录 `E:\`，但拒绝共享盘符根，因而以 exit 2
退出。备份位置至少要用两级目录，例如 `E:\Pengpai\pengpaiback` 或
`D:\Backups\Pengpai\Backup`。新版会在选择位置时直接提示并拒绝这种路径；服务端看到
`SMB helper 已退出：exit status 2` 时先检查 `ui-settings.json` 的 `desktop.backupRoot`。

### E. 路由器/AP 与抓包

1. 手机关闭移动数据或确认走 WiFi；在手机端用网络工具（或另一台同 WiFi 电脑）
   `ping <服务器有线IP>`。能 ping 通说明 IP 层互通，剩下主要是组播/发现；ping 不通
   则查子网/AP隔离/ACL/服务器防火墙 ICMP（注意防火墙未放行 ping 不代表服务不通）。
2. 检查路由器是否开启 **AP 隔离 / 客户端隔离 / 访客网络隔离**、无线→有线隔离。
   即使关闭隔离，部分 AP 的 **IGMP Snooping 无 querier / Multicast to Unicast**
   会丢弃 mDNS 组播；启用 IGMP Proxy/组播增强、关闭隔离，或关闭访客网络/换同 SSID。
   若手机能 ping 通服务器 UDP 单播端口但浏览不到 `_lyra-mdns._udp.local`，更指向
   mDNS 组播过滤。
3. 在服务器用 Wireshark/Npcap 抓有线网卡：过滤器
   `udp.port == 5353 or udp.port == 49520 or tcp.port == 1445`。启动应用/重开会话时
   应看到服务器向外发 mDNS 宣告（组播224.0.0.251、端口5353）；手机进入备份页时
   应看到来自手机 IP 的 mDNS 查询/UDP 49520 包。若服务器发包但收不到手机查询，
   问题在 AP/路由器隔离或手机未发；若手机 SERVER 端口收到 TCP SYN 但 RST/无响应，
   查防火墙与监听 IP。
4. 多网卡/VLAN/Hyper-V/VPN 的服务器：旧版只选择去往 `8.8.8.8` 的路由源地址，
   可能选到错误网卡（例如管理口/VPN/Hyper-V）。临时可停用无关网卡或调整接口跃点，
   让默认路由走与手机互通的有线网卡；新版将枚举所有活动 LAN IPv4 并逐地址起
   mDNS/KCP，日志会打印实际 `hosts`。

## 4. 反馈给开发者时请附

- 上述脚本报告（`pengpai-discovery.txt`）；
- 服务器 `ipconfig /all` 中活动有线网卡段、手机 WiFi 的 IPv4/掩码/网关；
- 安装日期/来源的 EXE 版本（`pengpai-win.exe --version`），是 EXE 桌面启动还是其他方式；
- 路由器/AP 型号与网络拓扑（是否二级路由/访客网络/AP隔离/有线与WiFi是否同网段）；
- `%LOCALAPPDATA%\Pengpai` 下日志尾部（发公开仓库前删除个人信息/令牌）。

**关于 1.1.45 参考包**：详细对比见开发记录，1.1.45 的 mDNS/address/discovery Python
模块与1.1.36字节级相同，未发现现成的有线/WiFi修复；其新增主要是 DFS 重试/MD5/
清理安全和诊断增强。因此上述现场排查仍是第一优先级，不能仅靠升级1.1.45解决。
