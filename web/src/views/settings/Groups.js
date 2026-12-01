import { h, mount } from '../../lib/dom.js';
import { listGroups, createGroup, renameGroup, deleteGroup } from '../../api/groups.js';
import { go } from '../../lib/router.js';
import { on } from '../../lib/bus.js';
import { fmtTime } from '../../lib/format.js';
import { loadingView, errorView, emptyView } from '../../components/StateView.js';
import { confirmDialog, formDialog } from '../../components/Modal.js';
import { toast, toastError } from '../../components/Toast.js';

/** 设备分组：新建 / 改名 / 删除（删分组不删设备，REQ-005） */
export function GroupsView(el) {
  const body = h('div');
  mount(el, h('div.page',
    h('div.page-head', h('h2', '设备分组'), h('div.grow'), h('button.btn.btn-primary', { onclick: add }, '新建分组')),
    h('p.muted', '设备加入分组：在设备墙卡片上点「⋯」设置；一台设备可以加入多个分组。'),
    body));
  async function load() {
    if (!body.firstChild) mount(body, loadingView());
    try {
      const gs = (await listGroups()) || [];
      if (!gs.length) { mount(body, emptyView('还没有分组', h('button.btn.btn-primary', { onclick: add }, '新建分组'))); return; }
      mount(body, h('table.table', h('thead', h('tr', ['名称', '设备数', '创建时间', ''].map((t) => h('th', t)))),
        h('tbody', gs.map((g) => h('tr',
          h('td', h('a', { href: `#/devices?groupId=${g.id}` }, g.name)),
          h('td', g.deviceCount ?? 0), h('td', fmtTime(g.createdAt)),
          h('td.ops',
            h('button.btn.btn-xs', { onclick: () => go(`/devices?groupId=${g.id}`) }, '看设备'),
            h('button.btn.btn-xs', { onclick: () => rename(g) }, '改名'),
            h('button.btn.btn-xs.btn-danger-ghost', { onclick: () => remove(g) }, '删除')))))));
    } catch (e) { mount(body, errorView(e, load)); }
  }
  async function add() {
    const v = await formDialog({ title: '新建分组', fields: [{ name: 'name', label: '名称', required: true, placeholder: '例如 兼容性回归组' }], submit: (v) => createGroup(v.name) });
    if (v) { toast('已新建', 'ok'); load(); }
  }
  async function rename(g) {
    const v = await formDialog({ title: '分组改名', fields: [{ name: 'name', label: '名称', required: true, value: g.name }], submit: (v) => renameGroup(g.id, v.name) });
    if (v) { toast('已改名', 'ok'); load(); }
  }
  async function remove(g) {
    if (!(await confirmDialog({ title: '删除分组', message: `确定删除分组「${g.name}」？只删分组，不删设备。`, danger: true, okText: '删除' }))) return;
    try { await deleteGroup(g.id); toast('已删除', 'ok'); load(); } catch (e) { toastError(e); }
  }
  const off = on('event:group.changed', load); // 别人改了也马上更新
  const offNet = on('net', (online) => { if (online) load(); }); // 断网恢复后自动刷新
  load();
  return () => { off(); offNet(); };
}
