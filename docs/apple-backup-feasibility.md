# Apple iPhone/iPad 备份参考包静态分析（te-xiaoniu-iphone-backup 1.0.33）

> 分析范围：仅静态检查。**没有执行包内任何二进制、脚本、安装流程或 Python 代码**，没有接触真实手机/备份数据，没有修改 `references/`、`work/apple-ref*` 或受版本控制的仓库文件。所有写入仅限 `work/apple-analysis.md` 与 `work/apple-analysis-tools/`。
>
> 证据根目录（下文的相对路径均相对于 `work/`）：
> - `APP = apple-ref-app/`（从 `app.tgz` 解出的 11,437 个文件）
> - `FPK = apple-ref/te-xiaoniu-iphone-backup-1.0.33-tpk/`（fnOS FPK 外层）
> - 原始 ZIP：`references/te-xiaoniu-iphone-backup-1.0.zip`
>
> 标记约定：**[实测静态]** = 直接读取文件/解析得到；**[推断]** = 由文件名、字符串、发布元数据推断，未经运行验证；**[未验证]** = 本任务不能证明。

## 0. 结论（先看这里）

1. **不能“拿来即用”于我们的 Windows 原生应用，也不能直接嵌入我们的 Linux Web 产品。** 这是给 **fnOS（飞牛 NAS）x86_64** 用的第三方 FPK 微应用：服务端是 **Linux x86-64 ELF**（`xiaoniu-server` 为 Go `GOOS=linux/amd64` 静态二进制，运行时还依赖 Linux 原生 USB 库、`udev`、`bubblewrap` 以及 fnOS 的网关/OpenAPI 鉴权）。Windows 原生不可行；WSL2/Docker 只是“另跑一个 Linux 世界”，且 USB、mDNS、fnOS 鉴权都要额外打通。
2. **包内的“前端”不能当独立页面嵌入。** `APP/ui/` 只有 551 B 的 fnOS iframe 配置和两张图标；真正的前端（155 个 JS/CSS/HTML 源文件）被编译进 `xiaoniu-server` ELF（`embeddedFrontend: true`），运行时依赖 fnOS 的 `@trimjs/web-app` App Bridge、App Auth 文件选择器和网关会话。既不可分离，也没有第一方许可授权我们复用。
3. **这个包对我们最有价值的是“证明 iPhone 备份可以做成什么产品”以及技术路线参考**：它把 Apple 备份拆成 **libimobiledevice/idevicebackup2（设备协议 + Apple 备份格式）→ 标准备份目录 → restic 版本库（历史/去重/加密）→ Go 读取 `Manifest.db`/plist 做内容浏览**；Wi-Fi/新系统则加一个隔离的 pymobiledevice3 RSD worker。这些部件多数来自开源，可以**另行基于上游开源项目自建**，但不应直接搬这个闭源包。
4. **授权/合规上不能直接内嵌**：包内没有第一方 README/LICENSE，只有第三方许可证与补丁声明；被修改过的 `libimobiledevice`/`usbmuxd`/`libusbmuxd` 以及 GPL-3.0 的 `pymobiledevice3` 随包分发，但对应的完整源码/源码提供方式并不在这个 ZIP 里（`XIAONIU-SCOPED-NETWORK.txt` 说对应源码在“accompanying source-evidence archive”，该归档不在包内）。这是法律/开源合规红旗，不是法律意见，需要专业评审。
5. **现实路径**：若目标只是“NAS 在局域网里当 iPhone 备份机”，且 NAS 就是 fnOS x86，可把该包当**独立第三方应用**部署（低改造、高风险/高依赖）；若要进入我们的 Windows/Go + Linux Web 多端产品，优先做 **C 路线：自有 UI + 自建 Apple 备份引擎/适配层**（先 USB，后 Wi-Fi），A/B 只适合作为探索/对照。详见 §7。

**总表**

| 路线 | 可行性 | 主要前置条件 | 预估工作量（规划估算，未验证） | 风险 |
|---|---|---|---|---|
| A1：在 fnOS NAS 原样部署，独立页面/链接 | 可行（仅 fnOS x86） | fnOS 兼容版本、NAS 可接手机 USB 或同 LAN、接受闭源第三方包 | 1–3 天验证/接入（仅 iframe/链接）；若深接 API 2–4 周起 | 供应链、许可、只能 NAS 侧使用、fnOS/包版本漂移 |
| A2：把 FPK 当通用 Linux/Docker 服务跑，再由我们的 Go 反代 | 低～中，高改造成本 | 重写 fnOS 鉴权/生命周期，root + udev + userns/bwrap + `/var/apps` 路径，容器 USB 直通/LAN 主机网络 | 2–5 周起且不保证 | 私有鉴权与生命周期强耦合、无源码、升级即坏 |
| B：把 `xiaoniu-server` 放进 Windows 应用或 WSL2 | 原生：不可行；WSL：仅实验性 | Windows 上装 WSL2 + usbipd-win（管理员）把 Apple USB 设备绑进 WSL、镜像网络 mDNS、root/namespace；开发模式或重写鉴权 | 原生不可行；WSL 探针 2–5 天，产品化 6–10 周+ | 用户体验差、USB 稳定性、无 fnOS 鉴权、仍受闭源/许可约束 |
| C：自建原生/自控 Apple 后端（上游开源 + 自有 UI/存储） | 推荐，分阶段 | Windows 驱动/AMDS 或 libimobiledevice 构建；Linux 侧 udev/usbmuxd；iOS 16/17+ 的 Wi-Fi/RSD 另做里程碑 | USB MVP 2–4 周；Windows 原生 4–8 周+；内容浏览再 3–6 周 | 驱动/Apple 依赖、Wi-Fi 兼容、GPL/LGPL 合规、验证真实设备工作量大 |

> 预估仅用于排期讨论，不是承诺；静态分析无法替代真机 PoC。

---

## 1. 包的身份、版本与完整性（全部实测静态）

### 1.1 版本错位：文件名 1.0，实际 1.0.33

- 原始 ZIP 文件名是 `te-xiaoniu-iphone-backup-1.0.zip`，但包内根目录是 `te-xiaoniu-iphone-backup-1.0.33-tpk/`，[manifest](apple-ref/te-xiaoniu-iphone-backup-1.0.33-tpk/manifest) 的 `version = 1.0.33`，[RELEASE.json](apple-ref-app/RELEASE.json) 的 `version = 1.0.33`、`assetVersion = 1.0.33-20261204-usb-rule-compat-1`、`lifecycleRevision = XIAONIU_COMPLETE_UNINSTALL_V2`。**这是同一个 1.0.33 包，不是 1.0 旧版**；产品/文档引用时应写 1.0.33，避免被文件名误导。
- `manifest` 关键元数据：`appname = te-xiaoniu-iphone-backup`、`platform = x86`、`source = thirdparty`、`maintainer/distributor = tieron`、`os_min_version = 1.2.0401`、`service_port = 0`、`checkport = false`、`micro_app = true`、`desktop_uidir = ui`、`desktop_applaunchname = te-xiaoniu-iphone-backup.main`、`ctl_stop = true`。changelog 为“完善 USB 规则兼容性，修复 BlueZ 蓝牙规则导致有线连接停用的误报。”
- 版本语义提示：`1.0.x` 已迭代到 1.0.33（BUILD-INFO 列有 1.0.22–1.0.33 的 release 文档路径），发布节奏很密；这是**新且快速变动**的第三方产品，不是稳定公开标准。

### 1.2 哈希、大小、计数

| 项目 | 值 |
|---|---|
| 原始 ZIP 大小 / SHA-256 | **123,564,863 B**（约 117.8 MiB）/ `C7F642A99A1C02FDB84C0903DA3557EC643568D9F798D9905C428C87A5D05033` |
| ZIP 条目数 | 39（含目录），单个 FPK 根目录 `te-xiaoniu-iphone-backup-1.0.33-tpk/` |
| `FPK/app.tgz` 大小 / SHA-256 | 119,465,592 B / `ABB38335DC199DEC73C22137ACB2F21F73A3DE54EF6EB1AA5820FE5343A0AAEE`（与 `FPK/META-INF/checksums.json` 记录一致） |
| `META-INF/checksums.json` 校验 | **30/30 文件哈希匹配**（sha256） |
| `APP/SHA256SUMS` 校验 | **11,436/11,436 条记录匹配**，0 缺失/0 失败（`SHA256SUMS` 自身不列在其中） |
| `app.tgz` tar 成员 | 12,994 个：11,439 个 regular + 1,555 个 dirs；其中 `config/privilege`、`config/resource` 各重复 2 次且内容/哈希相同；去重后 **11,437 个文件**，与解出目录一致 |
| `APP/` 文件数 / 目录数 / 解出字节数 | **11,437** 个文件（去重后）/ 1,554 个目录（不含根）/ **339,671,483 B（约 323.9 MiB）**；外层 FPK 解出 130,458,146 B（含未压缩的 app.tgz） |
| ELF 数量 | RELEASE 记录 `ELFCount = 265`；独立扫描 `APP/` 得 **265 个 ELF**，全部 `ELF64`、`x86-64`；**0 个 ARM/aarch64** |
| FPK 签名 | `META-INF/signature.json`：`RSA-SHA256`，`certificate_sha256 = 1bb20aa561b31457546d83808508b5d3f00f9405ffcc3515da215bdbab506081`，带 `META-INF/developer.crt`；**只确认存在签名，未验证证书链/信任根，也未验证签名有效性** |

**重复成员说明**：tar 末尾重复出现 `config/privilege`、`config/resource`（两个副本哈希完全相同：`41bd00…`、`04ad8a…`），属打包冗余/追加而非篡改；提取结果与去重前内容一致。

### 1.3 规模/构成

