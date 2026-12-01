import { h } from '../../lib/dom.js';
import { ReconnectingWS } from '../../lib/ws.js';
import { H264Decoder, hasWebCodecs, splitNalus, nalType } from '../../lib/h264.js';
import { toNormalized } from '../../lib/coords.js';
import { toast } from '../../components/Toast.js';

const QUALITY_TEXT = { high: '高清', medium: '标清', low: '流畅' };
const QUALITIES = ['high', 'medium', 'low'];
const LONG_PRESS_MS = 500;
const MOVE_TOLERANCE = 6; // px，小于这个距离算点击

/**
 * 实时画面（REQ-008）：视频 WS → WebCodecs 解码 → canvas；不支持 / 弱网退快照。
 * 触控：canvas 上的点击 / 长按 / 滑动换算成 0~1 归一化坐标交给 onGesture（REQ-009 / REQ-013）。
 *
 * @param {{
 *   deviceId: number|string,
 *   leaseId: () => number|string|undefined,
 *   onGesture?: (g: {type:'tap'|'longPress'|'swipe', x:number, y:number, x2?:number, y2?:number, durationMs?:number}) => void,
 *   onKey?: (e: KeyboardEvent) => void,
 *   onFatal?: (code:number, reason:string) => void,
 *   onInfo?: (info: {mode:string, quality:string, width:number, height:number, orientation?:number, rtt?:number}) => void,
 *   compact?: boolean,
 * }} o
 */
