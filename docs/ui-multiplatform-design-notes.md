# 澎湃备份 · 多端备份工作台：UI 原型说明

> 状态：**设计原型已完成**；root 已用 Edge Chromium 无头模式对最终版本截取
> overview/apple/harmony/devices 四个视图（见 assets/design-multiplatform-*.png）。
> 交付页面：[design/multiplatform-backup.html](../design/multiplatform-backup.html)（单文件，内联 CSS/JS/SVG，离线直接打开）。
> 范围：本次只新增 `design/multiplatform-backup.html` 与本说明；未改 `src/ui/README`，未改任何现有前后端代码，未接入真实设备。

## 1. 设计主张

- **从「小米备份工具」升级为「多端本地备份中枢」**：保留原版的深墨绿侧栏、暖奶油底、白色圆角卡片、珊瑚色点缀和自绘云朵上传标志，但把顶级信息架构改成三平台一等公民。
- **诚实优先于好看**：每个平台都明确展示成熟度，不把规划能力包装成已上线功能。
  - 小米 = **已支持**（沿用现有备份/恢复能力）
  - Apple = **规划中 / 准备接入**（页面展示的是未来体验预览）
  - 鸿蒙 = **待接入 / 可行性评估**（先文件导入，系统全量备份需评估）
- **演示数据全程可辨识**：概览卡片区有「演示数据」标签，Apple 时间线与 Harmony 记录带「演示 / 规划预览」，底部固定声明「演示数据 · 不连接真实设备 · 界面设计原型，不代表已上线功能」。
- **一屏读懂，下一步明确**：每个状态都配一个主动作（查看接入步骤 / 查看设备 / 评估接入路径），避免只有状态没有出路。
- **品牌与合规**：不使用 Apple、小米、华为的商标图形或厂商字体。平台徽标为自绘圆角字块：珊瑚色 `A`、琥珀色 `米`、翡翠色 `鸿`；文案可以出现 Apple / iPhone / 小米 / 鸿蒙等平台名称。配色沿用仓库 `src/web/app.css` 里的设计令牌并降低饱和度、提高留白。

## 2. 信息架构与原型范围

| 侧栏分组 | 导航项 | 原型中的行为 |
|---|---|---|
| 工作台 | 多端概览 | ✅ `#overview`，完整实现（首屏） |
| 设备与备份 | 全部设备 | ✅ `#devices`，完整实现（筛选 + 设备抽屉 + 接入入口） |
| 设备与备份 | 小米备份 | 占位提示 toast；沿用现有已支持流程，本次不重做 |
| 设备与备份 | Apple 备份（规划） | ✅ `#apple`，完整实现（三步接入演示 + 时间线 + 加密/存储预览） |
| 设备与备份 | 鸿蒙接入（评估） | ✅ `#harmony`，完整实现（双路径 + 可行性弹窗 + 三平台对照） |
| 设备与备份 | 备份记录 / 文件与恢复 | 占位提示 toast |
| 策略与自动化 | 保留策略 / 定时任务 | 占位提示 toast |
| 连接与集成 | 存储位置 / 协议与连接 / 云与设置 | 占位提示 toast |
| 侧栏底部 | 运行日志 / 帮助与反馈 | 占位提示 toast |
| 侧栏底部 | 本地服务在线 `v1.45` | 静态演示状态 |

技术路由：`location.hash` 的四态 `#overview`、`#devices`、`#apple`、`#harmony`，支持刷新、深链和浏览器前进/后退；切页回顶部并更新标题与 `aria-current`。

## 3. 页面与交互说明

### 3.1 多端概览（默认视图）

