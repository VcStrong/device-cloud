import { h, mount } from '../../lib/dom.js';
import { listReservations, cancelReservation } from '../../api/reservations.js';
import { listLeases, release, renew } from '../../api/leases.js';
import { on } from '../../lib/bus.js';
import { session } from '../../lib/session.js';
import { fmtTime, fmtRemain, PURPOSE_TEXT } from '../../lib/format.js';
import { loadingView, errorView, emptyView } from '../../components/StateView.js';
import { confirmDialog } from '../../components/Modal.js';
import { toast, toastError } from '../../components/Toast.js';
import { reserveDialog } from '../../components/ReserveDialog.js';
import { fetchAllDevices } from '../devices/DeviceWall.js';

const RESV_TEXT = { pending: '待开始', waiting: '等待设备', active: '进行中', done: '已结束', canceled: '已取消', expired: '已过期' };

/** 预约（REQ-007） */
export function ReservationsTab(el) {
  let devices = [];
  const body = h('div');
  const devSel = h('select.select-sm', { 'aria-label': '设备' });
  mount(el,
    h('div.row', h('b', '预约设备'), devSel, h('button.btn.btn-primary.btn-sm', { onclick: () => { const d = devices.find((x) => x.id === Number(devSel.value)); if (d) reserveDialog(d, load); else toast('请选择设备', 'warn'); } }, '新建预约')),
    h('p.muted.small', '最短 15 分钟、最长 8 小时、最多提前 7 天。到点自动给你生成租约；开始后 15 分钟内没打开设备会自动取消。'),
    body);
  const label = (id) => { const d = devices.find((x) => x.id === id); return d ? (d.alias || `${d.brand} ${d.model}`) : `#${id}`; };
  async function load() {
    if (!body.firstChild) mount(body, loadingView());
    try {
      devices = await fetchAllDevices();
      mount(devSel, h('option', { value: '' }, '选择设备'), devices.map((d) => h('option', { value: d.id }, label(d.id))));
      const from = new Date(Date.now() - 86400e3).toISOString();
      const list = ((await listReservations({ from })) || []).sort((a, b) => new Date(a.startAt) - new Date(b.startAt));
      if (!list.length) { mount(body, emptyView('暂无预约')); return; }
      mount(body, h('table.table', h('thead', h('tr', ['设备', '开始', '结束', '预约人', '状态', ''].map((t) => h('th', t)))),
        h('tbody', list.map((r) => h('tr',
          h('td', label(r.deviceId)), h('td', fmtTime(r.startAt)), h('td', fmtTime(r.endAt)), h('td', r.username || ''),
          h('td', RESV_TEXT[r.status] || r.status),
          h('td.ops',
            r.status === 'active' && r.userId === session.user?.id ? h('a.btn.btn-xs.btn-primary', { href: `#/remote/${r.deviceId}` }, '打开设备') : null,
            ['pending', 'waiting', 'active'].includes(r.status) && (r.userId === session.user?.id || session.isAdmin)
              ? h('button.btn.btn-xs.btn-danger-ghost', { onclick: () => cancel(r) }, '取消') : null))))));
    } catch (e) { mount(body, errorView(e, load)); }
  }
  async function cancel(r) {
    if (!(await confirmDialog({ title: '取消预约', message: `取消 ${label(r.deviceId)} ${fmtTime(r.startAt)} 的预约？`, danger: true, okText: '取消预约' }))) return;
    try { await cancelReservation(r.id); toast('已取消', 'ok'); load(); } catch (e) { toastError(e); }
  }
  const offs = ['reservation.created', 'reservation.canceled', 'reservation.updated', 'reservation.started', 'reservation.expired'].map((t) => on(`event:${t}`, load));
  load();
  return () => offs.forEach((f) => f());
}

/** 租约：我的 / 全部；admin 可以强制释放（REQ-006） */
export function LeasesTab(el) {
  let mine = !session.isAdmin;
  let devices = [];
  const body = h('div');
  const sw = h('label.check', h('input', { type: 'checkbox', checked: mine, onchange: (e) => { mine = e.target.checked; load(); } }), '只看我的');
  mount(el, h('div.row', h('b', '有效租约'), sw, h('div.grow'), h('button.btn.btn-sm', { onclick: () => load() }, '刷新')), body);
  const label = (id) => { const d = devices.find((x) => x.id === id); return d ? (d.alias || `${d.brand} ${d.model}`) : `#${id}`; };
  let tick = 0;
  async function load() {
    if (!body.firstChild) mount(body, loadingView());
    try {
      const [ls, ds] = await Promise.all([listLeases({ mine }), devices.length ? devices : fetchAllDevices()]);
      devices = ds;
      const list = ls || [];
      if (!list.length) { mount(body, emptyView('没有有效租约')); return; }
      const rows = list.map((l) => {
        const remain = h('span');
        const own = l.holder === session.user?.username;
        return { l, remain, tr: h('tr',
          h('td', label(l.deviceId)), h('td', l.holder), h('td', PURPOSE_TEXT[l.purpose] || l.purpose),
          h('td', fmtTime(l.createdAt)), h('td', remain),
          h('td.ops',
            own && l.purpose === 'manual' ? h('a.btn.btn-xs', { href: `#/remote/${l.deviceId}` }, '打开') : null,
            own ? h('button.btn.btn-xs', { onclick: async () => { try { await renew(l.id); toast('已续期', 'ok'); load(); } catch (e) { toastError(e); } } }, '续期') : null,
            own || session.isAdmin ? h('button.btn.btn-xs.btn-danger-ghost', { onclick: () => doRelease(l, own) }, own ? '释放' : '强制释放') : null)) };
      });
      const paint = () => rows.forEach((r) => { r.remain.textContent = fmtRemain(r.l.expiresAt); });
      paint();
      clearInterval(tick); tick = setInterval(paint, 1000);
      mount(body, h('table.table', h('thead', h('tr', ['设备', '占用人', '用途', '开始', '剩余', ''].map((t) => h('th', t)))), h('tbody', rows.map((r) => r.tr))));
    } catch (e) { mount(body, errorView(e, load)); }
  }
  async function doRelease(l, own) {
    const ok = await confirmDialog({ title: own ? '释放设备' : '强制释放', message: own ? `释放 ${label(l.deviceId)}？` : `强制释放 ${l.holder} 在 ${label(l.deviceId)} 上的租约？对方会被断开（提示「已被管理员释放」），并写入审计。`, danger: true, okText: own ? '释放' : '强制释放' });
    if (!ok) return;
    try { await release(l.id); toast('已释放', 'ok'); load(); } catch (e) { toastError(e); }
  }
  const offs = ['lease.acquired', 'lease.released'].map((t) => on(`event:${t}`, () => load()));
  load();
  return () => { clearInterval(tick); offs.forEach((f) => f()); };
}
