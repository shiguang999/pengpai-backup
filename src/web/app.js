/* 澎湃备份 · 本机管理 — fallback UI controller. No frameworks, no external requests. */
(() => {
  'use strict';

  const $ = (sel, root = document) => root.querySelector(sel);
  const $$ = (sel, root = document) => Array.from(root.querySelectorAll(sel));

  const SESSION_LABELS = {
    idle: '空闲', starting: '正在启动', connecting: '正在连接', awaiting_scan: '等待扫码',
    authorizing: '正在授权', authorized: '已授权', publishing: '正在发布服务', published: '服务已发布',
    login_required: '需要登录', expired: '授权已过期', error: '出错', stopping: '正在停止',
    stopped: '已停止', closed: '会话已结束', exited: '进程已退出'
  };
  const SESSION_DESC = {
    idle: '尚未启动小米会话。点击「开始扫码登录」启动协议子进程。',
    starting: '正在启动 ui_bridge.py 子进程…',
    connecting: '协议进程正在连接并准备登录。',
    awaiting_scan: '请用小米手机扫描右侧二维码完成授权。',
    authorizing: '扫码已确认，正在完成授权与设备登记，请稍候。',
    authorized: '授权成功，正在发布本机存储服务，等待手机发现。',
    publishing: '正在发布存储服务（可能正在重试），请稍候。',
    published: '会话已授权且存储服务已发布；手机可在「设备互联 / 备份与恢复」中发现本机。',
    login_required: '当前没有可用授权，请点击「开始扫码登录」。',
    expired: '授权已过期，请重新开始扫码登录。',
    error: '会话出错，请查看下方错误信息与协议 stderr。',
    stopping: '正在停止协议进程…',
    stopped: '会话已停止。已授权凭据保留在协议数据目录，可稍后恢复会话。',
    closed: '协议进程已结束本次会话。',
    exited: '协议进程已退出；请查看错误信息与 stderr 后重试。'
  };
  const STATE_TONE = {
    published: 'ok', authorized: 'ok',
    starting: 'warn', connecting: 'warn', awaiting_scan: 'warn', authorizing: 'warn', publishing: 'warn',
    login_required: 'warn', expired: 'warn', stopping: 'warn',
    error: 'bad', exited: 'bad',
    idle: 'idle', stopped: 'idle', closed: 'idle'
  };
  const STEP_INDEX = {
    idle: 0, starting: 0, connecting: 0, error: 0, stopping: 0, stopped: 0, closed: 0, exited: 0,
    login_required: 0, expired: 0, awaiting_scan: 1, authorizing: 2, authorized: 3, publishing: 3, published: 4
  };

  // Task / cloud / restore labels. Keep original product terms where they exist
  // and fall back to the raw backend value for unknown future states.
  const TASK_KIND_LABELS = {
    backup: '手机备份', verify: '完整性校验', restore: '还原记录', 'restore-share': '跨设备还原',
    'content-delete': '内容删除', cleanup: '文件清理', staging: '文件处理'
  };
  const TASK_STATE_LABELS = {
    waiting_phone: '等待手机操作', phone_started: '手机已开始备份', receiving: '正在接收',
    verifying: '正在校验', staging: '正在处理', completed: '已完成', partial: '需检查',
    failed: '失败', paused: '已暂停', cancelled: '已取消', canceled: '已取消', running: '正在处理',
    pending: '等待中', queued: '排队中', preparing: '准备中', starting: '正在启动', active: '进行中'
  };
  const TASK_ACTIVE_STATES = ['receiving', 'running', 'paused', 'verifying', 'staging', 'waiting_phone', 'phone_started', 'pending', 'queued', 'preparing', 'starting', 'active', 'in_progress'];
  const TASK_TERMINAL_STATES = ['completed', 'partial', 'failed', 'cancelled', 'canceled'];
  const TASK_RETRYABLE_STATES = ['failed', 'partial', 'cancelled', 'canceled'];
  const CLOUD_STATE_LABELS = {
    online: '在线', offline: '离线', unknown: '未知', connected: '在线', disconnected: '离线'
  };
  const RESTORE_STATE_LABELS = {
    staging: '正在准备', waiting_phone: '共享已开启', preparing: '正在准备', ready: '共享已开启',
    active: '共享已开启', stopping: '正在结束', completed: '共享已结束', cancelled: '已取消',
    canceled: '已取消', failed: '失败', paused: '已暂停'
  };

  // Page chrome (topbar title + subtitle) and the default landing page.
  const PAGE_META = {
    overview: ['多端概览', '小米、Apple 与鸿蒙，一个本地备份空间'],
    devices: ['全部设备', '按平台查看所有真实设备与备份状态'],
    records: ['小米备份', '一个工作区管理小米设备的备份、文件、回收站、还原、云设备与登录'],
    apple: ['Apple 备份', 'iPhone 本机 USB 备份：设备、备份记录与工具状态'],
    harmony: ['鸿蒙接入', '可行性评估：先做文件导入，再评估系统全量备份'],
    files: ['小米备份 · 文件浏览', '只读查看备份目录中的文件'],
    trash: ['小米备份 · 回收站', '被移除的备份记录可在此还原或彻底清除'],
    retention: ['保留策略', '按份数保留最近的完整备份，旧备份移入回收站'],
    tasks: ['备份任务', '备份、校验、清理与还原任务的进度与结果'],
    restore: ['小米备份 · 跨设备还原', '通过只读共享把旧手机备份还原到新手机'],
    cloud: ['小米备份 · 云设备', '管理小米账号下的云端存储设备记录'],
    locations: ['备份位置与目录', '只需配置一个备份根目录；平台与设备目录自动生成'],
    settings: ['设备与 Web 服务', '设备显示名称与浏览器访问设置'],
    storage: ['备份位置与目录', '原「目录与设备」已合并到备份位置'],
    session: ['小米备份 · 小米登录', '扫码授权并查看协议会话状态'],
    logs: ['运行日志', '查看后端与协议运行诊断']
  };
  const TAB_NAMES = Object.keys(PAGE_META);
  // Xiaomi's legacy top-level pages (records/files/trash/restore/cloud/session)
  // now live as tabs inside one Xiaomi workspace. `storage` is folded into the
  // merged `locations` page. Both stay callable via showTab for compatibility.
  const XIAOMI_WORKSPACE_TABS = ['records', 'files', 'trash', 'restore', 'cloud', 'session'];
  const APPLE_WORKSPACE_TABS = ['devices', 'records', 'tools'];
  const TAB_ALIASES = { xiaomi: 'records', storage: 'locations' };
  function navKeyFor(name) { return XIAOMI_WORKSPACE_TABS.includes(name) ? 'xiaomi' : name; }
  const DEFAULT_WEB_URL = 'http://127.0.0.1:8080/app/pengpai-yueqihe/';
  const LOCATION_POLL_MS = 1500;
  const LOCATION_WAIT_LIMIT_MS = 90000;

  const state = {
    csrf: '', token: '', capabilities: null,
    storage: null, records: null, trash: null, files: null, session: null,
    settings: null, settingsLoaded: false, settingsDirty: false, settingsBusy: false,
    cleanupPreview: null, cleanupBusy: false, previewBusy: false, retentionUnavailable: false,
    tasks: null, tasksCounts: null, tasksLoaded: false, tasksError: null, taskBusy: {},
    tasksEpoch: 0, tasksReqSeq: 0,
    cloud: null, cloudLoaded: false, cloudLoading: false, cloudError: null,
    restore: null, restoreLoaded: false, restoreLoading: false, restoreError: null,
    restoreBusy: '', restoreUnavailable: false, restoreEpoch: 0, restoreReqSeq: 0,
    prefs: null, prefsLoaded: false, prefsLoading: false, prefsError: null, prefsUnsupported: false,
    webService: null, webBusy: false, webPendingEnabled: false,
    deviceNameDirty: false, deviceNameBusy: false,
    locations: null, locationsLoaded: false, locationsLoading: false, locationsError: null, locationsUnsupported: false,
    locationsUpdatedAt: null, locationsNotice: null,
    pickBusy: false, locationBusy: false, locActionBusy: '',
    locationRestartPending: false, locationRestartAuto: false, locationRestartStartedAt: 0,
    locationRestartTimer: null, locationTargetPath: '',
    overviewRefreshing: false, overviewUpdatedAt: null, health: null, recordsError: null,
    // Multi-platform integration state (all values are real API data or honest fallbacks).
    platforms: null, platformsLoaded: false, platformsError: null,
    apple: null, appleLoaded: false, appleLoading: false, appleError: null, appleBusy: {}, appleNextProbeAt: 0,
    xiaomiDevices: null, xiaomiDevicesLoaded: false, xiaomiDevicesError: null,
    platformFilter: 'all', pendingRecordDevice: null, xiaomiDeviceFilter: '',
    appleTab: 'devices', pendingAppleTab: null, appleHistoryDevice: '',
    storageLayout: null, storageLayoutLoaded: false, storageLayoutLoading: false, storageLayoutError: null,
    tab: 'overview', filePath: '.', pending: null, sse: null, loading: {}, tickCount: 0
  };

  const csrfMeta = document.querySelector('meta[name="guicang-csrf"]');
  state.csrf = csrfMeta ? csrfMeta.content : '';

  // ---------------------------------------------------------------- helpers
  function esc(value) {
    return String(value === null || value === undefined ? '' : value)
      .replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;').replace(/'/g, '&#39;');
  }
  function fmtBytes(n) {
    n = Number(n);
    if (!Number.isFinite(n) || n < 0) return '—';
    if (n < 1024) return `${n} B`;
    const units = ['KB', 'MB', 'GB', 'TB', 'PB'];
    let v = n / 1024, i = 0;
    while (v >= 1024 && i < units.length - 1) { v /= 1024; i++; }
    return `${v >= 100 ? v.toFixed(0) : v >= 10 ? v.toFixed(1) : v.toFixed(2)} ${units[i]}`;
  }
  // Accept ISO strings and Unix timestamps (seconds or milliseconds) so task /
  // settings / cloud / restore records can all use the same formatter.
  function toDate(value) {
    if (value === null || value === undefined || value === '') return null;
    if (typeof value === 'number') {
      if (!Number.isFinite(value) || value <= 0) return null;
      return new Date(value < 1e12 ? value * 1000 : value);
    }
    const text = String(value).trim();
    if (!text) return null;
    if (/^\d+(\.\d+)?$/.test(text)) {
      const n = Number(text);
      if (!Number.isFinite(n) || n <= 0) return null;
      return new Date(n < 1e12 ? n * 1000 : n);
    }
    const d = new Date(text);
    return Number.isNaN(d.getTime()) ? null : d;
  }
  function fmtTime(value) {
    if (value === null || value === undefined || value === '') return '—';
    const d = toDate(value);
    if (!d) {
      if (typeof value === 'number' || /^\d+(\.\d+)?$/.test(String(value).trim())) return '—';
      return String(value);
    }
    const p = (x) => String(x).padStart(2, '0');
    return `${d.getFullYear()}-${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
  }
  function firstDefined(...values) {
    for (let i = 0; i < values.length; i++) {
      if (values[i] !== undefined && values[i] !== null) return values[i];
    }
    return undefined;
  }
  function asNumber(value, fallback = 0) {
    const n = Number(value);
    return Number.isFinite(n) ? n : fallback;
  }
  function asNumberOrNull(value) {
    if (value === undefined || value === null || value === '') return null;
    const n = Number(value);
    return Number.isFinite(n) ? n : null;
  }
  function countNum(value) {
    if (typeof value === 'number' && Number.isFinite(value)) return value;
    if (typeof value === 'string' && /^\d+$/.test(value.trim())) return Number(value.trim());
    return null;
  }
  function isUnsupportedError(err) {
    const status = Number(err && err.status);
    return status === 404 || status === 405 || status === 501;
  }
  function badgeToneClass(tone) {
    return tone === 'ok' || tone === 'warn' || tone === 'bad' || tone === 'accent' ? tone : '';
  }
  function badgeClass(tone) {
    const t = badgeToneClass(tone);
    return t ? `badge ${t}` : 'badge';
  }
  // For the new panels: plain-text notices (escaped by textContent). Existing
  // panels keep using showNotice() with its bullet formatting.
  function showPanelNotice(id, text, level) {
    const el = document.getElementById(id);
    if (!el) return;
    if (!text) { el.hidden = true; el.textContent = ''; return; }
    el.className = `notice ${level === 'error' ? 'notice-error' : level === 'ok' ? 'notice-ok' : 'notice-warn'}`;
    el.hidden = false;
    el.textContent = text;
  }
  function fmtClock(iso) {
    if (!iso) return '';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return '';
    const p = (x) => String(x).padStart(2, '0');
    return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}`;
  }
  function shortPath(p, max = 46) {
    p = String(p || '');
    if (p.length <= max) return p;
    const parts = p.split(/[\\/]/).filter(Boolean);
    if (parts.length <= 2) return p;
    return `${parts[0]}\\…\\${parts.slice(-2).join('\\')}`;
  }
  function setPill(id, tone, text) {
    const el = document.getElementById(id);
    if (!el) return;
    el.dataset.state = tone || 'idle';
    const span = el.querySelector('span');
    if (span) span.textContent = text;
  }
  function setText(id, text) {
    const el = document.getElementById(id);
    if (el) el.textContent = text;
  }
  function showNotice(id, messages) {
    const el = document.getElementById(id);
    if (!el) return;
    const list = (Array.isArray(messages) ? messages : [messages]).filter(Boolean);
    if (!list.length) { el.hidden = true; el.innerHTML = ''; return; }
    el.hidden = false;
    el.innerHTML = list.map((m) => `• ${esc(m)}`).join('<br>');
  }
  // Inline SVG sprite icon (all symbols live in index.html; nothing external).
  function icon(name, cls) {
    const n = String(name || '').replace(/[^a-z0-9-]/g, '');
    return `<svg class="icon${cls ? ` ${esc(cls)}` : ''}" aria-hidden="true" focusable="false"><use href="#i-${n}"></use></svg>`;
  }
  function timeValue(value) {
    const d = toDate(value);
    return d ? d.getTime() : 0;
  }
  function fmtListTime(value) {
    const d = toDate(value);
    if (!d) return value ? String(value) : '—';
    const p = (x) => String(x).padStart(2, '0');
    const day = `${p(d.getMonth() + 1)}-${p(d.getDate())} ${p(d.getHours())}:${p(d.getMinutes())}`;
    return d.getFullYear() === new Date().getFullYear() ? day : `${d.getFullYear()}-${day}`;
  }
  function setAccessState(id, text, tone) {
    const el = document.getElementById(id);
    if (!el) return;
    el.textContent = text;
    el.dataset.tone = tone || 'idle';
  }
  function samePath(a, b) {
    const norm = (v) => String(v === undefined || v === null ? '' : v).trim().replace(/\\/g, '/').replace(/\/+$/, '');
    const x = norm(a), y = norm(b);
    if (!x || !y) return false;
    return x.toLowerCase() === y.toLowerCase();
  }

  let toastTimer = null;
  function toast(message, kind = 'info') {
    const el = $('#toast');
    if (!el) return;
    el.textContent = message;
    el.dataset.kind = kind;
    el.classList.add('show');
    clearTimeout(toastTimer);
    toastTimer = setTimeout(() => el.classList.remove('show'), kind === 'error' ? 5200 : 3200);
  }

  async function api(path, options = {}) {
    const method = (options.method || 'GET').toUpperCase();
    const headers = Object.assign({ Accept: 'application/json' }, options.headers || {});
    if (method !== 'GET' && method !== 'HEAD') {
      headers['X-Guicang-Request'] = '1';
      if (state.csrf) headers['X-Guicang-CSRF'] = state.csrf;
      if (options.body !== undefined && !headers['Content-Type']) headers['Content-Type'] = 'application/json';
    }
    const init = { method, headers, cache: 'no-store', credentials: 'same-origin' };
    if (options.body !== undefined) init.body = typeof options.body === 'string' ? options.body : JSON.stringify(options.body);
    let resp;
    try {
      resp = await fetch('api/v1/' + path, init);
    } catch (err) {
      throw new Error('无法连接本机管理服务，请确认 guicang-win 仍在运行');
    }
    if (resp.status === 401) {
      showTokenGate();
      const e = new Error('需要本地访问令牌');
      e.status = 401;
      throw e;
    }
    let data = null;
    const ct = resp.headers.get('content-type') || '';
    if (ct.includes('application/json')) {
      try { data = await resp.json(); } catch (err) { data = null; }
    }
    if (!resp.ok) {
      const msg = (data && data.error && data.error.message) || (data && data.message) || `请求失败（HTTP ${resp.status}）`;
      const e = new Error(msg);
      e.status = resp.status;
      e.code = data && (data.code || (data.error && data.error.code));
      e.data = data;
      throw e;
    }
    return data;
  }

  // ---------------------------------------------------------------- tabs
  function showTab(name) {
    name = TAB_ALIASES[name] || name;
    if (!TAB_NAMES.includes(name) || name === 'storage') name = 'overview';
    const prevTab = state.tab;
    state.tab = name;
    const navKey = navKeyFor(name);
    $$('.nav-item[data-tab]').forEach((b) => {
      const active = b.dataset.tab === navKey;
      b.classList.toggle('is-active', active);
      if (active) b.setAttribute('aria-current', 'page');
      else b.removeAttribute('aria-current');
    });
    const inXiaomi = XIAOMI_WORKSPACE_TABS.includes(name);
    const ws = document.getElementById('xiaomi-workspace');
    if (ws) ws.hidden = !inXiaomi;
    $$('.panel').forEach((p) => p.classList.toggle('is-active', p.dataset.panel === name));
    if (name === 'apple') {
      let wanted = null;
      if (state.pendingAppleTab) { wanted = state.pendingAppleTab; state.pendingAppleTab = null; }
      else if (prevTab !== 'apple') wanted = 'devices';
      if (wanted && APPLE_WORKSPACE_TABS.includes(wanted)) state.appleTab = wanted;
      applyAppleTabUi();
    }
    const meta = PAGE_META[name] || PAGE_META.overview;
    setText('page-title', meta[0]);
    setText('page-subtitle', meta[1]);
    document.title = `${meta[0]} · 澎湃备份`;
    // Back to the top of the newly selected page without relying on window.scrollTo.
    try {
      if (document.documentElement) document.documentElement.scrollTop = 0;
      if (document.body) document.body.scrollTop = 0;
    } catch (err) { /* non-fatal */ }
    if (inXiaomi) renderXiaomiWorkspace();
    updateTopbarSessionPill();
    if (name === 'overview') { renderOverview(); refreshOverviewData({ forceApple: true }); }
    else if (name === 'devices') {
      renderDevicesPage();
      Promise.allSettled([loadPlatforms({ silent: true }), loadAppleStatus({ silent: true }), loadXiaomiDevices({ silent: true })]);
    }
    else if (name === 'apple') {
      renderApplePage();
      Promise.allSettled([loadAppleStatus({ silent: true }), loadTasks({ silent: true }), loadPlatforms({ silent: true })]);
    }
    else if (name === 'harmony') {
      renderHarmonyMatrix();
      Promise.allSettled([loadPlatforms({ silent: true }), loadAppleStatus({ silent: true })]);
    }
    else if (name === 'records') {
      const pendingDevice = state.pendingRecordDevice;
      state.pendingRecordDevice = null;
      Promise.allSettled([
        loadRecords(pendingDevice !== null ? { device: pendingDevice } : undefined),
        loadXiaomiDevices()
      ]);
    }
    else if (name === 'trash') loadTrash();
    else if (name === 'files') loadFiles(state.filePath);
    else if (name === 'session') refreshSession();
    else if (name === 'logs') loadLogs();
    else if (name === 'retention') {
      if (!state.settingsLoaded) loadSettings();
      else {
        renderSettingsStatus();
        updateRetentionButtons();
        if (state.cleanupPreview) loadCleanupPreview({ silent: true });
      }
    }
    else if (name === 'tasks') loadTasks();
    else if (name === 'cloud') {
      if (!state.cloudLoaded || !state.cloud) loadCloudDevices();
      else renderCloudDevices();
    }
    else if (name === 'restore') loadRestoreShares();
    else if (name === 'locations') {
      loadBackupLocations();
      loadPreferences({ silent: true });
      Promise.allSettled([
        loadStorageLayout({ silent: true }),
        loadStorage({ silent: true }),
        loadRecords({ silent: true, ignoreFilters: true })
      ]);
    }
    else if (name === 'settings') loadPreferences();
  }

  // ---------------------------------------------------------------- health & capabilities
  async function loadCapabilities() {
    try {
      const caps = await api('capabilities');
      state.capabilities = caps;
      if (caps.auth && caps.auth.csrfToken) state.csrf = caps.auth.csrfToken;
      if (caps.version) { setText('footer-version', caps.version); setText('about-version', caps.version); }
      renderPlatformChrome();
    } catch (err) { /* non-fatal */ }
  }
  async function loadHealth() {
    try {
      const h = await api('health');
      state.health = h;
      setPill('pill-service', 'ok', `服务在线 · v${h.version}`);
      if (h.version) {
        setText('about-version', h.version);
        if (!state.capabilities || !state.capabilities.version) setText('footer-version', h.version);
      }
      if (h.web && h.web.mode) setText('about-mode', h.web.mode);
    } catch (err) {
      if (err.status !== 401) setPill('pill-service', 'bad', '服务不可用');
    }
  }

  // ---------------------------------------------------------------- storage
  async function loadStorage(opts = {}) {
    try {
      const data = await api('storage');
      state.storage = data;
      applyStorage(data);
    } catch (err) {
      if (err.status !== 401 && !opts.silent) toast(`读取存储信息失败：${err.message}`, 'error');
    } finally {
      renderOverviewIfVisible();
      renderXiaomiWorkspace();
    }
  }
  function applyStorage(data) {
    if (!data) return;
    const selected = data.selected || '';
    const exists = !!data.selectedExists;
    const rootShown = data.basePath || data.selectedPath || '';
    if (selected && exists) {
      setPill('pill-storage', 'ok', `备份目录：${shortPath(rootShown, 30)}`);
    } else if (selected) {
      setPill('pill-storage', 'warn', '备份目录不可用');
    } else {
      setPill('pill-storage', 'warn', '备份目录：未选择');
    }
    showNotice('storage-warnings', data.warnings || []);

    const cap = data.capacity || {};
    const total = Number(cap.totalBytes || 0), free = Number(cap.freeBytes || 0), used = Number(cap.usedBytes || 0);
    const pct = total > 0 ? Math.max(0, Math.min(100, (used / total) * 100)) : 0;
    const fill = $('#cap-fill');
    if (fill) {
      fill.style.width = `${pct}%`;
      fill.classList.toggle('is-high', pct >= 85);
    }
    setText('cap-path', cap.path || '—');
    setText('cap-used', fmtBytes(used));
    setText('cap-free', fmtBytes(free));
    setText('cap-total', fmtBytes(total));
    setText('cap-pct', total > 0 ? `已用 ${pct.toFixed(1)}%` : '');
    const capHint = $('#cap-hint');
    if (capHint) {
      capHint.textContent = cap.error
        ? `读取卷容量失败：${cap.error}`
        : `容量来自 Windows 卷信息接口 GetDiskFreeSpaceExW（无需管理员权限）。当前统计路径：${cap.path || '—'}`;
    }

    setText('selected-path', data.basePath || data.selectedPath || '尚未选择备份目录');
    setText('share-root', data.shareDir || '—');
    const badge = $('#selected-badge');
    if (badge) {
      if (selected && exists) { badge.textContent = '当前使用中'; badge.className = 'badge ok'; }
      else if (selected) { badge.textContent = '目录不可用'; badge.className = 'badge bad'; }
      else { badge.textContent = '未选择'; badge.className = 'badge'; }
    }

    const listEl = $('#candidate-list');
    if (listEl) {
      const cands = data.candidates || [];
      if (!cands.length) {
        listEl.innerHTML = '<p class="muted small">共享根目录下还没有候选备份目录。可以在下方新建一个，或在别处创建包含 <code>.guicang-devices</code> 的目录并把 <code>--share-dir</code> 指向其上级。</p>';
      } else {
        listEl.innerHTML = cands.map((c) => {
          const isRoot = c.rel === '.';
          const title = isRoot ? '共享根目录' : esc(c.name);
          const badges = [
            c.selected ? '<span class="badge accent">当前</span>' : '',
            c.hasDevices ? '<span class="badge ok">含备份布局</span>' : '<span class="badge">空目录</span>'
          ].join('');
          return `<div class="candidate${c.selected ? ' is-selected' : ''}">
            <div class="candidate-main">
              <div class="candidate-name"><span>${title}</span>${badges}</div>
              <div class="candidate-rel">${isRoot ? '（共享根目录本身）' : `相对路径：${esc(c.rel)}`}</div>
              <div class="candidate-abs">${esc(c.absPath)}</div>
            </div>
            <div class="candidate-actions">
              <button class="btn small${c.selected ? '' : ' primary'}" type="button" data-action="select-dir" data-rel="${esc(c.rel)}" ${c.selected ? 'disabled' : ''}>${c.selected ? '已选用' : '设为备份目录'}</button>
            </div>
          </div>`;
        }).join('');
      }
    }
    renderStorageStats();
    renderStorageDevices();
    applyStorageModeUi();
    renderStorageLayout();
    renderOverviewIfVisible();
  }

  function renderStorageStats() {
    const rec = state.records;
    if (!rec) return;
    const s = rec.summary || {};
    setText('stat-devices', s.devices !== undefined ? String(s.devices) : '—');
    setText('stat-records', s.records !== undefined ? String(s.records) : '—');
    setText('stat-incomplete', s.incomplete !== undefined ? String(s.incomplete) : '—');
    setText('stat-size', fmtBytes(s.totalBytes || 0));
  }

  function renderStorageDevices() {
    const el = $('#storage-devices');
    if (!el) return;
    if (!state.records) { el.innerHTML = '<p class="muted small">加载中…</p>'; return; }
    const devices = state.records.devices || [];
    if (!devices.length) {
      el.innerHTML = '<p class="muted small">尚未发现设备备份目录。设备目录格式为 <code>.guicang-devices/&lt;型号&gt;--&lt;12位十六进制ID&gt;/</code>。</p>';
      setText('storage-device-summary', '0 台设备');
      return;
    }
    setText('storage-device-summary', `${devices.length} 台设备 · 最近备份 ${fmtTime(state.records.summary && state.records.summary.lastBackupAt)}`);
    el.innerHTML = devices.map((d) => {
      const name = d.name ? esc(d.name) : '未命名设备';
      const kinds = (d.folders || []).map((f) => `<span>${esc(f.label || f.kind)} ${f.recordCount || 0}</span>`).join('');
      return `<div class="device-chip">
        <div class="device-chip-head"><span>${name}</span><span class="dev-id">${esc(d.id)}</span></div>
        <div class="device-chip-meta"><span>${d.recordCount} 条记录</span><span>${fmtBytes(d.totalBytes)}</span>${kinds}</div>
      </div>`;
    }).join('');
  }

  // In native.6 the backup root is managed through /api/v1/backup-locations
  // (the legacy storage/select endpoint rejects directory changes). When the
  // new API is present this page becomes a read-only storage overview; with an
  // older backend the original directory picker stays available.
  function isStorageManaged() {
    return !!(state.locationsLoaded && !state.locationsUnsupported);
  }
  function applyStorageModeUi() {
    const managed = isStorageManaged();
    const note = $('#storage-managed-note');
    if (note) note.hidden = !managed;
    const lead = $('#storage-lead');
    if (lead) lead.hidden = managed;
    const candidateCard = $('#storage-candidate-card');
    if (candidateCard) candidateCard.hidden = managed;
  }

  // ---------------------------------------------------------------- unified backup layout
  // GET /api/v1/storage/layout is the source of truth for the derived tree:
  // {baseRoot,xiaomiRoot,appleRoot,aliases:{xiaomi:[{name,path,target}],apple:[{name,path,udid,target}]},warnings}.
  // When an older backend lacks the endpoint we still render a clearly-marked
  // preview derived from the active backup root, never fake device aliases.
  function normalizeStorageLayout(raw) {
    if (!raw || typeof raw !== 'object') return null;
    const str = (v) => (v === null || v === undefined ? '' : String(v));
    const aliasList = (v) => (Array.isArray(v) ? v : []).filter((x) => x && typeof x === 'object').map((x) => ({
      name: str(x.name || x.deviceName || x.label || ''),
      path: str(x.path || ''),
      target: str(x.target || ''),
      udid: str(x.udid || ''),
      deviceDir: str(x.deviceDir || ''),
      deviceId: str(x.deviceId || '')
    }));
    const aliases = raw.aliases && typeof raw.aliases === 'object' ? raw.aliases : {};
    const warnings = [];
    [raw.warnings, aliases.warnings].forEach((list) => {
      if (Array.isArray(list)) list.forEach((w) => { if (w) warnings.push(String(w)); });
    });
    const layout = {
      baseRoot: str(raw.baseRoot || raw.base || raw.root || ''),
      xiaomiRoot: str(raw.xiaomiRoot || raw.xiaomi || ''),
      appleRoot: str(raw.appleRoot || raw.apple || ''),
      xiaomi: aliasList(aliases.xiaomi),
      apple: aliasList(aliases.apple),
      warnings: warnings,
      legacyXiaomiRoot: raw.legacyXiaomiRoot === true,
      generatedAt: str(raw.generatedAt || '')
    };
    if (!layout.baseRoot && !layout.xiaomiRoot && !layout.appleRoot) return null;
    return layout;
  }
  async function loadStorageLayout(opts = {}) {
    if (state.storageLayoutLoading && !opts.force) return;
    state.storageLayoutLoading = true;
    try {
      const data = await api('storage/layout');
      const norm = normalizeStorageLayout(data);
      if (!norm) throw new Error('存储布局接口返回格式无法识别');
      state.storageLayout = norm;
      state.storageLayoutError = null;
    } catch (err) {
      if (err.status === 401) return;
      state.storageLayoutError = err;
    } finally {
      state.storageLayoutLoading = false;
      state.storageLayoutLoaded = true;
      renderStorageLayout();
    }
  }
  function layoutLooksWindows(p) {
    const s = String(p || '');
    return /^[A-Za-z]:[\\/]/.test(s) || s.includes('\\');
  }
  function layoutSep(p) { return layoutLooksWindows(p) ? '\\' : '/'; }
  function layoutJoin(base, name) {
    const s = String(base || '').replace(/[\\/]+$/, '');
    return s + layoutSep(base) + String(name || '').replace(/^[\\/]+/, '');
  }
  function layoutBaseName(p) {
    const parts = String(p || '').split(/[\\/]+/).filter(Boolean);
    return parts.length ? parts[parts.length - 1] : '';
  }
  function layoutWithSep(p) {
    const s = String(p || '');
    if (!s) return '';
    const sep = layoutSep(s);
    return /[\\/]$/.test(s) ? s : s + sep;
  }
  function activeBackupBaseHint() {
    if (state.storageLayout && state.storageLayout.baseRoot) return state.storageLayout.baseRoot;
    const loc = state.locations || {};
    return loc.currentActive || loc.desired || loc.current
      || (state.prefs && (state.prefs.backupRootCurrent || state.prefs.backupRoot))
      || (state.storage && (state.storage.basePath || state.storage.selectedPath))
      || '';
  }
  function renderStorageLayout() {
    const tree = document.getElementById('storage-layout-tree');
    if (!tree) return;
    const noteEl = document.getElementById('storage-layout-note');
    const warnEl = document.getElementById('storage-layout-warnings');
    const layout = state.storageLayout;
    const err = state.storageLayoutError;
    const setNote = (text) => { if (noteEl) noteEl.textContent = text; };
    const setWarnings = (list) => {
      if (!warnEl) return;
      const items = (list || []).filter(Boolean).map(String);
      warnEl.hidden = items.length === 0;
      warnEl.innerHTML = items.map((w) => `<div>${esc(w)}</div>`).join('');
    };
    if (!layout && state.storageLayoutLoading && !state.storageLayoutLoaded) {
      tree.innerHTML = '<p class="muted small">正在读取目录布局…</p>';
      setWarnings([]);
      setNote('正在读取统一目录布局…');
      return;
    }
    const base = layout ? layout.baseRoot : activeBackupBaseHint();
    if (!base) {
      tree.innerHTML = `<div class="layout-empty"><span class="layout-empty-icon" aria-hidden="true">${icon('drive')}</span><div><b>尚未配置备份根目录</b><span>在上方填入一个根目录（例如 E:\\Pengpai\\）后，这里会展示自动创建的 pengpaiback 与 apple 目录。</span></div></div>`;
      setWarnings(layout ? layout.warnings : []);
      setNote('尚未配置备份根目录；配置后平台目录会自动创建，设备目录在首次备份后出现。');
      return;
    }
    const sep = layoutSep(base);
    const xRoot = layout && layout.xiaomiRoot ? layout.xiaomiRoot : layoutJoin(base, 'pengpaiback');
    const aRoot = layout && layout.appleRoot ? layout.appleRoot : layoutJoin(base, 'apple');
    const xiAliases = layout ? layout.xiaomi : [];
    const apAliases = layout ? layout.apple : [];
    const rows = [];
    rows.push(`<div class="layout-row layout-row--base">
      <span class="layout-branch" aria-hidden="true"></span>
      <span class="layout-label"><code class="layout-dir layout-dir--base">${esc(layoutWithSep(base))}</code></span>
      <span class="layout-tag layout-tag--root">备份根目录</span>
    </div>`);
    const platformRow = (branch, cls, dirName, fullPath, label, iconText) => `<div class="layout-row layout-row--platform ${cls}">
      <span class="layout-branch" aria-hidden="true">${esc(branch)}</span>
      <span class="layout-label"><code class="layout-dir">${esc(dirName + sep)}</code><span class="layout-full mono" title="${esc(fullPath)}">${esc(fullPath)}</span></span>
      <span class="layout-tag layout-tag--${iconText}">${esc(label)}</span>
    </div>`;
    const aliasRows = (list, continuation, platform) => {
      if (!list.length) {
        return `<div class="layout-row layout-row--placeholder">
          <span class="layout-branch" aria-hidden="true">${esc(continuation + '└─ ')}</span>
          <span class="layout-label"><span class="layout-placeholder">完成首次备份后自动创建</span></span>
        </div>`;
      }
      return list.map((a, i) => {
        const name = a.name || a.deviceDir || a.udid || '设备';
        const prefix = continuation + (i === list.length - 1 ? '└─ ' : '├─ ');
        const targetBits = [];
        if (platform === 'apple') {
          if (a.udid) targetBits.push(`UDID ${a.udid}`);
          if (a.target) targetBits.push(a.target);
        } else {
          if (a.target) targetBits.push(a.target);
          else if (a.deviceDir) targetBits.push(a.deviceDir);
        }
        const targetText = targetBits.join(' · ');
        const targetHtml = targetText ? `<span class="layout-target" title="指向规范备份目录：${esc(targetText)}">→ ${esc(targetText)}</span>` : '';
        return `<div class="layout-row layout-row--alias" data-alias-platform="${esc(platform)}">
          <span class="layout-branch" aria-hidden="true">${esc(prefix)}</span>
          <span class="layout-label"><code class="layout-dir">${esc(name + sep)}</code>${targetHtml}</span>
          <span class="layout-tag layout-tag--device">已发现设备</span>
        </div>`;
      }).join('');
    };
    rows.push(platformRow('├─ ', 'layout-row--xiaomi', layoutBaseName(xRoot) || 'pengpaiback', xRoot, '小米备份', 'xiaomi'));
    rows.push(aliasRows(xiAliases, '│  ', 'xiaomi'));
    rows.push(platformRow('└─ ', 'layout-row--apple', layoutBaseName(aRoot) || 'apple', aRoot, 'Apple 备份', 'apple'));
    rows.push(aliasRows(apAliases, '   ', 'apple'));
    tree.innerHTML = rows.join('');
    setWarnings(layout ? layout.warnings : []);
    if (!layout) {
      if (err) {
        setNote(isUnsupportedError(err)
          ? `当前后端尚未提供目录布局接口；以下为按当前备份根目录推导的预览，实际目录以磁盘为准。（${err.message}）`
          : `读取目录布局失败：${err.message}。以下为按当前备份根目录推导的预览，实际目录以磁盘为准。`);
      } else {
        setNote('以下为按当前备份根目录推导的目录预览；后端提供 /storage/layout 后会显示真实目录。');
      }
    } else if (err) {
      setNote(`最近一次刷新目录布局失败（${err.message}），以下为上次成功读取的布局。`);
    } else if (layout.legacyXiaomiRoot) {
      setNote('后端返回当前使用旧版 Xiaomi 兼容根目录；平台目录与设备目录以真实布局为准。');
    } else {
      setNote('目录布局来自后端 storage/layout。平台目录自动创建；设备目录是指向规范备份目录的 junction / 符号链接，完成首次备份后自动出现。');
    }
  }

  // ---------------------------------------------------------------- records & trash
  function currentFilters() {
    return {
      device: ($('#filter-device') && $('#filter-device').value) || '',
      kind: ($('#filter-kind') && $('#filter-kind').value) || '',
      status: ($('#filter-status') && $('#filter-status').value) || ''
    };
  }
  async function loadRecords(opts = {}) {
    const f = opts.ignoreFilters ? { device: '', kind: '', status: '' } : currentFilters();
    if (opts.device !== undefined && opts.device !== null) f.device = String(opts.device);
    const params = new URLSearchParams();
    if (f.device) params.set('device', f.device);
    if (f.kind) params.set('kind', f.kind);
    if (f.status) params.set('status', f.status);
    const qs = params.toString();
    try {
      const data = await api('records' + (qs ? '?' + qs : ''));
      state.records = data;
      state.recordsError = null;
      state.xiaomiDeviceFilter = f.device ? String(f.device) : '';
      const allDevices = data.devices || [];
      // Populate device filter with all devices in the selected directory.
      const sel = $('#filter-device');
      if (sel && !opts.ignoreFilters) {
        const prev = opts.device !== undefined && opts.device !== null ? String(opts.device) : sel.value;
        const options = ['<option value="">全部设备</option>'].concat(allDevices.map((d) => {
          const label = `${d.name || '未命名设备'} · ${d.id}（${d.recordCount}）`;
          return `<option value="${esc(d.directory)}">${esc(label)}</option>`;
        }));
        sel.innerHTML = options.join('');
        sel.value = prev;
        if (sel.value !== prev) sel.value = '';
      }
      renderRecords(data, f);
      renderStorageStats();
      renderStorageDevices();
    } catch (err) {
      if (err.status !== 401) {
        state.recordsError = err;
        if (opts.silent) return;
        state.records = null;
        renderRecords({ records: [], devices: [], summary: {}, warnings: [`读取备份记录失败：${err.message}`] }, f);
      }
    } finally {
      renderOverviewIfVisible();
      renderXiaomiWorkspace();
    }
  }

  function renderRecords(data, filters) {
    filters = filters || currentFilters();
    showNotice('records-warnings', data.warnings || []);
    const s = data.summary || {};
    setText('records-summary', data.selected ? `共 ${s.records || 0} 条 · 完整 ${s.complete || 0} · 未完成 ${s.incomplete || 0} · ${fmtBytes(s.totalBytes || 0)}` : '未选择备份目录');
    const body = $('#records-body');
    const empty = $('#records-empty');
    if (!body || !empty) return;
    const records = data.records || [];
    if (!records.length) {
      body.innerHTML = '';
      empty.hidden = false;
      if (!data.selected) {
        empty.innerHTML = '<strong>尚未设置备份根目录</strong>请先到「备份位置」中设置备份根目录；设备和平台目录会自动创建。';
      } else if (filters.device || filters.kind || filters.status) {
        empty.innerHTML = '<strong>没有符合筛选条件的记录</strong>可以清除筛选后查看全部记录。';
      } else {
        empty.innerHTML = '<strong>还没有备份记录</strong>目录布局应为 <code>.guicang-devices/&lt;设备&gt;--&lt;12位ID&gt;/{.AllBackup,.AppBackup}/&lt;YYYYMMDD_HHMMSS&gt;/</code>，并包含可选的 <code>descript.xml</code> 与 <code>end</code> 标记。手机端开始备份后，记录会出现在这里。';
      }
      return;
    }
    empty.hidden = true;
    body.innerHTML = records.map((r) => {
      const devName = r.deviceName ? esc(r.deviceName) : '未命名设备';
      const statusBadge = r.complete
        ? '<span class="badge ok">完整</span>'
        : '<span class="badge warn">未完成</span>';
      const kindClass = r.kind === 'app' ? ' app' : '';
      const skipped = r.skippedLinks ? `<span class="sub">忽略 ${r.skippedLinks} 个链接/重解析点</span>` : '';
      return `<tr>
        <td data-label="设备"><div><strong>${devName}</strong><span class="sub mono">${esc(r.deviceId)}</span></div></td>
        <td data-label="类型"><span class="kind-badge${kindClass}">${esc(r.kindLabel || r.kind)}</span></td>
        <td data-label="备份时间"><div title="${esc(r.relPath)}"><strong>${esc(fmtTime(r.createdAt))}</strong><span class="sub mono">${esc(r.name)}</span></div></td>
        <td data-label="状态">${statusBadge}${skipped}</td>
        <td data-label="大小" class="num">${esc(fmtBytes(r.sizeBytes))}</td>
        <td data-label="文件数" class="num">${esc(r.fileCount)}</td>
        <td data-label="操作" class="actions-col">
          <button class="btn tiny ghost" type="button" data-action="browse-record" data-path="${esc(r.relPath)}">浏览</button>
          <button class="btn tiny ghost" type="button" data-action="trash-record" data-id="${esc(r.id)}" data-name="${esc(r.name)}">移入回收站</button>
          <button class="btn tiny danger-ghost" type="button" data-action="delete-record" data-id="${esc(r.id)}" data-name="${esc(r.name)}">永久删除</button>
        </td>
      </tr>`;
    }).join('');
  }

  async function loadTrash(opts = {}) {
    try {
      const data = await api('trash');
      state.trash = data;
      renderTrash(data);
    } catch (err) {
      if (err.status !== 401 && !opts.silent) renderTrash({ entries: [], warnings: [`读取回收站失败：${err.message}`] });
    } finally {
      renderOverviewIfVisible();
    }
  }
  function renderTrash(data) {
    const el = $('#trash-list');
    if (!el) return;
    const warnings = (data && data.warnings) || [];
    const entries = (data && data.entries) || [];
    const trashBytes = entries.reduce((sum, t) => sum + asNumber(t && t.sizeBytes, 0), 0);
    setText('trash-summary', entries.length
      ? `共 ${entries.length} 条 · 合计 ${fmtBytes(trashBytes)} · 还原后回到原位置，彻底清除后释放空间`
      : '回收站为空');
    updateNavBadges();
    let html = '';
    if (warnings.length) html += `<div class="notice notice-warn">${warnings.map(esc).join('<br>')}</div>`;
    if (!entries.length) {
      html += '<p class="muted small">回收站为空。被移入回收站的备份记录会出现在这里，可还原或彻底清除。</p>';
    } else {
      html += entries.map((t) => `<div class="trash-row">
        <div class="trash-main">
          <div class="trash-title">${esc(t.name || '记录')}<span class="badge">${esc((t.kind === 'app') ? '应用备份' : '全部备份')}</span><span class="muted small">删除于 ${esc(fmtTime(t.deletedAt))}</span></div>
          <div class="trash-meta">原路径：<span class="mono">${esc(t.originalRelPath)}</span> · ${esc(fmtBytes(t.sizeBytes))} · ${esc(t.fileCount)} 个文件</div>
        </div>
        <div class="trash-actions">
          <button class="btn tiny ghost" type="button" data-action="restore-trash" data-id="${esc(t.id)}" data-name="${esc(t.name || '')}">还原</button>
          <button class="btn tiny danger-ghost" type="button" data-action="purge-trash" data-id="${esc(t.id)}" data-name="${esc(t.name || '')}">彻底清除</button>
        </div>
      </div>`).join('');
    }
    el.innerHTML = html;
  }

  // ---------------------------------------------------------------- files
  async function loadFiles(path) {
    state.filePath = path || '.';
    try {
      const data = await api('files?path=' + encodeURIComponent(state.filePath));
      state.files = data;
      renderFiles(data);
    } catch (err) {
      if (err.status === 401) return;
      state.files = null;
      renderFilesError(err);
    }
  }
  function renderFilesError(err) {
    showNotice('files-warnings', []);
    const body = $('#files-body');
    const empty = $('#files-empty');
    if (body) body.innerHTML = '';
    if (empty) {
      empty.hidden = false;
      empty.innerHTML = `<strong>无法列出此目录</strong>${esc(err.message)}<br><button class="btn small ghost" type="button" data-action="files-goto" data-path=".">回到根目录</button>`;
    }
    setText('files-up', '↑ 上级');
    const up = $('#files-up');
    if (up) up.disabled = true;
    const crumbs = $('#file-breadcrumb');
    if (crumbs) crumbs.innerHTML = '<button class="crumb is-current" type="button" data-action="files-goto" data-path=".">根目录</button>';
  }
  function renderFiles(data) {
    showNotice('files-warnings', data.warnings || []);
    const path = data.path || '.';
    const parts = path === '.' ? [] : path.split('/');
    const crumbs = [];
    crumbs.push(`<button class="crumb${parts.length === 0 ? ' is-current' : ''}" type="button" data-action="files-goto" data-path=".">根目录</button>`);
    let prefix = '';
    parts.forEach((seg, i) => {
      prefix = prefix ? `${prefix}/${seg}` : seg;
      crumbs.push('<span class="crumb-sep" aria-hidden="true">/</span>');
      crumbs.push(`<button class="crumb${i === parts.length - 1 ? ' is-current' : ''}" type="button" data-action="files-goto" data-path="${esc(prefix)}">${esc(seg)}</button>`);
    });
    const el = $('#file-breadcrumb');
    if (el) el.innerHTML = crumbs.join('');
    const up = $('#files-up');
    if (up) {
      up.disabled = !data.parent;
      up.dataset.parent = data.parent || '';
    }
    const body = $('#files-body');
    const empty = $('#files-empty');
    if (!body || !empty) return;
    const entries = data.entries || [];
    if (!entries.length) {
      body.innerHTML = '';
      empty.hidden = false;
      empty.innerHTML = '<strong>此目录为空</strong>没有可显示的文件或子目录。';
      return;
    }
    empty.hidden = true;
    body.innerHTML = entries.map((f) => {
      const isDir = f.type === 'dir';
      const icon = isDir ? '▸' : '·';
      const nameHtml = isDir
        ? `<button class="link-btn" type="button" data-action="files-open" data-path="${esc(f.path)}">${esc(f.name)}</button>`
        : `<span>${esc(f.name)}</span>`;
      const action = isDir
        ? `<button class="btn tiny ghost" type="button" data-action="files-open" data-path="${esc(f.path)}">打开</button>`
        : `<a class="btn tiny primary" href="api/v1/files/download?path=${encodeURIComponent(f.path)}" download>下载</a>`;
      return `<tr>
        <td data-label="名称"><div class="name-cell"><span class="file-icon${isDir ? ' dir' : ''}" aria-hidden="true">${icon}</span>${nameHtml}</div></td>
        <td data-label="类型"><span class="badge plain">${isDir ? '目录' : '文件'}</span></td>
        <td data-label="大小" class="num">${isDir ? '—' : esc(fmtBytes(f.size))}</td>
        <td data-label="修改时间">${esc(fmtTime(f.modifiedAt))}</td>
        <td data-label="操作" class="actions-col">${action}</td>
      </tr>`;
    }).join('');
  }

  // ---------------------------------------------------------------- session
  async function refreshSession() {
    try {
      const snap = await api('session');
      applySession(snap);
    } catch (err) { /* 401 handled in api() */ }
  }

  function applySession(snap) {
    if (!snap || !snap.state) return;
    state.session = snap;
    const label = SESSION_LABELS[snap.state] || snap.state;
    const tone = STATE_TONE[snap.state] || 'idle';
    updateTopbarSessionPill();
    renderSession(snap);
    renderOverviewIfVisible();
    renderDevicesIfVisible();
    renderXiaomiWorkspace();
  }

  function kvRow(key, value, plain) {
    return `<div><dt>${esc(key)}</dt><dd${plain ? ' class="plain"' : ''}>${esc(value)}</dd></div>`;
  }

  function renderSession(snap) {
    const proto = snap.protocol || {};
    const st = snap.state || 'idle';
    const label = SESSION_LABELS[st] || st;
    const badge = $('#session-state-badge');
    if (badge) { badge.textContent = label; badge.dataset.state = STATE_TONE[st] || 'idle'; }
    setText('session-desc', SESSION_DESC[st] || '');

    // error notice
    const errBox = $('#session-error');
    if (errBox) {
      if (snap.error && snap.error.code) {
        errBox.hidden = false;
        errBox.innerHTML = `<strong>${esc(snap.error.code)}</strong>：${esc(snap.error.message || '')}${snap.error.at ? ` <span class="muted small">（${esc(fmtTime(snap.error.at))}）</span>` : ''}`;
      } else {
        errBox.hidden = true;
        errBox.textContent = '';
      }
    }

    // steps
    const current = STEP_INDEX[st] === undefined ? 0 : STEP_INDEX[st];
    $$('#session-steps li').forEach((li) => {
      const step = Number(li.dataset.step);
      let status = 'pending';
      if (st === 'published') status = 'done';
      else if (step <= current) status = step === current ? 'active' : 'done';
      if ((st === 'login_required' || st === 'expired' || st === 'stopped' || st === 'closed') && step === 1) status = 'done';
      if (st === 'login_required' && step === 2) status = 'active';
      if (st === 'error' || st === 'exited') status = step === 1 ? 'done' : 'skipped';
      if (st === 'awaiting_scan' && step === 2) status = 'active';
      if (st === 'authorized' && step === 4) status = 'active';
      if (st === 'publishing' && step === 4) status = 'active';
      li.dataset.status = status;
    });

    // buttons
    const running = !!snap.running;
    const startBtn = $('#btn-session-start');
    const resumeBtn = $('#btn-session-resume');
    const stopBtn = $('#btn-session-stop');
    const logoutBtn = $('#btn-session-logout');
    if (startBtn) {
      startBtn.disabled = !proto.available || st === 'stopping';
      startBtn.textContent = running ? '查看登录二维码' : '开始扫码登录';
    }
    if (resumeBtn) resumeBtn.disabled = !proto.available || running || st === 'stopping';
    if (stopBtn) stopBtn.disabled = !running;
    if (logoutBtn) logoutBtn.disabled = !proto.available && !running;

    // protocol notice
    const notice = $('#protocol-unavailable');
    if (notice) {
      if (proto.available) {
        notice.hidden = true;
      } else {
        notice.hidden = false;
        notice.innerHTML = `<strong>协议运行时尚未就绪：</strong>${esc(proto.missing || '未检测到 Python 或 ui_bridge.py')}。后端仍可正常管理存储；请用 <code>--python</code> / <code>--protocol-dir</code> 指定运行时，或把 <code>runtime\\python.exe</code> 与 <code>protocol\\ui_bridge.py</code> 放到程序目录。启动会话前会自动重新探测。`;
      }
    }
    setText('protocol-state-pill', proto.available ? '可用' : '未就绪');
    const pillEl = $('#protocol-state-pill');
    if (pillEl) {
      pillEl.className = `badge ${proto.available ? 'ok' : 'warn'}`;
    }

    // meta
    const metaHtml = [
      kvRow('运行状态', running ? '运行中' : '未运行', true),
      kvRow('状态', `${label}（${st}）`, true),
      kvRow('进程 PID', snap.pid ? String(snap.pid) : '—'),
      kvRow('启动模式', snap.mode === 'resume' ? '恢复已授权会话' : snap.mode === 'login' ? '扫码登录' : '—', true),
      kvRow('开始时间', fmtTime(snap.startedAt)),
      kvRow('最近更新', fmtTime(snap.updatedAt)),
      kvRow('退出码', snap.exitCode === undefined || snap.exitCode === null ? '—' : String(snap.exitCode)),
      kvRow('事件序号', String(snap.seq || 0))
    ].join('');
    const metaEl = $('#session-meta');
    if (metaEl) metaEl.innerHTML = metaHtml;

    // protocol meta
    const pmeta = [
      kvRow('是否可用', proto.available ? '是' : '否', true),
      kvRow('Python', proto.python || '未找到'),
      kvRow('Python 来源', proto.pythonSource || '—', true),
      kvRow('内嵌运行时', proto.embeddedPython ? '是（._pth 已配置）' : '否', true),
      kvRow('协议目录', proto.protocolDir || '—'),
      kvRow('协议脚本', proto.script || '未找到 ui_bridge.py'),
      kvRow('协议数据目录', proto.dataDir || '—'),
      kvRow('公共根证书', proto.publicRoot ? (proto.publicRoot === 'environment' ? '继承环境变量 PENGPAI_PUBLIC_ROOT' : proto.publicRoot) : '未找到'),
      kvRow('依赖目录', (proto.pydeps || []).length ? (proto.pydeps || []).join('；') : '—'),
      kvRow('额外参数', (proto.extraArgs || []).length ? JSON.stringify(proto.extraArgs) : '—')
    ].join('');
    const pmetaEl = $('#protocol-meta');
    if (pmetaEl) pmetaEl.innerHTML = pmeta;
    if ((proto.warnings || []).length) {
      const warningsEl = $('#protocol-unavailable');
      if (warningsEl && proto.available) {
        warningsEl.hidden = false;
        warningsEl.className = 'notice notice-warn';
        warningsEl.innerHTML = (proto.warnings || []).map((w) => `• ${esc(w)}`).join('<br>');
      }
    } else if (notice && notice.classList.contains('notice-warn') && proto.available) {
      notice.className = 'notice notice-warn';
    }

    renderQR(snap);
    updateQrDialogStatus(snap);
    renderSessionExtra(snap);

    // stderr + recent events
    const stderrEl = $('#protocol-stderr');
    if (stderrEl) stderrEl.textContent = (snap.stderrTail && snap.stderrTail.length) ? snap.stderrTail.join('\n') : '（暂无）';
    const evEl = $('#session-events');
    if (evEl) {
      const events = (snap.events || []).slice().reverse().slice(0, 20);
      if (!events.length) {
        evEl.innerHTML = '<li class="ev-empty">暂无事件。</li>';
      } else {
        evEl.innerHTML = events.map((e) => {
          let data = '';
          if (e.data) {
            try {
              const copy = Object.assign({}, e.data);
              data = JSON.stringify(copy);
              if (data.length > 160) data = data.slice(0, 157) + '…';
            } catch (err) { data = ''; }
          }
          return `<li><span class="ev-time">${esc(fmtClock(e.at))}</span><span class="ev-name">${esc(e.event)}</span><span class="ev-data">${esc(data)}</span></li>`;
        }).join('');
      }
    }
  }

  function qrPlaceholder(snap) {
    const st = snap.state || 'idle';
    let title = '尚未开始登录', sub = '点击「开始扫码登录」获取二维码';
    switch (st) {
      case 'starting': case 'connecting': case 'authorizing': title = '正在准备…'; sub = '请稍候，二维码或授权进度会实时显示'; break;
      case 'awaiting_scan': title = '正在获取二维码…'; sub = '若长时间没有显示，请查看下方 stderr 与事件'; break;
      case 'login_required': title = '需要登录'; sub = '点击「开始扫码登录」获取二维码'; break;
      case 'expired': title = '授权已过期'; sub = '请重新开始扫码登录'; break;
      case 'authorized': case 'publishing': case 'published': title = '已完成授权'; sub = '当前会话无需扫码'; break;
      case 'error': case 'exited': title = '会话出错'; sub = '请查看错误信息与协议 stderr 后重试'; break;
      case 'stopping': title = '正在停止…'; sub = ''; break;
      case 'stopped': case 'closed': title = '会话已结束'; sub = '点击「开始扫码登录」重新获取二维码'; break;
      default: break;
    }
    return `<div class="qr-placeholder"><span class="qr-icon" aria-hidden="true">▦</span><p>${esc(title)}</p><small>${esc(sub)}</small></div>`;
  }

  function renderQR(snap) {
    const area = $('#qr-area');
    if (!area) return;
    const qr = snap.qr;
    if (qr && qr.dataUrl && /^data:image\/png;base64,[A-Za-z0-9+/=]+$/.test(qr.dataUrl)) {
      const expired = qr.expiresAt && (Date.now() / 1000 >= qr.expiresAt);
      area.innerHTML = `<div class="qr-frame">
        <img src="${esc(qr.dataUrl)}" alt="小米登录二维码" width="260" height="260" decoding="async">
        <div class="qr-expired" id="qr-expired" ${expired ? '' : 'hidden'}>
          二维码已过期
          <small>请点击下方按钮重新获取</small>
          <button class="btn small primary" type="button" data-action="session-restart">重新开始登录</button>
        </div>
      </div>`;
      updateQRCountdown();
      return;
    }
    area.innerHTML = qrPlaceholder(snap);
    setText('qr-countdown', '');
  }

  function qrDialogEl() { return document.getElementById('qr-dialog'); }
  function openQrDialog() {
    const d = qrDialogEl();
    if (!d) return;
    if (!state.session || !state.session.state) state.session = { state: 'idle' };
    renderQR(state.session);
    updateQrDialogStatus(state.session);
    if (typeof d.showModal === 'function') {
      if (!d.open) d.showModal();
    } else {
      d.setAttribute('open', '');
    }
  }
  function closeQrDialog() {
    const d = qrDialogEl();
    if (!d) return;
    if (typeof d.close === 'function' && d.open) d.close();
    else d.removeAttribute('open');
  }
  function updateQrDialogStatus(snap) {
    const el = document.getElementById('qr-dialog-status');
    if (!el) return;
    const st = (snap && snap.state) || 'idle';
    const map = {
      idle: '点击「开始扫码登录」后会直接弹出二维码窗口',
      starting: '正在启动小米登录会话，请稍候…',
      connecting: '正在连接小米服务，请稍候…',
      authorizing: '已在手机确认？正在完成授权…',
      awaiting_scan: '请用小米手机扫描上方二维码',
      login_required: '请用小米手机扫描上方二维码',
      expired: '二维码已过期，请点击「重新获取二维码」',
      authorized: '手机已确认授权，正在完成登记…',
      publishing: '正在发布本机存储服务，请稍候…',
      published: '登录完成，本机存储服务已发布',
      error: '会话异常，请关闭窗口后查看错误信息并重试',
      exited: '协议进程已退出，请关闭窗口查看诊断信息',
      stopping: '正在停止会话…',
      stopped: '会话已停止',
      closed: '本次会话已结束'
    };
    el.textContent = map[st] || '请按手机提示完成操作';
  }

  function updateQRCountdown() {
    const snap = state.session;
    const el = $('#qr-countdown');
    if (!snap || !snap.qr || !snap.qr.dataUrl) { if (el) el.textContent = ''; return; }
    const exp = Number(snap.qr.expiresAt || 0);
    const overlay = $('#qr-expired');
    if (!exp) { if (el) el.textContent = ''; if (overlay) overlay.hidden = true; return; }
    const remaining = Math.floor(exp - Date.now() / 1000);
    if (remaining > 0) {
      if (el) el.textContent = `二维码有效期约 ${Math.floor(remaining / 60)} 分 ${String(remaining % 60).padStart(2, '0')} 秒`;
      if (overlay) overlay.hidden = true;
    } else {
      if (el) el.textContent = '二维码已过期';
      if (overlay) overlay.hidden = false;
    }
  }

  function renderSessionExtra(snap) {
    const el = $('#session-extra');
    if (!el) return;
    const blocks = [];
    if (snap.authorized) {
      const a = snap.authorized;
      blocks.push(`<div class="extra-block"><h4>授权信息（authorized）</h4><div class="tok">
        ${a.idLastFour ? `<span>账号尾号 ${esc(a.idLastFour)}</span>` : ''}
        ${a.expiresAt ? `<span>有效期至 ${esc(fmtTime(new Date(a.expiresAt * 1000).toISOString()))}</span>` : ''}
        ${a.at ? `<span>事件时间 ${esc(fmtTime(a.at))}</span>` : ''}
      </div></div>`);
    }
    if (snap.published) {
      const p = snap.published;
      blocks.push(`<div class="extra-block"><h4>发布状态（published）</h4><div class="tok">
        ${p.name ? `<span>存储名称 ${esc(p.name)}</span>` : ''}
        <span>DFS 就绪 ${p.dfsReady ? '是' : '否'}</span>
        ${p.at ? `<span>${esc(fmtTime(p.at))}</span>` : ''}
      </div></div>`);
    }
    if (snap.network && Object.keys(snap.network).length) {
      blocks.push(`<div class="extra-block"><h4>网络（network）</h4><pre>${esc(JSON.stringify(snap.network, null, 2))}</pre></div>`);
    }
    if (snap.publicationRetry) {
      const r = snap.publicationRetry;
      blocks.push(`<div class="extra-block"><h4>发布重试（publication_retry）</h4><pre>${esc(JSON.stringify(r, null, 2))}</pre></div>`);
    }
    if (snap.phone && Object.keys(snap.phone).length) {
      blocks.push(`<div class="extra-block"><h4>手机状态（status）</h4><pre>${esc(JSON.stringify(snap.phone, null, 2))}</pre></div>`);
    }
    if (snap.discovery && Object.keys(snap.discovery).length) {
      blocks.push(`<div class="extra-block"><h4>发现状态（discovery_status）</h4><pre>${esc(JSON.stringify(snap.discovery, null, 2))}</pre></div>`);
    }
    if (!blocks.length) {
      el.className = 'extra-box muted';
      el.textContent = '暂无 status / published 事件。';
    } else {
      el.className = 'extra-box';
      el.innerHTML = blocks.join('');
    }
  }

  // ---------------------------------------------------------------- logs
  async function loadLogs() {
    try {
      const [backend, protocol] = await Promise.all([
        api('logs?source=backend&lines=200'),
        api('logs?source=protocol&lines=200')
      ]);
      const bEl = $('#backend-log');
      if (bEl) bEl.textContent = (backend.lines && backend.lines.length) ? backend.lines.join('\n') : '（日志为空）';
      setText('backend-log-meta', `${backend.file || 'pengpai-win.log'} · ${backend.count || 0} 行${backend.truncated ? ' · 已截断' : ''}`);
      const pEl = $('#protocol-log');
      if (pEl) pEl.textContent = (protocol.lines && protocol.lines.length) ? protocol.lines.join('\n') : '（暂无）';
      setText('protocol-log-meta', `${protocol.count || 0} 行${protocol.truncated ? ' · 已截断' : ''} · 仅本次进程内存`);
      [bEl, pEl].forEach((el) => { if (el) el.scrollTop = el.scrollHeight; });
    } catch (err) {
      if (err.status !== 401) toast(`读取日志失败：${err.message}`, 'error');
    }
  }

  // ---------------------------------------------------------------- retention & cleanup
  function normalizeSettings(data) {
    let s = data;
    if (s && typeof s === 'object' && !Array.isArray(s) && s.retention === undefined && s.settings && typeof s.settings === 'object' && !Array.isArray(s.settings)) s = s.settings;
    if (!s || typeof s !== 'object' || Array.isArray(s)) return null;
    const out = Object.assign({}, s);
    if (out.retention !== undefined) {
      const n = Number(out.retention);
      out.retention = Number.isFinite(n) ? Math.max(0, Math.min(100, Math.round(n))) : 0;
    }
    if (out.autoCleanup !== undefined) out.autoCleanup = !!out.autoCleanup;
    if (out.notify !== undefined) out.notify = !!out.notify;
    if (out.cleanupTime !== undefined && out.cleanupTime !== null) out.cleanupTime = String(out.cleanupTime).trim();
    return out;
  }
  function populateSettingsForm(s) {
    if (!s) return;
    const ri = $('#retention-input');
    if (ri) {
      const n = Number(s.retention);
      ri.value = Number.isFinite(n) ? String(Math.max(0, Math.min(100, Math.round(n)))) : '7';
    }
    const ac = $('#auto-cleanup-check');
    if (ac) ac.checked = !!s.autoCleanup;
    const ti = $('#cleanup-time-input');
    if (ti) {
      const t = String(s.cleanupTime === undefined || s.cleanupTime === null ? '' : s.cleanupTime).trim();
      ti.value = /^([01]\d|2[0-3]):[0-5]\d/.test(t) ? t.slice(0, 5) : '03:30';
    }
    const nc = $('#notify-check');
    if (nc) nc.checked = !!s.notify;
  }
  function applySettings(data, opts = {}) {
    const s = normalizeSettings(data);
    if (!s) return false;
    state.settings = Object.assign({}, state.settings || {}, s);
    state.settingsLoaded = true;
    state.retentionUnavailable = false;
    const shouldPopulate = opts.populate === true ? true : (opts.populate === false ? false : !state.settingsDirty);
    if (shouldPopulate) populateSettingsForm(state.settings);
    renderSettingsStatus();
    updateRetentionButtons();
    return true;
  }
  function lastCleanupStateLabel(value) {
    const s = String(value === undefined || value === null ? '' : value);
    if (s === 'completed') return '已完成';
    if (s === 'partial') return '部分完成（部分旧备份未能移入回收站）';
    if (s === 'failed') return '失败';
    if (s === 'skipped') return '已跳过（当时没有可用的备份目录）';
    return s || '—';
  }
  function fmtCleanupSummary(value) {
    if (value === null || value === undefined || value === '') return '—';
    if (typeof value === 'string') return value;
    if (typeof value === 'number') return String(value);
    if (typeof value === 'object') {
      const moved = firstDefined(value.moved, value.movedCount, value.movedRecords, value.removed, value.removedRecords, value.records, value.count, value.eligibleCount);
      const bytes = firstDefined(value.movedBytes, value.bytes, value.freedBytes, value.sizeBytes);
      const at = firstDefined(value.at, value.time, value.when, value.finishedAt, value.completedAt, value.lastCleanupAt);
      const parts = [];
      if (moved !== undefined) parts.push(`移入回收站 ${moved} 条`);
      if (bytes !== undefined) parts.push(`合计 ${fmtBytes(bytes)}`);
      if (at !== undefined) parts.push(fmtTime(at));
      if (value.state) parts.push(lastCleanupStateLabel(value.state));
      if (value.message) parts.push(String(value.message));
      if (value.summary) parts.push(String(value.summary));
      if (value.error) parts.push(`错误：${value.error}`);
      if (parts.length) return parts.join(' · ');
      try { return JSON.stringify(value); } catch (err) { return String(value); }
    }
    return String(value);
  }
  function renderSettingsStatus() {
    if (!document.getElementById('panel-retention')) return;
    const loaded = state.settingsLoaded;
    const s = state.settings || {};
    const retention = asNumber(s.retention, 7);
    const auto = !!s.autoCleanup;
    const badge = $('#retention-mode-badge');
    if (badge) {
      if (!loaded) { badge.textContent = '—'; badge.className = 'badge'; }
      else if (retention === 0) { badge.textContent = '永久保留'; badge.className = 'badge'; }
      else if (auto) { badge.textContent = '自动清理已开启'; badge.className = 'badge ok'; }
      else { badge.textContent = '自动清理已关闭'; badge.className = 'badge warn'; }
    }
    let nextText = '—';
    if (loaded) {
      if (retention === 0) nextText = '保留份数为 0，不执行自动清理';
      else if (!auto) nextText = '未开启自动清理';
      else if (s.nextCleanupAt !== undefined && s.nextCleanupAt !== null && s.nextCleanupAt !== '') nextText = fmtTime(s.nextCleanupAt);
      else nextText = '已开启，等待后端调度';
    }
    setText('retention-next-cleanup', nextText);
    setText('retention-last-cleanup', loaded ? (s.lastCleanupAt !== undefined && s.lastCleanupAt !== null && s.lastCleanupAt !== '' ? fmtTime(s.lastCleanupAt) : '尚未执行过清理') : '—');
    setText('retention-last-state', loaded ? lastCleanupStateLabel(s.lastCleanupState) : '—');
    setText('retention-last-summary', loaded ? fmtCleanupSummary(s.lastCleanupSummary) : '—');
    let policyText = '—';
    if (loaded) {
      policyText = retention === 0
        ? '永久保留，不自动删除任何备份'
        : `每台设备每种类型保留最近 ${retention} 份完整备份，其余最旧的完整备份移入回收站`;
    }
    setText('retention-policy-text', policyText);
    setText('retention-updated-at', loaded ? `读取于 ${fmtClock(new Date().toISOString())}` : '—');
    setText('retention-save-state', state.settingsBusy ? '正在保存…' : state.settingsDirty ? '有未保存的更改' : loaded ? '已同步' : '—');
  }
  function updateRetentionButtons() {
    if (!document.getElementById('panel-retention')) return;
    const unavailable = !!state.retentionUnavailable;
    const save = $('#btn-save-retention');
    if (save) save.disabled = unavailable || state.settingsBusy || (state.loading.settings && !state.settingsLoaded);
    const preview = $('#btn-preview-cleanup');
    if (preview) {
      preview.disabled = unavailable || state.previewBusy || state.cleanupBusy;
      preview.textContent = state.previewBusy ? '预览中…' : '预览清理';
    }
    const run = $('#btn-run-cleanup');
    if (run) {
      run.disabled = unavailable || state.cleanupBusy || state.previewBusy;
      run.textContent = state.cleanupBusy ? '清理中…' : '立即清理';
    }
  }
  function markSettingsDirty() {
    if (state.settingsBusy) return;
    state.settingsDirty = true;
    setText('retention-save-state', '有未保存的更改');
  }
  function settingsPayloadFromForm() {
    const retentionInput = $('#retention-input');
    const auto = $('#auto-cleanup-check');
    const timeEl = $('#cleanup-time-input');
    const notifyEl = $('#notify-check');
    const raw = retentionInput ? String(retentionInput.value).trim() : '';
    if (!/^\d+$/.test(raw)) return { error: '保留份数必须是 0–100 的整数（0 表示永久保留）', focus: 'retention-input' };
    const retention = Number(raw);
    if (!Number.isInteger(retention) || retention < 0 || retention > 100) {
      return { error: '保留份数必须是 0–100 的整数（0 表示永久保留）', focus: 'retention-input' };
    }
    const autoCleanup = !!(auto && auto.checked);
    const notify = !!(notifyEl && notifyEl.checked);
    const cleanupTime = timeEl ? String(timeEl.value || '').trim() : '';
    if (cleanupTime && !/^([01]\d|2[0-3]):[0-5]\d$/.test(cleanupTime)) {
      return { error: '每日清理时间格式应为 HH:MM（例如 03:30）', focus: 'cleanup-time-input' };
    }
    if (!cleanupTime && autoCleanup) {
      return { error: '开启自动清理时，请填写有效的每日清理时间（HH:MM）', focus: 'cleanup-time-input' };
    }
    const payload = { retention, autoCleanup, notify };
    // cleanupTime is optional in the backend patch contract; only omit it when
    // the time field was deliberately cleared while auto cleanup is off.
    if (cleanupTime) payload.cleanupTime = cleanupTime;
    return { payload };
  }
  async function loadSettings(opts = {}) {
    if (state.loading.settings) return;
    state.loading.settings = true;
    updateRetentionButtons();
    try {
      const data = await api('settings');
      const populate = opts.populate !== undefined ? opts.populate : !state.settingsDirty;
      const ok = applySettings(data, { populate });
      if (!ok) throw new Error('自动保留设置响应格式异常');
      showPanelNotice('retention-notice', '');
      state.retentionUnavailable = false;
    } catch (err) {
      if (err.status === 401) return;
      if (isUnsupportedError(err)) {
        state.retentionUnavailable = true;
        showPanelNotice('retention-notice', `此版本后端未提供自动保留与清理能力（${err.message}）`, 'warn');
      } else {
        showPanelNotice('retention-notice', `读取自动保留设置失败：${err.message}`, 'error');
        if (!opts.silent) toast(`读取自动保留设置失败：${err.message}`, 'error');
      }
      renderSettingsStatus();
    } finally {
      state.loading.settings = false;
      updateRetentionButtons();
    }
  }
  async function saveSettings() {
    if (state.settingsBusy) return;
    const parsed = settingsPayloadFromForm();
    if (parsed.error) {
      toast(parsed.error, 'error');
      const focusEl = parsed.focus && document.getElementById(parsed.focus);
      if (focusEl) focusEl.focus();
      return;
    }
    state.settingsBusy = true;
    updateRetentionButtons();
    setText('retention-save-state', '正在保存…');
    try {
      const resp = await api('settings', { method: 'PUT', body: parsed.payload });
      state.settingsDirty = false;
      state.retentionUnavailable = false;
      const normalized = normalizeSettings(resp);
      const hasFields = normalized && ['retention', 'autoCleanup', 'cleanupTime', 'notify'].some((k) => normalized[k] !== undefined);
      if (hasFields) {
        applySettings(normalized, { populate: true });
      } else {
        // Tolerate {"ok":true}-style acknowledgements: merge submitted values,
        // then fetch the server-computed schedule fields below.
        state.settings = Object.assign({}, state.settings || {}, parsed.payload);
        state.settingsLoaded = true;
        populateSettingsForm(state.settings);
        renderSettingsStatus();
      }
      showPanelNotice('retention-notice', '');
      toast('自动保留设置已保存', 'ok');
      if (!normalized || normalized.nextCleanupAt === undefined) {
        await loadSettings({ silent: true, populate: true });
      }
      if (state.cleanupPreview) await loadCleanupPreview({ silent: true });
    } catch (err) {
      if (err.status !== 401) {
        if (isUnsupportedError(err)) {
          state.retentionUnavailable = true;
          showPanelNotice('retention-notice', `此版本后端未提供自动保留设置（${err.message}）`, 'warn');
        } else {
          showPanelNotice('retention-notice', `保存自动保留设置失败：${err.message}`, 'error');
        }
        toast(`保存自动保留设置失败：${err.message}`, 'error');
      }
    } finally {
      state.settingsBusy = false;
      updateRetentionButtons();
      setText('retention-save-state', state.settingsDirty ? '有未保存的更改' : state.settingsLoaded ? '已同步' : '—');
    }
  }
  function policyTextFromRetention(retention) {
    const n = asNumberOrNull(retention);
    if (n === null) return '';
    if (n <= 0) return '保留份数为 0，不自动删除任何备份';
    return `每台设备每种类型保留最近 ${n} 份完整备份，其余最旧的完整备份移入回收站`;
  }
  function fmtPolicy(policy) {
    if (policy === null || policy === undefined || policy === '') return '';
    if (typeof policy === 'string') return policy;
    if (typeof policy === 'object') {
      const parts = [];
      if (policy.name || policy.id || policy.kind) parts.push(String(policy.name || policy.id || policy.kind));
      if (policy.retention !== undefined) parts.push(`保留 ${policy.retention} 份`);
      if (policy.description || policy.message) parts.push(String(policy.description || policy.message));
      if (parts.length) return parts.join(' · ');
      try { return JSON.stringify(policy); } catch (err) { return ''; }
    }
    return String(policy);
  }
  function cleanupKindText(c) {
    if (c.kindLabel) return String(c.kindLabel);
    if (c.kind === 'app') return '应用备份';
    if (c.kind === 'all') return '全部备份';
    return c.kind ? String(c.kind) : '—';
  }
  function normalizeCleanupPreview(data) {
    let raw = data;
    if (Array.isArray(raw)) raw = { candidates: raw };
    raw = raw && typeof raw === 'object' ? raw : {};
    let list = [];
    if (Array.isArray(raw.candidates)) list = raw.candidates;
    else if (Array.isArray(raw.eligibleRecords)) list = raw.eligibleRecords;
    else if (Array.isArray(raw.records)) list = raw.records;
    else if (Array.isArray(raw.entries)) list = raw.entries;
    const candidates = list.filter((c) => c && typeof c === 'object').map((c) => ({
      id: c.id !== undefined && c.id !== null ? c.id : (c.recordId !== undefined && c.recordId !== null ? c.recordId : ''),
      name: c.name || c.recordName || c.title || '',
      deviceName: c.deviceName || c.device || '',
      deviceId: c.deviceId || '',
      kind: c.kind || '',
      kindLabel: c.kindLabel || '',
      sizeBytes: asNumber(firstDefined(c.sizeBytes, c.bytes, c.size), 0),
      createdAt: firstDefined(c.createdAt, c.backupAt, c.time, '')
    }));
    let eligibleCount = countNum(firstDefined(raw.eligibleCount, raw.candidateCount, raw.count, raw.recordsCount, raw.candidatesCount));
    if (eligibleCount === null && typeof raw.eligibleRecords === 'number') eligibleCount = raw.eligibleRecords;
    if (eligibleCount === null) eligibleCount = candidates.length;
    let bytes = asNumberOrNull(firstDefined(raw.eligibleBytes, raw.bytes, raw.freedBytes, raw.bytesFreed, raw.totalBytes, raw.sizeBytes));
    if (bytes === null) bytes = candidates.reduce((sum, c) => sum + c.sizeBytes, 0);
    return {
      policy: raw.policy !== undefined ? raw.policy : '',
      retention: raw.retention !== undefined ? raw.retention : (state.settings ? state.settings.retention : undefined),
      generatedAt: raw.generatedAt,
      selected: raw.selected || '',
      warnings: Array.isArray(raw.warnings) ? raw.warnings : [],
      candidates,
      eligibleRecords: eligibleCount,
      bytes
    };
  }
  function renderCleanupPreview(preview, err) {
    if (!document.getElementById('panel-retention')) return;
    const meta = $('#cleanup-preview-meta');
    const summary = $('#cleanup-preview-summary');
    const empty = $('#cleanup-preview-empty');
    const wrap = $('#cleanup-preview-wrap');
    const body = $('#cleanup-preview-body');
    const warnEl = $('#cleanup-preview-warnings');
    if (!preview) {
      if (warnEl) { warnEl.hidden = true; warnEl.textContent = ''; }
      if (meta) meta.textContent = err ? '预览失败' : '尚未预览';
      if (summary) { summary.hidden = true; summary.innerHTML = ''; }
      if (wrap) wrap.hidden = true;
      if (body) body.innerHTML = '';
      if (empty) {
        if (err) {
          empty.hidden = false;
          empty.innerHTML = `<strong>无法读取清理预览</strong>${esc(err.message || '请求失败')}`;
        } else {
          empty.hidden = true;
          empty.innerHTML = '';
        }
      }
      return;
    }
    if (warnEl) {
      if (preview.warnings.length) {
        warnEl.hidden = false;
        warnEl.className = 'notice notice-warn';
        warnEl.textContent = `预览提示：${preview.warnings.join('；')}`;
      } else { warnEl.hidden = true; warnEl.textContent = ''; }
    }
    const count = preview.eligibleRecords;
    const bytes = preview.bytes;
    const listed = preview.candidates.length;
    if (meta) meta.textContent = `可清理 ${count} 条 · 合计 ${fmtBytes(bytes)}`;
    if (summary) {
      const policyText = fmtPolicy(preview.policy) || policyTextFromRetention(preview.retention);
      summary.hidden = false;
      summary.innerHTML = [
        `<span>可移入回收站 <strong>${esc(count)}</strong> 条旧备份</span>`,
        `<span>合计大小 <strong>${esc(fmtBytes(bytes))}</strong></span>`,
        `<span>保留份数 <strong>${esc(preview.retention !== undefined && preview.retention !== null ? preview.retention : '—')}</strong></span>`,
        policyText ? `<span class="cleanup-summary-policy">策略：${esc(policyText)}。移入回收站不会立即释放磁盘空间，彻底清除后才会释放。</span>` : '',
        count !== listed ? `<span class="cleanup-summary-policy">后端统计可清理 ${esc(count)} 条；本次明细列出 ${esc(listed)} 条。</span>` : ''
      ].join('');
    }
    if (!listed) {
      if (wrap) wrap.hidden = true;
      if (body) body.innerHTML = '';
      if (empty) {
        empty.hidden = false;
        if (count > 0) {
          empty.innerHTML = `<strong>预览未返回候选明细</strong>后端报告有 ${esc(count)} 条可清理记录（合计 ${esc(fmtBytes(bytes))}），但未列出明细；仍可执行「立即清理」。`;
        } else {
          empty.innerHTML = '<strong>没有需要清理的旧备份</strong>按当前保留策略，所有设备与类型的完整备份都在保留份数内；未完成或正在接收的备份不会被清理。';
        }
      }
      return;
    }
    if (empty) { empty.hidden = true; empty.innerHTML = ''; }
    if (wrap) wrap.hidden = false;
    if (body) {
      body.innerHTML = preview.candidates.map((c) => {
        const kindClass = c.kind === 'app' ? ' app' : '';
        const dev = c.deviceName || c.deviceId || '未命名设备';
        return `<tr data-record-id="${esc(c.id)}">
          <td data-label="设备"><div><strong>${esc(dev)}</strong>${c.deviceId ? `<span class="sub mono">${esc(c.deviceId)}</span>` : ''}</div></td>
          <td data-label="类型"><span class="kind-badge${kindClass}">${esc(cleanupKindText(c))}</span></td>
          <td data-label="备份名称"><span class="mono small">${esc(c.name || c.id || '—')}</span></td>
          <td data-label="备份时间">${esc(fmtTime(c.createdAt))}</td>
          <td data-label="大小" class="num">${esc(fmtBytes(c.sizeBytes))}</td>
        </tr>`;
      }).join('');
    }
  }
  async function loadCleanupPreview(opts = {}) {
    if (state.previewBusy) return null;
    if (state.retentionUnavailable) {
      toast('此版本后端未提供自动保留与清理能力', 'error');
      return null;
    }
    state.previewBusy = true;
    updateRetentionButtons();
    try {
      const data = await api('cleanup/preview');
      const preview = normalizeCleanupPreview(data);
      state.cleanupPreview = preview;
      state.retentionUnavailable = false;
      renderCleanupPreview(preview);
      return preview;
    } catch (err) {
      if (err.status === 401) return null;
      state.cleanupPreview = null;
      renderCleanupPreview(null, err);
      if (isUnsupportedError(err)) {
        state.retentionUnavailable = true;
        showPanelNotice('retention-notice', `此版本后端未提供清理预览与清理能力（${err.message}）`, 'warn');
      } else {
        showPanelNotice('retention-notice', `读取清理预览失败：${err.message}`, 'error');
        if (!opts.silent) toast(`读取清理预览失败：${err.message}`, 'error');
      }
      return null;
    } finally {
      state.previewBusy = false;
      updateRetentionButtons();
    }
  }
  function cleanupResultText(data, preview) {
    const d = data && typeof data === 'object' ? data : {};
    if (typeof d.summary === 'string' && d.summary.trim()) return d.summary.trim();
    if (typeof d.message === 'string' && d.message.trim()) return d.message.trim();
    if (typeof d.error === 'string' && d.error.trim() && d.moved === undefined && !(Array.isArray(d.results) && d.results.length)) {
      return `清理失败：${d.error.trim()}`;
    }
    let moved = firstDefined(d.moved, d.movedCount, d.movedRecords, d.removedRecords, d.removed, d.count);
    if (moved === undefined && Array.isArray(d.movedIds)) moved = d.movedIds.length;
    if (moved === undefined && Array.isArray(d.results)) moved = d.results.filter((r) => r && r.ok !== false && !r.error).length;
    if (moved === undefined && Array.isArray(d.trash)) moved = d.trash.length;
    if (moved === undefined) moved = preview ? preview.eligibleRecords : 0;
    let bytes = firstDefined(d.movedBytes, d.bytes, d.freedBytes, d.bytesFreed, d.sizeBytes);
    if (bytes === undefined) bytes = preview ? preview.bytes : 0;
    const failed = asNumber(d.failed, 0);
    let text = `已移入回收站 ${moved} 条旧备份`;
    if (asNumber(bytes) > 0) text += `（合计 ${fmtBytes(bytes)}）`;
    if (failed > 0) text += `，${failed} 条失败`;
    if (typeof d.error === 'string' && d.error.trim()) text += `：${d.error.trim()}`;
    return text;
  }
  async function runCleanupFlow() {
    if (state.cleanupBusy || state.previewBusy) return;
    if (state.retentionUnavailable) {
      toast('此版本后端未提供自动保留与清理能力', 'error');
      return;
    }
    const preview = await loadCleanupPreview();
    if (!preview) return;
    const count = preview.eligibleRecords;
    const bytes = preview.bytes;
    const dirtyNote = state.settingsDirty ? '表单中有未保存的更改，本次清理仍按已保存的保留策略执行。' : '';
    let message;
    if (count > 0) {
      message = `将按已保存的保留策略把 ${count} 条旧备份（合计约 ${fmtBytes(bytes)}）移入回收站 .guicang-trash。清理不会直接永久删除文件；完成后可在「备份记录 → 回收站」还原或彻底清除，彻底清除后不可恢复。${dirtyNote}`;
    } else {
      message = `按当前已保存的保留策略，没有需要清理的旧备份。继续将执行一次清理（不会移动任何备份），并在「任务」中生成一条清理任务记录。${dirtyNote}`;
    }
    askConfirm({
      title: '立即清理旧备份',
      confirmLabel: '立即清理',
      message,
      onConfirm: async () => { await runCleanupNow(); }
    });
  }
  async function runCleanupNow() {
    state.cleanupBusy = true;
    updateRetentionButtons();
    try {
      const data = await api('cleanup', { method: 'POST', body: {} });
      const d = data && typeof data === 'object' ? data : {};
      const text = cleanupResultText(d, state.cleanupPreview);
      const st = String(d.state || '');
      if (st === 'completed' || (!st && d.ok !== false)) toast(text || '清理完成', 'ok');
      else if (st === 'cancelled' || st === 'canceled') toast(text || '清理任务已取消', 'info');
      else toast(text || '清理未完全成功', 'error');
      showPanelNotice('retention-notice', '');
      await Promise.allSettled([
        loadRecords(), loadTrash(), loadTasks({ silent: true }), loadStorage(),
        loadCleanupPreview({ silent: true }),
        loadSettings({ silent: true, populate: !state.settingsDirty })
      ]);
    } finally {
      state.cleanupBusy = false;
      updateRetentionButtons();
      setText('retention-save-state', state.settingsBusy ? '正在保存…' : state.settingsDirty ? '有未保存的更改' : state.settingsLoaded ? '已同步' : '—');
    }
  }

  // ---------------------------------------------------------------- tasks
  function taskKindLabel(task) {
    const kind = task && task.kind !== undefined && task.kind !== null ? String(task.kind) : '';
    return TASK_KIND_LABELS[kind] || (kind ? `其他任务（${kind}）` : '任务');
  }
  function taskStateLabel(task) {
    const st = task && task.state !== undefined && task.state !== null ? String(task.state) : '';
    return TASK_STATE_LABELS[st] || st || '未知状态';
  }
  function isTaskActive(task) {
    const st = task && task.state !== undefined && task.state !== null ? String(task.state) : '';
    return TASK_ACTIVE_STATES.includes(st);
  }
  function isTaskTerminal(task) {
    const st = task && task.state !== undefined && task.state !== null ? String(task.state) : '';
    return TASK_TERMINAL_STATES.includes(st);
  }
  function taskStateTone(task) {
    const st = String((task && task.state) || '');
    if (st === 'completed') return 'ok';
    if (st === 'failed') return 'bad';
    if (st === 'partial' || st === 'paused') return 'warn';
    if (TASK_ACTIVE_STATES.includes(st)) return 'accent';
    return 'idle';
  }
  function taskRowTone(task) {
    const st = String((task && task.state) || '');
    if (TASK_ACTIVE_STATES.includes(st)) return 'active';
    if (st === 'failed') return 'bad';
    if (st === 'partial' || st === 'paused') return 'attention';
    return 'idle';
  }
  function taskProgressInfo(task) {
    const st = String(task.state || '');
    const kind = String(task.kind || '');
    const active = isTaskActive(task);
    const bytes = Math.max(0, asNumber(task.bytes, 0));
    const total = Math.max(0, asNumber(task.totalBytes, 0));
    const rawPercent = task.percent;
    let pct = null;
    if (rawPercent !== undefined && rawPercent !== null && rawPercent !== '' && Number.isFinite(Number(rawPercent))) pct = Number(rawPercent);
    const tone = taskStateTone(task);
    if (total > 0) {
      if (pct === null) pct = (bytes / total) * 100;
      if (st === 'completed') pct = 100;
      pct = Math.max(0, Math.min(100, pct));
      const rounded = Math.round(pct);
      return { showBar: true, indeterminate: false, percent: rounded, tone, text: `${rounded}% · ${fmtBytes(bytes)} / ${fmtBytes(total)}` };
    }
    if (st === 'completed') {
      if (bytes > 0 || (pct !== null && pct > 0)) {
        return { showBar: true, indeterminate: false, percent: 100, tone: 'ok', text: bytes > 0 ? `100% · ${fmtBytes(bytes)}` : '100%' };
      }
      return { showBar: false, indeterminate: false, percent: null, tone: 'ok', text: '' };
    }
    if (pct !== null && pct > 0) {
      const rounded = Math.round(Math.max(0, Math.min(100, pct)));
      let text = `${rounded}%`;
      if (bytes > 0) text += ` · ${kind === 'backup' ? '已接收' : '已处理'} ${fmtBytes(bytes)}`;
      return { showBar: true, indeterminate: false, percent: rounded, tone, text };
    }
    if (active) {
      // Active task without a known total: use the native indeterminate
      // <progress> rendering instead of an inline width (strict CSP).
      const text = bytes > 0 ? `${kind === 'backup' ? '已接收' : '已处理'} ${fmtBytes(bytes)}` : '';
      return { showBar: true, indeterminate: true, percent: null, tone, text };
    }
    if (bytes > 0) {
      return { showBar: false, indeterminate: false, percent: null, tone, text: `${kind === 'backup' ? '已接收' : '已处理'} ${fmtBytes(bytes)}` };
    }
    return { showBar: false, indeterminate: false, percent: null, tone, text: '' };
  }
  function taskProgressHtml(task) {
    const info = taskProgressInfo(task);
    const hasSummary = task.summary !== undefined && task.summary !== null && String(task.summary).trim() !== '';
    const parts = [];
    if (info.showBar) {
      const bar = info.indeterminate
        ? '<progress class="task-progress" aria-label="任务进度（进行中）"></progress>'
        : `<progress class="task-progress" max="100" value="${esc(info.percent)}" data-tone="${esc(info.tone)}" aria-label="任务进度"></progress>`;
      const text = info.text || (info.indeterminate ? '等待进度数据' : '');
      parts.push(`<div class="task-progress-row">${bar}${text ? `<span class="task-progress-text">${esc(text)}</span>` : ''}</div>`);
    } else if (info.text) {
      parts.push(`<div class="task-progress-row"><span class="task-progress-text">${esc(info.text)}</span></div>`);
    }
    if (hasSummary) parts.push(`<p class="task-summary">${esc(String(task.summary).trim())}</p>`);
    return parts.join('');
  }
  function taskExplicitActions(task) {
    if (!task) return null;
    let raw;
    if (task.allowedActions !== undefined) raw = task.allowedActions;
    else if (task.availableActions !== undefined) raw = task.availableActions;
    else if (task.actions !== undefined) raw = task.actions;
    else return null;
    if (raw === null) return null;
    const names = [];
    if (Array.isArray(raw)) {
      raw.forEach((item) => {
        if (typeof item === 'string') names.push(item);
        else if (item && typeof item === 'object') {
          const n = item.action || item.name || item.id || item.type;
          if (n) names.push(String(n));
        }
      });
      return names;
    }
    if (raw && typeof raw === 'object') {
      if (Array.isArray(raw.allowed)) return taskExplicitActions({ allowedActions: raw.allowed });
      Object.keys(raw).forEach((k) => { if (raw[k] === true) names.push(k); });
      return names;
    }
    return null;
  }
  function taskFlag(task, name) {
    const keys = name === 'cancel' ? ['canCancel', 'cancellable'] : name === 'retry' ? ['canRetry', 'retryable'] : name === 'delete' ? ['canDelete', 'deletable'] : [];
    for (let i = 0; i < keys.length; i++) {
      if (typeof task[keys[i]] === 'boolean') return task[keys[i]];
    }
    return null;
  }
  function taskActionsFor(task) {
    if (!task || !task.id) return [];
    const st = String(task.state || '');
    const kind = String(task.kind || '');
    const active = isTaskActive(task);
    const terminal = isTaskTerminal(task);
    const explicit = taskExplicitActions(task);
    const allowed = (name, derived) => {
      const flag = taskFlag(task, name);
      if (flag !== null) return flag;
      if (explicit !== null) return explicit.includes(name);
      return derived;
    };
    // Backend contract: cancel is accepted for active tasks (surface it for
    // backup/cleanup); retry only for cleanup tasks in failed/partial/cancelled;
    // delete only for terminal tasks. None of these touch backup files.
    const cancelDerived = active && (kind === 'backup' || kind === 'cleanup');
    const retryDerived = kind === 'cleanup' && TASK_RETRYABLE_STATES.includes(st);
    const deleteDerived = terminal;
    const actions = [];
    if (allowed('cancel', cancelDerived)) actions.push({ action: 'cancel', label: '取消任务', title: '取消此任务（不会删除已接收的备份文件）', cls: 'btn tiny ghost' });
    if (allowed('retry', retryDerived)) actions.push({ action: 'retry', label: '重试', title: '按当前保留策略重新执行该清理任务', cls: 'btn tiny' });
    if (deleteDerived && allowed('delete', true)) actions.push({ action: 'delete', label: '删除记录', title: '仅删除任务记录，备份文件保留', cls: 'btn tiny danger-ghost' });
    return actions;
  }
  function taskActionsHtml(task) {
    const id = task && task.id !== undefined && task.id !== null ? String(task.id) : '';
    if (!id) return '';
    const anyBusy = Object.keys(state.taskBusy || {}).some((k) => k.indexOf(id + ':') === 0);
    return taskActionsFor(task).map((a) => {
      const busy = !!state.taskBusy[`${id}:${a.action}`];
      const disabled = busy || anyBusy;
      return `<button class="${a.cls}" type="button" data-action="task-${a.action}" data-id="${esc(id)}" title="${esc(a.title)}"${disabled ? ' disabled' : ''}>${busy ? '处理中…' : esc(a.label)}</button>`;
    }).join('');
  }
  function taskItemHtml(task) {
    const id = task.id !== undefined && task.id !== null ? String(task.id) : '';
    const kindText = taskKindLabel(task);
    const stateText = taskStateLabel(task);
    const tone = taskStateTone(task);
    const rowTone = taskRowTone(task);
    const title = task.title !== undefined && task.title !== null && String(task.title).trim() ? String(task.title).trim() : kindText;
    const meta = [];
    meta.push(`<span>类型：${esc(kindText)}</span>`);
    meta.push(`<span>创建：${esc(fmtTime(task.createdAt))}</span>`);
    if (task.updatedAt !== undefined && task.updatedAt !== null && task.updatedAt !== '') meta.push(`<span>更新：${esc(fmtTime(task.updatedAt))}</span>`);
    if (task.completedAt !== undefined && task.completedAt !== null && task.completedAt !== '') meta.push(`<span>结束：${esc(fmtTime(task.completedAt))}</span>`);
    if (task.deviceId) meta.push(`<span class="mono">设备 ${esc(task.deviceId)}</span>`);
    if (task.recordId) meta.push(`<span class="mono">记录 ${esc(task.recordId)}</span>`);
    const errorHtml = task.error ? `<p class="task-error" role="status">${esc(task.error)}</p>` : '';
    const actions = taskActionsHtml(task);
    return `<article class="task-item" data-task-id="${esc(id)}" data-kind="${esc(task.kind || '')}" data-state="${esc(task.state || '')}" data-tone="${esc(rowTone)}">
      <div class="task-head">
        <span class="task-title">${esc(title)}</span>
        <span class="task-badges"><span class="kind-badge">${esc(kindText)}</span><span class="${badgeClass(tone)}">${esc(stateText)}</span></span>
      </div>
      <div class="task-meta">${meta.join('')}</div>
      ${taskProgressHtml(task)}
      ${errorHtml}
      ${actions ? `<div class="task-actions">${actions}</div>` : ''}
    </article>`;
  }
  function normalizeTasksPayload(data) {
    let list = [];
    let counts = null;
    if (Array.isArray(data)) list = data;
    else if (data && typeof data === 'object') {
      list = Array.isArray(data.tasks) ? data.tasks : Array.isArray(data.items) ? data.items : [];
      counts = data.counts && typeof data.counts === 'object' ? data.counts : null;
    }
    list = list.filter((t) => t && typeof t === 'object').map((t) => Object.assign({}, t, {
      id: t.id !== undefined && t.id !== null ? String(t.id) : ''
    }));
    return { tasks: list, counts };
  }
  function renderTasks(data, err) {
    if (!document.getElementById('panel-tasks')) return;
    const activeEl = $('#tasks-active-list');
    const histEl = $('#tasks-history-list');
    if (err) {
      const unsupported = isUnsupportedError(err);
      showPanelNotice('tasks-notice', unsupported ? `此版本后端未提供任务列表（${err.message || '请求失败'}）` : `读取任务列表失败：${err.message || '请求失败'}`, unsupported ? 'warn' : 'error');
      if (!state.tasks) {
        if (activeEl) activeEl.innerHTML = '<p class="empty">任务列表暂不可用。</p>';
        if (histEl) histEl.innerHTML = '<p class="empty">任务列表暂不可用。</p>';
        setText('tasks-summary', '—');
        setText('tasks-updated-at', '—');
        setText('tasks-active-count', '0');
        setText('tasks-history-count', '0');
      }
      return;
    }
    showPanelNotice('tasks-notice', '');
    const tasks = Array.isArray(data.tasks) ? data.tasks.filter((t) => t && typeof t === 'object') : [];
    const counts = data.counts && typeof data.counts === 'object' ? data.counts : {};
    const active = tasks.filter(isTaskActive).sort((a, b) => asNumber(b.createdAt, 0) - asNumber(a.createdAt, 0));
    const history = tasks.filter((t) => !isTaskActive(t)).sort((a, b) => asNumber(b.createdAt, 0) - asNumber(a.createdAt, 0));
    const activeCount = countNum(counts.active);
    const historyCount = countNum(firstDefined(counts.terminal, counts.history, counts.done, counts.finished));
    const totalCount = countNum(firstDefined(counts.total, counts.all));
    const ac = activeCount !== null ? activeCount : active.length;
    const hc = historyCount !== null ? historyCount : history.length;
    const tc = totalCount !== null ? totalCount : tasks.length;
    setText('tasks-summary', `进行中 ${ac} · 历史 ${hc} · 共 ${tc}`);
    setText('tasks-updated-at', `刷新于 ${fmtClock(new Date().toISOString())}`);
    setText('tasks-active-count', String(ac));
    setText('tasks-history-count', String(hc));
    if (activeEl) {
      activeEl.innerHTML = active.length
        ? active.map(taskItemHtml).join('')
        : '<p class="muted small">当前没有进行中的任务。手机开始备份或后台执行清理时，任务会显示在这里。</p>';
    }
    if (histEl) {
      histEl.innerHTML = history.length
        ? history.map(taskItemHtml).join('')
        : '<p class="muted small">暂无历史任务。已结束的备份、清理与还原任务会显示在这里。</p>';
    }
  }
  function findTask(id) {
    return (state.tasks || []).find((t) => String(t.id) === String(id));
  }
  function renderCurrentTasks() {
    if (!document.getElementById('panel-tasks')) return;
    if (state.tasks !== null) renderTasks({ tasks: state.tasks, counts: state.tasksCounts });
    else if (state.tasksError) renderTasks(null, state.tasksError);
  }
  async function loadTasks(opts = {}) {
    if (state.loading.tasks && !opts.force) return;
    const epoch = state.tasksEpoch;
    const reqId = ++state.tasksReqSeq;
    state.loading.tasks = true;
    try {
      const data = await api('tasks');
      if (epoch !== state.tasksEpoch || reqId !== state.tasksReqSeq) return;
      const norm = normalizeTasksPayload(data);
      state.tasks = norm.tasks;
      state.tasksCounts = norm.counts;
      state.tasksLoaded = true;
      state.tasksError = null;
      renderTasks(norm);
      renderOverviewIfVisible();
    } catch (err) {
      if (err.status === 401) return;
      if (epoch !== state.tasksEpoch || reqId !== state.tasksReqSeq) return;
      state.tasksError = err;
      if (!opts.silent || state.tasks === null) renderTasks(null, err);
      else if (isUnsupportedError(err)) showPanelNotice('tasks-notice', `此版本后端未提供任务列表（${err.message}）`, 'warn');
      renderOverviewIfVisible();
    } finally {
      if (reqId === state.tasksReqSeq) state.loading.tasks = false;
      updateNavBadges();
      updateTopbarSessionPill();
      renderAppleIfVisible();
      renderDevicesIfVisible();
    }
  }
  async function taskActionRequest(id, action) {
    const key = `${id}:${action}`;
    if (!id || state.taskBusy[key]) return;
    state.tasksEpoch++;
    state.taskBusy[key] = true;
    renderCurrentTasks();
    try {
      await api(`tasks/${encodeURIComponent(id)}/${action}`, { method: 'POST', body: {} });
      toast(action === 'cancel' ? '已取消任务' : '已请求重试清理任务', 'ok');
    } finally {
      delete state.taskBusy[key];
      await Promise.allSettled([
        loadTasks({ silent: true, force: true }),
        loadRecords(), loadTrash(), loadStorage()
      ]);
      renderCurrentTasks();
    }
  }
  async function deleteTaskRecord(id) {
    const key = `${id}:delete`;
    if (!id || state.taskBusy[key]) return;
    state.tasksEpoch++;
    state.taskBusy[key] = true;
    renderCurrentTasks();
    try {
      const data = await api(`tasks/${encodeURIComponent(id)}`, { method: 'DELETE', body: {} });
      toast((data && data.message) ? String(data.message) : '已删除任务记录；备份文件保留', 'ok');
    } finally {
      delete state.taskBusy[key];
      await Promise.allSettled([loadTasks({ silent: true, force: true })]);
      renderCurrentTasks();
    }
  }

  // ---------------------------------------------------------------- cloud devices
  function cloudStateLabel(value) {
    const raw = value === undefined || value === null ? '' : String(value).trim();
    if (!raw) return '未知';
    return CLOUD_STATE_LABELS[raw.toLowerCase()] || raw;
  }
  function cloudStateTone(value) {
    const key = String(value === undefined || value === null ? '' : value).trim().toLowerCase();
    if (key === 'online' || key === 'connected') return 'ok';
    if (key === 'offline' || key === 'disconnected') return 'warn';
    return '';
  }
  function normalizeCloudPayload(data) {
    let raw = data;
    if (raw && typeof raw === 'object' && !Array.isArray(raw) && raw.cloudDevices && typeof raw.cloudDevices === 'object' && !Array.isArray(raw.cloudDevices)) raw = raw.cloudDevices;
    let devices = null;
    let version;
    let refreshedAt;
    if (Array.isArray(raw)) {
      devices = raw;
    } else if (raw && typeof raw === 'object') {
      const list = firstDefined(raw.devices, raw.items, raw.list, raw.cloudDevices);
      if (Array.isArray(list)) devices = list;
      version = raw.version;
      refreshedAt = firstDefined(raw.refreshedAt, raw.fetchedAt, raw.updatedAt);
    }
    if (devices === null) return null;
    const normalized = devices.filter((d) => d && typeof d === 'object').map((d) => ({
      id: d.id !== undefined && d.id !== null ? String(d.id) : '',
      name: d.name !== undefined && d.name !== null && String(d.name).trim() ? String(d.name) : '未命名设备',
      state: d.state !== undefined && d.state !== null ? String(d.state) : '',
      current: !!d.current
    }));
    return { version, refreshedAt, devices: normalized };
  }
  function applyCloudDevices(data) {
    const norm = normalizeCloudPayload(data);
    if (!norm) return false;
    state.cloud = norm;
    state.cloudLoaded = true;
    state.cloudError = null;
    state.cloudLoading = false;
    renderCloudDevices();
    return true;
  }
  function cloudRowHtml(d, cloud) {
    const stateText = cloudStateLabel(d.state);
    const tone = cloudStateTone(d.state);
    let actionHtml;
    if (d.current) {
      // Current-device rows never render a delete control.
      actionHtml = '<span class="cloud-protected">本机设备受保护，不可注销</span>';
    } else {
      const versionMissing = cloud.version === undefined || cloud.version === null || cloud.version === '';
      const disabled = state.cloudLoading || versionMissing || !d.id;
      const why = state.cloudLoading ? '正在刷新云端目录，请稍候' : versionMissing ? '缺少目录版本，请刷新后重试' : '注销此云端设备记录（不会删除 NAS 备份文件）';
      actionHtml = `<button class="btn tiny danger-ghost" type="button" data-action="cloud-delete" data-id="${esc(d.id)}" data-name="${esc(d.name)}" title="${esc(why)}"${disabled ? ' disabled' : ''}>注销云端设备</button>`;
    }
    return `<div class="cloud-row${d.current ? ' is-current' : ''}" data-device-id="${esc(d.id)}" data-current="${d.current ? 'true' : 'false'}">
      <div class="cloud-main">
        <div class="cloud-name">${esc(d.name)}${d.current ? '<span class="badge accent">本机</span>' : ''}</div>
        <div class="cloud-meta-line">
          <span class="mono">设备 ID：${esc(d.id || '—')}</span>
          <span>云端状态：<span class="${badgeClass(tone)}">${esc(stateText)}</span></span>
        </div>
      </div>
      <div class="cloud-actions">${actionHtml}</div>
    </div>`;
  }
  function renderCloudDevices() {
    const listEl = $('#cloud-list');
    if (!listEl) return;
    const refreshBtn = $('#btn-refresh-cloud');
    if (refreshBtn) {
      refreshBtn.disabled = !!state.cloudLoading;
      refreshBtn.textContent = state.cloudLoading ? '读取中…' : '刷新';
    }
    const metaEl = $('#cloud-meta');
    if (metaEl) {
      if (state.cloud) {
        const v = state.cloud.version;
        const vText = v !== undefined && v !== null && String(v) !== '' ? String(v) : '';
        const vShort = vText ? `${vText.slice(0, 12)}${vText.length > 12 ? '…' : ''}` : '—';
        metaEl.textContent = `目录版本 ${vShort}${state.cloud.refreshedAt !== undefined && state.cloud.refreshedAt !== null && state.cloud.refreshedAt !== '' ? ` · 更新于 ${fmtTime(state.cloud.refreshedAt)}` : ''}${state.cloudLoading ? ' · 正在刷新…' : ''}`;
        metaEl.title = vText;
      } else {
        metaEl.textContent = state.cloudLoading ? '正在读取云端目录…' : '—';
        metaEl.title = '';
      }
    }
    if (state.cloudLoading && !state.cloud) {
      listEl.innerHTML = '<div class="cloud-loading"><span class="spinner" aria-hidden="true"></span><span>正在读取小米云端设备目录…读取可能需要数秒，请稍候。</span></div>';
      return;
    }
    const cloud = state.cloud;
    if (!cloud) {
      if (state.cloudError) {
        listEl.innerHTML = '<p class="empty"><strong>云端设备目录暂不可用</strong>请查看上方提示，确认登录状态后点击「刷新」重试。</p>';
      } else {
        listEl.innerHTML = '<div class="cloud-loading"><span class="spinner" aria-hidden="true"></span><span>正在读取小米云端设备目录…</span></div>';
      }
      return;
    }
    const devices = cloud.devices || [];
    if (!devices.length) {
      listEl.innerHTML = '<p class="empty"><strong>没有找到云端设备记录</strong>请确认当前小米账号已登录并已开启云端设备互联，然后点击「刷新」。</p>';
      return;
    }
    listEl.innerHTML = `<div class="cloud-list">${devices.map((d) => cloudRowHtml(d, cloud)).join('')}</div>`;
  }
  function showCloudError(err) {
    const msg = (err && err.message) || '请求失败';
    const code = (err && err.code) || '';
    if (code === 'login_required' || /login_required/i.test(msg)) {
      showPanelNotice('cloud-notice', `需要登录小米账号（login_required）：${msg}。请先到「小米登录」完成扫码授权，再返回本页点击「刷新」。`, 'warn');
    } else if (isUnsupportedError(err)) {
      showPanelNotice('cloud-notice', `此版本后端未提供云设备管理（${msg}）`, 'warn');
    } else {
      // Includes directory_changed / device_not_removable / timeout /
      // deletion_unconfirmed / cloud_failed etc. A delete that timed out may
      // still have executed remotely, so the UI never blind-retries it.
      showPanelNotice('cloud-notice', `云端设备操作失败：${msg}。请先点击「刷新」重新读取云端目录，确认该设备是否仍在列表中，再决定是否重试；不要直接重复注销。`, 'error');
    }
  }
  async function loadCloudDevices(opts = {}) {
    if (state.cloudLoading) return false;
    state.cloudLoading = true;
    state.cloudError = null;
    showPanelNotice('cloud-notice', '');
    renderCloudDevices();
    let ok = false;
    try {
      const data = await api('cloud-devices');
      const applied = applyCloudDevices(data);
      if (!applied) throw new Error('云端设备目录响应格式异常');
      showPanelNotice('cloud-notice', '');
      ok = true;
    } catch (err) {
      if (err.status === 401) return false;
      state.cloudError = err;
      showCloudError(err);
      if (!opts.silent) toast(`读取云端设备失败：${err.message || '请求失败'}`, 'error');
    } finally {
      state.cloudLoading = false;
      renderCloudDevices();
    }
    return ok;
  }
  async function deleteCloudDevice(id, version) {
    // confirmed is sent as the literal boolean true, as required by the
    // backend; only non-current rows reach this function.
    const body = { id: id, version: version, confirmed: true };
    try {
      const data = await api('cloud-devices/delete', { method: 'POST', body });
      const applied = data ? applyCloudDevices(data) : false;
      if (!applied) {
        // Tolerate an acknowledgement-only response by updating locally and
        // then re-reading the authoritative list.
        if (state.cloud) {
          state.cloud = { version: state.cloud.version, refreshedAt: state.cloud.refreshedAt, devices: (state.cloud.devices || []).filter((d) => d.id !== id) };
          state.cloudLoaded = true;
          renderCloudDevices();
        }
        await loadCloudDevices({ silent: true });
      }
      showPanelNotice('cloud-notice', '');
      toast('云端设备已注销，请在手机上刷新云端设备列表', 'ok');
    } catch (err) {
      state.cloudError = err;
      showCloudError(err);
      throw err;
    }
  }

  // ---------------------------------------------------------------- cross-device restore
  function restoreShareStateLabel(value) {
    const st = String(value === undefined || value === null ? '' : value);
    if (RESTORE_STATE_LABELS[st]) return RESTORE_STATE_LABELS[st];
    return TASK_STATE_LABELS[st] || st || '未知状态';
  }
  function restoreStateTone(value) {
    const st = String(value === undefined || value === null ? '' : value);
    if (st === 'waiting_phone' || st === 'ready' || st === 'active' || st === 'completed') return 'ok';
    if (st === 'staging' || st === 'preparing' || st === 'stopping' || st === 'paused') return 'warn';
    if (st === 'failed') return 'bad';
    return '';
  }
  function normalizeRestorePayload(data) {
    const raw = data && typeof data === 'object' && !Array.isArray(data) ? data : {};
    let active = null;
    const activeRaw = raw.active !== undefined ? raw.active : raw.current;
    if (activeRaw && typeof activeRaw === 'object' && !Array.isArray(activeRaw)) {
      active = {
        taskId: activeRaw.taskId || activeRaw.id || '',
        sourceDeviceId: activeRaw.sourceDeviceId !== undefined && activeRaw.sourceDeviceId !== null ? String(activeRaw.sourceDeviceId) : (activeRaw.deviceId !== undefined && activeRaw.deviceId !== null ? String(activeRaw.deviceId) : ''),
        sourceDeviceName: activeRaw.sourceDeviceName || activeRaw.deviceName || activeRaw.name || '',
        state: activeRaw.state || activeRaw.shareState || '',
        createdAt: activeRaw.createdAt,
        updatedAt: activeRaw.updatedAt,
        stagedRecords: asNumberOrNull(firstDefined(activeRaw.stagedRecords, activeRaw.staged)),
        totalRecords: asNumberOrNull(firstDefined(activeRaw.totalRecords, activeRaw.records, activeRaw.eligibleRecords)),
        stagedBytes: asNumberOrNull(firstDefined(activeRaw.stagedBytes, activeRaw.bytes)),
        totalBytes: asNumberOrNull(firstDefined(activeRaw.totalBytes, activeRaw.eligibleBytes)),
        raw: activeRaw
      };
    }
    const sourcesRaw = firstDefined(raw.sources, raw.devices, raw.eligibleSources);
    const sources = (Array.isArray(sourcesRaw) ? sourcesRaw : []).filter((s) => s && typeof s === 'object').map((s) => ({
      deviceId: s.deviceId !== undefined && s.deviceId !== null ? String(s.deviceId) : (s.id !== undefined && s.id !== null ? String(s.id) : ''),
      deviceName: s.deviceName || s.name || s.model || '',
      eligibleRecords: asNumber(firstDefined(s.eligibleRecords, s.eligibleCount, s.records), 0),
      eligibleBytes: asNumber(firstDefined(s.eligibleBytes, s.bytes, s.sizeBytes), 0),
      recordCount: s.recordCount !== undefined && s.recordCount !== null ? asNumber(s.recordCount, 0) : null,
      totalRecords: s.totalRecords !== undefined && s.totalRecords !== null ? asNumber(s.totalRecords, 0) : null,
      eligible: s.eligible !== undefined ? !!s.eligible : null,
      active: !!s.active,
      raw: s
    }));
    const historyRaw = firstDefined(raw.history, raw.historyTasks, raw.tasks);
    const history = (Array.isArray(historyRaw) ? historyRaw : []).filter((t) => t && typeof t === 'object');
    return { active, sources, history, raw };
  }
  function restoreSourceEligible(s) {
    return !!s && s.eligible !== false && asNumber(s.eligibleRecords, 0) > 0;
  }
  function applyRestorePayload(data) {
    if (!data || typeof data !== 'object' || Array.isArray(data)) return false;
    const norm = normalizeRestorePayload(data);
    state.restore = norm;
    state.restoreLoaded = true;
    state.restoreError = null;
    state.restoreUnavailable = false;
    state.restoreEpoch++;
    return true;
  }
  function restoreStageProgress(active) {
    const stagedRecords = asNumberOrNull(active.stagedRecords);
    const totalRecords = asNumberOrNull(active.totalRecords);
    const stagedBytes = asNumberOrNull(active.stagedBytes);
    const totalBytes = asNumberOrNull(active.totalBytes);
    let pct = null;
    const textParts = [];
    if (totalRecords !== null && totalRecords > 0 && stagedRecords !== null) {
      pct = Math.max(0, Math.min(100, (stagedRecords / totalRecords) * 100));
      textParts.push(`已准备 ${stagedRecords} / ${totalRecords} 条记录`);
    } else if (totalBytes !== null && totalBytes > 0 && stagedBytes !== null) {
      pct = Math.max(0, Math.min(100, (stagedBytes / totalBytes) * 100));
    }
    if (totalBytes !== null && totalBytes > 0 && stagedBytes !== null) textParts.push(`${fmtBytes(stagedBytes)} / ${fmtBytes(totalBytes)}`);
    return { pct, text: textParts.join(' · ') };
  }
  function restoreActiveHtml(restore) {
    const active = restore.active;
    if (!active) return '<p class="muted small">当前没有进行中的只读共享。选择下方一台来源手机，点击「开启只读共享」即可开始。</p>';
    const st = String(active.state || '');
    const label = restoreShareStateLabel(st);
    const tone = restoreStateTone(st);
    const srcName = active.sourceDeviceName || active.sourceDeviceId || '来源手机';
    const staging = st === 'staging' || st === 'preparing' || st === 'stopping';
    const parts = [];
    parts.push(`<div class="restore-active-box${staging ? ' is-staging' : ''}">`);
    parts.push(`<div class="restore-active-head"><h4>来源：${esc(srcName)}</h4><span class="${badgeClass(tone)}">${esc(label)}</span>${active.taskId ? `<span class="muted small mono">任务 ${esc(active.taskId)}</span>` : ''}</div>`);
    parts.push('<div class="restore-active-meta">');
    parts.push(`<span>来源设备 ID：<span class="mono">${esc(active.sourceDeviceId || '—')}</span></span>`);
    parts.push(`<span>开启时间：${esc(fmtTime(active.createdAt))}</span>`);
    if (active.updatedAt !== undefined && active.updatedAt !== null && active.updatedAt !== '') parts.push(`<span>最近更新：${esc(fmtTime(active.updatedAt))}</span>`);
    parts.push('</div>');
    if (staging) {
      const prog = restoreStageProgress(active);
      if (prog.pct !== null) parts.push(`<div class="task-progress-row restore-active-progress"><progress class="task-progress" max="100" value="${esc(Math.round(prog.pct))}" aria-label="只读共享准备进度"></progress><span class="task-progress-text">${esc(prog.text)}</span></div>`);
      else if (prog.text) parts.push(`<p class="restore-active-note">${esc(prog.text)}</p>`);
      parts.push('<p class="restore-active-note">正在准备只读共享，请稍候；准备完成后本页与目标手机即可看到共享备份。请保持 NAS 在线。</p>');
    } else if (st === 'failed') {
      if (active.raw && active.raw.error) parts.push(`<p class="restore-active-note">错误：${esc(active.raw.error)}</p>`);
      parts.push('<p class="restore-active-note">只读共享未成功开启。可点击「结束共享」清理该记录后重试，或查看「任务」中的错误信息。</p>');
    } else {
      parts.push(`<p class="restore-active-note">共享已开启：请在目标手机上打开「智能存储恢复」或「备份恢复」，选择本 NAS（本机存储），然后选择「${esc(srcName)}」的共享备份进行还原。请保持 NAS 在线，等手机完成还原后再点击「结束共享」。</p>`);
    }
    const busy = state.restoreBusy === 'finish';
    const anyBusy = !!state.restoreBusy;
    parts.push(`<div class="restore-active-actions"><button class="btn primary" type="button" data-action="restore-finish" id="btn-restore-finish"${anyBusy ? ' disabled' : ''}>${busy ? '正在结束…' : '结束共享'}</button><span class="muted small">${staging ? '准备阶段也可以结束共享以取消本次开启。' : '手机完成后请及时结束共享。'}</span></div>`);
    parts.push('</div>');
    return parts.join('');
  }
  function restoreSourceHtml(s, restore) {
    const id = s.deviceId || '';
    const shareOn = !!restore.active;
    const activeSrc = shareOn ? String(restore.active.sourceDeviceId || '') : '';
    const isActiveSource = shareOn ? activeSrc === String(id) : !!s.active;
    const eligible = restoreSourceEligible(s);
    const initialLoading = state.restoreLoading && !state.restore;
    const busy = !!state.restoreBusy;
    const startingThis = state.restoreBusy === `start:${id}`;
    let disabled = busy || initialLoading || !eligible || shareOn || !!s.active || !id;
    let label = '开启只读共享';
    let title = '为这台来源手机开启只读共享';
    if (startingThis) { label = '正在准备…'; title = '正在准备只读共享'; }
    else if (isActiveSource) { label = '共享中'; title = '这台来源手机正在共享中，请先结束当前共享'; }
    else if (!eligible) { label = '暂无可用备份'; title = '该来源没有已校验的完整备份，暂不能开启只读共享'; }
    else if (shareOn) { title = '请先结束当前只读共享，再切换到其他来源手机'; }
    const metaParts = [];
    metaParts.push(`<span>可用已校验备份 <strong>${esc(asNumber(s.eligibleRecords, 0))}</strong> 条</span>`);
    metaParts.push(`<span>可共享大小 <strong>${esc(fmtBytes(s.eligibleBytes))}</strong></span>`);
    if (s.recordCount !== null && s.recordCount !== undefined && asNumber(s.recordCount, 0) > asNumber(s.eligibleRecords, 0)) {
      metaParts.push(`<span>共 ${esc(s.recordCount)} 条记录</span>`);
    }
    if (!eligible) metaParts.push('<span>暂无已校验的完整备份</span>');
    const badges = [];
    if (isActiveSource) badges.push('<span class="badge accent">共享中</span>');
    if (eligible) badges.push('<span class="badge ok">可共享</span>');
    else badges.push('<span class="badge">无可用备份</span>');
    const primary = eligible && !shareOn && !busy && !initialLoading ? ' primary' : '';
    return `<div class="restore-source${isActiveSource ? ' is-active' : ''}" data-source-device-id="${esc(id)}" data-eligible="${eligible ? 'true' : 'false'}">
      <div class="restore-source-main">
        <div class="restore-source-name"><span>${esc(s.deviceName || s.deviceId || '未命名设备')}</span>${badges.join('')}</div>
        <div class="restore-source-meta"><span class="mono">设备 ID：${esc(id || '—')}</span>${metaParts.join('')}</div>
      </div>
      <div class="restore-source-actions">
        <button class="btn small${primary}" type="button" data-action="restore-start" data-id="${esc(id)}" title="${esc(title)}"${disabled ? ' disabled' : ''}>${esc(label)}</button>
      </div>
    </div>`;
  }
  function restoreHistoryHtml(history) {
    if (!history.length) return '<p class="muted small">暂无共享记录。开启只读共享后，进行中与已结束的共享任务会显示在这里。</p>';
    return `<div class="restore-history-list">${history.slice(0, 10).map((t) => {
      const st = String(t.state || '');
      const tone = restoreStateTone(st);
      const src = t.sourceDeviceName || t.deviceName || t.sourceDeviceId || t.deviceId || '';
      const title = t.title || (src ? `${src} 的备份` : '跨设备还原');
      const created = fmtTime(t.createdAt);
      const updated = t.updatedAt !== undefined && t.updatedAt !== null && t.updatedAt !== '' ? fmtTime(t.updatedAt) : '';
      const err = t.error ? `<div class="restore-history-error">错误：${esc(t.error)}</div>` : '';
      return `<div class="restore-history-item" data-task-id="${esc(t.id || '')}" data-state="${esc(st)}">
        <div class="restore-history-main"><span class="restore-history-title">${esc(title)}</span><span class="kind-badge">跨设备还原</span><span class="${badgeClass(tone)}">${esc(restoreShareStateLabel(st))}</span></div>
        <div class="restore-history-meta"><span>创建于 ${esc(created)}</span>${updated ? `<span>更新于 ${esc(updated)}</span>` : ''}${src ? `<span>来源：${esc(src)}</span>` : ''}</div>
        ${err}
      </div>`;
    }).join('')}</div>`;
  }
  function renderRestoreShares() {
    if (!document.getElementById('panel-restore')) return;
    const restore = state.restore || null;
    const badge = $('#restore-active-badge');
    const activeEl = $('#restore-active');
    const sourcesEl = $('#restore-sources');
    const sourcesMeta = $('#restore-sources-meta');
    const historyEl = $('#restore-history');
    if (!restore) {
      if (badge) { badge.textContent = state.restoreLoading ? '读取中…' : '—'; badge.className = 'badge'; }
      if (activeEl) {
        if (state.restoreLoading) activeEl.innerHTML = '<div class="cloud-loading"><span class="spinner" aria-hidden="true"></span><span>正在读取共享状态…</span></div>';
        else if (state.restoreError) activeEl.innerHTML = '<p class="muted small">共享状态暂不可用，请查看上方提示或点击「刷新」。</p>';
        else activeEl.innerHTML = '<p class="muted small">尚未读取共享状态。</p>';
      }
      if (sourcesMeta) sourcesMeta.textContent = state.restoreLoading ? '读取中…' : '—';
      if (sourcesEl) {
        if (state.restoreLoading) sourcesEl.innerHTML = '<div class="cloud-loading"><span class="spinner" aria-hidden="true"></span><span>正在读取可共享的来源手机…</span></div>';
        else if (state.restoreError) sourcesEl.innerHTML = '<p class="muted small">可共享来源暂不可用，请查看上方提示或点击「刷新」。</p>';
        else sourcesEl.innerHTML = '<p class="muted small">尚未读取来源列表。</p>';
      }
      if (historyEl) historyEl.innerHTML = '<p class="muted small">读取共享状态后将在此显示共享历史。</p>';
      return;
    }
    const active = restore.active;
    if (badge) {
      if (active) { badge.textContent = restoreShareStateLabel(active.state); badge.className = badgeClass(restoreStateTone(active.state)); }
      else { badge.textContent = '未开启'; badge.className = 'badge'; }
    }
    if (activeEl) activeEl.innerHTML = restoreActiveHtml(restore);
    const sources = restore.sources || [];
    const eligibleCount = sources.filter(restoreSourceEligible).length;
    if (sourcesMeta) sourcesMeta.textContent = `${eligibleCount} 台可共享 / 共 ${sources.length} 台来源手机${state.restoreLoading ? ' · 刷新中…' : ''}`;
    if (sourcesEl) {
      if (!sources.length) {
        sourcesEl.innerHTML = '<p class="empty">没有找到可用于跨设备还原的来源手机。<br>请确认来源手机已经完成备份并通过完整性校验。</p>';
      } else {
        sourcesEl.innerHTML = sources.map((s) => restoreSourceHtml(s, restore)).join('');
      }
    }
    if (historyEl) historyEl.innerHTML = restoreHistoryHtml(restore.history || []);
  }
  async function loadRestoreShares(opts = {}) {
    if (state.loading.restore && !opts.force) return;
    const epoch = state.restoreEpoch;
    const reqId = ++state.restoreReqSeq;
    state.loading.restore = true;
    if (!opts.silent) renderRestoreShares();
    try {
      const data = await api('restore-shares');
      if (epoch !== state.restoreEpoch || reqId !== state.restoreReqSeq) return;
      const ok = applyRestorePayload(data);
      if (!ok) throw new Error('跨设备还原响应格式异常');
      if (!opts.silent) showPanelNotice('restore-notice', '');
      state.restoreError = null;
    } catch (err) {
      if (err.status === 401) return;
      if (epoch !== state.restoreEpoch || reqId !== state.restoreReqSeq) return;
      state.restoreError = err;
      const unsupported = isUnsupportedError(err);
      if (unsupported) state.restoreUnavailable = true;
      if (!opts.silent || !state.restore) {
        if (unsupported) showPanelNotice('restore-notice', `此版本后端未提供跨设备还原（${err.message || '请求失败'}）`, 'warn');
        else showPanelNotice('restore-notice', `读取跨设备还原状态失败：${err.message || '请求失败'}`, 'error');
      } else if (unsupported) {
        showPanelNotice('restore-notice', `此版本后端未提供跨设备还原（${err.message || '请求失败'}）`, 'warn');
      }
    } finally {
      if (reqId === state.restoreReqSeq) {
        state.loading.restore = false;
        renderRestoreShares();
      }
    }
  }
  async function startRestoreShare(source) {
    const id = source && source.deviceId ? String(source.deviceId) : '';
    if (!id || state.restoreBusy) return false;
    state.restoreEpoch++;
    state.restoreBusy = `start:${id}`;
    state.restoreError = null;
    renderRestoreShares();
    try {
      const data = await api('restore-shares', { method: 'POST', body: { sourceDeviceId: id } });
      const hasView = data && typeof data === 'object' && !Array.isArray(data) && (data.active !== undefined || Array.isArray(data.sources));
      if (hasView) {
        applyRestorePayload(data);
        showPanelNotice('restore-notice', '');
        toast(`已开启只读共享：请在目标手机上打开「智能存储恢复」或「备份恢复」，选择本 NAS 并选择「${source.deviceName || source.deviceId || id}」的共享备份。`, 'ok');
      } else {
        state.restoreBusy = '';
        await loadRestoreShares({ force: true, silent: true });
        showPanelNotice('restore-notice', '');
        toast('已请求开启只读共享，正在刷新状态…', 'ok');
      }
      loadTasks({ silent: true, force: true });
      return true;
    } catch (err) {
      if (err.status !== 401) {
        state.restoreError = err;
        const code = err.code || '';
        let prefix = '开启只读共享失败：';
        if (code === 'restore_share_active') prefix = '已有一台手机正在共享：';
        else if (code === 'source_not_eligible') prefix = '该来源暂无已校验的完整备份：';
        else if (code === 'source_not_found') prefix = '未找到来源手机的备份：';
        else if (code === 'storage_not_ready') prefix = '备份目录尚未就绪：';
        showPanelNotice('restore-notice', `${prefix}${err.message || '请求失败'}`, isUnsupportedError(err) ? 'warn' : 'error');
        toast(`${prefix}${err.message || '请求失败'}`, 'error');
        // Pull fresh state so a conflicting active share or changed eligibility is visible.
        state.restoreBusy = '';
        await loadRestoreShares({ force: true, silent: true });
      }
      return false;
    } finally {
      state.restoreBusy = '';
      renderRestoreShares();
    }
  }
  async function finishRestoreShare(source) {
    const id = source !== undefined && source !== null ? String(source) : '';
    if (!id || state.restoreBusy) return false;
    state.restoreEpoch++;
    state.restoreBusy = 'finish';
    state.restoreError = null;
    renderRestoreShares();
    try {
      const data = await api(`restore-shares/${encodeURIComponent(id)}`, { method: 'DELETE', body: {} });
      const hasView = data && typeof data === 'object' && !Array.isArray(data) && (data.active !== undefined || Array.isArray(data.sources));
      if (hasView) applyRestorePayload(data);
      showPanelNotice('restore-notice', '');
      toast('已结束只读共享，目标手机将无法继续读取该来源共享的备份。', 'ok');
      if (!hasView) {
        state.restoreBusy = '';
        await loadRestoreShares({ force: true, silent: true });
      }
      loadTasks({ silent: true, force: true });
      return true;
    } catch (err) {
      if (err.status !== 401) {
        state.restoreError = err;
        showPanelNotice('restore-notice', `结束只读共享失败：${err.message || '请求失败'}`, isUnsupportedError(err) ? 'warn' : 'error');
      }
      throw err;
    } finally {
      state.restoreBusy = '';
      renderRestoreShares();
    }
  }

  // ---------------------------------------------------------------- preferences, web service & backup locations
  function updateNavBadges() {
    const taskBadge = $('#nav-task-badge');
    if (taskBadge) {
      const tasks = Array.isArray(state.tasks) ? state.tasks : [];
      const active = tasks.filter(isTaskActive).length;
      taskBadge.hidden = active <= 0;
      taskBadge.textContent = String(active);
    }
    const trashBadge = $('#nav-trash-badge');
    if (trashBadge) {
      const n = state.trash && Array.isArray(state.trash.entries) ? state.trash.entries.length : 0;
      trashBadge.hidden = n <= 0;
      trashBadge.textContent = String(n);
    }
  }

  function normalizeWebService(raw) {
    if (!raw || typeof raw !== 'object' || Array.isArray(raw)) return null;
    const enabled = raw.enabled === true;
    const listening = typeof raw.listening === 'boolean' ? raw.listening : (typeof raw.running === 'boolean' ? raw.running : enabled);
    const error = raw.error ? String(raw.error) : '';
    const url = typeof raw.url === 'string' && raw.url.trim() ? raw.url.trim() : DEFAULT_WEB_URL;
    return { enabled, listening: enabled && listening && !error, url, error };
  }

  function normalizePreferences(data) {
    let p = data;
    if (p && typeof p === 'object' && p.preferences && typeof p.preferences === 'object') p = p.preferences;
    if (!p || typeof p !== 'object' || Array.isArray(p)) return null;
    const str = (v) => (typeof v === 'string' ? v : '');
    const computerName = str(p.computerName);
    const defaultDisplayName = str(p.defaultDisplayName) || computerName;
    return {
      displayName: str(p.displayName) || defaultDisplayName,
      defaultDisplayName,
      computerName: computerName || defaultDisplayName,
      backupRoot: str(p.backupRoot),
      backupRootCurrent: str(p.backupRootCurrent),
      defaultBackupRoot: str(p.defaultBackupRoot),
      customBackupRoot: p.customBackupRoot === true,
      webService: normalizeWebService(p.webService),
      desktop: p.desktop === true,
      restartRequired: p.restartRequired === true,
      backupRootWarning: str(p.backupRootWarning)
    };
  }

  function applyPreferences(data) {
    const p = normalizePreferences(data);
    if (!p) return false;
    state.prefs = p;
    state.prefsLoaded = true;
    state.prefsUnsupported = false;
    state.prefsError = null;
    if (p.webService && !state.webBusy) state.webService = p.webService;
    updateDeviceNameUi();
    updateWebServiceUi();
    updateLocationsControls();
    renderStorageLayout();
    renderOverviewIfVisible();
    return true;
  }

  async function loadPreferences(opts = {}) {
    if (state.prefsLoading && !opts.force) return false;
    state.prefsLoading = true;
    updateDeviceNameUi();
    updateWebServiceUi();
    try {
      const data = await api('preferences');
      if (!applyPreferences(data)) throw new Error('响应格式异常');
      if (!opts.silent) showPanelNotice('settings-notice', '');
      return true;
    } catch (err) {
      if (err.status === 401) return false;
      state.prefsError = err;
      if (isUnsupportedError(err)) {
        state.prefsUnsupported = true;
        if (state.tab === 'settings') {
          showPanelNotice('settings-notice', `此版本后端未提供设备名称与 Web 服务设置（${err.message || '请求失败'}）。桌面版与备份管理功能不受影响。`, 'warn');
        }
      } else if (!opts.silent || state.tab === 'settings') {
        showPanelNotice('settings-notice', `读取设备与 Web 服务设置失败：${err.message || '请求失败'}`, 'error');
        if (!opts.silent) toast(`读取设备设置失败：${err.message || '请求失败'}`, 'error');
      }
      updateDeviceNameUi();
      updateWebServiceUi();
      return false;
    } finally {
      state.prefsLoading = false;
      updateDeviceNameUi();
      updateWebServiceUi();
      updateLocationsControls();
    }
  }

  function updateDeviceNameUi() {
    const input = $('#device-name-input');
    const prefs = state.prefs;
    const defaultName = prefs ? (prefs.defaultDisplayName || prefs.computerName || '') : '';
    const display = prefs ? (prefs.displayName || defaultName) : '';
    if (input) {
      if (!state.deviceNameDirty) input.value = display;
      input.disabled = !!state.prefsUnsupported || !prefs || state.deviceNameBusy;
      if (!state.deviceNameDirty) input.placeholder = defaultName ? `例如 ${defaultName}` : '例如 书房备份主机';
    }
    const len = input ? Array.from(String(input.value || '')).length : 0;
    setText('device-name-count', `${len}/32`);
    setText('device-hostname', prefs ? (prefs.computerName || defaultName || '—') : (state.prefsUnsupported ? '—' : '读取中…'));
    const badge = $('#device-name-mode-badge');
    if (badge) {
      if (state.prefsUnsupported) { badge.className = 'badge'; badge.textContent = '不可用'; }
      else if (!prefs) { badge.className = 'badge'; badge.textContent = '读取中…'; }
      else if (defaultName && display === defaultName) { badge.className = 'badge'; badge.textContent = '使用主机名'; }
      else { badge.className = 'badge accent'; badge.textContent = '自定义名称'; }
    }
    const saveBtn = $('#btn-save-device-name');
    const resetBtn = $('#btn-reset-device-name');
    const locked = !!state.prefsUnsupported || !prefs || state.deviceNameBusy;
    if (saveBtn) saveBtn.disabled = locked;
    if (resetBtn) resetBtn.disabled = locked;
    setText('device-name-state', state.deviceNameBusy ? '正在保存…'
      : state.prefsUnsupported ? '当前后端不支持'
      : state.deviceNameDirty ? '有未保存的更改'
      : prefs ? '已同步' : '—');
  }

  function updateWebServiceUi() {
    const prefs = state.prefs;
    const ws = state.webService || (prefs && prefs.webService) || null;
    const toggle = $('#web-service-toggle');
    const badge = $('#web-service-badge');
    const label = $('#web-service-toggle-label');
    const statusEl = $('#web-service-status');
    const errEl = $('#web-service-error');
    const unsupported = !!state.prefsUnsupported;
    const nonDesktop = !!(prefs && prefs.desktop === false);
    let tone = 'idle', badgeText = '—', labelText = '—', statusText = '—';
    if (unsupported) {
      badgeText = '不可用'; labelText = '不可用';
      statusText = '此版本后端未提供 Web 服务设置';
    } else if (!ws) {
      badgeText = state.prefsLoading ? '读取中…' : '—';
      labelText = state.prefsLoading ? '读取中…' : '—';
      statusText = state.prefsLoading ? '正在读取服务状态…' : '尚未读取服务状态';
    } else if (ws.listening) {
      tone = 'ok'; badgeText = '运行中'; labelText = '已开启';
      statusText = `正在监听 · ${ws.url}`;
    } else if (ws.error) {
      tone = 'bad'; badgeText = '启动失败'; labelText = '启动失败';
      statusText = `启动失败：${ws.error}`;
    } else {
      tone = 'idle'; badgeText = '已关闭'; labelText = '已关闭';
      statusText = '已关闭 · 默认不监听任何端口';
    }
    if (badge) { badge.className = badgeClass(tone); badge.textContent = badgeText; }
    if (label) label.textContent = labelText;
    if (statusEl) statusEl.textContent = statusText + (nonDesktop ? '（非桌面模式，不可切换）' : '');
    if (errEl) {
      if (ws && ws.error) { errEl.hidden = false; errEl.textContent = `Web 服务错误：${ws.error}`; }
      else if (tone === 'bad' && !ws) { errEl.hidden = false; errEl.textContent = 'Web 服务启动失败，请查看上方状态。'; }
      else { errEl.hidden = true; errEl.textContent = ''; }
    }
    const urlInput = $('#web-url');
    if (urlInput) urlInput.value = (ws && ws.url) || DEFAULT_WEB_URL;
    const canOpen = !!(ws && ws.listening && ws.url);
    const copyBtn = $('#btn-copy-web-url');
    const openBtn = $('#btn-open-web-url');
    if (copyBtn) copyBtn.disabled = !canOpen;
    if (openBtn) openBtn.disabled = !canOpen;
    if (toggle) {
      const actual = !!(ws && (ws.enabled || ws.listening) && !ws.error);
      toggle.checked = state.webBusy ? !!state.webPendingEnabled : actual;
      toggle.disabled = unsupported || state.webBusy || !ws || nonDesktop;
      toggle.setAttribute('aria-checked', toggle.checked ? 'true' : 'false');
    }
    // Topbar status pill: only meaningful once preferences or a web response is known.
    if (unsupported) setPill('pill-webservice', 'idle', 'Web 服务：不可用');
    else if (ws) setPill('pill-webservice', ws.listening ? 'ok' : ws.error ? 'bad' : 'idle', `Web 服务：${ws.listening ? '运行中' : ws.error ? '启动失败' : '已关闭'}`);
    else if (state.prefsLoading) setPill('pill-webservice', 'idle', 'Web 服务：读取中…');
    else setPill('pill-webservice', 'idle', 'Web 服务：—');
    renderOverviewIfVisible();
  }

  async function saveDeviceName(reset) {
    if (state.deviceNameBusy) return;
    const prefs = state.prefs;
    if (!prefs || state.prefsUnsupported) { toast('当前后端不支持修改设备名称', 'error'); return; }
    const input = $('#device-name-input');
    const defaultName = prefs.defaultDisplayName || prefs.computerName || '';
    const name = reset ? defaultName : (input ? String(input.value || '').trim() : '');
    if (reset && !name) { toast('无法获取本机主机名，请手动输入设备名称', 'error'); return; }
    if (!reset) {
      if (!name) { toast('设备名称不能为空，请输入 1–32 个字符的名称', 'error'); if (input) input.focus(); return; }
      if (Array.from(name).length > 32) { toast('设备名称不能超过 32 个字符', 'error'); if (input) input.focus(); return; }
      if (/[\u0000-\u001f\u007f]/.test(name)) { toast('设备名称不能包含控制字符', 'error'); if (input) input.focus(); return; }
    }
    if (name === (prefs.displayName || '')) {
      state.deviceNameDirty = false; updateDeviceNameUi();
      toast(reset ? '设备名称已经与主机名一致' : '设备名称与当前设置相同', 'info');
      return;
    }
    state.deviceNameBusy = true;
    updateDeviceNameUi();
    showPanelNotice('settings-notice', '');
    try {
      const resp = await api('device/name', { method: 'PUT', body: { displayName: name } });
      state.deviceNameDirty = false;
      let applied = false;
      if (resp && typeof resp === 'object') {
        if (resp.preferences && typeof resp.preferences === 'object') applied = applyPreferences(resp.preferences);
        else if (resp.displayName !== undefined || resp.webService !== undefined || resp.desktop !== undefined) applied = applyPreferences(resp);
      }
      if (!applied) await loadPreferences({ silent: true, force: true });
      toast(reset ? `已将设备名称恢复为主机名「${name}」` : `设备名称已保存为「${name}」`, 'ok');
      // The cloud device list may be cached; refresh it silently when it was already loaded.
      if (state.cloudLoaded && state.cloud) loadCloudDevices({ silent: true });
    } catch (err) {
      if (err.status !== 401) {
        showPanelNotice('settings-notice', `保存设备名称失败：${err.message || '请求失败'}`, 'error');
        toast(`保存设备名称失败：${err.message || '请求失败'}`, 'error');
      }
    } finally {
      state.deviceNameBusy = false;
      updateDeviceNameUi();
      updateWebServiceUi();
    }
  }

  async function setWebService(enabled) {
    if (state.webBusy) return;
    const prefs = state.prefs;
    if (!prefs || state.prefsUnsupported) { toast('当前后端不支持 Web 服务设置', 'error'); updateWebServiceUi(); return; }
    if (prefs.desktop === false) {
      toast('Web 服务仅能在桌面版应用中开启或关闭', 'error');
      updateWebServiceUi();
      return;
    }
    state.webBusy = true;
    state.webPendingEnabled = !!enabled;
    updateWebServiceUi();
    showPanelNotice('settings-notice', '');
    try {
      const data = await api('web-service', { method: 'PUT', body: { enabled: !!enabled } });
      const ws = normalizeWebService(data && (data.webService || data));
      if (!ws) throw new Error('响应格式异常');
      state.webService = ws;
      if (state.prefs) state.prefs.webService = ws;
      if (ws.error) toast(`Web 服务启动失败：${ws.error}`, 'error');
      else toast(enabled ? 'Web 服务已启用，可在浏览器中打开管理页面' : 'Web 服务已关闭', 'ok');
    } catch (err) {
      if (err.status !== 401) {
        const ws = err.data ? normalizeWebService(err.data.webService || null) : null;
        if (ws) { state.webService = ws; if (state.prefs) state.prefs.webService = ws; }
        let msg;
        if (err.code === 'web_service_unavailable') msg = '当前不是桌面模式，Web 服务只能在桌面版应用中开启或关闭。';
        else if (err.code === 'web_bind_failed') msg = `Web 服务启动失败：${err.message || '端口绑定失败'}`;
        else msg = `切换 Web 服务失败：${err.message || '请求失败'}`;
        showPanelNotice('settings-notice', msg, 'error');
        toast(msg, 'error');
      }
    } finally {
      state.webBusy = false;
      updateWebServiceUi();
      updateDeviceNameUi();
      await loadPreferences({ silent: true, force: true });
    }
  }

  async function copyWebUrl() {
    const ws = state.webService || (state.prefs && state.prefs.webService);
    if (!ws || !ws.listening) { toast('Web 服务尚未启用，启用后才能访问该地址', 'error'); return; }
    const url = ws.url || DEFAULT_WEB_URL;
    try {
      if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
        await navigator.clipboard.writeText(url);
        toast('访问地址已复制', 'ok');
        return;
      }
    } catch (err) { /* fall back to selection copy below */ }
    const input = $('#web-url');
    if (input) {
      try {
        input.focus();
        input.select();
        try { input.setSelectionRange(0, url.length); } catch (err) { /* ignore */ }
        const ok = typeof document.execCommand === 'function' && document.execCommand('copy');
        try { input.setSelectionRange(0, 0); } catch (err) { /* ignore */ }
        input.blur();
        if (ok) { toast('访问地址已复制', 'ok'); return; }
      } catch (err) { /* ignore */ }
    }
    toast('无法自动复制，请手动选择地址后复制', 'error');
  }

  function openWebUrl() {
    const ws = state.webService || (state.prefs && state.prefs.webService);
    if (!ws || !ws.listening) { toast('Web 服务尚未启用，请先开启服务', 'error'); return; }
    try {
      // Do not pass "noopener" as a window feature: Chromium then returns null
      // even when the tab opened successfully. Sever the opener afterwards.
      const opened = window.open(ws.url || DEFAULT_WEB_URL, '_blank');
      if (opened) { try { opened.opener = null; } catch (err) { /* ignore */ } }
      else toast('已请求在新窗口打开；若浏览器没有响应，请复制地址后手动访问', 'info');
    } catch (err) {
      toast('无法自动打开浏览器窗口，请复制地址后手动访问', 'error');
    }
  }

  function normalizeLocationItem(raw) {
    if (!raw || typeof raw !== 'object') return null;
    const path = typeof raw.path === 'string' ? raw.path : '';
    const id = raw.id !== undefined && raw.id !== null && String(raw.id) !== '' ? String(raw.id) : path;
    if (!id && !path) return null;
    return {
      id: id || path,
      path,
      label: raw.label !== undefined && raw.label !== null && String(raw.label).trim() ? String(raw.label).trim() : '',
      createdAt: raw.createdAt,
      current: raw.current === true,
      active: raw.active === true,
      isDefault: raw.isDefault === true,
      exists: raw.exists === undefined ? true : raw.exists === true
    };
  }

  function normalizeBackupLocations(data) {
    if (!data || typeof data !== 'object' || Array.isArray(data)) return null;
    const rawList = Array.isArray(data.locations) ? data.locations : (Array.isArray(data.items) ? data.items : []);
    const locations = [];
    rawList.forEach((it) => {
      const item = normalizeLocationItem(it);
      if (item) locations.push(item);
    });
    const current = typeof data.current === 'string' ? data.current : '';
    const currentActive = typeof data.currentActive === 'string' ? data.currentActive : '';
    const def = typeof data.default === 'string' ? data.default : (typeof data.defaultPath === 'string' ? data.defaultPath : '');
    const desired = typeof data.desired === 'string' ? data.desired : current;
    return {
      current: current || desired,
      currentActive,
      default: def,
      desired: desired || current,
      restartRequired: data.restartRequired === true,
      locations
    };
  }

  function applyBackupLocations(data) {
    const view = normalizeBackupLocations(data);
    if (!view) return false;
    state.locations = view;
    state.locationsLoaded = true;
    state.locationsUnsupported = false;
    state.locationsError = null;
    state.locationsUpdatedAt = new Date().toISOString();
    if (state.prefs && view.restartRequired) state.prefs.restartRequired = true;
    applyStorageModeUi();
    renderLocations();
    renderOverviewIfVisible();
    return true;
  }

  async function loadBackupLocations(opts = {}) {
    if (state.locationsLoading && !opts.force) return false;
    state.locationsLoading = true;
    updateLocationsControls();
    try {
      const data = await api('backup-locations');
      if (!applyBackupLocations(data)) throw new Error('响应格式异常');
      if (!opts.silent) state.locationsNotice = null;
      return true;
    } catch (err) {
      if (err.status === 401) return false;
      state.locationsError = err;
      if (isUnsupportedError(err)) {
        state.locationsUnsupported = true;
        state.locationsNotice = null;
        applyStorageModeUi();
      } else if (!opts.silent) {
        state.locationsNotice = { text: `读取备份位置失败：${err.message || '请求失败'}`, level: 'error' };
        if (state.tab === 'locations') toast(`读取备份位置失败：${err.message || '请求失败'}`, 'error');
      }
      return false;
    } finally {
      state.locationsLoading = false;
      renderLocations();
      renderOverviewIfVisible();
      updateLocationsControls();
    }
  }

  function locationIsProtected(l, loc) {
    if (!l) return false;
    const view = loc || state.locations || {};
    return !!(l.current || l.active || l.isDefault
      || samePath(l.path, view.current) || samePath(l.path, view.currentActive) || samePath(l.path, view.default));
  }

  function renderLocationsNotice(manualRestart) {
    if (state.locationsNotice && state.locationsNotice.text) {
      showPanelNotice('locations-notice', state.locationsNotice.text, state.locationsNotice.level || 'warn');
      return;
    }
    if (manualRestart) {
      showPanelNotice('locations-notice', '新的备份根目录已保存，但当前后台仍在用旧根目录；需要重新启动应用后生效。请关闭并重新打开澎湃备份，然后回到本页确认。', 'warn');
      return;
    }
    if (state.locationsUnsupported) {
      showPanelNotice('locations-notice', '此版本后端未提供统一备份位置管理；仍可在本页下方使用旧版共享根目录内的备份子目录选择。', 'warn');
      return;
    }
    showPanelNotice('locations-notice', '');
  }

  function renderLocations() {
    if (!document.getElementById('panel-locations')) return;
    const loc = state.locations;
    const prefs = state.prefs;
    const pendingRestart = !!(state.locationRestartPending && state.locationRestartAuto);
    const manualRestart = !!(loc && loc.restartRequired && !pendingRestart);
    const banner = $('#loc-restart-banner');
    if (banner) {
      if (pendingRestart) {
        banner.hidden = false;
        setText('loc-restart-title', '正在重启后台以应用新根目录…');
        setText('loc-restart-text', '请保持窗口开启。后台恢复后页面会自动刷新状态；如果页面没有自动重新载入，请稍候片刻或手动刷新本页。');
      } else {
        banner.hidden = true;
      }
    }
    renderLocationsNotice(manualRestart && !pendingRestart);

    const rootWarning = (prefs && prefs.backupRootWarning) || '';
    setText('loc-root-warning', rootWarning);
    const rootWarnEl = $('#loc-root-warning');
    if (rootWarnEl) rootWarnEl.hidden = !rootWarning;

    let activePath = '';
    if (loc) activePath = loc.currentActive || loc.current || '';
    else if (prefs) activePath = prefs.backupRootCurrent || prefs.backupRoot || '';
    const currentEl = $('#loc-current-path');
    if (currentEl) {
      const text = activePath || (state.locationsUnsupported ? '此版本后端未提供备份位置管理'
        : state.locationsLoading ? '正在读取…' : '尚未配置备份位置');
      currentEl.textContent = text;
      currentEl.title = activePath || '';
    }
    const badge = $('#loc-current-badge');
    if (badge) {
      if (pendingRestart) { badge.textContent = '正在切换…'; badge.className = 'badge warn'; }
      else if (loc && loc.restartRequired) { badge.textContent = '待重启生效'; badge.className = 'badge warn'; }
      else if (activePath) { badge.textContent = '使用中'; badge.className = 'badge ok'; }
      else { badge.textContent = state.locationsUnsupported ? '—' : '未配置'; badge.className = 'badge warn'; }
    }
    const heroCurrent = $('#loc-hero-current');
    if (heroCurrent) {
      heroCurrent.textContent = activePath || (state.locationsUnsupported ? '此版本后端未提供备份位置管理'
        : state.locationsLoading ? '正在读取…' : '尚未配置备份根目录');
      heroCurrent.title = activePath || '';
    }
    const heroBadge = $('#loc-hero-badge');
    if (heroBadge) {
      if (pendingRestart) { heroBadge.textContent = '正在切换…'; heroBadge.dataset.state = 'warn'; }
      else if (loc && loc.restartRequired) { heroBadge.textContent = '待重启生效'; heroBadge.dataset.state = 'warn'; }
      else if (activePath) { heroBadge.textContent = '使用中'; heroBadge.dataset.state = 'ok'; }
      else { heroBadge.textContent = state.locationsUnsupported ? '不可用' : '未配置'; heroBadge.dataset.state = 'idle'; }
    }
    setText('loc-default-path', (loc && loc.default) || (prefs && prefs.defaultBackupRoot) || '—');
    const pendingRow = $('#loc-pending-row');
    const pendingPath = loc && loc.restartRequired ? (loc.desired || loc.current || '') : '';
    if (pendingRow) pendingRow.hidden = !pendingPath || pendingRestart;
    setText('loc-pending-path', pendingPath || '—');
    setText('loc-updated-at', state.locationsUpdatedAt ? `更新于 ${fmtClock(state.locationsUpdatedAt)}` : '—');

    const listEl = $('#loc-list');
    if (listEl) {
      if (!loc) {
        if (state.locationsLoading) {
          listEl.innerHTML = '<div class="cloud-loading"><span class="spinner" aria-hidden="true"></span><span>正在读取已保存的位置…</span></div>';
        } else if (state.locationsUnsupported) {
          listEl.innerHTML = `<div class="loc-empty">${icon('folder')}<strong>此版本后端不支持统一备份位置管理</strong><span>仍可在本页下方使用旧版共享根目录内的备份子目录选择。</span></div>`;
        } else if (state.locationsError) {
          listEl.innerHTML = `<div class="loc-empty">${icon('alert')}<strong>已保存的位置暂不可用</strong><span>请查看上方提示后点击「刷新」重试。</span></div>`;
        } else {
          listEl.innerHTML = '<p class="muted small">正在读取已保存的位置…</p>';
        }
      } else {
        const items = loc.locations || [];
        if (!items.length) {
          listEl.innerHTML = `<div class="loc-empty">${icon('drive')}<strong>还没有可管理的位置</strong><span>设置备份根目录后，已保存的位置会显示在这里。</span></div>`;
        } else {
          listEl.innerHTML = items.map((l) => {
            const prot = locationIsProtected(l, loc);
            const badges = [];
            if (l.current) badges.push('<span class="badge accent">当前</span>');
            if (l.active && !l.current) badges.push('<span class="badge ok">生效中</span>');
            if (l.isDefault) badges.push('<span class="badge plain">默认</span>');
            if (l.exists === false) badges.push('<span class="badge bad">目录不存在</span>');
            const fallback = l.isDefault ? '默认备份位置' : (l.current ? '当前备份位置' : '备份位置');
            const label = l.label || fallback;
            const meta = [];
            if (l.createdAt !== undefined && l.createdAt !== null && l.createdAt !== '') meta.push(`<span>添加于 ${esc(fmtTime(l.createdAt))}</span>`);
            if (l.exists === false) meta.push('<span class="loc-missing">此文件夹当前不存在</span>');
            meta.push(prot ? '<span>当前、生效中或默认位置受保护</span>' : '<span>非当前使用中的位置</span>');
            let actions;
            if (prot) {
              actions = '<span class="loc-protected">受保护 · 不可移除或删除</span>';
            } else {
              const lock = state.locActionBusy ? ' disabled' : '';
              const name = esc(label);
              actions = `<button class="btn tiny ghost" type="button" data-action="loc-remove" data-id="${esc(l.id)}" data-name="${name}"${lock}>移除记录</button>`
                + (l.exists !== false ? `<button class="btn tiny danger-ghost" type="button" data-action="loc-delete" data-id="${esc(l.id)}" data-name="${name}"${lock}>删除文件夹</button>` : '');
            }
            return `<div class="loc-row${l.current ? ' is-current' : ''}" data-location-id="${esc(l.id)}" data-location-path="${esc(l.path)}">
              <div class="loc-main">
                <div class="loc-title"><span>${esc(label)}</span>${badges.join('')}</div>
                <div class="loc-path">${esc(l.path || '—')}</div>
                <div class="loc-meta">${meta.join('')}</div>
              </div>
              <div class="loc-actions">${actions}</div>
            </div>`;
          }).join('');
        }
      }
    }
    updateLocationsControls();
  }

  function updateLocationsControls() {
    if (!document.getElementById('panel-locations')) return;
    const unavailable = !!state.locationsUnsupported;
    const desktop = !state.prefs || state.prefs.desktop !== false;
    const pick = $('#btn-location-pick');
    const submit = $('#btn-location-submit');
    const input = $('#loc-path-input');
    const labelInput = $('#loc-label-input');
    const migrate = $('#loc-migrate-check');
    const applying = !!(state.locationRestartPending && state.locationRestartAuto);
    if (pick) {
      pick.disabled = unavailable || state.pickBusy || state.locationBusy || applying || !desktop;
      const span = pick.querySelector('span');
      if (span) span.textContent = state.pickBusy ? '正在打开选择器…' : '选择文件夹…';
      pick.title = !desktop ? '系统文件夹选择器仅在桌面版中可用，请手动输入路径' : '打开系统文件夹选择器';
    }
    if (submit) {
      submit.disabled = unavailable || state.locationBusy || state.pickBusy || applying;
      submit.textContent = state.locationBusy ? '正在处理…' : (applying || state.locationRestartPending ? '正在应用新位置…' : '应用并重启');
    }
    const locked = unavailable || state.locationBusy || applying;
    [input, labelInput, migrate].forEach((el) => { if (el) el.disabled = locked; });
    setText('loc-form-hint', state.locationBusy ? '正在复制备份数据并切换备份根目录，请保持应用开启，稍候…'
      : applying ? '后台正在重启以应用新根目录，请保持窗口开启，稍候会自动恢复。'
      : '应用新根目录后后台可能会短暂重启，页面会自动等待并恢复。');
  }

  async function chooseLocationFolder() {
    if (state.pickBusy || state.locationBusy || state.locationRestartPending) return;
    if (state.locationsUnsupported) { toast('当前后端不支持选择文件夹', 'error'); return; }
    if (state.prefsLoaded && state.prefs && state.prefs.desktop === false) {
      toast('系统文件夹选择器仅在桌面版中可用，请手动输入完整路径', 'error');
      return;
    }
    state.pickBusy = true;
    state.locationsNotice = null;
    renderLocations();
    try {
      const data = await api('backup-locations/pick-folder', { method: 'POST', body: {} });
      if (data && data.cancelled) {
        toast('已取消选择文件夹', 'info');
      } else {
        const chosen = data && (data.path || data.folder || data.dir);
        if (!chosen || typeof chosen !== 'string') throw new Error('文件夹选择器未返回路径');
        const input = $('#loc-path-input');
        if (input) { input.value = chosen; input.focus(); }
        toast('已选择文件夹，请确认后点击「应用并重启」', 'info');
      }
    } catch (err) {
      if (err.status !== 401) {
        const msg = err.message || '请求失败';
        state.locationsNotice = { text: `选择文件夹失败：${msg}`, level: 'error' };
        toast(`选择文件夹失败：${msg}`, 'error');
      }
    } finally {
      state.pickBusy = false;
      renderLocations();
    }
  }

  async function setBackupLocation() {
    if (state.locationBusy || state.pickBusy || state.locationRestartPending) return;
    if (state.locationsUnsupported) { toast('当前后端不支持备份位置管理', 'error'); return; }
    const input = $('#loc-path-input');
    const path = input ? String(input.value || '').trim() : '';
    if (!path) { toast('请先选择或输入新的备份根目录', 'error'); if (input) input.focus(); return; }
    if (/[\u0000-\u001f\u007f]/.test(path)) { toast('文件夹路径包含无效字符', 'error'); if (input) input.focus(); return; }
    const winAbs = /^[A-Za-z]:[\\/]/.test(path) || /^\\\\[^\\/]+[\\/][^\\/]+/.test(path);
    if (!winAbs && !path.startsWith('/')) {
      toast('请输入绝对路径作为备份根目录，例如 E:\\Pengpai\\', 'error');
      if (input) input.focus();
      return;
    }
    const loc = state.locations;
    const activeNow = loc ? (loc.currentActive || '') : '';
    if (activeNow && samePath(path, activeNow)) { toast('这个文件夹已经是当前生效的备份根目录', 'info'); return; }
    const migrateEl = $('#loc-migrate-check');
    const migrate = !!(migrateEl && migrateEl.checked);
    const labelEl = $('#loc-label-input');
    const label = labelEl ? String(labelEl.value || '').trim() : '';
    state.locationBusy = true;
    state.locationsNotice = null;
    renderLocations();
    try {
      const payload = { path, migrate: migrate, activate: true };
      if (label) payload.label = label;
      const data = await api('backup-locations', { method: 'POST', body: payload });
      const restartScheduled = !!(data && data.restartScheduled === true);
      const restartRequired = !!(data && (data.restartRequired === true || restartScheduled));
      if (data && Array.isArray(data.locations)) applyBackupLocations(data);
      if (restartScheduled) {
        state.locationBusy = false;
        beginLocationRestart(path, true);
        return;
      }
      if (restartRequired) {
        // Non-desktop backends cannot restart themselves; ask the user to relaunch.
        state.locationBusy = false;
        await Promise.allSettled([
          loadBackupLocations({ silent: true, force: true }),
          loadPreferences({ silent: true, force: true }),
          loadStorageLayout({ silent: true, force: true })
        ]);
        toast('新根目录已保存，请重新启动应用后生效', 'ok');
        return;
      }
      // Applied live (for example when the path equals the already active root).
      state.locationBusy = false;
      if (input) input.value = '';
      if (labelEl) labelEl.value = '';
      await Promise.allSettled([
        loadBackupLocations({ silent: true, force: true }),
        loadPreferences({ silent: true, force: true }),
        loadStorageLayout({ silent: true, force: true }),
        loadStorage({ silent: true }), loadRecords({ silent: true, ignoreFilters: true }),
        loadTrash({ silent: true }), loadTasks({ silent: true, force: true })
      ]);
      toast('备份位置已更新', 'ok');
    } catch (err) {
      if (err.status !== 401) {
        let msg = err.message || '请求失败';
        if (err.code === 'backup_in_progress') msg += '（请先停止手机备份会话或跨设备只读共享，再切换位置）';
        else if (err.code === 'target_not_empty') msg += '（请取消勾选「同时复制当前备份数据到新根目录」，或选择一个空文件夹）';
        state.locationsNotice = { text: `设置备份根目录失败：${msg}`, level: 'error' };
        toast(`设置备份根目录失败：${msg}`, 'error');
      }
    } finally {
      state.locationBusy = false;
      const applying = !!(state.locationRestartPending && state.locationRestartAuto);
      if (!applying) await loadPreferences({ silent: true });
      renderLocations();
      updateLocationsControls();
      renderOverviewIfVisible();
    }
  }

  function beginLocationRestart(targetPath, auto) {
    state.locationRestartPending = true;
    state.locationRestartAuto = !!auto;
    state.locationRestartStartedAt = Date.now();
    state.locationTargetPath = targetPath || '';
    state.locationsNotice = null;
    clearTimeout(state.locationRestartTimer);
    state.locationRestartTimer = setTimeout(pollLocationRestart, 1200);
    renderLocations();
  }

  async function pollLocationRestart() {
    if (!state.locationRestartPending || !state.locationRestartAuto) return;
    let loc = null, prefs = null;
    try { loc = await api('backup-locations'); } catch (err) { if (err.status === 401) return; }
    try { prefs = await api('preferences'); } catch (err) { if (err.status === 401) return; }
    if (loc && applyBackupLocations(loc)) {
      const active = state.locations.currentActive || '';
      const desired = state.locations.desired || state.locations.current || '';
      const target = state.locationTargetPath || '';
      const done = !state.locations.restartRequired && !!active
        && (!target || samePath(active, target)) && (!desired || samePath(active, desired));
      if (done) {
        if (prefs) applyPreferences(prefs);
        await finishLocationRestart();
        return;
      }
    } else if (prefs && applyPreferences(prefs)) {
      // preferences may arrive before the full view; keep polling for the applied root.
    }
    if (Date.now() - state.locationRestartStartedAt > LOCATION_WAIT_LIMIT_MS) {
      state.locationRestartPending = false;
      state.locationRestartAuto = false;
      clearTimeout(state.locationRestartTimer);
      state.locationsNotice = {
        text: '等待后台重启超时。新位置已保存，但页面尚未确认新后台已生效；请稍候重新加载本页，或重新启动澎湃备份。',
        level: 'warn'
      };
      renderLocations();
      renderOverviewIfVisible();
      return;
    }
    updateLocationsControls();
    state.locationRestartTimer = setTimeout(pollLocationRestart, LOCATION_POLL_MS);
  }

  async function finishLocationRestart() {
    state.locationRestartPending = false;
    state.locationRestartAuto = false;
    clearTimeout(state.locationRestartTimer);
    state.locationTargetPath = '';
    const input = $('#loc-path-input');
    if (input) input.value = '';
    const labelEl = $('#loc-label-input');
    if (labelEl) labelEl.value = '';
    renderLocations();
    updateLocationsControls();
    await Promise.allSettled([
      loadStorage({ silent: true }),
      loadStorageLayout({ silent: true, force: true }),
      loadRecords({ silent: true, ignoreFilters: true }),
      loadTrash({ silent: true }),
      loadTasks({ silent: true, force: true }),
      loadPreferences({ silent: true, force: true })
    ]);
    renderOverviewIfVisible();
    toast('新的备份根目录已生效', 'ok');
  }

  function locationRowFromEvent(el) {
    const id = el && el.dataset ? (el.dataset.id || '') : '';
    const items = (state.locations && state.locations.locations) || [];
    return { id, row: items.find((l) => String(l.id) === String(id)) || null };
  }

  function promptRemoveLocation(el) {
    const { id, row } = locationRowFromEvent(el);
    if (!row) { toast('位置列表已变化，请刷新后重试', 'error'); loadBackupLocations({ force: true }); return; }
    if (locationIsProtected(row, state.locations)) { toast('当前、生效中或默认备份位置受保护，不能移除记录', 'error'); return; }
    const name = row.label || row.path || '该位置';
    askConfirm({
      title: '移除已保存的备份位置',
      confirmLabel: '移除记录',
      message: `将从备份位置列表中移除「${name}」（${row.path}）。\n\n只会移除这条记录，不会删除该文件夹或其中的任何备份文件。`,
      onConfirm: async () => {
        state.locActionBusy = `remove:${id}`;
        renderLocations();
        try {
          const data = await api(`backup-locations/${encodeURIComponent(id)}?deleteFiles=false&confirm=false`, { method: 'DELETE', body: {} });
          if (data && Array.isArray(data.locations)) applyBackupLocations(data);
          await Promise.allSettled([loadBackupLocations({ silent: true, force: true }), loadPreferences({ silent: true, force: true })]);
          state.locationsNotice = null;
          toast('已移除位置记录，文件夹与其中的文件均已保留', 'ok');
        } catch (err) {
          if (err.status !== 401) {
            state.locationsNotice = { text: `移除位置记录失败：${err.message || '请求失败'}`, level: 'error' };
            loadBackupLocations({ silent: true, force: true });
          }
          throw err;
        } finally {
          state.locActionBusy = '';
          renderLocations();
          renderOverviewIfVisible();
        }
      }
    });
  }

  function promptDeleteLocation(el) {
    const { id, row } = locationRowFromEvent(el);
    if (!row) { toast('位置列表已变化，请刷新后重试', 'error'); loadBackupLocations({ force: true }); return; }
    if (locationIsProtected(row, state.locations)) { toast('当前、生效中或默认备份位置受保护，不能删除文件夹', 'error'); return; }
    const name = row.label || row.path || '该位置';
    askConfirm({
      title: '删除备份位置文件夹',
      confirmLabel: '删除文件夹',
      danger: true,
      requireCheck: true,
      checkLabel: '我确认永久删除该文件夹及其中的全部文件，此操作不可恢复',
      message: `将从磁盘递归删除文件夹「${name}」：\n${row.path}\n\n该文件夹内的所有文件（包括备份）都会被永久删除，不会进入回收站，也无法恢复。\n\n只有不属于当前、生效中或默认的已保存位置才允许执行。`,
      onConfirm: async () => {
        state.locActionBusy = `delete:${id}`;
        renderLocations();
        try {
          const data = await api(`backup-locations/${encodeURIComponent(id)}?deleteFiles=true&confirm=true`, { method: 'DELETE', body: {} });
          if (data && Array.isArray(data.locations)) applyBackupLocations(data);
          await Promise.allSettled([loadBackupLocations({ silent: true, force: true }), loadPreferences({ silent: true, force: true })]);
          state.locationsNotice = null;
          let extra = '';
          if (data && data.files !== undefined) extra = `（已删除 ${asNumber(data.files, 0)} 个文件，${fmtBytes(asNumber(data.bytes, 0))}）`;
          toast(`已删除备份位置文件夹${extra}`, 'ok');
        } catch (err) {
          if (err.status !== 401) {
            state.locationsNotice = { text: `删除文件夹失败：${err.message || '请求失败'}`, level: 'error' };
            loadBackupLocations({ silent: true, force: true });
          }
          throw err;
        } finally {
          state.locActionBusy = '';
          renderLocations();
          renderOverviewIfVisible();
        }
      }
    });
  }

  // ---------------------------------------------------------------- overview dashboard
  const SESSION_SHORT_SUB = {
    idle: '尚未登录小米账号，点击前往扫码',
    starting: '正在启动协议运行时…',
    connecting: '正在连接协议服务…',
    awaiting_scan: '等待用小米手机扫码授权',
    authorizing: '扫码已确认，正在完成授权…',
    authorized: '授权成功，正在发布存储服务…',
    publishing: '正在发布存储服务，等待手机发现…',
    published: '存储服务已发布，可被手机发现',
    login_required: '需要登录，点击前往扫码授权',
    expired: '授权已过期，请重新扫码登录',
    error: '会话异常，请查看运行日志',
    stopping: '正在停止协议进程…',
    stopped: '会话已停止，凭据仍保留在本机',
    closed: '本次会话已结束',
    exited: '协议进程已退出，请查看错误信息'
  };

  // ================================================================ multi-platform hub
  // The prototype's Apple/Harmony/Xiaomi cards are driven only by real APIs or
  // honest static evaluation copy. Missing endpoints degrade defensively.
  const MP_FALLBACK_PLATFORMS = [
    { id: 'xiaomi', name: '小米', status: 'supported', capabilities: { backup: true, multipleDevices: true, restore: true, contentBrowse: true }, summary: '已支持' },
    { id: 'apple', name: 'Apple', status: 'tools_missing', capabilities: { backup: false, multipleDevices: true, restore: false, contentBrowse: false, encryptedBackup: false }, summary: '本机 Apple 备份组件就绪后可备份' },
    { id: 'harmony', name: '鸿蒙', status: 'evaluation', capabilities: { backup: false, multipleDevices: false, restore: false, contentBrowse: false, encryptedBackup: false }, summary: '可行性评估中' }
  ];

  function normalizePlatforms(raw) {
    const list = Array.isArray(raw) ? raw : (raw && Array.isArray(raw.platforms) ? raw.platforms : null);
    return MP_FALLBACK_PLATFORMS.map((fb) => {
      const hit = list ? list.find((p) => p && String(p.id) === fb.id) : null;
      const r = hit && typeof hit === 'object' ? hit : {};
      return {
        id: fb.id,
        name: r.name ? String(r.name) : fb.name,
        status: r.status ? String(r.status) : fb.status,
        capabilities: Object.assign({}, fb.capabilities, (r.capabilities && typeof r.capabilities === 'object') ? r.capabilities : {}),
        summary: r.summary ? String(r.summary) : fb.summary,
        detail: r.detail ? String(r.detail) : ''
      };
    });
  }
  function applePlatformInfo() {
    return (state.platforms || MP_FALLBACK_PLATFORMS).find((p) => p.id === 'apple') || MP_FALLBACK_PLATFORMS[1];
  }
  function xiaomiPlatformInfo() {
    return (state.platforms || MP_FALLBACK_PLATFORMS).find((p) => p.id === 'xiaomi') || MP_FALLBACK_PLATFORMS[0];
  }
  // True=ready, False=not ready, null=still checking. The unified /platforms
  // status is authoritative; legacy "supported" falls back to /capabilities.
  function xiaomiReadiness() {
    const p = xiaomiPlatformInfo();
    const status = String(p.status || '').toLowerCase();
    if (status === 'ready') return true;
    if (status === 'not_ready' || status === 'unready') return false;
    const caps = state.capabilities;
    if (!caps) return null;
    const protocol = !!(caps.protocol && caps.protocol.available);
    const helper = !!(caps.features && caps.features.smbHelperFound);
    return protocol && helper;
  }
  function xiaomiReadinessLabel() {
    const r = xiaomiReadiness();
    return r === true ? '就绪' : (r === false ? '未就绪' : '检查中');
  }
  function updateReadinessBadges() {
    const xiEl = $('#nav-xiaomi-flag');
    if (xiEl) {
      const ready = xiaomiReadiness();
      const text = ready === true ? '就绪' : (ready === false ? '未就绪' : '检查中');
      xiEl.textContent = text;
      xiEl.className = `nav-flag${ready === true ? ' nav-flag--ok' : ready === false ? ' nav-flag--bad' : ''}`;
      xiEl.title = ready === true ? '小米协议运行时与 SMB 助手已就绪' : ready === false ? '小米备份工具未就绪：请检查协议运行时与 SMB 助手' : '正在检查小米备份工具';
    }
    const apEl = $('#nav-apple-flag');
    if (apEl) {
      const st = appleStatusView();
      if (st.ready) { apEl.textContent = '就绪'; apEl.className = 'nav-flag nav-flag--ok'; apEl.title = 'Apple 工具与设备服务已就绪'; }
      else if (!state.appleLoaded && !state.apple) { apEl.textContent = '检查中'; apEl.className = 'nav-flag'; apEl.title = '正在检查 Apple 工具与设备服务'; }
      else { apEl.textContent = '未就绪'; apEl.className = 'nav-flag nav-flag--bad'; apEl.title = `Apple 未就绪：${st.text || '请检查工具与驱动'}`; }
    }
    const hmEl = $('#nav-harmony-flag');
    if (hmEl) { hmEl.textContent = '未就绪'; hmEl.className = 'nav-flag nav-flag--bad'; hmEl.title = '鸿蒙备份尚未实现，当前仅提供接入评估'; }
  }
  // One source of truth for the context-sensitive session pill. Xiaomi session
  // is only shown inside Xiaomi workspace; Apple/Harmony show their own state
  // in their workspaces; other pages hide it.
  function updateTopbarSessionPill() {
    const pill = $('#pill-session');
    if (!pill) return;
    const tab = state.tab || 'overview';
    if (XIAOMI_WORKSPACE_TABS.includes(tab)) {
      const snap = state.session || {};
      const st = snap.state || 'idle';
      const label = (typeof SESSION_LABELS !== 'undefined' && SESSION_LABELS[st]) || st;
      const tone = (typeof STATE_TONE !== 'undefined' && STATE_TONE[st]) || 'idle';
      pill.hidden = false;
      pill.dataset.tabLink = 'session';
      pill.title = '前往小米登录与会话';
      setPill('pill-session', tone, `小米会话：${label}`);
      return;
    }
    if (tab === 'apple') {
      const m = state.apple;
      const sv = appleStatusView();
      let text = '检查中';
      let tone = 'idle';
      if (state.appleLoaded || m) {
        if (!m || !sv.ready) {
          text = '未就绪'; tone = 'bad';
        } else {
          const tasks = Array.isArray(state.tasks) ? state.tasks : [];
          const active = tasks.some((t) => String(t.source || '').toLowerCase() === 'apple' && isTaskActive(t));
          const connected = Array.isArray(m.connected) ? m.connected.length : 0;
          if (active) { text = '备份中'; tone = 'warn'; }
          else if (connected > 0) { text = `已连接 ${connected} 台`; tone = 'ok'; }
          else { text = '空闲'; tone = 'idle'; }
        }
      }
      pill.hidden = false;
      pill.dataset.tabLink = 'apple';
      pill.title = '查看 Apple 备份工作区';
      setPill('pill-session', tone, `Apple 会话：${text}`);
      return;
    }
    if (tab === 'harmony') {
      pill.hidden = false;
      pill.dataset.tabLink = 'harmony';
      pill.title = '查看鸿蒙接入评估';
      setPill('pill-session', 'idle', '鸿蒙会话：未接入');
      return;
    }
    pill.hidden = true;
  }
  function appleCapability(name, fallback) {
    const p = applePlatformInfo();
    const v = p && p.capabilities ? p.capabilities[name] : undefined;
    if (typeof v === 'boolean') return v;
    return fallback === undefined ? false : fallback;
  }
  async function loadPlatforms() {
    try {
      const data = await api('platforms');
      state.platforms = normalizePlatforms(data);
      state.platformsError = null;
    } catch (err) {
      if (err.status === 401) return;
      // 404 / legacy backend: fall back to the documented platform inference.
      state.platformsError = isUnsupportedError(err) ? null : err;
      state.platforms = normalizePlatforms(null);
    }
    state.platformsLoaded = true;
    renderPlatformChrome();
  }

  function normalizeXiaomiDevices(data) {
    const list = Array.isArray(data) ? data : (data && Array.isArray(data.devices) ? data.devices : null);
    if (!list) return null;
    return list.filter((d) => d && typeof d === 'object').map((d) => ({
      id: d.id !== undefined && d.id !== null ? String(d.id) : '',
      name: d.name ? String(d.name) : '未命名设备',
      directory: d.directory ? String(d.directory) : '',
      recordCount: asNumber(d.recordCount, 0),
      completeCount: asNumber(d.completeCount, 0),
      incompleteCount: asNumber(d.incompleteCount, 0),
      totalBytes: asNumber(d.totalBytes, 0),
      lastBackupAt: d.lastBackupAt || ''
    }));
  }
  async function loadXiaomiDevices() {
    try {
      const data = await api('devices');
      const norm = normalizeXiaomiDevices(data);
      if (!norm) throw new Error('设备接口返回格式无法识别');
      state.xiaomiDevices = norm;
      state.xiaomiDevicesError = null;
    } catch (err) {
      if (err.status === 401) return;
      state.xiaomiDevicesError = err;
      // Keep null so xiaomiDeviceList() can fall back to records.devices.
      state.xiaomiDevices = null;
    }
    state.xiaomiDevicesLoaded = true;
    renderOverviewIfVisible();
    renderDevicesIfVisible();
    renderXiaomiWorkspace();
  }
  function mergeXiaomiDevices(primary, secondary) {
    const out = (primary || []).map((d) => Object.assign({}, d));
    (secondary || []).forEach((r) => {
      const hit = out.find((d) => (d.directory && r.directory && d.directory === r.directory)
        || (d.id && r.id && d.id === r.id)
        || (!d.directory && !d.id && d.name === r.name));
      if (!hit) { out.push(Object.assign({}, r)); return; }
      if (!hit.directory && r.directory) hit.directory = r.directory;
      if (!hit.id && r.id) hit.id = r.id;
      ['recordCount', 'completeCount', 'incompleteCount', 'totalBytes'].forEach((k) => {
        if (!asNumber(hit[k], 0) && asNumber(r[k], 0)) hit[k] = asNumber(r[k], 0);
      });
      if (!hit.lastBackupAt && r.lastBackupAt) hit.lastBackupAt = r.lastBackupAt;
      if (!hit.name && r.name) hit.name = r.name;
    });
    return out;
  }
  function xiaomiDeviceList() {
    const api = Array.isArray(state.xiaomiDevices) ? state.xiaomiDevices : [];
    const rec = state.records && Array.isArray(state.records.devices) ? (normalizeXiaomiDevices(state.records) || []) : [];
    if (api.length || rec.length) return mergeXiaomiDevices(api, rec);
    return Array.isArray(state.xiaomiDevices) ? state.xiaomiDevices : null;
  }
  function xiaomiStats() {
    const xi = xiaomiDeviceList();
    const rec = state.records;
    const sum = rec && rec.summary ? rec.summary : null;
    if (!xi) {
      if (rec && Array.isArray(rec.devices)) {
        return { loaded: true, count: rec.devices.length, bytes: sum ? asNumber(sum.totalBytes, 0) : 0, records: sum ? asNumber(sum.records, 0) : 0 };
      }
      return { loaded: false, count: 0, bytes: 0, records: 0 };
    }
    let bytes = xi.reduce((s, d) => s + asNumber(d.totalBytes, 0), 0);
    let records = xi.reduce((s, d) => s + asNumber(d.recordCount, 0), 0);
    if (sum) {
      if (!bytes) bytes = asNumber(sum.totalBytes, 0);
      if (!records) records = asNumber(sum.records, 0);
    }
    return { loaded: true, count: xi.length, bytes, records };
  }

  // ---------------------------------------------------------------- Xiaomi workspace chrome
  // Shared header for the six Xiaomi sub-pages: tab pills plus a compact real
  // device bar (the same list shown by the overview / devices pages).
  function xiaomiWorkspaceDevices() { return xiaomiDeviceList() || []; }
  function xiaomiDeviceKey(d) { return String((d && (d.directory || d.id)) || ''); }
  function renderXiaomiWorkspace() {
    const ws = document.getElementById('xiaomi-workspace');
    if (!ws) return;
    $$('[data-ws-tab]', ws).forEach((btn) => {
      const on = btn.dataset.wsTab === state.tab;
      btn.classList.toggle('is-active', on);
      btn.setAttribute('aria-selected', on ? 'true' : 'false');
      btn.tabIndex = on ? 0 : -1;
    });
    const devices = xiaomiWorkspaceDevices();
    const count = devices.length;
    setText('xi-ws-device-count', String(count));
    setText('xi-device-count', String(count));
    const stats = xiaomiStats();
    setText('xi-ws-record-count', stats.loaded ? String(stats.records) : '—');
    setText('xi-ws-bytes', stats.loaded ? fmtBytes(stats.bytes) : '—');
    setText('xi-tab-records-count', stats.loaded ? String(stats.records) : '0');
    const pill = $('#xi-ws-pill');
    if (pill) {
      const online = !!(state.session && state.session.state === 'published');
      const xiReady = xiaomiReadiness();
      pill.textContent = online ? '服务在线' : (xiReady === true ? '工具就绪' : xiReady === false ? '工具未就绪' : '检查中');
      pill.className = `mp-pill mp-pill--${online || xiReady === true ? 'ok' : xiReady === false ? 'coral' : 'neutral'}`;
    }
    updateNavBadges();
    const bar = $('#xiaomi-device-switcher');
    if (!bar) return;
    const filterKey = state.xiaomiDeviceFilter || '';
    const loaded = state.xiaomiDevicesLoaded || !!state.records || !!state.xiaomiDevicesError || !!state.recordsError;
    if (!devices.length) {
      if (!loaded) {
        bar.innerHTML = '<div class="ws-switch-empty"><span class="spinner" aria-hidden="true"></span><span>正在读取小米设备…</span></div>';
        return;
      }
      bar.innerHTML = `<div class="ws-switch-empty ws-switch-empty--device">
        <span class="ws-switch-empty-icon" aria-hidden="true">${icon('devices')}</span>
        <div><b>还没有可切换的小米设备</b><span>同一小米账号可绑定并备份多台手机。完成首次备份后，设备会作为独立的大卡片出现在这里。</span></div>
        <button class="btn small" type="button" data-ws-tab="session">前往小米登录</button>
      </div>`;
      return;
    }
    const tiles = [];
    tiles.push(`<button class="ws-switch-tile ws-switch-tile--all${filterKey ? '' : ' is-active'}" type="button" data-action="xiaomi-device-select" data-device="" aria-pressed="${filterKey ? 'false' : 'true'}" title="查看全部小米设备的备份记录">
      <span class="ws-switch-icon ws-switch-icon--all" aria-hidden="true">${icon('devices')}</span>
      <span class="ws-switch-copy"><span class="ws-switch-name">全部小米设备</span><span class="ws-switch-meta">${count} 台 · 汇总查看全部备份记录</span></span>
      <span class="ws-switch-badge">${count} 台</span>
    </button>`);
    devices.forEach((d) => {
      const rawName = String(d.name || '未命名设备');
      const name = esc(rawName);
      const key = xiaomiDeviceKey(d);
      const active = !!key && key === filterKey;
      const latest = d.lastBackupAt || ((latestXiaomiRecordFor(d) || {}).createdAt || '');
      const bits = [
        `${asNumber(d.recordCount, 0)} 条备份`,
        d.totalBytes > 0 ? fmtBytes(d.totalBytes) : '尚无空间占用'
      ];
      tiles.push(`<button class="ws-switch-tile ws-switch-tile--xiaomi${active ? ' is-active' : ''}" type="button" data-action="xiaomi-device-select" data-device="${esc(key)}" aria-pressed="${active ? 'true' : 'false'}" title="查看 ${name} 的备份记录">
        <span class="pglyph pglyph--xiaomi ws-switch-glyph" aria-hidden="true">米</span>
        <span class="ws-switch-copy"><span class="ws-switch-name">${name}</span><span class="ws-switch-meta">${esc(bits.join(' · '))}${latest ? ` · 最近 ${esc(fmtListTime(latest))}` : ' · 尚无记录'}</span></span>
        <span class="ws-switch-badge">${asNumber(d.recordCount, 0)} 份</span>
      </button>`);
    });
    bar.innerHTML = tiles.join('');
  }
  function appleStats() {
    const m = state.apple;
    if (!m) return { loaded: !!state.appleLoaded, count: 0, bytes: 0, records: 0, connected: 0 };
    return {
      loaded: true, count: m.devices.length, connected: m.connected.length, records: m.backups.length,
      bytes: m.devices.reduce((s, d) => s + asNumber(d.totalBytes, 0), 0)
    };
  }

  function appleKindLabel(kind) {
    const s = String(kind === undefined || kind === null ? '' : kind).trim();
    const low = s.toLowerCase();
    if (low === 'ios-backup' || low === 'ios_backup' || low === 'ios') return 'iOS 备份';
    if (low.includes('full') || s.includes('完整')) return '完整备份';
    if (low.includes('incr') || low.includes('increment') || s.includes('增量')) return '增量备份';
    return s || '备份';
  }
  function normalizeAppleBackup(raw, fallbackUdid, fallbackName) {
    const b = raw && typeof raw === 'object' ? raw : {};
    const files = asNumberOrNull(firstDefined(b.files, b.fileCount, b.filesCount));
    return {
      id: b.id !== undefined && b.id !== null ? String(b.id) : '',
      udid: b.udid ? String(b.udid) : (b.UDID ? String(b.UDID) : (fallbackUdid || '')),
      deviceName: b.deviceName ? String(b.deviceName) : (b.name ? String(b.name) : (fallbackName || 'iPhone')),
      productType: b.productType ? String(b.productType) : '',
      productVersion: b.productVersion ? String(b.productVersion) : '',
      createdAt: firstDefined(b.createdAt, b.created_at, ''),
      bytes: asNumber(firstDefined(b.bytes, b.sizeBytes, b.size, 0), 0),
      files: files,
      complete: b.complete === undefined || b.complete === null ? String(b.status || '').toLowerCase() !== 'incomplete' : !!b.complete,
      encrypted: typeof b.encrypted === 'boolean' ? b.encrypted : (typeof b.isEncrypted === 'boolean' ? b.isEncrypted : null),
      kind: b.kind !== undefined && b.kind !== null ? String(b.kind) : ''
    };
  }
  function normalizeAppleStatus(raw) {
    const r = raw && typeof raw === 'object' ? raw : {};
    const toolsRaw = r.tools && typeof r.tools === 'object' ? r.tools : {};
    const missing = Array.isArray(toolsRaw.missing) ? toolsRaw.missing.map((x) => String(x)).filter(Boolean) : [];
    const toolsFound = typeof toolsRaw.found === 'boolean' ? toolsRaw.found : (typeof r.toolsFound === 'boolean' ? r.toolsFound : null);
    const rawStatus = r.status ? String(r.status) : '';
    let available = null;
    if (typeof r.available === 'boolean') available = r.available;
    else if (toolsFound !== null) available = toolsFound && missing.length === 0 && r.toolsMissing !== true;
    else if (rawStatus) available = rawStatus === 'ready' || rawStatus === 'available';
    const connectedRaw = Array.isArray(r.connected) ? r.connected : [];
    const devicesRaw = Array.isArray(r.devices) ? r.devices : [];
    const backupsRaw = Array.isArray(r.backups) ? r.backups : [];
    const map = new Map();
    const udidOf = (d) => String(firstDefined(d && d.udid, d && d.UDID, d && d.deviceId, d && d.id, '') || '');
    function ensure(d, fromConnected) {
      if (!d || typeof d !== 'object') return null;
      const udid = udidOf(d);
      if (!udid) return null;
      let dev = map.get(udid);
      if (!dev) {
        dev = { udid, name: '', productType: '', productVersion: '', connected: false, backupCount: 0, totalBytes: 0, lastBackupAt: '', backups: [], _nested: [] };
        map.set(udid, dev);
      }
      if (fromConnected) dev.connected = true;
      else if (typeof d.connected === 'boolean' && !dev.connected) dev.connected = d.connected;
      if (d.name !== undefined && d.name !== null && String(d.name)) dev.name = String(d.name);
      if (d.productType) dev.productType = String(d.productType);
      if (d.productVersion) dev.productVersion = String(d.productVersion);
      if (Array.isArray(d.backups)) dev._nested = d.backups.map((b) => normalizeAppleBackup(b, udid, String(d.name || '') || undefined));
      if (d.backupCount !== undefined) dev.backupCount = asNumber(d.backupCount, dev.backupCount);
      if (d.totalBytes !== undefined) dev.totalBytes = asNumber(d.totalBytes, dev.totalBytes);
      if (d.lastBackupAt !== undefined && d.lastBackupAt !== null && d.lastBackupAt !== '') dev.lastBackupAt = d.lastBackupAt;
      return dev;
    }
    connectedRaw.forEach((d) => ensure(d, true));
    devicesRaw.forEach((d) => ensure(d, false));

    // Collect backups from both the top-level list and per-device nested lists.
    const all = new Map();
    const keyOf = (b) => `${b.udid}|${typeof b.createdAt === 'object' ? JSON.stringify(b.createdAt) : b.createdAt}|${b.bytes}|${b.kind}`;
    backupsRaw.forEach((b) => {
      const n = normalizeAppleBackup(b, '', '');
      if (!n.udid && n.deviceName) {
        // Some payloads omit udid on backups; match by device name when unique.
        const hits = Array.from(map.values()).filter((d) => d.name && d.name === n.deviceName);
        if (hits.length === 1) n.udid = hits[0].udid;
      }
      if (!n.udid) return;
      all.set(keyOf(n), n);
    });
    map.forEach((dev) => {
      dev._nested.forEach((b) => {
        if (!b.udid) b.udid = dev.udid;
        if ((!b.deviceName || b.deviceName === 'iPhone') && dev.name) b.deviceName = dev.name;
        if (!all.has(keyOf(b))) all.set(keyOf(b), b);
      });
    });
    const allBackups = Array.from(all.values());
    allBackups.forEach((b) => {
      let dev = map.get(b.udid);
      if (!dev) {
        dev = { udid: b.udid, name: b.deviceName || 'iPhone', productType: b.productType || '', productVersion: b.productVersion || '', connected: false, backupCount: 0, totalBytes: 0, lastBackupAt: '', backups: [], _nested: [] };
        map.set(b.udid, dev);
      }
      dev.backups.push(b);
      if (!dev.name && b.deviceName) dev.name = b.deviceName;
      if (!dev.productType && b.productType) dev.productType = b.productType;
      if (!dev.productVersion && b.productVersion) dev.productVersion = b.productVersion;
    });
    const devices = Array.from(map.values()).map((dev) => {
      dev.backups.sort((a, b) => timeValue(b.createdAt) - timeValue(a.createdAt));
      if (!dev.name) dev.name = 'iPhone';
      if (!dev.backupCount) dev.backupCount = dev.backups.length;
      if (!dev.totalBytes) dev.totalBytes = dev.backups.reduce((s, b) => s + asNumber(b.bytes, 0), 0);
      if (!dev.lastBackupAt && dev.backups.length) dev.lastBackupAt = dev.backups[0].createdAt;
      delete dev._nested;
      return dev;
    }).sort((a, b) => (b.connected ? 1 : 0) - (a.connected ? 1 : 0) || String(a.name).localeCompare(String(b.name), 'zh-Hans-CN'));
    allBackups.sort((a, b) => timeValue(b.createdAt) - timeValue(a.createdAt));
    return {
      available,
      rawStatus,
      tools: {
        found: toolsFound !== null ? toolsFound : (available === true),
        missing,
        dir: toolsRaw.dir ? String(toolsRaw.dir) : (toolsRaw.path ? String(toolsRaw.path) : '')
      },
      backupRoot: r.backupRoot ? String(r.backupRoot) : '',
      devices,
      connected: devices.filter((d) => d.connected),
      backups: allBackups,
      message: r.message ? String(r.message) : '',
      installHint: r.installHint ? String(r.installHint) : '',
      installDocs: r.installDocs ? String(r.installDocs) : '',
      driverError: r.driverError ? String(r.driverError) : '',
      driver: r.driver ? String(r.driver) : '',
      service: r.service ? String(r.service) : ''
    };
  }
  async function loadAppleStatus(opts = {}) {
    if (state.appleLoading && !opts.force) return;
    state.appleLoading = true;
    try {
      const data = await api('apple/status');
      state.apple = normalizeAppleStatus(data);
      state.appleError = null;
    } catch (err) {
      if (err.status === 401) return;
      state.appleError = err;
      // 404/405/501 means this backend has no Apple adapter: never show stale ready data.
      if (isUnsupportedError(err)) state.apple = null;
    } finally {
      state.appleLoading = false;
      state.appleLoaded = true;
      scheduleAppleProbe();
      renderPlatformChrome();
      renderOverviewIfVisible();
      renderDevicesIfVisible();
      renderAppleIfVisible();
    }
  }
  // Status probes can take ~5s in driver_missing (idevice_id -l timeout), so
  // automatic polling backs off for non-ready states and never overlaps.
  function scheduleAppleProbe() {
    const m = state.apple;
    let ms = 10000;
    if (!m) ms = 12000;
    else if (appleStatusView().ready) ms = 5000;
    else if (m.available === false) ms = 20000;
    state.appleNextProbeAt = Date.now() + ms + (state.appleLoading ? 8000 : 0);
  }
  function applePollDue() { return !state.appleNextProbeAt || Date.now() >= state.appleNextProbeAt; }
  function maybePollAppleStatus() {
    if (state.appleLoading || !applePollDue()) return undefined;
    return loadAppleStatus({ silent: true });
  }
  // The contract: Apple backup may start only when status === "ready" AND
  // available === true. `capabilities.backup:true` merely says the adapter exists.
  function appleToolsReady() { return appleStatusView().ready; }
  // Generic non-ready rendering: tools_missing, driver_missing, usbmuxd/service
  // missing, or any future `available:false` state all disable start and show
  // the payload's message/installHint without pretending a backup can run.
  function appleStatusView() {
    const m = state.apple;
    if (!m) {
      if (!state.appleLoaded) return { ready: false, known: false, nonReady: false, text: '检查中', tone: 'neutral' };
      return { ready: false, known: false, nonReady: false, text: '状态不可用', tone: 'coral' };
    }
    const rs = String(m.rawStatus || '').toLowerCase();
    if (rs) {
      if (rs === 'ready') {
        if (m.available === false) return { ready: false, known: true, nonReady: true, text: '备份服务未就绪', tone: 'coral' };
        return { ready: true, known: true, nonReady: false, text: '工具就绪', tone: 'ok' };
      }
      if (rs === 'tools_missing') return { ready: false, known: true, nonReady: true, text: '工具缺失', tone: 'coral' };
      if (rs.includes('driver') || rs.includes('service') || rs.includes('usbmux') || rs.includes('daemon')) {
        return { ready: false, known: true, nonReady: true, text: '驱动服务未就绪', tone: 'coral' };
      }
      if (m.available === false) return { ready: false, known: true, nonReady: true, text: '备份服务未就绪', tone: 'coral' };
      // Unknown status string: never treat it as ready.
      return { ready: false, known: false, nonReady: false, text: '状态待确认', tone: 'amber' };
    }
    // Older/partial payloads without a status field fall back to available/tool flags.
    if (m.available === true) return { ready: true, known: true, nonReady: false, text: '工具就绪', tone: 'ok' };
    if (m.available === null || m.available === undefined) return { ready: false, known: false, nonReady: false, text: '状态待确认', tone: 'amber' };
    if (m.tools.found === false || m.tools.missing.length) {
      return { ready: false, known: true, nonReady: true, text: '工具缺失', tone: 'coral' };
    }
    return { ready: false, known: true, nonReady: true, text: '备份服务未就绪', tone: 'coral' };
  }
  function appleActiveTasksFor(udid) {
    const list = Array.isArray(state.tasks) ? state.tasks : [];
    const id = String(udid || '');
    return list.filter((t) => {
      if (!t || !isTaskActive(t)) return false;
      if (String(t.source || '').toLowerCase() !== 'apple') return false;
      if (t.kind && String(t.kind) !== 'backup') return false;
      return String(t.deviceId || '') === id || String(t.udid || '') === id || String(t.target || '') === id;
    });
  }

  function mpEmptyHtml(iconName, title, text, actionsHtml) {
    return `<span class="mp-empty-icon" aria-hidden="true">${icon(iconName || 'info')}</span><b>${esc(title)}</b><p>${esc(text)}</p>${actionsHtml ? `<div class="mp-empty-actions">${actionsHtml}</div>` : ''}`;
  }
  function renderPlatformChrome() {
    updateReadinessBadges();
    updateTopbarSessionPill();
    renderHarmonyMatrix();
  }
  function mpCell(text, tone) {
    return `<span class="mp-cell mp-cell--${tone}"><i></i>${esc(text)}</span>`;
  }
  function renderHarmonyMatrix() {
    const access = $('#hm-apple-access');
    if (!access) return;
    const m = state.apple;
    const ready = appleToolsReady();
    const sv = appleStatusView();
    let accessTone, accessText, backupTone, backupText, stageTone, stageText;
    if (ready) {
      accessTone = 'mint'; accessText = '工具就绪';
      backupTone = 'mint'; backupText = '本地备份就绪';
      stageTone = 'ok'; stageText = m && m.backups.length ? '已生成备份' : '待连接 iPhone';
    } else if (m && sv.known && sv.nonReady) {
      accessTone = 'plan'; accessText = '组件未就绪';
      backupTone = 'plan'; backupText = '组件未就绪';
      stageTone = 'plan'; stageText = '待部署 / 待修复';
    } else if (state.appleError && !m) {
      accessTone = 'eval'; accessText = '状态待确认';
      backupTone = 'eval'; backupText = '状态待确认';
      stageTone = 'eval'; stageText = '状态待确认';
    } else {
      accessTone = 'eval'; accessText = '检查中';
      backupTone = 'eval'; backupText = '检查中';
      stageTone = 'muted'; stageText = '检查中';
    }
    access.innerHTML = mpCell(accessText, accessTone);
    const backupEl = $('#hm-apple-backup'); if (backupEl) backupEl.innerHTML = mpCell(backupText, backupTone);
    const contentEl = $('#hm-apple-content'); if (contentEl) contentEl.innerHTML = appleCapability('contentBrowse', false) ? mpCell('已支持', 'ok') : mpCell('规划中', 'plan');
    const restoreEl = $('#hm-apple-restore'); if (restoreEl) restoreEl.innerHTML = appleCapability('restore', false) ? mpCell('已支持', 'ok') : mpCell('规划中', 'plan');
    const stageEl = $('#hm-apple-stage'); if (stageEl) stageEl.innerHTML = mpCell(stageText, stageTone);
  }

  // ---------------------------------------------------------------- device cards
  function latestXiaomiRecordFor(d) {
    const recs = state.records && Array.isArray(state.records.records) ? state.records.records : [];
    let best = null;
    recs.forEach((r) => {
      if (!r) return;
      const match = (d.directory && String(r.deviceDirectory || '') === d.directory) || (d.id && String(r.deviceId || '') === d.id);
      if (!match) return;
      if (!best || timeValue(r.createdAt) > timeValue(best.createdAt)) best = r;
    });
    return best;
  }
  function xiaomiCardHtml(d) {
    const name = esc(d.name || '未命名设备');
    const snap = state.session;
    const serviceOnline = !!(snap && snap.state === 'published');
    let tone = 'neutral';
    let pill = d.recordCount > 0 ? '已备份' : xiaomiReadinessLabel();
    if (serviceOnline) { tone = 'ok'; pill = '服务在线'; }
    else if (d.recordCount > 0) tone = 'mint';
    const latest = latestXiaomiRecordFor(d);
    let note = '尚未备份；完成首次备份后可在此查看最近记录';
    if (latest) note = `最近一次${latest.kindLabel || (latest.kind === 'app' ? '应用备份' : '全部备份')} · ${fmtBytes(latest.sizeBytes)}${latest.complete === false ? ' · 未完成' : ''}`;
    else if (d.recordCount > 0) note = `已有 ${d.recordCount} 条备份记录`;
    else if (serviceOnline) note = '小米服务已发布 · 等待手机发现并开始备份';
    const foot = d.recordCount > 0 ? `已守护 ${fmtBytes(d.totalBytes)} · ${d.recordCount} 条记录` : (serviceOnline ? '小米服务在线，等待首次备份' : '尚无备份记录');
    return `<article class="mp-device-card" data-platform="xiaomi" data-device="${esc(d.id)}">
      <div class="mp-device-head">
        <span class="pglyph pglyph--xiaomi" aria-hidden="true">米</span>
        <div class="mp-device-id">
          <span class="mp-device-name" title="${name}">${name}</span>
          <div class="mp-device-sub" title="小米 · ID ${esc(d.id)}">小米 · ${esc(xiaomiReadinessLabel())}${d.id ? ` · ID ${esc(d.id)}` : ''}</div>
        </div>
        <span class="mp-pill mp-pill--${tone}">${serviceOnline ? '<i></i>' : ''}${pill}</span>
      </div>
      <div class="mp-device-meta">
        <div><span class="mp-meta-k">上次备份</span><span class="mp-meta-v${d.lastBackupAt ? '' : ' is-muted'}">${esc(d.lastBackupAt ? fmtListTime(d.lastBackupAt) : '尚无记录')}</span></div>
        <div><span class="mp-meta-k">已用空间</span><span class="mp-meta-v${d.totalBytes > 0 ? '' : ' is-muted'}">${d.totalBytes > 0 ? esc(fmtBytes(d.totalBytes)) : '—'}</span></div>
      </div>
      <div class="mp-device-note">${icon('history')}<span title="${esc(note)}">${esc(note)}</span></div>
      <div class="mp-device-foot">
        <span class="mp-state-text">${esc(foot)}</span>
        <button class="link-btn" type="button" data-action="open-xiaomi-records" data-directory="${esc(d.directory)}" title="在小米备份中按此设备筛选">查看备份记录${icon('arrow-right')}</button>
      </div>
    </article>`;
  }
  function appleNoteFor(d) {
    const st = appleStatusView();
    const active = appleActiveTasksFor(d.udid);
    if (active.length) return `备份任务进行中：${taskStateLabel(active[0])}`;
    if (!st.ready) return st.nonReady ? '备份服务未就绪 · 查看安装与驱动提示' : '备份状态待确认 · 请刷新';
    if (d.connected) return 'USB 已连接，可在 Apple 备份中开始完整或增量备份';
    if (d.backups.length) return '设备离线 · 历史备份仍可查看';
    return 'USB 连接并信任后可开始备份';
  }
  function appleSummaryCardHtml(d) {
    const name = esc(d.name || 'iPhone');
    const st = appleStatusView();
    let tone = 'neutral';
    let pill = '离线';
    if (d.connected) {
      if (st.ready) { tone = 'ok'; pill = 'USB 已连接'; }
      else if (st.known && st.nonReady) { tone = 'coral'; pill = '服务未就绪'; }
      else { tone = 'neutral'; pill = '状态待确认'; }
    }
    const active = appleActiveTasksFor(d.udid);
    if (active.length) { tone = 'amber'; pill = '备份中'; }
    const sub = `Apple · ${esc(d.productType || 'iPhone')}${d.productVersion ? ` · iOS ${esc(d.productVersion)}` : ''}`;
    const note = appleNoteFor(d);
    return `<article class="mp-device-card" data-platform="apple" data-device="${esc(d.udid)}">
      <div class="mp-device-head">
        <span class="pglyph pglyph--apple" aria-hidden="true">A</span>
        <div class="mp-device-id">
          <span class="mp-device-name" title="${name}">${name}</span>
          <div class="mp-device-sub" title="${sub}">${sub}</div>
        </div>
        <span class="mp-pill mp-pill--${tone}">${d.connected && st.ready ? '<i></i>' : ''}${pill}</span>
      </div>
      <div class="mp-device-meta">
        <div><span class="mp-meta-k">上次备份</span><span class="mp-meta-v${d.lastBackupAt ? '' : ' is-muted'}">${esc(d.lastBackupAt ? fmtListTime(d.lastBackupAt) : '尚无记录')}</span></div>
        <div><span class="mp-meta-k">已用空间</span><span class="mp-meta-v${d.totalBytes > 0 ? '' : ' is-muted'}">${d.totalBytes > 0 ? esc(fmtBytes(d.totalBytes)) : '—'}</span></div>
      </div>
      <div class="mp-device-note">${icon('history')}<span title="${esc(note)}">${esc(note)}</span></div>
      <div class="mp-device-foot">
        <span class="mp-state-text">${esc(`${fmtBytes(d.totalBytes)} · ${d.backupCount} 份备份`)}</span>
        <button class="link-btn" type="button" data-tab-link="apple">查看 Apple 备份${icon('arrow-right')}</button>
      </div>
    </article>`;
  }
  function harmonyEvalCardHtml() {
    return `<article class="mp-device-card mp-device-card--eval" data-platform="harmony" data-device="harmony-evaluation">
      <div class="mp-device-head">
        <span class="pglyph pglyph--harmony" aria-hidden="true">鸿</span>
        <div class="mp-device-id">
          <span class="mp-device-name">鸿蒙设备接入</span>
          <div class="mp-device-sub">HarmonyOS · 分阶段可行性评估</div>
        </div>
        <span class="mp-pill mp-pill--neutral">评估中</span>
      </div>
      <div class="mp-device-meta">
        <div><span class="mp-meta-k">建议路径</span><span class="mp-meta-v">文件导入先行</span></div>
        <div><span class="mp-meta-k">系统全量备份</span><span class="mp-meta-v is-muted">待评估</span></div>
      </div>
      <div class="mp-device-note">${icon('info')}<span title="鸿蒙接入尚未实现；此卡片仅说明评估路径，不是真实设备。">尚未接入 · 本卡片仅说明评估路径，不是真实设备</span></div>
      <div class="mp-device-foot">
        <span class="mp-state-text">当前没有鸿蒙备份能力 · 不计入设备数量</span>
        <button class="link-btn" type="button" data-tab-link="harmony">查看评估${icon('arrow-right')}</button>
      </div>
    </article>`;
  }
  function deviceCardsHtml(filter) {
    const f = filter || state.platformFilter || 'all';
    if (f === 'harmony') return harmonyEvalCardHtml();
    const cards = [];
    if (f === 'all' || f === 'xiaomi') {
      const xi = xiaomiDeviceList() || [];
      xi.forEach((d) => cards.push(xiaomiCardHtml(d)));
    }
    if (f === 'all' || f === 'apple') {
      const ap = state.apple && Array.isArray(state.apple.devices) ? state.apple.devices : [];
      ap.forEach((d) => cards.push(appleSummaryCardHtml(d)));
    }
    return cards.join('');
  }
  function renderPlatformFilterChrome() {
    const xi = xiaomiDeviceList() || [];
    const ap = state.apple && Array.isArray(state.apple.devices) ? state.apple.devices : [];
    const counts = { all: xi.length + ap.length, apple: ap.length, xiaomi: xi.length };
    $$('[data-platform-count]').forEach((el) => {
      const k = el.dataset.platformCount;
      el.textContent = k === 'harmony' ? '评估' : String(counts[k] || 0);
    });
    $$('.mp-seg-btn[data-platform]').forEach((btn) => btn.setAttribute('aria-pressed', btn.dataset.platform === state.platformFilter ? 'true' : 'false'));
    setText('ov-device-total', `${counts.all} 台`);
    const appleCountEl = $('#apple-device-count');
    if (appleCountEl) appleCountEl.textContent = state.appleLoaded ? `${state.apple ? ap.length : 0} 台` : '— 台';
    const dc = $('#devices-filter-count');
    if (dc) {
      if (state.platformFilter === 'harmony') dc.textContent = '鸿蒙接入评估中 · 不计入设备';
      else {
        const shown = state.platformFilter === 'all' ? counts.all : (counts[state.platformFilter] || 0);
        dc.textContent = `显示 ${shown} / ${counts.all} 台`;
      }
    }
  }
  function platformEmptyHtml(filter) {
    const f = filter || 'all';
    if (f === 'harmony') {
      return mpEmptyHtml('sparkle', '鸿蒙接入仍在评估中', '当前没有鸿蒙设备接入或备份 API。可以先查看两条接入路径、待验证问题与能力对照。', '<button type="button" class="btn small primary" data-tab-link="harmony">查看鸿蒙接入评估</button>');
    }
    if (f === 'apple') {
      if (!state.appleLoaded) return mpEmptyHtml('phone', '正在读取 Apple 设备…', '正在向本机后端查询 Apple 备份状态。', '');
      if (!state.apple) {
        return mpEmptyHtml('alert', '无法读取 Apple 状态', state.appleError ? (isUnsupportedError(state.appleError) ? '此版本后端尚未提供 Apple 备份状态接口。' : `读取 Apple 状态失败：${state.appleError.message}`) : '暂时没有可用的 Apple 状态。', '<button type="button" class="btn small primary" data-tab-link="apple">打开 Apple 备份</button>');
      }
      const st = appleStatusView();
      if (!st.ready) {
      return mpEmptyHtml('alert', `Apple ${st.text}`, '当前不会发起 Apple 备份。请前往 Apple 备份页面的「工具与驱动」查看组件与驱动服务的安装/修复提示。', '<button type="button" class="btn small primary" data-tab-link="apple" data-apple-tab-link="tools">查看状态与安装指引</button>');
      }
      return mpEmptyHtml('usb', '尚未发现 iPhone', '请用 USB 数据线连接 iPhone，在手机上点按「信任此电脑」并保持解锁，然后刷新。已保存的离线设备备份仍会显示。', '<button type="button" class="btn small primary" data-tab-link="apple">打开 Apple 备份</button>');
    }
    if (f === 'xiaomi') {
      if (!xiaomiStats().loaded) return mpEmptyHtml('phone', '正在读取小米设备…', '正在读取本机小米设备列表与备份记录。', '');
      return mpEmptyHtml('archive', '尚无小米设备记录', '完成小米首次备份后，这里会按设备分别展示。也可以前往小米登录页查看会话与扫码。', '<button type="button" class="btn small primary" data-tab-link="session">前往小米登录</button><button type="button" class="btn small" data-tab-link="records">查看小米备份</button>');
    }
    if (!xiaomiStats().loaded && !state.appleLoaded) return mpEmptyHtml('devices', '正在读取设备…', '正在读取本机小米与 Apple 设备状态。', '');
    return mpEmptyHtml('devices', '还没有真实设备', '小米完成首次备份或通过 USB 连接 iPhone 后，设备会按平台出现在这里。鸿蒙仍在评估中，不计入设备数量。', '<button type="button" class="btn small primary" data-tab-link="apple">查看 Apple 备份</button><button type="button" class="btn small" data-tab-link="session">小米登录</button><button type="button" class="btn small" data-tab-link="harmony">查看鸿蒙评估</button>');
  }

  // ---------------------------------------------------------------- overview (multi-platform)
  function renderOverviewDevices() {
    const grid = $('#ov-device-grid');
    if (!grid) return;
    renderPlatformFilterChrome();
    const html = deviceCardsHtml(state.platformFilter);
    grid.innerHTML = html;
    grid.hidden = !html;
    const empty = $('#ov-device-empty');
    if (empty) {
      empty.hidden = !!html;
      if (!html) empty.innerHTML = platformEmptyHtml(state.platformFilter);
    }
  }
  function renderRecentOverview() {
    const el = $('#ov-recent-records');
    if (!el) return;
    const items = [];
    if (state.records && Array.isArray(state.records.records)) {
      state.records.records.forEach((r) => {
        if (!r) return;
        const dev = esc(r.deviceName || '未命名设备');
        const kind = esc(r.kindLabel || (r.kind === 'app' ? '应用备份' : '全部备份'));
        const recName = esc(r.name || r.relPath || '');
        const ok = r.complete !== false;
        items.push({
          time: timeValue(r.createdAt),
          html: `<button class="mp-recent-row" type="button" data-action="browse-record" data-path="${esc(r.relPath || '.')}" title="浏览 ${recName} 的文件">
            <span class="mp-recent-main"><span class="pglyph pglyph--xiaomi pglyph--sm" aria-hidden="true">米</span><span class="mp-recent-text"><span class="mp-recent-name">${dev}</span><span class="mp-recent-sub">${kind} · ${recName}</span></span></span>
            <span class="mp-recent-size">${esc(fmtBytes(r.sizeBytes))}</span>
            <span class="mp-recent-time">${esc(fmtListTime(r.createdAt))}</span>
            <span class="mp-pill ${ok ? 'mp-pill--ok' : 'mp-pill--amber'} mp-recent-pill">${ok ? '完整' : '未完成'}</span>
          </button>`
        });
      });
    }
    if (state.apple && Array.isArray(state.apple.backups)) {
      state.apple.backups.forEach((b) => {
        const dev = esc(b.deviceName || 'iPhone');
        const kind = esc(appleKindLabel(b.kind));
        const ok = b.complete !== false;
        items.push({
          time: timeValue(b.createdAt),
          html: `<button class="mp-recent-row" type="button" data-tab-link="apple" data-apple-tab-link="records" title="查看 Apple 备份记录">
            <span class="mp-recent-main"><span class="pglyph pglyph--apple pglyph--sm" aria-hidden="true">A</span><span class="mp-recent-text"><span class="mp-recent-name">${dev}</span><span class="mp-recent-sub">${kind} · Apple 备份</span></span></span>
            <span class="mp-recent-size">${esc(fmtBytes(b.bytes))}</span>
            <span class="mp-recent-time">${esc(fmtListTime(b.createdAt))}</span>
            <span class="mp-pill ${ok ? 'mp-pill--ok' : 'mp-pill--amber'} mp-recent-pill">${ok ? '完整' : '未完成'}</span>
          </button>`
        });
      });
    }
    items.sort((a, b) => b.time - a.time);
    const list = items.slice(0, 6);
    const empty = $('#ov-recent-empty');
    if (!list.length) {
      el.innerHTML = '';
      if (empty) {
        empty.hidden = false;
        empty.textContent = (state.recordsError || state.appleError) ? '暂时无法读取全部备份记录；请稍后刷新。' : ((state.records || state.apple) ? '还没有备份记录。完成小米备份或 Apple 首次备份后，最近的记录会出现在这里。' : '正在读取备份记录…');
      }
      return;
    }
    if (empty) empty.hidden = true;
    el.innerHTML = list.map((x) => x.html).join('');
  }
  function renderStorageOverview() {
    const sto = state.storage;
    const xi = xiaomiStats();
    const ap = appleStats();
    const cap = (sto && sto.capacity) || {};
    const totalCap = asNumber(cap.totalBytes, 0), freeCap = asNumber(cap.freeBytes, 0), usedCap = asNumber(cap.usedBytes, 0);
    const hasCap = totalCap > 0;
    const pct = hasCap ? Math.max(0, Math.min(100, (usedCap / totalCap) * 100)) : 0;
    setText('ov-cap-percent', hasCap ? `${pct.toFixed(0)}%` : '—');
    setText('ov-cap-used', hasCap ? fmtBytes(usedCap) : '—');
    setText('ov-cap-total', hasCap ? fmtBytes(totalCap) : '—');
    setText('ov-legend-xiaomi', xi.loaded ? fmtBytes(xi.bytes) : '—');
    setText('ov-legend-apple', ap.loaded || state.appleLoaded ? fmtBytes(ap.bytes) : '—');
    setText('ov-legend-free', hasCap ? fmtBytes(freeCap) : '—');
    const ring = $('#ov-cap-ring');
    if (ring) {
      const circ = 2 * Math.PI * 42;
      ring.setAttribute('stroke-dasharray', `${(pct / 100 * circ).toFixed(1)} ${circ.toFixed(1)}`);
    }
    const donut = $('#ov-donut');
    if (donut) donut.setAttribute('aria-label', hasCap ? `本机磁盘已用 ${pct.toFixed(1)}%` : '本机磁盘使用率不可用');

    let rootPath = '';
    let rootBadge = '—';
    let rootBadgeCls = 'badge';
    if (sto) {
      const locActive = state.locations && state.locations.currentActive ? state.locations.currentActive : '';
      rootPath = sto.basePath || locActive || (state.prefs && state.prefs.backupRootCurrent) || sto.selectedPath || '';
      if (sto.selected && sto.selectedExists) { rootBadge = '使用中'; rootBadgeCls = 'badge ok'; }
      else if (sto.selected) { rootBadge = '目录不可用'; rootBadgeCls = 'badge bad'; }
      else { rootBadge = '未选择'; rootBadgeCls = 'badge warn'; rootPath = rootPath || sto.shareDir || ''; }
      if (!rootPath) rootPath = sto.shareDir || '尚未选择备份目录';
    } else if (state.storage === null && state.storageError) rootPath = '读取中…';
    setText('ov-root-path', rootPath || (state.locationsUnsupported ? '—' : '读取中…'));
    const badgeEl = $('#ov-root-badge');
    if (badgeEl) { badgeEl.textContent = rootBadge; badgeEl.className = rootBadgeCls; }
  }
  function renderOverview() {
    if (!document.getElementById('panel-overview')) return;
    const xi = xiaomiStats();
    const ap = appleStats();
    const rec = state.records;
    const tasks = Array.isArray(state.tasks) ? state.tasks : null;
    const active = tasks ? tasks.filter(isTaskActive) : [];
    const totalRecords = (xi.loaded || ap.loaded) ? (xi.records + ap.records) : null;
    const totalDevices = (xi.loaded || ap.loaded) ? (xi.count + ap.count) : null;
    setText('ov-records', totalRecords === null ? '—' : String(totalRecords));
    setText('ov-devices', totalDevices === null ? '—' : String(totalDevices));
    setText('ov-active-tasks', tasks ? String(active.length) : '—');
    let activeSub = '读取中…';
    if (tasks) {
      if (active.length) {
        const latest = active.slice().sort((a, b) => timeValue(b.createdAt) - timeValue(a.createdAt))[0];
        activeSub = `${taskKindLabel(latest)} · ${taskStateLabel(latest)}${active.length > 1 ? ` 等 ${active.length} 项` : ''}`;
      } else if (state.tasksError) activeSub = '任务信息暂不可用';
      else activeSub = tasks.length ? `历史任务 ${tasks.length} 条 · 当前空闲` : '当前没有任务记录';
    } else if (state.tasksError) activeSub = '任务信息暂不可用';
    setText('ov-active-sub', activeSub);

    const recLoaded = !!(rec || state.recordsError);
    const parts = [];
    if (totalRecords !== null) {
      parts.push(totalRecords > 0 ? `已守护 ${totalRecords} 条备份记录、合计 ${fmtBytes(xi.bytes + ap.bytes)}` : '已守护 0 条备份记录');
    }
    if (xi.loaded || ap.loaded) {
      const devParts = [];
      if (xi.loaded) devParts.push(`小米 ${xi.count} 台`);
      if (ap.loaded) devParts.push(`Apple ${ap.count} 台`);
      if (devParts.length) parts.push(devParts.join('、'));
    }
    let summary = parts.length ? parts.join('；') + '。' : '正在读取本机备份状态…';
    if (totalRecords === 0 && (xi.loaded || ap.loaded)) summary += '还没有收到备份，完成首次备份后可在这里查看。';
    if (state.recordsError) summary = '暂时无法读取小米备份记录，请稍后刷新或检查本机后台服务；Apple 状态仍会独立读取。';
    else if (state.apple && appleStatusView().nonReady) {
      const st = appleStatusView();
      summary += ` Apple ${st.text}${state.apple.message ? `：${state.apple.message}` : '，请前往 Apple 备份查看安装与驱动提示。'}`;
    }
    if (active.length) summary += ` 当前有 ${active.length} 项任务进行中。`;
    setText('ov-summary-line', summary);

    const apSt = appleStatusView();
    let appleSub = '状态检查中';
    if (state.appleLoaded) {
      if (!state.apple) appleSub = '状态不可用';
      else if (apSt.ready) appleSub = ap.connected ? `工具就绪 · ${ap.connected} 台已连接` : '工具就绪 · 待连接 iPhone';
      else appleSub = apSt.nonReady ? `${apSt.text} · 暂不能备份` : '状态待确认';
    }
    setText('ov-hero-apple-sub', appleSub);
    setText('ov-hero-xiaomi-sub', `${xiaomiReadinessLabel()}${xi.loaded ? ` · ${xi.count} 台` : ''}`);

    renderPlatformChrome();
    renderOverviewDevices();
    renderRecentOverview();
    renderStorageOverview();
  }
  function renderDevicesInsights() {
    const el = $('#devices-insights');
    if (!el) return;
    const xi = xiaomiStats();
    const ap = appleStats();
    const st = appleStatusView();
    let appleTitle = 'Apple · 状态检查中';
    let appleText = '正在读取 Apple 备份状态';
    let appleTone = 'eval';
    let appleIcon = 'usb';
    if (state.appleLoaded) {
      if (!state.apple) { appleTitle = 'Apple · 状态不可用'; appleText = '无法读取 Apple 状态接口'; appleTone = 'eval'; }
      else if (st.ready) {
        appleTitle = 'Apple · 工具就绪';
        appleTone = 'plan';
        appleIcon = 'check';
        appleText = ap.count ? `${ap.count} 台 · ${ap.connected} 台已连接${ap.bytes ? ` · ${fmtBytes(ap.bytes)}` : ''}` : '待连接 iPhone · USB 备份';
      } else {
        appleTitle = `Apple · ${st.text}`;
        appleTone = 'plan';
        appleIcon = 'alert';
        appleText = st.nonReady ? (state.apple.tools.missing.length ? `缺少 ${state.apple.tools.missing.join('、')}` : (state.apple.message || '本机备份组件 / 驱动服务待安装或修复')) : '暂时无法确认 Apple 状态';
      }
    }
    el.innerHTML = `<div class="mp-insight mp-insight--${xiaomiReadiness() === false ? 'eval' : 'ok'}"><span class="mp-insight-icon">${icon(xiaomiReadiness() === false ? 'alert' : 'check')}</span><div class="mp-insight-text"><b>小米 · ${esc(xiaomiReadinessLabel())}</b><span title="${esc(xi.loaded ? `${xiaomiReadinessLabel()} · ${xi.count} 台 · ${fmtBytes(xi.bytes)}` : `${xiaomiReadinessLabel()} · 读取设备中`)}">${esc(xi.loaded ? `${xiaomiReadinessLabel()} · ${xi.count} 台${xi.bytes ? ` · ${fmtBytes(xi.bytes)}` : ''}` : `${xiaomiReadinessLabel()} · 读取设备中`)}</span></div></div>
      <div class="mp-insight mp-insight--${appleTone}"><span class="mp-insight-icon">${icon(appleIcon)}</span><div class="mp-insight-text"><b>${esc(appleTitle)}</b><span title="${esc(appleText)}">${esc(appleText)}</span></div></div>
      <div class="mp-insight mp-insight--eval"><span class="mp-insight-icon">${icon('alert')}</span><div class="mp-insight-text"><b>鸿蒙 · 分阶段评估</b><span title="文件导入先行，系统全量备份待验证；当前未接入。">文件导入先行 · 系统全量备份待验证</span></div></div>`;
  }
  function renderDevicesPage() {
    const grid = $('#devices-grid');
    if (!grid) return;
    renderPlatformFilterChrome();
    const html = deviceCardsHtml(state.platformFilter);
    grid.innerHTML = html;
    grid.hidden = !html;
    const empty = $('#devices-empty');
    if (empty) {
      empty.hidden = !!html;
      if (!html) empty.innerHTML = platformEmptyHtml(state.platformFilter);
    }
    renderDevicesInsights();
  }
  function renderDevicesIfVisible() { if (state.tab === 'devices') renderDevicesPage(); }
  function renderAppleIfVisible() { if (state.tab === 'apple') renderApplePage(); }

  // ---------------------------------------------------------------- Apple page
  function appleHistoryRowHtml(b) {
    const name = esc(b.deviceName || 'iPhone');
    const complete = b.complete !== false;
    const meta = [esc(fmtTime(b.createdAt))];
    if (b.files !== null && b.files !== undefined) meta.push(`${esc(String(b.files))} 个文件`);
    if (b.productType) meta.push(esc(b.productType + (b.productVersion ? ` · iOS ${b.productVersion}` : '')));
    if (b.encrypted === true) meta.push('已加密');
    else if (b.encrypted === false) meta.push('未加密');
    if (b.id) meta.push(`ID ${esc(b.id)}`);
    return `<div class="mp-history-row" data-apple-backup="${esc(b.id)}">
      <div class="mp-history-main">
        <span class="pglyph pglyph--apple pglyph--sm" aria-hidden="true">A</span>
        <div class="mp-history-text">
          <div class="mp-history-title"><span class="mp-history-name" title="${name}">${name}</span><span class="mp-pill mp-pill--neutral">${esc(appleKindLabel(b.kind))}</span></div>
          <div class="mp-history-sub">${meta.join(' · ')}</div>
        </div>
      </div>
      <span class="mp-history-size">${esc(fmtBytes(b.bytes))}</span>
      <span class="mp-pill ${complete ? 'mp-pill--ok' : 'mp-pill--amber'}">${complete ? '完整' : '未完成'}</span>
    </div>`;
  }
  // Real Apple backups grouped by device so multiple iPhones stay readable in
  // the 备份记录 tab. Rows come only from state.apple.backups (never faked).
  function appleHistoryGroupsHtml(backups, m) {
    if (!backups.length) return '';
    const groups = new Map();
    backups.forEach((b) => {
      const key = b.udid || b.deviceName || 'iphone';
      if (!groups.has(key)) groups.set(key, []);
      groups.get(key).push(b);
    });
    const devByUdid = new Map(((m && m.devices) || []).map((d) => [d.udid, d]));
    return Array.from(groups.entries())
      .sort((a, b) => timeValue((b[1][0] || {}).createdAt) - timeValue((a[1][0] || {}).createdAt))
      .map(([udid, list]) => {
        const dev = devByUdid.get(udid) || {};
        const name = esc(dev.name || (list[0] && list[0].deviceName) || 'iPhone');
        const bytes = list.reduce((s, b) => s + asNumber(b.bytes, 0), 0);
        const latest = (list[0] || {}).createdAt;
        const meta = [`${list.length} 份备份`, fmtBytes(bytes)];
        if (latest) meta.push(`最近 ${fmtListTime(latest)}`);
        if (dev.connected === true) meta.push('USB 已连接');
        else if (dev.connected === false) meta.push('离线');
        return `<section class="mp-history-group" data-apple-history-device="${esc(udid)}">
          <header class="mp-history-group-head">
            <span class="pglyph pglyph--apple pglyph--sm" aria-hidden="true">A</span>
            <span class="mp-history-group-title"><b>${name}</b><span>${esc(meta.join(' · '))}</span></span>
          </header>
          <div class="mp-history-group-rows">${list.map(appleHistoryRowHtml).join('')}</div>
        </section>`;
      }).join('');
  }
  function applyAppleTabUi() {
    if (!APPLE_WORKSPACE_TABS.includes(state.appleTab)) state.appleTab = 'devices';
    $$('[data-apple-tab]').forEach((btn) => {
      const on = btn.dataset.appleTab === state.appleTab;
      btn.classList.toggle('is-active', on);
      btn.setAttribute('aria-selected', on ? 'true' : 'false');
      btn.tabIndex = on ? 0 : -1;
    });
    APPLE_WORKSPACE_TABS.forEach((key) => {
      const p = document.getElementById('apple-tab-' + key);
      if (p) p.hidden = key !== state.appleTab;
    });
  }
  function setAppleTab(name) {
    if (!APPLE_WORKSPACE_TABS.includes(name)) return;
    state.appleTab = name;
    applyAppleTabUi();
    if (state.tab === 'apple') renderApplePage();
  }
  function appleAdminCardHtml(d, m) {
    const st = appleStatusView();
    const udid = d.udid;
    const name = esc(d.name || 'iPhone');
    const active = appleActiveTasksFor(udid);
    const busy = !!state.appleBusy[udid];
    const canStart = st.ready && d.connected && !busy && !active.length;
    let reason = '';
    if (!st.ready) reason = st.known ? `${st.text}，暂不能发起备份` : 'Apple 备份状态待确认';
    else if (!d.connected) reason = '设备未通过 USB 连接';
    else if (busy) reason = '正在提交备份请求，请稍候';
    else if (active.length) reason = '该设备已有备份任务进行中';
    let tone = 'neutral';
    let pill = '离线';
    if (busy || active.length) { tone = 'amber'; pill = '备份中'; }
    else if (d.connected) {
      if (st.ready) { tone = 'ok'; pill = 'USB 已连接'; }
      else if (st.nonReady) { tone = 'coral'; pill = '服务未就绪'; }
      else { tone = 'amber'; pill = '状态待确认'; }
    }
    let note = '';
    if (busy) note = '正在提交备份请求，请稍候…';
    else if (active.length) {
      const t = active[0];
      const prog = taskProgressInfo(t);
      note = `备份任务进行中：${taskStateLabel(t)}${prog.percent !== null ? ` · ${prog.percent}%` : ''}`;
    } else if (!st.ready) note = st.nonReady ? '备份服务未就绪 · 请到「工具与驱动」查看提示' : '备份状态待确认 · 请刷新';
    else if (d.connected) note = '已通过 USB 连接，可开始完整备份或增量备份';
    else if (d.backups.length) note = '设备离线 · 历史备份仍可查看';
    else note = 'USB 连接并在手机上点按「信任」后可开始备份';
    const sub = `Apple · ${esc(d.productType || 'iPhone')}${d.productVersion ? ` · iOS ${esc(d.productVersion)}` : ''}`;
    const last = d.lastBackupAt ? fmtListTime(d.lastBackupAt) : '尚无记录';
    const dis = canStart ? '' : ' disabled';
    const titleFull = esc(reason || '开始完整备份');
    const titleInc = esc(reason || '开始增量备份');
    const labelFull = busy ? '正在启动…' : '开始完整备份';
    const labelInc = '开始增量备份';
    const selected = state.appleHistoryDevice === udid;
    return `<article class="mp-device-card${selected ? ' is-selected' : ''}" data-platform="apple" data-apple-device="${esc(udid)}"${selected ? ' aria-current="true"' : ''}>
      <div class="mp-device-head">
        <span class="pglyph pglyph--apple" aria-hidden="true">A</span>
        <div class="mp-device-id">
          <span class="mp-device-name" title="${name}">${name}</span>
          <div class="mp-device-sub" title="${sub}">${sub}</div>
        </div>
        <span class="mp-pill mp-pill--${tone}">${d.connected && st.ready ? '<i></i>' : ''}${pill}</span>
      </div>
      <div class="mp-device-meta">
        <div><span class="mp-meta-k">上次备份</span><span class="mp-meta-v${d.lastBackupAt ? '' : ' is-muted'}">${esc(last)}</span></div>
        <div><span class="mp-meta-k">已用空间</span><span class="mp-meta-v${d.totalBytes > 0 ? '' : ' is-muted'}">${d.totalBytes > 0 ? esc(fmtBytes(d.totalBytes)) : '—'}${d.totalBytes > 0 ? ` <small>${d.backupCount} 份</small>` : ''}</span></div>
      </div>
      <div class="mp-device-note">${icon('history')}<span title="${esc(note)}">${esc(note)}</span></div>
      <div class="mp-device-actions">
        <button class="btn primary small" type="button" data-action="apple-backup" data-udid="${esc(udid)}" data-mode="full"${dis} title="${titleFull}">${labelFull}</button>
        <button class="btn small" type="button" data-action="apple-backup" data-udid="${esc(udid)}" data-mode="incremental"${dis} title="${titleInc}">${labelInc}</button>
      </div>
      ${canStart ? '' : `<p class="mp-device-actions-hint">${esc(reason)}</p>`}
      <div class="mp-device-foot">
        <span class="mp-state-text">共 ${d.backupCount} 份备份 · ${esc(fmtBytes(d.totalBytes))}</span>
        <span class="mp-state-text">${esc(d.udid ? `UDID ${d.udid}` : '')}</span>
      </div>
    </article>`;
  }
  function renderAppleSwitcher(m) {
    const host = $('#apple-device-switcher');
    if (!host) return;
    const section = $('#apple-switcher-section');
    if (section) section.hidden = state.appleTab === 'tools';
    const devices = m && Array.isArray(m.devices) ? m.devices : [];
    if (state.appleHistoryDevice && m && !devices.some((d) => d.udid === state.appleHistoryDevice)) state.appleHistoryDevice = '';
    if (!state.appleLoaded && !m) {
      host.innerHTML = '<div class="ws-switch-empty"><span class="spinner" aria-hidden="true"></span><span>正在读取 iPhone 设备…</span></div>';
      return;
    }
    if (!devices.length) {
      host.innerHTML = `<div class="ws-switch-empty ws-switch-empty--device">
        <span class="ws-switch-empty-icon" aria-hidden="true">${icon('usb')}</span>
        <div><b>尚未发现可切换的 iPhone</b><span>用 USB 连接并信任后，每台 iPhone 会成为独立的大卡片开关，可分别查看记录与发起备份。</span></div>
      </div>`;
      return;
    }
    const selected = state.appleHistoryDevice || '';
    const tiles = [];
    tiles.push(`<button class="ws-switch-tile ws-switch-tile--all${selected ? '' : ' is-active'}" type="button" data-action="apple-device-select" data-udid="" aria-pressed="${selected ? 'false' : 'true'}" title="查看全部 iPhone 的备份记录">
      <span class="ws-switch-icon ws-switch-icon--all" aria-hidden="true">${icon('devices')}</span>
      <span class="ws-switch-copy"><span class="ws-switch-name">全部 iPhone</span><span class="ws-switch-meta">${devices.length} 台 · 汇总查看设备与备份记录</span></span>
      <span class="ws-switch-badge">${devices.length} 台</span>
    </button>`);
    devices.forEach((d) => {
      const udid = String(d.udid || '');
      const on = selected === udid;
      const connected = !!d.connected;
      const count = asNumber(d.backupCount, 0);
      const meta = `${connected ? 'USB 已连接' : '离线'} · ${count} 份备份${d.totalBytes > 0 ? ` · ${fmtBytes(d.totalBytes)}` : ''}`;
      tiles.push(`<button class="ws-switch-tile ws-switch-tile--apple${on ? ' is-active' : ''}${connected ? ' is-connected' : ' is-offline'}" type="button" data-action="apple-device-select" data-udid="${esc(udid)}" aria-pressed="${on ? 'true' : 'false'}" title="查看 ${esc(d.name || 'iPhone')} 的备份">
        <span class="pglyph pglyph--apple ws-switch-glyph" aria-hidden="true">A</span>
        <span class="ws-switch-copy"><span class="ws-switch-name">${esc(d.name || 'iPhone')}</span><span class="ws-switch-meta">${esc(meta)}</span></span>
        <span class="ws-switch-state ws-switch-state--${connected ? 'ok' : 'idle'}"><i></i>${connected ? '在线' : '离线'}</span>
      </button>`);
    });
    host.innerHTML = tiles.join('');
  }
  function renderApplePage() {
    if (!document.getElementById('panel-apple')) return;
    const m = state.apple;
    const st = appleStatusView();
    const err = state.appleError;
    applyAppleTabUi();
    renderAppleSwitcher(m);
    setText('apple-backup-root', m ? (m.backupRoot || '后端未返回备份根目录') : '—');
    setText('apple-tab-device-count', state.appleLoaded ? (m ? String(m.devices.length) : '0') : '—');
    setText('apple-tab-records-count', m ? String(m.backups.length) : '0');
    const wsStatus = $('#apple-ws-status');
    if (wsStatus) {
      let wsText = '检查中';
      let wsTone = 'neutral';
      if (state.appleLoaded) {
        if (!m) { wsText = '状态不可用'; wsTone = 'coral'; }
        else if (st.ready) { wsText = `工具就绪${m.connected.length ? ` · ${m.connected.length} 台已连接` : ' · 等待连接 iPhone'}`; wsTone = 'ok'; }
        else if (st.known && st.nonReady) { wsText = st.text; wsTone = 'coral'; }
        else { wsText = st.text; wsTone = 'amber'; }
      }
      wsStatus.textContent = wsText;
      wsStatus.className = `mp-pill mp-pill--${wsTone}`;
    }
    const toolsDot = $('#apple-tab-tools-dot');
    if (toolsDot) toolsDot.dataset.state = st.ready ? 'ok' : (st.known && st.nonReady ? 'bad' : 'idle');

    const tags = $('#apple-banner-tags');
    if (tags) {
      let html = '';
      if (!state.appleLoaded) html = '<span class="mp-btag"><i></i>状态检查中…</span>';
      else if (!m) html = '<span class="mp-btag mp-btag--warn"><i></i>状态不可用</span><span class="mp-btag mp-btag--plain"><i></i>不会伪造设备或备份</span>';
      else {
        html += st.ready ? '<span class="mp-btag"><i></i>备份服务就绪</span>' : `<span class="mp-btag mp-btag--warn"><i></i>${esc(st.text)}</span>`;
        html += `<span class="mp-btag"><i></i>${m.connected.length} 台已连接</span>`;
        if (m.backups.length) html += `<span class="mp-btag"><i></i>${m.backups.length} 份真实备份</span>`;
        html += '<span class="mp-btag mp-btag--plain"><i></i>仅本地备份</span>';
      }
      tags.innerHTML = html;
    }

    // Notice (supports info / warn / error styles directly).
    const nEl = $('#apple-notice');
    let noticeText = '';
    let noticeLevel = 'info';
    if (state.appleLoaded) {
      if (!m) {
        noticeText = err ? (isUnsupportedError(err) ? '此版本后端未提供 Apple 状态接口，无法检查备份组件或设备。' : `读取 Apple 状态失败：${err.message}`) : '尚未读取到 Apple 备份状态。';
        noticeLevel = 'error';
      } else if (!st.ready && st.known && st.nonReady) {
        noticeText = m.message || `Apple 备份服务未就绪${m.tools.missing.length ? `，缺少：${m.tools.missing.join('、')}` : ''}。请到「工具与驱动」查看提示，完成安装或修复后再开始备份。`;
        if (m.driverError && !noticeText.includes(m.driverError)) noticeText += `（${m.driverError}）`;
        noticeLevel = 'warn';
      } else if (err) {
        noticeText = `最近一次刷新 Apple 状态失败（${err.message}），以下为上次成功读取的状态。`;
        noticeLevel = 'warn';
      } else if (st.ready && m.connected.length === 0) {
        noticeText = m.devices.length
          ? 'Apple 备份服务已就绪，但当前没有通过 USB 连接的 iPhone。已保存的离线设备与备份仍可查看；请用 USB 连接并在手机上点按「信任」后刷新。'
          : 'Apple 备份服务已就绪，但尚未发现 iPhone。请用 USB 数据线连接手机，在手机上点按「信任」并保持解锁，然后刷新。';
        noticeLevel = 'info';
      }
    }
    if (nEl) {
      if (!noticeText) { nEl.hidden = true; nEl.textContent = ''; }
      else {
        nEl.hidden = false;
        nEl.className = `notice ${noticeLevel === 'error' ? 'notice-error' : noticeLevel === 'warn' ? 'notice-warn' : 'notice-info'}`;
        nEl.textContent = noticeText;
      }
    }

    const pillEl = $('#apple-tools-pill');
    if (pillEl) { pillEl.textContent = st.text; pillEl.className = `mp-pill mp-pill--${st.tone}`; }
    const toolsBody = $('#apple-tools-body');
    if (toolsBody) {
      if (!state.appleLoaded) toolsBody.innerHTML = '<p class="muted small">正在读取 Apple 备份状态…</p>';
      else if (!m) {
        const msg = err ? (isUnsupportedError(err) ? '此版本后端暂未提供 Apple 备份能力（/api/v1/apple/status 不可用）。' : `读取 Apple 状态失败：${err.message}`) : '尚未读取到 Apple 备份状态。';
        toolsBody.innerHTML = `<p class="mp-tool-note">${esc(msg)}</p><button class="btn small" type="button" data-action="refresh-apple">重新检测</button>`;
        } else {
          const parts = [];
          const platformApple = applePlatformInfo();
          let hint = m.installHint;
          if (!hint && m.available !== true && platformApple && platformApple.detail) hint = platformApple.detail;
          parts.push(`<div class="mp-tool-status-row"><b>${st.ready ? '工具与服务均就绪' : '当前不能发起备份'}</b><span>${esc(st.ready ? '已检测到本机 Apple 备份组件和驱动服务。' : '请完成下方缺失项或驱动修复后重新检测。')}</span></div>`);
          if (m.tools.missing.length) parts.push(`<ul class="mp-tool-chip-list" aria-label="缺失的工具">${m.tools.missing.map((x) => `<li class="mp-tool-chip mp-tool-chip--missing">${esc(x)}</li>`).join('')}</ul>`);
          if (m.message && m.available !== true) parts.push(`<p class="mp-tool-note">${esc(m.message)}</p>`);
          if (m.driverError) parts.push(`<div class="mp-driver-error" role="note"><b>驱动服务错误（driverError）</b><code>${esc(m.driverError)}</code></div>`);
          if (hint) parts.push(`<div class="mp-install-hint" role="note">${esc(hint)}</div>`);
        if (m.installDocs && /^https?:\/\//i.test(m.installDocs)) parts.push(`<p class="mp-tool-note"><a href="${esc(m.installDocs)}" target="_blank" rel="noopener noreferrer">查看 Apple 备份组件官方安装说明（外部链接）</a></p>`);
        const kv = [];
        kv.push(`<dt>工具检测</dt><dd>${m.tools.found ? '已找到 Apple 备份工具' : '未找到 Apple 备份工具'}${m.tools.missing.length ? ` · 缺失 ${m.tools.missing.length} 项` : ''}</dd>`);
        if (m.tools.dir) kv.push(`<dt>工具目录</dt><dd class="mono">${esc(m.tools.dir)}</dd>`);
        kv.push(`<dt>备份根目录</dt><dd class="mono">${esc(m.backupRoot || '后端未返回')}</dd>`);
        if (m.tools.found && m.available === false && !m.tools.missing.length) kv.push(`<dt>驱动服务</dt><dd>工具已找到，但 Apple 移动设备驱动服务不可用${m.rawStatus ? `（${esc(m.rawStatus)}）` : ''}。请检查 Apple Mobile Device Service / usbmuxd 是否安装并正在运行。</dd>`);
        parts.push(`<dl class="mp-tool-kv">${kv.join('')}</dl>`);
          if (!hint && m.available === false && !m.message) parts.push('<p class="mp-tool-note">后端未返回安装提示。请确认本机 Apple 备份组件与驱动服务已安装并正在运行，然后点击「刷新 Apple 状态」。</p>');
        toolsBody.innerHTML = parts.join('');
      }
    }

    const rd = $('#apple-readiness');
    if (rd) {
      const items = [];
      if (m && !st.ready && st.known && st.nonReady) items.push(`<span class="mp-readiness-item"><i class="mp-rdot"></i>本机备份组件与驱动<small>${esc(st.text)}</small></span>`);
      items.push('<span class="mp-readiness-item"><i class="mp-rdot mp-rdot--wait"></i>恢复闭环<small>规划中</small></span>');
      items.push('<span class="mp-readiness-item"><i class="mp-rdot mp-rdot--wait"></i>内容浏览<small>规划中</small></span>');
      items.push('<span class="mp-readiness-item"><i class="mp-rdot mp-rdot--wait"></i>加密备份<small>MVP 暂不支持</small></span>');
      rd.innerHTML = `<span class="mp-readiness-title">${icon('alert')}能力边界</span>${items.join('')}`;
    }

    const grid = $('#apple-device-grid');
    const empty = $('#apple-device-empty');
    const html = m ? m.devices.map((d) => appleAdminCardHtml(d, m)).join('') : '';
    if (grid) { grid.innerHTML = html; grid.hidden = !html; }
    if (empty) {
      empty.hidden = !!html;
      if (!html) {
        if (!state.appleLoaded) empty.innerHTML = mpEmptyHtml('phone', '正在读取 Apple 设备…', '正在向本机后端查询 Apple 备份状态。', '');
        else if (!m) empty.innerHTML = mpEmptyHtml('alert', '无法读取 Apple 状态', err ? `读取 Apple 状态失败：${err.message}` : '状态未知。', '<button type="button" class="btn small" data-action="refresh-apple">重新检测</button>');
        else if (!st.ready) empty.innerHTML = mpEmptyHtml('alert', `Apple ${st.text}`, '当前不会显示或发起任何 Apple 备份。请先到「工具与驱动」查看组件与驱动提示，完成安装或修复后再刷新状态。', '<button type="button" class="btn small" data-action="refresh-apple">重新检测</button><button type="button" class="btn small" data-apple-tab="tools">查看工具与驱动</button>');
        else empty.innerHTML = mpEmptyHtml('usb', '尚未发现 iPhone', '请用 USB 数据线把 iPhone 连接到本机，在手机上点按「信任此电脑」并保持设备解锁，然后点击「刷新 Apple 状态」。已保存的离线设备备份仍会显示在记录中。', '<button type="button" class="btn small" data-action="refresh-apple">刷新 Apple 状态</button>');
      }
    }

    const historyEl = $('#apple-history-list');
    const historyEmpty = $('#apple-history-empty');
    const historyCount = $('#apple-history-count');
    const historyFilter = $('#apple-history-filter');
    const allBackups = m ? m.backups.slice() : [];
    if (state.appleHistoryDevice && m && !(m.devices || []).some((d) => d.udid === state.appleHistoryDevice)) state.appleHistoryDevice = '';
    const filterUdid = state.appleHistoryDevice;
    const backups = filterUdid ? allBackups.filter((b) => b.udid === filterUdid) : allBackups;
    if (historyCount) historyCount.textContent = m ? (filterUdid && allBackups.length ? `${backups.length} / ${allBackups.length} 份` : `${allBackups.length} 份`) : '—';
    if (historyFilter) {
      // The large rich iPhone switcher above the workspace replaces this compact row.
      historyFilter.hidden = true;
      historyFilter.innerHTML = '';
    }
    if (historyEl) historyEl.innerHTML = m ? appleHistoryGroupsHtml(backups, m) : '';
    if (historyEmpty) {
      historyEmpty.hidden = backups.length > 0;
      if (!backups.length) {
        if (!state.appleLoaded) historyEmpty.textContent = '正在读取 Apple 备份记录…';
        else if (!m) historyEmpty.textContent = '暂时无法读取 Apple 备份记录。';
        else if (filterUdid) historyEmpty.textContent = '这台设备还没有 Apple 备份记录，选择「全部设备」可查看其他设备。';
        else if (!st.ready && st.known && st.nonReady) historyEmpty.textContent = '当前没有 Apple 备份记录；备份服务未就绪时不会产生记录。';
        else historyEmpty.textContent = '还没有 Apple 备份。连接 iPhone 并开始首次备份后，真实记录会显示在这里。';
      }
    }
  }
  async function startAppleBackup(udid, mode) {
    if (!udid || state.appleBusy[udid]) return;
    const m = state.apple;
    const st = appleStatusView();
    if (!st.ready) { toast('Apple 备份服务未就绪，请先查看组件与驱动服务提示', 'error'); return; }
    const dev = m && (m.devices || []).find((d) => d.udid === udid);
    if (!dev) { toast('设备信息已变化，请刷新 Apple 状态后重试', 'error'); await loadAppleStatus({ force: true, silent: true }); return; }
    if (!dev.connected) { toast('该 iPhone 当前未通过 USB 连接', 'error'); return; }
    if (appleActiveTasksFor(udid).length) { toast('该设备已有备份任务进行中，请等待完成', 'info'); return; }
    state.appleBusy[udid] = true;
    renderAppleIfVisible();
    try {
      const data = await api(`apple/devices/${encodeURIComponent(udid)}/backup`, { method: 'POST', body: { full: mode === 'full' } });
      if (!data || data.ok === false || (!data.task && !data.backup)) {
        throw new Error((data && (data.message || data.error)) || 'Apple 备份请求未返回任务信息');
      }
      toast(mode === 'full' ? '已提交 Apple 完整备份任务' : '已提交 Apple 增量备份任务', 'ok');
    } catch (err) {
      if (err.status === 401) return;
      if (err.code === 'apple_tools_missing') toast('Apple 备份工具未就绪，请查看组件安装提示', 'error');
      else if (err.code === 'apple_driver_missing') toast(`Apple 设备服务未就绪：${err.message}`, 'error');
      else if (err.code === 'apple_backup_active') toast('该设备已有备份任务进行中，请等待完成', 'info');
      else if (err.code === 'apple_backup_limit') toast(err.message, 'info');
      else if (err.status === 404) toast('设备不存在或已断开，请重新连接后刷新', 'error');
      else toast(`无法开始 Apple 备份：${err.message}`, 'error');
    } finally {
      delete state.appleBusy[udid];
      await Promise.allSettled([loadAppleStatus({ silent: true, force: true }), loadTasks({ silent: true, force: true })]);
      renderAppleIfVisible();
      renderOverviewIfVisible();
    }
  }
  async function refreshAppleNow() {
    await Promise.allSettled([loadAppleStatus({ force: true }), loadTasks({ silent: true, force: true }), loadPlatforms()]);
    toast(state.appleError && !state.apple ? 'Apple 状态读取失败，请稍后重试' : 'Apple 状态已刷新', state.appleError && !state.apple ? 'error' : 'ok');
  }

  function renderOverviewIfVisible() {
    if (state.tab === 'overview') renderOverview();
  }

  async function refreshOverviewData(opts = {}) {
    if (state.overviewRefreshing) return;
    state.overviewRefreshing = true;
    try {
      await Promise.allSettled([
        loadStorage({ silent: true }),
        loadRecords({ silent: true, ignoreFilters: true }),
        loadTrash({ silent: true }),
        loadTasks({ silent: true, force: true }),
        refreshSession(),
        loadPreferences({ silent: true }),
        loadBackupLocations({ silent: true }),
        loadPlatforms(),
        opts.forceApple ? loadAppleStatus({ silent: true }) : maybePollAppleStatus(),
        loadXiaomiDevices()
      ]);
      state.overviewUpdatedAt = new Date().toISOString();
    } finally {
      state.overviewRefreshing = false;
      renderOverview();
    }
  }

  function renderOverviewRecords(rec) {
    const el = $('#ov-recent-records');
    if (!el) return;
    if (!rec) {
      const failed = !!state.recordsError;
      el.innerHTML = `<div class="ov-empty">${icon('archive')}<strong>${failed ? '暂时无法读取备份记录' : '正在读取备份记录…'}</strong><span>${failed ? '请稍后刷新，或前往「备份记录」查看错误提示。' : '本机备份状态会在几秒内显示。'}</span>${failed ? '<button class="btn small ghost" type="button" data-action="refresh-overview">重试</button>' : ''}</div>`;
      return;
    }
    const records = Array.isArray(rec.records) ? rec.records.slice() : [];
    records.sort((a, b) => timeValue(b.createdAt) - timeValue(a.createdAt));
    const list = records.slice(0, 4);
    if (!list.length) {
      const selected = !!rec.selected;
      el.innerHTML = `<div class="ov-empty">${icon('archive')}<strong>${selected ? '还没有备份记录' : '尚未设置备份位置'}</strong><span>${selected ? '手机完成第一次备份后，最近的记录会显示在这里。' : '选择一个文件夹来保存手机备份，然后回到这里查看。'}</span><button class="btn small primary" type="button" data-tab-link="${selected ? 'records' : 'locations'}">${selected ? '查看备份记录' : '设置备份位置'}</button></div>`;
      return;
    }
    el.innerHTML = list.map((r) => {
      const dev = r.deviceName ? String(r.deviceName) : '未命名设备';
      const kind = r.kind === 'app' ? '应用备份' : '全部备份';
      const name = r.name || r.relPath || '';
      return `<button class="ov-record-item" type="button" data-action="browse-record" data-path="${esc(r.relPath || '.')}" title="浏览此记录的文件">
        <span class="ov-item-icon${r.kind === 'app' ? ' coral' : ''}" aria-hidden="true">${icon(r.kind === 'app' ? 'folder' : 'archive')}</span>
        <span class="ov-item-main">
          <span class="ov-item-title">${esc(dev)} · ${esc(kind)}</span>
          <span class="ov-item-meta"><span>${esc(fmtListTime(r.createdAt))}</span><span class="dot-sep">${esc(name)}</span>${r.complete === false ? '<span class="badge warn">未完成</span>' : ''}</span>
        </span>
        <span class="ov-item-side">
          <span class="ov-item-size">${esc(fmtBytes(r.sizeBytes))}</span>
          <span class="ov-item-time">${r.fileCount !== undefined ? `${esc(r.fileCount)} 个文件` : ''}</span>
        </span>
      </button>`;
    }).join('');
  }

  function renderOverviewTasks(tasks) {
    const el = $('#ov-recent-tasks');
    if (!el) return;
    if (!tasks) {
      const failed = !!state.tasksError;
      el.innerHTML = `<div class="ov-empty">${icon('tasks')}<strong>${failed ? '任务信息暂不可用' : '正在读取任务列表…'}</strong><span>${failed ? '当前后端可能未提供任务管理，或服务暂时忙碌。' : '备份、清理与还原任务会显示在这里。'}</span></div>`;
      return;
    }
    const sorted = tasks.slice().sort((a, b) => (isTaskActive(b) ? 1 : 0) - (isTaskActive(a) ? 1 : 0)
      || timeValue(b.updatedAt || b.createdAt) - timeValue(a.updatedAt || a.createdAt));
    const list = sorted.slice(0, 4);
    if (!list.length) {
      el.innerHTML = `<div class="ov-empty">${icon('tasks')}<strong>还没有任务记录</strong><span>手机开始备份、后台清理或跨设备共享时，任务进度会显示在这里。</span><button class="btn small ghost" type="button" data-tab-link="tasks">查看任务</button></div>`;
      return;
    }
    el.innerHTML = list.map((t) => {
      const kind = String(t.kind || '');
      const tone = taskStateTone(t);
      const active = isTaskActive(t);
      const title = t.title !== undefined && t.title !== null && String(t.title).trim() ? String(t.title).trim() : taskKindLabel(t);
      const cls = active ? 'amber' : tone === 'ok' ? 'emerald' : tone === 'bad' ? 'coral' : '';
      const ic = kind === 'cleanup' ? 'trash' : kind === 'restore-share' ? 'restore' : kind === 'verify' ? 'shield' : 'tasks';
      const prog = taskProgressInfo(t);
      let meta = `${esc(taskKindLabel(t))}<span class="dot-sep">${esc(fmtListTime(t.updatedAt || t.completedAt || t.createdAt))}</span>`;
      if (prog.showBar && prog.percent !== null) meta += `<span class="dot-sep">${esc(prog.percent)}%</span>`;
      return `<button class="ov-task-item" type="button" data-tab-link="tasks" title="查看任务详情">
        <span class="ov-item-icon${cls ? ` ${cls}` : ''}" aria-hidden="true">${icon(ic)}</span>
        <span class="ov-item-main">
          <span class="ov-item-title">${esc(title)}</span>
          <span class="ov-item-meta">${meta}</span>
        </span>
        <span class="ov-item-side"><span class="${badgeClass(tone)}">${esc(taskStateLabel(t))}</span></span>
      </button>`;
    }).join('');
  }

  function renderLegacyOverview() {
    if (!document.getElementById('panel-overview')) return;
    const rec = state.records;
    const sum = (rec && rec.summary) || {};
    const records = rec && Array.isArray(rec.records) ? rec.records : [];
    const count = rec ? (sum.records !== undefined ? asNumber(sum.records, 0) : records.length) : null;
    const totalBytes = rec ? asNumber(sum.totalBytes, 0) : 0;
    const complete = rec ? asNumber(sum.complete, 0) : 0;
    const incomplete = rec ? asNumber(sum.incomplete, 0) : 0;
    const devices = rec ? (sum.devices !== undefined ? asNumber(sum.devices, 0) : (Array.isArray(rec.devices) ? rec.devices.length : 0)) : null;
    setText('ov-records', count === null ? '—' : String(count));
    setText('ov-devices', devices === null ? '—' : String(devices));
    setText('ov-records-sub', rec ? (count ? `完整 ${complete} · 未完成 ${incomplete}` : '还没有备份记录') : (state.recordsError ? '暂时无法读取' : '读取中…'));
    setText('ov-devices-sub', rec ? (sum.lastBackupAt ? `最近备份 ${fmtListTime(sum.lastBackupAt)}` : '尚未有备份记录') : '读取中…');

    const tasks = Array.isArray(state.tasks) ? state.tasks : null;
    const active = tasks ? tasks.filter(isTaskActive) : [];
    setText('ov-active-tasks', tasks ? String(active.length) : '—');
    let activeSub = '读取中…';
    if (tasks) {
      if (active.length) {
        const latest = active.slice().sort((a, b) => timeValue(b.createdAt) - timeValue(a.createdAt))[0];
        activeSub = `${taskKindLabel(latest)} · ${taskStateLabel(latest)}`;
      } else if (state.tasksError) activeSub = '任务信息暂不可用';
      else activeSub = tasks.length ? `历史任务 ${tasks.length} 条 · 当前空闲` : '当前没有任务记录';
    } else if (state.tasksError) activeSub = '任务信息暂不可用';
    setText('ov-active-sub', activeSub);

    const snap = state.session;
    const st = snap && snap.state ? String(snap.state) : '';
    const sessionLabel = st ? (SESSION_LABELS[st] || st) : '—';
    setText('ov-session-state', sessionLabel);
    setText('ov-session-sub', snap ? (SESSION_SHORT_SUB[st] || SESSION_DESC[st] || '请查看会话详情') : '读取中…');

    // Hero summary sentence.
    let summary = '正在读取本机备份状态…';
    if (rec) {
      if (rec.selected) {
        if (count) summary = `已守护 ${count} 条备份记录，合计 ${fmtBytes(totalBytes)}${incomplete ? `；其中 ${incomplete} 条尚未完成` : '，全部完整落盘'}。`;
        else summary = '备份位置已就绪，还没有备份记录。手机开始备份后，记录会出现在这里。';
      } else {
        summary = '还没有可用的备份位置。前往「备份位置」选择文件夹，或查看当前后台状态。';
      }
      if (active.length) summary += ` 当前有 ${active.length} 项任务正在进行。`;
    } else if (state.recordsError) {
      summary = '暂时无法读取备份记录，请稍后刷新或检查本机后台服务。';
    }
    setText('ov-summary-line', summary);

    renderOverviewRecords(rec);
    renderOverviewTasks(tasks);

    // Storage card.
    const sto = state.storage;
    let rootPath = '';
    let rootBadge = '—';
    let rootBadgeCls = 'badge';
    if (sto) {
      const locActive = state.locations && state.locations.currentActive ? state.locations.currentActive : '';
      rootPath = sto.selectedPath || locActive || (state.prefs && state.prefs.backupRootCurrent) || '';
      if (sto.selected && sto.selectedExists) { rootBadge = '使用中'; rootBadgeCls = 'badge ok'; }
      else if (sto.selected) { rootBadge = '目录不可用'; rootBadgeCls = 'badge bad'; }
      else { rootBadge = '未选择'; rootBadgeCls = 'badge warn'; rootPath = rootPath || sto.shareDir || ''; }
      if (!rootPath) rootPath = sto.shareDir || '尚未选择备份目录';
    }
    setText('ov-root-path', rootPath || (state.locationsUnsupported ? '—' : '读取中…'));
    const rootBadgeEl = $('#ov-root-badge');
    if (rootBadgeEl) { rootBadgeEl.textContent = rootBadge; rootBadgeEl.className = rootBadgeCls; }
    const cap = (sto && sto.capacity) || {};
    const totalCap = asNumber(cap.totalBytes, 0), freeCap = asNumber(cap.freeBytes, 0), usedCap = asNumber(cap.usedBytes, 0);
    const hasCap = totalCap > 0;
    const pctCap = hasCap ? Math.max(0, Math.min(100, (usedCap / totalCap) * 100)) : 0;
    setText('ov-cap-percent', hasCap ? `${pctCap.toFixed(1)}% 已用` : '—');
    setText('ov-cap-used', hasCap ? fmtBytes(usedCap) : '—');
    setText('ov-cap-free', hasCap ? fmtBytes(freeCap) : '—');
    setText('ov-cap-total', hasCap ? fmtBytes(totalCap) : '—');
    const ovFill = $('#ov-cap-fill');
    if (ovFill) {
      ovFill.style.width = `${pctCap}%`;
      ovFill.classList.toggle('is-high', pctCap >= 85);
    }

    // Device & access card.
    const prefs = state.prefs;
    setText('ov-device-name', prefs ? (prefs.displayName || prefs.defaultDisplayName || '—')
      : (state.prefsUnsupported ? '此版本后端不支持' : '读取中…'));
    let locationText = '';
    if (state.locations) locationText = state.locations.currentActive || '';
    if (!locationText && prefs) locationText = prefs.backupRootCurrent || prefs.backupRoot || '';
    if (!locationText && sto) locationText = sto.selectedPath || '';
    setText('ov-location-path', locationText || (state.prefsUnsupported ? '此版本不支持' : (state.locations && state.locations.current) || '尚未设置'));

    const ws = state.webService || (prefs && prefs.webService);
    let webState = '读取中…', webTone = 'idle', webText = '—';
    if (state.prefsUnsupported) { webState = '不可用'; webTone = 'idle'; webText = '此版本后端未提供 Web 服务设置'; }
    else if (ws) {
      if (ws.listening) { webState = '运行中'; webTone = 'ok'; webText = ws.url; }
      else if (ws.error) { webState = '启动失败'; webTone = 'bad'; webText = ws.error; }
      else { webState = '已关闭'; webTone = 'idle'; webText = '启用后可在浏览器打开同一管理页'; }
    } else if (state.prefsLoaded) {
      webState = '未知'; webTone = 'idle'; webText = '请前往「设备与 Web 服务」查看';
    }
    setAccessState('ov-web-state', webState, webTone);
    setText('ov-web-url', webText);

    let phoneState = '读取中…', phoneTone = 'idle', phoneDetail = '—';
    if (snap && st) {
      phoneState = sessionLabel;
      phoneTone = STATE_TONE[st] || 'idle';
      if (st === 'published') phoneDetail = '存储服务已发布，可被手机发现';
      else if (st === 'awaiting_scan') phoneDetail = '请用小米手机扫描二维码完成授权';
      else if (st === 'idle' || st === 'stopped' || st === 'closed') phoneDetail = '尚未连接，点击前往登录或恢复会话';
      else if (st === 'error' || st === 'exited') phoneDetail = snap.error && snap.error.message ? snap.error.message : '会话异常，请前往小米登录页查看诊断';
      else phoneDetail = SESSION_SHORT_SUB[st] || SESSION_DESC[st] || '点击查看会话详情';
    }
    setAccessState('ov-phone-state', phoneState, phoneTone);
    setText('ov-phone-detail', phoneDetail);
  }

  async function refreshCurrentTab() {
    switch (state.tab) {
      case 'overview': await refreshOverviewData({ forceApple: true }); break;
      case 'devices': await Promise.allSettled([loadPlatforms(), loadAppleStatus({ force: true }), loadXiaomiDevices(), loadRecords({ silent: true, ignoreFilters: true }), loadTasks({ silent: true, force: true })]); break;
      case 'apple': await Promise.allSettled([loadAppleStatus({ force: true }), loadTasks({ silent: true, force: true }), loadPlatforms()]); break;
      case 'harmony': await Promise.allSettled([loadPlatforms(), loadAppleStatus({ silent: true })]); break;
      case 'records': await loadRecords(); break;
      case 'files': await loadFiles(state.filePath); break;
      case 'trash': await loadTrash(); break;
      case 'retention': await loadSettings(); break;
      case 'tasks': await loadTasks({ force: true }); break;
      case 'restore': state.restoreError = null; await loadRestoreShares(); break;
      case 'cloud': await loadCloudDevices(); break;
      case 'locations': state.locationsNotice = null; await Promise.allSettled([loadBackupLocations({ force: true }), loadPreferences({ silent: true, force: true }), loadStorageLayout({ force: true }), loadStorage({ silent: true }), loadRecords({ silent: true, ignoreFilters: true })]); break;
      case 'settings': showPanelNotice('settings-notice', ''); await loadPreferences({ force: true }); break;
      case 'storage': await Promise.allSettled([loadStorage(), loadRecords(), loadTrash()]); break;
      case 'session': await refreshSession(); break;
      case 'logs': await loadLogs(); break;
      default: break;
    }
  }
  // ---------------------------------------------------------------- session actions
  async function startSession(resume) {
    if (!resume) {
      openQrDialog();
      setText('qr-dialog-status', '正在启动小米登录会话，请稍候…');
    }
    try {
      const snap = await api('session/start', { method: 'POST', body: { resumeOnly: !!resume, mode: resume ? 'resume' : 'login' } });
      applySession(snap);
      showTab('session');
      toast(resume ? '已请求恢复已授权会话，等待协议事件…' : '已启动小米登录会话，等待二维码…', 'ok');
    } catch (err) {
      if (err.data && err.data.session) applySession(err.data.session);
      if (!resume) setText('qr-dialog-status', `启动失败：${err.message || '请稍后重试'}`);
      if (err.status !== 401) toast(err.message, 'error');
      showTab('session');
    }
  }
  async function restartSessionLogin() {
    openQrDialog();
    try {
      if (state.session && state.session.running) {
        const snap = await api('session/stop', { method: 'POST', body: {} });
        applySession(snap);
        await new Promise((resolve) => setTimeout(resolve, 250));
      }
    } catch (err) {
      if (err.status !== 401) setText('qr-dialog-status', `停止旧会话失败：${err.message || '请稍后重试'}`);
      return;
    }
    await startSession(false);
  }
  async function stopSession() {
    try {
      const snap = await api('session/stop', { method: 'POST', body: {} });
      applySession(snap);
      toast('会话已停止', 'ok');
    } catch (err) {
      if (err.data && err.data.session) applySession(err.data.session);
      if (err.status !== 401) toast(err.message, 'error');
    }
  }
  async function logoutSession() {
    try {
      const snap = await api('session/logout', { method: 'POST', body: {} });
      applySession(snap);
      toast('已退出登录', 'ok');
    } catch (err) {
      if (err.data && err.data.session) applySession(err.data.session);
      if (err.status !== 401) toast(err.message, 'error');
    }
  }

  // ---------------------------------------------------------------- record actions
  function summarizeDeleteResults(data, fallback) {
    if (!data || !Array.isArray(data.results)) return fallback || '操作完成';
    const failed = data.results.filter((r) => !r.ok);
    if (!failed.length) return null;
    return `${failed.length} 项失败：${failed[0].error || '未知错误'}`;
  }
  async function doDelete(ids, mode) {
    const body = { ids, mode };
    if (mode === 'permanent') body.confirm = 'PERMANENT';
    const data = await api('records/delete', { method: 'POST', body });
    const problem = summarizeDeleteResults(data);
    if (problem) toast(problem, 'error');
    else toast(mode === 'trash' ? '已移入回收站' : '已永久删除', 'ok');
  }
  async function doRestore(id) {
    const data = await api('trash/restore', { method: 'POST', body: { ids: [id] } });
    const problem = summarizeDeleteResults(data);
    if (problem) toast(problem, 'error');
    else toast('已还原到原位置', 'ok');
  }
  async function doPurge(id) {
    const data = await api('trash/purge', { method: 'POST', body: { ids: [id], confirm: 'PERMANENT' } });
    const problem = summarizeDeleteResults(data);
    if (problem) toast(problem, 'error');
    else toast('已彻底清除回收站条目', 'ok');
  }

  // ---------------------------------------------------------------- confirm dialog
  const dialog = $('#confirm-dialog');
  function askConfirm(opts) {
    state.pending = opts;
    setText('dialog-title', opts.title || '确认操作');
    setText('dialog-message', opts.message || '');
    const checkRow = $('#dialog-check-row');
    const check = $('#dialog-check');
    const btn = $('#dialog-confirm');
    if (opts.requireCheck) {
      checkRow.hidden = false;
      check.checked = false;
      setText('dialog-check-label', opts.checkLabel || '我确认此操作不可恢复');
      btn.disabled = true;
    } else {
      checkRow.hidden = true;
      check.checked = false;
      btn.disabled = false;
    }
    btn.textContent = opts.confirmLabel || '确认';
    btn.className = `btn ${opts.danger ? 'danger' : 'primary'}`;
    if (typeof dialog.showModal === 'function') {
      if (!dialog.open) dialog.showModal();
    } else {
      dialog.setAttribute('open', '');
    }
  }
  function closeDialog() {
    state.pending = null;
    if (typeof dialog.close === 'function' && dialog.open) dialog.close();
    else dialog.removeAttribute('open');
  }

  // ---------------------------------------------------------------- token gate
  function showTokenGate() {
    const gate = $('#token-gate');
    if (!gate || !gate.hidden) return;
    gate.hidden = false;
    const input = $('#token-input');
    if (input) setTimeout(() => input.focus(), 30);
  }
  function submitToken() {
    const input = $('#token-input');
    const value = (input && input.value || '').trim();
    if (!value) {
      const err = $('#token-error');
      if (err) { err.hidden = false; err.textContent = '请输入访问令牌'; }
      return;
    }
    state.token = value;
    document.cookie = `guicang_token=${encodeURIComponent(value)}; path=/; SameSite=Strict; max-age=86400`;
    window.location.reload();
  }

  // ---------------------------------------------------------------- event wiring
  function bindEvents() {
    const qrDlg = document.getElementById('qr-dialog');
    if (qrDlg) qrDlg.addEventListener('click', (ev) => { if (ev.target === qrDlg) closeQrDialog(); });
    document.addEventListener('click', (ev) => {
      const wsTabBtn = ev.target.closest('[data-ws-tab]');
      if (wsTabBtn) {
        if (!wsTabBtn.disabled) showTab(wsTabBtn.dataset.wsTab);
        return;
      }
      const appleTabBtn = ev.target.closest('[data-apple-tab]');
      if (appleTabBtn) {
        if (!appleTabBtn.disabled) setAppleTab(appleTabBtn.dataset.appleTab);
        return;
      }
      const tabBtn = ev.target.closest('[data-tab], [data-tab-link]');
      if (tabBtn) {
        const target = tabBtn.dataset.tab || tabBtn.dataset.tabLink;
        const appleSub = tabBtn.dataset.appleTabLink || tabBtn.dataset.appleSubtab || '';
        if (appleSub && target === 'apple') state.pendingAppleTab = appleSub;
        showTab(target);
        return;
      }
      const el = ev.target.closest('[data-action]');
      if (!el) return;
      const action = el.dataset.action;
      const run = async () => {
        switch (action) {
          case 'refresh-current': {
            if (el.disabled) break;
            el.disabled = true;
            el.classList.add('is-spinning');
            try {
              await refreshCurrentTab();
              toast('已刷新当前页面', 'ok');
            } finally {
              el.disabled = false;
              el.classList.remove('is-spinning');
            }
            break;
          }
          case 'refresh-overview': {
            if (state.overviewRefreshing) break;
            await refreshOverviewData({ forceApple: true });
            toast(state.recordsError ? '刷新未完全成功，请查看页面提示' : '状态已刷新', state.recordsError ? 'error' : 'ok');
            break;
          }
          case 'refresh-trash': await loadTrash(); break;
          case 'platform-filter': {
            const p = String(el.dataset.platform || 'all');
            if (!['all', 'apple', 'xiaomi', 'harmony'].includes(p)) break;
            state.platformFilter = p;
            renderOverview();
            renderDevicesPage();
            break;
          }
          case 'refresh-apple': await refreshAppleNow(); break;
          case 'apple-backup': {
            if (el.disabled) break;
            await startAppleBackup(el.dataset.udid || '', el.dataset.mode === 'full' ? 'full' : 'incremental');
            break;
          }
          case 'open-xiaomi-records': {
            const dir = el.dataset.directory || '';
            state.pendingRecordDevice = dir || null;
            showTab('records');
            break;
          }
          case 'xiaomi-device-select': {
            const device = String(el.dataset.device || '');
            const sel = $('#filter-device');
            if (sel) sel.value = device;
            if (state.tab === 'records') {
              state.pendingRecordDevice = null;
              await loadRecords(device ? { device } : undefined);
            } else {
              state.pendingRecordDevice = device || null;
              showTab('records');
            }
            break;
          }
          case 'apple-history-filter': {
            state.appleHistoryDevice = String(el.dataset.udid || '');
            renderApplePage();
            break;
          }
          case 'apple-device-select': {
            state.appleHistoryDevice = String(el.dataset.udid || '');
            renderApplePage();
            break;
          }
          case 'refresh-storage-layout': {
            await loadStorageLayout({ force: true });
            toast(state.storageLayoutError ? '目录布局刷新失败，请稍后重试' : '目录布局已刷新', state.storageLayoutError ? 'error' : 'ok');
            break;
          }
          case 'refresh-locations': {
            state.locationsNotice = null;
            await Promise.allSettled([
              loadBackupLocations({ force: true }),
              loadPreferences({ silent: true, force: true }),
              loadStorageLayout({ force: true }),
              loadStorage({ silent: true }),
              loadRecords({ silent: true, ignoreFilters: true })
            ]);
            break;
          }
          case 'pick-folder': await chooseLocationFolder(); break;
          case 'set-location': await setBackupLocation(); break;
          case 'loc-remove': promptRemoveLocation(el); break;
          case 'loc-delete': promptDeleteLocation(el); break;
          case 'save-device-name': await saveDeviceName(false); break;
          case 'reset-device-name': await saveDeviceName(true); break;
          case 'copy-web-url': await copyWebUrl(); break;
          case 'open-web-url': openWebUrl(); break;
          case 'refresh-storage': await Promise.allSettled([loadStorage(), loadRecords(), loadTrash()]); break;
          case 'select-dir': {
            if (isStorageManaged()) {
              toast('备份位置由「备份位置」统一管理，请在该页面更换备份根目录', 'info');
              showTab('locations');
              break;
            }
            const rel = el.dataset.rel || '';
            try {
              const data = await api('storage/select', { method: 'POST', body: { rel } });
              state.storage = data; applyStorage(data);
              toast('已切换备份目录', 'ok');
              await Promise.allSettled([loadRecords(), loadTrash()]);
            } catch (err) { if (err.status !== 401) toast(err.message, 'error'); }
            break;
          }
          case 'create-dir': {
            if (isStorageManaged()) {
              toast('备份位置由「备份位置」统一管理，请在该页面更换备份根目录', 'info');
              showTab('locations');
              break;
            }
            const input = $('#new-dir-name');
            const name = (input && input.value || '').trim();
            if (!name) { toast('请输入新目录名称', 'error'); if (input) input.focus(); break; }
            try {
              const data = await api('storage/select', { method: 'POST', body: { rel: name, create: true } });
              state.storage = data; applyStorage(data);
              if (input) input.value = '';
              toast('已创建并选用备份目录', 'ok');
              await Promise.allSettled([loadRecords(), loadTrash()]);
            } catch (err) { if (err.status !== 401) toast(err.message, 'error'); }
            break;
          }
          case 'refresh-records': await Promise.allSettled([loadRecords(), loadTrash(), loadStorage()]); break;
          case 'clear-filters': {
            ['filter-device', 'filter-kind', 'filter-status'].forEach((id) => { const s = document.getElementById(id); if (s) s.value = ''; });
            await loadRecords();
            break;
          }
          case 'browse-record': {
            const path = el.dataset.path || '.';
            state.filePath = path;
            showTab('files');
            break;
          }
          case 'trash-record': {
            const id = el.dataset.id, name = el.dataset.name || '记录';
            askConfirm({
              title: '移入回收站', confirmLabel: '移入回收站',
              message: `将把备份记录「${name}」移动到 .guicang-trash 回收站。之后可以还原，或再彻底清除。`,
              onConfirm: async () => { await doDelete([id], 'trash'); await Promise.allSettled([loadRecords(), loadTrash(), loadStorage()]); }
            });
            break;
          }
          case 'delete-record': {
            const id = el.dataset.id, name = el.dataset.name || '记录';
            askConfirm({
              title: '永久删除备份记录', confirmLabel: '永久删除', danger: true, requireCheck: true,
              checkLabel: '我确认永久删除该记录，此操作不可恢复',
              message: `将从磁盘直接删除备份记录「${name}」及其中的全部文件，不进入回收站，无法恢复。`,
              onConfirm: async () => { await doDelete([id], 'permanent'); await Promise.allSettled([loadRecords(), loadTrash(), loadStorage()]); }
            });
            break;
          }
          case 'restore-trash': {
            try { await doRestore(el.dataset.id || ''); } catch (err) { if (err.status !== 401) toast(err.message, 'error'); }
            await Promise.allSettled([loadRecords(), loadTrash(), loadStorage()]);
            break;
          }
          case 'purge-trash': {
            const id = el.dataset.id, name = el.dataset.name || '记录';
            askConfirm({
              title: '彻底清除回收站条目', confirmLabel: '彻底清除', danger: true, requireCheck: true,
              checkLabel: '我确认彻底清除该条目，此操作不可恢复',
              message: `将永久删除回收站中的「${name}」及其全部文件，无法恢复。`,
              onConfirm: async () => { await doPurge(id); await Promise.allSettled([loadRecords(), loadTrash(), loadStorage()]); }
            });
            break;
          }
          case 'files-up': {
            const parent = el.dataset.parent || '';
            await loadFiles(parent === '' ? '.' : parent);
            break;
          }
          case 'files-open': case 'files-goto': await loadFiles(el.dataset.path || '.'); break;
          case 'refresh-files': await loadFiles(state.filePath); break;
          case 'refresh-session': await refreshSession(); break;
          case 'qr-close': closeQrDialog(); break;
          case 'session-start': {
            if (state.session && state.session.running) openQrDialog();
            else await startSession(false);
            break;
          }
          case 'session-restart': await restartSessionLogin(); break;
          case 'session-start-resume': await startSession(true); break;
          case 'session-stop': await stopSession(); break;
          case 'session-logout': {
            askConfirm({
              title: '退出小米登录', confirmLabel: '退出登录', danger: true,
              message: '将停止当前会话并向协议进程发送 stop（退出登录、解除本机绑定）。已保存的凭据会被清除，需要重新扫码才能恢复。',
              onConfirm: async () => { await logoutSession(); }
            });
            break;
          }
          case 'refresh-logs': await loadLogs(); break;
          case 'refresh-retention': await loadSettings(); break;
          case 'save-retention': await saveSettings(); break;
          case 'preview-cleanup': await loadCleanupPreview(); break;
          case 'run-cleanup': await runCleanupFlow(); break;
          case 'refresh-tasks': await loadTasks(); break;
          case 'task-cancel': {
            const id = el.dataset.id || '';
            const task = findTask(id);
            if (!task) { toast('任务状态已变化，请刷新后重试', 'error'); await loadTasks({ silent: true, force: true }); break; }
            const kindText = taskKindLabel(task);
            const title = task.title ? String(task.title) : kindText;
            let extra = '已接收的备份文件会保留，不会删除；';
            if (task.kind === 'cleanup') extra = '清理任务会标记为已取消；已经移入回收站的记录不会被自动还原，正在进行的移动会安全结束；';
            else if (task.kind === 'backup') extra = '已接收的备份文件会保留，不会删除；若手机端仍在写入，请先在手机上取消备份，之后完成的记录会作为新任务显示；';
            askConfirm({
              title: '取消任务',
              confirmLabel: '取消任务',
              danger: true,
              message: `将请求取消${kindText}任务「${title}」。${extra}此操作不会删除任何备份文件。`,
              onConfirm: async () => { await taskActionRequest(id, 'cancel'); }
            });
            break;
          }
          case 'task-retry': {
            const id = el.dataset.id || '';
            const task = findTask(id);
            if (!task) { toast('任务状态已变化，请刷新后重试', 'error'); await loadTasks({ silent: true, force: true }); break; }
            await taskActionRequest(id, 'retry');
            break;
          }
          case 'task-delete': {
            const id = el.dataset.id || '';
            const task = findTask(id);
            const title = task ? (task.title ? String(task.title) : taskKindLabel(task)) : id;
            askConfirm({
              title: '删除任务记录',
              confirmLabel: '删除记录',
              danger: true,
              message: `将仅删除任务记录「${title}」，不会删除任何备份文件；已接收的备份仍保留在存储目录中。已删除的任务记录不会自动恢复。`,
              onConfirm: async () => { await deleteTaskRecord(id); }
            });
            break;
          }
          case 'refresh-cloud': {
            const ok = await loadCloudDevices();
            if (ok) toast('云端设备目录已刷新', 'ok');
            break;
          }
          case 'cloud-delete': {
            if (state.cloudLoading) { toast('正在刷新云端目录，请稍候', 'info'); break; }
            const cloud = state.cloud;
            const id = el.dataset.id || '';
            const device = cloud && (cloud.devices || []).find((d) => d.id === id);
            if (!cloud || !device) { toast('设备列表已变化，请先刷新云端目录', 'error'); await loadCloudDevices({ silent: true }); break; }
            if (device.current) { toast('本机设备受保护，不能注销', 'error'); break; }
            const version = cloud.version;
            if (version === undefined || version === null || version === '') { toast('缺少云端目录版本，请刷新后重试', 'error'); break; }
            askConfirm({
              title: '确认注销云端设备',
              confirmLabel: '确认注销',
              danger: true,
              message: `将从小米云端注销设备「${device.name}」（设备 ID：${device.id}）。此操作仅移除云端设备互联记录，不会删除 NAS 中已保存的任何备份文件。注销后本应用内无法撤销，并可能影响仍在使用该设备记录的手机；请确认该设备已不再使用。`,
              onConfirm: async () => { await deleteCloudDevice(id, version); }
            });
            break;
          }
          case 'refresh-restore': {
            state.restoreError = null;
            await loadRestoreShares();
            break;
          }
          case 'restore-start': {
            const id = el.dataset.id || '';
            const restore = state.restore;
            const source = restore && (restore.sources || []).find((s) => s.deviceId === id);
            if (!source) { toast('来源设备已变化，请先刷新来源列表', 'error'); await loadRestoreShares({ silent: true, force: true }); break; }
            if (restore.active) { toast('请先结束当前的只读共享，再开启新的共享', 'error'); break; }
            if (!restoreSourceEligible(source)) { toast('该来源没有已校验的完整备份，暂不能开启只读共享', 'error'); break; }
            await startRestoreShare(source);
            break;
          }
          case 'restore-finish': {
            const restore = state.restore;
            const active = restore && restore.active;
            if (!active) { toast('当前没有进行中的只读共享', 'info'); await loadRestoreShares({ silent: true, force: true }); break; }
            const source = String(active.sourceDeviceId || '');
            if (!source) { toast('共享记录缺少来源设备 ID，无法结束共享；请刷新后重试', 'error'); break; }
            const srcName = active.sourceDeviceName || active.sourceDeviceId || '来源手机';
            askConfirm({
              title: '结束只读共享',
              confirmLabel: '结束共享',
              danger: true,
              message: `将结束对「${srcName}」的只读共享。如果目标手机仍在还原，传输会中断，需要重新开启共享后再试；请确认目标手机已完成还原。结束共享不会删除任何备份文件。`,
              onConfirm: async () => { await finishRestoreShare(source); }
            });
            break;
          }
          case 'dialog-cancel': closeDialog(); break;
          case 'token-submit': submitToken(); break;
          default: break;
        }
      };
      run().catch((err) => { if (err && err.status !== 401) toast(err.message || '操作失败', 'error'); });
    });

    const check = $('#dialog-check');
    if (check) {
      check.addEventListener('change', () => {
        const btn = $('#dialog-confirm');
        if (btn && state.pending && state.pending.requireCheck) btn.disabled = !check.checked;
      });
    }
    const confirmBtn = $('#dialog-confirm');
    if (confirmBtn) {
      confirmBtn.addEventListener('click', async () => {
        const pending = state.pending;
        if (!pending) return;
        if (pending.requireCheck && !($('#dialog-check') && $('#dialog-check').checked)) return;
        confirmBtn.disabled = true;
        const old = confirmBtn.textContent;
        confirmBtn.textContent = '处理中…';
        try {
          await pending.onConfirm();
          closeDialog();
        } catch (err) {
          if (err && err.status !== 401) toast(err.message || '操作失败', 'error');
        } finally {
          confirmBtn.textContent = old;
          if (state.pending) confirmBtn.disabled = !!state.pending.requireCheck && !($('#dialog-check') && $('#dialog-check').checked);
        }
      });
    }
    if (dialog) {
      dialog.addEventListener('cancel', () => { state.pending = null; });
      dialog.addEventListener('close', () => { state.pending = null; });
    }

    ['filter-device', 'filter-kind', 'filter-status'].forEach((id) => {
      const sel = document.getElementById(id);
      if (sel) sel.addEventListener('change', () => { loadRecords(); });
    });
    ['retention-input', 'auto-cleanup-check', 'cleanup-time-input', 'notify-check'].forEach((id) => {
      const el = document.getElementById(id);
      if (!el) return;
      el.addEventListener('input', markSettingsDirty);
      el.addEventListener('change', markSettingsDirty);
    });
    const newDirInput = $('#new-dir-name');
    if (newDirInput) newDirInput.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') { ev.preventDefault(); const btn = document.querySelector('[data-action="create-dir"]'); if (btn) btn.click(); } });

    const deviceNameInput = $('#device-name-input');
    if (deviceNameInput) {
      deviceNameInput.addEventListener('input', () => {
        if (state.deviceNameBusy) return;
        state.deviceNameDirty = true;
        updateDeviceNameUi();
      });
      deviceNameInput.addEventListener('keydown', (ev) => {
        if (ev.key === 'Enter') { ev.preventDefault(); saveDeviceName(false); }
      });
    }
    const wsToggle = $('#web-service-toggle');
    if (wsToggle) {
      wsToggle.addEventListener('change', () => { setWebService(!!wsToggle.checked); });
    }
    const locPathInput = $('#loc-path-input');
    if (locPathInput) {
      locPathInput.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') { ev.preventDefault(); setBackupLocation(); } });
    }
    const locLabelInput = $('#loc-label-input');
    if (locLabelInput) {
      locLabelInput.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') { ev.preventDefault(); setBackupLocation(); } });
    }

    const tokenInput = $('#token-input');
    if (tokenInput) {
      tokenInput.addEventListener('keydown', (ev) => { if (ev.key === 'Enter') { ev.preventDefault(); submitToken(); } });
    }
  }

  function connectEvents() {
    if (!('EventSource' in window)) return;
    try {
      if (state.sse) state.sse.close();
      const es = new EventSource('api/v1/events');
      state.sse = es;
      es.addEventListener('session', (ev) => {
        try { applySession(JSON.parse(ev.data)); } catch (err) { /* ignore malformed frame */ }
      });
      es.onopen = () => {};
      es.onerror = () => { /* EventSource reconnects automatically; polling fallback below */ };
    } catch (err) { /* ignore */ }
  }

  function tick() {
    state.tickCount++;
    updateQRCountdown();
    if (state.tab === 'session' && state.tickCount % 5 === 0) {
      // Polling fallback in case SSE is disconnected (EventSource readyState 2 = CLOSED).
      if (!state.sse || state.sse.readyState === 2) refreshSession();
    }
    if (state.tab === 'logs' && state.tickCount % 6 === 0 && !document.hidden) loadLogs();
    if (state.tab === 'tasks' && state.tickCount % 2 === 0 && !document.hidden && !state.loading.tasks && !state.pending && !Object.keys(state.taskBusy).length) {
      loadTasks({ silent: true });
    }
    if (state.tab === 'restore' && state.tickCount % 2 === 0 && !document.hidden && !state.loading.restore && !state.pending && !state.restoreBusy) {
      loadRestoreShares({ silent: true });
    }
    if (state.tab === 'overview' && !document.hidden && !state.pending) {
      if (state.tickCount % 4 === 0 && !state.loading.tasks) loadTasks({ silent: true });
      if (state.tickCount % 5 === 0) maybePollAppleStatus();
      if (state.tickCount % 10 === 0) loadXiaomiDevices();
      if (state.tickCount % 15 === 5 && !state.overviewRefreshing) refreshOverviewData();
    }
    if (state.tab === 'apple' && !document.hidden && !state.pending) {
      // After POST /apple/devices/{udid}/backup, poll tasks + status until jobs finish.
      if (state.tickCount % 2 === 0 && !state.loading.tasks) loadTasks({ silent: true });
      if (state.tickCount % 3 === 0) maybePollAppleStatus();
    }
    if (state.tab === 'devices' && !document.hidden && state.tickCount % 6 === 0) {
      maybePollAppleStatus();
      loadXiaomiDevices();
    }
    if (state.tickCount % 15 === 0) loadHealth();
  }

  async function boot() {
    bindEvents();
    // Initial page is the overview dashboard: it loads storage, records, trash,
    // tasks, session, preferences and backup locations in one pass.
    await Promise.allSettled([loadCapabilities(), loadHealth()]);
    await refreshOverviewData({ forceApple: true });
    connectEvents();
    setInterval(tick, 1000);
  }

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', boot);
  else boot();
})();