| 路径 | 文件数 | 字节数（约） | 内容 |
|---|---:|---:|---|
| `server/` | 5 | 32.3 MB | `xiaoniu-server` 23.26 MB、`engine-sandbox` 8.75 MB、`bwrap` 266 KB、`libcap.so.2` 47 KB、`NAMESPACE-RUNTIME.json` |
| `runtime/bin` | 6 | 30.1 MB | `idevicebackup2`、`ideviceinfo`、`idevicepair`、`idevice_id`、`xiaoniu-usbmuxd`、`restic` |
| `runtime/lib` | 8 | 6.25 MB | `libimobiledevice-1.0.so.6`、`libimobiledevice-glue-1.0.so.0`、`libusbmuxd-2.0.so.7`、`libplist-2.0.so.4`、`libcrypto.so.3`、`libssl.so.3`、`libudev.so.1`、`libusb-1.0.so.0` |
| `runtime/rsd/` | 11,350 | 268.4 MB | 便携 CPython 3.11.2 + 94 个 wheel（含 pymobiledevice3 11.47.0、PyAV/FFmpeg 系、Pillow、cryptography、FastAPI/uvicorn 等） |
| `runtime/licenses` | 14 | 0.24 MB | 原生依赖许可证/版权文本 + `XIAONIU-SCOPED-NETWORK.txt` |
| `licenses/` | 41 | 0.30 MB | Go 依赖声明、第三方许可证；含 `trim-web-app-0.5.0-README.md`，**无第一方 LICENSE** |
| `cmd/` | 13 | 约 10.8 MB | fnOS 生命周期 shell 脚本 + Python 辅助可执行（`import-work-cleanup` 10.73 MB、`lifecycle-report` 26.6 KB、`process-guard` 31.9 KB、`usb-conflict` 28.4 KB、`usb-integration` 22.1 KB、`main` 22.7 KB 等） |
| `scripts/` | 1 | 11.1 KB | `mux-service`（POSIX sh，管理私有 usbmuxd 生命周期） |
| `ui/` | 3 | 93.6 KB | `config`（551 B）+ 两张图标 PNG（84,991 + 8,025 B） |
| `config/`、`integration/` | 3 | 583 B | `privilege`、`resource`、`72-te-xiaoniu-iphone-backup.rules` |
| 顶层 | 3 | 1.89 MB | `BUILD-INFO.json` 109,720 B、`RELEASE.json` 2,567 B、`SHA256SUMS` 1,781,930 B |

- `BUILD-INFO.json`：`format = appleback-build-v1`、`architecture = amd64`、`programs` 记录 `server/engine-sandbox` 与 `server/xiaoniu-server` 的 SHA-256、`sources` 列 **980 个源文件路径+哈希**（`go.mod`/`go.sum`、`internal/app/*`、`internal/engine/*`、`internal/backupcontent/*`、`web/*`、`scripts/*`、`runtime/patches/*` 等），但**源文件本身不在包内**。
- **缺失的文档/源码**：BUILD-INFO 列了 `AGENTS.md`、`docs/RELEASE-1.0.33-20261204.md`、`package/app/runtime/README.txt`、`package/app/server/README.txt`、`go.mod`、`internal/engine/rsd_worker.py` 等，但 `app.tgz` 中没有这些路径；包内也无第一方 README、LICENSE、NOTICE、用户协议或源码。`runtime/README.txt`、`server/README.txt` 均不在 tar 中（实测）。

---

## 2. 格式、平台与运行时栈

### 2.1 FPK/宿主：fnOS 专属，不是通用 Linux 安装包

- `manifest` 的 `os_min_version = 1.2.0401`、`platform = x86`、`source = thirdparty`；`RELEASE.json`：`system = fnos`、`architecture = amd64`。`ui/config` 声明 `microApp: true`、`gatewayPrefix: "/app/te-xiaoniu-iphone-backup"`、`gatewaySocket: "app.sock"`。[ui/config](apple-ref-app/ui/config)
- `cmd/*` 是 fnOS 生命周期脚本：`main` 注明 “Native FNOS lifecycle. Never reads user backups during uninstall.”；`usb-integration` 要求 root 且 “USB installation requires the FNOS privileged lifecycle.”，依赖 `/usr/bin/python3`、`/var/apps/$APP_ID/...`、`TrimApiUsers` 组、udev 集成等。`config/privilege`：`defaults.run-as = root`、`username/groupname = te-xiaoniu-iphone-backup`、`join-groups = ["TrimApiUsers"]`；`config/resource` 请求 `trim.file.userAccess/sharedAccess/userAcl` 权限。[config/privilege](apple-ref-app/config/privilege) [config/resource](apple-ref-app/config/resource) [cmd/usb-integration](apple-ref/te-xiaoniu-iphone-backup-1.0.33-tpk/cmd/usb-integration)
- `scripts/mux-service` 是 fnOS 生命周期辅助：要求 root 或专用非 root 包用户；目录/锁文件/套接字严格校验（0700/0600、非符号链接、`/proc/<pid>/exe`、进程启动 tick），用 `/usr/bin/python3 -I -S` 做健康探测（直接对 `usbmuxd.sock` 发 plist `ListDevices`），并明确 “Private patched usbmuxd only. Never starts/stops a host-wide mux service.”。它**不**安装/接管系统 usbmuxd，而是起自己的 `xiaoniu-usbmuxd` 并用 `XIAONIU_USBMUXD_RUN_DIR` 指定私有 `run/` 目录。[scripts/mux-service](apple-ref-app/scripts/mux-service)
- `config/privilege` 默认 root，但 mux-service 自身坚持私有目录必须属于运行用户且为 0700；实际安装由 fnOS 生命周期完成用户/目录/udev 配置，普通用户无法手工“解压即用”。
- 结论：**没有 fnOS 的通用 Linux 服务器/容器，不能直接安装这个 FPK。** 包没有 Dockerfile、Compose、systemd unit 或通用安装脚本（实测文件清单）。

### 2.2 服务端二进制：Go 1.26.4、Linux/amd64、静态 ELF

独立解析（Python 读 ELF + Go buildinfo，脚本见 [elf_facts.py](apple-analysis-tools/elf_facts.py)，结果见 [elf-facts.json](apple-analysis-tools/elf-facts.json)）：

| 文件 | 大小 | ELF 类型/机器 | 解释器 / 动态依赖 | 构建/版本证据 |
|---|---:|---|---|---|
| `server/xiaoniu-server` | 23,261,346 B | ET_EXEC / x86-64，静态（无 PT_INTERP、无 NEEDED） | 无（静态 Go） | Go **1.26.4**；`path= xiaoniu/cmd/server`、`mod= xiaoniu (devel)`；`build: -buildmode=exe -compiler=gc -trimpath=true CGO_ENABLED=0 GOARCH=amd64 GOOS=linux GOAMD64=v1`；**9 个 Go 模块依赖**：dustin/go-humanize v1.1.0、google/uuid v1.6.0、remyoudompheng/bigfft、golang.org/x/sys v0.49.0、howett.net/plist v1.0.1、modernc.org/{libc,mathutil,memory,sqlite}（sqlite v1.61.0） |
| `server/engine-sandbox` | 8,749,218 B | ET_EXEC / x86-64，静态（无 NEEDED） | 无 | Go **1.26.4**，`path= xiaoniu/cmd/engine-sandbox`，同样的 `GOOS=linux GOARCH=amd64 CGO_ENABLED=0` 与同一组依赖；BUILD-INFO 给其 SHA-256 `89d5c240…` |
| `server/bwrap` | 266,480 B | ET_EXEC / x86-64，动态 | `/lib64/ld-linux-x86-64.so.2`；`libc.so.6`、`libcap.so.2`、`libpthread.so.0` | bubblewrap **0.13.1**（NAMESPACE-RUNTIME.json）；LLD 18.1.6 / Zig bootstrap 编译；glibc 符号最高 2.34 |
| `server/libcap.so.2` | 47,128 B | ET_DYN / x86-64，动态 | `/lib64/ld-linux-x86-64.so.2`；`libc.so.6` | Debian 12 `libcap2 1:2.66-4+deb12u3+b1` |
| `runtime/bin/restic` | 29,765,816 B | ET_EXEC / x86-64，静态 | 无 | Go **1.24.1**，restic **0.18.0**，BSD-2-Clause |
| `runtime/bin/xiaoniu-usbmuxd` | 85,456 B | ET_DYN / x86-64，动态 | ld-linux；`libc.so.6`、`libplist-2.0.so.4`、`libpthread.so.0`、`libusb-1.0.so.0` | 私有补丁 usbmuxd **1.1.1**（FYGO_RUNTIME_INFO `patch=xiaoniu-usbmuxd-1.1.1-private-v1+libplist26-enum-compat`）；LLD/Clang 18.1.6 |
| `runtime/bin/idevicebackup2` | 214,456 B | ET_DYN / x86-64，动态 | ld-linux；`libc.so.6`、`libimobiledevice-1.0.so.6`、`libimobiledevice-glue-1.0.so.0`、`libplist-2.0.so.4`、`libpthread.so.0` | libimobiledevice **1.4.0** 的 `idevicebackup2`，带 xiaoniu 补丁（见 §5）；LLD/Clang 18.1.6 |
| `runtime/bin/ideviceinfo` / `idevicepair` / `idevice_id` | 18,904 / 31,048 / 14,392 B | ET_DYN / x86-64，动态 | 分别依赖 `libc` + `libimobiledevice`/`libplist`（pair 另需 `libcrypto`/`libusbmuxd`/`glue`） | libimobiledevice **1.4.0** 工具集；GCC/Debian 12.2.0 或 Zig 编译 |
| `runtime/lib/*` | 6.25 MB 合计 | 8 个动态库（x86-64） | 打包在应用的 `runtime/lib`，`LD_LIBRARY_PATH` 指向 | `libimobiledevice-1.0.so.6`、`libimobiledevice-glue-1.0.so.0`、`libusbmuxd-2.0.so.7`、`libplist-2.0.so.4`、`libssl.so.3`、`libcrypto.so.3`、`libudev.so.1`、`libusb-1.0.so.0` |

