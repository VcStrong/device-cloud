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
