import './style.css';
import mark from './assets/mark.svg';
import {
  GetState, RefreshEgress, GetNodeGroup, SelectNode, ApplyNode, AddApp,
  AddDroppedPaths, RemoveApp, SetConfig, OpenLogDir, Quit, ToggleApp,
  ConnectChannel, DisconnectChannel, TestNodeDelay, DiscoveredApps, PickExe,
  ClearError, EnableTransparentProxy
} from '../wailsjs/go/main/App';
import { EventsOn, OnFileDrop, WindowHide } from '../wailsjs/runtime/runtime';

const app = document.getElementById('app');

// The backend is the only source of truth. This object caches the last event;
// it is never a place to invent a state.
let state = null;
let view = 'main';
let overlay = '';
let busy = '';
let discovered = [];
let nodeSearch = '';
let nodeScroll = null;
let nodeDelays = new Map();
let testingNodes = new Set();
let batchTesting = false;
let batchRunId = 0;
let batchDone = 0;
let batchTotal = 0;
let appSearch = '';
let selectedApps = new Set();
let pendingRemove = '';
let notice = '';
let noticeTimer;

function toast(message) {
  notice = message;
  clearTimeout(noticeTimer);
  noticeTimer = setTimeout(() => {
    notice = '';
    if (!overlay && view === 'main') render();
  }, 2800);
}

function iconTile(a) {
  if (a.icon) return `<img class="app-icon-img" src="${a.icon}" alt="" draggable="false"/>`;
  const ch = (a.name || '?').trim().charAt(0).toUpperCase() || '?';
  return `<span class="app-icon-fallback">${esc(ch)}</span>`;
}

