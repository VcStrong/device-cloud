// 登录态：token 存 localStorage。
import { emit } from './bus.js';

const KEY = 'dc.token';
const USER = 'dc.user';

export const session = {
  get token() { return localStorage.getItem(KEY) || ''; },
  /** @type {{id:number,username:string,role:'admin'|'member'}|null} */
  get user() {
    try { return JSON.parse(localStorage.getItem(USER) || 'null'); } catch { return null; }
  },
  get isAdmin() { return this.user?.role === 'admin'; },
  set(token, user) {
    localStorage.setItem(KEY, token);
    localStorage.setItem(USER, JSON.stringify(user));
    emit('session', user);
  },
  setUser(user) { localStorage.setItem(USER, JSON.stringify(user)); emit('session', user); },
  clear() {
    localStorage.removeItem(KEY);
    localStorage.removeItem(USER);
    emit('session', null);
  },
};

/** 跳登录页并保留原路径（REQ-001） */
export function toLogin() {
  const cur = location.hash.slice(1) || '/devices';
  if (cur.startsWith('/login')) return;
  session.clear();
  location.hash = `#/login?redirect=${encodeURIComponent(cur)}`;
}
