// WS 自动重连（指数退避 1s→30s）+ 关闭码处理（REQ-008 / REQ-020）。
import { session, toLogin } from './session.js';
import { emit } from './bus.js';

export function wsUrl(path, query = {}) {
  const proto = location.protocol === 'https:' ? 'wss' : 'ws';
  const sp = new URLSearchParams();
  sp.set('token', session.token);
  for (const [k, v] of Object.entries(query)) if (v != null && v !== '') sp.set(k, String(v));
  return `${proto}://${location.host}${path}?${sp}`;
}

/** 第 n 次重连的等待毫秒：1s, 2s, 4s … 封顶 30s */
export function backoffDelay(attempt, base = 1000, max = 30000) {
  return Math.min(max, base * 2 ** Math.max(0, attempt));
}

/**
 * @typedef {'connecting'|'open'|'retrying'|'closed'} WsState
 * @typedef {{
 *   query?: () => Record<string, any>,
 *   binaryType?: BinaryType,
 *   onOpen?: (ws: WebSocket) => void,
 *   onReady?: (ws: WebSocket) => void,  // 收到首条消息（真正连上）
 *   onMessage?: (ev: MessageEvent) => void,
 *   onState?: (s: WsState, info?: {code?: number, reason?: string, delay?: number}) => void,
 *   onFatal?: (code: number, reason: string) => void,
 *   reconnect?: boolean,
 * }} WsOptions
 */
/** 连接保持这么久就算稳定，断开后退避从 1 秒重新算 */
export const STABLE_MS = 15000;

export class ReconnectingWS {
  /** @param {string} path @param {WsOptions} opts */
  constructor(path, opts = {}) {
    this.path = path;
    this.opts = { reconnect: true, ...opts };
    this.attempt = 0;
    this.stopped = false;
    /** @type {WebSocket|null} */
    this.ws = null;
    this.timer = 0;
    this._onOnline = () => { if (!this.ws && !this.stopped) this._retryNow(); };
    window.addEventListener('online', this._onOnline);
    this._connect();
  }

  _connect() {
    if (this.stopped) return;
    this.opts.onState?.('connecting');
    let ws;
    try {
      ws = new WebSocket(wsUrl(this.path, this.opts.query?.() || {}));
    } catch (e) {
      this._schedule();
      return;
    }
    ws.binaryType = this.opts.binaryType || 'arraybuffer';
    this.ws = ws;
    let ready = false;
    let openedAt = 0;
    ws.onopen = () => {
      // 注意：服务端会先 accept 再用关闭码拒绝（设备离线 / 不可用），所以 onopen 不清零退避，
      // 收到首条消息才算真正连上（见 onmessage）
      openedAt = Date.now();
      this.opts.onState?.('open');
      this.opts.onOpen?.(ws);
    };
    ws.onmessage = (ev) => {
      if (!ready) {
        ready = true;
        this.attempt = 0;
        this.opts.onReady?.(ws);
      }
      this.opts.onMessage?.(ev);
    };
    ws.onclose = (ev) => {
      if (this.ws !== ws) return;
      this.ws = null;
      if (this.stopped) return;
      // 连得够久（没消息的 logcat 等）也算稳定过，下次从 1 秒开始
      if (openedAt && Date.now() - openedAt >= STABLE_MS) this.attempt = 0;
      if (ev.code === 4401) {
        this.stopped = true;
        this.opts.onState?.('closed', { code: ev.code, reason: ev.reason });
        toLogin();
        return;
      }
      if (ev.code === 4403 || ev.code === 4404 || !this.opts.reconnect) {
        this.stopped = true;
        this.opts.onState?.('closed', { code: ev.code, reason: ev.reason });
        this.opts.onFatal?.(ev.code, ev.reason || '');
        return;
      }
      this._schedule(ev.code, ev.reason);
    };
  }

  _schedule(code, reason) {
    const delay = backoffDelay(this.attempt++);
    this.opts.onState?.('retrying', { code, reason, delay });
    clearTimeout(this.timer);
    this.timer = setTimeout(() => this._connect(), delay);
  }

  _retryNow() {
    clearTimeout(this.timer);
    this.attempt = 0;
    this._connect();
  }

  get open() { return this.ws?.readyState === WebSocket.OPEN; }

  send(data) {
    if (!this.open) return false;
    this.ws.send(typeof data === 'string' || data instanceof ArrayBuffer || ArrayBuffer.isView(data) ? data : JSON.stringify(data));
    return true;
  }

  close() {
    this.stopped = true;
    clearTimeout(this.timer);
    window.removeEventListener('online', this._onOnline);
    const ws = this.ws;
    this.ws = null;
    if (ws) {
      ws.onclose = null;
      try { ws.close(1000); } catch { /* ignore */ }
    }
  }
}

// ---- 全局事件通道 /ws/events（设备状态、告警、租约、预约、Run 进度）----
let events = null;
export const netState = { online: true };

export function startEvents() {
  if (events) return;
  events = new ReconnectingWS('/ws/events', {
    onMessage(ev) {
      let m;
      try { m = JSON.parse(ev.data); } catch { return; }
      if (!m || !m.type) return;
      emit('event', m);
      emit(`event:${m.type}`, m.data);
    },
    onState(s) {
      if (s === 'connecting') return; // 连接中不算断网，避免首次加载闪一下横幅
      const online = s === 'open';
      if (online !== netState.online) {
        netState.online = online;
        emit('net', online);
      }
    },
  });
}

export function stopEvents() {
  events?.close();
  events = null;
}
