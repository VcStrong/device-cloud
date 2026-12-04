import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { session } from '../src/lib/session.js';
import * as api from '../src/api/wireless.js';

describe('wireless API', () => {
  let calls;
  beforeEach(() => {
    session.set('t', { id: 1, username: 'admin', role: 'admin' });
    calls = [];
    vi.stubGlobal('fetch', async (url, opts) => {
      calls.push({ url, method: opts.method, body: opts.body ? JSON.parse(opts.body) : null });
      return { status: 200, headers: { get: () => 'application/json' }, text: async () => JSON.stringify({ code: 0, message: 'ok', data: { devices: [] } }) };
    });
  });
  afterEach(() => { vi.unstubAllGlobals(); session.clear(); });

  it('二维码注册令牌', async () => {
    await api.createToken({ workspace: 'lab' });
    expect(calls[0].url).toBe('/api/v1/wireless/tokens');
    expect(calls[0].method).toBe('POST');
    expect(calls[0].body).toEqual({ workspace: 'lab' });
  });

  it('手机端上报注册走公开接口', async () => {
    await api.register({ token: 'DCW-x', serial: 'S1', ip: '192.168.1.2', port: 5555 });
    expect(calls[0].url).toBe('/api/v1/wireless/register');
    expect(calls[0].body.serial).toBe('S1');
  });

  it('一键转无线只传 deviceIds，不填设备号', async () => {
    await api.usbToWireless([1, 2, 3]);
    expect(calls[0].url).toBe('/api/v1/wireless/usb-to-wireless');
    expect(calls[0].body).toEqual({ deviceIds: [1, 2, 3], port: 5555 });
  });

  it('配对 / USB 转无线 / 发现 / 管理', async () => {
    await api.pair({ pairAddr: '1.2.3.4:7135', code: '123456', connectAddr: '1.2.3.4:5555' });
    expect(calls[0].url).toBe('/api/v1/wireless/pair');
    await api.tcpip({ serial: 'S1', port: 5555 });
    expect(calls[1].url).toBe('/api/v1/wireless/tcpip');
    await api.discover(3000);
    expect(calls[2].url).toContain('/api/v1/wireless/discover?timeout=3000');
    await api.listRemembered();
    expect(calls[3].url).toBe('/api/v1/wireless/devices');
    await api.offlineRemembered(7);
    expect(calls[4].url).toBe('/api/v1/wireless/devices/7/offline');
    await api.forgetRemembered(7);
    expect(calls[5].method).toBe('DELETE');
    await api.revokeToken(3);
    expect(calls[6].url).toBe('/api/v1/wireless/tokens/3');
  });
});

// 「＋ 添加设备 → USB 转无线」：自动列出线连手机、默认全选、点一下就转（不用先去设备墙勾选）
describe('AddDevice · USB 转无线页签', () => {
  let calls;
  const devices = [
    { id: 1, brand: 'Google', model: 'Pixel 7', androidVersion: '14', status: 'idle', adbSerial: 'PIX7USB' },
    { id: 2, brand: 'Redmi', model: 'K60', androidVersion: '15', status: 'leased', adbSerial: 'K60USB' },
    { id: 3, brand: 'OPPO', model: 'Find X7', androidVersion: '14', status: 'idle', adbSerial: '192.168.1.48:5555' },
    { id: 4, brand: 'OPPO', model: 'R11', androidVersion: '8.1', status: 'offline', adbSerial: 'R11USB' },
  ];
  const wait = async (fn) => { for (let i = 0; i < 50 && !fn(); i++) await new Promise((r) => setTimeout(r, 10)); return fn(); };
  beforeEach(() => {
    session.set('t', { id: 1, username: 'admin', role: 'admin' });
    calls = [];
    vi.stubGlobal('fetch', async (url, opts) => {
      const body = opts.body ? JSON.parse(opts.body) : null;
      calls.push({ url, method: opts.method, body });
      let data = {};
      if (url.startsWith('/api/v1/devices')) data = { items: devices, total: devices.length };
      if (url === '/api/v1/wireless/usb-to-wireless') {
        data = { results: body.deviceIds.map((id) => ({ deviceId: id, ok: id !== 2, addr: id !== 2 ? `192.168.1.${40 + id}:5555` : '', message: id !== 2 ? '一键转无线成功；已装控制程序' : '无线连接失败：timeout' })) };
      }
      return { status: 200, headers: { get: () => 'application/json' }, text: async () => JSON.stringify({ code: 0, message: 'ok', data }) };
    });
  });
  afterEach(() => { vi.unstubAllGlobals(); session.clear(); document.body.innerHTML = ''; });

  it('默认打开 USB 转无线，列出在线线连设备并全选，一键提交并逐台显示结果', async () => {
    const { addDeviceDialog } = await import('../src/components/AddDevice.js');
    let changed = 0;
    const m = addDeviceDialog(() => { changed++; });
    expect(m.el.querySelector('.seg-btn.active').textContent).toBe('USB 转无线');
    await wait(() => m.el.querySelector('.usb-list'));
    const boxes = [...m.el.querySelectorAll('.usb-list input[type=checkbox]')];
    expect(boxes.length).toBe(2); // 无线的、离线的不列
    expect(boxes.every((b) => b.checked)).toBe(true);
    expect(m.el.querySelector('.usb-list').textContent).toContain('Google Pixel 7');
    const btn = () => [...m.el.querySelectorAll('button')].find((b) => b.textContent.includes('一键转无线（'));
    expect(btn().textContent).toBe('一键转无线（2 台）');
    btn().click();
    await wait(() => m.el.querySelector('.usb-results'));
    const post = calls.find((c) => c.url === '/api/v1/wireless/usb-to-wireless');
    expect(post.body).toEqual({ deviceIds: [1, 2], port: 5555 });
    const res = m.el.querySelector('.usb-results').textContent;
    expect(res).toContain('✓ Google Pixel 7：一键转无线成功');
    expect(res).toContain('✗ Redmi K60：无线连接失败');
    expect(changed).toBe(1);
    m.close();
  });

  it('取消勾选后只转剩下的；一台都没勾时按钮禁用', async () => {
    const { addDeviceDialog } = await import('../src/components/AddDevice.js');
    const m = addDeviceDialog(null, { tab: 'usb' });
    await wait(() => m.el.querySelector('.usb-list'));
    const uncheck = (i) => { const b = m.el.querySelectorAll('.usb-list input[type=checkbox]')[i]; b.checked = false; b.dispatchEvent(new Event('change')); };
    uncheck(1);
    const btn = () => [...m.el.querySelectorAll('button')].find((b) => b.textContent.includes('一键转无线（'));
    expect(btn().textContent).toBe('一键转无线（1 台）');
    uncheck(0);
    expect(btn().disabled).toBe(true);
    m.close();
  });
});
