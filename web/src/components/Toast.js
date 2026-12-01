import { h } from '../lib/dom.js';

let box;
/** @param {string} msg @param {'info'|'ok'|'warn'|'error'} [kind] @param {number} [ms] */
export function toast(msg, kind = 'info', ms = 3500) {
  if (!box) { box = h('div.toasts', { role: 'status', 'aria-live': 'polite' }); document.body.append(box); }
  const el = h(`div.toast.toast-${kind}`, h('span', msg), h('button.toast-x', { 'aria-label': '关闭', onclick: () => el.remove() }, '×'));
  box.append(el);
  if (ms) setTimeout(() => el.remove(), ms);
  return el;
}
export const toastError = (e) => toast(e?.message || String(e), 'error', 6000);
