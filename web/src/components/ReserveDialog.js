import { h } from '../lib/dom.js';
import { openModal } from './Modal.js';
import { createReservation, listReservations } from '../api/reservations.js';
import { deviceLabel, fmtTime, toLocalInput, localInputToISO } from '../lib/format.js';
import { toast } from './Toast.js';

/** 预约（15 分钟~8 小时，最多提前 7 天；重叠返回 40903，REQ-007） */
export async function reserveDialog(d, onDone) {
  const now = new Date();
  now.setMinutes(Math.ceil((now.getMinutes() + 5) / 15) * 15, 0, 0);
  const start = h('input', { type: 'datetime-local', value: toLocalInput(now), min: toLocalInput(new Date()) });
  const end = h('input', { type: 'datetime-local', value: toLocalInput(new Date(now.getTime() + 3600e3)) });
  const err = h('p.form-err');
  const list = h('div.resv-list', h('small.muted', '加载已有预约…'));
  listReservations({ deviceId: d.id, from: new Date().toISOString() }).then((items) => {
    const act = (items || []).filter((r) => ['pending', 'active', 'waiting'].includes(r.status));
    list.replaceChildren(act.length ? h('ul', act.map((r) => h('li', `${fmtTime(r.startAt)} ~ ${fmtTime(r.endAt)} · ${r.username || ''}`))) : h('small.muted', '这台设备暂无预约'));
  }).catch(() => list.replaceChildren());
  const ok = h('button.btn.btn-primary', {
    onclick: async () => {
      err.textContent = '';
      const s = new Date(start.value), e = new Date(end.value);
      const mins = (e - s) / 60000;
      if (Number.isNaN(s.getTime()) || Number.isNaN(e.getTime())) { err.textContent = '请选择开始和结束时间'; return; }
      if (s.getTime() < Date.now() - 60e3) { err.textContent = '开始时间不能早于现在'; return; }
      if (!(mins >= 15)) { err.textContent = '预约时长最短 15 分钟'; return; }
      if (mins > 480) { err.textContent = '预约时长最长 8 小时'; return; }
      if (s - Date.now() > 7 * 86400e3) { err.textContent = '最多提前 7 天预约'; return; }
      ok.disabled = true;
      try {
        await createReservation(d.id, localInputToISO(start.value), localInputToISO(end.value));
        toast('预约成功', 'ok');
        m.close();
        onDone?.();
      } catch (ex) {
        err.textContent = ex.code === 40903 ? `时间段和已有预约重叠：${ex.message}` : ex.message;
        ok.disabled = false;
      }
    },
  }, '预约');
  const m = openModal({
    title: `预约设备 · ${deviceLabel(d)}`,
    body: h('div.form',
      h('label.field', h('span', '开始时间'), start),
      h('label.field', h('span', '结束时间'), end),
      h('small.muted', '最短 15 分钟、最长 8 小时、最多提前 7 天；开始前 5 分钟内别人不能新租这台设备。'),
      h('div.field', h('span', '已有预约'), list),
      err),
    footer: [h('button.btn', { onclick: () => m.close() }, '取消'), ok],
  });
}
