// M3/M4 设置页：安全（改密/密钥轮换）、权限（角色/工作空间）、链路与节点、AI/MCP/KB（REQ-021～027）。
import { h, mount } from '../../lib/dom.js';
import { toast } from '../../components/Toast.js';
import { confirmDialog, formDialog } from '../../components/Modal.js';
import { session } from '../../lib/session.js';
import * as api from '../../api/m3m4.js';
import { get } from '../../api/http.js';

const errMsg = (e) => (e && e.message) || '操作失败';

// ---------- 安全：自助改密 + 密钥轮换（所有登录用户）----------
export function SecurityTab(el) {
  const box = h('div.stack');
  mount(el, h('div',
    h('h3', '账号安全'),
    h('p.muted', '修改自己的登录密码；管理员可轮换 JWT 签名密钥（轮换后其他登录会话需重新登录）。'),
    box));

  function render() {
    mount(box,
      h('div.card.pad',
        h('div.row', h('b.grow', '修改密码'), h('button.btn.btn-sm', { onclick: changePW }, '修改密码')),
        session.isAdmin
          ? h('div.row', h('span.grow', 'JWT 签名密钥轮换（其他会话将失效）'), h('button.btn.btn-sm.btn-danger-ghost', { onclick: rotate }, '轮换密钥'))
          : null));
  }
  async function changePW() {
    const v = await formDialog({
      title: '修改密码',
      fields: [
        { name: 'old', label: '原密码', type: 'password', required: true },
        { name: 'new', label: '新密码', type: 'password', required: true, hint: '至少 8 位' },
      ],
    });
    if (!v) return;
    try { await api.changePassword(v.old, v.new); toast('密码已修改', 'ok'); }
    catch (e) { toast(errMsg(e), 'warn'); }
  }
  async function rotate() {
    if (!(await confirmDialog({ title: '轮换 JWT 密钥', message: '轮换后除当前会话外，所有已登录用户需重新登录。确定继续？', danger: true }))) return;
    try {
      const r = await api.rotateKey();
      session.set(r.token, session.user);
      toast('密钥已轮换，当前会话已续期', 'ok');
    } catch (e) { toast(errMsg(e), 'warn'); }
  }
  render();
}

// ---------- 权限：角色 / 工作空间（admin）----------
export function RolesTab(el) {
  const box = h('div');
  mount(el, h('div', h('h3', '角色与工作空间'), box));
  async function load() {
    try {
      const [users, opts] = await Promise.all([get('/users', { pageSize: 100 }), api.workspaces()]);
      const roles = opts.roles || [];
      mount(box,
        h('table.table',
          h('thead', h('tr', ['用户', '角色', '工作空间', '操作的'].map((t) => h('th', t)))),
          h('tbody', (users.items || []).map((u) => h('tr',
            h('td', u.username),
            h('td', u.role),
            h('td', u.workspace || 'default'),
            h('td.ops',
              h('button.btn.btn-xs', { onclick: () => edit(u, roles, opts.workspaces || []) }, '编辑'),
              h('button.btn.btn-xs', { onclick: () => reset(u) }, '重置密码')))))));
    } catch (e) { mount(box, h('div.state.state-error', errMsg(e))); }
  }
  async function edit(u, roles, workspaces) {
    const v = await formDialog({
      title: `编辑 ${u.username}`,
      fields: [
        { name: 'role', label: '角色', type: 'select', value: u.role, options: roles.map((r) => ({ value: r.role, label: r.text })) },
        { name: 'workspace', label: '工作空间', value: u.workspace || 'default', hint: workspaces.join(' / ') },
      ],
    });
    if (!v) return;
    try { await api.updateUser(u.id, v); toast('已更新', 'ok'); load(); }
    catch (e) { toast(errMsg(e), 'warn'); }
  }
  async function reset(u) {
    const v = await formDialog({ title: `重置 ${u.username} 的密码`, fields: [{ name: 'password', label: '新密码', type: 'password', required: true, hint: '至少 8 位' }] });
    if (!v) return;
    try { await api.resetPassword(u.id, v.password); toast('已重置', 'ok'); }
    catch (e) { toast(errMsg(e), 'warn'); }
  }
  load();
}

// ---------- 链路与节点（device_admin / admin）----------
export function LinkNodesTab(el) {
  const box = h('div');
  mount(el, h('div', h('h3', '链路健康与 Provider 节点'), box));
  async function load() {
    try {
      const r = await api.providerNodes();
      mount(box,
        h('table.table',
          h('thead', h('tr', ['节点', '角色', '状态', '设备', '最近心跳', ''].map((t) => h('th', t)))),
          h('tbody', (r.nodes || []).map((n) => h('tr',
            h('td', n.name),
            h('td', n.role),
            h('td', n.healthy ? '健康' : '离线'),
            h('td', String(n.devices)),
            h('td', n.lastSeenAt ? new Date(n.lastSeenAt).toLocaleString() : '—'),
            h('td.ops', n.role === 'remote' ? h('button.btn.btn-xs.btn-danger-ghost', { onclick: () => evict(n) }, '摘除') : null))))),
        h('div.pad', h('button.btn.btn-sm', { onclick: probe }, '探测链路（示例）')));
    } catch (e) { mount(box, h('div.state.state-error', errMsg(e))); }
  }
  async function probe() {
    try {
      const r = await api.linkHealth({ rttMs: 80, lossPct: 0, webCodecs: true });
      toast(`链路 ${r.grade}（${r.score} 分）`, 'ok');
    } catch (e) { toast(errMsg(e), 'warn'); }
  }
  async function evict(n) {
    if (!(await confirmDialog({ title: '摘除节点', message: `确定摘除 ${n.name}？其名下设备将离线并走租约宽限期。`, danger: true }))) return;
    try { await api.evictProvider(n.id); toast('已摘除', 'ok'); load(); }
    catch (e) { toast(errMsg(e), 'warn'); }
  }
  load();
}

// ---------- AI / MCP / KB（admin）----------
export function AIMcpTab(el) {
  const box = h('div.stack');
  mount(el, h('div', h('h3', 'AI 步骤 / MCP / 知识库适配'), box));
  async function load() {
    const [kh, tools, tg] = await Promise.all([api.kbHealth(), api.mcpTools(), api.writebackTargets()]);
    mount(box,
      h('div.card.pad',
        h('b', '知识库适配层'),
        h('p.muted', kh.configured ? `已连接 ${kh.endpoint}` : '未配置连接器，使用本地缓存降级（硬门禁缺失仍阻断）'),
        h('button.btn.btn-sm', { onclick: sync }, '归档一份报告到知识库')),
      h('div.card.pad',
        h('b', 'MCP Server'),
        h('p.muted', '对外暴露工具：' + (tools.tools || []).map((t) => t.name).join('、'))),
      h('div.card.pad',
        h('b', '报告回写'),
        h('p.muted', '目标：' + ((tg.targets || []).map((t) => t.name).join('、') || '未配置'))));
  }
  async function sync() {
    const v = await formDialog({
      title: '归档报告到知识库',
      fields: [
        { name: 'project', label: '项目 / 期', value: '群测平台', required: true },
        { name: 'key', label: '文档标识', value: 'report-' + Date.now(), required: true },
        { name: 'title', label: '标题', required: true },
      ],
    });
    if (!v) return;
    try {
      await api.kbSyncReport({ project: v.project, key: v.key, doc: { documentId: v.key, version: 'v1', kind: 'report', title: v.title, content: v.title } });
      toast('已归档', 'ok'); load();
    } catch (e) { toast(errMsg(e), 'warn'); }
  }
  load();
}
