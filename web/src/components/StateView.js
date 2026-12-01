import { h } from '../lib/dom.js';
// 四种状态：正常 / 空态 / 加载 / 报错（REQ-020）

export const loadingView = (text = '加载中…') => h('div.state.state-loading', h('span.spinner'), h('span', text));
export const emptyView = (text, action) => h('div.state.state-empty', h('div.state-icon', '∅'), h('p', text), action || null);
export function errorView(err, retry) {
  return h('div.state.state-error', { role: 'alert' },
    h('div.state-icon', '!'),
    h('p', err?.message || '加载失败'),
    retry ? h('button.btn', { onclick: retry }, '重试') : null);
}
