import { h, mount } from '../../lib/dom.js';
import { getDevice, screenshot, recording } from '../../api/devices.js';
import { acquire, renew, release, listLeases } from '../../api/leases.js';
import { downloadArtifact } from '../../api/artifacts.js';
import { on } from '../../lib/bus.js';
import { go } from '../../lib/router.js';
import { session } from '../../lib/session.js';
import { ControlChannel } from '../../lib/control.js';
import { deviceLabel, fmtRemain, PURPOSE_TEXT } from '../../lib/format.js';
import { heldByMe } from '../../lib/devices.js';
import { statusDot } from '../../components/StatusDot.js';
import { toast, toastError } from '../../components/Toast.js';
import { confirmDialog } from '../../components/Modal.js';
import { loadingView, errorView } from '../../components/StateView.js';
import { reserveDialog } from '../../components/ReserveDialog.js';
import { createScreen, QUALITY_TEXT } from './Screen.js';
import { infoPanel, appsPanel, logPanel, perfPanel } from './panels.js';
import { actionBar } from './actions.js';
import { fetchAllDevices } from '../devices/DeviceWall.js';

const RENEW_MS = 60_000;

/** 本标签页申请的租约 ID（sessionStorage：刷新本页还在，别的标签页看不到） */
const tabLeases = {
  _get() { try { return new Set(JSON.parse(sessionStorage.getItem('dc.tabLeases') || '[]')); } catch { return new Set(); } },
  _set(v) { sessionStorage.setItem('dc.tabLeases', JSON.stringify([...v].slice(-50))); },
  has(id) { return this._get().has(id); },
  add(id) { const v = this._get(); v.add(id); this._set(v); },
  delete(id) { const v = this._get(); v.delete(id); this._set(v); },
};
const KEYMAP = { Enter: 'enter', Backspace: 'delete', Escape: 'back', Home: 'home', ArrowUp: 'dpadUp', ArrowDown: 'dpadDown', ArrowLeft: 'dpadLeft', ArrowRight: 'dpadRight', Tab: 'tab', Delete: 'forwardDelete' };

