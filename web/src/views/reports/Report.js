import { h, mount } from '../../lib/dom.js';
import { listRuns, getRun, cancelRun } from '../../api/runs.js';
import { listJobs } from '../../api/jobs.js';
import { artifactBlob, downloadArtifact } from '../../api/artifacts.js';
import { replaceQuery, go } from '../../lib/router.js';
import { on } from '../../lib/bus.js';
import { fmtTime, fmtDuration, fmtSize, RUN_STATUS_TEXT, ITEM_STATUS_TEXT, TRIGGER_TEXT, localInputToISO } from '../../lib/format.js';
import { pager } from '../../components/Pager.js';
import { loadingView, errorView, emptyView } from '../../components/StateView.js';
import { openModal, confirmDialog } from '../../components/Modal.js';
import { toast, toastError } from '../../components/Toast.js';

const KIND_TEXT = { screenshot: '截图', video: '录屏', logcat: '日志', stdout: 'stdout', junit: 'JUnit', perf: '性能' };
const CELL_TEXT = { pass: '通过', fail: '失败', skip: '跳过', blocked: '阻塞', none: '没跑' };

/** 测试报告（REQ-017） */
export function Report(el, { query }) {
  const f = { jobId: query.get('jobId') || '', status: query.get('status') || '', from: query.get('from') || '', to: query.get('to') || '' };
  let runId = Number(query.get('runId')) || 0;
  let page = 1, pageSize = 20;
  let refreshTimer = 0;
  let destroyed = false;
  let focusItems = null; // 矩阵点选的 runItemIds
  const blobUrls = [];

  const jobSel = h('select.select-sm', { 'aria-label': '任务', onchange: (e) => setF('jobId', e.target.value) }, h('option', { value: '' }, '全部任务'));
  const stSel = h('select.select-sm', { 'aria-label': '状态', onchange: (e) => setF('status', e.target.value) },
    h('option', { value: '' }, '全部状态'), Object.entries(RUN_STATUS_TEXT).map(([v, t]) => h('option', { value: v, selected: v === f.status }, t)));
  const from = h('input.select-sm', { type: 'date', value: f.from, 'aria-label': '开始日期', onchange: (e) => setF('from', e.target.value) });
  const to = h('input.select-sm', { type: 'date', value: f.to, 'aria-label': '结束日期', onchange: (e) => setF('to', e.target.value) });
  const runList = h('div.run-list');
  const detail = h('div.report-detail');
  mount(el, h('div.page-report',
    h('aside.report-left', h('div.panel-title', '最近任务'), h('div.filters', jobSel, stSel, h('div.row', from, h('span', '~'), to)), runList),
    detail));

  listJobs({ pageSize: 100 }).then((r) => {
    for (const j of r.items || []) jobSel.append(h('option', { value: j.id, selected: String(j.id) === f.jobId }, j.name));
  }).catch(() => {});

  function setF(k, v) { f[k] = v; page = 1; syncUrl(); loadRuns(); }
  function syncUrl() { replaceQuery('/reports', { ...f, runId: runId || '' }); }

  async function loadRuns() {
    if (!runList.firstChild) mount(runList, loadingView());
    try {
      const q = { page, pageSize, jobId: f.jobId, status: f.status,
        from: f.from ? localInputToISO(`${f.from}T00:00`) : '', to: f.to ? localInputToISO(`${f.to}T23:59:59`) : '' };
      const res = await listRuns(q);
      if (destroyed) return;
      const items = res.items || [];
      if (!items.length) {
        const any = f.jobId || f.status || f.from || f.to;
        mount(runList, emptyView(any ? '没有符合条件的记录' : '还没有测试记录'));
        if (!runId) mount(detail, emptyView('还没有测试记录，去自动化页新建任务', h('button.btn.btn-primary', { onclick: () => go('/jobs') }, '去自动化页')));
        return;
      }
      if (!runId) { runId = items[0].id; syncUrl(); loadRun(); }
      mount(runList, items.map((r) => h(`a.run-item${r.id === runId ? '.active' : ''}`, { href: '#', onclick: (e) => { e.preventDefault(); select(r.id); } },
        h('div.row', h('b.grow', `${r.jobName || '任务'} #${r.id}`), h(`span.pill.pill-${r.status}`, RUN_STATUS_TEXT[r.status] || r.status)),
        h('small.muted', `${TRIGGER_TEXT[r.trigger] || r.trigger}${r.buildNo ? ` · Build ${r.buildNo}` : ''} · ${fmtTime(r.queuedAt)}`))),
      pager({ page, pageSize, total: res.total }, (p, s) => { page = p; pageSize = s; loadRuns(); }));
    } catch (e) { mount(runList, errorView(e, loadRuns)); }
  }

  function select(id) {
    runId = id; focusItems = null; syncUrl();
    [...runList.querySelectorAll('.run-item')].forEach((a) => a.classList.toggle('active', a.textContent.includes(`#${id}`)));
    mount(detail, loadingView());
    loadRun();
  }

  async function loadRun() {
    clearTimeout(refreshTimer);
    if (!runId) return;
    if (!detail.firstChild) mount(detail, loadingView());
    try {
      const r = await getRun(runId);
      if (destroyed || r.id !== runId) return;
      renderRun(r);
      // 执行中每 5 秒刷新
      if (r.status === 'queued' || r.status === 'running') refreshTimer = setTimeout(loadRun, 5000);
    } catch (e) { mount(detail, errorView(e, loadRun)); }
  }

  function renderRun(r) {
    const m = r.metrics || {};
    const running = r.status === 'queued' || r.status === 'running';
    const latest = (r.items || []).filter((it) => it.latest !== false);
    const fails = (focusItems ? (r.items || []).filter((it) => focusItems.includes(it.id)) : latest.filter((it) => it.status === 'fail' || it.status === 'blocked'));
    mount(detail,
      h('div.report-head',
        h('h2', `${r.jobName || '任务'} · Run #${r.id}${r.buildNo ? ` · Build #${r.buildNo}` : ''}`),
        h(`span.pill.pill-${r.status}`, RUN_STATUS_TEXT[r.status] || r.status),
        h('div.grow'),
        running ? h('button.btn.btn-danger', { onclick: () => doCancel(r) }, '取消') : null,
        h('button.btn', { onclick: loadRun }, '刷新')),
      h('div.muted.small', `${TRIGGER_TEXT[r.trigger] || r.trigger}触发 · 排队 ${fmtTime(r.queuedAt, true)} · 开始 ${fmtTime(r.startedAt, true)} · 结束 ${fmtTime(r.finishedAt, true)}${running ? ' · 执行中，每 5 秒刷新' : ''}${r.message ? ` · ${r.message}` : ''}`),
      h('div.metric-cards',
        card('通过率', m.deviceCount ? `${Math.round((m.passRate || 0) * 1000) / 10}%` : '—', `${m.passed ?? 0} 通过 / ${m.failed ?? 0} 失败`),
        card('失败用例', m.failedCases ?? 0, m.casesTotal ? `共 ${m.casesTotal} 条用例` : '按设备结果统计'),
        card('设备数', m.deviceCount ?? 0),
        card('总耗时', fmtDuration(m.durationSec))),
      h('h3', '兼容性矩阵'),
      matrixView(r),
      h('h3', focusItems ? h('span', '所选格子的明细 ', h('button.btn.btn-xs', { onclick: () => { focusItems = null; renderRun(r); } }, '看全部失败')) : `失败明细（${fails.length}）`),
      fails.length ? h('div.fail-list', fails.map((it) => failItem(it))) : h('p.muted', running ? '执行中…' : '没有失败的设备 🎉'),
      h('h3', '逐台结果（含每次重试）'),
      itemsTable(r.items || []));
  }

  function card(label, value, sub) {
    return h('div.metric-card', h('div.metric-label', label), h('div.metric-value', String(value)), sub ? h('small.muted', sub) : null);
  }

  function matrixView(r) {
    const mx = r.matrix || {};
    const models = mx.models || [], oss = mx.osVersions || [];
    if (!models.length) return h('p.muted', '还没有结果');
    const cellOf = (mo, os) => (mx.cells || []).find((c) => c.model === mo && c.osVersion === os);
    return h('div.table-scroll', h('table.matrix',
      h('thead', h('tr', h('th', '机型 \\ 系统'), oss.map((o) => h('th', `Android ${o}`)))),
      h('tbody', models.map((mo) => h('tr', h('th', mo), oss.map((os) => {
        const c = cellOf(mo, os);
        const st = c?.status || 'none';
        return h(`td.mx.mx-${st}`, {
          title: `${mo} / Android ${os}：${CELL_TEXT[st]}`,
          tabindex: c?.runItemIds?.length ? 0 : -1,
          onclick: () => { if (c?.runItemIds?.length) { focusItems = c.runItemIds; renderRun(r); detail.querySelector('.fail-list')?.scrollIntoView({ behavior: 'smooth' }); } },
        }, CELL_TEXT[st]);
      }))))),
      h('div.legend', ['pass', 'skip', 'fail', 'none'].map((s) => h('span', h(`i.mx-${s}`), s === 'skip' ? '跳过 / 阻塞' : CELL_TEXT[s]))));
  }

  function failItem(it) {
    const arts = it.artifacts || [];
    const shot = arts.find((a) => a.kind === 'screenshot' && !a.expired);
    const img = shot && !it.artifactsExpired ? h('img.fail-shot', { alt: '失败截图', title: '点击查看大图' }) : null;
    if (img) {
      artifactBlob(shot.id).then((b) => { const u = URL.createObjectURL(b); blobUrls.push(u); img.src = u; img.onclick = () => openModal({ title: '失败截图', wide: true, body: h('img', { src: u, style: { maxWidth: '100%' } }) }); })
        .catch(() => img.replaceWith(h('small.muted', '截图加载失败')));
    }
    return h(`div.fail-item.st-${it.status}`,
      h('div.row', h('b', it.deviceLabel || `设备 #${it.deviceId}`), h('span.muted', `${it.model || ''} / Android ${it.osVersion || ''}`),
        h(`span.pill.pill-${it.status}`, ITEM_STATUS_TEXT[it.status] || it.status), h('span.muted', `第 ${it.attempt} 次`)),
      h('div.small', `失败时间：${fmtTime(it.failedAt || it.finishedAt, true)}${it.exitCode != null ? ` · 退出码 ${it.exitCode}` : ''}${it.casesTotal ? ` · 用例 ${it.casesFailed}/${it.casesTotal} 失败` : ''}`),
      it.message ? h('pre.err-pre', it.message) : null,
      h('div.row', img,
        it.artifactsExpired ? h('span.muted', '证据已过期') : h('div.arts', arts.length ? arts.map((a) => artLink(a)) : h('small.muted', '没有证据'))));
  }

  const artLink = (a) => a.expired
    ? h('span.muted.small', `${KIND_TEXT[a.kind] || a.kind}（证据已过期）`)
    : h('button.btn.btn-xs', { title: `${a.name || ''} ${fmtSize(a.size)}`, onclick: () => downloadArtifact(a).catch(toastError) }, `${KIND_TEXT[a.kind] || a.kind} ↓`);

  function itemsTable(items) {
    if (!items.length) return h('p.muted', '还没有分配设备');
    return h('div.table-scroll', h('table.table',
      h('thead', h('tr', ['设备', '机型 / 系统', '尝试', '状态', '用例', '开始', '结束', '原因', '证据'].map((t) => h('th', t)))),
      h('tbody', items.map((it) => h(`tr${it.latest === false ? '.row-dim' : ''}${it.status === 'fail' ? '.row-fail' : ''}`,
        h('td', it.deviceLabel || `#${it.deviceId}`),
        h('td', `${it.model || ''} / ${it.osVersion || ''}`),
        h('td', `第 ${it.attempt} 次${it.latest === false ? '（已重试）' : ''}`),
        h('td', h(`span.pill.pill-${it.status}`, ITEM_STATUS_TEXT[it.status] || it.status)),
        h('td', it.casesTotal ? `${it.casesTotal - it.casesFailed}/${it.casesTotal}` : '—'),
        h('td', fmtTime(it.startedAt, true)), h('td', fmtTime(it.finishedAt, true)),
        h('td.msg', it.message || ''),
        h('td', it.artifactsExpired ? h('span.muted.small', '证据已过期') : (it.artifacts || []).map((a) => artLink(a))))))));
  }

  async function doCancel(r) {
    if (!(await confirmDialog({ title: '取消执行', message: `确定取消 Run #${r.id}？正在跑的进程会在 10 秒内停止并释放设备。`, danger: true, okText: '取消执行' }))) return;
    try { await cancelRun(r.id); toast('已取消', 'ok'); loadRun(); loadRuns(); } catch (e) { toastError(e); }
  }

  let evTimer = 0;
  const off = on('event:run.progress', (d) => {
    clearTimeout(evTimer);
    evTimer = setTimeout(() => { loadRuns(); if (d?.runId === runId) loadRun(); }, 800);
  });
  const offNet = on('net', (online) => { if (online) { loadRuns(); loadRun(); } });

  loadRuns();
  if (runId) loadRun();

  return () => {
    destroyed = true;
    clearTimeout(refreshTimer); clearTimeout(evTimer);
    off(); offNet();
    blobUrls.forEach((u) => URL.revokeObjectURL(u));
  };
}
