import './style.css';
import mark from './assets/mark.svg';
import {
  GetState, RefreshEgress, GetNodeGroup, SelectNode, ApplyNode, AddApp,
  ScanPreview, RemoveApp, SetConfig, OpenConfigDir, Quit,
  LaunchApp, StopApp, DiscoveredApps, InspectResiduals, CleanResiduals, PickExe, ClearError, ForceQuit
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
  if (g === 'active') return '保护中';
  if (g === 'blocking') return '已阻断';
  return '异常';
}

function render() {
  if (!state) {
    app.innerHTML = '<div class="boot">正在检测…</div>';
    return;
  }
  document.querySelectorAll('.sheet-mask, .row-menu').forEach(m => m.remove());
  if (view === 'add') renderAdd();
  else if (view === 'settings') renderSettings();
  else renderMain();
  if (overlay === 'nodes') renderNodeSheet();
  else if (overlay === 'egress') renderEgressSheet();
  else if (overlay === 'connect') renderConnectSheet();
  bindEvents();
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
    // One primary action per row: start when stopped, restart when unmanaged or
    // blocked. The action name comes from the backend so the button can never
    // claim something the backend would refuse.
    const label = a.action === 'restart' ? '重启隔离' : '启动';
    // Interaction-level disable, bound to the same fact the backend gate uses.
    // The backend still re-checks; this only stops a click that would be refused.
    const blocked = !ready || busy === a.name;
    const title = !ready ? `通道未就绪：${state.launchBlockReason || '无法启动'}` : (a.action === 'restart' ? '重启并进入隔离' : '通过 ProcCage 启动');
    return `<div class="app-row">
      <div class="app-icon">${iconTile(a)}</div>
      <div class="app-main">
        <div class="app-name" title="${esc(a.exePath)}">${esc(a.name)}</div>
        <div class="app-state ${esc(a.state)}">${esc(a.stateText)}</div>
      </div>
      <button class="row-action ${esc(a.action)}" data-run="${esc(a.name)}" data-action="${esc(a.action)}"
        ${blocked ? 'disabled' : ''} title="${esc(title)}">${busy === a.name ? '…' : label}</button>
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
      <span class="ch-port">${state.nodePort ? ':' + state.nodePort : '未建立'}</span>
      <button class="link-btn" data-act="open-nodes">切换节点</button>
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
        <span class="ch-region">${esc(state.egress.region || '—')}</span>
        <button class="icon-btn" data-act="refresh-egress" title="刷新出口">↻</button>
      </div>
      <div class="ch-meta">${esc(egressLine(state.egress))}</div>
    </div>
  </div>`;

  app.innerHTML = `
    <div class="view active">
      <div class="header">
        <div class="brand"><img class="brand-mark" src="${mark}" alt=""/><span>ProcCage</span></div>
        <div class="header-actions">
          <span class="clash-pill ${state.clashConnected ? 'on' : 'off'}">Clash ${state.clashConnected ? '已连接' : '未连接'}</span>
          <button class="window-close" data-act="hide" title="隐藏到托盘">×</button>
        </div>
      </div>

      ${issueBlock}
      ${initMode ? initCard : channelCard}

      <div class="list-card">
        <div class="list-head">
          <span>隔离应用</span>
          <button class="link-btn" data-act="add">+ 添加应用</button>
        </div>
        <div class="list-body">
          ${rows || '<div class="empty">还没有添加应用</div>'}
        </div>
      </div>

      <div class="footer">
        <div class="guard-chip ${guardClass(g)}"><span class="guard-dot"></span>${guardLabel(g)}</div>
        <div class="footer-spacer"></div>
        <button class="foot-btn" data-act="settings">设置</button>
        <button class="foot-btn quit" data-act="quit">退出</button>
      </div>

      ${state.migrationNote ? `<div class="note-bar">${esc(state.migrationNote)}</div>` : ''}
      ${state.guardErrorText ? `<div class="err-bar">${esc(state.guardErrorText)}</div>` : ''}
      ${state.lastError ? `<div class="err-bar">${esc(state.lastError)}</div>` : ''}
    </div>`;
}

function egressLine(e) {
  if (!e) return '';
  const parts = [];
  if (e.city) parts.push(e.city);
  if (e.org) parts.push(e.org);
  if (e.asn) parts.push(e.asn);
  if (e.netType) parts.push(e.netType);
  if (!parts.length) return e.error || (e.checkedAt ? `${e.source} · ${e.checkedAt}` : '');
  return parts.join(' · ');
}

