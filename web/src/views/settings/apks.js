import { h, mount } from '../../lib/dom.js';
import { listApks, uploadApk, deleteApk } from '../../api/apks.js';
import { fmtSize, fmtTime } from '../../lib/format.js';
import { pager } from '../../components/Pager.js';
import { loadingView, errorView, emptyView } from '../../components/StateView.js';
import { confirmDialog } from '../../components/Modal.js';
import { toast, toastError } from '../../components/Toast.js';
import { batchInstallDialog } from '../../components/BatchInstall.js';

/** APK 库（sha256 去重，保留最近 50 个版本，REQ-012） */
export function ApksTab(el) {
  let page = 1, pageSize = 20, pkg = '';
  const body = h('div');
  const prog = h('progress', { max: 1, value: 0, hidden: true });
  const file = h('input', { type: 'file', accept: '.apk', hidden: true, onchange: async () => {
    const f = file.files[0]; file.value = '';
    if (!f) return;
    if (f.size > 1024 ** 3) { toast('APK 超过 1 GB', 'error'); return; }
    prog.hidden = false;
    try {
      const a = await uploadApk(f, (p) => { prog.value = p; });
      toast(a.reused ? '库里已有同样的 APK（sha256 相同），已复用' : `已上传：${a.label || a.package} ${a.versionName}`, 'ok', 5000);
      load();
    } catch (e) { toastError(e); }
    prog.hidden = true;
  } });
  const search = h('input.search', { type: 'search', placeholder: '按包名筛选', onchange: (e) => { pkg = e.target.value.trim(); page = 1; load(); } });
  mount(el,
    h('div.row', h('button.btn.btn-primary.btn-sm', { onclick: () => file.click() }, '上传 APK'), prog, file, search, h('div.grow'), h('small.muted', '最多保留最近 50 个版本，超出自动删最旧的、没被任务引用的')),
    body);
  async function load() {
    if (!body.firstChild) mount(body, loadingView());
    try {
      const res = await listApks({ page, pageSize, package: pkg });
      const items = res.items || [];
      if (!items.length) { mount(body, emptyView(pkg ? '没有匹配的 APK' : 'APK 库是空的')); return; }
      mount(body, h('table.table', h('thead', h('tr', ['名称', '包名', '版本', '大小', 'sha256', '上传时间', ''].map((t) => h('th', t)))),
        h('tbody', items.map((a) => h('tr',
          h('td', a.label || '—'), h('td.mono', a.package), h('td', `${a.versionName || ''} (${a.versionCode})`), h('td', fmtSize(a.size)),
          h('td.mono.small', { title: a.sha256 }, (a.sha256 || '').slice(0, 12)), h('td', fmtTime(a.createdAt)),
          h('td.ops',
            h('button.btn.btn-xs.btn-danger-ghost', { onclick: () => remove(a) }, '删除')))))),
      pager({ page, pageSize, total: res.total }, (p, s) => { page = p; pageSize = s; load(); }));
    } catch (e) { mount(body, errorView(e, load)); }
  }
  async function remove(a) {
    if (!(await confirmDialog({ title: '删除 APK', message: `删除 ${a.label || a.package} ${a.versionName}？被任务引用时不能删。`, danger: true, okText: '删除' }))) return;
    try { await deleteApk(a.id); toast('已删除', 'ok'); load(); } catch (e) { toastError(e); }
  }
  load();
  return undefined;
}
export { batchInstallDialog };
