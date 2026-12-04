import { h, mount } from '../../lib/dom.js';
import { listDevices, snapshot } from '../../api/devices.js';
import { listGroups } from '../../api/groups.js';
import { replaceQuery, go } from '../../lib/router.js';
import { on } from '../../lib/bus.js';
import { netState } from '../../lib/ws.js';
import { session } from '../../lib/session.js';
import { deviceLabel, fmtAgo, PURPOSE_TEXT } from '../../lib/format.js';
import { unavailableReason, isOnline, heldByMe, statusText, isUsbDevice, usbConvertible } from '../../lib/devices.js';
import { statusDot } from '../../components/StatusDot.js';
import { emptyView, errorView } from '../../components/StateView.js';
import { editDevice } from '../../components/DeviceEdit.js';
import { reserveDialog } from '../../components/ReserveDialog.js';
import { batchInstallDialog } from '../../components/BatchInstall.js';
import { toast, toastError } from '../../components/Toast.js';
import { addDeviceDialog } from '../../components/AddDevice.js';
import { confirmDialog } from '../../components/Modal.js';
import { usbToWireless } from '../../api/wireless.js';

const FILTER_KEYS = ['androidVersion', 'brand', 'status', 'groupId', 'q'];
const SNAPSHOT_MS = 5000;

/** 拉全量（按页拼起来，单页最多 100，REQ-020） */
export async function fetchAllDevices(filter = {}) {
  const all = [];
  for (let page = 1; page < 50; page++) {
    const res = await listDevices({ ...filter, page, pageSize: 100 });
    all.push(...(res.items || []));
    if (all.length >= res.total || !(res.items || []).length) break;
  }
  return all;
}

