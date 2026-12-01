import { h, mount } from '../../lib/dom.js';
import { appAction, listFiles, downloadFile, uploadFile, shell } from '../../api/devices.js';
import { openModal } from '../../components/Modal.js';
import { toast, toastError } from '../../components/Toast.js';
import { loadingView, errorView, emptyView } from '../../components/StateView.js';
import { session } from '../../lib/session.js';
import { fmtSize } from '../../lib/format.js';

const MAX_APK = 1024 ** 3;

/** 底部动作条：装包 / 上传文件 / 文件 / Shell（REQ-011） */
export function actionBar(ctx) {
  const apkInput = h('input', { type: 'file', accept: '.apk,application/vnd.android.package-archive', hidden: true, onchange: () => installApk(apkInput.files[0]) });
  const fileInput = h('input', { type: 'file', hidden: true, onchange: () => upload(fileInput.files[0]) });
  const progress = h('div.action-progress', { hidden: true });
  const el = h('div.action-bar',
    h('button.btn', { onclick: () => needLease() && apkInput.click() }, '安装 APK'),
    h('button.btn', { onclick: () => needLease() && fileInput.click() }, '上传文件'),
    h('button.btn', { onclick: () => fileBrowser(ctx) }, '文件'),
    h('button.btn', { onclick: () => shellDialog(ctx) }, 'Shell'),
    progress, apkInput, fileInput);

  function needLease() {
    if (!ctx.leaseId) { toast('请先申请设备', 'warn'); return false; }
    return true;
  }

  function showProgress(text, p) {
    progress.hidden = false;
    mount(progress, h('span', text), p != null ? h('progress', { max: 1, value: p }) : h('span.spinner'));
  }

  async function installApk(file) {
    apkInput.value = '';
    if (!file) return;
    if (file.size > MAX_APK) { toast('APK 超过 1 GB，不能上传', 'error'); return; }
    if (!/\.apk$/i.test(file.name)) { toast('请选择 .apk 文件', 'error'); return; }
    try {
      showProgress(`上传 ${file.name}`, 0);
      const res = await appAction(ctx.deviceId, ctx.leaseId, { action: 'install', file }, (p) => {
        if (p < 1) showProgress(`上传 ${file.name}`, p); else showProgress('安装中…');
      });
      progress.hidden = true;
      const name = res?.apk ? `${res.apk.label || res.apk.package} ${res.apk.versionName || ''}` : file.name;
      toast(`安装成功：${name}`, 'ok', 5000);
      ctx.onAppsChanged?.();
    } catch (e) {
      progress.hidden = true;
      // 安装失败显示 adb 返回的原因，例如 INSTALL_FAILED_VERSION_DOWNGRADE
      openModal({ title: '安装失败', body: h('pre.err-pre', e.message) });
    }
  }

  async function upload(file, dir = '/sdcard/Download/') {
    fileInput.value = '';
    if (!file) return;
    try {
      showProgress(`上传 ${file.name}`, 0);
      const res = await uploadFile(ctx.deviceId, ctx.leaseId, dir + file.name, file, (p) => showProgress(`上传 ${file.name}`, p));
      progress.hidden = true;
      toast(`已上传到 ${res?.path || dir + file.name}`, 'ok', 5000);
    } catch (e) { progress.hidden = true; toastError(e); }
  }

  return { el };
}

/** 文件浏览（/sdcard 下，下载 / 上传） */
function fileBrowser(ctx) {
  let cur = '/sdcard';
  const crumb = h('div.mono');
  const list = h('div.file-list');
  const up = h('input', { type: 'file', hidden: true, onchange: async () => {
    const f = up.files[0]; up.value = '';
    if (!f) return;
    if (!ctx.leaseId) { toast('请先申请设备', 'warn'); return; }
    try { await uploadFile(ctx.deviceId, ctx.leaseId, `${cur.replace(/\/$/, '')}/${f.name}`, f); toast('上传成功', 'ok'); load(cur); }
    catch (e) { toastError(e); }
  } });
  async function load(p) {
    mount(list, loadingView());
    try {
      const res = await listFiles(ctx.deviceId, p);
      cur = res.path || p;
      crumb.textContent = cur;
      const items = (res.items || []).sort((a, b) => (b.dir - a.dir) || a.name.localeCompare(b.name));
      const parent = cur.split('/').slice(0, -1).join('/') || '/sdcard';
      mount(list,
        cur !== '/sdcard' ? h('div.file-row', { onclick: () => load(parent) }, h('span', '📁 ..')) : null,
        items.length ? items.map((it) => h('div.file-row', { onclick: () => it.dir ? load(it.path) : null },
          h('span.grow', `${it.dir ? '📁' : '📄'} ${it.name}`),
          h('small.muted', it.dir ? '' : fmtSize(it.size)),
          h('small.muted', it.mtime || ''),
          it.dir ? null : h('button.btn.btn-xs', { onclick: async (e) => { e.stopPropagation(); try { await downloadFile(ctx.deviceId, it.path); } catch (ex) { toastError(ex); } } }, '下载'))) : emptyView('空目录'));
    } catch (e) { mount(list, errorView(e, () => load(p))); }
  }
  openModal({ title: '文件（/sdcard）', wide: true, body: [h('div.row', crumb, h('div.grow'), h('button.btn.btn-sm', { onclick: () => up.click() }, '上传到这里'), up), list] });
  load(cur);
}

/** Shell：只有 admin 能用，单条超时 30 秒，每条写审计 */
function shellDialog(ctx) {
  if (!session.isAdmin) {
    openModal({ title: 'Shell', body: h('div.state.state-error', h('div.state-icon', '!'), h('p', '需要管理员权限')) });
    return;
  }
  if (!ctx.leaseId) { toast('请先申请设备', 'warn'); return; }
  const out = h('pre.shell-out');
  const input = h('input.mono.grow', { placeholder: '例如 getprop ro.product.model（每条都会写审计，30 秒超时）' });
  const history = [];
  let hi = 0;
  const run = h('button.btn.btn-primary', { type: 'submit' }, '执行');
  const form = h('form.row', {
    onsubmit: async (e) => {
      e.preventDefault();
      const cmd = input.value.trim();
      if (!cmd) return;
      history.push(cmd); hi = history.length;
      input.value = '';
      out.append(h('div.shell-cmd', `$ ${cmd}`));
      run.disabled = true;
      try {
        const r = await shell(ctx.deviceId, ctx.leaseId, cmd);
        out.append(h('div', r.output || ''), h('div.muted', `exit ${r.exitCode}${r.timedOut ? ' · 超时（30 秒）' : ''}`));
      } catch (ex) { out.append(h('div.form-err', ex.message)); }
      run.disabled = false;
      out.scrollTop = out.scrollHeight;
      input.focus();
    },
  }, input, run);
  input.addEventListener('keydown', (e) => {
    if (e.key === 'ArrowUp' && hi > 0) { input.value = history[--hi]; e.preventDefault(); }
    if (e.key === 'ArrowDown' && hi < history.length) { input.value = history[++hi] || ''; e.preventDefault(); }
  });
  openModal({ title: 'Shell（管理员）', wide: true, body: [out, form] });
}
