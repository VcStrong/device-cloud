import { h, mount } from '../lib/dom.js';
import { listApks, uploadApk } from '../api/apks.js';
import { fmtSize, fmtTime } from '../lib/format.js';
import { toast } from './Toast.js';

/**
 * APK 选择器：从 APK 库选，或上传新的（sha256 去重，≤1GB，REQ-012）。
 * @returns {{el:HTMLElement, value:()=>any}}
 */
export function apkPicker(initialId) {
  let selected = null;
  const listEl = h('div.apk-list', h('small.muted', '加载 APK 库…'));
  const prog = h('progress', { max: 1, value: 0, hidden: true });
  const info = h('small.muted');
  const file = h('input', { type: 'file', accept: '.apk,application/vnd.android.package-archive', hidden: true,
    onchange: async () => {
      const f = file.files[0];
      if (!f) return;
      if (f.size > 1024 ** 3) { toast('APK 超过 1 GB', 'error'); return; }
      prog.hidden = false; info.textContent = `上传 ${f.name}…`;
      try {
        const apk = await uploadApk(f, (p) => { prog.value = p; });
        info.textContent = apk.reused ? '库里已有同样的 APK，已复用' : '上传成功';
        selected = apk;
        await load();
      } catch (e) { info.textContent = ''; toast(e.message, 'error', 6000); }
      prog.hidden = true; file.value = '';
    } });
  async function load() {
    try {
      const page = await listApks({ pageSize: 50 });
      const items = page.items || [];
      if (!selected && initialId) selected = items.find((a) => a.id === initialId) || null;
      if (!items.length) { mount(listEl, h('small.muted', 'APK 库是空的，先上传一个')); return; }
      mount(listEl, items.map((a) => h('label.apk-row', { class: selected?.id === a.id ? 'apk-row on' : 'apk-row' },
        h('input', { type: 'radio', name: 'apk', checked: selected?.id === a.id, onchange: () => { selected = a; [...listEl.children].forEach((r) => r.classList.toggle('on', r.contains(document.activeElement))); } }),
        h('div.grow', h('b', a.label || a.package), h('div.muted.small', `${a.package} · ${a.versionName || ''} (${a.versionCode}) · ${fmtSize(a.size)} · ${fmtTime(a.createdAt)}`)))));
    } catch (e) { mount(listEl, h('small.form-err', e.message)); }
  }
  load();
  const el = h('div.apk-picker',
    h('div.row', h('button.btn.btn-sm', { type: 'button', onclick: () => file.click() }, '上传 APK'), info, prog, file),
    listEl);
  return { el, value: () => selected };
}