/** 设备墙（REQ-004 / REQ-005） */
export function DeviceWall(el, { query }) {
  const filter = Object.fromEntries(FILTER_KEYS.map((k) => [k, query.get(k) || '']));
  /** @type {Map<number, any>} */
  const selected = new Map();
  let devices = [];       // 当前筛选结果
  let allDevices = [];    // 不带筛选，用来出筛选项和计数
  let groups = [];
  let loaded = false;
  const cards = new Map(); // id → {el, img, url, visible, lastSnap}
  const disposers = [];
  let destroyed = false;

  // ---------- 筛选栏 ----------
  const mkSelect = (key, label) => h('select.select', { 'aria-label': label, onchange: (e) => setFilter(key, e.target.value) });
  const selVer = mkSelect('androidVersion', '系统');
  const selBrand = mkSelect('brand', '品牌');
  const selStatus = mkSelect('status', '状态');
  const selGroup = mkSelect('groupId', '分组');
  const search = h('input.search', { type: 'search', placeholder: '搜索别名 / 型号 / 序列号', value: filter.q, 'aria-label': '搜索' });
  let searchTimer = 0;
  search.addEventListener('input', () => { clearTimeout(searchTimer); searchTimer = setTimeout(() => setFilter('q', search.value.trim()), 300); });
  const summary = h('span.summary.muted');
  const canManage = ['admin', 'device_admin'].includes(session.user?.role);
  // 常驻入口：不用先勾选，点开就列出所有线连的手机
  const usbBtn = canManage
    ? h('button.btn.btn-sm.usb-wireless-btn', { title: '把已用 USB 线连上的手机转成无线连接', onclick: () => addDeviceDialog(load, { tab: 'usb' }) }, '一键转无线')
    : null;
  const grid = h('div.device-grid');
  const bar = h('div.batch-bar', { hidden: true });

  mount(el, h('div.page-wall',
    h('div.filter-bar', selVer, selBrand, selStatus, selGroup, search,
      h('button.btn.btn-ghost.btn-sm', { onclick: clearFilter }, '清空筛选'),
      canManage
        ? h('button.btn.btn-primary.btn-sm', { onclick: () => addDeviceDialog(load) }, '＋ 添加设备')
        : null,
      usbBtn,
      h('div.grow'), summary),
    grid, bar));

  function fillSelect(sel, label, opts, cur) {
    mount(sel, h('option', { value: '' }, `${label}：全部`),
      opts.map((o) => h('option', { value: o.value, selected: String(o.value) === String(cur) }, o.label)));
    if (cur && !opts.some((o) => String(o.value) === String(cur))) sel.append(h('option', { value: cur, selected: true }, cur));
  }
  function renderFilters() {
    const uniq = (f) => [...new Set(allDevices.map(f).filter(Boolean))].sort((a, b) => String(a).localeCompare(String(b), 'zh', { numeric: true }));
    fillSelect(selVer, '系统', uniq((d) => d.androidVersion).map((v) => ({ value: v, label: `Android ${v}` })), filter.androidVersion);
    fillSelect(selBrand, '品牌', uniq((d) => d.brand).map((v) => ({ value: v, label: v })), filter.brand);
    fillSelect(selStatus, '状态', Object.entries({ idle: '空闲', leased: '租用中', running: '执行中', offline: '离线', unauthorized: '待授权', maintenance: '维护', fault: '故障' }).map(([value, label]) => ({ value, label })), filter.status);
    fillSelect(selGroup, '分组', groups.map((g) => ({ value: g.id, label: `${g.name}（${g.deviceCount ?? 0}）` })), filter.groupId);
    const c = { online: 0, busy: 0, offline: 0 };
    for (const d of allDevices) {
      if (d.status === 'offline') c.offline++;
      else if (d.status === 'leased' || d.status === 'running') c.busy++;
      if (isOnline(d)) c.online++;
    }
    if (usbBtn) { const n = usbConvertible(allDevices).length; usbBtn.textContent = n ? `一键转无线（${n} 台线连）` : '一键转无线'; }
    summary.textContent = `全部 ${allDevices.length} · 在线 ${c.online} · 忙碌 ${c.busy} · 离线 ${c.offline}`;
  }

  function setFilter(k, v) {
    filter[k] = v;
    replaceQuery('/devices', filter); // 写进 URL，刷新后保留
    load();
  }
  function clearFilter() {
    for (const k of FILTER_KEYS) filter[k] = '';
    search.value = '';
    replaceQuery('/devices', filter);
    load();
  }

  // ---------- 加载 ----------
  let loadSeq = 0;
  async function load() {
    const seq = ++loadSeq;
    if (!loaded) mount(grid, Array.from({ length: 8 }, () => h('div.card.skeleton', h('div.sk-thumb'), h('div.sk-line'), h('div.sk-line.short'))));
    const f = Object.fromEntries(Object.entries(filter).filter(([, v]) => v));
    try {
      const hasFilter = Object.keys(f).length > 0;
      const [list, all, gs] = await Promise.all([
        fetchAllDevices(f),
        hasFilter ? fetchAllDevices() : null,
        listGroups().catch(() => groups),
      ]);
      if (seq !== loadSeq || destroyed) return;
      devices = list;
      allDevices = all || list;
      groups = gs || [];
      loaded = true;
      renderFilters();
      renderGrid();
    } catch (e) {
      if (seq !== loadSeq || destroyed) return;
      if (loaded && !netState.online) return; // 断网：停在最后一次的数据
      mount(grid, errorView(e, load));
    }
  }

  // ---------- 卡片 ----------
  function dropCard(id) {
    const c = cards.get(id);
    if (!c) return;
    if (c.url) URL.revokeObjectURL(c.url);
    io.unobserve(c.el);
    cards.delete(id);
  }

  // 增量更新：已有卡片原地刷新（保留缩略图，不闪），新设备才建卡片，没了的才移除
  function renderGrid() {
    for (const id of [...selected.keys()]) if (!devices.some((d) => d.id === id)) selected.delete(id);
    const keep = new Set(devices.map((d) => d.id));
    for (const id of [...cards.keys()]) if (!keep.has(id)) dropCard(id);
    if (!devices.length) {
      const hasFilter = FILTER_KEYS.some((k) => filter[k]);
      mount(grid, hasFilter
        ? emptyView('没有符合筛选条件的设备', h('button.btn', { onclick: clearFilter }, '清空筛选'))
        : emptyView('还没有设备：点「＋ 添加设备」无线配对 / 扫码注册，或 USB 连上手机并允许调试'));
      renderBar();
      return;
    }
    const els = devices.map((d) => {
      let c = cards.get(d.id);
      if (c) fillCard(c, d);
      else {
        c = buildCard(d);
        cards.set(d.id, c);
        io.observe(c.el);
      }
      return c.el;
    });
    // 顺序没变就不动 DOM
    const cur = [...grid.children];
    if (cur.length !== els.length || cur.some((el, i) => el !== els[i])) grid.replaceChildren(...els);
    renderBar();
  }

  function buildCard(d) {
    const img = h('img.thumb-img', { alt: '', hidden: true });
    const thumbText = h('div.thumb-text');
    const check = h('input.card-check', { type: 'checkbox', 'aria-label': `选择 ${deviceLabel(d)}`, checked: selected.has(d.id),
      onclick: (e) => e.stopPropagation(),
      onchange: (e) => { if (e.target.checked) selected.set(d.id, d); else selected.delete(d.id); el.classList.toggle('selected', e.target.checked); renderBar(); } });
    const el = h('div.card.device-card', { tabindex: 0, role: 'button', dataset: { id: d.id },
      onclick: () => openDevice(d.id),
      onkeydown: (e) => { if (e.key === 'Enter') openDevice(d.id); } });
    const c = { el, img, thumbText, check, url: '', visible: false, lastSnap: 0, d };
    fillCard(c, d);
    return c;
  }

  function fillCard(c, d) {
    c.d = d;
    const { el, img, thumbText, check } = c;
    check.checked = selected.has(d.id);
    el.className = `card device-card st-${d.status}${d.maintenance ? ' st-maintenance' : ''}${selected.has(d.id) ? ' selected' : ''}`;
    let overlay = '';
    if (d.status === 'unauthorized') overlay = '待授权：请在手机上允许 USB 调试';
    else if (d.status === 'offline') overlay = `离线 · ${fmtAgo(d.offlineSince || d.lastSeenAt)}`;
    else if (d.maintenance || d.status === 'maintenance') overlay = '维护';
    else if (d.status === 'fault') overlay = '故障';
    thumbText.textContent = overlay;
    thumbText.hidden = !overlay;
    const holder = d.lease ? `${heldByMe(d) ? '我' : d.lease.holder} · ${PURPOSE_TEXT[d.lease.purpose] || d.lease.purpose}` : '';
    mount(el,
      h('div.thumb', img, thumbText, check,
        h('div.card-actions',
          h('button.icon-btn', { title: '设置', 'aria-label': '设置', onclick: (e) => { e.stopPropagation(); editDevice(d, () => load()); } }, '⋯'),
          h('button.icon-btn', { title: '预约', 'aria-label': '预约', onclick: (e) => { e.stopPropagation(); reserveDialog(d); } }, '⏱'))),
      h('div.card-body',
        h('div.card-title', statusDot(d.maintenance ? 'maintenance' : d.status), h('b', deviceLabel(d))),
        h('div.card-meta', h('span', `${d.alias ? `${d.brand} ${d.model} · ` : ''}Android ${d.androidVersion || '?'}`),
          canManage && isOnline(d) && d.adbSerial ? h(`span.tag.conn-tag${isUsbDevice(d) ? '.conn-usb' : ''}`, isUsbDevice(d) ? 'USB' : '无线') : null),
        h('div.card-meta', h('span', d.width ? `${d.width}×${d.height}` : ''), h('span', d.battery != null && isOnline(d) ? `${d.charging ? '⚡' : ''}${d.battery}%` : statusText(d))),
        holder ? h('div.card-holder', `占用：${holder}`) : null,
        (d.tags || []).length ? h('div.tags', d.tags.map((t) => h('span.tag', t))) : null));
    if (c.url) { img.src = c.url; img.hidden = false; }
  }

  // 点卡片一律进远程控制页：由那边申请租约，被占用 / 不可用时显示服务端的原因
  // （40901「设备正被 xxx 使用（用途）」，admin 还能强制释放），不在前端提前拦
  function openDevice(id) {
    go(`/remote/${id}`);
  }

  // ---------- 批量条 ----------
  function renderBar() {
    const n = selected.size;
    bar.hidden = n === 0;
    if (!n) return;
    const sel = [...selected.values()].map((d) => devices.find((x) => x.id === d.id) || d);
    const bad = sel.map((d) => ({ d, why: unavailableReason(d) })).filter((x) => x.why);
    const ok = sel.filter((d) => !unavailableReason(d));
    const guard = (fn) => () => {
      if (!ok.length) { toast('选中的设备都不可用', 'warn'); return; }
      fn(ok);
    };
    mount(bar,
      h('b', `已选 ${n} 台`),
      bad.length ? h('span.bar-warn', { title: bad.map((x) => `${deviceLabel(x.d)}：${x.why}`).join('\n') },
        `其中 ${bad.length} 台不可用（${bad.slice(0, 3).map((x) => `${deviceLabel(x.d)}：${x.why}`).join('；')}${bad.length > 3 ? ' …' : ''}），会跳过`) : null,
      h('div.grow'),
      h('button.btn', { onclick: guard((list) => go(`/groupctl?devices=${list.map((d) => d.id).join(',')}`)) }, '群控'),
      ['admin', 'device_admin'].includes(session.user?.role)
        ? h('button.btn', { onclick: guard(async (list) => {
            const yes = await confirmDialog({
              title: '一键转无线',
              message: `把选中的 ${list.length} 台 USB 设备转为无线？平台会自动开无线、连上并安装控制程序，完成后即可拔线。`,
            });
            if (!yes) return;
            try {
              const r = await usbToWireless(list.map((d) => d.id));
              const results = r.results || [];
              const good = results.filter((x) => x.ok).length;
              const bad = results.filter((x) => !x.ok).map((x) => x.message).join('；');
              toast(`已转无线 ${good}/${results.length} 台${bad ? '；' + bad : ''}`, good ? 'ok' : 'warn', 7000);
              load();
            } catch (e) { toastError(e); }
          }) }, '一键转无线')
        : null,
      h('button.btn', { onclick: guard((list) => batchInstallDialog(list)) }, '批量安装'),
      h('button.btn', { onclick: guard((list) => go(`/groupctl?devices=${list.map((d) => d.id).join(',')}&mode=template`)) }, '批量执行'),
      h('button.btn', { onclick: () => go(`/jobs/new?devices=${sel.map((d) => d.id).join(',')}`) }, '新建测试任务'),
      h('button.btn.btn-ghost', { onclick: () => { selected.clear(); renderGrid(); } }, '取消选择'));
  }

  // ---------- 缩略屏：只刷新视口里的在线卡片，5 秒一次 ----------
  const io = new IntersectionObserver((entries) => {
    for (const en of entries) {
      const id = Number(en.target.dataset.id);
      const c = cards.get(id);
      if (c) { c.visible = en.isIntersecting; if (c.visible && Date.now() - c.lastSnap > SNAPSHOT_MS) refreshSnap(c); }
    }
  }, { rootMargin: '50px' });

  async function refreshSnap(c) {
    if (!isOnline(c.d) || c.loading) return;
    c.loading = true;
    c.lastSnap = Date.now();
    try {
      const blob = await snapshot(c.d.id, 240);
      if (destroyed || cards.get(c.d.id) !== c) return;
      const url = URL.createObjectURL(blob);
      c.img.onload = () => { if (c.url && c.url !== url) URL.revokeObjectURL(c.url); c.url = url; };
      c.img.src = url;
      c.img.hidden = false;
    } catch { /* 拿不到快照就保留上一张 */ }
    finally { c.loading = false; }
  }
  const snapTimer = setInterval(() => {
    if (document.hidden || !netState.online) return;
    for (const c of cards.values()) if (c.visible && Date.now() - c.lastSnap >= SNAPSHOT_MS - 200) refreshSnap(c);
  }, 1000);

  // ---------- 实时事件 ----------
  let reloadTimer = 0;
  const reloadSoon = () => { clearTimeout(reloadTimer); reloadTimer = setTimeout(load, 500); };
  disposers.push(on('event:device.status', (d) => {
    if (!d?.id) return;
    const ai = allDevices.findIndex((x) => x.id === d.id);
    if (ai >= 0) allDevices[ai] = d; else { reloadSoon(); return; }
    const i = devices.findIndex((x) => x.id === d.id);
    if (i < 0) { if (Object.values(filter).some(Boolean)) reloadSoon(); return; }
    if (filter.status && d.status !== filter.status) { reloadSoon(); return; }
    devices[i] = d;
    if (selected.has(d.id)) selected.set(d.id, d);
    const c = cards.get(d.id);
    if (c) fillCard(c, d);
    renderFilters();
    renderBar();
  }));
  for (const t of ['lease.acquired', 'lease.released', 'group.changed']) disposers.push(on(`event:${t}`, reloadSoon));
  disposers.push(on('net', (online) => { if (online) load(); })); // 恢复后自动刷新

  load();

  return () => {
    destroyed = true;
    clearInterval(snapTimer);
    clearTimeout(reloadTimer);
    clearTimeout(searchTimer);
    io.disconnect();
    for (const c of cards.values()) if (c.url) URL.revokeObjectURL(c.url);
    disposers.forEach((f) => f());
  };
}
