import { describe, it, expect, beforeEach, vi } from 'vitest';
import { splitNalus, nalType, codecFromSps, concat } from '../src/lib/h264.js';
import { contentRect, toNormalized, round4 } from '../src/lib/coords.js';
import { backoffDelay } from '../src/lib/ws.js';
import { parseHash, matchRoute } from '../src/lib/router.js';
import { fmtRemain, fmtDuration, fmtSize, fmtTime } from '../src/lib/format.js';
import { unwrap, buildUrl, friendlyMessage, ApiError } from '../src/api/http.js';
import { session } from '../src/lib/session.js';
import { unavailableReason } from '../src/lib/devices.js';
import { ControlChannel } from '../src/lib/control.js';
import { h } from '../src/lib/dom.js';

describe('h264', () => {
  it('splits Annex-B with 3- and 4-byte start codes', () => {
    const buf = new Uint8Array([0, 0, 0, 1, 0x67, 0x42, 0xc0, 0x1f, 0, 0, 1, 0x68, 0xce, 0, 0, 0, 1, 0x65, 0x88, 0x84]);
    const n = splitNalus(buf);
    expect(n.map(nalType)).toEqual([7, 8, 5]);
    expect([...n[0]]).toEqual([0x67, 0x42, 0xc0, 0x1f]);
    expect(codecFromSps(n[0])).toBe('avc1.42c01f');
  });
  it('treats data without start code as one NAL', () => {
    expect(splitNalus(new Uint8Array([0x41, 1, 2])).map(nalType)).toEqual([1]);
  });
  it('concat', () => { expect([...concat(new Uint8Array([1]), new Uint8Array([2, 3]))]).toEqual([1, 2, 3]); });
});

describe('coords', () => {
  it('maps letterboxed canvas to normalized coords (4 decimals)', () => {
    // 元素 400×400，画面 1080×2400（竖屏）→ 宽 180，左右各留白 110
    const box = { width: 400, height: 400 }, media = { width: 1080, height: 2400 };
    const r = contentRect(box, media);
    expect(r.w).toBeCloseTo(180); expect(r.x).toBeCloseTo(110);
    expect(toNormalized(200, 200, box, media)).toEqual({ x: 0.5, y: 0.5 });
    expect(toNormalized(110, 0, box, media)).toEqual({ x: 0, y: 0 });
    expect(toNormalized(50, 200, box, media)).toBeNull(); // 点在留白里
    const n = toNormalized(123.456, 77.7, box, media);
    expect(String(n.x).split('.')[1]?.length || 0).toBeLessThanOrEqual(4);
  });
  it('round4 clamps to 0..1', () => {
    expect(round4(1.2)).toBe(1); expect(round4(-1)).toBe(0); expect(round4(0.123456)).toBe(0.1235);
  });
  it('error ≤ 1 pixel ratio when mapping back to device pixels', () => {
    const box = { width: 360, height: 800 }, media = { width: 1080, height: 2400 };
    for (const [px, py] of [[10, 10], [180, 400], [359, 799], [77, 523]]) {
      const n = toNormalized(px, py, box, media);
      const devX = n.x * 1080, devY = n.y * 2400;
      expect(Math.abs(devX - px * 3)).toBeLessThanOrEqual(1);
      expect(Math.abs(devY - py * 3)).toBeLessThanOrEqual(1);
    }
  });
});

describe('ws backoff', () => {
  it('1s → 30s exponential', () => {
    expect([0, 1, 2, 3, 4, 5, 6, 10].map((a) => backoffDelay(a))).toEqual([1000, 2000, 4000, 8000, 16000, 30000, 30000, 30000]);
  });
});

describe('router', () => {
  const routes = [{ pattern: '/devices' }, { pattern: '/remote/:id' }, { pattern: '/jobs/new' }, { pattern: '/jobs/:id' }];
  it('parses hash and params', () => {
    const { path, query } = parseHash('#/remote/12?x=1');
    expect(path).toBe('/remote/12'); expect(query.get('x')).toBe('1');
    expect(matchRoute(routes, path).params).toEqual({ id: '12' });
    expect(matchRoute(routes, '/jobs/new').route.pattern).toBe('/jobs/new');
    expect(matchRoute(routes, '/nope')).toBeNull();
    expect(parseHash('').path).toBe('/devices');
  });
});

describe('format', () => {
  it('formats', () => {
    expect(fmtRemain(new Date(Date.now() + 28 * 60e3 + 14e3 + 500))).toBe('28:14');
    expect(fmtDuration(840)).toBe('14m'); expect(fmtDuration(45)).toBe('45s');
    expect(fmtSize(1536)).toBe('1.5 KB');
    expect(fmtTime(null)).toBe('—');
    // 本地时区显示：UTC 字符串转本地，不直接显示原串
    const d = new Date('2026-12-01T02:03:00Z');
    expect(fmtTime('2026-12-01T02:03:00Z')).toBe(`${d.getFullYear()}-12-0${d.getDate()} ${String(d.getHours()).padStart(2, '0')}:03`);
  });
});