- **Hero**：`一台 NAS，守护每一台手机。` 深墨绿→翡翠渐变；右侧是「多端星系」：中央为原创澎湃标志，三枚平台状态胶囊围绕（iPhone 待接入 / Xiaomi 在线 / Mate 70 评估中），配同心环与虚线连接；两枚 CTA：`＋ 接入新设备`（打开平台选择弹窗）、`查看接入路线`（进入鸿蒙评估页看推进顺序）。窄屏（≤1120）隐藏右侧插画，只保留文案。
- **平台筛选**：`我的设备 3 台` 分段控件（全部 / Apple / 小米 / 鸿蒙），带每平台设备数；筛选同时作用于设备卡与「最近备份」列表；设备数更新为 `显示 n / 3 台`。
- **三张设备卡**（`data-platform` 属性齐全）：共用结构（徽标 + 名称/平台副标题 + 状态胶囊 + 两列关键数据 + 说明条 + 底栏主动作），差异化状态：
  | 平台 | 设备 | 状态胶囊 | 关键数据 | 说明条 | 底栏动作 |
  |---|---|---|---|---|---|
  | Apple | iPhone 16 Pro | 准备接入（琥珀） | 上次备份尚无记录 / 已用空间 — | USB 首次完整 → Wi‑Fi 增量（规划中） | 新设备 · 等待接入 → 查看接入步骤（去 `#apple`） |
  | 小米 | Xiaomi 15 Ultra | 在线 · 已备份（绿） | 12-24 02:10 / 246.8 GB | 最近一次增量 2.6 GB · 演示数据 | 已守护 246.8 GB 数据 → 查看设备（开抽屉） |
  | 鸿蒙 | 华为 Mate 70 | 待接入（中性） | 尚无记录 / 可导入内容约 42 GB | MTP / HDC 文件导入先行 · 全量备份需评估 | 建议路径：照片与文件导入 → 评估接入路径（去 `#harmony`） |
- **最近备份**：4 行演示记录（Apple 首次完整 186.4 GB 规划预览；小米增量 2.6 GB 已完成；小米完整 244.2 GB 已完成；鸿蒙照片导入 18.6 GB 需评估）。Apple 与鸿蒙行带「演示」小标，脚注说明「规划预览」并非真实备份结果。
- **NAS 存储**：环形图（38% 已使用）+ 图例（小米备份 246.8 GB / 其他数据 1.27 TB / 可用 2.48 TB）；底部「自动备份」switch（小米 15 Ultra · 每日 02:10，演示）。切换只改 `aria-checked` 并 toast，不落盘。
- **平台卡片响应式**：1440 三列；视口 861–1179 时改为「两列卡片 + 虚线接入磁贴」（避免 1024 宽度下设备名称被状态胶囊挤压）；≤860 单列；概览与全部设备网格同步。

### 3.2 全部设备（`#devices`）

- 顶部「按平台筛选」分段控件 + 右侧 `显示 n / 3 台`；复用同一份设备卡数据（JS 一处渲染两处）。
- `接入新设备` 磁贴（窄桌面/平板 2 列布局出现）与底部 `接入另一台设备` 条（宽屏/手机出现）互斥，避免重复。
- 底部三枚平台就绪度提示（小米已支持 / Apple 规划接入 / 鸿蒙分阶段评估）+ 演示声明。

### 3.3 Apple 备份（`#apple`，规划接入）

- **横幅**：规划接入眉题 + 标题 `把 iPhone 的备份，带进同一个 NAS。` 右侧模式图 `USB 首次完整 → Wi‑Fi 增量`（≤1240 隐藏模式图）；标签：`组件未连接`、`原型 · 规划中`、`演示数据`。
- **接入三步走**（可点击步骤回看，或使用上一步/下一步）：
  1. 信任此电脑（USB 连接并授权）
  2. 选择存储位置（NAS 目录与保留策略）
  3. 开始首次备份（USB 完整备份 · 待接入）
  - 头部显示 `步骤 n / 3`；已完成为对勾，当前步为珊瑚描边；底部详情条随步骤切换；第 3 步的主按钮变为禁用态 `开始首次备份（待接入）`；第 2→3 步时 toast 提示「需本地备份组件就绪后才能继续」；有「重置演示」。此组件**不写入真实配置**。
