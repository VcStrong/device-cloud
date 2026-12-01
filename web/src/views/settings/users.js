import { h, mount } from '../../lib/dom.js';
import { listUsers, createUser } from '../../api/users.js';
import { listTokens, createToken, deleteToken } from '../../api/tokens.js';
import { fmtTime } from '../../lib/format.js';
import { pager } from '../../components/Pager.js';
import { loadingView, errorView, emptyView } from '../../components/StateView.js';
import { openModal, confirmDialog, formDialog } from '../../components/Modal.js';
import { toast, toastError } from '../../components/Toast.js';

/** 用户（admin，REQ-001） */
export function UsersTab(el) {
  let page = 1, pageSize = 20;
  const body = h('div');
  mount(el, h('div.row', h('b', '用户'), h('div.grow'), h('button.btn.btn-primary.btn-sm', { onclick: add }, '新建用户')),
    h('p.muted.small', '管理员：管理用户和 Token、跑 Shell、建自动化任务；成员：看设备、远程控制、群控、触发已有任务。'), body);
  async function load() {
    if (!body.firstChild) mount(body, loadingView());
    try {
      const res = await listUsers({ page, pageSize });
      const items = res.items || [];
      if (!items.length) { mount(body, emptyView('没有用户')); return; }
      mount(body, h('table.table', h('thead', h('tr', ['ID', '账号', '角色', '创建时间'].map((t) => h('th', t)))),
        h('tbody', items.map((u) => h('tr', h('td', u.id), h('td', u.username), h('td', u.role === 'admin' ? '管理员' : '成员'), h('td', fmtTime(u.createdAt)))))),
      pager({ page, pageSize, total: res.total }, (p, s) => { page = p; pageSize = s; load(); }));
    } catch (e) { mount(body, errorView(e, load)); }
  }
  async function add() {
    const v = await formDialog({
      title: '新建用户',
      fields: [
        { name: 'username', label: '账号', required: true },
        { name: 'password', label: '初始密码', type: 'password', required: true, hint: '至少 8 位' },
        { name: 'role', label: '角色', type: 'select', value: 'member', options: [{ value: 'member', label: '成员' }, { value: 'admin', label: '管理员' }] },
      ],
      submit: async (v) => {
        if (v.password.length < 8) throw new Error('密码至少 8 位');
        await createUser(v);
      },
    });
    if (v) { toast('已新建用户', 'ok'); load(); }
  }
  load();
  return undefined;
}

/** API Token（admin）：明文只在创建时显示一次（REQ-001 / REQ-016） */
export function TokensTab(el) {
  const body = h('div');
  mount(el, h('div.row', h('b', 'API Token'), h('div.grow'), h('button.btn.btn-primary.btn-sm', { onclick: add }, '新建 Token')),
    h('p.muted.small', '给 CI（Jenkins / Gerrit）调 POST /api/v1/hooks/ci 用，按成员权限。库里只存哈希，删除后立即失效。'), body);
  async function load() {
    if (!body.firstChild) mount(body, loadingView());
    try {
      const items = (await listTokens()) || [];
      if (!items.length) { mount(body, emptyView('还没有 Token')); return; }
      mount(body, h('table.table', h('thead', h('tr', ['名称', '创建人', '创建时间', '最近使用', ''].map((t) => h('th', t)))),
        h('tbody', items.map((t) => h('tr', h('td', t.name), h('td', t.createdBy || ''), h('td', fmtTime(t.createdAt)), h('td', t.lastUsedAt ? fmtTime(t.lastUsedAt) : '从未使用'),
          h('td.ops', h('button.btn.btn-xs.btn-danger-ghost', { onclick: () => remove(t) }, '删除')))))));
    } catch (e) { mount(body, errorView(e, load)); }
  }
  async function add() {
    let created = null;
    const v = await formDialog({ title: '新建 API Token', fields: [{ name: 'name', label: '名称', required: true, placeholder: '例如 jenkins-android' }], submit: async (v) => { created = await createToken(v.name); } });
    if (!v || !created) return;
    load();
    const code = h('code.token-plain', created.token);
    openModal({
      title: 'Token 已创建',
      body: h('div',
        h('p.warn-text', '⚠ 明文只显示这一次，关掉后就看不到了，请立即复制保存。'),
        code,
        h('div.row', h('button.btn.btn-primary', { onclick: () => navigator.clipboard?.writeText(created.token).then(() => toast('已复制', 'ok'), () => toast('复制失败，请手动选中复制', 'warn')) }, '复制')),
        h('p.muted.small', '用法：Authorization: Bearer <token>')),
    });
  }
  async function remove(t) {
    if (!(await confirmDialog({ title: '删除 Token', message: `删除「${t.name}」？用它调用的 CI 会立即返回 401。`, danger: true, okText: '删除' }))) return;
    try { await deleteToken(t.id); toast('已删除', 'ok'); load(); } catch (e) { toastError(e); }
  }
  load();
  return undefined;
}
