import { h, mount } from '../../lib/dom.js';
import { go } from '../../lib/router.js';
import { session } from '../../lib/session.js';
import { on } from '../../lib/bus.js';
import { ReservationsTab, LeasesTab } from './leases.js';
import { ApksTab } from './apks.js';
import { UsersTab, TokensTab } from './users.js';
import { AuditTab } from './audit.js';
import { HealthTab } from './health.js';
import { SecurityTab, RolesTab, LinkNodesTab, AIMcpTab } from './advanced.js';

const TABS = [
  { key: 'reservations', text: '预约', view: ReservationsTab },
  { key: 'leases', text: '租约', view: LeasesTab },
  { key: 'apks', text: 'APK 库', view: ApksTab },
  { key: 'users', text: '用户', view: UsersTab, admin: true },
  { key: 'tokens', text: 'API Token', view: TokensTab, admin: true },
  { key: 'audit', text: '审计', view: AuditTab, admin: true },
  { key: 'health', text: '系统状态', view: HealthTab },
  { key: 'security', text: '账号安全', view: SecurityTab },
  { key: 'roles', text: '角色与空间', view: RolesTab, admin: true },
  { key: 'link', text: '链路与节点', view: LinkNodesTab },
  { key: 'ai', text: 'AI/MCP/KB', view: AIMcpTab, admin: true },
];

/** 系统设置（REQ-001 / REQ-007 / REQ-012 / REQ-018） */
export function Settings(el, { params }) {
  const key = TABS.some((t) => t.key === params.tab) ? params.tab : 'reservations';
  const tab = TABS.find((t) => t.key === key);
  const body = h('div.tab-page');
  mount(el, h('div.page',
    h('div.tabs.tabs-line', TABS.map((t) => h(`a.tab${t.key === key ? '.active' : ''}`, { href: `#/settings/${t.key}` }, t.text, t.admin ? h('small.muted', ' 管理员') : null))),
    body));
  if (tab.admin && !session.isAdmin) {
    mount(body, h('div.state.state-error', h('div.state-icon', '!'), h('p', '需要管理员权限')));
    return undefined;
  }
  // 断网恢复后自动重新加载当前 Tab（REQ-020）
  let cleanup = tab.view(body, { go });
  const off = on('net', (online) => {
    if (!online) return;
    if (typeof cleanup === 'function') cleanup();
    mount(body);
    cleanup = tab.view(body, { go });
  });
  return () => { off(); if (typeof cleanup === 'function') cleanup(); };
}