/** 单机远程控制（REQ-006 / REQ-008～REQ-011） */
export function RemoteControl(el, { params, setTitle }) {
  const deviceId = Number(params.id);
  const ctx = { deviceId, device: null, lease: null, leaseId: 0, onAppsChanged: null };
  const disposers = [];
  let screen = null;
  let control = null;
  let renewTimer = 0;
  let tickTimer = 0;
  let destroyed = false;
  let leaseLost = false;
  let recTimer = 0;
  let recStarted = 0;

  const headStatus = h('span.head-status');
  const headTitle = h('b');
  const releaseBtn = h('button.btn.btn-sm', { onclick: onRelease, hidden: true }, '释放设备');
  const center = h('div.rc-center');
  const side = h('aside.rc-side');
  const devList = h('div.rc-devlist');
  mount(el, h('div.page-remote',
    h('div.rc-head', h('button.btn.btn-ghost.btn-sm', { onclick: () => go('/devices') }, '← 设备墙'), headTitle, headStatus, h('div.grow'), releaseBtn),
    h('div.rc-body', h('aside.rc-left', h('div.panel-title', '设备'), devList), center, side)));
  mount(center, loadingView('正在打开设备…'));

  // ---------- 左侧设备列表 ----------
  async function loadDevList() {
    try {
      const all = await fetchAllDevices();
      if (destroyed) return;
      const usable = all.filter((d) => d.id === deviceId || ['idle', 'leased', 'running'].includes(d.status));
      mount(devList, h('div.muted.small.pad', `在线设备（${usable.length}）`), usable.map((d) => h(`a.rc-dev${d.id === deviceId ? '.active' : ''}`, { href: `#/remote/${d.id}` },
        statusDot(d.status, ''), h('span.grow', deviceLabel(d)), d.lease ? h('small.muted', heldByMe(d) ? '我' : '使用中') : null)));
    } catch { mount(devList, h('small.muted.pad', '设备列表加载失败')); }
  }

  // ---------- 拿租约 ----------
  async function open() {
    mount(center, loadingView('正在打开设备…'));
    let acquired = null;
    try {
      ctx.device = await getDevice(deviceId);
      if (destroyed) return;
      setTitle?.(`远程控制 · ${deviceLabel(ctx.device)}`);
      headTitle.textContent = deviceLabel(ctx.device);
      // 只沿用自己在这台设备上的「远程控制」租约（刷新页面 / 另一个标签页 / 预约生成的）；
      // 群控、批量安装的租约不沿用，按普通申请走，由服务端返回 40901 原因
      const mine = (await listLeases({ mine: true, deviceId })) || [];
      if (destroyed) return;
      let l = mine.find((x) => x.deviceId === deviceId && !x.releasedAt && x.purpose === 'manual');
      if (!l) {
        const res = await acquire([deviceId], 'manual', 'all');
        l = res?.granted?.[0];
        if (!l) throw Object.assign(new Error(res?.rejected?.[0]?.message || '申请设备失败'), { code: res?.rejected?.[0]?.code });
        acquired = l;
        tabLeases.add(l.id); // 记在本标签页名下，离开时才由本页释放
      }
      if (destroyed) {
        // 申请过程中已经离开页面：本页刚申请的租约马上还回去，不留续期定时器和 WS
        if (acquired) { tabLeases.delete(acquired.id); release(acquired.id).catch(() => {}); }
        return;
      }
      setLease(l);
      start();
    } catch (e) {
      if (destroyed) return;
      showBlocked(e);
    }
  }

  function setLease(l) {
    ctx.lease = l;
    ctx.leaseId = l.id;
    leaseLost = false;
    releaseBtn.hidden = false;
    clearInterval(renewTimer);
    renewTimer = setInterval(doRenew, RENEW_MS); // 页面开着就每 60 秒续期
    clearInterval(tickTimer);
    tickTimer = setInterval(renderHead, 1000);
    renderHead();
  }

  async function doRenew() {
    if (!ctx.leaseId || leaseLost) return;
    try {
      const nl = await renew(ctx.leaseId);
      if (nl?.expiresAt) ctx.lease = { ...ctx.lease, ...nl };
    } catch (e) {
      if (e.status === 403 || e.status === 404 || e.status === 409) onLeaseLost(e.message || '租约已失效');
    }
  }

  function renderHead() {
    const d = ctx.device;
    if (!d) return;
    const conn = screen?.state.connected;
    mount(headStatus,
      statusDot(conn ? 'idle' : 'offline', conn ? '已连接' : (leaseLost ? '未连接' : '连接中')),
      ctx.lease && !leaseLost ? h('span.muted', ` · 租约剩余 ${fmtRemain(ctx.lease.expiresAt)}`) : null);
  }

  /** 拿不到租约 / 设备不可用 */
  function showBlocked(e) {
    const d = ctx.device;
    const busy = e.code === 40901 || e.status === 409;
    const actions = [h('button.btn.btn-primary', { onclick: open }, '重新申请')];
    if (d) actions.push(h('button.btn', { onclick: () => reserveDialog(d) }, '预约'));
    if (busy && session.isAdmin && d?.lease?.id) {
      actions.push(h('button.btn.btn-danger', {
        onclick: async () => {
          const ok = await confirmDialog({ title: '强制释放', message: `确定强制释放 ${d.lease.holder} 的租约吗？对方会被断开，并写入审计。`, okText: '强制释放', danger: true });
          if (!ok) return;
          try { await release(d.lease.id); toast('已强制释放', 'ok'); open(); } catch (ex) { toastError(ex); }
        },
      }, '强制释放（管理员）'));
    }
    let msg = e.message || '打不开设备';
    if (busy && d?.lease && !/使用/.test(msg)) msg = `设备正被 ${d.lease.holder} 使用（${PURPOSE_TEXT[d.lease.purpose] || d.lease.purpose}）`;
    mount(center, h('div.state.state-error', h('div.state-icon', busy ? '⛔' : '!'), h('p', msg), h('div.row.center', actions)));
    releaseBtn.hidden = true;
  }

  // ---------- 画面 + 控制 + 面板 ----------
  let panels = null;
  function start() {
    stopStreams();
    control = new ControlChannel(deviceId, {
      leaseId: () => ctx.leaseId,
      onFatal: (code, reason) => { if (code === 4403) onLeaseLost(reason || '没有租约或租约不是你的，请先申请设备'); },
      onAckError: (cmd, err) => toast(`指令失败（${cmd.type}）：${err}`, 'warn'),
      onMessage: (m) => {
        if (m.type === 'clipboard') {
          navigator.clipboard?.writeText(m.text || '').then(() => toast('已复制手机剪贴板到本机', 'ok'), () => toast(`手机剪贴板：${m.text}`, 'info', 8000));
        } else if (m.type === 'mode' && m.mode === 'adb') {
          modeHint.textContent = `控制：adb 模式（${m.reason || '不支持中文输入'}）`;
        } else if (m.type === 'ready') modeHint.textContent = '';
      },
    });
    screen = createScreen({
      deviceId,
      leaseId: () => ctx.leaseId,
      onGesture: (g) => control.send(g),
      onKey,
      onFatal: (code, reason) => { if (code === 4403) onLeaseLost(reason || '没有租约'); },
      onInfo: (info) => { qualitySel.value = info.mode === 'live' ? info.quality : 'snapshot'; renderHead(); },
    });
    const textInput = h('input.grow', { placeholder: '输入文本发送到手机（支持中文）', onkeydown: (e) => { if (e.key === 'Enter') { e.preventDefault(); sendText(); } } });
    function sendText() {
      const t = textInput.value;
      if (!t) return;
      control.send({ type: 'text', text: t });
      textInput.value = '';
    }
    const recBtn = h('button.btn.btn-sm', { onclick: toggleRecord }, '录屏');
    recLabel = h('span.rec-label', { hidden: true });
    recBtnRef = recBtn;
    const key = (k, label) => h('button.btn.btn-sm', { onclick: () => control.send({ type: 'key', key: k }) }, label);
    const toolbar = h('div.rc-toolbar',
      key('back', '返回'), key('home', 'Home'), key('recents', '最近任务'),
      h('span.tsep'),
      key('volumeUp', '音量+'), key('volumeDown', '音量−'), key('power', '电源'),
      h('button.btn.btn-sm', { onclick: () => control.send({ type: 'rotate' }) }, '旋转'),
      h('span.tsep'),
      h('button.btn.btn-sm', { onclick: doScreenshot }, '截图'),
      recBtn, recLabel,
      h('button.btn.btn-sm', { onclick: () => screen.el.requestFullscreen?.() }, '全屏'),
      h('span.tsep'),
      h('button.btn.btn-sm', { title: '把本机剪贴板发到手机', onclick: pushClipboard }, '剪贴板→手机'),
      h('button.btn.btn-sm', { title: '取手机剪贴板到本机', onclick: () => control.send({ type: 'getClipboard' }) }, '手机→剪贴板'),
      qualitySel);
    const actions = actionBar(ctx);
    mount(center, toolbar, h('div.rc-screen-wrap', screen.el), h('div.row.rc-input', textInput, h('button.btn.btn-sm', { onclick: sendText }, '发送'), modeHint), actions.el);

    // 右侧面板
    const tabs = { info: ['设备信息', infoPanel(ctx)], apps: ['应用', appsPanel(ctx)], logs: ['日志', logPanel(ctx)], perf: ['性能', perfPanel(ctx)] };
    ctx.onAppsChanged = () => tabs.apps[1].reload?.();
    const tabBar = h('div.tabs', { role: 'tablist' });
    const body = h('div.tab-body');
    let curTab = '';
    const show = (k) => {
      if (curTab && tabs[curTab][1].hide) tabs[curTab][1].hide();
      curTab = k;
      [...tabBar.children].forEach((b) => b.classList.toggle('active', b.dataset.k === k));
      mount(body, tabs[k][1].el);
      tabs[k][1].render();
    };
    mount(tabBar, Object.entries(tabs).map(([k, [t]]) => h('button.tab', { role: 'tab', dataset: { k }, onclick: () => show(k) }, t)));
    mount(side, tabBar, body);
    panels = tabs;
    show('info');
  }

  const modeHint = h('small.muted');
  const qualitySel = h('select.select-sm', { 'aria-label': '画质', onchange: (e) => {
    const v = e.target.value;
    if (v === 'snapshot') screen?.setMode('snapshot', 2); else screen?.setQuality(v);
  } }, [...Object.entries(QUALITY_TEXT).map(([v, t]) => h('option', { value: v }, `实时 · ${t}`)), h('option', { value: 'snapshot' }, '快照 · 2fps')]);
  let recLabel = null;
  let recBtnRef = null;

  // 键盘：画面获得焦点时，可打印字符走 text（攒 120ms 一批），功能键走 key
  let textBuf = '';
  let textTimer = 0;
  function onKey(e) {
    if (!control || e.isComposing) return;
    if (e.ctrlKey || e.metaKey) {
      if (e.key.toLowerCase() === 'v') {
        e.preventDefault();
        navigator.clipboard?.readText().then((t) => t && control.send({ type: 'clipboard', text: t, paste: true })).catch(() => {});
      }
      return;
    }
    if (KEYMAP[e.key]) { e.preventDefault(); flushText(); control.send({ type: 'key', key: KEYMAP[e.key] }); return; }
    if (e.key.length === 1) {
      e.preventDefault();
      textBuf += e.key;
      clearTimeout(textTimer);
      textTimer = setTimeout(flushText, 120);
    }
  }
  function flushText() {
    clearTimeout(textTimer);
    if (textBuf) { control?.send({ type: 'text', text: textBuf }); textBuf = ''; }
  }

  async function pushClipboard() {
    let t = '';
    try { t = await navigator.clipboard.readText(); } catch { /* 没权限就让用户输入 */ }
    if (!t) t = prompt('要发到手机剪贴板的内容') || '';
    if (!t) return;
    const r = await control.send({ type: 'clipboard', text: t, paste: false });
    if (r.ok !== false) toast('已发到手机剪贴板', 'ok');
  }

  // ---------- 截图 / 录屏（REQ-010）----------
  async function doScreenshot() {
    try {
      const a = await screenshot(deviceId, ctx.leaseId);
      await downloadArtifact({ ...a, name: a.name || `screenshot-${deviceId}-${Date.now()}.png` });
      toast('截图已下载，并存进证据库', 'ok');
    } catch (e) { toastError(e); }
  }
  async function toggleRecord() {
    try {
      if (!recStarted) {
        const r = await recording(deviceId, ctx.leaseId, 'start');
        recStart(r);
      } else {
        recBtnRef.disabled = true;
        const r = await recording(deviceId, ctx.leaseId, 'stop');
        recStop(r?.artifact);
      }
    } catch (e) { toastError(e); }
    if (recBtnRef) recBtnRef.disabled = false;
  }
  function recStart(r) {
    recStarted = r?.startedAt ? new Date(r.startedAt).getTime() : Date.now();
    const max = r?.maxSeconds || 600;
    recBtnRef.textContent = '停止录屏';
    recBtnRef.classList.add('btn-danger');
    recLabel.hidden = false;
    clearInterval(recTimer);
    recTimer = setInterval(() => {
      const s = Math.floor((Date.now() - recStarted) / 1000);
      recLabel.textContent = `● ${String(Math.floor(s / 60)).padStart(2, '0')}:${String(s % 60).padStart(2, '0')} / ${Math.floor(max / 60)}:00`;
    }, 500);
  }
  function recStop(artifact, reason) {
    recStarted = 0;
    clearInterval(recTimer);
    if (recBtnRef) { recBtnRef.textContent = '录屏'; recBtnRef.classList.remove('btn-danger'); }
    if (recLabel) recLabel.hidden = true;
    if (artifact) {
      const t = toast(`${reason ? reason + '，' : ''}录屏已保存 `, 'ok', 15000);
      t.firstChild.append(h('a', { href: '#', onclick: (e) => { e.preventDefault(); downloadArtifact({ ...artifact, name: artifact.name || `record-${deviceId}.mp4` }).catch(toastError); } }, '下载 MP4'));
    }
  }

  // ---------- 租约丢失 / 释放 ----------
  function onLeaseLost(message) {
    if (leaseLost) return;
    leaseLost = true;
    clearInterval(renewTimer);
    stopStreams(true);
    releaseBtn.hidden = true;
    renderHead();
    const ov = h('div.rc-lost', h('div.state.state-error', h('div.state-icon', '⛔'), h('p', message), h('div.row.center',
      h('button.btn.btn-primary', { onclick: open }, '重新申请'), h('button.btn', { onclick: () => go('/devices') }, '回设备墙'))));
    center.append(ov);
  }

  async function onRelease() {
    if (!ctx.leaseId) return;
    try {
      await release(ctx.leaseId);
      tabLeases.delete(ctx.leaseId);
      ctx.leaseId = 0;
      toast('已释放设备', 'ok');
    } catch (e) { toastError(e); }
    go('/devices');
  }

  function stopStreams(keepScreen) {
    flushText();
    control?.close(); control = null;
    if (screen && !keepScreen) { screen.close(); screen = null; }
    else screen?.close();
    if (panels) { for (const [, p] of Object.values(panels)) p.close(); panels = null; }
  }

  // ---------- 全局事件 ----------
  disposers.push(on('event:lease.revoked', (d) => {
    if (d?.lease?.id === ctx.leaseId) onLeaseLost(d.message || '已被管理员释放');
  }));
  disposers.push(on('event:lease.released', (d) => {
    if (d?.lease?.id && d.lease.id === ctx.leaseId && !leaseLost) onLeaseLost(d.message || '租约已释放');
  }));
  disposers.push(on('event:lease.renewed', (l) => {
    if (l?.id === ctx.leaseId) ctx.lease = { ...ctx.lease, ...l };
  }));
  disposers.push(on('event:device.status', (d) => {
    if (d?.id === deviceId) { ctx.device = d; panels?.info[1].render(); }
  }));
  disposers.push(on('event:recording.started', (d) => { if (d?.deviceId === deviceId && !recStarted && recBtnRef) recStart(d); }));
  disposers.push(on('event:recording.stopped', (d) => {
    if (d?.deviceId === deviceId && recStarted) recStop(d.artifact, d.reason === 'max_duration' ? '已到 10 分钟自动停止' : d.reason === 'device_offline' ? '设备掉线' : '');
  }));

  loadDevList();
  open();

  return () => {
    destroyed = true;
    clearInterval(renewTimer);
    clearInterval(tickTimer);
    clearInterval(recTimer);
    disposers.forEach((f) => f());
    stopStreams();
    // 站内离开：只释放本标签页自己申请的手工租约；沿用来的（另一个标签页 / 预约生成的）不动，
    // 交给原来的页面或到期自然释放，避免把同一用户另一个标签页里的会话踢掉
    if (ctx.leaseId && !leaseLost && tabLeases.has(ctx.leaseId) && !ctx.lease?.reservationId) {
      tabLeases.delete(ctx.leaseId);
      release(ctx.leaseId).catch(() => {});
    }
  };
}