> 说明：整个 `APP/` 的 265 个 ELF **全部 x86-64**，无 ARM；带 `PT_INTERP` 的 8 个是 `idevice_id`、`idevicebackup2`、`ideviceinfo`、`idevicepair`、`xiaoniu-usbmuxd`、`runtime/rsd/bin/python3`、`server/bwrap`、`server/libcap.so.2`，解释器均为 `/lib64/ld-linux-x86-64.so.2`；其余 257 个是静态 Go 可执行文件或共享库（共享库无须解释器）。包内唯一除 ELF 外的可执行格式是 **4 个 `wintun.dll`（MZ/PE）**，位于 `runtime/rsd/lib/python3.11/site-packages/pytun_pmd3/wintun/bin/{amd64,arm,arm64,x86}/`，是 Linux 便携 Python 里打进来的跨平台依赖资源，**不是 Windows 服务端**；Windows 上这些 DLL 也不能直接运行，因为包内 Python 自身是 Linux ELF。

`RELEASE.json` / `FYGO_RUNTIME_INFO` 的运行时声明（与 ELF 扫描互相印证）：

| 声明 | 值 |
|---|---|
| 架构 | `amd64` / `x86_64`，`ARMHardwareAccepted: false`，`platform = x86` |
| libc 基线 | **Debian 12 glibc 2.36**（`NATIVE-SBOM.libcBaseline`；`NAMESPACE-RUNTIME.minimumGlibc = 2.36`；实际动态符号需求最高 2.34，但官方基线 2.36） |
| libimobiledevice | **1.4.0**（FYGO_RUNTIME_INFO）+ 多个 xiaoniu 补丁 |
| usbmuxd | **1.1.1**，`xiaoniu-usbmuxd` 私有补丁版 |
| libusbmuxd | SBOM 记录补丁名 `libusbmuxd-2.1.0-send-errors.patch`；实际 SONAME 是 `libusbmuxd-2.0.so.7` |
| restic | **0.18.0** |
| RSD/Python | CPython **3.11.2** 便携发行 + 94 个固定 wheel；主线 **pymobiledevice3 11.47.0**；另有 `pyiosbackup`、`opack2`、`sslpsk-pmd3`、`pytun-pmd3`、`av` 18.1.0（FFmpeg 系）、`pillow` 13.0.0、`cryptography` 50.0.2、`fastapi`/`uvicorn` 等 |
| 命名空间运行时 | bubblewrap **0.13.1**，`backend = user-mount-pid-net-ipc-uts-seccomp`、`setuid = false`；`server/bwrap` + `libcap.so.2` + `engine-sandbox`；glibc 2.36 基线 |
| 存储/快照标记 | `storageFormat = directory-v1`、`directoryIncrementalRevision = protected-hardlinks-v1`、`snapshotWriteProfile = xiaoniu-snapshot-write-v1`、`backupPreparationRevision = phone-request-before-shared-tree-v1` |
| USB 修订 | `usbRecoveryRevision = pidfd-orphan-mux-v2`、`usbConflictRevision = container-usb-scope-v1`、`usbTrustRetryRevision = first-attachment-bounded-v1`、`usbManualTrustRetryRevision = session-identity-v1`、`usbDiscoveryRecoveryRevision = async-live-descriptors-bounded-v1`、`usbDeferredCloseRevision = callback-deferred-v1` |
| Wi-Fi 修订 | `wifiRestoreRevision = paired-mobilebackup2-v1`、`wifiHeartbeatObservationRevision = paired-data-silence-60s-v1`、FYGO `send_progress_revision = wifi-send-progress-20261029` |

### 2.3 宿主依赖与内核/udev/BlueZ/DBus

**必需或实际使用（证据）**

- **Linux x86-64 + glibc ≥ 2.36**（FYGO_RUNTIME_INFO / NATIVE-SBOM / NAMESPACE-RUNTIME）；`/lib64/ld-linux-x86-64.so.2` 动态加载器（8 个 ELF）。
- **USB + udev**：`integration/72-te-xiaoniu-iphone-backup.rules` 仅匹配 Apple USB 设备（`SUBSYSTEM=="usb", ENV{DEVTYPE}=="usb_device"`，`ENV{PRODUCT}=="5ac/12[9a][0-9a-f]/*|5ac/8600/*"`，`ACTION!="remove"`），把 `OWNER="te-xiaoniu-iphone-backup"`、`MODE="0600"`、`TAG-="uaccess"`；由生命周期安装。`/dev/bus/usb` 的访问、`libusb-1.0`、`libudev.so.1` 由私有 usbmuxd 使用。
- **PID/user/mount/net/ipc/uts/seccomp 命名空间 + user namespaces**：`bwrap` 以 `setuid=false` 运行，`backend = user-mount-pid-net-ipc-uts-seccomp`；`engine-sandbox` 是配套 Go 程序；容器/沙箱环境必须允许非特权 userns（Windows 无此机制；Docker 默认 seccomp/userns 配置可能需放宽）。
- **系统 `python3`**：`scripts/mux-service` 健康探测、`cmd/usb-integration`/`usb-conflict`/`process-guard` 等调用 `/usr/bin/python3 -I -S`（不是包内 Python）。系统 python3 缺失/路径不同即失败。
- **`/usr/bin/avahi-browse`**：`NATIVE-SBOM.hostDiscovery` 明确 `executable = /usr/bin/avahi-browse`、`testedPackageVersion = 2:0.8-10+deb12u1+trim-1`、**`bundled = false`**。后者是 fnOS 定制的 avahi 包；普通 Debian 可能可替代但未验证。用于 Wi-Fi 设备 mDNS 发现（服务器二进制中存在 `_apple-mobdev2._tcp.local.`）；与 `internal/wifidiscovery` 源码名一致。
- **root/特权生命周期**：udev 规则、系统目录/用户/组、`/var/apps/<id>/{cmd,target,var}`、进程守护（`/proc/<pid>`、`pidfd`、`flock`、文件描述符 7/8/9）；`cmd/main` 等以 root 运行外层次。运行账户还 `join-groups TrimApiUsers`。
- **fnOS 专有服务**：生产模式需要 `TRIM_API_TOKEN` + 本地 OpenAPI socket（见 §5），网关通过绝对路径 `app.sock` 连接；文件选择/授权依赖 fnOS `trim.file.*` API 与 `@trimjs/web-app`。这部分**非开源、无文档、非标准**。

**未发现为必需 / 需避免误读**

- **BlueZ / DBus**：包内**没有** BlueZ/DBus 守护进程或运行时依赖；二进制中仅有 Go 标准库/网络相关的 `DBUS_SYSTEM_BUS_ADDRESS` 字符串，未发现 `org.bluez` 调用。`manifest` 的 changelog 提到 BlueZ 只是“修复 USB 规则对 BlueZ 蓝牙规则的误报”的历史问题。**不应把 BlueZ 当运行前提**；但这只说明该版本不依赖，不能排除旧版本/未来版本有该逻辑。
- **系统 usbmuxd / 系统 libimobiledevice**：包内自带私有 `xiaoniu-usbmuxd`、自带库和 CLI；`mux-service` 明确“never starts/stops a host-wide mux service”。不需要、也不会接管宿主已有的 usbmuxd；但因此要求应用自己有权限创建私有 usbmuxd 套接字和绑定 USB 设备。
- **网络端口**：`service_port = 0`、`checkport = false`，生产模式不监听 TCP（见 §5）；没有固定的 HTTP 端口对外暴露；不要按“8080 之类端口”去扫描它。
- **桌面/GPU/X11**：未发现前端所需显示服务；Web 前端是浏览器资源。`bwrap`/engine 可能需要 `/proc`、`/dev/bus/usb`、`/sys`；不依赖 X11/Wayland。

### 2.4 官方系统基线/自证限制

- `NATIVE-SBOM.validation` 写有：`nativeSyntheticStagesPassed: 8`、`immediatePipeBeforePhoneResponseCasesPassed: 2`、`oldProfileNegativeControlConfirmed: true`、`testUID: 956`，以及 **`realPhoneBackupWithThisRuntime: 'not tested'`**。也就是**包内记录的原生运行时验证是合成测试，不是真机实测**（对应该 native runtime release 的验证记录；不能推断最终发布的整体包没有做过真机测试）。
- `NATIVE-SBOM.externalLibraries`：libssl/libcrypto 来自 Debian 12 `libssl3 3.0.20-1~deb12u2`；libusb `2:1.0.26-1`；libudev 来自 systemd `252.39-1~deb12u1`；均带版权文本。

---

## 3. iPhone/iPad 备份是如何工作的（静态证据 + 推断）

> 本节的“流程”主要来自 BUILD-INFO 的文件名（980 个源路径）、ELF 字符串和 RELEASE 元数据，**没有运行验证**。把它当架构证据，不是功能验收。

### 3.1 设备发现、配对、信任

- **USB**：应用启动私有 `xiaoniu-usbmuxd`（`--foreground --no-preflight`），使用 `XIAONIU_USBMUXD_RUN_DIR`/`XIAONIU_USBMUXD_PAIR_DIR`，套接字 `run/usbmuxd.sock`（0700/0600）和 `pairing/` 配对记录。`libimobiledevice` + `usbmuxd` 承担 Apple 的 usbmux/lockdownd 协议；`idevicepair validate/pair`、`ideviceinfo` 作为 CLI 存在。二进制字符串包含 `trust dialogs`、`please unlock`、`usb-trust:permission`、`first-attachment-bounded-v1`、`session-identity-v1`，表明首次连接需要 **Trust This Computer / 解锁** 并在首次挂载时处理信任弹窗/重试。
- **Wi-Fi**：`_apple-mobdev2._tcp.local.`（mDNS 服务类型）+ `/usr/bin/avahi-browse` 实现局域网设备发现；`network` 字符串中出现 `100.64.0.0/10`（CGNAT 段，常见于 RSD/RemotePairing 隧道）；`wifiHeartbeatObservationRevision = paired-data-silence-60s-v1`、`wifiRestoreRevision = paired-mobilebackup2-v1`，并有 `internal/app/wifi_*.go`、`internal/engine/wifi_*.go`、`rsd*.go` 源路径。**推断**：Wi-Fi 场景下与手机需同一 LAN、设备已信任并开启 Wi-Fi Sync；传输/恢复路径与 USB 不同（Wi-Fi restore 走配对后的 mobilebackup2 与/或 RSD）。
- **RSD / 新系统**：`runtime/rsd` 运行时锁文件 `pymobiledevice3 = 11.47.0`、`python = 3.11`、`target = linux-amd64-cp311`；二进制字符串出现 “Optional iOS 27 RSD worker: pymobiledevice3 11.47.0, doronz88 and contributors. GPL-3.0-or-later.”、`rsd_worker`、`--rsd-runtime`、`--rsd-shared-restore-profile`、`paired-restore`、`com.apple.mobilebackup2.shim.remotePairingProhibitedOverThisConnection`、`/var/run/usbmuxd` 等。`BUILD-INFO.sources` 明列 `internal/engine/rsd*.go`、`internal/engine/rsd_worker.py`、`wifi*.go`。**推断**：iOS 17+ 设备在 Wi-Fi/新配对场景需要 Remote Services Daemon（RSD）隧道与 pymobiledevice3 子进程；包用 bubblewrap/engine-sandbox 隔离这个 Python worker，RSD 需 root/命名空间/网络能力。这是该包最复杂、最依赖 Linux 的部分之一。
- **Bluetooth**：无证据表明支持蓝牙备份；iPhone 备份走 USB 或 Wi-Fi（mDNS/RSD），不是 BlueZ。

