import { describe, it, expect } from 'vitest';
import { qrMatrix, qrSVG } from '../src/lib/qr.js';

// GF(2^8) 与生成函数一致，但这里独立计算伴随式来验证纠错码字正确。
function gfMul(a, b) {
  let p = 0;
  for (let i = 0; i < 8; i++) {
    if (b & 1) p ^= a;
    const hi = a & 0x80;
    a = (a << 1) & 0xff;
    if (hi) a ^= 0x1d;
    b >>= 1;
  }
  return p;
}
function gfPow2(n) {
  let x = 1;
  for (let i = 0; i < n; i++) x = gfMul(x, 2);
  return x;
}

const TOTAL = [0, 26, 44, 70, 100, 134, 172, 196, 242, 292, 346];
const ECC = [0, 7, 10, 15, 20, 26, 18, 20, 24, 30, 18];
const BLOCKS = [0, 1, 1, 1, 1, 1, 2, 2, 2, 2, 4];
const ALIGN = [[], [], [6, 18], [6, 22], [6, 26], [6, 30], [6, 34], [6, 22, 38], [6, 24, 42], [6, 26, 46], [6, 28, 50]];

function functionMap(size, version) {
  const f = Array.from({ length: size }, () => new Array(size).fill(false));
  const set = (x, y) => { if (x >= 0 && x < size && y >= 0 && y < size) f[y][x] = true; };
  for (const [cx, cy] of [[3, 3], [size - 4, 3], [3, size - 4]])
    for (let dy = -4; dy <= 4; dy++) for (let dx = -4; dx <= 4; dx++) set(cx + dx, cy + dy);
  for (let i = 8; i < size - 8; i++) { set(i, 6); set(6, i); }
  for (const cy of ALIGN[version]) for (const cx of ALIGN[version]) {
    if ((cx === 6 && cy === 6) || (cx === 6 && cy === size - 7) || (cx === size - 7 && cy === 6)) continue;
    for (let dy = -2; dy <= 2; dy++) for (let dx = -2; dx <= 2; dx++) set(cx + dx, cy + dy);
  }
  set(8, size - 8);
  for (let i = 0; i <= 8; i++) { set(i, 8); set(8, i); }
  for (let i = 0; i < 8; i++) { set(size - 1 - i, 8); set(8, size - 1 - i); }
  if (version >= 7) for (let i = 0; i < 18; i++) {
    const a = size - 11 + (i % 3), b = Math.floor(i / 3);
    set(a, b); set(b, a);
  }
  return f;
}

function maskBit(pattern, x, y) {
  switch (pattern) {
    case 0: return (x + y) % 2 === 0;
    case 1: return y % 2 === 0;
    case 2: return x % 3 === 0;
    case 3: return (x + y) % 3 === 0;
    case 4: return (Math.floor(y / 2) + Math.floor(x / 3)) % 2 === 0;
    case 5: return ((x * y) % 2) + ((x * y) % 3) === 0;
    case 6: return (((x * y) % 2) + ((x * y) % 3)) % 2 === 0;
    case 7: return (((x + y) % 2) + ((x * y) % 3)) % 2 === 0;
    default: return false;
  }
}

function decodeMatrix(m) {
  const size = m.length;
  const version = (size - 17) / 4;
  // 读格式信息（左上角副本），校验纠错级别 L
  let fmtBits = 0;
  for (let i = 0; i <= 5; i++) fmtBits |= (m[i][8] ? 1 : 0) << i;
  fmtBits |= (m[7][8] ? 1 : 0) << 6;
  fmtBits |= (m[8][8] ? 1 : 0) << 7;
  fmtBits |= (m[8][7] ? 1 : 0) << 8;
  for (let i = 9; i < 15; i++) fmtBits |= (m[8][14 - i] ? 1 : 0) << i;
  const fmt = fmtBits ^ 0x5412;
  expect((fmt >>> 13) & 0b11).toBe(0b01); // L
  const mask = (fmt >>> 10) & 0b111;
  const f = functionMap(size, version);
  // 去掩码 + 按 zigzag 读码字
  const cells = [];
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5;
    for (let vert = 0; vert < size; vert++) {
      for (let j = 0; j < 2; j++) {
        const x = right - j;
        const upward = ((right + 1) & 2) === 0;
        const y = upward ? size - 1 - vert : vert;
        if (!f[y][x]) cells.push([x, y]);
      }
    }
  }
  const total = TOTAL[version];
  const cw = new Array(total).fill(0);
  for (let i = 0; i < total * 8 && i < cells.length; i++) {
    const [x, y] = cells[i];
    let v = m[y][x];
    if (maskBit(mask, x, y)) v = !v;
    if (v) cw[i >>> 3] |= 1 << (7 - (i & 7));
  }
  // 反交织
  const n = BLOCKS[version], eccLen = ECC[version];
  const dataCw = total - n * eccLen;
  const shortLen = Math.floor(dataCw / n), numShort = n - (dataCw % n);
  const lens = Array.from({ length: n }, (_, i) => shortLen + (i < numShort ? 0 : 1));
  const blocks = [];
  let pos = 0;
  for (let i = 0; i < n; i++) {
    blocks.push({ data: new Array(lens[i]), ecc: new Array(eccLen) });
    pos += lens[i];
  }
  pos = 0;
  for (let i = 0; i < shortLen + 1; i++) for (let b = 0; b < n; b++) {
    if (i < blocks[b].data.length) blocks[b].data[i] = cw[pos++];
  }
  for (let i = 0; i < eccLen; i++) for (let b = 0; b < n; b++) blocks[b].ecc[i] = cw[pos++];
  // 伴随式全为 0 → RS 纠错码字和交织正确
  for (const block of blocks) {
    for (let j = 0; j < eccLen; j++) {
      const root = gfPow2(j);
      let s = 0;
      for (const byte of [...block.data, ...block.ecc]) s = gfMul(s, root) ^ byte;
      expect(s).toBe(0);
    }
  }
  // 解出 byte 模式内容
  const data = blocks.flatMap((b) => b.data);
  const bits = [];
  for (const b of data) for (let i = 7; i >= 0; i--) bits.push((b >>> i) & 1);
  expect(bits.slice(0, 4)).toEqual([0, 1, 0, 0]); // byte 模式
  let p = 4;
  let len = 0;
  const countBits = version < 10 ? 8 : 16;
  for (let i = 0; i < countBits; i++) len = (len << 1) | bits[p++];
  const out = [];
  for (let i = 0; i < len; i++) {
    let b = 0;
    for (let j = 0; j < 8; j++) b = (b << 1) | bits[p++];
    out.push(b);
  }
  return Buffer.from(out).toString('utf8');
}

describe('qr', () => {
  it('矩阵可被独立解码回原文（RS 伴随式为 0）', () => {
    for (const text of [
      'http://192.168.1.10:22555/e/DCW-1a2b3c',
      'http://10.0.0.8:22555/e/DCW-' + '0123456789abcdef'.repeat(3),
    ]) {
      const m = qrMatrix(text);
      expect(decodeMatrix(m)).toBe(text);
    }
  });
  it('SVG 输出尺寸与矩阵一致', () => {
    const svg = qrSVG('http://192.168.1.10:22555/e/DCW-test', { scale: 4, margin: 2 });
    const n = qrMatrix('http://192.168.1.10:22555/e/DCW-test').length;
    expect(svg).toContain(`width="${(n + 4) * 4}"`);
    expect(svg).toContain('<svg');
  });
  it('过长内容给出明确错误', () => {
    expect(() => qrMatrix('x'.repeat(400))).toThrow(/过长/);
  });
});
