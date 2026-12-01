import { h, mount } from '../../lib/dom.js';
import { listApps, appAction, perf as getPerf } from '../../api/devices.js';
import { ReconnectingWS } from '../../lib/ws.js';
import { saveBlob } from '../../api/http.js';
import { confirmDialog } from '../../components/Modal.js';
import { toast, toastError } from '../../components/Toast.js';
import { loadingView, errorView, emptyView } from '../../components/StateView.js';
import { fmtTime, fmtAgo, deviceLabel, STATUS_TEXT, PURPOSE_TEXT, fmtRemain } from '../../lib/format.js';
import { editDevice } from '../../components/DeviceEdit.js';

// ================= 设备信息 =================
export function infoPanel(ctx) {
  const el = h('div.panel-body');
  function render() {
    const d = ctx.device;
    if (!d) { mount(el, loadingView()); return; }
    const rows = [
      ['名称', deviceLabel(d)], ['品牌 / 型号', `${d.brand || ''} ${d.model || ''}`],
      ['系统', `Android ${d.androidVersion || '?'}（SDK ${d.sdk || '?'}）`], ['分辨率', d.width ? `${d.width}×${d.height}` : '—'],
      ['ABI', d.abi || '—'], ['电量', d.battery != null ? `${d.battery}%${d.charging ? ' · 充电中' : ''}` : '—'],
      ['网络', d.network || '—'], ['状态', d.statusText || STATUS_TEXT[d.status]], ['序列号', d.serial],
      ['标签', (d.tags || []).join('、') || '—'],
      ['最后在线', fmtAgo(d.lastSeenAt)],
      ['租约', ctx.lease ? `${PURPOSE_TEXT[ctx.lease.purpose] || ''} · 剩余 ${fmtRemain(ctx.lease.expiresAt)} · 到期 ${fmtTime(ctx.lease.expiresAt)}` : '—'],
    ];
    mount(el, h('dl.kv', rows.map(([k, v]) => [h('dt', k), h('dd', v)])),
      h('button.btn.btn-sm', { onclick: () => editDevice(d, (nd) => { ctx.device = { ...d, ...nd }; render(); }) }, '改别名 / 标签 / 分组'));
  }
  render();
  return { el, render, close() {} };
}

// ================= 已装应用 =================
export function appsPanel(ctx) {
  const el = h('div.panel-body');
  const q = h('input.search', { type: 'search', placeholder: '搜索包名', oninput: () => renderList() });
  const list = h('div.app-list');
  let apps = [];
  mount(el, h('div.row', q, h('button.btn.btn-sm', { onclick: load }, '刷新')), list);

  async function load() {
    mount(list, loadingView());
    try {
      apps = (await listApps(ctx.deviceId)) || [];
      renderList();
    } catch (e) { mount(list, errorView(e, load)); }
  }
  function renderList() {
    const kw = q.value.trim().toLowerCase();
    const items = apps.filter((a) => !kw || a.package.toLowerCase().includes(kw));
    if (!items.length) { mount(list, emptyView(apps.length ? '没有匹配的应用' : '没有第三方应用')); return; }
    mount(list, items.map((a) => h('div.app-row',
      h('div.grow', h('div.mono', a.package), h('small.muted', `versionCode ${a.versionCode}`)),
      h('div.app-ops',
        btn('启动', () => act('start', a.package)),
        btn('停止', () => act('stop', a.package)),
        btn('清数据', () => act('clear', a.package, true)),
        btn('卸载', () => act('uninstall', a.package, true), true)))));
  }
  const btn = (t, fn, danger) => h(`button.btn.btn-xs${danger ? '.btn-danger-ghost' : ''}`, { onclick: fn }, t);
  async function act(action, pkg, confirm) {
    if (!ctx.leaseId) { toast('请先申请设备', 'warn'); return; }
    if (confirm) {
      const ok = await confirmDialog({
        title: action === 'uninstall' ? '卸载应用' : '清除数据',
        message: `确定要${action === 'uninstall' ? '卸载' : '清除数据'}「${pkg}」吗？此操作会写入审计，不能撤销。`,
        okText: action === 'uninstall' ? '卸载' : '清除', danger: true,
      });
      if (!ok) return;
    }
    try {
      await appAction(ctx.deviceId, ctx.leaseId, { action, package: pkg });
      toast({ start: '已启动', stop: '已停止', clear: '已清除数据', uninstall: '已卸载' }[action], 'ok');
      if (action === 'uninstall') load();
    } catch (e) { toastError(e); }
  }
  let loaded = false;
  return { el, render() { if (!loaded) { loaded = true; load(); } }, reload: load, close() {} };
}

