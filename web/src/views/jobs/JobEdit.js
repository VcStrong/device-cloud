import { h, mount } from '../../lib/dom.js';
import { getJob, createJob, updateJob } from '../../api/jobs.js';
import { listApks } from '../../api/apks.js';
import { go } from '../../lib/router.js';
import { session } from '../../lib/session.js';
import { deviceLabel, fmtTime } from '../../lib/format.js';
import { loadingView, errorView } from '../../components/StateView.js';
import { toast } from '../../components/Toast.js';
import { triggerDialog } from './JobList.js';
import { fetchAllDevices } from '../devices/DeviceWall.js';

/** 自动化任务 新建 / 编辑（admin）/ 查看（member）（REQ-015） */
export function JobEdit(el, { params, query, setTitle }) {
  const isNew = !params.id;
  const readonly = !session.isAdmin;
  mount(el, loadingView());

  (async () => {
    try {
      const [job, devices, apks] = await Promise.all([
        isNew ? null : getJob(params.id),
        fetchAllDevices(),
        listApks({ pageSize: 50 }).then((r) => r.items || []).catch(() => []),
      ]);
      setTitle?.(isNew ? '新建任务' : `任务 · ${job.name}`);
      render(job, devices, apks);
    } catch (e) { mount(el, errorView(e, () => JobEdit(el, { params, query, setTitle }))); }
  })();

  function render(job, devices, apks) {
    const preset = (query.get('devices') || '').split(',').map(Number).filter(Boolean);
    const j = job || {
      key: '', name: '', command: '', workdir: '', repoUrl: '', branch: '', apkId: 0,
      match: preset.length ? { deviceIds: preset } : { count: 1 },
      params: {}, priority: 3, retries: 0, timeoutSec: 1800, cron: '', callbackUrl: '',
    };
    const dis = readonly;
    const inp = (name, value, attrs = {}) => h('input', { name, value: value ?? '', disabled: dis, ...attrs });
    const f = {
      key: inp('key', j.key, { placeholder: 'CI 用的唯一键，例如 login-regression', required: true }),
      name: inp('name', j.name, { placeholder: '例如 登录兼容性回归', required: true }),
      command: inp('command', j.command, { placeholder: '例如 pytest tests/ 或 npm test', required: true, class: 'mono' }),
      workdir: inp('workdir', j.workdir, { placeholder: '/Users/xxx/tests', class: 'mono' }),
      repoUrl: inp('repoUrl', j.repoUrl, { placeholder: 'https://git.example.com/qa/tests.git', class: 'mono' }),
      branch: inp('branch', j.branch, { placeholder: 'main', class: 'mono' }),
      apkId: h('select', { name: 'apkId', disabled: dis }, h('option', { value: '' }, '不装 APK'),
        apks.map((a) => h('option', { value: a.id, selected: a.id === j.apkId }, `${a.label || a.package} ${a.versionName || ''} (${a.versionCode})`))),
      tags: inp('tags', (j.match?.tags || []).join(', '), { placeholder: '机柜A, 5G' }),
      brands: inp('brands', (j.match?.brands || []).join(', '), { placeholder: 'Xiaomi, OPPO' }),
      minSdk: inp('minSdk', j.match?.minSdk || '', { type: 'number', min: 1, placeholder: '例如 26' }),
      maxSdk: inp('maxSdk', j.match?.maxSdk || '', { type: 'number', min: 1, placeholder: '例如 35' }),
      count: inp('count', j.match?.count || '', { type: 'number', min: 1, placeholder: '不填 = 全部匹配的' }),
      priority: h('select', { name: 'priority', disabled: dis }, [1, 2, 3, 4, 5].map((p) => h('option', { value: p, selected: p === j.priority }, `P${p}${p === 5 ? '（最高）' : p === 1 ? '（最低）' : ''}`))),
      retries: h('select', { name: 'retries', disabled: dis }, [0, 1, 2, 3].map((p) => h('option', { value: p, selected: p === j.retries }, `${p} 次`))),
      timeoutMin: inp('timeoutMin', Math.round((j.timeoutSec || 1800) / 60), { type: 'number', min: 1, max: 1440 }),
      cron: inp('cron', j.cron, { placeholder: '例如 0 2 * * *（每天 2 点，服务器时区 Asia/Shanghai）', class: 'mono' }),
      callbackUrl: inp('callbackUrl', j.callbackUrl, { placeholder: '可选：Run 结束后 POST 结果', class: 'mono' }),
    };
    const wdMode = j.repoUrl ? 'git' : 'local';
    const wdRadio = (v, t) => h('label.check', h('input', { type: 'radio', name: 'wd', value: v, checked: wdMode === v, disabled: dis, onchange: syncWd }), t);
    const wdLocal = h('label.field', h('span', '本机路径'), f.workdir);
    const wdGit = h('div.row', h('label.field.grow', h('span', 'git 地址'), f.repoUrl), h('label.field', h('span', '分支'), f.branch));
    function syncWd() {
      const git = el.querySelector('input[name=wd]:checked')?.value === 'git';
      wdLocal.hidden = git; wdGit.hidden = !git;
    }

    const byIds = !!j.match?.deviceIds?.length;
    const mRadio = (v, t, on) => h('label.check', h('input', { type: 'radio', name: 'mm', value: v, checked: on, disabled: dis, onchange: syncMatch }), t);
    const chosen = new Set(j.match?.deviceIds || []);
    const devBox = h('div.checks.dev-checks', devices.map((d) => h('label.check', h('input', { type: 'checkbox', value: d.id, checked: chosen.has(d.id), disabled: dis }), `${deviceLabel(d)} · Android ${d.androidVersion}`)));
    const condBox = h('div.grid2',
      h('label.field', h('span', '标签（任一）'), f.tags), h('label.field', h('span', '品牌（任一）'), f.brands),
      h('label.field', h('span', '最低 SDK'), f.minSdk), h('label.field', h('span', '最高 SDK'), f.maxSdk),
      h('label.field', h('span', '取 N 台'), f.count));
    function syncMatch() {
      const ids = el.querySelector('input[name=mm]:checked')?.value === 'ids';
      devBox.hidden = !ids; condBox.hidden = ids;
    }

    const paramRows = h('div.kv-edit');
    const addParam = (k = '', v = '') => paramRows.append(h('div.row', h('input', { placeholder: '参数名', value: k, disabled: dis }), h('input', { placeholder: '值', value: v, disabled: dis }),
      dis ? null : h('button.icon-btn', { type: 'button', onclick: (e) => e.target.parentElement.remove() }, '×')));
    for (const [k, v] of Object.entries(j.params || {})) addParam(k, v);

    const err = h('p.form-err', { role: 'alert' });
    const save = h('button.btn.btn-primary', { type: 'submit' }, isNew ? '创建任务' : '保存');
    const split = (s) => s.split(/[,，]/).map((x) => x.trim()).filter(Boolean);
    const num = (v) => (v === '' || v == null ? undefined : Number(v));

    const form = h('form.form.job-form', {
      onsubmit: async (e) => {
        e.preventDefault();
        err.textContent = '';
        const git = el.querySelector('input[name=wd]:checked')?.value === 'git';
        const ids = el.querySelector('input[name=mm]:checked')?.value === 'ids';
        const body = {
          key: f.key.value.trim(), name: f.name.value.trim(), command: f.command.value.trim(),
          workdir: git ? '' : f.workdir.value.trim(), repoUrl: git ? f.repoUrl.value.trim() : '', branch: git ? f.branch.value.trim() : '',
          apkId: num(f.apkId.value) || 0,
          match: ids
            ? { deviceIds: [...devBox.querySelectorAll('input:checked')].map((c) => Number(c.value)) }
            : { tags: split(f.tags.value), brands: split(f.brands.value), minSdk: num(f.minSdk.value) || 0, maxSdk: num(f.maxSdk.value) || 0, count: num(f.count.value) || 0 },
          params: {}, priority: Number(f.priority.value), retries: Number(f.retries.value),
          timeoutSec: Math.round(Number(f.timeoutMin.value || 30) * 60),
          cron: f.cron.value.trim(), callbackUrl: f.callbackUrl.value.trim(),
        };
        for (const r of paramRows.children) { const [k, v] = r.querySelectorAll('input'); if (k.value.trim()) body.params[k.value.trim()] = v.value; }
        if (!body.key || !body.name || !body.command) { err.textContent = 'Key、名称、执行命令必填'; return; }
        if (ids && !body.match.deviceIds.length) { err.textContent = '请至少选一台设备'; return; }
        if (git && !body.repoUrl) { err.textContent = '请填 git 地址'; return; }
        save.disabled = true;
        try {
          const saved = isNew ? await createJob(body) : await updateJob(params.id, body);
          toast(isNew ? '任务已创建' : '已保存', 'ok');
          go(isNew ? `/jobs/${saved.id}` : '/jobs');
        } catch (ex) { err.textContent = ex.message; save.disabled = false; }
      },
    },
    h('section.card.pad', h('h3', '基本信息'),
      h('div.grid2', h('label.field', h('span', '名称 *'), f.name), h('label.field', h('span', 'Key *（CI 触发用）'), f.key)),
      h('label.field', h('span', '执行命令 *'), f.command, h('small.hint', '在工作目录里执行；平台通过环境变量传 DC_APPIUM_URL、DC_UDID、DC_PARAMS、DC_ARTIFACT_DIR；退出码 0 算通过，产出 JUnit XML 时按用例统计')),
      h('div.field', h('span', '工作目录'), h('div.row', wdRadio('local', '本机路径'), wdRadio('git', 'git 地址 + 分支')), wdLocal, wdGit),
      h('label.field', h('span', 'APK（可选，从 APK 库选）'), f.apkId)),
    h('section.card.pad', h('h3', '设备匹配'),
      h('div.row', mRadio('ids', '指定设备', byIds), mRadio('cond', '按条件匹配', !byIds)),
      devBox, condBox),
    h('section.card.pad', h('h3', '参数（触发时可覆盖）'), paramRows, dis ? null : h('button.btn.btn-xs', { type: 'button', onclick: () => addParam() }, '+ 参数')),
    h('section.card.pad', h('h3', '执行设置'),
      h('div.grid3',
        h('label.field', h('span', '优先级'), f.priority),
        h('label.field', h('span', '失败重试'), f.retries),
        h('label.field', h('span', '单台超时（分钟）'), f.timeoutMin)),
      h('label.field', h('span', '定时（cron，可选）'), f.cron, h('small.hint', '上一次还没跑完时，这次排队不并发')),
      h('label.field', h('span', '回调地址（可选）'), f.callbackUrl)),
    err,
    h('div.row',
      readonly ? h('small.muted', '只有管理员能修改任务') : save,
      h('button.btn', { type: 'button', onclick: () => go('/jobs') }, '返回'),
      job ? h('button.btn', { type: 'button', onclick: () => triggerDialog(job) }, '触发') : null,
      job ? h('button.btn', { type: 'button', onclick: () => go(`/reports?jobId=${job.id}`) }, '查看报告') : null,
      job ? h('small.muted', `创建：${job.createdBy || ''} · ${fmtTime(job.createdAt)}${job.cron ? ` · 下次触发 ${fmtTime(job.nextRunAt)}` : ''}`) : null));

    mount(el, h('div.page', form));
    syncWd();
    syncMatch();
  }
}