- **备份记录（演示 · 未来预览）**：时间线三条（首次完整 186.4 GB/USB-C；增量 2.3 GB/Wi‑Fi；增量 1.1 GB/Wi‑Fi），每条状态为 `规划预览`。脚注说明接入后点击可看文件明细、校验状态与恢复入口（当前为占位）。
- **加密与存储预览**：`加密本地备份` switch（默认开，仅交互演示）；目标存储位置 `书房 NAS › backups › apple › iphone-16-pro`；首次完整备份预计占用 `186.4 GB / 512 GB` 进度条（演示）。
- **接入前需补齐** 条：本地 USB 备份组件（待部署）、加密备份格式（待设计）、增量索引（待设计）、恢复闭环验证（待验证）。
- 免责声明：Apple 备份目前为规划能力，尚未接入；本页全部内容为体验预览。

### 3.4 鸿蒙接入（`#harmony`，可行性评估）

- **横幅**：`先接住照片与文件，再评估系统全量备份。` 右侧阶段条 `01 照片与文件导入（先行）→ 02 系统全量备份（需验证）`（≤1240 隐藏）；标签：可行性评估 / 分阶段接入 / 能力待验证。
- **路径 A · 照片与文件导入（建议先做，低风险）**：MTP / HDC 读取用户可见目录（DCIM、Pictures、Download 与用户自选文件夹）；说明用户价值与「待验证：HDC / MTP 在本机与目标系统版本的可用性」；按钮 `查看导入流程` 打开四步流程弹窗。
- **路径 B · 系统全量备份（需评估，中高不确定性）**：强调依赖 HDC 深度能力与系统授权；明确三条待验证问题；按钮 `查看可行性评估` 打开四问评估弹窗。
- **三平台能力对照**：设备备份接入 / 照片与文件导入 / 系统全量备份 / 恢复与导出 / 当前阶段 × 小米、Apple、鸿蒙；状态以颜色圆点 + 文案区分。表下方给出建议推进顺序（小米巩固入口 → Apple 补齐组件与格式 → 鸿蒙文件导入先行），并声明为概念性梳理、以工程验证为准。
- **两个弹窗**：
  - `鸿蒙文件导入流程`：1 连接与授权（待验证）→ 2 选择导入范围 → 3 预览与去重 → 4 导入与校验；每步为一段说明，不出现虚假进度或假按钮。
  - `系统全量备份 · 可行性评估`：HDC 可用性（待验证）、数据范围（待验证）、增量与性能（待评估）、恢复闭环（待验证）；建议先交付文件导入路径，四个问题有结论后再决定是否投入；`先看导入流程` 会在关闭当前弹窗后打开流程弹窗。

### 3.5 全局交互

- **接入新设备弹窗**（原生 `<dialog>`）：三平台选项，成熟度胶囊分别为 `规划中 / 已支持 / 评估中`；Apple → `#apple`；鸿蒙 → `#harmony`；小米 → `#devices`（筛选重置并 toast「已支持能力，本原型不发起真实备份」）。弹窗明确声明不会访问 USB/网络或发起真实备份。
- **设备抽屉**（右侧原生 `<dialog>`）：点设备标题、卡片空白处或小米卡片「查看设备」打开；展示平台、状态、设备信息行与说明；Apple/Harmony 的主按钮分别去对应页面；小米的主按钮为 `立即备份（演示）`，点击后关闭抽屉并提示「已模拟发起一次增量备份，不会写入任何数据」。
- **搜索**：顶栏搜索（`/` 聚焦）按设备名、平台中英文别名（苹果/小米/鸿蒙/Apple/iPhone 等）、备份类型、目录关键字即时过滤设备卡与最近备份；无结果展示空状态、清除筛选按钮；在 Apple/鸿蒙详情页输入搜索会自动切到「全部设备」；`Esc` 清除并失焦。搜索纯客户端、无网络。
- **Topbar**：刷新（图标旋转 650ms → toast「已刷新演示数据」）、通知（toast 说明未来汇总内容）、接入新设备。均无真实请求。
- **占位导航**：点击 toast `「xxx」为原型占位 · 当前可体验多端概览、全部设备、Apple 备份与鸿蒙接入。`；小米备份有单独说明。
- **可访问性**：语义化 `aside/nav/main/section/header`，跳转按钮为 `<button>`，切换 `aria-pressed`，当前步 `aria-current="step"`，当前导航 `aria-current="page"`，switch 用 `role="switch"` + `aria-checked`，图表有 `role="img"` + 文本标签，toast 用 `aria-live="polite"`，原生 dialog 自带焦点约束与 Esc 关闭，支持 `prefers-reduced-motion`。