### 3.2 备份协议、增量与加密

- `runtime/bin/idevicebackup2` 是 libimobiledevice 的 **`idevicebackup2`**，与 `com.apple.mobilebackup2` / `com.apple.mobile.backup` 服务交互；其二进制内帮助文本实测包含：`backup`、`restore`、`unback`、`encryption on|off [PWD]`、`changepw [OLD NEW]`、`info`、`list`、`--full force full backup from device`、`--password PWD supply the password for the encrypted source backup`、`--source UDID`、`--system`、`--settings`、`--remove`、`--skip-apps`、`--copy`、`--interactive` 等。
- 二进制内出现 `WillEncrypt`、`Manifest.plist`、`Manifest.mbdx`、`Info.plist`、`Status.plist`、`SnapshotState`、`com.apple.mobilebackup2`；错误文本如 “No Manifest.plist found for UDID …”“Could not read Status.plist!”“Aborting restore. Info.plist is missing.”。这些都是 Apple 标准 iTunes/Finder 备份目录的组成部分。**推断**：原生引擎先让 `idevicebackup2` 写一个标准 Apple 备份目录，再由上层做快照；备份加密由 Apple 的 mobilebackup2 协议 / `WillEncrypt` 控制（可选开启，需备份密码）。
- **增量**：`idevicebackup2` 不带 `--full` 时使用 Apple 的增量备份机制（只传变更）；上层再叠加目录快照/硬链接（`directoryIncrementalRevision = protected-hardlinks-v1`、`backupPreparationRevision = phone-request-before-shared-tree-v1`、`snapshotWriteProfile = xiaoniu-snapshot-write-v1`）。`RELEASE` 用 `phone-request-before-shared-tree` 暗示会先向手机请求，再准备共享目录树；具体实现未运行验证。
- **标准文件格式**：`Manifest.db`（SQLite，iOS 10+ 标准备份索引）在二进制中出现 6 次；`internal/backupcontent/reader.go`、`apple_plist_limits.go` 等源路径说明 Go 侧直接读它；`Info.plist`、`Manifest.plist`、`Status.plist` 为 plist；`Manifest.mbdx` 是 idevicebackup2 的索引辅助文件。**未发现** `Manifest.mbdb`/`MBDB` 字符串；旧 MBDB 格式是否支持未能从本包证明（源路径里没有单独 mdb 读取器名，`backupcontent` 有 `sqlite_debug_test.go`、`reader.go`，倾向以 `Manifest.db` 为主）。
- **快照历史/存储（重要）**：`restic` 0.18.0 随包；`internal/engine/restic*.go`、`restic_inventory.go`、`native_snapshot.go`、`directory*.go`、`storage/clone*.go` 等源路径存在；`storageFormat = directory-v1`；`RELEASE` 有 `embeddedFrontend: true`、`ELFCount: 265`；二进制/前端文案出现 “restic”“This repository was added…”“Recovery material is saved in the backup folder. To migrate, copy the entire folder including the hidden repository.”“Verify repository data blocks”“rebuilds the local index”等。**推断（与证据一致的整体图景）**：每次备份把手机生成/更新后的**展开的标准 Apple 备份目录**作为 restic 快照存入备份目录下的隐藏 restic repository；历史版本/去重/完整性/静态加密由 restic 负责，应用另外维护本地索引、恢复材料与移动/拷贝迁移逻辑；目录快照与硬链接用于避免重复占用及支持增量。**不要把 restic 加密与 Apple 备份加密混为一谈**：前者是应用侧仓库加密，后者是 `idevicebackup2`/iOS 的备份密码机制，二者可同时存在。
- **恢复**：`idevicebackup2 restore` 走 Apple 协议（可能需匹配/提供备份密码、`--system`、`--skip-apps`、`--settings`、`--remove` 等）；二进制字符串有 `restore-password-utf8`、`restore-progress`、`receive-digests`、`paired-restore`、`activate`/`ActivationRecord`/`deviceActivation`/`albert.apple.com/deviceservices/deviceActivation`、`restore_low_space`、`restore_cleanup` 等，说明恢复还包括激活/空间检查/进度/清理状态。**Wi-Fi 恢复**可能走 RSD worker（`paired-restore`、`wifi_restore_test.go`、`wifi_restore` 字符串）；**未验证**具体哪些 iOS 版本、加密状态和网络条件下可用。

### 3.3 内容浏览/导出（不是只有整机恢复）

BUILD-INFO 的 `internal/backupcontent/`（43 个源路径）显示：`browser.go`、`browser_cache.go`、`browser_groups.go`、`calendar.go`、`calls.go`、`contacts.go`、`files.go`、`local_files.go`、`messages.go`、`notes.go`、`photos.go`、`recordings.go`、`reminders.go`、`safari.go`、`safari_bookmarks.go`、`apps.go`、`app_icons.go`、`overview.go`、`other.go`、`supplemental.go`；`internal/app/content_*.go` 负责下载/预览/缓存/解锁。二进制字符串有 `backup_unlock_required`、`backup_unlock_password`、`backup_password_missing/invalid`、`encryption-helper`、`mentions_escrow`、`mkbkeybag`、`X-Xiaoniu-Backup-Unlock`、`/Manifest.db`、`content.json` 等。**推断**：这包自称的不只是整机备份/恢复，还能在 NAS 上直接读**加密或未加密**的 Apple 备份内容（通讯录、信息、照片、备忘录、日历、Safari 等），并对单文件下载/导出；备份内容在未解锁时受额外 `X-Xiaoniu-Backup-Unlock` 令牌保护。具体的格式覆盖度、加密 keybag 实现是否正确、预览支持范围**未验证**。

### 3.4 是否自包含？依赖清单

- **自包含的部分**：设备协议 CLI/库（`runtime/bin` + `runtime/lib`，动态依赖均已随包）；restic 静态二进制；RSD 的便携 CPython + 94 wheel；bubblewrap/libcap；Go 服务端静态可执行（含前端资源）。在正确安装后、没有网络的情况下，核心 USB 备份/恢复理论上不需要额外下载运行时（真实手机验证除外）。
- **不自包含 / 依赖宿主的部分**：Linux 内核接口、`/dev/bus/usb`、udev 与 USB 权限、glibc≥2.36 加载器、`/proc`、user namespaces/seccomp、`/usr/bin/python3`、`/usr/bin/avahi-browse`（未打包、且测试版本是 fnOS 定制包）、root 生命周期/用户组、fnOS 平台服务（`TRIM_API_TOKEN` + OpenAPI socket + `app.sock` 网关 + `trim.file.*` + `TrimApiUsers`）、`/var/apps/...` 路径、系统 `flock`/`stat`/`readlink` 等。**它不是“一个二进制 + 数据目录”的可移植服务**。

---

## 4. 第一方 vs 第三方、许可与合规、供应链接入风险

### 4.1 许可清单（静态读取）

| 组件（举例） | 版本/证据 | 许可（包内文本/声明） | 备注 |
|---|---|---|---|
| **xiaoniu 第一方**：`xiaoniu-server`、`engine-sandbox`、`cmd/*`、`scripts/mux-service`、内部 Go 代码、嵌入式前端、`BUILD-INFO.sources` 的工程 | 闭源构件；BUILD-INFO 仅列哈希 | **包内无第一方 LICENSE/README/NOTICE/用户协议**；`runtime/licenses/XIAONIU-SCOPED-NETWORK.txt` 只覆盖其对 libimobiledevice 的网络适配补丁（LGPL-2.1-or-later） | 默认著作权归作者；我们**没有**复制、修改、再分发其二进制/前端/代码的授权。需另行取得书面许可；不能因“包在用户 references 里”就视为可嵌入产品。 |
| `libimobiledevice` 1.4.0（库 + `idevicebackup2` 等工具） | 随包；FYGO；SBOM commit；补丁 8 个 | 库：**LGPL-2.1-or-later**（`COPYING.LESSER`）；工具/项目同时附 **GPLv2** 文本（`COPYING`） | 被 xiaoniu **修改**：scoped-network、send-progress、task-events、receive-digests、restore-password、restore-progress、snapshot-write、wait-diagnostics。完整对应源码**不在 ZIP**（SBOM/补丁声明通常称在 source-evidence archive；随包仅有补丁哈希/名称，不是补丁文本）。再分发这些修改后的库需满足 LGPL 源码/可重链接要求；工具需看 GPL 条款。 |
| `usbmuxd` 1.1.1 | 私有 `xiaoniu-usbmuxd` | **GPL-2.0 / GPL-3.0**（`COPYING.GPLv2.txt`、`COPYING.GPLv3.txt`） | 被修改（transfer-cleanup、discovery-recovery、libplist2.6-compat、private-runtime）；完整源码未随 ZIP。GPL 义务（源码提供）强，若内嵌/分发需认真评估。 |
| `libimobiledevice-glue`、`libplist`、`libusbmuxd`、`libtatsu` | 随包 | LGPL-2.1（glue/tatsu/libusbmuxd）；libplist：LGPL-2.1 + GPLv2 文本 | 注意 `libusbmuxd` 的补丁为 LGPL-2.1-or-later；版本/补丁命名与 SONAME 有细微不一致，升级需查清。 |
| `libusb-1.0`、`libudev`、OpenSSL `libssl/libcrypto` | Debian 12 包 | libusb LGPL-2.1；libudev LGPL-2.1；OpenSSL Apache-2.0 | 版权文本随包（`runtime/licenses/`）。 |
| bubblewrap 0.13.1、libcap2 | 随包 | bubblewrap LGPL-2.1；libcap 双许可（BSD-3/GPL-2 类） | 许可文本在 `licenses/`。 |
| Go 1.26.4 / Go 标准库；restic 0.18.0 | 随包 | Go BSD-3-Clause；restic **BSD-2-Clause** | 宽松，可再分发（保留声明）。 |
| **pymobiledevice3 11.47.0** 及 RSD Python 依赖 | `runtime/rsd` + `licenses/pymobiledevice3-11.47.0-LICENSE.txt`；`runtime.lock.json` | **GPL-3.0-or-later**（二进制内声明）；RSD 侧 132 个许可文件，其中 `ipsw-parser`、`opack2`、`pmd-net-addr`、`pmd-net-proto`、`pmd-pytcp`、`pytun`、`pycrashreport`、`pygnuutils`、`pyiosbackup` 等许可文本以 GPL/LGPL 开头（具体每个包的 SPDX 与版本需逐一核对） | 若把该运行时作为我们产品的一部分分发，GPL-3.0 的源码/许可/专利条款影响大；即使只作为独立进程调用，也要评估“聚合/衍生”边界。这是 C 路线里**避免捆绑 pymobiledevice3 或将其作为独立可选组件并开源合规**的主要理由。 |
| `@trimjs/web-app` 0.5.0 | 嵌入前端；README | README 称 MIT；**未单独提供版权/许可文件**（二进制内声明如此） | 只在前端使用；不作为我们前端框架首选。 |
| 其它 Go 模块（howett.net/plist、modernc sqlite 等） | `GO-DEPENDENCIES.json` | 各 LICENSE 文本随包（多为 BSD/MIT/BSD-3） | 可再分发，保留通知。 |

