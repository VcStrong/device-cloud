// 「＋ 添加设备」：USB 一键转无线（自动列出线连设备）/ 扫码注册 / Android 11+ 无线配对 / Android 10- USB 转无线 / 局域网发现 / 已注册设备。
import { h, mount } from '../lib/dom.js';
import { openModal, confirmDialog } from './Modal.js';
import { toast, toastError } from './Toast.js';
import { qrSVG } from '../lib/qr.js';
import * as api from '../api/wireless.js';
import { listDevices } from '../api/devices.js';
import { usbConvertible } from '../lib/devices.js';
import { deviceLabel } from '../lib/format.js';

const TABS = [
  ['usb', 'USB 转无线'],
  ['qr', '扫码注册'],
  ['pair', '无线配对'],
  ['discover', '局域网发现'],
  ['devices', '已注册设备'],
];

/**
 * @param {()=>void} [onChanged] 设备列表刷新回调
 * @param {{tab?:string}} [opts] tab 指定打开时的页签（默认「USB 转无线」）
 */
export function addDeviceDialog(onChanged, opts = {}) {
  let tab = TABS.some(([k]) => k === opts.tab) ? opts.tab : 'usb';
  let usbList = [];          // 线连在线的设备
  const usbPicked = new Set(); // 勾选的 deviceId
  let usbResults = null;     // 上一次转换逐台结果
  let usbBusy = false;
  let enrolled = null; // {token, qr, enrollUrl, expiresAt}
  let discovered = [];
  let remembered = [];
  const content = h('div.add-device');
  const tabsEl = h('div.seg');
  const m = openModal({
    title: '＋ 添加设备（USB 转无线 / 扫码 / 无线配对）',
    wide: true,
    body: h('div.stack', tabsEl, content,
      h('p.muted', '仅 Android + 同一内网；iOS 与跨网段 relay 暂不支持。')),
  });

  const changed = () => { try { onChanged?.(); } catch { /* 忽略刷新回调异常 */ } };

  function renderTabs() {
    mount(tabsEl, TABS.map(([key, label]) =>
      h(`button.seg-btn${tab === key ? '.active' : ''}`, { onclick: () => { tab = key; render(); } }, label)));
  }

  async function render() {
    renderTabs();
    mount(content, h('div.pad.muted', '加载中…'));
    try {
      if (tab === 'usb') return await renderUSB(true);
      if (tab === 'qr') return renderQR();
      if (tab === 'pair') return renderPair();
      if (tab === 'discover') return renderDiscover();
      return renderDevices();
    } catch (e) {
      mount(content, h('div.pad', h('p.state-error', e.message || String(e))));
    }
  }

  // 已线连的手机：自动列出来、默认全选，点一下就转，不用找设备号
  async function loadUSB() {
    const all = [];
    for (let page = 1; page < 50; page++) {
      const res = await listDevices({ page, pageSize: 100 });
      all.push(...(res.items || []));
      if (all.length >= res.total || !(res.items || []).length) break;
    }
    usbList = usbConvertible(all);
    usbPicked.clear();
    for (const d of usbList) usbPicked.add(d.id);
  }

  async function convertUSB() {
    const ids = usbList.filter((d) => usbPicked.has(d.id)).map((d) => d.id);
    if (!ids.length || usbBusy) return;
    usbBusy = true;
    renderUSB(false);
    try {
      const r = await api.usbToWireless(ids);
      usbResults = r.results || [];
      const good = usbResults.filter((x) => x.ok).length;
      toast(`已转无线 ${good}/${usbResults.length} 台`, good ? 'ok' : 'warn', 6000);
      changed();
    } catch (e) { toastError(e); }
    usbBusy = false;
    try { await loadUSB(); } catch { /* 列表刷新失败不影响结果展示 */ }
    if (tab === 'usb') renderUSB(false);
  }

  async function renderUSB(reload) {
    if (reload) { usbResults = null; await loadUSB(); }
    if (tab !== 'usb') return;
    const n = usbList.filter((d) => usbPicked.has(d.id)).length;
    const nameOf = (r) => { const d = usbList.find((x) => x.id === r.deviceId); return d ? deviceLabel(d) : (r.serial || `设备 ${r.deviceId}`); };
    mount(content, h('div.pad.stack',
      h('p', '下面是已经用 USB 线连上的手机，默认全选，点「一键转无线」即可：平台自动开无线、连上并装好控制程序，完成后就能拔线。手机和这台电脑要连同一个 Wi-Fi / 内网。'),
      usbList.length
        ? h('div.stack.usb-list', ...usbList.map((d) => h('label.card.row',
            h('input', { type: 'checkbox', checked: usbPicked.has(d.id), disabled: usbBusy, 'aria-label': `选择 ${deviceLabel(d)}`,
              onchange: (e) => { if (e.target.checked) usbPicked.add(d.id); else usbPicked.delete(d.id); renderUSB(false); } }),
            h('div.grow', h('strong', deviceLabel(d)), h('div.muted', `Android ${d.androidVersion || '?'} · USB 线连`)))))
        : h('p.muted', usbResults ? '没有还在用 USB 线连的在线设备了。' : '没有检测到 USB 线连的在线设备：请用数据线接上手机并在手机上允许 USB 调试，再点「刷新」。'),
      usbResults
        ? h('div.stack.usb-results', ...usbResults.map((r) => h(`div.${r.ok ? 'usb-ok' : 'usb-fail'}`, `${r.ok ? '✓' : '✗'} ${nameOf(r)}：${r.message}${r.addr ? `（${r.addr}）` : ''}`)))
        : null,
      h('div.row',
        h('button.btn.btn-primary', { disabled: !n || usbBusy, onclick: convertUSB }, usbBusy ? '正在转无线…' : `一键转无线（${n} 台）`),
        h('button.btn.btn-ghost', { disabled: usbBusy, onclick: () => renderUSB(true).catch(toastError) }, '刷新'))));
  }

  async function genQR() {
    try {
      const r = await api.createToken({});
      enrolled = r;
      renderQR();
      toast('配对二维码已生成，一次性有效', 'ok');
    } catch (e) { toastError(e); }
  }

  function copy(text) {
    if (navigator.clipboard?.writeText) navigator.clipboard.writeText(text).then(() => toast('已复制', 'ok'), () => toast('复制失败，请手动复制', 'warn'));
    else toast('当前浏览器不支持一键复制', 'warn');
  }

  function renderQR() {
    const exp = enrolled?.expiresAt ? new Date(enrolled.expiresAt).toLocaleString() : '';
    mount(content,
      h('div.pad.stack',
        h('p', '手机已经用 USB 线连着？切到「USB 转无线」页签，一键就能转。'),
        h('p', '新手机扫码后打开报名页 → 安装控制程序 → 自动上报型号 / 系统 / 序列号 / IP 完成注册。'),
        enrolled
          ? h('div.stack',
              (() => { const box = h('div.qr-box', { style: { display: 'flex', justifyContent: 'center', padding: '8px', background: '#fff', border: '1px solid var(--line)' } }); box.innerHTML = qrSVG(enrolled.qr, { scale: 4, margin: 2 }); return box; })(),
              h('p.muted', `有效期至 ${exp}；令牌一次性，注册后即失效。`),
              h('div.row',
                h('button.btn', { onclick: () => copy(enrolled.enrollUrl) }, '复制报名地址'),
                h('button.btn.btn-ghost', { onclick: genQR }, '重新生成')),
              h('details', h('summary', '报名地址'), h('code', enrolled.enrollUrl)))
          : h('div.stack',
              h('button.btn.btn-primary', { onclick: genQR }, '生成配对二维码'),
              h('p.muted', '二维码内含平台地址和一次性令牌，不会外传。'))));
  }

  function renderPair() {
    mount(content, h('form.form.pad', { onsubmit: async (e) => {
      e.preventDefault();
      const fd = new FormData(e.target);
      try {
        const r = await api.pair({
          pairAddr: String(fd.get('pairAddr') || '').trim(),
          code: String(fd.get('code') || '').trim(),
          connectAddr: String(fd.get('connectAddr') || '').trim(),
        });
        toast(`已配对并连接 ${r.addr}`, 'ok');
        changed();
        tab = 'devices'; render();
      } catch (ex) { toastError(ex); }
    } },
      h('p.muted', 'Android 11+：手机上打开「开发者选项 → 无线调试 → 使用配对码配对设备」，把配对地址、6 位配对码填进来；连接地址一般是手机的 Wi-Fi IP:5555。'),
      h('label.field', h('span', '配对地址 ip:port'), h('input', { name: 'pairAddr', placeholder: '192.168.1.42:7135', required: true })),
      h('label.field', h('span', '配对码'), h('input', { name: 'code', placeholder: '123456', required: true })),
      h('label.field', h('span', '连接地址 ip:port'), h('input', { name: 'connectAddr', placeholder: '192.168.1.42:5555', required: true })),
      h('div.modal-ft.inline', h('button.btn.btn-primary', { type: 'submit' }, '配对并连接'))));
  }

  async function scan() {
    try {
      const r = await api.discover(3000);
      discovered = r.devices || [];
      renderDiscover();
      toast(`发现 ${discovered.length} 台待配对设备`, 'ok');
    } catch (e) { toastError(e); }
  }

  function renderDiscover() {
    mount(content, h('div.pad.stack',
      h('p.muted', '扫描同一内网里正在广播的控制程序（mDNS）。发现后填配对码即可一键配对。'),
      h('button.btn', { onclick: scan }, '扫描局域网'),
      discovered.length
        ? h('div.stack', ...discovered.map((d) => h('div.card.row',
            h('div.grow', h('strong', d.model || '待配对设备'), h('div.muted', `${d.addr}${d.serial ? ' · ' + d.serial : ''}`)),
            h('button.btn.btn-sm', { onclick: () => {
              tab = 'pair'; render();
              setTimeout(() => {
                const input = m.el.querySelector('input[name=connectAddr]');
                if (input) input.value = d.addr;
              }, 0);
            } }, '配对'))))
        : h('p.muted', '暂无发现结果；也可直接用「扫码注册」或「无线配对」。')));
  }

  async function loadDevices() {
    const r = await api.listRemembered();
    remembered = r.devices || [];
  }

  async function renderDevices() {
    await loadDevices();
    mount(content, h('div.pad.stack',
      remembered.length
        ? h('div.stack', ...remembered.map((d) => h('div.card.row',
            h('div.grow',
              h('strong', d.model || d.serial || d.addr),
              h('div.muted', `${d.addr} · ${d.workspace} · ${statusText(d.status)}${d.lastSeenAt ? ' · ' + new Date(d.lastSeenAt).toLocaleString() : ''}`)),
            h('button.btn.btn-xs.btn-ghost', { onclick: async () => {
              try { await api.offlineRemembered(d.id); toast('已下线', 'ok'); renderDevices(); } catch (e) { toastError(e); }
            } }, '下线'),
            h('button.btn.btn-xs.btn-ghost', { onclick: async () => {
              if (!await confirmDialog({ title: '删除设备', message: `删除记忆的无线连接 ${d.addr}？设备记录会在 Provider 上报后自然转离线。`, danger: true })) return;
              try { await api.forgetRemembered(d.id); toast('已删除', 'ok'); changed(); renderDevices(); } catch (e) { toastError(e); }
            } }, '删除'))))
        : h('p.muted', '暂无记忆的无线设备。'),
      h('button.btn.btn-ghost', { onclick: () => { renderDevices(); } }, '刷新')));
  }

  function statusText(s) {
    return { online: '在线', offline: '离线', registered: '已注册' }[s] || s;
  }

  render();
  return m;
}