## 4. 视觉语言

- **色板**（与现有 UI 同源）：`#0B1F1C` 墨绿、`#0F766E` 青绿、`#10B981` 翡翠、`#F9735B` 珊瑚、`#F6F3EA` 奶油底、`#FFFFFF` 纸面；平台辅助色：Apple 珊瑚 `#E2684F`、小米琥珀 `#DE8C22`、鸿蒙翡翠 `#0E8A75`。Apple、小米、鸿蒙仅用于徽标/细线/轻量色块，不把页面染成三种高饱和色。
- **字体**：不加载外部字体；`"Segoe UI Variable Text", "Segoe UI", "Microsoft YaHei UI", "Microsoft YaHei", "PingFang SC", "Noto Sans SC", system-ui`；等宽仅用于版本号与路径。数字全部 `font-variant-numeric: tabular-nums`。
- **结构**：252px（≤1180 时 222px）深色侧栏 + 暖奶油主区；Topbar 毛玻璃吸顶；24px 大圆角 Hero/横幅，20px 卡片，20px 卡片阴影较原版更轻、留白更多。
- **图标**：24 个自绘 Lucide 风格线性图标以 `<symbol>` 内联在 SVG sprite 中；品牌标志按 `assets/pengpai-mark.svg` 的原创「深青→翡翠圆角方块 + 白云 + 珊瑚上传箭头」重绘为精简 `<symbol id="pp-mark">`，用于侧栏与 Hero 中心。零位图、零外部资源。
- **动效**：仅保留页签淡入、Hero 平台胶囊 7.5s 缓慢浮动、在线圆点呼吸环、刷新旋转、toast 进出；卡片悬停上浮 3px；全部在 reduced-motion 下关闭。没有自动轮播、没有装饰性强渐变堆叠。
- **尺寸目标**：1440×960 首屏完整容纳 topbar + Hero + 筛选 + 三张设备卡 + 最近备份/存储 + 声明；1024 宽度通过断点仍保持三平台卡片可读、不横向溢出。

## 5. 状态与文案约定（后续接入时保持）

| 概念 | 展示文案 | 颜色 | 使用位置 |
|---|---|---|---|
| 已上线可用 | 已支持 / 在线 · 已备份 / 已完成 | 绿 | 小米相关、筛选与记录 |
| 计划中 / 未接入 | 规划中 / 准备接入 / 规划预览 / 待接入（Apple 场景） | 珊瑚或琥珀 | Apple 卡片、时间线、规划标签 |
| 待验证 | 需评估 / 评估中 / 待验证 / 待部署 / 待设计 | 琥珀或中性 | 鸿蒙路径、能力矩阵、Apple 依赖条 |
| 演示内容 | 演示 / 演示数据 / 原型演示 / 原型 · 规划中 | 虚线浅米标签或中性 | 所有非真实数据区 |

