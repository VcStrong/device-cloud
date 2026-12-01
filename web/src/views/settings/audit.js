import { h, mount } from '../../lib/dom.js';
import { listAuditLogs, exportAuditCsv } from '../../api/audit.js';
import { fmtTime, localInputToISO } from '../../lib/format.js';
import { pager } from '../../components/Pager.js';
import { loadingView, errorView, emptyView } from '../../components/StateView.js';
import { toastError } from '../../components/Toast.js';

/** 操作审计（admin；member 打开返回 403，REQ-018） */
export function AuditTab(el) {
  let page = 1, pageSize = 20;
  const actor = h('input.search', { placeholder: '用户 / Token', 'aria-label': '用户' });
  const deviceId = h('input.search', { placeholder: '设备 ID', type: 'number', 'aria-label': '设备' });
  const action = h('input.search', { placeholder: '操作，例如 lease.acquire', 'aria-label': '操作' });
  const from = h('input', { type: 'datetime-local', 'aria-label': '开始' });
  const to = h('input', { type: 'datetime-local', 'aria-label': '结束' });
  const body = h('div');
  const q = () => ({ actor: actor.value.trim(), deviceId: deviceId.value, action: action.value.trim(), from: localInputToISO(from.value), to: localInputToISO(to.value) });
  mount(el,
    h('form.filter-bar', { onsubmit: (e) => { e.preventDefault(); page = 1; load(); } },
      actor, deviceId, action, from, h('span', '~'), to,
      h('button.btn.btn-sm.btn-primary', { type: 'submit' }, '查询'),
      h('button.btn.btn-sm', { type: 'button', onclick: () => exportAuditCsv(q()).catch(toastError) }, '导出 CSV')),
    h('p.muted.small', '审计只能追加，不能改也不能删，保留 180 天。'),
    body);
  async function load() {
    mount(body, loadingView());
    try {
      const res = await listAuditLogs({ ...q(), page, pageSize });
      const items = res.items || [];
      if (!items.length) { mount(body, emptyView('没有符合条件的审计记录')); return; }
      mount(body, h('div.table-scroll', h('table.table', h('thead', h('tr', ['时间', '操作人', '来源 IP', '操作', '设备', '参数摘要', '结果'].map((t) => h('th', t)))),
        h('tbody', items.map((a) => h(`tr${a.result && a.result !== 'ok' ? '.row-warn' : ''}`,
          h('td', fmtTime(a.at, true)), h('td', `${a.actor || a.actorId}${a.actorType === 'token' ? '（Token）' : ''}`), h('td.mono', a.ip || ''),
          h('td.mono', a.action), h('td', a.deviceId || ''), h('td.msg.mono.small', a.params || ''), h('td', a.result || '')))))),
      pager({ page, pageSize, total: res.total }, (p, s) => { page = p; pageSize = s; load(); }));
    } catch (e) { mount(body, errorView(e, load)); }
  }
  load();
  return undefined;
}