export function createScreen(o) {
  const canvas = h('canvas.screen-canvas', { tabindex: 0, 'aria-label': '手机画面' });
  const ctx = canvas.getContext('2d');
  const overlay = h('div.screen-overlay', '连接中…');
  const badge = h('div.screen-badge');
  const el = h(`div.screen${o.compact ? '.screen-compact' : ''}`, canvas, overlay, badge);

  const state = {
    mode: hasWebCodecs() ? 'live' : 'snapshot',
    quality: 'high',
    wantQuality: '', // 用户选了、服务端还没按它下发 codec 的画质
    fps: 2,
    width: 0, height: 0, orientation: 0,
    rtt: 0,
    hasFrame: false,
    connected: false,
    closed: false,
    // 自适应统计
    packets: 0, decoded: 0, badSeconds: 0, cooldownUntil: 0,
  };

  if (!hasWebCodecs()) toast('当前浏览器不支持 WebCodecs，已用快照模式；建议用新版 Chrome / Edge', 'warn', 8000);

  const decoder = hasWebCodecs() ? new H264Decoder({
    onFrame(frame) {
      state.decoded++;
      drawSource(frame, frame.displayWidth, frame.displayHeight);
      frame.close();
    },
    onError(e) { console.warn('decoder', e); },
  }) : null;

  function drawSource(src, w, h2) {
    if (canvas.width !== w || canvas.height !== h2) { canvas.width = w; canvas.height = h2; }
    ctx.drawImage(src, 0, 0, w, h2);
    if (!state.hasFrame) { state.hasFrame = true; }
    if (state.connected) setOverlay('');
  }

  function setOverlay(text, extra) {
    overlay.replaceChildren(text ? h('span', text) : '', extra || '');
    overlay.hidden = !text && !extra;
    overlay.classList.toggle('dim', !!text && state.hasFrame);
  }

  function renderBadge() {
    badge.textContent = state.mode === 'live'
      ? `实时 · H.264 · ${QUALITY_TEXT[state.quality] || state.quality}${state.rtt ? ` · ${Math.round(state.rtt)}ms` : ''}`
      : `快照模式 · ${state.fps} fps`;
    o.onInfo?.({ mode: state.mode, quality: state.quality, width: state.width, height: state.height, orientation: state.orientation, rtt: state.rtt });
  }

  // ---------- 视频 WS ----------
  let snapBusy = false;
  const ws = new ReconnectingWS(`/ws/devices/${o.deviceId}/video`, {
    query: () => ({ leaseId: o.leaseId(), mode: state.mode, fps: state.mode === 'snapshot' ? state.fps : undefined, quality: state.quality }),
    onOpen() {
      decoder?.reset(); // 只是 TCP 连上；服务端可能马上用关闭码拒绝，遮罩等首条消息再清
    },
    onReady() {
      state.connected = true;
      setOverlay(state.hasFrame ? '' : '等待画面…');
      // 断线重连回来：快照切回实时时服务端会复用编码会话，把用户选的画质再发一次
      if (state.mode === 'live' && state.wantQuality) ws.send({ type: 'quality', quality: state.wantQuality });
    },
    onState(s, info) {
      if (s === 'retrying') {
        state.connected = false;
        setOverlay(state.hasFrame ? '离线 · 最后一帧' : '连接断开', h('small', `${Math.round((info?.delay || 0) / 1000)} 秒后重连…`));
      } else if (s === 'connecting' && !state.hasFrame) setOverlay('连接中…');
    },
    onFatal(code, reason) {
      state.connected = false;
      setOverlay(state.hasFrame ? '离线 · 最后一帧' : '未连接', h('small', reason || (code === 4403 ? '没有租约' : '')));
      o.onFatal?.(code, reason);
    },
    onMessage(ev) {
      if (typeof ev.data === 'string') { onText(ev.data); return; }
      if (state.mode === 'snapshot' || isJpeg(ev.data)) { onJpeg(ev.data); return; }
      if (!decoder) return;
      const nals = splitNalus(ev.data);
      if (nals.some((n) => { const t = nalType(n); return t === 1 || t === 5; })) state.packets++;
      decoder.push(ev.data);
    },
  });

  function onText(text) {
    let m;
    try { m = JSON.parse(text); } catch { return; }
    switch (m.type) {
      case 'codec':
      case 'rotation':
        state.width = m.width || state.width;
        state.height = m.height || state.height;
        state.orientation = m.orientation ?? state.orientation;
        // 画质以用户选的为准：服务端回的 codec 和期望不一致时（编码会话还没按新画质重启）不覆盖
        if (m.quality && (!state.wantQuality || m.quality === state.wantQuality)) { state.quality = m.quality; state.wantQuality = ''; }
        if (m.type === 'rotation') decoder?.reset();
        renderBadge();
        break;
      case 'mode':
        state.mode = m.mode;
        if (m.fps) state.fps = m.fps;
        if (m.reason) toast(m.reason, 'warn', 8000);
        renderBadge();
        break;
      case 'offline':
        state.connected = false;
        setOverlay(state.hasFrame ? '离线 · 最后一帧' : '设备离线', h('small', m.reason || ''));
        break;
      case 'pong':
        if (m.t) state.rtt = performance.now() - m.t;
        break;
      default:
    }
  }

  async function onJpeg(buf) {
    if (snapBusy) return;
    snapBusy = true;
    try {
      const bmp = await createImageBitmap(new Blob([buf], { type: 'image/jpeg' }));
      drawSource(bmp, bmp.width, bmp.height);
      bmp.close?.();
    } catch { /* 坏图跳过 */ } finally { snapBusy = false; }
  }

  // ---------- 自适应：连续 2 秒丢帧率 >20% 或 RTT >300ms 降级 ----------
  const pingTimer = setInterval(() => {
    if (!ws.open) return;
    ws.send({ type: 'ping', t: performance.now() });
    if (state.mode !== 'live' || !state.hasFrame) { state.packets = state.decoded = 0; return; }
    const loss = state.packets > 3 ? 1 - Math.min(1, state.decoded / state.packets) : 0;
    state.packets = state.decoded = 0;
    const bad = loss > 0.2 || state.rtt > 300;
    state.badSeconds = bad ? state.badSeconds + 1 : 0;
    renderBadge();
    if (state.badSeconds >= 2 && Date.now() > state.cooldownUntil) {
      state.badSeconds = 0;
      state.cooldownUntil = Date.now() + 6000;
      degrade();
    }
  }, 1000);

  function degrade() {
    const i = QUALITIES.indexOf(state.quality);
    if (i < QUALITIES.length - 1) {
      setQuality(QUALITIES[i + 1]);
      toast(`网络较差，已降到${QUALITY_TEXT[state.quality]}`, 'info');
    } else {
      setMode('snapshot', 2);
      toast('网络较差，已切到快照模式（2 fps）', 'warn');
    }
  }

  function setQuality(q) {
    state.quality = q;
    state.wantQuality = q;
    if (state.mode !== 'live') setMode('live');
    else ws.send({ type: 'quality', quality: q });
    renderBadge();
  }

  function setMode(mode, fps = 2) {
    if (mode === 'live' && !hasWebCodecs()) { toast('当前浏览器不支持 WebCodecs，只能用快照模式；建议用新版 Chrome / Edge', 'warn'); return; }
    state.mode = mode;
    state.fps = fps;
    decoder?.reset();
    ws.send({ type: 'mode', mode, fps });
    // 切回实时：服务端复用已有编码会话（不看 mode 消息里的画质），再单独发一次用户选的画质
    if (mode === 'live') { state.wantQuality = state.quality; ws.send({ type: 'quality', quality: state.quality }); }
    renderBadge();
  }

  // ---------- 触控 ----------
  let down = null;
  const pos = (e) => {
    const r = canvas.getBoundingClientRect();
    return { px: e.clientX - r.left, py: e.clientY - r.top, box: { width: r.width, height: r.height } };
  };
  const media = () => ({ width: canvas.width || state.width, height: canvas.height || state.height });
  canvas.addEventListener('pointerdown', (e) => {
    if (e.button !== 0) return;
    canvas.focus();
    const p = pos(e);
    const n = toNormalized(p.px, p.py, p.box, media());
    if (!n) return;
    canvas.setPointerCapture(e.pointerId);
    down = { ...p, n, t: performance.now() };
  });
  canvas.addEventListener('pointerup', (e) => {
    if (!down) return;
    const p = pos(e);
    const dt = Math.round(performance.now() - down.t);
    const dist = Math.hypot(p.px - down.px, p.py - down.py);
    const r = canvas.getBoundingClientRect();
    const n2 = toNormalized(Math.min(Math.max(p.px, 0), r.width), Math.min(Math.max(p.py, 0), r.height), p.box, media()) || down.n;
    const start = down.n;
    down = null;
    if (!o.onGesture) return;
    if (dist < MOVE_TOLERANCE) {
      if (dt >= LONG_PRESS_MS) o.onGesture({ type: 'longPress', x: start.x, y: start.y, durationMs: Math.max(dt, 600) });
      else o.onGesture({ type: 'tap', x: start.x, y: start.y });
    } else {
      o.onGesture({ type: 'swipe', x: start.x, y: start.y, x2: n2.x, y2: n2.y, durationMs: Math.min(Math.max(dt, 100), 3000) });
    }
  });
  canvas.addEventListener('pointercancel', () => { down = null; });
  canvas.addEventListener('contextmenu', (e) => e.preventDefault());
  if (o.onKey) canvas.addEventListener('keydown', o.onKey);

  renderBadge();

  return {
    el, canvas,
    get state() { return state; },
    setQuality, setMode,
    reconnect() { ws.close(); /* 由调用方重建 */ },
    close() {
      state.closed = true;
      clearInterval(pingTimer);
      ws.close();
      decoder?.close();
    },
  };
}

function isJpeg(buf) {
  const u = new Uint8Array(buf, 0, Math.min(2, buf.byteLength));
  return u[0] === 0xff && u[1] === 0xd8;
}

export { QUALITY_TEXT };