- 禁止把演示记录显示为「已完成」；Apple 时间线一律「规划预览」。
- 按钮若真实能力未实现，必须**禁用并标明待接入**（如开始首次备份），不留「点了没反应」的假可用按钮；探索性入口用弹窗展示「流程/问题」并提前声明「原型预览」。
- 所有会修改状态的控件（加密开关、自动备份开关）在原型中都只改 UI 状态 + toast 声明，不写存储。
- 能力矩阵中的「小米 · 系统全量备份 / 恢复与导出 = 已支持」是基于本次任务的平台定位与现有备份/恢复能力的**原型表述**；工程落地前请由后端/测试确认真实支持矩阵后再沿用。

## 6. 与现有后端对接的建议（本次均未实现）

### 6.1 路由映射

| 原型 hash | 建议的正式路由 | 主要数据 | 现状 |
|---|---|---|---|
| `#overview` | `/multiplatform`（或现有概览升级后的默认页） | 设备汇总、平台成熟度、最近备份、存储用量、自动策略 | 前端待接 |
| `#devices` | `/devices?platform=all|apple|xiaomi|harmony` | 设备列表 + 状态 | 前端待接 |
| `#apple` | `/backup/apple`（或 `/platforms/apple`） | 能力状态、接入引导、备份记录、加密/存储配置 | 能力规划中 |
| `#harmony` | `/backup/harmony`（或 `/platforms/harmony/evaluate`） | 路径状态、验证清单、导入任务预览 | 评估中 |
| 小米备份 | 现有小米备份页 | 现有接口 | 已支持，保持不动 |
| 占位项 | 现有备份记录 / 文件浏览 / 保留策略 / 存储位置等 | 现有或后续接口 | 本次未改 |

> 当前仓库 UI 在 `src/web/`（`index.html` / `app.js` / `app.css`）；接入时可把本原型里的多端概览作为默认工作台，其余既有页面沿用原路由，不要为本原型新建服务器。React/Vue 化或直接拆分到 `app.js` 由主程按现有架构决定。

### 6.2 平台能力抽象（建议）

后端或桌面壳新增只读能力清单，前端据此决定状态与按钮可用性，不把成熟度硬编码在模板里：

```json
{
  "platforms": [
    { "id": "xiaomi", "name": "小米", "maturity": "supported",
      "capabilities": { "deviceBackup": true, "fileImport": true, "restore": true } },
    { "id": "apple", "name": "Apple", "maturity": "planned",
      "capabilities": { "deviceBackup": false, "fileImport": false, "restore": false },
      "blockers": ["local_usb_backup_component", "encrypted_backup_format", "incremental_index", "restore_verification"] },
    { "id": "harmony", "name": "鸿蒙", "maturity": "evaluating",
      "capabilities": { "fileImport": false, "fullBackup": false, "restore": false },
      "phases": ["file_import", "full_backup"],
      "openQuestions": ["hdc_availability", "data_scope", "incremental_performance", "restore_loop"] }
  ]
}
```

建议的领域接口（命名可调整）：
- `GET /api/fleet/devices` → 统一设备视图：`{ id, platform, model, name, status, lastBackupAt, usedBytes, capabilities, maturity, demo? }`；状态枚举：`online|backed_up|pending_setup|needs_evaluation|offline`。
- `GET /api/fleet/overview` → `{ devices, recentBackups, storage, automation }`；可先用轮询，后续用现有任务事件/SSE 推送增量。
- `GET /api/platforms` → 上面的能力清单；`PATCH /api/automation/{id}` 仅在对应能力真实可用后开放。
- Apple 规划：本地组件就绪后，`POST /api/apple/onboarding/check`、`POST /api/apple/backups`（`mode: "usb_full" | "wifi_incremental"`）、`GET /api/apple/backups/{id}`、`POST /api/apple/restore/validate`。未就绪时相关端点应返回 `501` / `capability_unavailable`，前端继续显示规划态。
- 鸿蒙评估：`POST /api/harmony/import/preview`（只读扫描清单）、`POST /api/harmony/import/jobs`（仅在路径 A 验证通过后）、`GET /api/harmony/evaluation`（四问结论）；`full_backup` 在评估有结论前不提供写接口。
- 授权与安全：接入/备份/恢复等写操作需经过本地服务确认；原型里的所有按钮目前均为纯前端行为，没有任何 `fetch`。