// ================= 实时日志 logcat =================
const MAX_LINES = 5000;
export function logPanel(ctx) {
  const el = h('div.panel-body.log-panel');
  const level = h('select.select-sm', { 'aria-label': '级别', onchange: () => applyFilter() },
    ['V', 'D', 'I', 'W', 'E', 'F'].map((l) => h('option', { value: l, selected: l === 'V' }, `${l} 及以上`)));
  const kw = h('input.search', { type: 'search', placeholder: '关键字过滤' });
  let kwTimer = 0;
  kw.addEventListener('input', () => { clearTimeout(kwTimer); kwTimer = setTimeout(applyFilter, 250); });
  const pauseBtn = h('button.btn.btn-xs', { onclick: togglePause }, '暂停');
  const out = h('pre.log-out', { 'aria-live': 'off' });
  const status = h('small.muted');
  let lines = [];
  let paused = false;
  let ws = null;
  let pendingRender = false;

  mount(el,
    h('div.row', level, kw),
    h('div.row', pauseBtn,
      h('button.btn.btn-xs', { onclick: () => { lines = []; out.textContent = ''; } }, '清屏'),
      h('button.btn.btn-xs', { onclick: exportTxt }, '导出 .txt'),
      h('div.grow'), status),
    out);

  function connect() {
    if (ws || !ctx.leaseId) return;
    ws = new ReconnectingWS(`/ws/devices/${ctx.deviceId}/logcat`, {
      query: () => ({ level: level.value, q: kw.value.trim() }),
      onState: (s, info) => {
        status.textContent = { open: paused ? '已暂停' : '实时', connecting: '连接中…', retrying: `断开，${Math.round((info?.delay || 0) / 1000)} 秒后重连`, closed: info?.reason || '已断开' }[s] || s;
      },
      onFatal: (code, reason) => { status.textContent = reason || (code === 4403 ? '需要持有租约' : '已断开'); ws = null; },
      onMessage: (ev) => {
        if (typeof ev.data !== 'string' || paused) return;
        const add = ev.data.split('\n').filter(Boolean);
        lines.push(...add);
        if (lines.length > MAX_LINES) lines = lines.slice(-MAX_LINES);
        scheduleRender();
      },
    });
  }
  function scheduleRender() {
    if (pendingRender) return;
    pendingRender = true;
    requestAnimationFrame(() => {
      pendingRender = false;
      const stick = out.scrollTop + out.clientHeight >= out.scrollHeight - 20;
      out.textContent = lines.join('\n');
      if (stick) out.scrollTop = out.scrollHeight; // 实时滚动；用户往上翻时不打扰
    });
  }
  function applyFilter() {
    lines = [];
    out.textContent = '';
    ws?.send({ type: 'filter', level: level.value, q: kw.value.trim() });
  }
  function togglePause() {
    paused = !paused;
    pauseBtn.textContent = paused ? '继续' : '暂停';
    ws?.send({ type: paused ? 'pause' : 'resume' });
    status.textContent = paused ? '已暂停' : '实时';
  }
  function exportTxt() {
    const name = `logcat-${deviceLabel(ctx.device) || ctx.deviceId}-${fmtTime(new Date(), true).replace(/[: ]/g, '')}.txt`;
    saveBlob(new Blob([lines.join('\n') + '\n'], { type: 'text/plain;charset=utf-8' }), name);
  }
  return {
    el,
    render() { connect(); },
    leaseChanged() { if (!ws) connect(); },
    close() { clearTimeout(kwTimer); ws?.close(); ws = null; },
  };
}

// ================= 性能（每 5 秒采一次）=================
export function perfPanel(ctx) {
  const el = h('div.panel-body');
  let timer = 0;
  let active = false;
  async function load() {
    try {
      const samples = (await getPerf(ctx.deviceId, 10)) || [];
      if (!samples.length) { mount(el, emptyView('还没有性能数据（每 5 秒采一次）')); return; }
      const last = samples[samples.length - 1];
      mount(el,
        h('div.perf-grid',
          metric('CPU', `${last.cpu.toFixed(0)}%`, samples.map((s) => s.cpu), 100),
          metric('内存', `${last.mem.toFixed(0)}%`, samples.map((s) => s.mem), 100),
          metric('电量', `${last.battery}%`, samples.map((s) => s.battery), 100),
          metric('温度', `${last.temp.toFixed(1)} ℃`, samples.map((s) => s.temp), 60)),
        h('small.muted', `最近 10 分钟 · 更新于 ${fmtTime(last.at, true)}`));
    } catch (e) { mount(el, errorView(e, load)); }
  }
  function loop() { load(); timer = setTimeout(loop, 5000); }
  return {
    el,
    render() { if (!active) { active = true; mount(el, loadingView()); loop(); } },
    hide() { active = false; clearTimeout(timer); },
    close() { clearTimeout(timer); },
  };
}

function metric(label, value, series, max) {
  return h('div.metric', h('div.metric-label', label), h('div.metric-value', value), spark(series, max));
}

/** 迷你折线（SVG） */
export function spark(series, max) {
  const w = 140, hgt = 32;
  const n = series.length;
  const m = Math.max(max || 0, ...series, 1);
  const pts = series.map((v, i) => `${n > 1 ? (i / (n - 1)) * w : w},${hgt - (v / m) * (hgt - 2) - 1}`).join(' ');
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('viewBox', `0 0 ${w} ${hgt}`);
  svg.setAttribute('class', 'spark');
  svg.innerHTML = `<polyline fill="none" stroke="currentColor" stroke-width="1.5" points="${pts}"/>`;
  return svg;
}