describe('http', () => {
  beforeEach(() => { localStorage.clear(); location.hash = '#/devices?brand=Xiaomi'; });
  it('unwraps code=0', () => {
    expect(unwrap(200, 'application/json', '{"code":0,"message":"ok","data":{"a":1}}')).toEqual({ a: 1 });
  });
  it('throws ApiError with Chinese message on non-zero code', () => {
    try { unwrap(409, 'application/json', '{"code":40901,"message":"设备正被 alice 使用（远程控制）","data":null}'); throw new Error('no'); }
    catch (e) { expect(e).toBeInstanceOf(ApiError); expect(e.code).toBe(40901); expect(e.message).toBe('设备正被 alice 使用（远程控制）'); }
  });
  it('hides English stack traces', () => {
    try { unwrap(500, 'text/plain', 'panic: runtime error: index out of range\ngoroutine 1'); }
    catch (e) { expect(e.message).toBe('服务器出错了'); }
    expect(friendlyMessage(502, 'INSTALL_FAILED_VERSION_DOWNGRADE')).toBe('INSTALL_FAILED_VERSION_DOWNGRADE');
    expect(friendlyMessage(400, 'bad json')).toBe('请求参数不对');
  });
  it('401 clears token and jumps to login keeping the path', () => {
    session.set('t', { id: 1, username: 'a', role: 'member' });
    expect(() => unwrap(401, 'application/json', '{"code":40101,"message":"登录已失效","data":null}')).toThrow();
    expect(session.token).toBe('');
    expect(location.hash).toBe('#/login?redirect=' + encodeURIComponent('/devices?brand=Xiaomi'));
  });
  it('buildUrl skips empty', () => {
    expect(buildUrl('/devices', { brand: '', status: 'idle', page: 1, x: null })).toBe('/api/v1/devices?status=idle&page=1');
  });
});

describe('devices', () => {
  beforeEach(() => session.set('t', { id: 1, username: 'me', role: 'member' }));
  it('unavailable reasons', () => {
    expect(unavailableReason({ status: 'idle' })).toBe('');
    expect(unavailableReason({ status: 'offline' })).toBe('离线');
    expect(unavailableReason({ status: 'idle', maintenance: true })).toBe('维护中');
    expect(unavailableReason({ status: 'leased', lease: { holder: 'bob', purpose: 'manual' } })).toBe('被 bob 占用（远程控制）');
    expect(unavailableReason({ status: 'leased', lease: { holder: 'me', purpose: 'manual' } })).toBe('');
  });
});

describe('control channel', () => {
  function fakeWs() {
    const ws = { open: false, sent: [], opts: null, send(d) { this.sent.push(JSON.parse(d)); }, close() {} };
    return { ws, factory: (p, opts) => { ws.path = p; ws.opts = opts; return ws; } };
  }
  it('queues while offline, replays un-ACKed commands in seq order with the same idem', async () => {
    const { ws, factory } = fakeWs();
    const ch = new ControlChannel(7, { leaseId: () => 3, wsFactory: factory });
    expect(ws.path).toBe('/ws/devices/7/control');
    const p1 = ch.send({ type: 'tap', x: 0.1, y: 0.2 });
    const p2 = ch.send({ type: 'text', text: '测试 123' });
    expect(ws.sent).toHaveLength(0);
    ws.open = true; ws.opts.onOpen();
    expect(ws.sent.map((m) => m.seq)).toEqual([1, 2]);
    ws.opts.onMessage({ data: JSON.stringify({ ack: 1, ok: true }) });
    await expect(p1).resolves.toMatchObject({ ok: true });
    // 断线重连：只重放没 ACK 的 seq=2，idem 不变
    const idem2 = ws.sent[1].idem;
    ws.sent = [];
    ws.opts.onOpen();
    expect(ws.sent).toEqual([{ seq: 2, idem: idem2, type: 'text', text: '测试 123' }]);
    ws.opts.onMessage({ data: JSON.stringify({ ack: 2, ok: true, dup: true }) });
    await expect(p2).resolves.toMatchObject({ dup: true });
    expect(ch.pending.size).toBe(0);
  });
  it('rejects pending on 4403', async () => {
    const { ws, factory } = fakeWs();
    const onFatal = vi.fn();
    const ch = new ControlChannel(7, { leaseId: () => 3, wsFactory: factory, onFatal });
    const p = ch.send({ type: 'key', key: 'home' });
    ws.opts.onFatal(4403, '没有租约');
    await expect(p).resolves.toMatchObject({ ok: false });
    expect(onFatal).toHaveBeenCalledWith(4403, '没有租约');
  });
});

describe('dom', () => {
  it('h builds elements with classes, attrs, children', () => {
    const el = h('div.a.b#x', { title: 't', dataset: { id: 3 } }, 'hi', null, [h('span', '1')]);
    expect(el.className).toBe('a b'); expect(el.id).toBe('x'); expect(el.dataset.id).toBe('3');
    expect(el.textContent).toBe('hi1');
    expect(h('tr.').tagName).toBe('TR');
  });
});
