import { h, mount } from '../../lib/dom.js';
import { createSession, getSession, endSession, endSessionKeepalive, execute } from '../../api/groupSessions.js';
import { listTemplates, getTemplate, createTemplate, updateTemplate, rollbackTemplate, deleteTemplate } from '../../api/templates.js';
import { listGroups } from '../../api/groups.js';
import { artifactBlob, downloadArtifact } from '../../api/artifacts.js';
import { ReconnectingWS } from '../../lib/ws.js';
import { on } from '../../lib/bus.js';
import { go } from '../../lib/router.js';
import { deviceLabel, fmtTime } from '../../lib/format.js';
import { unavailableReason } from '../../lib/devices.js';
import { statusDot } from '../../components/StatusDot.js';
import { openModal, confirmDialog, formDialog } from '../../components/Modal.js';
import { aiGenerate, aiConfirm } from '../../api/m3m4.js';
import { toast, toastError } from '../../components/Toast.js';
import { loadingView, errorView, emptyView } from '../../components/StateView.js';
import { apkPicker } from '../../components/ApkPicker.js';
import { createScreen } from '../remote/Screen.js';
import { fetchAllDevices } from '../devices/DeviceWall.js';

const STEP_TEXT = { tap: '点击', swipe: '滑动', longPress: '长按', text: '输入文本', key: '按键', wait: '等待', screenshot: '截图', launchApp: '启动 App', install: '安装 APK' };
const KEY_TEXT = { back: '返回', home: 'Home', recents: '最近任务', power: '电源', volumeUp: '音量+', volumeDown: '音量−' };
const RES_TEXT = { ok: '成功', failed: '失败', timeout: '超时', skipped: '跳过' };
const DEFAULT_SETTINGS = { concurrency: 10, normalize: true, failPolicy: 'isolate', stepTimeoutSec: 10 };

export function stepSummary(s) {
  const p = (v) => (v == null ? '?' : String(Math.round(Number(v) * 10000) / 10000)); // 和实际发送的一致：最多 4 位小数
  switch (s.type) {
    case 'tap': return `点击 (${p(s.x)}, ${p(s.y)})`;
    case 'longPress': return `长按 (${p(s.x)}, ${p(s.y)}) ${s.durationMs || 800}ms`;
    case 'swipe': return `滑动 (${p(s.x)}, ${p(s.y)}) → (${p(s.x2)}, ${p(s.y2)})`;
    case 'text': return `输入「${s.text || ''}」`;
    case 'key': return `按键 ${KEY_TEXT[s.key] || s.key}`;
    case 'wait': return `等待 ${((s.durationMs || 0) / 1000).toFixed(1)}s`;
    case 'screenshot': return '截图';
    case 'launchApp': return `启动 ${s.package || ''}`;
    case 'install': return `安装 APK #${s.apkId || ''}${s.label ? ' ' + s.label : ''}`;
    default: return s.type;
  }
}

