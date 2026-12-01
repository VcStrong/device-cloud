import { h, mount } from '../../lib/dom.js';
import { health } from '../../api/health.js';
import { fmtTime } from '../../lib/format.js';
import { loadingView, errorView } from '../../components/StateView.js';

/** 系统状态：adb / Appium / Provider（REQ-019） */
export function HealthTab(el) {
  async function load() {
    mount(el, loadingView());
    try {
      const s = await health();
      const ok = (b) => h(`span.pill.${b ? 'pill-passed' : 'pill-failed'}`, b ? '正常' : '异常');
      mount(el,
        h('div.row', h('b', `整体：${s.status === 'ok' ? '正常' : '降级'}`), h('span.muted', `服务器时区 ${s.timezone} · ${fmtTime(s.time, true)}`), h('div.grow'), h('button.btn.btn-sm', { onclick: load }, '刷新')),
        h('dl.kv',
          h('dt', 'adb'), h('dd', ok(s.adb?.ok), ' ', s.adb?.version || s.adb?.error || ''),
          h('dt', 'Appium'), h('dd', ok(s.appium?.ok), ' ', s.appium?.path || s.appium?.error || ''),
          h('dt', 'scrcpy'), h('dd', s.scrcpy?.version || ''),
          h('dt', '实时投屏'), h('dd', `${s.liveStreams ?? 0} 路（上限 6 路，超过的自动转快照）`)),
        h('h3', 'Provider'),
        h('table.table', h('thead', h('tr', ['名称', '状态', '主机', '版本', '最后心跳'].map((t) => h('th', t)))),
          h('tbody', (s.providers || []).map((p) => h('tr', h('td', p.name), h('td', ok(p.status === 'online')), h('td', p.host || ''), h('td', p.version || ''), h('td', fmtTime(p.lastSeenAt, true)))))));
    } catch (e) { mount(el, errorView(e, load)); }
  }
  load();
  return undefined;
}
