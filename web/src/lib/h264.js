// H.264 Annex-B 解析 + WebCodecs VideoDecoder（REQ-008）。
// 服务端一条二进制消息 = 一个 Annex-B 包（可能含多个 NAL：SPS/PPS 单独一条，关键帧 NAL 5）。

/** 拆出 Annex-B 里的 NAL 单元（不含起始码） */
export function splitNalus(buf) {
  const u8 = buf instanceof Uint8Array ? buf : new Uint8Array(buf);
  const out = [];
  let i = 0, start = -1;
  const n = u8.length;
  while (i + 2 < n) {
    if (u8[i] === 0 && u8[i + 1] === 0 && (u8[i + 2] === 1 || (u8[i + 2] === 0 && i + 3 < n && u8[i + 3] === 1))) {
      const sc = u8[i + 2] === 1 ? 3 : 4;
      if (start >= 0) out.push(u8.subarray(start, trimEnd(u8, start, i)));
      i += sc;
      start = i;
      continue;
    }
    i++;
  }
  if (start >= 0 && start < n) out.push(u8.subarray(start, n));
  else if (start < 0 && n) out.push(u8);
  return out.filter((x) => x.length);
}

function trimEnd(u8, s, e) { while (e > s && u8[e - 1] === 0) e--; return e; }

export const nalType = (nal) => nal[0] & 0x1f;

/** 从 SPS 生成 codec 字符串 avc1.PPCCLL */
export function codecFromSps(sps) {
  const hex = (b) => b.toString(16).padStart(2, '0');
  return `avc1.${hex(sps[1])}${hex(sps[2])}${hex(sps[3])}`;
}

export const hasWebCodecs = () => typeof window !== 'undefined' && 'VideoDecoder' in window && 'EncodedVideoChunk' in window;

/**
 * 包一层 VideoDecoder：收到 SPS 时（重新）configure，关键帧之前的帧丢掉；
 * 解码出的帧回调给 onFrame（调用方负责 frame.close()）。
 */
export class H264Decoder {
  /** @param {{onFrame:(f:VideoFrame)=>void, onError?:(e:any)=>void}} cb */
  constructor(cb) {
    this.cb = cb;
    this.decoder = null;
    this.sps = null;
    this.pps = null;
    this.configured = false;
    this.needKey = true;
    this.ts = 0;
    this.stats = { decoded: 0, dropped: 0 };
  }

  _create() {
    this.decoder?.close?.();
    this.decoder = new VideoDecoder({
      output: (f) => { this.stats.decoded++; this.cb.onFrame(f); },
      error: (e) => { this.configured = false; this.needKey = true; this.cb.onError?.(e); },
    });
  }

  /** @param {ArrayBuffer|Uint8Array} packet */
  push(packet) {
    const nalus = splitNalus(packet);
    let isKey = false, hasSlice = false, hasSps = false;
    for (const nal of nalus) {
      const t = nalType(nal);
      if (t === 7) {
        hasSps = true;
        const changed = !this.sps || !eq(this.sps, nal);
        this.sps = nal.slice();
        if (changed) this.configured = false;
      } else if (t === 8) {
        this.pps = nal.slice();
      } else if (t === 5) { isKey = true; hasSlice = true; }
      else if (t === 1) hasSlice = true;
    }
    if (!this.configured && this.sps && this.pps) this._configure();
    if (!hasSlice || !this.configured) return;
    if (this.needKey && !isKey) { this.stats.dropped++; return; }
    // 解码积压太多就丢到下一个关键帧，保证低延迟
    if (this.decoder.decodeQueueSize > 8 && !isKey) { this.stats.dropped++; this.needKey = true; return; }
    this.needKey = false;
    let data = packet instanceof Uint8Array ? packet : new Uint8Array(packet);
    if (isKey && !hasSps) data = concat(annexb(this.sps), annexb(this.pps), data);
    try {
      this.decoder.decode(new EncodedVideoChunk({ type: isKey ? 'key' : 'delta', timestamp: (this.ts += 16666), data }));
    } catch (e) {
      this.configured = false;
      this.needKey = true;
      this.cb.onError?.(e);
    }
  }

  _configure() {
    if (!this.decoder || this.decoder.state === 'closed') this._create();
    try {
      this.decoder.configure({ codec: codecFromSps(this.sps), optimizeForLatency: true });
      this.configured = true;
      this.needKey = true;
    } catch (e) {
      this.cb.onError?.(e);
    }
  }

  reset() { this.configured = false; this.needKey = true; this.sps = null; this.pps = null; }

  close() {
    try { this.decoder?.close(); } catch { /* ignore */ }
    this.decoder = null;
  }
}

function eq(a, b) {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) if (a[i] !== b[i]) return false;
  return true;
}
const SC = new Uint8Array([0, 0, 0, 1]);
const annexb = (nal) => concat(SC, nal);
export function concat(...parts) {
  const out = new Uint8Array(parts.reduce((s, p) => s + p.length, 0));
  let o = 0;
  for (const p of parts) { out.set(p, o); o += p.length; }
  return out;
}
