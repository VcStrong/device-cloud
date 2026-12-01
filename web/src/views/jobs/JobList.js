import { h, mount } from '../../lib/dom.js';
import { listJobs, deleteJob, triggerJob } from '../../api/jobs.js';
import { cancelRun } from '../../api/runs.js';
import { go } from '../../lib/router.js';
import { on } from '../../lib/bus.js';
import { session } from '../../lib/session.js';
import { fmtTime, RUN_STATUS_TEXT, TRIGGER_TEXT } from '../../lib/format.js';
import { pager } from '../../components/Pager.js';
import { loadingView, errorView, emptyView } from '../../components/StateView.js';
import { openModal, confirmDialog } from '../../components/Modal.js';
import { toast, toastError } from '../../components/Toast.js';
import { apkPicker } from '../../components/ApkPicker.js';

export function matchSummary(m = {}) {
  if (m.deviceIds?.length) return `指定 ${m.deviceIds.length} 台`;
  const parts = [];
  if (m.tags?.length) parts.push(`标签 ${m.tags.join('/')}`);
  if (m.brands?.length) parts.push(`品牌 ${m.brands.join('/')}`);
  if (m.minSdk || m.maxSdk) parts.push(`SDK ${m.minSdk || '…'}~${m.maxSdk || '…'}`);
  return `${parts.join('，') || '全部设备'}${m.count ? ` 取 ${m.count} 台` : ''}`;
}

/** 自动化任务列表（REQ-015） */
export function JobList(el) {
  let page = 1, pageSize = 20;
  const body = h('div');
  mount(el, h('div.page',
    h('div.page-head', h('h2', '自动化测试'), h('div.grow'),
      session.isAdmin ? h('button.btn.btn-primary', { onclick: () => go('/jobs/new') }, '新建任务') : h('small.muted', '只有管理员能新建 / 修改任务，成员可以触发已有任务')),
    body));

  async function load() {
    if (!body.firstChild) mount(body, loadingView());
    try {
      const res = await listJobs({ page, pageSize });
      const items = res.items || [];
      if (!items.length) {
        mount(body, emptyView('还没有自动化任务', session.isAdmin ? h('button.btn.btn-primary', { onclick: () => go('/jobs/new') }, '新建任务') : null));
        return;
      }
      mount(body,
        h('table.table',
          h('thead', h('tr', ['名称', 'Key', '设备匹配', '优先级', '定时', '下次触发', '最近一次', ''].map((t) => h('th', t)))),
          h('tbody', items.map((j) => {
            const r = j.lastRun;
            const active = r && (r.status === 'queued' || r.status === 'running');
            return h('tr',
              h('td', h('a', { href: `#/jobs/${j.id}` }, j.name)),
              h('td.mono', j.key),
              h('td', matchSummary(j.match)),
              h('td', `P${j.priority}`),
              h('td.mono', j.cron || '—'),
              h('td', j.cron ? fmtTime(j.nextRunAt) : '—'),
              h('td', r ? h('a', { href: `#/reports?runId=${r.id}` }, h(`span.pill.pill-${r.status}`, RUN_STATUS_TEXT[r.status] || r.status), ` #${r.id} · ${TRIGGER_TEXT[r.trigger] || r.trigger} · ${fmtTime(r.queuedAt)}`) : h('span.muted', '没跑过')),
              h('td.ops',
                h('button.btn.btn-xs.btn-primary', { onclick: () => triggerDialog(j) }, '触发'),
                active ? h('button.btn.btn-xs.btn-danger-ghost', { onclick: () => doCancel(r.id) }, '取消') : null,
                h('button.btn.btn-xs', { onclick: () => go(`/reports?jobId=${j.id}`) }, '报告'),
                session.isAdmin ? h('button.btn.btn-xs', { onclick: () => go(`/jobs/${j.id}`) }, '编辑') : null,
                session.isAdmin ? h('button.btn.btn-xs.btn-danger-ghost', { onclick: () => doDelete(j) }, '删除') : null));
          }))),
        pager({ page, pageSize, total: res.total }, (p, s) => { page = p; pageSize = s; load(); }));
    } catch (e) { mount(body, errorView(e, load)); }
  }

  async function doDelete(j) {
    if (!(await confirmDialog({ title: '删除任务', message: `确定删除任务「${j.name}」？历史报告保留。`, danger: true, okText: '删除' }))) return;
    try { await deleteJob(j.id); toast('已删除', 'ok'); load(); } catch (e) { toastError(e); }
  }
  async function doCancel(runId) {
    if (!(await confirmDialog({ title: '取消执行', message: `确定取消 Run #${runId}？正在跑的进程会在 10 秒内停止并释放设备。`, danger: true, okText: '取消执行' }))) return;
    try { await cancelRun(runId); toast('已取消', 'ok'); load(); } catch (e) { toastError(e); }
  }

  let t = 0;
  const off = on('event:run.progress', (d) => { if (d?.finished || !d?.itemId) { clearTimeout(t); t = setTimeout(load, 500); } });
  const offNet = on('net', (online) => { if (online) load(); });
  load();
  return () => { off(); offNet(); clearTimeout(t); };
}

/** 手动触发：可覆盖参数、换 APK */
export function triggerDialog(j) {
  const rows = h('div.kv-edit');
  const addRow = (k = '', v = '') => rows.append(h('div.row', h('input', { placeholder: '参数名', value: k }), h('input', { placeholder: '值', value: v }), h('button.icon-btn', { type: 'button', onclick: (e) => e.target.parentElement.remove() }, '×')));
  for (const [k, v] of Object.entries(j.params || {})) addRow(k, v);
  const useApk = h('input', { type: 'checkbox' });
  const picker = apkPicker(j.apkId);
  picker.el.hidden = true;
  useApk.onchange = () => { picker.el.hidden = !useApk.checked; };
  const err = h('p.form-err');
  const ok = h('button.btn.btn-primary', {
    onclick: async () => {
      const params = {};
      for (const r of rows.children) { const [k, v] = r.querySelectorAll('input'); if (k.value.trim()) params[k.value.trim()] = v.value; }
      const body = { params };
      if (useApk.checked) { const a = picker.value(); if (!a) { err.textContent = '请选择 APK'; return; } body.apkId = a.id; }
      ok.disabled = true;
      try {
        const { runId } = await triggerJob(j.id, body);
        m.close();
        toast(`已排队：Run #${runId}`, 'ok');
        go(`/reports?runId=${runId}`);
      } catch (e) { err.textContent = e.message; ok.disabled = false; }
    },
  }, '触发');
  const m = openModal({ title: `触发任务 · ${j.name}`, wide: true, body: h('div.form',
    h('div.field', h('span', '参数（覆盖任务默认值）'), rows, h('button.btn.btn-xs', { type: 'button', onclick: () => addRow() }, '+ 参数')),
    h('label.check', useApk, '这次换一个 APK'), picker.el, err),
  footer: [h('button.btn', { onclick: () => m.close() }, '取消'), ok] });
}
