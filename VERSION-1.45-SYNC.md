# 1.1.45 参考包差异与同步说明

仓库 `references/` 归档了用户提供的 1.1.36 与 1.1.45 两个原始 FPK ZIP，仅用于兼容
对照，不参与构建。本仓库代码是洁净室跨平台原生实现，不直接运行这两个包里的
闭源 Linux ELF。以下为 1.1.36 → 1.1.45 的差异结论和本次同步范围。

## 结论摘要

- **1.1.45 没有直接修复有线/WiFi 手机发现**：`mdns_advertiser.py`、`mdns_wire.py`、
  `discovery_targets.py`、`discovery_version.py`、`lyra_advertising.py`、
  `network_addresses.py`、`cloud_devices.py`、`quick_connect.py` 与1.1.36字节级相同；
  前端 `discovery-settings.js` 相同；Go ELF 未新增 mDNS/接口选择符号。新增的是诊断
  事件（`discovery_exit`/`discovery_start` 等）与存储就绪变化时重新探测/发布。
  有线→WiFi 发现必须按 [TROUBLESHOOT-WINDOWS-DISCOVERY.md](TROUBLESHOOT-WINDOWS-DISCOVERY.md)
  排查服务器防火墙、IP/子网、AP隔离/组播、应用是否仍在运行。
- **1.1.45 有实际价值、现已同步到本仓库的部分**：
  - DFS 通道/重试逻辑修复（零 ID/错误 peer 不再杀已有连接、`pending_quick_port`、
    `InvalidPeerChannel`、`REJECT_SERVICE` 等）；
  - 异步 MD5 RPC、图库分片验证所需的协议基础（Go 侧尚未实现 1.1.45 新的完整
    备份后逐片校验/Gallery UI，见“未同步”）；
  - 备份元数据清理安全限制（不误删非空 `.bak/.zip/.baksd_pak`、`end` 或整目录）；
  - 存储探针移到工作线程、MD5 并发/取消处理；
  - 诊断故障字段/消息白名单/存储跟踪，以及 `computerIds` 等事件转发基础。
- **1.1.45 UI/Go 新功能中不适用于或本次未同步的部分**：
  - fnOS 远程挂载/共享文件夹 SDK、安装器/wizard、`remoteMounts`：仅飞牛 fnOS，
    Windows 无对应挂载语义，不移植；
  - 1.1.45 的诊断日志/反馈上传页面与 `GET/POST /api/v1/diagnostics*`：涉及反馈
    上传服务且依赖其云端协议，本次只保留 Go 协议错误详情与本地只读
    `GET /api/v1/network/diagnostics`；不做上传；
  - 新增的“备份后自动完整校验/完整性 passed-basic”及 Gallery MD5 校验 UI：协议
    基础已同步，但完整业务/界面/自动校验设置尚未移植，后续可单独实现；
  - 1.1.45 的 Go 闭源 ELF 内部实现无法直接取源码；没有从 ELF 复制代码。

## 协议改动文件（已同步）

直接采用 1.1.45 上游（与 Windows 原生适配无冲突）：

- `connection_status.py`
- `dfs_channel.py`
- `dfs_data_endpoint.py`
- `dfs_rpc_service.py`
- `logical_control.py`
- `networking_sync.py`

三路合并（保留 Windows 适配和 native 还原实现）：

- `dfs_runtime.py`
- `managed_storage.py`
- `native_udp_server.py`
- `ui_bridge.py`

新增：

- `diagnostic_fault.py`
- `diagnostic_fields.json`
- `storage_trace.py`
- `tests/test_protocol_145_sync.py`（17项）

合并中保留的 Windows/native 特性包括：Python 协议控制 socket 的 loopback TCP
适配、`portable_tempdir`、`disk_usage`、msvcrt 锁、无 POSIX 权限位检查、Go helper
探针/`PENGPAI_SMB_PROBE=off`、还原共享 Windows 目录映射、`--settings-file` 设备名、
hostname 默认值、Windows `_config_stamp` 无 `st_ino` 回退、Windows 重试退避上限5秒等。
`build.ps1` 已把协议目录的 `*.json`/`*.pem` 一起打进便携包（1.1.45 的
`diagnostic_fields.json` 是运行时必需文件）。

验证：协议测试 35 项通过（其中真实 SMB helper 条件性跳过1项）、还原自测36项通过、
`py_compile` 全通过；Go 全套测试与 Linux 交叉编译通过。

## Windows 发现/恢复改动（native 自有，不是 1.1.45 上游）

实现与单元测试位于 `src/network.go`、`diagnostics.go`、`protocol.go`、
`session.go`、`preferences.go`、`smbruntime.go` 及对应 `*_test.go`。关键：

- Go 自动枚举所有活动非回环 LAN IPv4（排除 APIPA 等），首选私有地址/物理网卡并
  按确定性顺序去重，把逗号列表作为单个 `--hosts` 参数传给 ui_bridge；每个地址起
  mDNS/KCP。显式 `--hosts/--network-file` 不覆盖；`PENGPAI_PROTOCOL_HOSTS=auto|off|列表`
  可控制；每次启动/恢复重新枚举。
- 协议已授权且非用户主动退出时，`network_error`/意外退出自动以 `--resume-only`
  退避重试最多5次（2/5/10/30/60秒），发布稳定60秒后重置计数；显式停止/退出登录/
  `login_required`/`expired`/`unbound` 不自动重启；5次失败记录明确 ERROR 并停止。
  `/api/v1/session` 与 SSE 新增 `recovery` 状态，`/healthz` 增加协议错误/重试信息。
- 错误事件记录 `code/message/detail/errno/status`（脱敏/限长）；1.1.45
  `diagnostic_error`/`storage_trace` 进入会话 `faults/storageTraces` 与后端日志。
- `GET /api/v1/network/diagnostics` 返回接口/候选主机/上次主机计划/协议状态/恢复
  计数/SMB 根与警告/错误摘要，便于远程排查（不含凭据）。
- SMB 根目录至少两级（父目录不能是盘符/共享/文件系统根）；`E:\pengpaiback` 这类
  位置会在选择时被拒绝并提示例如 `E:\Pengpai\pengpaiback`；已有无效保存位置启动时
  明确警告并回退，不移动/删除原数据。SMB helper stderr 限量保存到警告/日志。

完整逐文件证据与1.1.45新增 Go 字符串/UI 资产列表可在开发会话的 `work/` 分析记录
中查看；该目录为本地开发缓存，不提交到公开仓库。