### 6.3 接入步骤（建议顺序）

1. 后端先提供 `GET /api/platforms` 与 `GET /api/fleet/overview`，把概述卡片的 `demo` 字段接成真实数据；未接入的平台保持 `maturity` 与空状态。
2. 将设备卡/抽屉/最近备份改为接口驱动模板；按钮可见性由 `capabilities` 决定，`maturity` 决定胶囊颜色。
3. Apple：先按本仓库其他调研结论确认 USB 组件选型、加密格式、增量索引与恢复验证方案，再实现三步走真实状态机（`idle → trusted → location_selected → running → done/failed`），当前原型只演示前两步的界面 + 第三步的锁定态。
4. 鸿蒙：路径 A 先做只读预览（目录清单、去重预估），确认 MTP/HDC 可用性后再开写；路径 B 先回填四问评估结果，未通过时不出现在主导航可用动作里。
5. 复用现有令牌（`--ink/--teal/--cream/--coral`），移除原型里的「演示」标签与声明，仅在真实能力上线后替换状态；保留「规划中 / 需评估」的诚实标注风格。

## 7. 验证记录

已在本地执行（验证脚本为临时文件，交付前已删除）：

- **HTML 静态检查**：`html.parser` 完整解析，906 个标签、66 个 id、无重复 id、无未闭合/错配标签；无 `<img>` / `<iframe>`。
- **外部依赖检查**：无 `http(s)` 资源引用、无 `@import`、无 `@font-face`、无外链 CSS/JS/字体/图片；JS 中只有 SVG 命名空间 `http://www.w3.org/2000/svg`（非网络请求）。
- **CSS 语法**：`css-tree` 解析 496 条规则，**0 个解析错误**；余下 lexer 警告均为 `var()` 自定义属性无法静态匹配（非语法问题）。
- **JS 语法**：`node --check` 通过。
- **运行时冒烟（jsdom 31.3.0，原生 dialog API 做最小 polyfill）**：**24 个场景全部通过，0 个运行时错误**，覆盖：
  - 启动态（标题、3+3 张设备卡、4 条最近记录、2 个接入磁贴、空状态隐藏）
  - 平台筛选（Apple 1 张卡 + 1 条记录；小米 2 条记录；空结果显示空状态并隐藏磁贴）
  - 清除筛选、按「苹果 / xiaomi」等中英文别名搜索、搜索后数量统计正确（修复过一次重复计数：`显示 6 / 3` → `显示 3 / 3`）
  - 侧栏/CTA 路由与标题、副标题、`document.title`、`aria-current` 更新
  - Apple 三步：下一步、上一步、直接点步骤、第三步锁定、重置、toast
  - 加密开关 `aria-checked` 与 toast
  - 接入新设备弹窗 → Apple / 小米 / 鸿蒙三路跳转；鸿蒙评估弹窗 → 导入流程弹窗串联；Esc/关闭按钮/backdrop 关闭
  - 设备抽屉：Apple / 小米 / 鸿蒙数据、主按钮行为（小米仅 toast 模拟）、卡片空白处打开
  - 从详情页输入搜索自动切回全部设备并过滤、清除按钮、`/` 快捷键聚焦搜索
  - 刷新动画状态与 toast、占位导航 toast、`#harmony` 深链直接落在鸿蒙视图

### 尚未验证 / 需要 root 复核