function esc(s) {
  return String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

function guardClass(g) {
  if (g === 'active') return 'ok';
  if (g === 'blocking') return 'warn';
  return 'bad';
}

function render() {
  if (!state) {
    app.innerHTML = '<div class="boot">正在检测…</div>';
    return;
  }
  const oldScroll = document.querySelector('.node-scroll');
  if (oldScroll) nodeScroll = oldScroll.scrollTop;
  document.querySelectorAll('.sheet-mask').forEach(m => m.remove());
  if (view === 'add') renderAdd();
  else if (view === 'settings') renderSettings();
  else renderMain();
  if (overlay === 'nodes') renderNodeSheet();
  else if (overlay === 'egress') renderEgressSheet();
  else if (overlay === 'connect') renderConnectSheet();
  else if (overlay === 'confirm-remove') renderConfirmRemoveSheet();
  bindEvents();
  const list = document.querySelector('.node-scroll');
  if (list) {
    if (nodeScroll !== null) list.scrollTop = nodeScroll;
    else list.querySelector('.current')?.scrollIntoView({ block: 'center' });
  }
}

// ---- main ----

function renderMain() {
  const g = state.guard;
  const apps = state.apps || [];
  const ready = !!state.channelReady;
  const hasEnabled = apps.some(a => a.enabled);

  const rows = apps.map(a => {
    const toggleDisabled = busy === `toggle:${a.name}` || busy === 'auth' || busy === 'channel';
    const switchTone = !a.enabled ? '' : (state.proxyActive ? (ready ? 'active' : 'blocked') : 'pending');
    const stateClass = !a.enabled ? 'stopped' : (state.proxyActive ? (ready ? 'isolated' : 'blocked') : (ready ? 'unmanaged' : 'stopped'));
    const stateText = a.stateText || (!a.enabled ? '未启用' : (state.proxyActive ? (ready ? '代理生效中' : (state.channelStopped ? '已阻断 · 通道已断开' : '已阻断 · 通道不可用')) : (ready ? '需管理员权限' : '待连接生效')));
    return `<div class="app-row">
      <div class="app-icon">${iconTile(a)}</div>
      <div class="app-main">
        <div class="app-name" title="${esc(a.exePath)}">${esc(a.name)}</div>
        <div class="app-state ${esc(stateClass)}">${esc(stateText)}</div>
      </div>
      <label class="row-switch ${switchTone}" title="${a.enabled ? '停用代理' : '启用代理'}">
        <input type="checkbox" data-toggle-app="${esc(a.name)}" ${a.enabled ? 'checked' : ''} ${toggleDisabled ? 'disabled' : ''}/>
      </label>
      <button class="row-remove" data-remove-app="${esc(a.name)}" title="移除应用" aria-label="移除">×</button>
    </div>`;
  }).join('');

  const topBanner = !state.clashConnected
    ? `<div class="status-card bad">
         <div class="status-line"><span class="status-dot"></span><span class="status-text">${esc(state.guardText || 'Clash 未运行或连接不可用')}</span></div>
       </div>`
    : (state.nodeSelected && ready && hasEnabled && !state.proxyActive
      ? `<div class="status-card warn auth-card">
           <div class="auth-row">
             <div class="status-line"><span class="status-dot"></span><span class="status-text">需要管理员权限</span></div>
             <button class="btn small primary" data-act="enable-proxy" ${busy === 'auth' ? 'disabled' : ''}>${busy === 'auth' ? '授权中…' : '立即授权'}</button>
           </div>
           <div class="status-sub">确认一次管理员授权即可让已启用应用走专用通道。</div>
         </div>`
      : '');

  const channelStatus = !state.nodeSelected ? '' : (ready ? '已连接' : state.channelStopped ? '已断开' : '未连接');
  const channelCard = `<div class="channel-card">
    <div class="ch-head">
      <span class="ch-title">专用通道</span>
      <span class="ch-port">${channelStatus}</span>
      <button class="link-btn" data-act="open-nodes">${state.nodeSelected ? '切换节点' : '选择节点'}</button>
    </div>
    <div class="ch-node">
      <span class="ch-label">节点</span>
      <span class="ch-value ${state.nodeSelected ? '' : 'muted'}">${esc(state.nodeSelected || '未选择')}</span>
    </div>
    <div class="ch-exit" data-act="open-egress">
      <div class="ch-exit-top">
        <span class="ch-label">出口</span>
        <span class="ch-ip ${state.egress.stale ? 'stale' : ''}">${esc(state.egress.ip || '未知')}</span>
        ${state.egress.stale ? '<span class="tag-stale">过期</span>' : ''}
        <span class="ch-region">${esc(regionName(state.egress.region))}</span>
        <button class="icon-btn" data-act="refresh-egress" title="刷新出口" ${ready ? '' : 'disabled'}>↻</button>
      </div>
      ${state.nodeSelected && egressLine(state.egress) ? `<div class="ch-meta">${esc(egressLine(state.egress))}</div>` : ''}
      ${state.egress.changed && state.egress.status === 'success' ? '<div class="ch-meta egress-changed">出口已变化</div>' : ''}
      ${state.egress.checkedAt ? `<div class="ch-meta">${esc(state.egress.source)} · ${esc(state.egress.checkedAt)}</div>` : ''}
    </div>
    ${state.nodeSelected ? `<button class="btn channel-action" data-act="toggle-channel" ${busy === 'channel' ? 'disabled' : ''}>${busy === 'channel' ? '处理中…' : ready ? '断开通道' : '连接通道'}</button>` : ''}
  </div>`;

  app.innerHTML = `
    <div class="view active drop-zone">
      <div class="header">
        <div class="brand"><img class="brand-mark" src="${mark}" alt=""/><span>ProcCage</span></div>
        <div class="header-actions">
          <span class="clash-pill ${state.clashConnected ? 'on' : 'off'}">Clash ${state.clashConnected ? '已连接' : '未连接'}</span>
          <button class="window-close settings-icon" data-act="settings" title="设置">⚙</button>
          <button class="window-close" data-act="hide" title="隐藏到托盘">×</button>
        </div>
      </div>

      ${topBanner}
      ${channelCard}

      <div class="list-card drop-zone">
        <div class="list-head">
          <span>应用列表</span>
          <button class="link-btn" data-act="add">+ 添加应用</button>
        </div>
        <div class="list-body">
          ${rows || '<div class="empty">还没有添加应用<br/>点击右上角添加，或直接拖入 .exe / .lnk</div>'}
        </div>
      </div>

      ${state.migrationNote ? `<div class="note-bar">${esc(state.migrationNote)}</div>` : ''}
      ${state.lastError ? `<div class="err-bar">${esc(state.lastError)}</div>` : ''}
      <div class="footer-note">${ready ? '添加即生效，移除即恢复，退出自动解除管控' : '连接通道后生效，移除即恢复，退出自动解除管控'}</div>
      ${notice ? `<div class="toast">${esc(notice)}</div>` : ''}
    </div>`;
}

function regionName(code) {
  if (!code) return '';
  try { return new Intl.DisplayNames(['zh-CN'], { type: 'region' }).of(code) || code; } catch { return code; }
}

function cityName(city) {
  return ({ 'Los Angeles': '洛杉矶', 'Tokyo': '东京', 'Singapore': '新加坡', 'Hong Kong': '香港', 'New York': '纽约', 'San Jose': '圣何塞', 'Seattle': '西雅图', 'London': '伦敦', 'Frankfurt': '法兰克福' })[city] || city;
}

function egressLine(e) {
  if (!e) return '';
  if (e.status === 'checking') return '正在检测出口…';
  if (e.status === 'stale') return '出口数据已过期';
  if (e.status === 'failed') return e.error || '出口检测失败';
  const parts = [];
  if (e.city) parts.push(cityName(e.city));
  if (e.org) parts.push(e.org);
  if (e.asn) parts.push(e.asn);
  if (e.netType) parts.push(e.netType);
  if (!parts.length) return e.error || '';
  return parts.join(' · ');
}

// ---- overlays ----

function delayButtonState(name) {
  if (testingNodes.has(name)) {
    return { label: '测速中…', cls: 'testing', disabled: true };
  }
  const result = nodeDelays.get(name);
  if (result === undefined) {
    return { label: '测速', cls: '', disabled: false };
  }
  if (typeof result === 'number') {
    const cls = result < 200 ? 'fast' : result < 500 ? 'medium' : 'slow';
    return { label: `${result} ms`, cls, disabled: false };
  }
  return { label: '失败 · 重试', cls: 'failed', disabled: false };
}

function syncDelayButton(name) {
  if (overlay !== 'nodes') return;
  const st = delayButtonState(name);
  document.querySelectorAll('[data-test-node]').forEach(btn => {
    if (btn.dataset.testNode !== name) return;
    btn.textContent = st.label;
    btn.className = `node-delay${st.cls ? ' ' + st.cls : ''}`;
    btn.disabled = st.disabled;
  });
}

function syncBatchButton() {
  if (overlay !== 'nodes') return;
  const btn = document.querySelector('[data-act="test-all-nodes"]');
  if (!btn) return;
  btn.textContent = batchTesting ? `停止 (${batchDone}/${batchTotal})` : '全部测速';
  btn.classList.toggle('active', batchTesting);
}

async function testSingleNode(name, { silentError = false } = {}) {
  if (!name || testingNodes.has(name)) return;
  testingNodes.add(name);
  nodeDelays.delete(name);
  syncDelayButton(name);
  try {
    const ms = await TestNodeDelay(name);
    nodeDelays.set(name, ms);
  } catch (e) {
    nodeDelays.set(name, 'error');
    if (!silentError && state) {
      state.nodeError = `${name}：${String(e && e.message ? e.message : e)}`;
    }
  } finally {
    testingNodes.delete(name);
    syncDelayButton(name);
  }
}

async function toggleBatchTest() {
  if (batchTesting) {
    batchRunId++;
    batchTesting = false;
    syncBatchButton();
    return;
  }
  const members = state?.nodeMembers || [];
  const q = nodeSearch.toLocaleLowerCase();
  const targets = members.filter(n => n.toLocaleLowerCase().includes(q));
  if (!targets.length) return;

  batchTesting = true;
  const myRun = ++batchRunId;
  batchDone = 0;
  batchTotal = targets.length;
  syncBatchButton();

  let cursor = 0;
  const concurrency = Math.min(8, targets.length);
  const worker = async () => {
    while (myRun === batchRunId && overlay === 'nodes') {
      const idx = cursor++;
      if (idx >= targets.length) break;
      const name = targets[idx];
      await testSingleNode(name, { silentError: true });
      if (myRun === batchRunId) {
        batchDone++;
        syncBatchButton();
      }
    }
  };
  await Promise.all(Array.from({ length: concurrency }, worker));
  if (myRun === batchRunId) {
    batchTesting = false;
    syncBatchButton();
  }
}

function renderNodeSheet() {
  const members = state.nodeMembers || [];
  const selected = state.activeNode || '';
  const pending = state.nodePending || '';

  let body;
  if (!members.length) {
    body = `<div class="sheet-empty">${esc(state.nodeError || state.channelDetail || '暂无可用节点，请确认 Clash Verge 已运行')}</div>`;
  } else {
    const items = members.map(n => {
      const cur = n === selected;
      const pen = n === pending;
      const st = delayButtonState(n);
      return `<div class="node-entry" data-filter-node="${esc(n)}" ${n.toLocaleLowerCase().includes(nodeSearch.toLocaleLowerCase()) ? '' : 'hidden'}><button class="node-row ${cur ? 'current' : ''} ${pen ? 'pending' : ''}" data-node="${esc(n)}">
        <span class="node-mark"></span>
        <span class="node-name">${esc(n)}</span>
        ${cur ? '<span class="node-badge">当前</span>' : (pen ? '<span class="node-badge pending">待应用</span>' : '')}
      </button><button class="node-delay ${st.cls}" data-test-node="${esc(n)}" ${st.disabled ? 'disabled' : ''} title="测试该节点延迟（支持并发）">${esc(st.label)}</button></div>`;
    }).join('');
    body = `<div class="node-scroll">${items}</div><div class="sheet-note">支持并发单个测速与全部测速，结果仅供参考。</div>
      ${state.nodeError ? `<div class="warn-line bad">${esc(state.nodeError)}</div>` : ''}
      <div class="sheet-actions">
        <button class="btn" data-act="close-overlay">取消</button>
        <button class="btn primary" data-act="apply-node" ${pending && (pending !== selected || !state.channelReady) && busy !== 'node' ? '' : 'disabled'}>${busy === 'node' ? '正在切换…' : '应用节点'}</button>
      </div>`;
  }
  const batchBtn = members.length
    ? `<button class="link-btn batch-test-btn ${batchTesting ? 'active' : ''}" data-act="test-all-nodes">${batchTesting ? `停止 (${batchDone}/${batchTotal})` : '全部测速'}</button>`
    : '';
  app.insertAdjacentHTML('beforeend', `<div class="sheet-mask"><div class="sheet">
    <div class="sheet-head"><span>节点选择</span><div class="sheet-head-actions">${batchBtn}<button class="window-close" data-act="close-overlay">×</button></div></div>
    <input id="nodeSearch" class="search-input" placeholder="搜索节点" value="${esc(nodeSearch)}"/>
    ${body}
  </div></div>`);
}

function renderEgressSheet() {
  const e = state.egress;
  const rows = [
    ['IP', e.ip || '未知'],
    ['地区', regionName(e.region) || '未知'],
    ['城市', cityName(e.city) || '未知'],
    ['运营商', e.org || '未知'],
    ['ASN', e.asn || '未知'],
    ['网络类型', e.netType || '未知'],
    ['数据来源', e.source || '—'],
    ['检测时间', e.checkedAt || '—'],
  ].map(([k, v]) => `<div class="kv"><span class="k">${k}</span><span class="v">${esc(v)}</span></div>`).join('');

  const stale = e.stale ? '<div class="warn-line">以下是上次成功结果，当前数据已过期。</div>' : '';
  const err = e.error ? `<div class="warn-line">${esc(e.error)}</div>` : '';
  const verify = e.verifyError ? `<div class="warn-line bad">出口通道验证失败：${esc(e.verifyError)}</div>` : '';
  const status = ({ checking: '正在检测', success: '检测成功', failed: '检测失败', stale: '数据过期' })[e.status] || '尚未检测';

  app.insertAdjacentHTML('beforeend', `<div class="sheet-mask"><div class="sheet">
    <div class="sheet-head"><span>出口详情</span><button class="window-close" data-act="close-overlay">×</button></div>
    <div class="sheet-note">${status}</div>${stale}${err}${verify}
    <div class="kv-list">${rows}</div>
    <div class="sheet-actions">
      <button class="btn" data-act="copy-ip">复制 IP</button>
      <button class="btn primary" data-act="refresh-egress">刷新</button>
    </div>
  </div></div>`);
}

function renderConnectSheet() {
  const manual = state.connectMode === 'manual';
  app.insertAdjacentHTML('beforeend', `<div class="sheet-mask"><div class="sheet">
    <div class="sheet-head"><span>Clash 连接方式</span><button class="window-close" data-act="close-overlay">×</button></div>
    <div class="seg">
      <button class="seg-btn ${manual ? '' : 'on'}" data-mode="auto">自动识别</button>
      <button class="seg-btn ${manual ? 'on' : ''}" data-mode="manual">手动配置</button>
    </div>
    ${manual ? `
      <div class="field"><label>控制地址</label><input id="ctrlAddr" placeholder="127.0.0.1:9090" value="${esc(state.controllerAddr || '')}"/></div>
      <div class="field"><label>控制密钥（可选）</label><input id="ctrlSecret" type="password" placeholder="留空保留当前密钥"/></div>
      <div class="sheet-note">仅在自动识别失败时填写控制接口地址（与代理监听端口不同）。</div>
    ` : `<div class="sheet-note">自动识别本机 Clash Verge 运行配置与代理端口。</div>`}
    <div class="sheet-actions">
      <button class="btn" data-act="close-overlay">取消</button>
      <button class="btn primary" data-act="save-connect">保存</button>
    </div>
  </div></div>`);
}

function renderConfirmRemoveSheet() {
  const name = pendingRemove;
  app.insertAdjacentHTML('beforeend', `<div class="sheet-mask"><div class="sheet confirm-sheet">
    <div class="sheet-head"><span>移除应用</span><button class="window-close" data-act="close-overlay">×</button></div>
    <div class="sheet-body">确定移除「${esc(name)}」吗？</div>
    <div class="sheet-note">移除将立即解除代理管控，不会关闭或卸载该应用。</div>
    <div class="sheet-actions">
      <button class="btn" data-act="close-overlay">取消</button>
      <button class="btn danger" data-act="confirm-remove">移除</button>
    </div>
  </div></div>`);
}

// ---- add ----

function appKey(a) { return (a.packageFamily || a.exePath || '').toLowerCase(); }

function renderAdd() {
  const added = new Set((state.apps || []).map(appKey));
  const items = discovered.filter(d => (d.name + ' ' + d.exePath).toLowerCase().includes(appSearch.toLowerCase()));
  const rows = items.map(d => {
    const key = appKey(d), exists = added.has(key), checked = selectedApps.has(key);
    return `<label class="pick-row compact ${checked ? 'selected' : ''}">
      <span class="pick-icon">${d.icon ? `<img src="${esc(d.icon)}" alt=""/>` : esc((d.name || '?').charAt(0))}</span>
      <span class="pick-main"><span class="pick-name">${esc(d.name || '未知应用')}</span><span class="pick-path" title="${esc(d.exePath)}">${esc(d.exePath)}</span></span>
      ${exists ? '<span class="added-tag">已添加</span>' : `<input type="checkbox" data-app-key="${esc(key)}" ${checked ? 'checked' : ''}/>`}
    </label>`;
  }).join('');
  app.innerHTML = `<div class="view active add-view drop-zone">
    <div class="page-head"><button class="back" data-act="back">←</button><span>添加应用</span><button class="window-close" data-act="hide">×</button></div>
    <input id="appSearch" class="search-input" placeholder="搜索应用" value="${esc(appSearch)}"/>
    <div class="pick-list compact-list">${rows || '<div class="sheet-empty">没有匹配的应用，可手动选择或直接拖入 .exe / .lnk</div>'}</div>
    <button class="btn" data-act="pick">手动选择程序（.exe / .lnk）</button>
    ${state.lastError ? `<div class="err-bar">${esc(state.lastError)}</div>` : ''}
    <div class="sheet-actions"><button class="btn" data-act="back">取消</button><button class="btn primary" data-act="confirm-add" ${selectedApps.size && busy !== 'add' ? '' : 'disabled'}>${busy === 'add' ? '添加中…' : `添加所选应用（${selectedApps.size}）`}</button></div>
  </div>`;
}

// ---- settings ----

function renderSettings() {
  app.innerHTML = `<div class="view active settings-view">
    <div class="page-head"><button class="back" data-act="back">←</button><span>设置</span><button class="window-close" data-act="hide">×</button></div>
    <div class="settings-body">
      <div class="card tight"><div class="card-title">节点来源与代理核心</div>
        <div class="row-btn"><span>Clash：${state.clashConnected ? `已连接（端口 ${state.clashPort || '-'}）` : '未连接'}</span><button class="btn small" data-act="refresh-nodes">重新连接并刷新节点</button></div>
        <div class="field"><label>Clash 连接方式</label><select id="settingsMode"><option value="auto" ${state.connectMode !== 'manual' ? 'selected' : ''}>自动发现</option><option value="manual" ${state.connectMode === 'manual' ? 'selected' : ''}>手动配置</option></select></div>
        <div id="manualClash" ${state.connectMode === 'manual' ? '' : 'hidden'}><div class="field"><label>控制地址</label><input id="settingsAddr" value="${esc(state.controllerAddr || '')}" placeholder="127.0.0.1:9090"/></div><div class="field"><label>控制密钥</label><input id="settingsSecret" type="password" placeholder="留空保留已有密钥"/></div></div>
        <details ${state.corePath ? 'open' : ''}><summary>手动设置 Mihomo 核心路径</summary><div class="field"><input id="settingsCore" value="${esc(state.corePath || '')}" placeholder="留空为自动发现"/></div></details>
        <div class="sheet-note">核心路径变更将在下次启动核心时生效。</div>
      </div>
      <div class="card tight"><div class="card-title">出口检测</div><div class="field"><label>检测服务</label><select id="settingsService">${[['auto', '自动选择'], ['ipinfo.io', 'IPinfo'], ['1.1.1.1', 'Cloudflare'], ['ifconfig.me', 'ifconfig.me'], ['icanhazip.com', 'icanhazip.com']].map(([v, n]) => `<option value="${v}" ${(state.egressService || 'auto') === v ? 'selected' : ''}>${n}</option>`).join('')}</select></div><div class="sheet-note">切换节点后自动检测；修改服务在下次检测时生效。</div></div>
      <div class="card tight"><div class="card-title">诊断与关于</div><div class="row-btn"><span>运行日志</span><button class="btn small" data-act="open-logs">打开日志目录</button></div><div class="row-btn"><span>版本</span><span>${esc(state.version || '1.0.0')}</span></div><div class="row-btn"><span>自动更新</span><span id="update-status">${esc(state.updateStatus || "启动时检查")}</span></div><div class="row-btn"><span>开源项目</span><button class="link-btn" data-act="open-github">GitHub</button></div><div class="sheet-note">需要 Windows WebView2 运行时。透明代理复用 ProxyBridge (MIT) 与 WinDivert (LGPLv3)，独立核心复用本机 Mihomo (GPLv3)。</div></div>
      ${state.lastError ? `<div class="err-bar">${esc(state.lastError)}</div>` : ''}
    </div><button class="btn primary" data-act="save-settings">保存设置</button></div>`;
}

// ---- events ----

function bindEvents() {
  app.querySelectorAll('[data-act]').forEach(el => {
    el.addEventListener('click', async ev => {
      const act = el.dataset.act;
      if (ev) ev.stopPropagation();
      switch (act) {
        case 'hide': WindowHide(); break;
        case 'back': await ClearError(); state = await GetState(); view = 'main'; overlay = ''; render(); break;
        case 'settings': await ClearError(); state = await GetState(); view = 'settings'; render(); break;
        case 'add':
          await ClearError();
          view = 'add';
          selectedApps = new Set(); appSearch = '';
          discovered = await DiscoveredApps() || [];
          render();
          break;
        case 'quit': await doQuit(); break;
        case 'enable-proxy': await doEnableProxy(); break;
        case 'refresh-egress':
          busy = 'egress'; render();
          state = await RefreshEgress();
          busy = ''; render();
          break;
        case 'toggle-channel':
          if (busy) break;
          busy = 'channel'; render();
          try {
            const wasReady = !!state.channelReady;
            state = wasReady ? await DisconnectChannel() : await ConnectChannel();
            if (state.channelReady) {
              const needsAuth = (state.apps || []).some(a => a.enabled) && !state.proxyActive;
              toast(needsAuth ? '通道已连接，需管理员权限以接管应用' : '专用通道已连接');
            } else {
              toast('专用通道已断开');
            }
          } catch (e) {
            state = await GetState();
            state.lastError = String(e && e.message ? e.message : e);
          }
          busy = ''; render(); break;
        case 'open-nodes': nodeSearch = ''; nodeScroll = null; overlay = 'nodes'; state = await GetNodeGroup(); render(); break;
        case 'test-all-nodes': toggleBatchTest(); break;
        case 'open-egress': overlay = 'egress'; render(); break;
        case 'open-connect': overlay = 'connect'; render(); break;
        case 'close-overlay': batchRunId++; batchTesting = false; overlay = ''; pendingRemove = ''; render(); break;
        case 'confirm-remove': await doConfirmRemove(); break;
        case 'apply-node': await doApplyNode(); break;
        case 'pick': await doPick(); break;
        case 'confirm-add': await doAdd(); break;
        case 'open-logs': await OpenLogDir(); break;
        case 'refresh-nodes': state = await GetNodeGroup(); state.lastError = state.nodeError || '节点列表已刷新'; render(); break;
        case 'save-settings': await doSaveSettings(); break;
        case 'open-github': window.open('https://github.com/yijin840/ProcCage', '_blank'); break;
        case 'copy-ip': await doCopyIP(); break;
        case 'save-connect': await doSaveConnect(); break;
      }
    });
  });

  app.querySelectorAll('[data-mode]').forEach(el => {
    el.addEventListener('click', () => {
      state.connectMode = el.dataset.mode;
      render();
    });
  });

  app.querySelectorAll('[data-toggle-app]').forEach(el => {
    el.addEventListener('change', async () => {
      const name = el.dataset.toggleApp;
      const enabled = el.checked;
      busy = `toggle:${name}`; render();
      try {
        state = await ToggleApp(name, enabled);
        if (!state.lastError) toast(enabled ? `已启用「${name}」代理` : `已停用「${name}」代理`);
      } catch (e) {
        state = await GetState();
        state.lastError = String(e && e.message ? e.message : e);
      }
      busy = ''; render();
    });
  });

  app.querySelectorAll('[data-remove-app]').forEach(el => {
    el.addEventListener('click', ev => {
      ev.stopPropagation();
      pendingRemove = el.dataset.removeApp || '';
      if (!pendingRemove) return;
      overlay = 'confirm-remove';
      render();
    });
  });

  app.querySelectorAll('[data-node]').forEach(el => {
    el.addEventListener('click', async () => {
      state = await SelectNode(el.dataset.node);
      render();
    });
  });

  app.querySelectorAll('[data-test-node]').forEach(el => {
    el.addEventListener('click', () => {
      testSingleNode(el.dataset.testNode);
    });
  });

  const ns = document.getElementById('nodeSearch');
  if (ns) ns.addEventListener('input', () => {
    nodeSearch = ns.value;
    document.querySelectorAll('[data-filter-node]').forEach(row => {
      row.hidden = !row.dataset.filterNode.toLocaleLowerCase().includes(nodeSearch.toLocaleLowerCase());
    });
  });

  const as = document.getElementById('appSearch');
  if (as) as.addEventListener('input', () => {
    appSearch = as.value; const pos = as.selectionStart; render();
    const input = document.getElementById('appSearch'); input.focus(); input.setSelectionRange(pos, pos);
  });

  app.querySelectorAll('[data-app-key]').forEach(el => el.addEventListener('change', () => {
    if (el.checked) selectedApps.add(el.dataset.appKey); else selectedApps.delete(el.dataset.appKey);
    render();
  }));

  const sm = document.getElementById('settingsMode');
  if (sm) sm.addEventListener('change', () => { document.getElementById('manualClash').hidden = sm.value !== 'manual'; });
}

async function doConfirmRemove() {
  const name = pendingRemove;
  overlay = '';
  pendingRemove = '';
  if (!name) { render(); return; }
  try {
    state = await RemoveApp(name);
    if (!state.lastError) toast(`已移除「${name}」`);
  } catch (e) {
    state = await GetState();
    state.lastError = String(e && e.message ? e.message : e);
  }
  render();
}

async function doEnableProxy() {
  if (busy) return;
  busy = 'auth'; render();
  try {
    state = await EnableTransparentProxy();
    if (state.proxyActive) toast('已授权生效');
  } catch (e) {
    state = await GetState();
    state.lastError = String(e && e.message ? e.message : e);
  }
  busy = ''; render();
}

async function doApplyNode() {
  if (busy) return;
  busy = 'node'; render();
  try {
    state = await ApplyNode();
    if (state && state.nodeError) {
      return;
    }
    batchRunId++; batchTesting = false;
    overlay = ''; nodeScroll = null;
    toast('已切换节点，正在检测出口');
  } catch (e) {
    const errText = String(e && e.message ? e.message : e);
    try { state = await GetState(); } catch (_) {}
    if (state) state.nodeError = errText;
  } finally {
    busy = '';
    render();
  }
}

async function doPick() {
  try {
    const p = await PickExe();
    if (!p) return;
    const item = { exePath: p, name: p.split(/[\\/]/).pop().replace(/\.(exe|lnk)$/i, '') };
    if (!discovered.some(d => d.exePath.toLowerCase() === p.toLowerCase())) discovered.push(item);
    selectedApps.add(appKey(item)); appSearch = '';
    render();
  } catch (e) { state.lastError = String(e); render(); }
}

async function doAdd() {
  if (!selectedApps.size || busy) return;
  busy = 'add'; render();
  for (const item of discovered.filter(d => selectedApps.has(appKey(d)))) {
    state = await AddApp(item.name, item.exePath, true);
    if (state.lastError) { busy = ''; render(); return; }
  }
  busy = ''; view = 'main'; toast('已添加应用'); render();
}

async function doQuit() {
  try {
    await Quit();
  } catch (e) {
    const reason = String(e && e.message ? e.message : e);
    state = await GetState();
    state.lastError = reason;
    render();
  }
}

async function doCopyIP() {
  if (!state.egress.ip) return;
  try { await navigator.clipboard.writeText(state.egress.ip); } catch (_) {}
  overlay = ''; render();
}

async function doSaveConnect() {
  const mode = state.connectMode;
  const patch = { connect_mode: mode };
  if (mode === 'manual') {
    const ca = document.getElementById('ctrlAddr');
    const cs = document.getElementById('ctrlSecret');
    if (ca) patch.controller_addr = ca.value.trim();
    if (cs && cs.value) patch.controller_secret = cs.value;
  }
  state = await SetConfig(patch);
  overlay = ''; render();
}

async function doSaveSettings() {
  const patch = {
    connect_mode: document.getElementById('settingsMode').value,
    controller_addr: document.getElementById('settingsAddr').value.trim(),
    core_path: document.getElementById('settingsCore').value.trim(),
    egress_service: document.getElementById('settingsService').value,
  };
  const secret = document.getElementById('settingsSecret').value;
  if (secret) patch.controller_secret = secret;
  await ClearError(); state = await SetConfig(patch);
  if (!state.lastError) { state = await GetNodeGroup(); state.lastError = state.nodeError || ''; }
  if (!state.lastError) { view = 'main'; toast('设置已保存'); }
  render();
}

async function init() {
  try {
    state = await GetState();
  } catch (e) {
    state = { guard: 'error', guardText: '状态异常', apps: [], egress: {}, nodeMembers: [] };
    state.lastError = String(e);
  }
  EventsOn('update-status', msg => {
    const label = document.getElementById('update-status');
    if (label) label.textContent = msg;
    if (msg.includes('已就绪') || msg.startsWith('已更新至')) toast(msg);
  });
  EventsOn('state', s => {
    const activeTag = document.activeElement && document.activeElement.tagName;
    const unchanged = JSON.stringify(state) === JSON.stringify(s);
    state = s;
    if (unchanged) return;
    if (activeTag === 'INPUT') return;
    if (overlay || view === 'add' || view === 'settings') return;
    render();
  });
  EventsOn('navigate', v => { view = v; render(); });
  if (window.runtime && typeof window.runtime.ResolveFilePaths === 'function') {
    const origResolve = window.runtime.ResolveFilePaths;
    window.runtime.ResolveFilePaths = (x, y, files) => {
      const clean = Array.from(files || []).filter(Boolean);
      if (!clean.length) return;
      return origResolve(Math.round(Number(x) || 0), Math.round(Number(y) || 0), clean);
    };
  }
  OnFileDrop(async (_x, _y, rawPaths) => {
    const paths = (rawPaths || []).map(p => String(p || '').trim()).filter(Boolean);
    if (!paths.length) return;
    if (overlay || (view !== 'main' && view !== 'add')) return;
    if (busy) return;
    busy = 'drop'; render();
    try {
      const res = await AddDroppedPaths(paths);
      if (res && res.state) state = res.state;
      if (res && res.added > 0 && view === 'add') view = 'main';
      if (res && res.message) toast(res.message);
    } catch (e) {
      state = await GetState();
      state.lastError = String(e && e.message ? e.message : e);
    }
    busy = ''; render();
  }, true);
  render();
}

init();
