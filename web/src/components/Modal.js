import { h } from '../lib/dom.js';

/**
 * 通用弹框。返回 {el, close}；onClose 在关闭时调用。
 * @param {{title:string, body:Node|Node[], footer?:Node|Node[], wide?:boolean, onClose?:()=>void}} o
 */
export function openModal(o) {
  const close = () => { mask.remove(); document.removeEventListener('keydown', onKey); o.onClose?.(); };
  const onKey = (e) => { if (e.key === 'Escape') close(); };
  const dlg = h(`div.modal${o.wide ? '.modal-wide' : ''}`, { role: 'dialog', 'aria-modal': 'true', 'aria-label': o.title },
    h('div.modal-hd', h('h3', o.title), h('button.icon-btn', { 'aria-label': '关闭', onclick: close }, '×')),
    h('div.modal-bd', o.body),
    o.footer ? h('div.modal-ft', o.footer) : null);
  const mask = h('div.mask', { onmousedown: (e) => { if (e.target === mask) close(); } }, dlg);
  document.body.append(mask);
  document.addEventListener('keydown', onKey);
  setTimeout(() => dlg.querySelector('input,select,textarea,button.btn-primary')?.focus(), 0);
  return { el: dlg, close };
}

/** 二次确认，resolve(true/false) */
export function confirmDialog({ title = '确认操作', message, okText = '确定', danger = false }) {
  return new Promise((resolve) => {
    let done = false;
    const finish = (v) => { if (!done) { done = true; resolve(v); m.close(); } };
    const m = openModal({
      title,
      body: h('p.confirm-msg', message),
      footer: [
        h('button.btn', { onclick: () => finish(false) }, '取消'),
        h(`button.btn.${danger ? 'btn-danger' : 'btn-primary'}`, { onclick: () => finish(true) }, okText),
      ],
      onClose: () => { if (!done) { done = true; resolve(false); } },
    });
  });
}

/** 简单表单弹框：fields=[{name,label,type,value,required,options,placeholder}]，resolve(values|null) */
export function formDialog({ title, fields, okText = '确定', submit }) {
  return new Promise((resolve) => {
    const inputs = {};
    const err = h('p.form-err');
    const rows = fields.map((f) => {
      let input;
      if (f.type === 'select') {
        input = h('select', { name: f.name }, f.options.map((op) => h('option', { value: op.value, selected: op.value === f.value }, op.label)));
      } else if (f.type === 'textarea') {
        input = h('textarea', { name: f.name, rows: 4, placeholder: f.placeholder || '' }, f.value || '');
      } else {
        input = h('input', { name: f.name, type: f.type || 'text', value: f.value ?? '', placeholder: f.placeholder || '', required: f.required, min: f.min, max: f.max, step: f.type === 'number' ? (f.step || 'any') : undefined });
      }
      inputs[f.name] = input;
      return h('label.field', h('span', f.label), input, f.hint ? h('small.hint', f.hint) : null);
    });
    let done = false;
    const ok = h('button.btn.btn-primary', { type: 'submit' }, okText);
    const form = h('form.form', {
      onsubmit: async (e) => {
        e.preventDefault();
        const vals = {};
        for (const [k, el] of Object.entries(inputs)) vals[k] = el.value.trim();
        for (const f of fields) if (f.required && !vals[f.name]) { err.textContent = `请填写${f.label}`; return; }
        if (submit) {
          ok.disabled = true;
          try { await submit(vals); } catch (ex) { err.textContent = ex.message; ok.disabled = false; return; }
        }
        done = true; resolve(vals); m.close();
      },
    }, rows, err, h('div.modal-ft.inline', h('button.btn', { type: 'button', onclick: () => m.close() }, '取消'), ok));
    const m = openModal({ title, body: form, onClose: () => { if (!done) resolve(null); } });
  });
}
