import { h, mount } from '../lib/dom.js';
import { openModal } from './Modal.js';
import { apkPicker } from './ApkPicker.js';
import { batchInstall, getBatch } from '../api/batch.js';
import { on } from '../lib/bus.js';
import { toast } from './Toast.js';

const ITEM_TEXT = { queued: '排队中', installing: '安装中', success: '成功', failed: '失败', skipped: '被占用，已跳过' };

/** 批量安装：选 APK → 提交 → 逐台进度，失败可单台重试（REQ-012） */
export function batchInstallDialog(devices) {
  const picker = apkPicker();
  const conc = h('input', { type: 'number', min: 1, max: 30, value: 10 });
  const err = h('p.form-err');
  const body = h('div.form',
    h('p', `将给 ${devices.length} 台设备安装（自动申请租约，装完释放；拿不到租约的会跳过）`),
    picker.el,
    h('label.field.inline', h('span', '并发上限'), conc),
    err);
  const start = h('button.btn.btn-primary', {
    onclick: async () => {
      const apk = picker.value();
      if (!apk) { err.textContent = '请选择一个 APK'; return; }
      start.disabled = true;
      try {
        const { batchId } = await batchInstall(devices.map((d) => d.id), apk.id, { concurrency: Number(conc.value) || 10 });
        showProgress(batchId, apk);
      } catch (e) { err.textContent = e.message; start.disabled = false; }
    },
  }, '开始安装');
  const footer = h('div.modal-ft.inline', h('button.btn', { onclick: () => m.close() }, '取消'), start);
  let stop = () => {};
  const m = openModal({ title: '批量安装', wide: true, body: [body, footer], onClose: () => stop() });

  function showProgress(batchId, apk) {
    stop();
    const table = h('div');
    const summary = h('p');
    mount(body, summary, table);
    mount(footer, h('button.btn.btn-primary', { onclick: () => m.close() }, '关闭'));
    let timer = 0;
    const load = async () => {
      try {
        const b = await getBatch(batchId);
        const c = b.counts || {};
        summary.textContent = `${apk.label || apk.package} ${apk.versionName || ''}：成功 ${c.success || 0} · 失败 ${c.failed || 0} · 跳过 ${c.skipped || 0} · 进行中 ${(c.queued || 0) + (c.installing || 0)}${b.status === 'done' ? ' · 已完成' : ''}`;
        mount(table, h('table.table',
          h('thead', h('tr', h('th', '设备'), h('th', '状态'), h('th', '原因'), h('th', ''))),
          h('tbody', (b.items || []).map((it) => h('tr', { class: it.status === 'failed' ? 'row-fail' : it.status === 'skipped' ? 'row-warn' : '' },
            h('td', it.deviceLabel || `#${it.deviceId}`),
            h('td', ITEM_TEXT[it.status] || it.status),
            h('td.msg', it.message || ''),
            h('td', it.status === 'failed' || it.status === 'skipped' ? h('button.btn.btn-sm', {
              onclick: async (e) => {
                e.target.disabled = true;
                try { const r = await batchInstall([it.deviceId], apk.id); toast(`已重新提交（批次 ${r.batchId}）`, 'ok'); showProgress(r.batchId, apk); }
                catch (ex) { toast(ex.message, 'error'); e.target.disabled = false; }
              },
            }, '重试') : null))))));
        if (b.status !== 'done') timer = setTimeout(load, 2000);
      } catch (e) { mount(table, h('p.form-err', e.message, ' ', h('button.btn.btn-sm', { onclick: load }, '重试'))); }
    };
    const off = on('event:batch.progress', (d) => { if (d?.batchId === batchId) { clearTimeout(timer); load(); } });
    stop = () => { clearTimeout(timer); off(); };
    load();
  }
}