> 以上是静态核对结果，**不是法律意见**。商业分发/嵌入前应由法务/开源合规审查，尤其 GPL/LGPL 与“完整对应源码”的问题。

### 4.2 关键红旗

1. **第一方无许可、闭源、仅二进制**：无法审计/复现构建；不能在未获授权时把它作为产品组件再分发或改名内嵌。
2. **修改过的 GPL/LGPL 组件没有随附对应源码**：包内只有许可证文本、SBOM commit、补丁名/哈希；`XIAONIU-SCOPED-NETWORK.txt` 说 “Corresponding patch/source is in the accompanying source-evidence archive.”，但用户给我们的 ZIP 里没有该归档。若再分发，可能不满足 LGPL/GPL 源码义务；更甚，pymobiledevice3 是 GPL-3.0-or-later。
3. **第三方包的可信边界**：`source = thirdparty`、`maintainer = tieron`，不是 fnOS 官方；fnOS 证书只证明“这个包由持有该证书的发布者签名”，**不证明代码安全**。安装会以 root 执行生命周期脚本、写 udev 规则、创建用户/组/目录、运行 user namespace 沙箱、接触真实手机备份（包含未加密的隐私数据）。1.0.33 的 changelog 仍在修 USB/BlueZ 误报，说明 USB 特权逻辑仍在演进。
4. **巨大二进制攻击面**：除第一方 Go 代码外，还带 FFmpeg/PyAV、Pillow、cryptography、SQLite、Python 解释器、OpenSSL、libusb 等；任意一处过时/漏洞都进入特权或联网环境。静态检查无法证明无恶意逻辑/后门；需要独立动态审计与隔离。
5. **无公开文档/源码**：唯一使用说明在二进制字符串/i18n 里（我们只是从字符串取证），没有 README、API 文档、迁移/安全说明；上游发布文档（docs/RELEASE-*.md）不在包内。

### 4.3 可合法复用的部分

- **作为思路**：Apple 备份的目录结构（`Manifest.db`/plist）、`idevicebackup2` 能力、restic 存储历史、内容读取器分类。
- **直接可用的开源上游**（不是抄这个包）：libimobiledevice（LGPL）、libplist/libusbmuxd（LGPL）、libusb（LGPL）、restic（BSD-2）、Go 的 modernc sqlite/plist（宽松）。务必从官方上游获取源码与许可证，遵守 LGPL/GPL；**不要**把 xiaoniu 的私有补丁/二进制当成获得授权的实现（除非取得其源码并由法务确认）。
- **pymobiledevice3**：GPL-3.0-or-later；如果未来做 RSD/Wi-Fi 新系统支持，可评估把它作为**独立、可选**的工具（保留许可证/源码），或只做 USB 先避开它；它不是可闭源内嵌的依赖。
- **Apple 官方组件**（Windows 的 Apple Mobile Device Support/iTunes/Apple Devices 驱动）是 Apple 专有软件，不能随我们的包再分发；若作为“用户已安装的前置依赖”调用，需核实许可和接口稳定性（通常不是公开支持的备份 API）。

---

## 5. UI / API / 鉴权模型：能否复用前端或当独立服务？

### 5.1 前端：不可分离，且与 fnOS 强绑定