- **未取得像素截图**：本子代理的沙箱禁止 Chrome/Edge 启动子进程（headless 启动报 crashpad / mojo `OpenProcess: 拒绝访问`，退出码异常；`--no-sandbox --single-process` 仍失败）；Cua 的 Chrome 应用授权在委派任务中不可用（`APP_APPROVAL_UNAVAILABLE`）。因此 **1440×960 与 1024 宽度的视觉稿、实际断点、字体回退、溢出/换行仍需 root 或用户用真实浏览器打开截图复核**。布局尺寸为按盒模型估算，已在 CSS 中预留 3 档栅格与 ≤1120 隐藏 Hero 插画、≤1240 隐藏横幅模式图、≤1180 紧凑侧栏、≤980 顶部横向导航、≤860 单列卡片等断点。
- 未在 Firefox / Safari 实测；页面使用原生 `<dialog>`、`showModal()`、`backdrop-filter` 与 CSS 自定义属性，面向现代桌面浏览器。
- 未连接后端/真实设备；所有业务数据、时间、容量均为演示。
- 需 root 重点看：
  1. `#overview` 1440×960 是否一屏（预计页面总高 ~955px）；CSS 动画入场结束后的首屏。
  2. 1024×768 / 1024×960 下两列卡片 + 接入磁贴、概览左下最近备份卡（时间列已隐藏）、存储卡图例是否溢出。
  3. 打开「接入新设备」、设备抽屉、Apple 第 3 步禁用态、鸿蒙两个弹窗的层级/留白。
  4. 如发现间距/字重/换行问题，直接在本文件 CSS 里调整；功能回归可用本说明第 7 节的 24 场景思路复测。

root 参考命令（其沙箱如允许浏览器启动）：

```powershell
$chrome = 'C:\Program Files\Google\Chrome\Application\chrome.exe'
$url = 'file:///E:/Workspace/MySpace/pengpai-backup/design/multiplatform-backup.html'
& $chrome --headless=new --disable-gpu --hide-scrollbars --user-data-dir="$env:TEMP\pp-chrome" `
  --window-size=1440,960 --virtual-time-budget=4000 --screenshot="E:\Workspace\MySpace\pengpai-backup\design\preview-1440-overview.png" "$url#overview"
# 其他状态：$url#apple / $url#harmony / $url#devices；1024 宽：--window-size=1024,768
```

## 8. 待确认 / 后续设计迭代

- 平台命名：界面采用「小米备份 / Apple 备份 / 鸿蒙接入」；若产品要统一为「小米 / Apple / 鸿蒙」或「HarmonyOS」，只需替换导航与标题文案。
- 小米在能力矩阵中的「系统全量备份 / 恢复与导出 = 已支持」需工程确认；如现有能力仅覆盖部分数据，应改为更细粒度行并调整状态。
- 概览上的备份记录、存储占用、自动备份开关是演示；正式版是否复用现有「备份记录」页和「存储位置」页的组件，需与主程对齐组件拆分方案。
- 鸿蒙路径 A 的「约 42 GB / 照片、视频、文档」只是说明信息层级的占位；正式接入时应显示真实扫描结果或「接入后扫描」。
- Apple 三步走的第 2 步（选择存储位置）目前只展示建议路径，真实接入时需与 NAS 目录选择/配额组件联动；第 3 步需要后端 job 状态（排队/进行中/失败/完成）再解锁。
- 如果后续需要多语言/暗色模式：当前颜色均为 CSS 变量、文案为直接中文，建议先抽文案表再做。

## 9. 文件与运行

- 交付：`design/multiplatform-backup.html`（约 130 KB，单文件；内联 CSS、原生 JS、SVG sprite；无网络请求、无外部字体/图片/脚本）。
- 说明：`work/ui-multiplatform-notes.md`（本文件）。
- 运行：双击 HTML 即可；或在浏览器地址后加 `#overview` / `#devices` / `#apple` / `#harmony` 直达视图。
- 键盘：`/` 聚焦搜索，`Esc` 清空搜索或关闭弹窗/抽屉；Tab 可操作所有按钮、步骤、开关与弹窗选项。
- 未改动：`src/ui/README`、现有 `src/web`、任何后端/协议/构建文件。`git status` 应只看到 `design/multiplatform-backup.html` 与 `work/ui-multiplatform-notes.md` 两个新增文件。
