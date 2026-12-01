import { h } from '../lib/dom.js';
import { openModal } from './Modal.js';
import { updateDevice } from '../api/devices.js';
import { listGroups } from '../api/groups.js';
import { session } from '../lib/session.js';
import { deviceLabel } from '../lib/format.js';
import { toast } from './Toast.js';

/** 改别名 / 标签 / 分组 / 维护（维护仅 admin，REQ-005） */
export async function editDevice(d, onSaved) {
  let groups = [];
  try { groups = await listGroups(); } catch { /* 分组拉不到也能改别名 */ }
  const alias = h('input', { value: d.alias || '', placeholder: '例如 机柜A-01' });
  const tags = h('input', { value: (d.tags || []).join(', '), placeholder: '多个用逗号分隔，例如 机柜A, 5G, 折叠屏' });
  const gchecks = groups.map((g) => h('label.check', h('input', { type: 'checkbox', value: g.id, checked: (d.groupIds || []).includes(g.id) }), g.name));
  const maint = h('input', { type: 'checkbox', checked: !!d.maintenance });
  const err = h('p.form-err');
  const save = h('button.btn.btn-primary', {
    onclick: async () => {
      const body = {
        alias: alias.value.trim(),
        tags: tags.value.split(/[,，]/).map((s) => s.trim()).filter(Boolean),
        groupIds: gchecks.map((l) => l.firstChild).filter((c) => c.checked).map((c) => Number(c.value)),
      };
      if (session.isAdmin && maint.checked !== !!d.maintenance) body.maintenance = maint.checked;
      save.disabled = true;
      try {
        const nd = await updateDevice(d.id, body);
        toast('已保存', 'ok');
        m.close();
        onSaved?.(nd);
      } catch (e) { err.textContent = e.message; save.disabled = false; }
    },
  }, '保存');
  const m = openModal({
    title: `设备设置 · ${deviceLabel(d)}`,
    body: h('div.form',
      h('label.field', h('span', '别名'), alias),
      h('label.field', h('span', '标签'), tags),
      h('div.field', h('span', '分组'), groups.length ? h('div.checks', gchecks) : h('small.muted', '还没有分组，去「设备分组」新建')),
      session.isAdmin ? h('label.check', maint, '设为维护（不能租用，也不参加任务匹配）') : null,
      h('small.muted', `序列号 ${d.serial}`),
      err),
    footer: [h('button.btn', { onclick: () => m.close() }, '取消'), save],
  });
}
