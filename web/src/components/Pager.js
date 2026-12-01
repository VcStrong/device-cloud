import { h } from '../lib/dom.js';
/** 分页（默认 20 条/页，最多 100，REQ-020） */
export function pager({ page, pageSize, total }, onChange) {
  const pages = Math.max(1, Math.ceil(total / pageSize));
  return h('div.pager',
    h('span.muted', `共 ${total} 条`),
    h('button.btn.btn-sm', { disabled: page <= 1, onclick: () => onChange(page - 1, pageSize) }, '上一页'),
    h('span', `${page} / ${pages}`),
    h('button.btn.btn-sm', { disabled: page >= pages, onclick: () => onChange(page + 1, pageSize) }, '下一页'),
    h('select.select-sm', { 'aria-label': '每页条数', onchange: (e) => onChange(1, Number(e.target.value)) },
      [20, 50, 100].map((n) => h('option', { value: n, selected: n === pageSize }, `${n} 条/页`))));
}
