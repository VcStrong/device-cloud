import './styles/base.css';
import { h, mount } from './lib/dom.js';
import { parseHash, matchRoute, go } from './lib/router.js';
import { session } from './lib/session.js';
import { on } from './lib/bus.js';
import { startEvents, stopEvents, netState } from './lib/ws.js';
import { toast } from './components/Toast.js';
import { me } from './api/auth.js';
import { fmtTime } from './lib/format.js';

import { LoginView } from './views/login/Login.js';
import { DeviceWall } from './views/devices/DeviceWall.js';
import { RemoteControl } from './views/remote/RemoteControl.js';
import { GroupControl } from './views/groupctl/GroupControl.js';
import { JobList } from './views/jobs/JobList.js';
import { JobEdit } from './views/jobs/JobEdit.js';
import { Report } from './views/reports/Report.js';
import { GroupsView } from './views/settings/Groups.js';
import { Settings } from './views/settings/Settings.js';

const NAV = [
  { key: 'devices', to: '/devices', text: '设备墙', icon: '▦' },
  { key: 'groupctl', to: '/groupctl', text: '群控编排', icon: '⧉' },
  { key: 'jobs', to: '/jobs', text: '自动化测试', icon: '▶' },
  { key: 'reports', to: '/reports', text: '测试报告', icon: '◔' },
  { key: 'groups', to: '/groups', text: '设备分组', icon: '◫' },
  { key: 'settings', to: '/settings', text: '系统设置', icon: '⚙' },
];

const routes = [
  { pattern: '/login', view: LoginView, auth: false, layout: false },
  { pattern: '/devices', view: DeviceWall, nav: 'devices', title: '设备墙' },
  { pattern: '/remote/:id', view: RemoteControl, nav: 'devices', title: '远程控制', full: true },
  { pattern: '/groupctl', view: GroupControl, nav: 'groupctl', title: '群控编排', full: true },
  { pattern: '/jobs', view: JobList, nav: 'jobs', title: '自动化测试' },
  { pattern: '/jobs/new', view: JobEdit, nav: 'jobs', title: '新建任务', admin: true },
  { pattern: '/jobs/:id', view: JobEdit, nav: 'jobs', title: '任务' },
  { pattern: '/reports', view: Report, nav: 'reports', title: '测试报告', full: true },
  { pattern: '/groups', view: GroupsView, nav: 'groups', title: '设备分组' },
  { pattern: '/settings', view: Settings, nav: 'settings', title: '系统设置' },
  { pattern: '/settings/:tab', view: Settings, nav: 'settings', title: '系统设置' },
];

const app = document.getElementById('app');
let cleanup = null;
let shell = null; // {root, content, title, navLinks, banner, bell}
const alerts = []; // 右上角通知（REQ-003）

function buildShell() {
  const navLinks = {};
  const banner = h('div.net-banner', { role: 'alert', hidden: true }, '网络已断开，正在重连…');
  const title = h('span.crumb');
  const bellCount = h('span.badge', { hidden: true });
  const bellList = h('div.bell-list', { hidden: true });
  const bell = h('div.bell',
    h('button.icon-btn', { 'aria-label': '通知', onclick: () => { bellList.hidden = !bellList.hidden; bellCount.hidden = true; renderAlerts(); } }, '🔔', bellCount),
    bellList);
  const userName = h('span.user-name');
  const root = h('div.layout',
    h('header.topbar',
      h('a.brand', { href: '#/devices' }, h('b', '群测平台')),
      h('span.sep', '/'), title,
      h('div.grow'),
      bell,
      userName,
      h('button.btn.btn-ghost.btn-sm', { onclick: logout }, '退出')),
    banner,
    h('nav.sidenav', { 'aria-label': '主导航' },
      NAV.map((n) => (navLinks[n.key] = h('a.nav-item', { href: '#' + n.to }, h('i', n.icon), n.text)))),
    h('main.content'));
  shell = { root, content: root.querySelector('main'), title, navLinks, banner, bellCount, bellList, userName };
  return shell;
}

