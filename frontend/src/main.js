import './style.css';
import mark from './assets/mark.svg';
import {
  GetState, RefreshEgress, GetNodeGroup, SelectNode, ApplyNode, AddApp,
  ScanPreview, RemoveApp, SetConfig, OpenConfigDir, OpenLogDir, Quit,
  LaunchApp, StopApp, ToggleApp, ConnectChannel, DisconnectChannel, TestNodeDelay, DiscoveredApps, InspectResiduals, CleanResiduals, PickExe, ClearError, ForceQuit, ExtensionScript, FocusApp
} from '../wailsjs/go/main/App';
import { EventsOn, WindowHide } from '../wailsjs/runtime/runtime';

const app = document.getElementById('app');

// The backend is the only source of truth. This object caches the last event;
// it is never a place to invent a state.
let state = null;
let view = 'main';
let overlay = '';
let busy = '';
let addDraft = { exePath: '', name: '', scanDir: true, procs: [], icon: '' };
let residual = null;
let discovered = [];
let nodeSearch = '';
let nodeScroll = null;
let nodeDelays = new Map();
let testingNode = '';
let appSearch = '';
let selectedApps = new Set();
let notice = '';
let noticeTimer;
function toast(message) {
  notice = message;
  clearTimeout(noticeTimer);
  noticeTimer = setTimeout(() => { notice = ''; if (!overlay && view === 'main') render(); }, 2800);
}

// Fallback tile when an executable has no extractable icon. The backend returns
// an empty icon string rather than a placeholder image, so the drawn default is
// visibly a default and not a failed asset load.
function iconTile(a) {
  if (a.icon) return `<img class="app-icon-img" src="${a.icon}" alt="" draggable="false"/>`;
  const ch = (a.name || '?').trim().charAt(0).toUpperCase() || '?';
  return `<span class="app-icon-fallback">${esc(ch)}</span>`;
}

