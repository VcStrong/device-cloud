// 控制通道（REQ-009）：{seq, idem, type, ...} → {ack, ok, error?, dup?}
// 断线重连后，没 ACK 的指令按 seq 原样重放（同一个 idem），服务端按幂等键去重，不会重复执行。
import { ReconnectingWS } from './ws.js';

export class ControlChannel {
  /**
   * @param {number|string} deviceId
   * @param {{leaseId:()=>any, onState?:(s:string, info?:any)=>void, onFatal?:(code:number, reason:string)=>void,
   *          onMessage?:(m:any)=>void, onAckError?:(cmd:any, error:string)=>void, wsFactory?:(path:string, opts:any)=>any}} o
   */
  constructor(deviceId, o) {
    this.o = o;
    this.seq = 0;
    this.prefix = `${Date.now().toString(36)}${Math.random().toString(36).slice(2, 6)}`;
    /** @type {Map<number, {msg:any, resolve:(v:any)=>void, sent:number}>} */
    this.pending = new Map();
    this.ready = false;
    this.adbMode = '';
    const factory = o.wsFactory || ((p, opts) => new ReconnectingWS(p, opts));
    this.ws = factory(`/ws/devices/${deviceId}/control`, {
      query: () => ({ leaseId: o.leaseId() }),
      onOpen: () => this.flush(),
      onState: (s, info) => { if (s !== 'open') this.ready = false; o.onState?.(s, info); },
      onFatal: (code, reason) => {
        for (const p of this.pending.values()) p.resolve({ ok: false, error: reason || '控制通道已关闭' });
        this.pending.clear();
        o.onFatal?.(code, reason);
      },
      onMessage: (ev) => this.onMessage(ev),
    });
  }

  onMessage(ev) {
    let m;
    try { m = JSON.parse(typeof ev === 'string' ? ev : ev.data); } catch { return; }
    if (m.ack != null) {
      const p = this.pending.get(m.ack);
      if (p) {
        this.pending.delete(m.ack);
        if (!m.ok && !m.dup) this.o.onAckError?.(p.msg, m.error || '执行失败');
        p.resolve(m);
      }
      return;
    }
    if (m.type === 'ready') { this.ready = true; this.adbMode = ''; }
    if (m.type === 'mode' && m.mode === 'adb') { this.ready = true; this.adbMode = m.reason || 'adb 模式'; }
    this.o.onMessage?.(m);
  }

  /** 发送指令；返回 ACK Promise */
  send(cmd) {
    const seq = ++this.seq;
    const msg = { seq, idem: `${this.prefix}-${seq}`, ...cmd };
    return new Promise((resolve) => {
      this.pending.set(seq, { msg, resolve, sent: 0 });
      if (this.ws.open) { this.ws.send(JSON.stringify(msg)); this.pending.get(seq).sent++; }
    });
  }

  /** 重连后按 seq 顺序重放未 ACK 的指令 */
  flush() {
    const list = [...this.pending.entries()].sort((a, b) => a[0] - b[0]);
    for (const [, p] of list) { this.ws.send(JSON.stringify(p.msg)); p.sent++; }
  }

  close() { this.ws.close(); }
}