function renderAlerts() {
  if (!shell) return;
  mount(shell.bellList, alerts.length ? alerts.slice(0, 30).map((a) =>
    h(`div.alert-item.alert-${a.level || 'info'}`, h('div', a.message), h('small.muted', fmtTime(a.at, true)))) : h('div.muted.pad', '暂无通知'));
}

function pushAlert(a) {
  alerts.unshift(a);
  if (shell) { shell.bellCount.hidden = false; shell.bellCount.textContent = String(Math.min(99, Number(shell.bellCount.textContent || 0) + 1)); }
  renderAlerts();
}

function logout() {
  session.clear();
  stopEvents();
  go('/login');
}

async function render() {
  const { path, query } = parseHash(location.hash);
  const m = matchRoute(routes, path);
  if (!m) { go('/devices'); return; }
  const { route, params } = m;
  if (route.auth !== false && !session.token) {
    location.hash = `#/login?redirect=${encodeURIComponent(path + (query.toString() ? '?' + query : ''))}`;
    return;
  }
  document.querySelectorAll('.mask').forEach((m) => m.remove()); // 换页时关掉弹框
  if (typeof cleanup === 'function') { try { cleanup(); } catch (e) { console.error(e); } }
  cleanup = null;

  let target;
  if (route.layout === false) {
    shell = null;
    mount(app);
    target = app;
  } else {
    if (!shell || !app.contains(shell.root)) mount(app, buildShell().root);
    for (const [k, a] of Object.entries(shell.navLinks)) a.classList.toggle('active', k === route.nav);
    shell.title.textContent = route.title;
    shell.userName.textContent = session.user ? `${session.user.username} · ${session.user.role === 'admin' ? '管理员' : '成员'}` : '';
    shell.content.className = route.full ? 'content content-full' : 'content';
    shell.banner.hidden = netState.online;
    target = shell.content;
    mount(target);
    startEvents();
  }
  if (route.admin && !session.isAdmin) {
    mount(target, h('div.state.state-error', h('div.state-icon', '!'), h('p', '需要管理员权限')));
    return;
  }
  try {
    cleanup = route.view(target, { params, query, path, setTitle: (t) => { if (shell) shell.title.textContent = t; } }) || null;
  } catch (e) {
    console.error(e);
    mount(target, h('div.state.state-error', h('div.state-icon', '!'), h('p', '页面出错了：' + (e.message || e))));
  }
}

// 全局事件：断网横幅、告警、租约被收回、预约通知
on('net', (online) => {
  if (shell) shell.banner.hidden = online;
});
on('event:alert', (a) => {
  pushAlert({ ...a, at: new Date().toISOString() });
  if (a.level === 'error' || a.level === 'warn' || a.kind === 'device.offline') toast(a.message, 'warn', 6000);
});
on('event:lease.revoked', (d) => toast(d?.message || '租约已被收回', 'warn', 8000));
const RESV = {
  'reservation.started': '预约开始了，设备已为你保留，请在 15 分钟内打开',
  'reservation.waiting': '预约开始了，但设备还被别人占着，原租约到期后会转给你',
  'reservation.canceled': '预约已取消',
  'reservation.expired': '预约超过 15 分钟没打开，已自动取消',
};
for (const [t, text] of Object.entries(RESV)) {
  on(`event:${t}`, (d) => {
    // started / waiting / expired 只推给相关的人；canceled 广播时 data 是预约本身，只提示自己的
    const r = d?.reservation || d || {};
    if (t === 'reservation.canceled' && !d?.message && r.userId !== session.user?.id) return;
    const msg = d?.message || text;
    pushAlert({ level: 'info', message: msg, at: new Date().toISOString() });
    toast(msg, 'info', 8000);
  });
}
on('session', (u) => { if (!u) stopEvents(); });

window.addEventListener('hashchange', render);
window.addEventListener('offline', () => { netState.online = false; if (shell) shell.banner.hidden = false; });

// 启动：有 token 先校验一次
(async () => {
  if (session.token) {
    try { session.setUser(await me()); } catch { /* 401 已经跳登录 */ }
  }
  render();
})();