function esc(s) {
  return String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

// guardClass maps the backend guard state to a colour. Reading it from state
// means the footer cannot show green while the backend reports a failure.
function guardClass(g) {
  if (g === 'active') return 'ok';
  if (g === 'blocking') return 'warn';
  return 'bad';
}

function guardLabel(g) {
  if (g === 'active') return '通道已启动';
  return '通道未就绪';
}

function render() {
  if (!state) {
    app.innerHTML = '<div class="boot">正在检测…</div>';
    return;
  }
  const oldScroll = document.querySelector('.node-scroll');
  if (oldScroll) nodeScroll = oldScroll.scrollTop;
  document.querySelectorAll('.sheet-mask, .row-menu').forEach(m => m.remove());
  if (view === 'add') renderAdd();
  else if (view === 'settings') renderSettings();
  else renderMain();
  if (overlay === 'nodes') renderNodeSheet();
  else if (overlay === 'egress') renderEgressSheet();
  else if (overlay === 'connect') renderConnectSheet();
  bindEvents();
  const list = document.querySelector('.node-scroll');
  if (list) {
    if (nodeScroll !== null) list.scrollTop = nodeScroll;
    else list.querySelector('.current')?.scrollIntoView({block:'center'});
  }
}

// ---- main ----

// initialized is true once a dedicated entry exists. Before that the home screen
// is an initialization flow, not a normal dashboard: showing an "exit — unknown"
// card there would dress up an unconfigured channel as a working one.
function isInitialized() {
  return state.channelState !== 'no_entry' && state.channelState !== 'clash_down';
}

function renderMain() {
  const g = state.guard;
  const apps = state.apps || [];
  const ready = !!state.channelReady;
  const initMode = !isInitialized();

  const rows = apps.map(a => {
    // One primary action per row: open when already hosted, restart when
    // unmanaged or blocked, start when stopped. The action name comes from the
    // backend so the button can never claim something the backend would refuse.
    const label = '启动';
    // Interaction-level disable. Only actions that need the network channel are
    // gated: opening an already-running application does not, so disabling it
    // would be a lie about why. The backend still re-checks every launch.
    const needsChannel = a.action !== 'open';
    const blocked = !a.enabled || a.action === 'open' || a.action === 'restart' || (needsChannel && !ready) || busy === a.name;
    const title = a.action === 'open'
      ? '应用正在受管运行，点击置前窗口'
      : (!ready
        ? `通道未就绪：${state.launchBlockReason || '无法启动'}`
        : (a.action === 'restart' ? '重启并进入隔离' : '通过 ProcCage 启动'));
    const status = !a.enabled ? '未启用' : !state.nodeSelected ? '请先选择节点' : a.action === 'restart' ? '需重启生效' : a.action === 'open' ? (ready ? '已托管启动' : '通道不可用') : !ready ? '通道不可用' : '未运行';
    return `<div class="app-row">
      <div class="app-icon">${iconTile(a)}</div>
      <div class="app-main">
        <div class="app-name" title="${esc(a.exePath)}">${esc(a.name)} ${/^(Antigravity|Codex)$/i.test(a.name) ? '' : '<span class="experimental">实验性</span>'}</div>
        <div class="app-state ${esc(a.state)}">${esc(status)}</div>
      </div>
      ${a.action === 'start' && a.enabled ? `<button class="row-action start" data-run="${esc(a.name)}" data-action="start" ${blocked ? 'disabled' : ''} title="${esc(title)}">${busy === a.name ? '…' : label}</button>` : ''}
      <button class="row-more" data-menu="${esc(a.name)}" aria-label="更多">···</button>
    </div>`;
  }).join('');

  // Issues are rendered as an ordered list. The first is the headline and the
  // rest follow as secondary lines, so two simultaneous problems are both named
  // instead of one overwriting the other.
  const issues = state.issues || [];
  const issueBlock = issues.length
    ? `<div class="status-card ${guardClass(g)}">
         <div class="status-line"><span class="status-dot"></span><span class="status-text">${esc(issues[0].title)}</span></div>
         <div class="status-sub">${esc(issues[0].detail || '')}</div>
         ${issues.length > 1 ? `<ul class="issue-list">${issues.slice(1).map(i => `<li>${esc(i.title)}：${esc(i.detail || '')}</li>`).join('')}</ul>` : ''}
       </div>`
    : `<div class="status-card ${guardClass(g)}">
         <div class="status-line"><span class="status-dot"></span><span class="status-text">${esc(state.guardText)}</span></div>
         <div class="status-sub">${esc(state.channelDetail || '')}</div>
       </div>`;

  // Not configured yet: one initialization card carries the script copy, the
  // merge/refresh/restore steps and the connection settings. The node picker is
  // deliberately not offered here: there is nothing to pick from.
  const initCard = `<div class="init-card">
    <div class="init-head"><span class="init-badge">初始化</span><span class="init-title">配置专用通道</span></div>
    <div class="init-body">ProcCage 使用独立的专用入口，与你的日常 7897 端口完全隔离。需要先在 Clash Verge 里启用扩展脚本。</div>
    <div class="init-actions">
      <button class="btn primary" data-act="copy-script">一键复制脚本</button>
      <button class="btn" data-act="open-connect">连接设置</button>
    </div>
    <details class="fold" open>
      <summary>合并 / 生效 / 恢复说明</summary>
      <div class="steps">
        <div class="step"><b>合并</b>：Clash Verge → 设置 → 全局扩展脚本，把 ProcCage 片段加入你已有的脚本，保留原有内容。</div>
        <div class="step"><b>生效</b>：保存后到「订阅」刷新或重新应用，使 <code>ProcCage-Node</code> 组与 <code>7898</code> 端口建立。</div>
        <div class="step"><b>恢复</b>：只删除 ProcCage 片段并再次刷新；也可运行发行目录的 <code>recover-proccage.cmd</code>。</div>
      </div>
    </details>
  </div>`;

  // Normal operation: node and exit share one card, because they describe the
  // same thing (which channel is in use and where it exits).
  const channelCard = `<div class="channel-card">
    <div class="ch-head">
      <span class="ch-title">专用通道</span>
      <span class="ch-port">${state.nodeSelected ? (ready ? '已连接' : state.channelStopped ? '已断开' : '不可用') : ''}</span>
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
      <div class="ch-meta">${state.nodeSelected ? esc(egressLine(state.egress)) : ''}</div>
      ${state.egress.changed && state.egress.status === 'success' ? '<div class="ch-meta egress-changed">出口已变化</div>' : ''}
      ${state.egress.checkedAt ? `<div class="ch-meta">${esc(state.egress.source)} · ${esc(state.egress.checkedAt)}</div>` : ''}
    </div>
    ${state.nodeSelected ? `<button class="btn channel-action" data-act="toggle-channel" ${busy === 'channel' ? 'disabled' : ''}>${busy === 'channel' ? '处理中…' : ready ? '断开通道' : '连接通道'}</button>` : ''}
  </div>`;

  app.innerHTML = `
    <div class="view active">
      <div class="header">
        <div class="brand"><img class="brand-mark" src="${mark}" alt=""/><span>ProcCage</span></div>
        <div class="header-actions">
          <span class="clash-pill ${state.clashConnected ? 'on' : 'off'}">Clash ${state.clashConnected ? '已连接' : '未连接'}</span>
          <button class="window-close settings-icon" data-act="settings" title="设置">⚙</button>
          <button class="window-close" data-act="hide" title="隐藏到托盘">×</button>
        </div>
      </div>

      ${g === 'active' || state.channelStopped || (state.clashConnected && !state.nodeSelected) ? '' : issueBlock}
      ${channelCard}

      <div class="list-card">
        <div class="list-head">
          <span>应用列表</span>
          <button class="link-btn" data-act="add">+ 添加应用</button>
        </div>
        <div class="list-body">
          ${rows || '<div class="empty">还没有添加应用</div>'}
        </div>
      </div>

      ${state.migrationNote ? `<div class="note-bar">${esc(state.migrationNote)}</div>` : ''}
      ${state.guardErrorText ? `<div class="err-bar">${esc(state.guardErrorText)}</div>` : ''}
      ${state.lastError ? `<div class="err-bar">${esc(state.lastError)}</div>` : ''}
      <div class="footer-note">仅检测专用通道出口，断开保留窗口与登录状态</div>
      ${notice ? `<div class="toast">${esc(notice)}</div>` : ''}
    </div>`;
}

function regionName(code) {
  if (!code) return '';
  try { return new Intl.DisplayNames(['zh-CN'], {type:'region'}).of(code) || code; } catch { return code; }
}
function cityName(city) {
  return ({'Los Angeles':'洛杉矶','Tokyo':'东京','Singapore':'新加坡','Hong Kong':'香港','New York':'纽约','San Jose':'圣何塞','Seattle':'西雅图','London':'伦敦','Frankfurt':'法兰克福'})[city] || city;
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
  if (!parts.length) return e.error || (e.checkedAt ? `${e.source} · ${e.checkedAt}` : '');
  return parts.join(' · ');
}

// ---- overlays ----

function renderNodeSheet() {
  const members = state.nodeMembers || [];
  const selected = state.activeNode || '';
  const pending = state.nodePending || '';

  let body;
  if (!members.length) {
    // Only the missing-script case offers the script guidance. A missing node
    // selection must not send the user back to reinstall what already works.
    body = `<div class="sheet-empty">${esc(state.nodeError || state.channelDetail || '暂无可用节点')}</div>`;
    if (state.needsScript) {
      body += `<div class="sheet-actions">
        <button class="btn" data-act="copy-script">一键复制脚本</button>
        <button class="btn primary" data-act="open-connect">连接设置</button>
      </div>
      <div class="steps">
        <div class="step"><b>合并</b>：在 Clash Verge → 设置 → 全局扩展脚本中，把 ProcCage 片段加入你已有的脚本，保留原有内容。</div>
        <div class="step"><b>生效</b>：保存后到「订阅」对当前订阅刷新或重新应用，使 <code>ProcCage-Node</code> 组与 <code>7898</code> 端口建立。</div>
        <div class="step"><b>恢复</b>：若要移除，只删除 ProcCage 片段并再次刷新；也可运行发行目录中的 <code>recover-proccage.cmd</code>。</div>
      </div>`;
    }
  } else {
    const items = members.map(n => {
      const cur = n === selected;
      const pen = n === pending;
      const result = nodeDelays.get(n);
      const label = testingNode === n ? '测速中…' : result === undefined ? '测速' : typeof result === 'number' ? `${result} ms` : '失败 · 重试';
      return `<div class="node-entry" data-filter-node="${esc(n)}" ${n.toLocaleLowerCase().includes(nodeSearch.toLocaleLowerCase()) ? '' : 'hidden'}><button class="node-row ${cur ? 'current' : ''} ${pen ? 'pending' : ''}" data-node="${esc(n)}">
        <span class="node-mark"></span>
        <span class="node-name">${esc(n)}</span>
        ${cur ? '<span class="node-badge">当前</span>' : (pen ? '<span class="node-badge pending">待应用</span>' : '')}
      </button><button class="node-delay ${result === 'error' ? 'failed' : ''}" data-test-node="${esc(n)}" ${testingNode ? 'disabled' : ''} title="测试该节点到检测服务的延迟">${esc(label)}</button></div>`;
    }).join('');
    body = `<div class="node-scroll">${items}</div><div class="sheet-note">手动测速显示连接延迟，结果仅供参考。</div>
      ${state.nodeError ? `<div class="warn-line bad">${esc(state.nodeError)}</div>` : ''}
      <div class="sheet-actions">
        <button class="btn" data-act="close-overlay">取消</button>
        <button class="btn primary" data-act="apply-node" ${pending && (pending !== selected || !state.channelReady) && busy !== 'node' ? '' : 'disabled'}>${busy === 'node' ? '正在切换…' : '应用节点'}</button>
      </div>`;
  }
  app.insertAdjacentHTML('beforeend', `<div class="sheet-mask"><div class="sheet">
    <div class="sheet-head"><span>节点选择</span><button class="window-close" data-act="close-overlay">×</button></div>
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
  const status = ({checking:'正在检测', success:'检测成功', failed:'检测失败', stale:'数据过期'})[e.status] || '尚未检测';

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
      <div class="sheet-note">仅在自动识别失败时填写。控制接口无法自动发现时，填入本机循环地址。</div>
    ` : `<div class="sheet-note">自动识别本机 Clash 控制接口。</div>`}
    <div class="sheet-actions">
      <button class="btn" data-act="close-overlay">取消</button>
      <button class="btn primary" data-act="save-connect">保存</button>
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
  app.innerHTML = `<div class="view active add-view">
    <div class="page-head"><button class="back" data-act="back">←</button><span>添加应用</span><button class="window-close" data-act="hide">×</button></div>
    <input id="appSearch" class="search-input" placeholder="搜索应用" value="${esc(appSearch)}"/>
    <div class="pick-list compact-list">${rows || '<div class="sheet-empty">没有匹配的应用，可手动选择 EXE</div>'}</div>
    <button class="btn" data-act="pick">手动选择 EXE</button>
    <div class="sheet-actions"><button class="btn" data-act="back">取消</button><button class="btn primary" data-act="confirm-add" ${selectedApps.size ? '' : 'disabled'}>添加所选应用（${selectedApps.size}）</button></div>
  </div>`;
}

// ---- settings ----

function renderSettings() {
  app.innerHTML = `<div class="view active settings-view">
    <div class="page-head"><button class="back" data-act="back">←</button><span>设置</span><button class="window-close" data-act="hide">×</button></div>
    <div class="settings-body">
      <div class="card tight"><div class="card-title">节点来源与代理核心</div>
        <div class="row-btn"><span>Clash：${state.clashConnected ? '已连接' : '未连接'}</span><button class="btn small" data-act="refresh-nodes">重新连接并刷新节点</button></div>
        <div class="field"><label>Clash 连接方式</label><select id="settingsMode"><option value="auto" ${state.connectMode !== 'manual' ? 'selected' : ''}>自动发现</option><option value="manual" ${state.connectMode === 'manual' ? 'selected' : ''}>手动配置</option></select></div>
        <div id="manualClash" ${state.connectMode === 'manual' ? '' : 'hidden'}><div class="field"><label>控制地址</label><input id="settingsAddr" value="${esc(state.controllerAddr || '')}" placeholder="127.0.0.1:9090"/></div><div class="field"><label>控制密钥</label><input id="settingsSecret" type="password" placeholder="留空保留已有密钥"/></div></div>
        <details ${state.corePath ? 'open' : ''}><summary>手动设置 Mihomo 核心路径</summary><div class="field"><input id="settingsCore" value="${esc(state.corePath || '')}" placeholder="留空为自动发现"/></div></details>
        <div class="sheet-note">核心路径变更将在下次启动核心时生效。</div>
      </div>
      <div class="card tight"><div class="card-title">出口检测</div><div class="field"><label>检测服务</label><select id="settingsService">${[['auto','自动选择'],['ipinfo.io','IPinfo'],['1.1.1.1','Cloudflare'],['ifconfig.me','ifconfig.me'],['icanhazip.com','icanhazip.com']].map(([v,n])=>`<option value="${v}" ${(state.egressService || 'auto') === v ? 'selected' : ''}>${n}</option>`).join('')}</select></div><div class="sheet-note">切换节点后自动检测；修改服务在下次检测时生效。</div></div>
      <div class="card tight"><div class="card-title">诊断与关于</div><div class="row-btn"><span>运行日志</span><button class="btn small" data-act="open-logs">打开日志目录</button></div><div class="row-btn"><span>版本</span><span>${esc(state.version || '1.0.0')}</span></div><div class="row-btn"><span>开源项目</span><button class="link-btn" data-act="open-github">GitHub</button></div><div class="sheet-note">Wails 需要 Windows WebView2 运行时。复用的 Mihomo 遵循 GPLv3 许可。</div></div>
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
        // Leaving a page drops the transient error: it described what the user
        // tried there, and carrying it elsewhere reads as a new failure.
        case 'back': await ClearError(); state = await GetState(); view = 'main'; overlay = ''; render(); break;
        case 'settings': await ClearError(); state = await GetState(); view = 'settings'; residual = null; render(); break;
        case 'add':
          view = 'add';
          addDraft = { exePath: '', name: '', scanDir: true, procs: [] };
          selectedApps = new Set(); appSearch = '';
          discovered = await DiscoveredApps() || [];
          render();
          break;
        case 'quit': await doQuit(); break;
        case 'refresh-egress':
          busy = 'egress'; render();
          state = await RefreshEgress();
          busy = ''; render();
          break;
        case 'toggle-channel':
          if (busy) break;
          busy = 'channel'; render();
          try { state = state.channelReady ? await DisconnectChannel() : await ConnectChannel(); toast(state.channelReady ? '专用通道已连接' : '专用通道已断开'); }
          catch (e) { state = await GetState(); state.lastError = String(e && e.message ? e.message : e); }
          busy = ''; render(); break;
        case 'open-nodes': nodeSearch = ''; nodeScroll = null; overlay = 'nodes'; state = await GetNodeGroup(); render(); break;
        case 'open-egress': overlay = 'egress'; render(); break;
        case 'open-connect': overlay = 'connect'; render(); break;
        case 'close-overlay': overlay = ''; render(); break;
        case 'apply-node': await doApplyNode(); break;
        case 'pick': await doPick(); break;
        case 'confirm-add': await doAdd(); break;
        case 'open-dir': await OpenConfigDir(); break;
        case 'open-logs': await OpenLogDir(); break;
        case 'refresh-nodes': state = await GetNodeGroup(); state.lastError = state.nodeError || '节点列表已刷新'; render(); break;
        case 'save-settings': await doSaveSettings(); break;
        case 'open-github': window.open('https://github.com/yijin840/ProcCage', '_blank'); break;
        case 'inspect-residual': residual = await InspectResiduals(); render(); break;
        case 'cancel-residual': residual = null; render(); break;
        case 'do-clean': await doClean(); break;
        case 'copy-script': await doCopyScript(); break;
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

  app.querySelectorAll('[data-run]').forEach(el => {
    el.addEventListener('click', async () => {
      const name = el.dataset.run;
      if (!name || busy) return;
      busy = name; render();
      try {
        if (el.dataset.action === 'open') {
          // Already hosted and protected: bring the window forward. Restarting
          // would terminate the user's work and change nothing about protection.
          state = await FocusApp(name);
        } else if (el.dataset.action === 'restart') {
          // Unmanaged or blocked: close the hosted instance, then relaunch
          // through the gate. The backend refuses if a foreign instance is still
          // alive, and it never force-closes, so a refusal must surface.
          state = await StopApp(name);
          state = await LaunchApp(name);
        } else {
          state = await LaunchApp(name);
        }
      } catch (e) {
        state = await GetState();
        state.lastError = String(e && e.message ? e.message : e);
      }
      busy = ''; render();
    });
  });

  app.querySelectorAll('[data-toggle]').forEach(el => {
    el.addEventListener('click', async () => {
      state = await ToggleApp(el.dataset.toggle, el.dataset.enabled !== 'true');
      render();
    });
  });

  app.querySelectorAll('[data-menu]').forEach(el => {
    el.addEventListener('click', ev => {
      ev.stopPropagation();
      openRowMenu(el.dataset.menu, el);
    });
  });

  app.querySelectorAll('[data-node]').forEach(el => {
    el.addEventListener('click', async () => {
      state = await SelectNode(el.dataset.node);
      render();
    });
  });
  app.querySelectorAll('[data-test-node]').forEach(el => {
    el.addEventListener('click', async () => {
      if (testingNode) return;
      const name = el.dataset.testNode;
      testingNode = name; nodeDelays.delete(name); render();
      try { nodeDelays.set(name, await TestNodeDelay(name)); }
      catch (e) { nodeDelays.set(name, 'error'); state.nodeError = `${name}：${String(e && e.message ? e.message : e)}`; }
      testingNode = '';
      if (overlay === 'nodes') render();
    });
  });

  const ns = document.getElementById('nodeSearch');
  if (ns) ns.addEventListener('input', () => {
    nodeSearch = ns.value;
    document.querySelectorAll('[data-filter-node]').forEach(row => { row.hidden = !row.dataset.filterNode.toLocaleLowerCase().includes(nodeSearch.toLocaleLowerCase()); });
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

  app.querySelectorAll('[data-pick]').forEach(el => {
    el.addEventListener('click', async () => {
      addDraft.exePath = el.dataset.pick;
      addDraft.name = el.dataset.pickName;
      const hit = discovered.find(d => d.exePath === el.dataset.pick);
      addDraft.icon = hit && hit.icon ? hit.icon : '';
      addDraft.procs = await ScanPreview(addDraft.exePath, true) || [];
      render();
    });
  });

  const auto = document.getElementById('autoStart');
  if (auto) auto.addEventListener('change', async () => {
    state = await SetConfig({ silent_start: auto.checked });
    render();
  });
}

// openRowMenu is the "···" menu: stop and remove, nothing else.
function openRowMenu(name, anchor) {
  document.querySelectorAll('.row-menu').forEach(m => m.remove());
  const rect = anchor.getBoundingClientRect();
  const div = document.createElement('div');
  div.className = 'row-menu';
  div.style.top = `${rect.bottom + 4}px`;
  div.style.right = `${Math.max(10, window.innerWidth - rect.right)}px`;
  const item = (state.apps || []).find(a => a.name === name);
  div.innerHTML = `<button data-m="stop">${item?.enabled ? '停用代理' : '启用代理'}</button><button data-m="remove" class="danger">移除</button>`;
  document.body.appendChild(div);
  const close = () => div.remove();
  setTimeout(() => document.addEventListener('click', close, { once: true }), 0);
  div.querySelector('[data-m="stop"]').onclick = async ev => {
    ev.stopPropagation(); close();
    try {
      state = await ToggleApp(name, !item?.enabled);
    } catch (e) {
      // The backend refuses when the app did not close (it never force-kills),
      // so the reason has to reach the user instead of the click doing nothing.
      state = await GetState();
      state.lastError = String(e && e.message ? e.message : e);
    }
    render();
  };
  div.querySelector('[data-m="remove"]').onclick = async ev => {
    ev.stopPropagation(); close();
    // Removing drops the configuration and later its rules. A single click in a
    // popup menu is too easy to hit by accident, so it is confirmed.
    if (!window.confirm(`确定移除「${name}」吗？\n\n移除只删除托管配置，不会卸载该应用。`)) return;
    try {
      state = await RemoveApp(name);
    } catch (e) {
      state = await GetState();
      state.lastError = String(e && e.message ? e.message : e);
    }
    render();
  };
}

async function doApplyNode() {
  if (busy) return;
  busy = 'node'; render();
  try {
    state = await ApplyNode();
    overlay = ''; nodeScroll = null;
    toast('已切换节点，正在检测出口');
  } catch (e) {
    state = await GetState();
    state.nodeError = String(e && e.message ? e.message : e);
  }
  busy = ''; render();
}

async function doPick() {
  try {
    const p = await PickExe();
    if (!p) return;
    const item = {exePath:p, name:p.split(/[\\/]/).pop().replace(/\.exe$/i, '')};
    if (!discovered.some(d => d.exePath.toLowerCase() === p.toLowerCase())) discovered.push(item);
    selectedApps.add(appKey(item)); appSearch = '';
    render();
  } catch (e) { state.lastError = String(e); render(); }
}

async function doAdd() {
  if (!selectedApps.size) return;
  busy = 'add'; render();
  for (const item of discovered.filter(d => selectedApps.has(appKey(d)))) {
    state = await AddApp(item.name, item.exePath, false);
    if (state.lastError) { busy = ''; render(); return; }
  }
  busy = ''; view = 'main'; toast('已添加应用'); render();
}

// doQuit honours the backend refusal. When managed applications are still
// running the backend declines and keeps the guard rules, so the user is asked
// to confirm an explicit override rather than the app exiting silently.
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

async function doClean() {
  busy = 'clean'; render();
  try {
    state = await CleanResiduals();
  } catch (e) {
    state = await GetState();
    state.lastError = String(e && e.message ? e.message : e);
  }
  residual = null; busy = ''; render();
}

async function doCopyScript() {
  try {
    await navigator.clipboard.writeText(await ExtensionScript());
    state.lastError = '';
  } catch (_) { /* clipboard can be blocked; the steps below still apply */ }
  render();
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
    const np = document.getElementById('nodePort');
    const ca = document.getElementById('ctrlAddr');
    const cs = document.getElementById('ctrlSecret');
    if (np && parseInt(np.value, 10) > 0) patch.node_port = parseInt(np.value, 10);
    if (ca) patch.controller_addr = ca.value.trim();
    if (cs && cs.value) patch.controller_secret = cs.value;
  }
  state = await SetConfig(patch);
  overlay = ''; render();
}

async function doSaveSettings() {
  const patch = {connect_mode:document.getElementById('settingsMode').value,
    controller_addr:document.getElementById('settingsAddr').value.trim(),
    core_path:document.getElementById('settingsCore').value.trim(),
    egress_service:document.getElementById('settingsService').value};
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
    state = { guard: 'error', guardText: '保护状态异常', apps: [], egress: {}, nodeMembers: [] };
    state.lastError = String(e);
  }
  // The poll carries the whole view state. Rerendering on every event would
  // fight the user's typing, so an open input or a pending confirmation keeps
  // the current DOM until it is resolved.
  EventsOn('state', s => {
    const activeTag = document.activeElement && document.activeElement.tagName;
    const unchanged = JSON.stringify(state) === JSON.stringify(s);
    state = s;
    if (unchanged) return;
    if (activeTag === 'INPUT') return;
    if (overlay || view === 'add' || view === 'settings' || residual) return;
    render();
  });
  EventsOn('navigate', v => { view = v; render(); });
  render();
}

init();
