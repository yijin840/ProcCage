import './style.css';
import mark from './assets/mark.svg';
import {
  GetState, Refresh, RefreshEgress, GetNodeGroup, SelectNode, ToggleApp, AddApp, ScanPreview, RemoveApp,
  SetConfig, RelockIP, OpenConfigDir, Quit, ConfigPath, LaunchApp, StopApp, RunningApps
} from '../wailsjs/go/main/App';
import { PickExe } from '../wailsjs/go/main/App';
import { EventsOn, WindowHide } from '../wailsjs/runtime/runtime';

const app = document.getElementById('app');
let state = { mode: 'online', badge: '检测中', apps: [], clashPort: 7890 };
let view = 'main';
let nodeBusy = '';
// Names ProcCage is currently hosting. Kept separate from `state` because the
// backend reports it through its own call, and it changes on the process's
// schedule rather than the poll's.
let running = [];
let launchBusy = '';
let addDraft = { exePath: '', name: '', scanDir: true, procs: [] };

const ICONS = {
  'antigravity': ['A', 'icon-ag'], 'chatgpt': ['C', 'icon-cg'],
  'codex': ['X', 'icon-cx'], 'chrome': ['C', 'icon-ch']
};
function iconFor(name) {
  const k = Object.keys(ICONS).find(k => name.toLowerCase().includes(k));
  return k ? ICONS[k] : ['?', 'icon-default'];
}
function esc(s) {
  return String(s ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
}

function render() {
  if (view === 'main') renderMain();
  else if (view === 'add') renderAdd();
  else if (view === 'settings') renderSettings();
  bindEvents();
}

function renderMain() {
  const mode = state.mode || 'online';
  const cls = mode === 'online' ? '' : (mode === 'offline' ? 'off' : mode);
  const dotCls = !state.engineAlive ? 'off' : (mode === 'online' ? 'checking' : (mode === 'offline' ? 'off' : mode));
  const badgeCls = !state.engineAlive ? 'off' : (mode === 'online' ? 'checking' : (mode === 'offline' ? 'off' : mode));

  // The proxy/TUN hint and the "not yet accepted" notice used to be two full-width
  // banners that pushed the app list off screen. They are now one dim line inside
  // the status card, and the list keeps the vertical space.
  const netHint = (state.systemProxy || state.tun)
    ? `<span class="warn">请关闭 ${[state.systemProxy ? '系统代理' : '', state.tun ? 'TUN' : ''].filter(Boolean).join(' 和 ')}</span>`
    : `系统代理 ${state.systemProxy ? '开' : '关'} · TUN ${state.tun ? '开' : '关'}`;
  const verifyHint = state.engineAlive ? '保护已就绪' : '保护未就绪';
  const statusNote = `<div class="status-note">${netHint}<span class="sep">·</span><span>${verifyHint}</span></div>`;

  const statusCard = mode === 'drift'
    ? `<div class="status-card drift">
         <div class="status-top">
           <div class="status-left">
             <div class="main">出口已变更</div>
             <div class="sub">${esc(state.clashText || `Clash :${state.clashPort || 7890}`)}</div>
           </div>
           <div class="status-right">
             <div class="region warn">${esc(state.driftFrom)} → ${esc(state.driftTo)}</div>
           </div>
         </div>
         <div class="status-actions">
           <button class="btn-small primary" data-act="relock">重锁当前 IP</button>
           <button class="btn-small danger" data-act="keepblock">保持阻断</button>
         </div>
         ${statusNote}
       </div>`
    : `<div class="status-card ${cls}">
         <div class="status-top">
           <div class="status-left">
             <div class="main ${mode === 'offline' ? 'err' : ''}">${esc(mode === 'offline' ? (state.clashOK ? '出口检测失败' : 'Clash 未运行') : (state.clashText || `Clash :${state.clashPort || 7890}`))}</div>
           </div>
           <div class="status-right">
             <div class="region">${esc(state.region || '未锁定')}</div>
           </div>
         </div>
         ${statusNote}
       </div>`;

  const appRows = (state.apps || []).map(a => {
    const [letter, iconCls] = iconFor(a.name);
    const blocked = (mode === 'drift' || (mode === 'offline' && state.killSwitch)) && a.enabled && state.engineAlive;
    const swCls = blocked ? 'switch blocked' : (a.enabled ? 'switch on' : 'switch');
    const stateText = blocked ? '阻断中' : (a.enabled ? '' : '已关闭');
    const stateCls = blocked ? 'app-state blocked' : (a.enabled ? 'app-state' : 'app-state off');
    // The launch control only exists for an enabled app: starting a disabled
    // one would run it without guard rules, which is the opposite of the point.
    const isRunning = running.includes(a.name);
    const busy = launchBusy === a.name;
    const runBtn = a.enabled
      ? `<button class="run-app${isRunning ? ' running' : ''}" data-run="${esc(a.name)}" data-running="${isRunning}" ${busy ? 'disabled' : ''} title="${isRunning ? '停止该受管应用' : '通过 ProcCage 启动（先注入 Hook）'}">${busy ? '…' : (isRunning ? '停止' : '启动')}</button>`
      : '';
    return `<div class="app-row">
      <div class="app-icon ${iconCls}">${letter}</div>
      <div class="app-name" title="${esc(a.exe_path)}">${esc(a.name)}</div>
      ${stateText ? `<div class="${stateCls}">${stateText}</div>` : ''}
      ${runBtn}
      <div class="${swCls}" data-app="${esc(a.name)}" data-enabled="${a.enabled}" title="启用或停用该应用"></div>
      <button class="remove-app" data-remove="${esc(a.name)}" title="移除应用" aria-label="移除 ${esc(a.name)}">×</button>
    </div>`;
  }).join('');

  app.innerHTML = `
    <div class="view active">
      <div class="header">
        <div class="brand"><img class="brand-mark" src="${mark}" alt=""/><span>ProcCage</span><div class="dot ${dotCls}"></div></div>
        <div class="header-actions"><div class="badge ${badgeCls}">${esc(state.engineAlive ? (state.badge || '检测中') : '中继未就绪')}</div><button class="window-close" data-act="hide" aria-label="关闭窗口并隐藏到托盘" title="关闭窗口，隐藏到托盘">×</button></div>
      </div>
      ${statusCard}
      <div class="egress-card">
        <div class="egress-heading"><span class="egress-symbol">◈</span><span>代理出口</span><button class="refresh-egress" data-act="refresh-egress" aria-label="刷新出口信息" title="刷新出口信息">↻</button></div>
        <div class="egress-main">${esc(state.egressIP || '等待检测')}</div>
        <div class="egress-detail" title="${esc(state.egressOrg || '')}">${esc([state.egressRegion, state.egressCity].filter(Boolean).join(' · ') || '地区未知')}${state.egressOrg ? `<span class="egress-org"> · ${esc(state.egressOrg)}</span>` : ''}</div>
        <div class="egress-meta" title="${esc(state.egressError || '')}">${esc(state.egressError || (state.egressCheckedAt ? `${state.egressSource} · 更新于 ${state.egressCheckedAt}` : '通过 Clash 定时查询'))}</div>
      </div>
      <div class="app-list">
        <div class="app-rows">
          ${appRows || '<div class="empty-state">还没有添加应用<br><span>添加后可单独管理网络规则</span></div>'}
        </div>
        <div class="add-row" data-act="add">+ 添加应用</div>
      </div>
      <div class="footer">
        <div class="footer-label">防直连保护</div>
        <div class="switch ${state.killSwitch !== false ? 'on' : ''}" data-act="killswitch" title="上游不可用时阻断受管应用"></div>
        <div class="footer-spacer"></div>
        <div class="footer-actions">
          <button class="gear" data-act="settings" aria-label="设置" title="设置">⚙</button>
          <button class="exit-link" data-act="quit" title="彻底退出 ProcCage">退出</button>
        </div>
      </div>
      ${state.lastError ? `<details class="error-bar"><summary>运行异常 · 点击查看详情</summary><div>${esc(state.lastError)}</div></details>` : ''}
    </div>`;
}

function renderAdd() {
  const [letter, iconCls] = iconFor(addDraft.name || 'app');
  const procList = addDraft.procs.map(p => `<div class="proc-item"><span class="check">✓</span>${esc(p)}</div>`).join('');
  app.innerHTML = `
    <div class="view active scrollable">
      <div class="page-head"><button class="back" data-act="back" aria-label="返回">←</button>添加应用<button class="window-close page-close" data-act="hide" aria-label="关闭窗口并隐藏到托盘">×</button></div>
      <div class="exe-card">
        <div class="app-icon ${iconCls}">${letter}</div>
        <div class="exe-info">
          <div class="exe-name">${esc(addDraft.name || '未选择')}</div>
          <div class="exe-path">${esc(addDraft.exePath || '')}</div>
        </div>
        <button class="btn-small" data-act="pick">${addDraft.exePath ? '重选' : '选择'}</button>
      </div>
      <div class="field-card">
        <div class="field-row">
          <div class="field-label">自动扫描同目录子进程</div>
          <div class="switch ${addDraft.scanDir ? 'on' : ''}" data-act="scan">
            <span style="font-size:11px;position:absolute;right:44px;top:3px;color:#8b97a5">${addDraft.scanDir ? '开' : '关'}</span>
          </div>
        </div>
      </div>
      <div class="proc-card">
        <div class="proc-title">已识别 ${addDraft.procs.length} 个进程（将合并代理）</div>
        ${procList}
        <div class="proc-note">按目录发现程序，并非完整子进程追踪</div>
      </div>
      <div class="btn-row">
        <button class="btn" data-act="back">取消</button>
        <button class="btn primary" data-act="confirm-add">确认添加</button>
      </div>
    </div>`;
}

function nodeCard() {
  const members = state.nodeMembers || [];
  const current = state.nodeCurrent || '';
  const port = state.nodePort || 0;
  const ready = !!state.nodeGroupReady;

  let body;
  if (!ready) {
    // Not ready is the expected first-run state, not an error: show the setup
    // pointer instead of a red banner.
    body = `<div class="node-message">${esc(state.nodeError || '专用策略组未就绪')}</div>
      <div class="node-hint">在 Clash Verge 的全局扩展脚本里启用 <code>ProcCage-Node</code> 组与 <code>${port || 7898}</code> 端口后，此处会列出节点。</div>`;
  } else if (!members.length) {
    body = `<div class="node-message">专用组已就绪，但没有成员节点</div>`;
  } else {
    const rows = members.map(name => {
      const on = name === current;
      const busy = nodeBusy === name;
      return `<div class="node-item${on ? ' current' : ''}" data-node="${esc(name)}" title="${esc(name)}">
        <span class="node-dot"></span>
        <span class="node-name">${esc(name)}</span>
        ${on ? '<span class="node-tag">当前</span>' : (busy ? '<span class="node-tag">切换中</span>' : '')}
      </div>`;
    }).join('');
    body = `<div class="node-list">${rows}</div>
      <div class="node-hint">只切换 <code>ProcCage-Node</code> 组${port ? ` · 专用端口 ${port}` : ''}</div>`;
  }

  return `<div class="field-card nodes-card">
    <div class="field-row"><div class="field-label">ProcCage 专用节点</div><button class="btn-small" data-act="reload-nodes">刷新</button></div>
    ${body}
  </div>`;
}

function renderSettings() {
  const cfg = state.config || {};
  app.innerHTML = `
    <div class="view active scrollable">
      <div class="page-head"><button class="back" data-act="back" aria-label="返回">←</button>设置<span class="version">v1.0</span><button class="window-close" data-act="hide" aria-label="关闭窗口并隐藏到托盘">×</button></div>
      <div class="field-card">
        <div class="field-row">
          <div class="field-label">Clash 本地端口</div>
          <input class="field-input" id="portInput" value="${esc(state.clashPort || cfg.clash_port || 7890)}" inputmode="numeric"/>
        </div>
        <div class="field-row">
          <div class="field-label">锁定出口 IP</div>
          <div style="display:flex;gap:6px;align-items:center">
            <span class="locked-value">${esc(state.region || '未锁定')}</span>
            <button class="btn-small" data-act="relock">重锁</button>
            <button class="btn-small" data-act="unlock">解锁</button>
          </div>
        </div>
      </div>
      ${nodeCard()}
      <div class="field-card">
        <div class="field-row">
          <div class="field-label">禁止 UDP / QUIC</div>
          <div class="switch ${state.blockUDP !== false ? 'on' : ''}" data-act="blockudp"></div>
        </div>
        <div class="field-row">
          <div class="field-label">禁止 IPv6</div>
          <div class="switch ${state.blockIPv6 !== false ? 'on' : ''}" data-act="blockipv6"></div>
        </div>
        <div class="field-row">
          <div class="field-label">开机静默启动</div>
          <div class="switch ${state.silentStart ? 'on' : ''}" data-act="silent"></div>
        </div>
      </div>
      <div class="engine-card">
        <div class="engine-row"><div class="dot ${state.engineAlive ? '' : 'off'}"></div>本地中继 ${state.engineAlive ? '运行中' : '未运行'}</div>
        <div class="engine-link" data-act="opendir">打开配置目录</div>
      </div>
      <button class="btn quit" data-act="quit">退出 ProcCage</button>
      ${state.lastError ? `<details class="error-bar"><summary>运行异常 · 点击查看详情</summary><div>${esc(state.lastError)}</div></details>` : ''}
    </div>`;
}

function bindEvents() {
  app.querySelectorAll('[data-remove]').forEach(el => el.addEventListener('click', async () => {
    state = await RemoveApp(el.dataset.remove); render();
  }));
  // Launch/stop re-reads the hosted list afterwards instead of flipping a flag:
  // the backend owns the process table, and a failed launch must not leave the
  // button claiming the app is running.
  app.querySelectorAll('[data-run]').forEach(el => {
    el.addEventListener('click', async () => {
      const name = el.dataset.run;
      if (!name || launchBusy) return;
      launchBusy = name;
      render();
      try {
        if (el.dataset.running === 'true') {
          state = await StopApp(name);
        } else {
          state = await LaunchApp(name);
        }
      } catch (err) {
        state = await GetState();
        state.lastError = String(err && err.message ? err.message : err);
      }
      running = await RunningApps() || [];
      launchBusy = '';
      render();
    });
  });
  app.querySelectorAll('[data-app]').forEach(el => {
    el.addEventListener('click', async () => {
      const name = el.dataset.app;
      const enabled = el.dataset.enabled === 'true';
      state = await ToggleApp(name, !enabled);
      render();
    });
  });
  // Switching only ever names a member of the dedicated group; the backend
  // re-validates membership before issuing the request.
  app.querySelectorAll('[data-node]').forEach(el => {
    el.addEventListener('click', async () => {
      const name = el.dataset.node;
      if (!name || nodeBusy || name === state.nodeCurrent) return;
      nodeBusy = name;
      render();
      state = await SelectNode(name);
      nodeBusy = '';
      render();
    });
  });
  app.querySelectorAll('[data-act]').forEach(el => {
    el.addEventListener('click', async () => {
      const act = el.dataset.act;
      switch (act) {
        case 'add': view = 'add'; addDraft = { exePath: '', name: '', scanDir: true, procs: [] }; render(); break;
        case 'hide': WindowHide(); break;
        case 'refresh-egress': el.disabled = true; el.textContent = '…'; state = await RefreshEgress(); render(); break;
        case 'back': view = 'main'; render(); break;
        case 'settings': view = 'settings'; state = await GetNodeGroup(); render(); break;
        case 'reload-nodes': el.disabled = true; el.textContent = '读取中…'; state = await GetNodeGroup(); render(); break;
        case 'pick': pickExe(); break;
        case 'scan':
          addDraft.scanDir = !addDraft.scanDir;
          if (addDraft.exePath) addDraft.procs = await ScanPreview(addDraft.exePath, addDraft.scanDir);
          render(); break;
        case 'confirm-add':
          if (!addDraft.exePath) break;
          state = await AddApp(addDraft.name, addDraft.exePath, addDraft.scanDir);
          view = 'main'; render(); break;
        case 'killswitch':
          state = await SetConfig({ kill_switch: state.killSwitch === false }); render(); break;
        case 'blockudp':
          state = await SetConfig({ block_udp: state.blockUDP === false }); render(); break;
        case 'blockipv6':
          state = await SetConfig({ block_ipv6: state.blockIPv6 === false }); render(); break;
        case 'silent':
          state = await SetConfig({ silent_start: !state.silentStart }); render(); break;
        case 'relock': state = await RelockIP(); render(); break;
        case 'unlock': state = await SetConfig({ locked_ip: '', locked_region: '' }); render(); break;
        case 'keepblock': state = await Refresh(); render(); break;
        case 'opendir': await OpenConfigDir(); break;
        case 'quit': await Quit(); break;
      }
    });
  });
  const portInput = document.getElementById('portInput');
  if (portInput) {
    portInput.addEventListener('change', async () => {
      const v = parseInt(portInput.value, 10);
      if (v > 0 && v < 65536) state = await SetConfig({ clash_port: v });
      render();
    });
  }
}

async function pickExe() {
  try {
    const path = await PickExe();
    if (!path) return;
    addDraft.exePath = path;
    addDraft.name = path.split(/[\\/]/).pop().replace(/\.exe$/i, '');
    addDraft.procs = await ScanPreview(path, addDraft.scanDir);
    render();
  } catch (e) { state.lastError = String(e); render(); }
}

async function init() {
  try {
    state = await GetState();
    running = await RunningApps() || [];
  } catch (e) {
    state = { mode: 'online', apps: [], lastError: String(e) };
  }
  // The poll event carries the view state only, so the hosted list is refreshed
  // alongside it; otherwise a process that exits on its own would keep showing
  // a "stop" button for something that is already gone.
  EventsOn('state', async s => {
    state = s;
    try { running = await RunningApps() || []; } catch (_) { /* keep last known */ }
    if (document.activeElement?.id !== 'portInput') render();
  });
  render();
}
init();