/** 群控编排（REQ-013）+ 模板（REQ-014）+ 批量入口 */
export function GroupControl(el, { query }) {
  const preset = (query.get('devices') || '').split(',').map(Number).filter(Boolean);
  const st = {
    devices: [], groups: [], groupFilter: '',
    selected: new Set(preset),
    master: preset[0] || 0,
    settings: { ...DEFAULT_SETTINGS },
    steps: [],
    template: null, // {id, version, name, dirty}
    mode: 'sync',   // sync | orchestrate
    session: null,
    syncLog: [],    // [{seq, action, results:{deviceId:{status,message}}, done}]
  };
  let screen = null;
  let gws = null;
  let gseq = 0;
  let pollTimer = 0;
  let destroyed = false;
  const disposers = [];

  const left = h('aside.gc-left');
  const center = h('div.gc-center');
  const right = h('aside.gc-right');
  const bottom = h('div.gc-bottom');
  mount(el, h('div.page-group', h('div.gc-body', left, center, right), bottom));

  // ================= 左：设备组勾选 =================
  async function loadDevices() {
    mount(left, loadingView());
    try {
      const [devs, groups] = await Promise.all([fetchAllDevices(), listGroups().catch(() => [])]);
      if (destroyed) return;
      st.devices = devs; st.groups = groups;
      if (!st.master || !st.selected.has(st.master)) st.master = [...st.selected][0] || 0;
      renderLeft();
      renderBottom();
    } catch (e) { mount(left, errorView(e, loadDevices)); }
  }

  function renderLeft() {
    const locked = !!st.session;
    const list = st.devices.filter((d) => !st.groupFilter || (d.groupIds || []).includes(Number(st.groupFilter)));
    const sess = st.session;
    const devState = (id) => sess?.devices?.find((x) => x.deviceId === id);
    mount(left,
      h('div.panel-title', `设备组 · 已选 ${st.selected.size} / ${st.devices.length}`),
      h('div.row',
        h('select.select-sm', { disabled: locked, 'aria-label': '分组', onchange: (e) => { st.groupFilter = e.target.value; renderLeft(); } },
          h('option', { value: '' }, '全部设备'), st.groups.map((g) => h('option', { value: g.id, selected: String(g.id) === st.groupFilter }, `${g.name}（${g.deviceCount ?? 0}）`))),
        locked ? null : h('button.btn.btn-xs', { onclick: () => { list.filter((d) => !unavailableReason(d)).forEach((d) => st.selected.add(d.id)); fixMaster(); renderLeft(); renderBottom(); } }, '全选可用'),
        locked ? null : h('button.btn.btn-xs', { onclick: () => { st.selected.clear(); st.master = 0; renderLeft(); renderBottom(); } }, '清空')),
      list.length ? h('div.gc-devlist', list.map((d) => {
        const ds = devState(d.id);
        const why = unavailableReason(d);
        const kicked = ds && !ds.active;
        return h(`div.gc-dev${kicked ? '.kicked' : ''}${st.master === d.id ? '.master' : ''}`,
          h('input', { type: 'checkbox', checked: st.selected.has(d.id), disabled: locked || (!!why && !st.selected.has(d.id)), 'aria-label': deviceLabel(d),
            onchange: (e) => { if (e.target.checked) st.selected.add(d.id); else st.selected.delete(d.id); fixMaster(); renderLeft(); renderBottom(); } }),
          statusDot(d.status, ''),
          h('div.grow', h('div', deviceLabel(d)), h('small.muted', kicked ? `已踢出：${ds.kicked || '执行失败'}` : why || `Android ${d.androidVersion}`)),
          st.selected.has(d.id) ? h('label.master-pick', { title: '设为样机' },
            h('input', { type: 'radio', name: 'master', checked: st.master === d.id, disabled: locked, onchange: () => { st.master = d.id; renderLeft(); renderBottom(); } }), '样机') : null);
      })) : emptyView('没有设备'));
  }
  function fixMaster() { if (!st.selected.has(st.master)) st.master = [...st.selected][0] || 0; }

  // ================= 中：样机画面 + 动作面板 =================
  function renderCenter() {
    screen?.close(); screen = null;
    const sess = st.session;
    const master = st.devices.find((d) => d.id === st.master);
    const modeSw = h('div.seg',
      ['sync', 'orchestrate'].map((m) => h(`button.seg-btn${st.mode === m ? '.active' : ''}`, { onclick: () => { st.mode = m; renderCenter(); } }, m === 'sync' ? '同步模式' : '编排模式')));
    const hint = h('small.muted', st.mode === 'sync' ? '在样机上操作，实时广播给其他设备' : '在样机上点 / 滑会加进右侧步骤序列，编好后点「执行」');
    const actions = h('div.action-panel', Object.entries(STEP_TEXT).filter(([k]) => k !== 'longPress').map(([k, t]) => h('button.btn.btn-sm', { onclick: () => addStepDialog(k) }, t)));
    let screenBox;
    if (!sess) {
      screenBox = h('div.screen-placeholder', master ? h('div', h('p', `样机：${deviceLabel(master)}`), h('p.muted', '点下方「开始群控」申请所有设备的租约后显示画面')) : h('p.muted', '先在左侧勾选设备并选一台样机'));
    } else {
      const md = sess.devices.find((x) => x.master) || sess.devices.find((x) => x.deviceId === sess.masterDeviceId);
      screen = createScreen({
        deviceId: sess.masterDeviceId,
        leaseId: () => md?.leaseId,
        compact: true,
        onGesture: (g) => {
          if (st.mode === 'sync') broadcast(g);
          else addStep(g);
        },
        onFatal: (code, reason) => { if (code === 4403) toast(reason || '样机租约已失效', 'warn'); },
      });
      screenBox = screen.el;
    }
    mount(center,
      h('div.row', h('b', `样机画面${master ? ' · ' + deviceLabel(master) : ''}`), h('div.grow'), modeSw),
      hint,
      h('div.gc-screen', screenBox),
      h('div.panel-title', '动作面板'),
      actions,
      st.mode === 'sync' && sess ? syncLogView() : null);
  }

  function syncLogView() {
    const box = h('div.sync-log');
    const renderLog = () => {
      if (!st.syncLog.length) { mount(box, h('small.muted', '同步操作的逐台结果会显示在这里')); return; }
      mount(box, st.syncLog.slice(-8).reverse().map((e) => {
        const rs = Object.entries(e.results);
        const bad = rs.filter(([, r]) => r.status !== 'ok');
        return h('div.sync-row',
          h('span.mono', `#${e.seq}`), h('span.grow', stepSummary(e.action)),
          e.error
            ? h('span.text-fail', `没执行：${e.error}`)
            : h('span', e.done ? `${rs.length - bad.length}/${rs.length} 成功${e.elapsedMs ? ` · ${e.elapsedMs}ms` : ''}` : `执行中 ${rs.length}…`),
          bad.length ? h('span.text-fail', { title: bad.map(([id, r]) => `${devName(id)}：${r.message || RES_TEXT[r.status]}`).join('\n') }, `失败：${bad.map(([id]) => devName(id)).join('、')}`) : null);
      }));
    };
    renderLog();
    box._render = renderLog;
    syncLogBox = box;
    return box;
  }
  let syncLogBox = null;
  const devName = (id) => deviceLabel(st.devices.find((d) => d.id === Number(id))) || `#${id}`;

  // ---------- 同步模式：/ws/group-sessions/{id} ----------
  function connectGroupWS() {
    gws?.close();
    if (!st.session) return;
    gws = new ReconnectingWS(`/ws/group-sessions/${st.session.id}`, {
      onMessage: (ev) => {
        let m; try { m = JSON.parse(ev.data); } catch { return; }
        const e = st.syncLog.find((x) => x.seq === m.seq);
        if (!e) return;
        if (m.done) {
          e.done = true; e.elapsedMs = m.elapsedMs;
          // 动作校验失败：{seq, status:'failed', message, done:true}，不带 deviceId
          if (!m.deviceId && m.status && m.status !== 'ok') { e.error = m.message || '执行失败'; toast(`同步动作没执行：${e.error}`, 'warn'); }
        }
        else if (m.deviceId) e.results[m.deviceId] = { status: m.status, message: m.message };
        syncLogBox?._render();
      },
      onFatal: (code, reason) => { if (code === 4403) { toast(reason || '群控会话已结束', 'warn'); refreshSession(); } },
    });
  }
  function broadcast(action) {
    if (!gws?.open) { toast('同步通道未连接，稍后再试', 'warn'); return; }
    const seq = ++gseq;
    st.syncLog.push({ seq, action, results: {}, done: false });
    if (st.syncLog.length > 50) st.syncLog.shift();
    gws.send({ seq, action });
    syncLogBox?._render();
  }

  // ---------- 加步骤 ----------
  function addStep(step) {
    st.steps.push(step);
    if (st.template) st.template.dirty = true;
    renderRight();
    renderBottom();
  }

  async function addStepDialog(type) {
    let step = null;
    if (type === 'screenshot') step = { type };
    else if (type === 'key') {
      const v = await formDialog({ title: '按键', fields: [{ name: 'key', label: '按键', type: 'select', value: 'back', options: Object.entries(KEY_TEXT).map(([value, label]) => ({ value, label })) }] });
      if (v) step = { type, key: v.key };
    } else if (type === 'text') {
      const v = await formDialog({ title: '输入文本', fields: [{ name: 'text', label: '文本', required: true, placeholder: '支持中文' }] });
      if (v) step = { type, text: v.text };
    } else if (type === 'wait') {
      const v = await formDialog({ title: '等待', fields: [{ name: 'sec', label: '秒', type: 'number', value: 2, min: 0.1, max: 600, required: true }] });
      if (v) step = { type, durationMs: Math.round(Number(v.sec) * 1000) };
    } else if (type === 'launchApp') {
      const v = await formDialog({ title: '启动 App', fields: [{ name: 'package', label: '包名', required: true, placeholder: 'com.example.app' }] });
      if (v) step = { type, package: v.package };
    } else if (type === 'tap') {
      const v = await formDialog({ title: '点击（归一化坐标 0~1）', fields: [{ name: 'x', label: 'x', type: 'number', value: 0.5, required: true }, { name: 'y', label: 'y', type: 'number', value: 0.5, required: true }] });
      if (v) step = { type, x: r4(v.x), y: r4(v.y) };
    } else if (type === 'swipe') {
      const v = await formDialog({ title: '滑动（归一化坐标 0~1）', fields: [
        { name: 'x', label: '起点 x', type: 'number', value: 0.5 }, { name: 'y', label: '起点 y', type: 'number', value: 0.8 },
        { name: 'x2', label: '终点 x', type: 'number', value: 0.5 }, { name: 'y2', label: '终点 y', type: 'number', value: 0.3 },
        { name: 'ms', label: '时长 ms', type: 'number', value: 300 }] });
      if (v) step = { type, x: r4(v.x), y: r4(v.y), x2: r4(v.x2), y2: r4(v.y2), durationMs: Number(v.ms) || 300 };
    } else if (type === 'install') {
      step = await new Promise((resolve) => {
        const picker = apkPicker();
        let done = false;
        const m = openModal({ title: '安装 APK', wide: true, body: picker.el, footer: [
          h('button.btn', { onclick: () => m.close() }, '取消'),
          h('button.btn.btn-primary', { onclick: () => { const a = picker.value(); if (!a) { toast('请选择 APK', 'warn'); return; } done = true; resolve({ type, apkId: a.id, label: a.label || a.package }); m.close(); } }, '确定')],
          onClose: () => { if (!done) resolve(null); } });
      });
    }
    if (!step) return;
    if (st.mode === 'sync' && st.session) broadcast(stripLocal(step));
    else addStep(step);
  }
  const r4 = (v) => Math.round(Math.min(1, Math.max(0, Number(v))) * 10000) / 10000;
  const stripLocal = (s) => { const { label, ...rest } = s; return rest; };

  // ================= 右：步骤序列 + 执行设置 + 模板 =================
  function renderRight() {
    const s = st.settings;
    const locked = !!st.session;
    const set = (k, v) => { s[k] = v; if (st.template) st.template.dirty = true; renderBottom(); };
    const stepsEl = st.steps.length ? h('ol.step-list', st.steps.map((step, i) => h('li.step',
      h('span.step-no', i + 1), h('span.grow', stepSummary(step)),
      h('button.icon-btn', { title: '上移', disabled: i === 0, onclick: () => { [st.steps[i - 1], st.steps[i]] = [st.steps[i], st.steps[i - 1]]; dirty(); } }, '↑'),
      h('button.icon-btn', { title: '下移', disabled: i === st.steps.length - 1, onclick: () => { [st.steps[i + 1], st.steps[i]] = [st.steps[i], st.steps[i + 1]]; dirty(); } }, '↓'),
      h('button.icon-btn', { title: '删除', onclick: () => { st.steps.splice(i, 1); dirty(); } }, '×')))) : emptyView('还没有步骤：切到编排模式在样机上操作，或用动作面板添加');
    mount(right,
      h('div.panel-title', '模板'),
      h('div.row',
        h('span.grow', st.template ? `${st.template.name} · v${st.template.version}${st.template.dirty ? '（已修改）' : ''}` : h('span.muted', '未加载模板')),
        h('button.btn.btn-xs', { onclick: templateDialog }, '加载模板'),
        h('button.btn.btn-xs', { onclick: aiStepsDialog }, 'AI 生成')),
      h('div.panel-title', `步骤序列（${st.steps.length}）`),
      stepsEl,
      st.steps.length ? h('button.btn.btn-xs.btn-ghost', { onclick: () => { st.steps = []; dirty(); } }, '清空步骤') : null,
      h('div.panel-title', '执行设置'),
      h('div.form.compact',
        h('label.field.inline', h('span', '并发上限'), h('input', { type: 'number', min: 1, max: 30, value: s.concurrency, disabled: locked, onchange: (e) => set('concurrency', clampInt(e.target.value, 1, 30, 10)) })),
        h('label.check', h('input', { type: 'checkbox', checked: s.normalize, disabled: locked, onchange: (e) => set('normalize', e.target.checked) }), '坐标归一化'),
        h('label.field.inline', h('span', '失败策略'), h('select', { disabled: locked, onchange: (e) => set('failPolicy', e.target.value) },
          h('option', { value: 'isolate', selected: s.failPolicy === 'isolate' }, '隔离继续（踢出失败的那台）'),
          h('option', { value: 'stopAll', selected: s.failPolicy === 'stopAll' }, '全部停止'))),
        h('label.field.inline', h('span', '单步超时（秒）'), h('input', { type: 'number', min: 1, max: 600, value: s.stepTimeoutSec, disabled: locked, onchange: (e) => set('stepTimeoutSec', clampInt(e.target.value, 1, 600, 10)) })),
        locked ? h('small.muted', '执行设置在开始群控时确定；要改请退出群控后重新开始') : null),
      st.session ? resultsView() : null);
  }
  function dirty() { if (st.template) st.template.dirty = true; renderRight(); renderBottom(); }
  const clampInt = (v, a, b, d) => { const n = parseInt(v, 10); return Number.isFinite(n) ? Math.min(b, Math.max(a, n)) : d; };

  // ---------- 执行结果：每台每步 + 最后一张截图 ----------
  function resultsView() {
    const sess = st.session;
    const ex = (sess.executions || [])[sess.executions.length - 1];
    if (!ex) return h('div', h('div.panel-title', '执行结果'), h('small.muted', '还没有执行'));
    const devs = sess.devices || [];
    const cell = (devId, idx) => (ex.results || []).find((r) => r.deviceId === devId && r.stepIndex === idx);
    const shots = new Map((ex.finalScreenshots || []).map((r) => [r.deviceId, r]));
    return h('div.gc-results',
      h('div.panel-title', `执行结果 · ${{ running: '执行中', done: '已完成', stopped: '已停止', canceled: '已取消' }[ex.status] || ex.status}`),
      h('div.table-scroll', h('table.table.result-table',
        h('thead', h('tr', h('th', '设备'), ex.steps.map((s, i) => h('th', { title: stepSummary(s) }, i + 1)), h('th', '截图'))),
        h('tbody', devs.map((d) => h(`tr${d.active ? '' : '.row-fail'}`,
          h('td', h('div', d.label || devName(d.deviceId)), d.active ? null : h('small.text-fail', `踢出：${d.kicked || ''}`)),
          ex.steps.map((s, i) => {
            const r = cell(d.deviceId, i);
            return h(`td.res.res-${r ? r.status : 'none'}`, { title: r ? `${RES_TEXT[r.status] || r.status}${r.message ? '：' + r.message : ''}` : '未执行' }, r ? (r.status === 'ok' ? '✓' : r.status === 'skipped' ? '–' : '✗') : '');
          }),
          h('td', thumb(shots.get(d.deviceId)))))))));
  }
  const thumbCache = new Map();
  function thumb(r) {
    const a = r?.artifact;
    if (!a) return h('small.muted', r?.message ? '无' : '');
    const img = h('img.res-thumb', { alt: '最后一张截图', title: '点击下载原图', onclick: () => downloadArtifact(a).catch(toastError) });
    if (thumbCache.has(a.id)) img.src = thumbCache.get(a.id);
    else artifactBlob(a.id).then((b) => { const u = URL.createObjectURL(b); thumbCache.set(a.id, u); img.src = u; }).catch(() => { img.replaceWith(h('small.muted', a.expired ? '证据已过期' : '加载失败')); });
    return img;
  }

  // ---------- 模板（REQ-014）----------
  // AI 生成步骤：自然语言 → 待确认 → 人工确认后才加入序列（REQ-025）
  async function aiStepsDialog() {
    if (locked()) { toast('会话执行中不能改步骤', 'warn'); return; }
    const v = await formDialog({
      title: 'AI 生成测试步骤',
      fields: [{ name: 'prompt', label: '描述要做什么', type: 'textarea', required: true,
        placeholder: '每行一步，例如：\n点击(0.5,0.3)\n等待2秒\n输入“测试123”\n返回\n截图' }],
      submit: async (vals) => {
        const r = await aiGenerate(vals.prompt);
        if (r.unknown?.length) toast(`有 ${r.unknown.length} 行未识别，已忽略`, 'warn', 6000);
        const ok = await confirmDialog({
          title: '确认 use AI 生成的步骤',
          message: `生成 ${r.steps.length} 步：${r.steps.map((x) => x.type).join(' → ')}。确认后才加入序列并执行。`,
        });
        if (!ok) return;
        if (r.id) await aiConfirm(r.id);
        st.steps = r.steps;
        dirty();
        toast(`已加入 ${r.steps.length} 步（需人工确认后才能执行）`, 'ok');
      },
    });
    void v;
  }

  async function templateDialog() {
    const body = h('div', loadingView());
    const m = openModal({ title: '群控模板', wide: true, body });
    async function load() {
      try {
        const list = (await listTemplates()) || [];
        if (!list.length) { mount(body, emptyView('还没有模板：编好步骤后点「保存为模板」')); return; }
        mount(body, h('table.table', h('thead', h('tr', h('th', '名称'), h('th', '当前版本'), h('th', '更新'), h('th', ''))),
          h('tbody', list.map((t) => h('tr', h('td', t.name), h('td', `v${t.currentVersion ?? t.version}`), h('td', fmtTime(t.updatedAt || t.createdAt)),
            h('td.ops',
              h('button.btn.btn-xs.btn-primary', { onclick: async () => { await loadTemplate(t.id); m.close(); } }, '加载'),
              h('button.btn.btn-xs', { onclick: () => versionsDialog(t.id, load) }, '历史版本'),
              h('button.btn.btn-xs.btn-danger-ghost', { onclick: async () => {
                if (!(await confirmDialog({ title: '删除模板', message: `确定删除模板「${t.name}」？已有执行记录仍能看到当时的步骤。`, danger: true, okText: '删除' }))) return;
                try { await deleteTemplate(t.id); toast('已删除', 'ok'); if (st.template?.id === t.id) st.template = null; renderRight(); load(); } catch (e) { toastError(e); }
              } }, '删除')))))));
      } catch (e) { mount(body, errorView(e, load)); }
    }
    load();
  }
  async function loadTemplate(id, version) {
    try {
      const t = await getTemplate(id, version);
      st.steps = (t.steps || []).map((s) => ({ ...s }));
      if (!st.session) st.settings = { ...DEFAULT_SETTINGS, ...(t.settings || {}) };
      st.template = { id: t.id, version: t.version, name: t.name, dirty: false };
      toast(`已加载模板「${t.name}」v${t.version}`, 'ok');
      if (st.session && t.settings) toast('群控已开始，模板的执行设置不会改动本次会话', 'info');
      renderRight(); renderBottom();
    } catch (e) { toastError(e); }
  }
  async function versionsDialog(id, reload) {
    const body = h('div', loadingView());
    const m = openModal({ title: '历史版本', wide: true, body });
    try {
      const t = await getTemplate(id);
      const vs = (t.versions || []).slice().sort((a, b) => b.version - a.version);
      mount(body, h('table.table', h('thead', h('tr', h('th', '版本'), h('th', '名称'), h('th', '保存人'), h('th', '时间'), h('th', ''))),
        h('tbody', vs.map((v) => h('tr', h('td', `v${v.version}${v.version === t.currentVersion ? '（当前）' : ''}`), h('td', v.name), h('td', v.createdBy || ''), h('td', fmtTime(v.createdAt)),
          h('td.ops',
            h('button.btn.btn-xs', { onclick: async () => { await loadTemplate(id, v.version); m.close(); } }, '加载这个版本'),
            v.version === t.currentVersion ? null : h('button.btn.btn-xs', { onclick: async () => {
              if (!(await confirmDialog({ title: '回滚模板', message: `回滚到 v${v.version}？会生成一个新版本，内容和 v${v.version} 一样。` }))) return;
              try { const nt = await rollbackTemplate(id, v.version, t.name, t.steps); toast(`已回滚，生成 v${nt.currentVersion ?? nt.version}`, 'ok'); m.close(); reload?.(); } catch (e) { toastError(e); }
            } }, '回滚到此版')))))));
    } catch (e) { mount(body, errorView(e)); }
  }
  async function saveTemplate() {
    if (!st.steps.length) { toast('还没有步骤', 'warn'); return; }
    const steps = st.steps.map(stripLocal);
    if (st.template) {
      const choice = await new Promise((resolve) => {
        const m = openModal({ title: '保存为模板', body: h('p', `模板「${st.template.name}」已加载，要保存成它的新版本，还是另存为新模板？`), footer: [
          h('button.btn', { onclick: () => { resolve('new'); m.close(); } }, '另存为新模板'),
          h('button.btn.btn-primary', { onclick: () => { resolve('update'); m.close(); } }, '保存为新版本')], onClose: () => resolve(null) });
      });
      if (!choice) return;
      if (choice === 'update') {
        try {
          const t = await updateTemplate(st.template.id, { name: st.template.name, steps, settings: st.settings });
          st.template = { id: t.id, version: t.version || t.currentVersion, name: t.name, dirty: false };
          toast(`已保存为 v${st.template.version}`, 'ok'); renderRight(); renderBottom();
        } catch (e) { toastError(e); }
        return;
      }
    }
    const v = await formDialog({ title: '保存为新模板', fields: [{ name: 'name', label: '模板名称', required: true, placeholder: '例如 登录兼容性回归' }] });
    if (!v) return;
    try {
      const t = await createTemplate({ name: v.name, steps, settings: st.settings });
      st.template = { id: t.id, version: t.version || t.currentVersion || 1, name: t.name, dirty: false };
      toast('模板已保存', 'ok'); renderRight(); renderBottom();
    } catch (e) { toastError(e); }
  }

  // ================= 底部：开始 / 执行 / 退出 =================
  function renderBottom() {
    const sess = st.session;
    const master = st.devices.find((d) => d.id === (sess?.masterDeviceId || st.master));
    const n = sess ? sess.active : st.selected.size;
    const running = sess?.running;
    mount(bottom,
      h('span', `样机：${master ? deviceLabel(master) : '未选'}`), h('span.sep', '｜'),
      h('span', sess ? `同步至 ${sess.active}/${sess.selected} 台` : `已选 ${st.selected.size} 台`), h('span.sep', '｜'),
      h('span', `${st.steps.length} 步`),
      h('div.grow'),
      sess ? null : h('button.btn.btn-primary', { disabled: !st.selected.size || !st.master, onclick: startSession }, '开始群控'),
      sess ? h('button.btn.btn-primary', { disabled: running || !st.steps.length || !n, onclick: runSteps }, running ? '执行中…' : '执行') : null,
      h('button.btn', { disabled: !st.steps.length, onclick: saveTemplate }, '保存为模板'),
      sess ? h('button.btn.btn-danger', { onclick: exitSession }, '退出群控') : null);
  }

  async function startSession() {
    const ids = [...st.selected];
    try {
      const sess = await createSession(ids, st.master, st.settings);
      if (destroyed) { endSession(sess.id).catch(() => {}); return; } // 建会话途中已离开页面：马上结束，释放群控租约
      if (sess.rejected?.length) toast(`${sess.rejected.length} 台拿不到租约，已跳过：${sess.rejected.map((r) => `${devName(r.deviceId)}（${r.message}）`).join('；')}`, 'warn', 10000);
      setSession(sess);
      toast(`群控已开始：${sess.active} 台`, 'ok');
    } catch (e) { toastError(e); }
  }
  function setSession(sess) {
    if (destroyed) return;
    const first = !st.session;
    st.session = sess;
    if (sess.status === 'ended') {
      toast('群控会话已结束，租约已释放', 'info');
      st.session = null;
      gws?.close(); gws = null;
      renderAll();
      return;
    }
    if (first) { connectGroupWS(); renderCenter(); }
    renderLeft(); renderRight(); renderBottom();
    clearTimeout(pollTimer);
    if (sess.running) pollTimer = setTimeout(refreshSession, 2000);
  }
  async function refreshSession() {
    if (!st.session) return;
    try { setSession(await getSession(st.session.id)); } catch (e) { if (e.status === 404) { st.session = null; renderAll(); } }
  }

  async function runSteps() {
    const sess = st.session;
    const n = sess.active, m = st.steps.length;
    const ok = await confirmDialog({ title: '确认执行', message: `将在 ${n} 台设备上执行 ${m} 步。失败策略：${st.settings.failPolicy === 'isolate' ? '隔离继续' : '全部停止'}。确定执行吗？`, okText: '执行' });
    if (!ok) return;
    try {
      const body = st.template && !st.template.dirty ? { templateId: st.template.id, templateVersion: st.template.version } : { steps: st.steps.map(stripLocal) };
      await execute(sess.id, body);
      toast('已开始执行', 'ok');
      st.session.running = true;
      renderBottom();
      refreshSession();
    } catch (e) { toastError(e); }
  }

  async function exitSession() {
    if (!st.session) { go('/devices'); return; }
    const ok = await confirmDialog({ title: '退出群控', message: '退出后会释放所有群控租约。确定退出？', okText: '退出', danger: true });
    if (!ok) return;
    try { await endSession(st.session.id); toast('已退出群控，租约已释放', 'ok'); } catch (e) { toastError(e); }
    st.session = null;
    gws?.close(); gws = null;
    renderAll();
  }

  function renderAll() { renderLeft(); renderCenter(); renderRight(); renderBottom(); }

  // ---------- 事件 ----------
  const mineSession = (d) => st.session && d?.sessionId === st.session.id;
  let stepTimer = 0;
  disposers.push(on('event:group.step', (d) => { if (mineSession(d)) { clearTimeout(stepTimer); stepTimer = setTimeout(refreshSession, 300); } }));
  disposers.push(on('event:group.execution_done', (d) => { if (mineSession(d)) { refreshSession(); toast(`执行${d.status === 'done' ? '完成' : d.status === 'stopped' ? '已停止' : '结束'}`, d.status === 'done' ? 'ok' : 'warn'); } }));
  disposers.push(on('event:group.device_kicked', (d) => { if (mineSession(d)) { toast(`${devName(d.deviceId)} 已踢出：${d.reason || ''}`, 'warn'); refreshSession(); } }));
  disposers.push(on('event:group.ended', (d) => { if (mineSession(d)) refreshSession(); }));

  renderAll();
  loadDevices();
  if (query.get('mode') === 'template') setTimeout(templateDialog, 300);

  // 关标签页 / 刷新：用 keepalive 请求结束会话，不只靠租约过期兜底
  const onUnload = () => { if (st.session) endSessionKeepalive(st.session.id); };
  window.addEventListener('pagehide', onUnload);
  // 断网恢复：重新拉设备和会话
  disposers.push(on('net', (online) => { if (online && !destroyed) { loadDevices(); refreshSession(); } }));

  return () => {
    destroyed = true;
    window.removeEventListener('pagehide', onUnload);
    clearTimeout(pollTimer); clearTimeout(stepTimer);
    disposers.forEach((f) => f());
    screen?.close();
    gws?.close();
    for (const u of thumbCache.values()) URL.revokeObjectURL(u);
    // 离开页面 = 退出群控：释放所有群控租约（REQ-013）
    if (st.session) endSession(st.session.id).catch(() => {});
  };
}