- `ui/` 实测只有：`config`（551 B）、`images/icon_256.png`（84,991 B）、`images/icon_64.png`（8,025 B）。**没有 HTML/CSS/JS**。
- `ui/config` 声明：`.url["te-xiaoniu-iphone-backup.main"]` → `"type": "iframe"`、`"microApp": true`、`"gatewayPrefix": "/app/te-xiaoniu-iphone-backup"`、`"gatewaySocket": "app.sock"`、`"url": "/app/te-xiaoniu-iphone-backup/"`、`"allUsers": true`，并隐藏端口/路径/完整 URL 权限。[ui/config](apple-ref-app/ui/config)
- 真正的前端在 `xiaoniu-server` 内：`RELEASE.embeddedFrontend = true`；BUILD-INFO 列 `web/` 共 155 个源路径（`embed.go`、`index.html`、`app.js`、`api.js`、`styles.css`、`fnos-host.js`、`auth-route.js`、`backup-*.js`、`content-*.js`、`task-*.js`、`vendor/trim-web-app-0.5.0.js` 等）；二进制可读字符串中出现这些 JS 代码片段/资源名（`fnos-host.js`、`api.js`、`vendor/trim-web-app-0.5.0.js`、`backup-policy`、`ios-app-icons.js` 等）。**实测**：二进制里是未经完全混淆的可读字符串片段，但前端是从 Go embed 提供的整体，不是独立 dist 目录。
- 前端技术栈（从内嵌 JS 片段取证）：**原生 ES Modules JavaScript + 手写 CSS**（没有 React/Vue 等框架证据；有 `import('./vendor/trim-web-app-0.5.0.js')`、`getFNOSHost()`、`fnos-host.js`、`i18n.js`、`theme.js`、`api.js`）。带 i18n、多主题、设备外观图（web/devices/*.png）、响应式/移动工作区等；是一个完整的单页管理界面，不只是几个按钮。
- 与 fnOS 的耦合：`fnos-host.js` + `@trimjs/web-app`（官方 fnOS SDK，来源 npm `@trimjs/web-app 0.5.0`）；读取 fnOS 桌面语言 cookie、`getFNOSHost()`、App Bridge；文件选择/授权走 `/app-auth/pick-user-file` 等 5 个 fnOS App Auth 路由；API 基址是相对 `./api/` 同源路径；遇到网关纯文本 `invalid token` 当作 401。身份由 fnOS 网关持有，前端不做独立登录。
- **可嵌入性判断**：
  - 直接 iframe 进我们的 Windows WebView2/Linux Web：**不行**（没有 fnOS 网关/宿主、没有 `app.sock`、相对 `./api/` 依赖 base URL、App Bridge 不存在；其 HTML 也不存在于包内独立目录）。
  - 从 ELF 里抠出 HTML/JS 作为静态资源复用：技术上可能（embed 资源近乎明文），但**不建议且法律上不可直接做**（闭源无许可 + 强 fnOS 依赖 + 内部 API 私有）；即使抠出，去掉 App Bridge 后仍要重写 auth/目录选择/路径授权。
  - 在 fnOS 自己的桌面里以 microApp iframe 打开：**可以**（这正是该 FPK 的设计）。这也意味着只适合“fnOS 上的独立 App 页面”，不适合成为我们多端统一 UI 的一部分。
- 结论：**要嵌入我们的重设计多端 UI，应完全自写 Apple 页面/组件，只把其服务当后端或只复用概念**。

### 5.2 服务模式/端口/启动参数（从二进制字符串提取）

- `manifest.service_port = 0`、`checkport = false`；`ui/config.gatewaySocket = "app.sock"`；二进制有：
  - `--mode production | development`（帮助文本：“Must explicitly specify --mode; production mode will not return to simulation certification” 等）；
  - “production: automatic gateway session by default; optional exact origin override; development: exact origin required”；
  - “The production mode requires OS TRIM_API_TOKEN and a local OpenAPI socket”、“The output mode requires an absolute path app.sock, which does not allow TCP authentication input”；
  - “Local development mode uses test identities for isolation checks. Devices and backups still come from the real backend.”
  - 其它可识别参数/字符串：`--allowed-origin`（示例 `http://127.0.0.1:8787`，默认仅示例，必须精确匹配）、`--engine`、`--mux-socket`、`--rsd-runtime`、`--bin-dir`、`--lib-dir`、`--version`，以及 child 进程的 `--xiaoniu-prepare`、`--xiaoniu-snapshot-profile`、`--xiaoniu-network-profile`、`--xiaoniu-restore-password-profile` 等（后者是内部子进程参数，不一定是顶层 flag）。
- **生产部署不监听 TCP 给浏览器直连**：它由 fnOS 网关通过 Unix socket `app.sock` 反向代理/会话转发；网关负责身份；`--allowed-origin` 主要是开发模式的精确来源校验。**未验证** `app.sock` 的协议、HTTP 头与网关转发细节（无文档、无源码、无运行时）。
- 开发模式（`--mode development --allowed-origin http://127.0.0.1:8787` 等）使用测试身份，**设备/备份仍是真实后端**；只适合值守实验，不是可交付的生产鉴权方案。二进制中的默认示例值不是服务实际端口。

### 5.3 API 面（可识别的前端调用；不是公开 API 文档）

从内嵌 JS 字符串提取到的字面量/模板（**不穷尽**，仅证明其具备 HTTP JSON API，且是相对 `./api/` 的私有接口）：

| 类别 | 观察到的路径/调用 |
|---|---|
| 会话/引导 | `api('session')`、`api('bootstrap')`、`api('status')`、`api('locale')`、`/api/locale`、`api('connections')`、`api('authorized-roots')`、`api('user/storage-default')` |
| 设备/相册 | `api('devices')`、`api('/albums')`、`devices/${id}/settings`、`wifi/presence`、`/api/devices` |
| 备份/任务 | `api('backups')`、`api('tasks')`、`api('restore/space')`、`tasks/${id}`、`tasks?limit=100&before=…`、`backups/${id}`、`tasks/${backup.maintenanceTaskId}`、`recovery/package-sources?deviceId=…`、`recovery/status?deviceId=…`、`connections/...`（模板） |
| 内容/导出 | `/api/backups/${backupId}/content/media/${id}`、`/api/backups/${backupId}/content/download/...`、`/api/backups/<id>/content/download/${id}`、`/api/tasks/<id>/download`、`/api/.../${preview?'media':'download'}/${id}`、`api/backups` + `/content/...`、`chats/${id}?limit=60`、`notes/${id}` |
| 管理 | `api('admin/status')`、`api('admin/devices')`、`api('admin/users')`、`/api/admin-assignment`（源码名与字符串） |
| 其它 | `/api/backups/`、`/api/tasks/`、`/api/locale`、`api('user/...')`；首页/内容/恢复/存储等大量子调用未在静态字符串里完整枚举 |

> 这些路径是按 JS 字符串模板还原的，参数名/完整方法（GET/POST/PUT）与响应 schema **未验证**；不要据此当成稳定接口承诺。后端可能还有更多路由（例如备份开始/取消/恢复提交/存储位置切换等），但从二进制字符串无法完整证明。

### 5.4 鉴权模型（观察）

- **身份归 fnOS 网关所有**：二进制注释 “The gateway owns identity. No user or role claims are sent by ordinary APIs.”；同时存在 `X-Trim-User` 字符串（网关传入的用户标识）与 `X-Xiaoniu-Request: 1`（普通 API 自定义请求头）、`X-CSRF-Token`（非 GET 时发送，cookie/session 绑定）、`X-Xiaoniu-Backup-Unlock`（加密备份内容访问令牌）。生产模式要求 `TRIM_API_TOKEN`（OpenAPI socket 的令牌）——它由 fnOS 环境注入，不随包提供，用户也不能自行生成。
- 权限：`config/resource` 只请求 `trim.file.userAccess/sharedAccess/userAcl`；应用运行用户加入 `TrimApiUsers`，通过 fnOS OpenAPI 解析用户可访问的备份根目录/文件授权（`authorized-roots`、`trim.file.checkUserACL`）。这说明备份位置、目录选择、权限模型均建立在 fnOS 文件服务上。
- **没有独立账号体系/API token**：没有面向第三方的 OAuth/Bearer 公网 API；不做本地账号密码登录；`admin/*` 的权限也由 fnOS 网关身份和 fnOS 用户授权决定（`admin-assignment` 源文件提示管理员分配，但具体规则未验证）。
- **对我们 Go 后端的影响**：若想把 xiaoniu-server 当后端，让我们的 Windows/Web 前端直连，需要：① 打通它接受的 Unix socket/HTTP 入口与身份头；② 取得/模拟 `TRIM_API_TOKEN` + fnOS OpenAPI socket 会话；③ 模拟 fnOS 网关 `X-Trim-User`/CSRF/Cookie 语义。这三项都是私有且无文档的，**没有稳定接口保障**；在非 fnOS 主机上生产模式直接不可用。开发模式只能测试身份，不是产品方案。即使只做 fnOS 内嵌，我们的 Go 后端也只是“反代到 fnOS 网关”的外围壳，不能把 Apple 能力带到 Windows 桌面。

---

## 6. 数据/文件“至少需要哪些”

若在 fnOS 上按原样安装，从脚本、配置和字符串可见的必需项：

| 类别 | 位置/内容 | 证据 |
|---|---|---|
| 安装目录 | `/var/apps/te-xiaoniu-iphone-backup/target`（`APP_DIR`），其下 `runtime/{bin,lib,rsd}`、`server/`、`scripts/`、`cmd/`（`/var/apps/<id>/cmd`） | `scripts/mux-service` 的 `APP_ID`、`APP_DIR`、`GUARD`、`CONFLICT` 路径；`cmd/*` 引用 `/var/apps/$APP_ID/...` |
| 数据目录 | `/var/apps/te-xiaoniu-iphone-backup/var`（`DATA_DIR`）：`run/`（0700，含 `usbmuxd.sock` 0600、`mux-managed.pid`、`lifecycle.lock`、`mux-service.lock`）、`pairing/`（0700，配对记录/信任材料）、`log/usbmuxd.log`、`log/` | `mux-service` 的 `RUN=$DATA_DIR/run`、`PAIR=$DATA_DIR/pairing`、`PID=$RUN/mux-managed.pid` |
| 备份仓库/版本 | 备份目录（用户选择的存储位置/账号默认目录）；`restic` repository（隐藏目录）、恢复材料、已登记的版本、内容索引；任务历史/设置等 SQLite 文件（如 `task-history.db`，字符串 `task-history.db`、`settings.update`） | 前端文案“copy the entire folder including the hidden repository”“Recovery material is saved in the backup folder”；RELEASE `storageFormat=directory-v1`；ELF 字符串 `task-history.db`、`repository.maintenance`、`copy_publishing` 等 |
| 标准 Apple 备份目录 | 由 `idevicebackup2` 在备份工作区生成/更新：`Manifest.db`（SQLite）、`Manifest.plist`、`Info.plist`、`Status.plist`、`Manifest.mbdx`、数据文件（标准 Hashed 文件树等） | `idevicebackup2` 二进制错误文本/帮助；`xiaoniu-server` 的 `Manifest.db`、`Info.plist`、`Status.plist`、`SnapshotState` 等字符串；SBOM 中 `idevicebackup2` 为源构建 |
| 系统集成 | 专用用户/组 `te-xiaoniu-iphone-backup`、组 `TrimApiUsers`；udev 规则 `72-te-xiaoniu-iphone-backup.rules`；fnOS OpenAPI socket + `TRIM_API_TOKEN` + 网关 `app.sock`；root 级生命周期目录/锁/状态；系统 python3、`avahi-browse` | `config/privilege`、`config/resource`、`integration/*.rules`、`mux-service`、二进制 production 报错文案 |
| 运行时依赖（包内自带） | `runtime/lib/*.so*`、`runtime/bin/*`、`runtime/rsd`（Python+94 wheels）、`server/bwrap`+`libcap`、`restic` | §2 表 |

**“只拷数据目录就能迁移吗？”** 前端/二进制文案自称：备份目录含隐藏 repository 与恢复材料，整目录复制后可登记/修复本地索引；但配对记录（`var/pairing`）与 `/var/apps` 状态、fnOS 账号授权**不在备份目录里**，换机/重装后手机端信任与 pairing 需重新处理。解锁加密备份还需要备份密码；restic repository 本身也可能设有密钥/恢复材料（文案：恢复材料保存在备份文件夹，拷贝整个文件夹迁移）。这些行为**未实测**。

**哪些是可复用的“接口/数据产物”**

- **正向**：备份产物是标准 Apple 备份目录 + restic 仓库，格式本身有公开资料（Apple 备份结构、restic 仓库格式），**数据可迁移、可被其它工具读取**；不必被 xiaoniu 的前端或服务锁定。若我们自己实现，沿用“标准备份目录 + restic”可复用已有数据/生态。
- **私有**：管理 API（`./api/*`）、fnOS 鉴权、`app.sock`、内部 SQLite 任务/设置 schema、内容解锁 token 均未文档化，**不是可对外承诺的接口**；只可作逆向参考，且受无许可/闭源限制。

---

## 7. 嵌入/落地选项（面向我们的 Windows/Go 桌面 + Linux Web）

> 我们的现状（`README.md`、`Dockerfile`、`docker-compose.yml`）：Windows 桌面版 = Go 后端 + Python 协议适配 + 自研 WebView2 壳，支持小米协议/SMB 等；Linux/Docker 版当前只提供重设计的管理页面与基础 API，不含手机备份运行时；仓库现有的 `docker-compose.yml` 是 `127.0.0.1:8080` 回环映射、只读 rootfs、`no-new-privileges`，没有 USB/特权/主机网络。Apple 支持相当于在现有 Xiaomi/Harmony 之外新增一个平台后端，需要新的设备发现、配对、备份引擎、存储/浏览、恢复与 UI。

### A. 作为独立 Linux 服务部署，我们的 Go 后端/UI 代理

**A1. 目标 NAS 就是 fnOS x86（最省事的现实选项）**
- 做法：在 fnOS 应用中心/手动安装该 FPK（按 fnOS 机制信任并签名验证），由 fnOS 桌面打开其 microApp iframe；或在我们 UI 里对一个外部链接/可选 iframe 做跳转（仅当宿主是 fnOS 网关能嵌入时）。用户手机插在 **NAS 的 USB 口**或与 NAS 同一 LAN（Wi-Fi 场景）；Windows 端只作为管理页入口，实际备份跑在 NAS 上。
- 前置条件：fnOS ≥ manifest 要求（`os_min_version 1.2.0401`）、x86_64、可授权 udev/root 生命周期；NAS 有 USB 口且能供电/识别手机；FUSE/内核支持 user namespaces 与 seccomp；avahi 已安装；用户接受“数据经过第三方闭源应用”；建议只在可信 LAN、备份不映射公网。
- 工作量：**1–3 天**做安装验证/链接。若要在我们自己的 UI 内展示其备份列表/发起任务，需接它 `./api/*`；但它只接受 fnOS 网关会话/Unix socket，私有且未文档化，需和 fnOS 网关/reverse proxy 联合调试 → **2–4 周起**，且升级易碎。
- 风险：供应链/许可/隐私高；版本/API 无保障；只能覆盖 fnOS NAS 用户，不满足“Windows 原生桌面也能用 Apple 备份”的产品目标；不能把该包放进我们的 Windows 安装包/容器镜像。

**A2. 通用 Linux 主机/容器内跑这个 FPK**
- 它**不是**通用容器：没有 Dockerfile/入口；服务生产模式必须 fnOS 网关鉴权；生命周期路径写死 `/var/apps/<id>/...`、root 用户/组/udev；运行还需 `system python3`、`avahi-browse`、userns/bwrap。把 fnOS 特有部分剥离或自造鉴权属于**改造闭源二进制**（无源码、无许可），不可行也不可取。
- 若只是技术 spike：可在专用实验 Linux 主机上尝试 `--mode development --allowed-origin …`，但官方开发模式用测试身份且设备/备份是真实后端；**未验证**其能否不依赖 fnOS 平台代码正常启动，不应作产品承诺。
- 容器要接手机还缺：`--device /dev/bus/usb`（或 usbip）与 udev 事件、可能 host network（mDNS/RSD）、seccomp/userns 放行、root 生命周期，均与我们当前 `read_only`、`no-new-privileges`、回环端口的安全基线冲突。预计 **2–5 周起**探索且高风险，不建议。

**A3. “在同一台 Windows 上让容器/WSL 当 Apple 引擎，UI 走本地代理”**
- 见 B；网络与 USB 转发比 NAS 场景更难，不推荐。

### B. 把 `xiaoniu-server` 放进我们的 Windows 应用 / WSL2

- **原生 Windows：不可行（as-is）**。
  - `xiaoniu-server`/`engine-sandbox` 是 `GOOS=linux GOARCH=amd64` 静态 ELF；`idevicebackup2`/`usbmuxd`/`restic` 全是 ELF；没有 Windows PE 服务端；动态库/`bwrap`/libcap 依赖 Linux 加载器与内核特性（namespaces、udev、`/proc`、PID fd、flock）。Windows 不能加载 ELF 或这些 syscall。
  - 即使假设能拿到源码重编 Windows 版（实际未提供），生产鉴权依赖 fnOS `TRIM_API_TOKEN`/OpenAPI/`app.sock`/`trim.file.*` 与文件选择 App Bridge，Windows 上没有这些；usbmuxd 需要 Windows USB 驱动/设备访问；`bwrap` 无对应实现。所以不是“换个 GOOS 重编”那么简单。
  - 包内只有 4 个 `wintun.dll`（PyAV/tun 依赖的跨平台资源），不是可运行的服务端，不能据此认为有 Windows 支持。
- **WSL2：技术上可实验，产品化不推荐**。
  - 需 Windows 11 + WSL2 发行版（如 Ubuntu 24.04，glibc≥2.36 兼容；需验证 arm64 主机完全不支持该包）。在 WSL 里安装/运行 Linux 二进制。
  - **USB**：WSL2 默认看不到 USB；需要安装 `usbipd-win`（管理员权限）并在每次插拔后 `usbipd bind/attach` 把 Apple 设备绑进 WSL；首次信任/解锁、进程重启、睡眠后需重新 attach，用户需理解“设备重新枚举”。这会是主要支持成本。
  - **Wi-Fi/mDNS**：WSL2 默认 NAT 网络看不到 LAN 的 mDNS（需要 Windows 11 mirred networking/`networkingMode=mirrored` 或手工网络配置）；RSD 隧道需要 root/net admin/tun。
  - **fnOS 鉴权**：WSL 里没有 fnOS 网关/OpenAPI；只能尝试 `--mode development`（未验证、测试身份、非产品）或重写鉴权。WSL 里还需把开发模式 UI 的 origin 白名单等调通，且它是 fnOS iframe 设计，不能直接嵌进我们的 WebView2。
  - 还需在 Windows 端安装一个完整 Linux userland + 跨系统管理进程/端口/文件路径映射；安装包体积与故障面显著增加。**2–5 天**只能验证“能否启动/识别设备”，产品化 **6–10 周+**且体验/维护差。
- 结论：B 不是“嵌入”，只是把 Linux 依赖外包给 WSL；我们不建议把它作为 Apple 备份产品路线。

### C. 复用开源引擎，自建 Windows/Linux 原生后端（推荐方向）

**C0. 产品形态建议**：在现有 Go 后端增加 `apple` 适配层（设备列表/配对/备份任务/历史/浏览/恢复），UI 用我们自己的多端页面组件；引擎可以是 Go 直接调用子进程/库，而不是内嵌 xiaoniu 的二进制。数据采用标准 Apple 备份目录；快照/去重可用 restic（BSD-2，独立可执行或移入受控存储层）或我们已有存储。第一版先做 USB + 非加密/加密备份 + 列表/删除/历史 + 恢复；内容浏览（`Manifest.db`/plist 读取、加密解锁）作为第二阶段；Wi-Fi/RSD 作为后续独立里程碑。

**C1. 先做“PC 侧或 NAS 侧 Linux helper”，降低 Windows 驱动不确定性**
- 组成：受控 Linux 主机/服务器（或 WSL/容器，但需 USB 直通）→ 上游 `usbmuxd`/`libimobiledevice`（或自己编）→ `idevicebackup2`；我们的 Go 服务通过命令行/本地受控接口编排（类似该包的外部进程模式）；存储用 restic 快照/标准目录；UI 不变。
- 前置：udev 规则 + 专用用户（不要 root 跑全部业务）；libusb；glibc；avahi（Wi-Fi 发现，如做）；USB 直通或裸机 USB；若容器需 `--device`/udev 挂载/可能 host network，与现有 compose 加固冲突需单独部署。
- 优点：复用成熟的开源设备协议；先不碰 GPL-3.0 的 pymobiledevice3；风险低（上游合规、可审计）；可在 Linux NAS 上先验证能力，再决定 Windows 端。
- 工作量：PoC **3–5 天**（上游工具安装、备份/恢复真机验证）；产品化 **2–4 周**（任务队列、进度、取消、错误映射、存储/历史、安全加固）；内容浏览另 **3–6 周**。
- 风险：LGPL/GPL 合规（动态链接与工具 GPL 源码/声明义务）；Apple 备份加密/密码/信任 UX；真机兼容矩阵（iOS 版本、USB-C、首次信任、备份大小/性能）；USB 直通到服务器仍是部署门槛。

**C2. Windows 原生后端（最终形态，但需要真机 PoC 才可承诺）**
- 可选路径：
  1. **libimobiledevice Windows 构建**：使用 MSYS2/MinGW 的 `libimobiledevice`/`libusb`/`usbmuxd` 或成熟 Windows 发行版；需要 Windows 上可用的 USB 驱动/服务（WinUSB/libusbK 类驱动或 Apple 驱动生态）与 usbmux 守护进程。优点是开源可审计；缺点是驱动安装（管理员/签名）、可能与 Apple 官方驱动冲突、Wi-Fi/RSD 支持弱、需要自己维护构建与升级。**未验证**本包涉及的这些私有补丁在 Windows 上游构建中是否存在对应能力（如任务事件/快照写入/进度）；没有源码也无法照搬。
  2. **依赖用户已安装的 Apple Mobile Device Support（iTunes/Apple Devices）**：它提供 Apple USB 驱动与后台服务（AMDS）；部分 libimobiledevice Windows 构建可通过它/usbmux 通信。但 `idevicebackup2` 的 mobilebackup2 能力能否只依赖 AMDS 稳定工作、不同 Windows/iTunes 版本兼容性、是否受 Apple 许可约束，都**未验证**；且 Apple 组件不可随包分发，产品只能把“已安装 Apple 软件”作为前置，体验/支持成本高。没有公开、受支持的第三方备份 API 可依赖。
  3. **pymobiledevice3（GPL-3.0）**：Python 生态支持面广（含较新 iOS 的 RSD 等），但 Windows 上通常也要 libusb 驱动/管理员/隧道，且 GPL-3.0 对闭源桌面产品不友好。若要考虑，必须法务评估并可能开源相关组件/提供源码，不适合直接打包进我们的闭源 EXE。
- 推荐探针：在一台干净 Windows 11 x64（已装/未装 iTunes 两种状态）上做 **2–5 天** PoC：验证检测、配对、首次信任、USB 备份、加密备份、恢复；记录驱动/服务/权限依赖。若成功再按 **4–8 周+**投入原生适配；若 Wi-Fi 同步是硬需求，需额外评估 RSD/pymobiledevice3 或仅把 Wi-Fi 留给 NAS/Linux 侧，Windows 先 USB。
- 工作量/风险：原生 USB MVP 规划 **4–8 周**（含驱动/打包/兼容性），Wi-Fi/新 iOS 再加 **4–8 周+**；**风险高**（Apple 驱动策略、iOS 升级、GPL/LGPL、真机矩阵）。因此我们建议先用 C1 验证价值，再决定是否重投 C2。

**C3. 采用现成开源 Apple 备份服务（如另行研究）+ 自研 UI**：如果社区有维护活跃、许可证清晰（最好 LGPL/BSD，不捆绑 GPL-3.0）的独立后端服务，可照 A 的“外部服务 + 私有适配层”方式纳入；当前分析未评估这类候选，不要把 xiaoniu 1.0.33 当推荐的那个服务。

### 7.1 路线对比（落地视角）

| 维度 | A1 fnOS 原样 | A2 通用 Linux/容器 | B WSL2/Windows | C1 Linux helper | C2 Windows 原生 |
|---|---|---|---|---|---|
| 直接复用闭源包 | 是 | 否（需改造/自造鉴权） | 否（最多 dev 模式） | 否（用上游开源） | 否（用上游/Apple） |
| 我们自己的 UI 集成 | iframe/外链简单；进自有 UI 难 | 难 | 难 | 容易（HTTP/命令行接口由我们定） | 容易 |
| USB 在哪里 | NAS | 容器宿主机 | Windows→WSL 需 usbipd attach | 裸机/Linux USB 直通 | Windows 本地 |
| Wi-Fi 同步 | 可能有（avahi+RSD）但未验证 | 更难 | 很难 | Linux 可做，另立里程碑 | 最难/未验证 |
| 许可 | 需接受闭源+第三方/GPL 源码缺口 | 同 A1 + 改造风险 | 同 A1 | 可评估 LGPL/BSD 上游；pymobiledevice3 GPL 慎用 | 同 C1 + Apple 组件不可分发 |
| 用户价值 | 仅 fnOS NAS 用户 | 低 | 低 | 覆盖 NAS/Linux 侧，作为验证 | 覆盖 Windows 桌面，最终目标 |
| 主要风险 | 供应链/许可/锁 fnOS | 高改造成本、私有鉴权 | USB/网络/体验/鉴权 | 驱动、兼容、开源合规 | 驱动/Apple 政策/GPL/维护成本 |

---

## 8. 可执行建议（按优先级）

1. **短期（本周期内）**：不要把 1.0.33 纳入我们的构建/发布物，也不要执行其脚本。把本包定位为“fnOS 上的第三方参考实现”。如果产品必须马上给 fnOS 用户一个 Apple 备份入口，可让用户自行在 fnOS 应用中心安装，我们只做外部链接/文档说明（不内嵌、不再分发、不接私有 API 承诺）。
2. **做一次 3–5 天的技术探针（与包无关）**：在一台真实 iPhone + Linux（或 NAS）上，用官方上游 `usbmuxd`/`libimobiledevice` + `idevicebackup2` 验证：USB 发现/信任、首次全量备份、二次增量、费用/时长、备份加密与密码、恢复到手机、查看 `Manifest.db`。这是判断 Apple 备份可行性与性能的**最低成本验证**，也能确认“标准备份目录 + 自有存储”的产品假设是否正确。输出记录与测试矩阵加入 `work/` 文档。
3. **Windows 探针并行（2–5 天）**：在干净 Win11 上分别测试“不装/已装 Apple Devices/iTunes”两种前置，尝试一个可信的 libimobiledevice Windows 发行版完成检测/配对/备份；评估 WinUSB/libusbK 驱动与 Apple 服务冲突、是否需要管理员。**未通过真机 PoC 前不要把 C2 写进对用户的承诺**；在 UI 上诚实标注“USB 实验性/需安装 Apple 驱动”。
4. **若探针通过：按 C1→C2 分阶段投入**：
   - 阶段 1（Linux helper，2–4 周）：自有 Apple 适配层 + 标准备份目录存储 + 历史/恢复 + USB；Wi-Fi 仅当有真实需求再开；与现有 Go 后端用清晰的任务/设备接口解耦，便于以后替换 Windows 引擎。
   - 阶段 2（2–4 周）：Windows 原生 USB 引擎/打包/驱动引导；优先复用上游 LGPL/BSD 代码并保留许可证；**避免**闭源内嵌 GPL-3.0 的 pymobiledevice3；如必须支持新 iOS Wi-Fi/RSD，单独立项做许可与架构评审。
   - 阶段 3（3–6 周）：内容浏览/单文件导出/加密解锁；先做 `Manifest.db`+plist 的通用读取，不追求一次性覆盖这包的全部类别；UI 用现有重设计组件体系新增 Apple 页签（设备、备份、历史、浏览、恢复）。
5. **若发现必须依赖 Apple Mobile Device Support 的封闭驱动且无法合规分发**：产品上把 Apple 备份定位为 **NAS/Linux 侧可选服务**（C1）或“需用户自备 Apple 软件+驱动”的 Windows 高级模式，并在 UI/文档清楚说明前置；不要暗示开箱即用。
6. **任何接触 1.0.33 更深层（逆向 API/解包 UI）的尝试**：先过法务/开源合规与安全评审；至少做隔离测试机、非生产数据、非 root 用户、断网，静态检查不能替代审计；不要把它装在存有真实未加密备份的机器上做试验。

---

## 9. 证据与可复现的静态检查

写入的只读分析脚本（**只解析文件字节，不执行包内代码**）：

- [elf_facts.py](apple-analysis-tools/elf_facts.py)：遍历 `work/apple-ref-app`，识别 265 个 ELF；解析 ELF64 头、程序头（PT_LOAD/PT_INTERP/PT_DYNAMIC）、DT_STRTAB 映射、DT_NEEDED/DT_RPATH、`.comment`、`.go.buildinfo`（Go 版本/依赖）与 GLIBC 版本字符串；写出 [elf-facts.json](apple-analysis-tools/elf-facts.json)（逐文件）与 [elf-facts.txt](apple-analysis-tools/elf-facts.txt)（汇总输出）。
- [server_strings.py](apple-analysis-tools/server_strings.py) → [server-facts.json](apple-analysis-tools/server-facts.json)：从 `xiaoniu-server` 提取 API 字面量、fnOS 引用、内嵌前端线索等。
- [server_strings2.py](apple-analysis-tools/server_strings2.py) → [server-facts2.txt](apple-analysis-tools/server-facts2.txt)：针对 `--mode`、`--allowed-origin`、`TRIM_API_TOKEN`、`app.sock`、`/app-auth/*`、`api('…')` 调用等做上下文取证。
- 其它一次性只读检查（未全部保存成脚本）：ZIP/tar 成员与解出目录对比、SHA-256 全量验证、`META-INF/checksums.json` 校验、重复 tar 成员哈希对比、`runtime.lock.json`/`NATIVE-SBOM.json`/`FYGO_RUNTIME_INFO`/`RELEASE.json`/`BUILD-INFO.json` 的 JSON 解析、许可证文本头部识别。

关键实测数字汇总：

- ELF：**265/265 x86-64**；类型 DYN 260 / EXEC 5；带 `PT_INTERP` 的 8 个均为 `/lib64/ld-linux-x86-64.so.2`（`idevice_id`、`idevicebackup2`、`ideviceinfo`、`idevicepair`、`xiaoniu-usbmuxd`、`runtime/rsd/bin/python3`、`bwrap`、`libcap.so.2`）；其余 257 个为静态可执行或共享库。RELEASE `ELFCount` 与本扫描一致。
- `xiaoniu-server` buildinfo：Go 1.26.4；`GOOS=linux GOARCH=amd64 CGO_ENABLED=0`；入口 `xiaoniu/cmd/server`；9 个 dep 行。
- `engine-sandbox` buildinfo：Go 1.26.4；`GOOS=linux GOARCH=amd64 CGO_ENABLED=0`；入口 `xiaoniu/cmd/engine-sandbox`。
- `restic`：`.go.buildinfo` 存在，Go 1.24.1；静态 ET_EXEC。
- 原生备份工具：`idevicebackup2` 依赖 `libc.so.6`、`libimobiledevice-1.0.so.6`、`libimobiledevice-glue-1.0.so.0`、`libplist-2.0.so.4`、`libpthread.so.0`；`idevicepair` 另依赖 `libcrypto.so.3`、`libusbmuxd-2.0.so.7`；这些 .so 均在 `runtime/lib`。
- 哈希：ZIP `C7F642…5033`；`app.tgz` `ABB383…AAEE`；FPK 内部 `checksums.json` 30/30；`APP/SHA256SUMS` 11,436/11,436；`app.tgz` 12,994 tar 成员（11,439 文件含 2 重复 + 1,555 目录）；解出 11,437 文件/339,671,483 B。
- 版本：ZIP 文件名 `1.0` vs manifest/RELEASE `1.0.33`；`assetVersion = 1.0.33-20261204-usb-rule-compat-1`。
- 未验证/限制：未运行任何包内代码；未验证 FPK 证书信任链与签名有效性；未做动态恶意行为/漏洞扫描；未在真机/真 fnOS 上验证。所有推断章节已标注 `[推断]`/`[未验证]`。

### 参考读取位置

- 包身份：[manifest](apple-ref/te-xiaoniu-iphone-backup-1.0.33-tpk/manifest)、[RELEASE.json](apple-ref-app/RELEASE.json)、[BUILD-INFO.json](apple-ref-app/BUILD-INFO.json)、[FPK checksums.json](apple-ref/te-xiaoniu-iphone-backup-1.0.33-tpk/META-INF/checksums.json)、[signature.json](apple-ref/te-xiaoniu-iphone-backup-1.0.33-tpk/META-INF/signature.json)
- 平台/生命周期：[scripts/mux-service](apple-ref-app/scripts/mux-service)、[config/privilege](apple-ref-app/config/privilege)、[config/resource](apple-ref-app/config/resource)、[integration/72-…rules](apple-ref-app/integration/72-te-xiaoniu-iphone-backup.rules)、[ui/config](apple-ref-app/ui/config)、[NAMESPACE-RUNTIME.json](apple-ref-app/server/NAMESPACE-RUNTIME.json)
- 运行时：[FYGO_RUNTIME_INFO](apple-ref-app/runtime/FYGO_RUNTIME_INFO)、[NATIVE-SBOM.json](apple-ref-app/runtime/NATIVE-SBOM.json)、[runtime/rsd/runtime.lock.json](apple-ref-app/runtime/rsd/runtime.lock.json)、[runtime/rsd/licenses/RELEASE-RUNTIME.txt](apple-ref-app/runtime/rsd/licenses/RELEASE-RUNTIME.txt)
- 许可：[licenses/GO-DEPENDENCIES.json](apple-ref-app/licenses/GO-DEPENDENCIES.json)、[runtime/licenses/XIAONIU-SCOPED-NETWORK.txt](apple-ref-app/runtime/licenses/XIAONIU-SCOPED-NETWORK.txt)、[runtime/licenses/](apple-ref-app/runtime/licenses/)、[licenses/](apple-ref-app/licenses/)
- 我们的产品现状：[README.md](../README.md)、[Dockerfile](../Dockerfile)、[docker-compose.yml](../docker-compose.yml)、[DEPLOY-LINUX-DOCKER.md](../DEPLOY-LINUX-DOCKER.md)、[THIRD-PARTY-NOTICES.md](../THIRD-PARTY-NOTICES.md)