// ---- overlays ----

function renderNodeSheet() {
  const members = state.nodeMembers || [];
  const selected = state.nodeSelected || '';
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
      return `<button class="node-row ${cur ? 'current' : ''} ${pen ? 'pending' : ''}" data-node="${esc(n)}">
        <span class="node-mark"></span>
        <span class="node-name">${esc(n)}</span>
        ${cur ? '<span class="node-badge">当前</span>' : (pen ? '<span class="node-badge pending">待应用</span>' : '')}
      </button>`;
    }).join('');
    body = `<div class="node-scroll">${items}</div>
      <div class="sheet-note">点击仅高亮选中，需按「应用节点」才生效。</div>
      <div class="sheet-actions">
        <button class="btn" data-act="close-overlay">取消</button>
        <button class="btn primary" data-act="apply-node" ${pending && pending !== selected ? '' : 'disabled'}>应用节点</button>
      </div>`;
  }
  app.insertAdjacentHTML('beforeend', `<div class="sheet-mask"><div class="sheet">
    <div class="sheet-head"><span>节点选择</span><button class="window-close" data-act="close-overlay">×</button></div>
    ${body}
  </div></div>`);
}

function renderEgressSheet() {
  const e = state.egress;
  const rows = [
    ['IP', e.ip || '未知'],
    ['地区', e.region || '未知'],
    ['城市', e.city || '未知'],
    ['运营商', e.org || '未知'],
    ['ASN', e.asn || '未知'],
    ['网络类型', e.netType || '未知'],
    ['数据来源', e.source || '—'],
    ['检测时间', e.checkedAt || '—'],
  ].map(([k, v]) => `<div class="kv"><span class="k">${k}</span><span class="v">${esc(v)}</span></div>`).join('');

  const stale = e.stale ? '<div class="warn-line">以下为上次成功结果，本次查询失败。</div>' : '';
  const err = e.error ? `<div class="warn-line">${esc(e.error)}</div>` : '';
  const verify = e.verifyError ? `<div class="warn-line bad">出口通道验证失败：${esc(e.verifyError)}</div>` : '';

  app.insertAdjacentHTML('beforeend', `<div class="sheet-mask"><div class="sheet">
    <div class="sheet-head"><span>出口详情</span><button class="window-close" data-act="close-overlay">×</button></div>
    ${stale}${err}${verify}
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
      <div class="field"><label>专用端口</label><input id="nodePort" value="${state.nodePort || 7898}" inputmode="numeric"/></div>
      <div class="field"><label>控制地址</label><input id="ctrlAddr" placeholder="127.0.0.1:9090" value="${esc(state.controllerAddr || '')}"/></div>
      <div class="sheet-note">仅在自动识别失败时填写。控制接口无法自动发现时，填入本机循环地址。</div>
    ` : `<div class="sheet-note">自动识别本机 Clash 控制接口与专用端口，无需填写。</div>`}
    <div class="sheet-actions">
      <button class="btn" data-act="close-overlay">取消</button>
      <button class="btn primary" data-act="save-connect">保存</button>
    </div>
  </div></div>`);
}

// ---- add ----

function renderAdd() {
  // Discovery only reuses the existing scan; it recognises a fixed set of
  // applications and does not walk the whole machine.
  const list = discovered.length
    ? discovered.map(d => `<button class="pick-row${addDraft.exePath === d.exePath ? ' selected' : ''}" data-pick="${esc(d.exePath)}" data-pick-name="${esc(d.name)}">
        <span class="pick-icon">${d.icon ? `<img src="${d.icon}" alt=""/>` : esc((d.name || '?').charAt(0).toUpperCase())}</span>
        <span class="pick-main">
          <span class="pick-name">${esc(d.name)}</span>
          <span class="pick-path" title="${esc(d.exePath)}">${esc(d.exePath)}</span>
        </span>
      </button>`).join('')
    : '<div class="sheet-empty">未发现正在运行的可识别应用，请用下方按钮手动选择 .exe</div>';

  const procs = addDraft.procs.map(p => `<div class="proc-item">${esc(p)}</div>`).join('');

  app.innerHTML = `
    <div class="view active scroll-page">
      <div class="page-head">
        <button class="back" data-act="back">←</button><span>添加应用</span>
        <button class="window-close" data-act="hide">×</button>
      </div>

      <div class="card">
        <div class="card-title">从正在运行的应用选择</div>
        <div class="pick-list">${list}</div>
        <button class="btn" data-act="pick">手动选择 .exe</button>
      </div>

      ${addDraft.exePath ? `<div class="card">
        <div class="card-title">已选择</div>
        <div class="chosen">
          <span class="pick-icon">${addDraft.icon ? `<img src="${addDraft.icon}" alt=""/>` : esc((addDraft.name || '?').charAt(0).toUpperCase())}</span>
          <div class="chosen-main">
            <div class="chosen-name">${esc(addDraft.name)}</div>
            <details class="fold inline"><summary>查看路径</summary><div class="chosen-path">${esc(addDraft.exePath)}</div></details>
          </div>
        </div>
        <label class="switch-row"><span>扫描同目录专属子进程</span>
          <input type="checkbox" id="scanToggle" ${addDraft.scanDir ? 'checked' : ''}/>
        </label>
        <details class="fold">
          <summary>关联进程与保护边界（${addDraft.procs.length} 个）</summary>
          <div class="proc-list">${procs}</div>
          <div class="sheet-note">只包含该应用自身目录内的专属子进程。node.exe / git.exe / python.exe 等共享工具不会被阻断，因此也不列入保护范围。</div>
        </details>
        <div class="sheet-note">添加仅保存配置，不会自动启动该应用。</div>
      </div>` : ''}

      <div class="sheet-actions">
        <button class="btn" data-act="back">取消</button>
        <button class="btn primary" data-act="confirm-add" ${addDraft.exePath ? '' : 'disabled'}>确认添加</button>
      </div>
    </div>`;
}

// ---- settings ----

function renderSettings() {
  const res = residual;
  app.innerHTML = `
    <div class="view active settings-view">
      <div class="page-head">
        <button class="back" data-act="back">←</button><span>设置</span>
        <button class="window-close" data-act="hide">×</button>
      </div>

      <div class="settings-body">
        <div class="card tight">
          <label class="switch-row"><span>开机自动启动</span>
            <input type="checkbox" id="autoStart" ${state.silentStart ? 'checked' : ''}/>
          </label>
          <div class="row-btn">
            <span>Clash 连接方式</span>
            <button class="btn small" data-act="open-connect">${state.connectMode === 'manual' ? '手动配置' : '自动识别'}</button>
          </div>
        </div>

        <div class="card tight">
          <div class="card-title">维护</div>
          <div class="row-btn">
            <div>
              <div>清理系统残留</div>
              <div class="sub">${res ? `防火墙规则 ${res.ruleCount} 条 · 开机任务${res.taskFound ? '存在' : '无'}` : '先检查受管进程，再二次确认'}</div>
            </div>
            <button class="btn small" data-act="inspect-residual">${res ? '清理' : '检查'}</button>
          </div>
        </div>

        ${state.lastError ? `<div class="err-bar">${esc(state.lastError)}</div>` : ''}
      </div>

      <div class="settings-foot">
        <div class="kv"><span class="k">版本</span><span class="v">${esc(state.version || '1.0.0')}</span></div>
        <div class="kv"><span class="k">项目主页</span><span class="v link" data-act="open-github">GitHub</span></div>
        <div class="kv"><span class="k">配置文件</span><span class="v link" data-act="open-dir">打开目录</span></div>
      </div>
    </div>`;

  if (res) {
    app.insertAdjacentHTML('beforeend', `<div class="sheet-mask"><div class="sheet">
      <div class="sheet-head"><span>清理系统残留</span><button class="window-close" data-act="cancel-residual">×</button></div>
      <div class="kv-list">
        <div class="kv"><span class="k">防火墙规则</span><span class="v">${res.ruleCount} 条</span></div>
        <div class="kv"><span class="k">开机任务</span><span class="v">${res.taskFound ? 'ProcCage' : '无'}</span></div>
      </div>
      <div class="sheet-note">只清理确认属于 ProcCage 的资源（ProcCage-* 防火墙规则与 ProcCage 开机任务）。不会关闭 Clash，不会改系统代理。</div>
      <div class="sheet-actions">
        <button class="btn" data-act="cancel-residual">取消</button>
        <button class="btn danger" data-act="do-clean">确认清理</button>
      </div>
    </div></div>`);
  }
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
          discovered = await DiscoveredApps() || [];
          render();
          break;
        case 'quit': await doQuit(); break;
        case 'refresh-egress':
          busy = 'egress'; render();
          state = await RefreshEgress();
          busy = ''; render();
          break;
        case 'open-nodes': overlay = 'nodes'; state = await GetNodeGroup(); render(); break;
        case 'open-egress': overlay = 'egress'; render(); break;
        case 'open-connect': overlay = 'connect'; render(); break;
        case 'close-overlay': overlay = ''; render(); break;
        case 'apply-node': await doApplyNode(); break;
        case 'pick': await doPick(); break;
        case 'confirm-add': await doAdd(); break;
        case 'open-dir': await OpenConfigDir(); break;
        case 'open-github': window.open('https://github.com/', '_blank'); break;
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
        if (el.dataset.action === 'restart') {
          // Unmanaged or blocked: stop what is hosted, then relaunch through the
          // gate. The backend refuses if a foreign instance is still alive, and
          // that refusal is what the user needs to see.
          await StopApp(name);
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

  const scan = document.getElementById('scanToggle');
  if (scan) scan.addEventListener('change', async () => {
    addDraft.scanDir = scan.checked;
    if (addDraft.exePath) addDraft.procs = await ScanPreview(addDraft.exePath, addDraft.scanDir) || [];
    render();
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
  div.innerHTML = '<button data-m="stop">停止</button><button data-m="remove" class="danger">移除</button>';
  document.body.appendChild(div);
  const close = () => div.remove();
  setTimeout(() => document.addEventListener('click', close, { once: true }), 0);
  div.querySelector('[data-m="stop"]').onclick = async ev => {
    ev.stopPropagation(); close();
    state = await StopApp(name); render();
  };
  div.querySelector('[data-m="remove"]').onclick = async ev => {
    ev.stopPropagation(); close();
    state = await RemoveApp(name); render();
  };
}

async function doApplyNode() {
  busy = 'node'; render();
  try {
    state = await ApplyNode();
  } catch (e) {
    state = await GetState();
    state.lastError = String(e && e.message ? e.message : e);
  }
  busy = ''; overlay = ''; render();
}

async function doPick() {
  try {
    const p = await PickExe();
    if (!p) return;
    addDraft.exePath = p;
    addDraft.name = p.split(/[\\/]/).pop().replace(/\.exe$/i, '');
    addDraft.procs = await ScanPreview(p, addDraft.scanDir) || [];
    render();
  } catch (e) { state.lastError = String(e); render(); }
}

async function doAdd() {
  if (!addDraft.exePath) return;
  busy = 'add'; render();
  state = await AddApp(addDraft.name, addDraft.exePath, addDraft.scanDir);
  busy = ''; view = 'main'; render();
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
    if (window.confirm(`${reason}\n\n仍要强制退出吗？（防火墙规则会保留）`)) {
      await ForceQuit();
    }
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
    await navigator.clipboard.writeText(EXTENSION_SCRIPT);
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
    if (np && parseInt(np.value, 10) > 0) patch.node_port = parseInt(np.value, 10);
    if (ca) patch.controller_addr = ca.value.trim();
  }
  state = await SetConfig(patch);
  overlay = ''; render();
}

// The exact script from docs/CLASH_VERGE_EXTENSION.md, kept in one place so the
// copy button and the documentation cannot drift apart.
const EXTENSION_SCRIPT = `function main(config) {
  const GROUP = "ProcCage-Node";
  const PORT = 7898;
  const skip = new Set(["DIRECT", "REJECT", "REJECT-DROP", "PASS", "COMPATIBLE"]);
  const names = (config.proxies || [])
    .map(p => p && p.name)
    .filter(n => n && !skip.has(n) && !String(n).startsWith("自动选择"));
  if (!names.length) return config;
  config["proxy-groups"] = (config["proxy-groups"] || []).filter(g => g.name !== GROUP);
  config["proxy-groups"].unshift({ name: GROUP, type: "select", proxies: names });
  config.listeners = (config.listeners || []).filter(l => l.name !== "proccage-socks");
  config.listeners.push({ name: "proccage-socks", type: "socks", listen: "127.0.0.1", port: PORT, proxy: GROUP });
  return config;
}`;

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
    state = s;
    if (activeTag === 'INPUT') return;
    if (overlay === 'connect' || residual) return;
    render();
  });
  EventsOn('navigate', v => { view = v; render(); });
  render();
}

init();