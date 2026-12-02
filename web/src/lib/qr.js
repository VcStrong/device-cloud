// 纯 JS QR 码生成（byte 模式 / 纠错级别 L / 版本 1～10），无第三方依赖、无外传数据。
// 报名二维码是一个 URL（含平台地址 + 一次性令牌），通常 60～90 字节，落在版本 5～6。

// 每个版本的总码字数、L 级每块纠错码字数、块数。
const TOTAL = [0, 26, 44, 70, 100, 134, 172, 196, 242, 292, 346];
const ECC_PER_BLOCK = [0, 7, 10, 15, 20, 26, 18, 20, 24, 30, 18];
const BLOCKS = [0, 1, 1, 1, 1, 1, 2, 2, 2, 2, 4];
const ALIGN = [
  [], [], [6, 18], [6, 22], [6, 26], [6, 30], [6, 34],
  [6, 22, 38], [6, 24, 42], [6, 26, 46], [6, 28, 50],
];

// GF(2^8)，本原多项式 0x11d。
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
function generatorPoly(degree) {
  let gen = [1];
  for (let i = 0; i < degree; i++) {
    const root = gfPow2(i);
    const next = new Array(gen.length + 1).fill(0);
    for (let j = 0; j < gen.length; j++) {
      next[j] ^= gen[j];
      next[j + 1] ^= gfMul(gen[j], root);
    }
    gen = next;
  }
  return gen; // 长度 degree+1，首位为 1
}
function rsEncode(data, degree) {
  const gen = generatorPoly(degree);
  const res = new Array(degree).fill(0);
  for (const byte of data) {
    const factor = byte ^ res[0];
    res.shift();
    res.push(0);
    for (let i = 0; i < degree; i++) res[i] ^= gfMul(gen[i + 1], factor);
  }
  return res;
}

function utf8Bytes(str) {
  const out = [];
  for (const ch of str) {
    const c = ch.codePointAt(0);
    if (c < 0x80) out.push(c);
    else if (c < 0x800) out.push(0xc0 | (c >> 6), 0x80 | (c & 0x3f));
    else if (c < 0x10000) out.push(0xe0 | (c >> 12), 0x80 | ((c >> 6) & 0x3f), 0x80 | (c & 0x3f));
    else out.push(0xf0 | (c >> 18), 0x80 | ((c >> 12) & 0x3f), 0x80 | ((c >> 6) & 0x3f), 0x80 | (c & 0x3f));
  }
  return out;
}

function chooseVersion(byteLen) {
  for (let v = 1; v <= 10; v++) {
    const dataCw = TOTAL[v] - BLOCKS[v] * ECC_PER_BLOCK[v];
    const countBits = v < 10 ? 8 : 16;
    if (byteLen <= dataCw - Math.ceil((4 + countBits) / 8)) return v;
  }
  throw new Error('二维码内容过长（最多约 240 字节）');
}

function pushBits(bits, value, len) {
  for (let i = len - 1; i >= 0; i--) bits.push((value >>> i) & 1);
}

function codewords(text, version) {
  const bytes = utf8Bytes(text);
  const dataCw = TOTAL[version] - BLOCKS[version] * ECC_PER_BLOCK[version];
  const bits = [];
  pushBits(bits, 0b0100, 4); // byte 模式
  pushBits(bits, bytes.length, version < 10 ? 8 : 16);
  for (const b of bytes) pushBits(bits, b, 8);
  const cap = dataCw * 8;
  for (let i = 0; i < 4 && bits.length < cap; i++) bits.push(0); // 终止符
  while (bits.length % 8 !== 0) bits.push(0);
  const data = [];
  for (let i = 0; i < bits.length; i += 8) {
    let b = 0;
    for (let j = 0; j < 8; j++) b = (b << 1) | bits[i + j];
    data.push(b);
  }
  for (let pad = 0xec; data.length < dataCw; pad = pad === 0xec ? 0x11 : 0xec) data.push(pad);

  const n = BLOCKS[version];
  const eccLen = ECC_PER_BLOCK[version];
  const shortLen = Math.floor(dataCw / n);
  const numShort = n - (dataCw % n);
  const blocks = [];
  let pos = 0;
  for (let i = 0; i < n; i++) {
    const len = shortLen + (i < numShort ? 0 : 1);
    const d = data.slice(pos, pos + len);
    pos += len;
    blocks.push({ data: d, ecc: rsEncode(d, eccLen) });
  }
  const out = [];
  for (let i = 0; i < shortLen + 1; i++) {
    for (const b of blocks) if (i < b.data.length) out.push(b.data[i]);
  }
  for (let i = 0; i < eccLen; i++) for (const b of blocks) out.push(b.ecc[i]);
  return out;
}

function makeMatrix(version) {
  const size = version * 4 + 17;
  const modules = Array.from({ length: size }, () => new Array(size).fill(false));
  const func = Array.from({ length: size }, () => new Array(size).fill(false));
  const set = (x, y, v) => { modules[y][x] = v; func[y][x] = true; };
  // 定位图形 + 分隔符
  const finder = (cx, cy) => {
    for (let dy = -4; dy <= 4; dy++) for (let dx = -4; dx <= 4; dx++) {
      const x = cx + dx, y = cy + dy;
      if (x < 0 || x >= size || y < 0 || y >= size) continue;
      const d = Math.max(Math.abs(dx), Math.abs(dy));
      set(x, y, d !== 2 && d !== 4);
    }
  };
  finder(3, 3); finder(size - 4, 3); finder(3, size - 4);
  // 定时图形
  for (let i = 8; i < size - 8; i++) { set(i, 6, i % 2 === 0); set(6, i, i % 2 === 0); }
  // 校正图形
  const align = ALIGN[version];
  for (const cy of align) for (const cx of align) {
    if ((cx === 6 && cy === 6) || (cx === 6 && cy === size - 7) || (cx === size - 7 && cy === 6)) continue;
    for (let dy = -2; dy <= 2; dy++) for (let dx = -2; dx <= 2; dx++) {
      set(cx + dx, cy + dy, Math.max(Math.abs(dx), Math.abs(dy)) !== 1);
    }
  }
  // 格式信息区先占位，暗模块固定
  set(8, size - 8, true);
  for (let i = 0; i <= 8; i++) { if (!func[8][i]) set(i, 8, false); if (!func[i][8]) set(8, i, false); }
  for (let i = 0; i < 8; i++) { set(size - 1 - i, 8, false); set(8, size - 1 - i, false); }
  // 版本信息区（v≥7）
  if (version >= 7) {
    for (let i = 0; i < 18; i++) {
      const a = size - 11 + (i % 3), b = Math.floor(i / 3);
      set(a, b, false); set(b, a, false);
    }
  }
  return { modules, func, size };
}

function placeData(m, cw) {
  const { modules, func, size } = m;
  let i = 0;
  for (let right = size - 1; right >= 1; right -= 2) {
    if (right === 6) right = 5;
    for (let vert = 0; vert < size; vert++) {
      for (let j = 0; j < 2; j++) {
        const x = right - j;
        const upward = ((right + 1) & 2) === 0;
        const y = upward ? size - 1 - vert : vert;
        if (!func[y][x] && i < cw.length * 8) {
          modules[y][x] = ((cw[i >>> 3] >>> (7 - (i & 7))) & 1) === 1;
          i++;
        }
      }
    }
  }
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

function formatBits(mask) {
  const data = (0b01 << 3) | mask; // 纠错级别 L
  let rem = data << 10;
  for (let i = 14; i >= 10; i--) if (rem & (1 << i)) rem ^= 0x537 << (i - 10);
  return ((data << 10) | rem) ^ 0x5412;
}

function applyFormat(m, mask) {
  const { modules, size } = m;
  const bits = formatBits(mask);
  const put = (x, y, v) => { modules[y][x] = v; };
  for (let i = 0; i <= 5; i++) put(8, i, (((bits >>> i) & 1) === 1));
  put(8, 7, ((bits >>> 6) & 1) === 1);
  put(8, 8, ((bits >>> 7) & 1) === 1);
  put(7, 8, ((bits >>> 8) & 1) === 1);
  for (let i = 9; i < 15; i++) put(14 - i, 8, ((bits >>> i) & 1) === 1);
  for (let i = 0; i < 8; i++) put(size - 1 - i, 8, ((bits >>> i) & 1) === 1);
  for (let i = 8; i < 15; i++) put(8, size - 15 + i, ((bits >>> i) & 1) === 1);
  put(8, size - 8, true);
  if (m.version >= 7) {
    let vrem = m.version;
    for (let i = 11; i >= 0; i--) if (vrem & (1 << i)) vrem ^= 0x1f25 << (i - 6);
    const vb = (m.version << 12) | vrem;
    for (let i = 0; i < 18; i++) {
      const bit = ((vb >>> i) & 1) === 1;
      const a = size - 11 + (i % 3), b = Math.floor(i / 3);
      put(a, b, bit); put(b, a, bit);
    }
  }
}

function penalty(modules) {
  const size = modules.length;
  let score = 0;
  // N1 连续同色
  for (let y = 0; y < size; y++) {
    let run = 1;
    for (let x = 1; x < size; x++) {
      if (modules[y][x] === modules[y][x - 1]) run++;
      else { if (run >= 5) score += 3 + run - 5; run = 1; }
    }
    if (run >= 5) score += 3 + run - 5;
  }
  for (let x = 0; x < size; x++) {
    let run = 1;
    for (let y = 1; y < size; y++) {
      if (modules[y][x] === modules[y - 1][x]) run++;
      else { if (run >= 5) score += 3 + run - 5; run = 1; }
    }
    if (run >= 5) score += 3 + run - 5;
  }
  // N2 2×2 同色
  for (let y = 0; y < size - 1; y++) for (let x = 0; x < size - 1; x++) {
    const v = modules[y][x];
    if (v === modules[y][x + 1] && v === modules[y + 1][x] && v === modules[y + 1][x + 1]) score += 3;
  }
  // N3 类似定位图形
  const pat = [true, false, true, true, true, false, true];
  for (let y = 0; y < size; y++) for (let x = 0; x <= size - 11; x++) {
    let ok = true;
    for (let i = 0; i < 7; i++) if (modules[y][x + i] !== pat[i]) { ok = false; break; }
    if (ok) score += 40;
  }
  for (let x = 0; x < size; x++) for (let y = 0; y <= size - 11; y++) {
    let ok = true;
    for (let i = 0; i < 7; i++) if (modules[y + i][x] !== pat[i]) { ok = false; break; }
    if (ok) score += 40;
  }
  // N4 黑白比例
  let dark = 0;
  for (const row of modules) for (const v of row) if (v) dark++;
  const pct = Math.round((dark * 100) / (size * size));
  score += Math.floor(Math.abs(pct - 50) / 5) * 10;
  return score;
}

/** 生成二维码布尔矩阵（true = 黑）。 */
export function qrMatrix(text) {
  const str = String(text);
  const version = chooseVersion(utf8Bytes(str).length);
  const cw = codewords(str, version);
  const m = makeMatrix(version);
  m.version = version;
  placeData(m, cw);
  let best = null;
  let bestScore = Infinity;
  for (let mask = 0; mask < 8; mask++) {
    const modules = m.modules.map((row) => row.slice());
    for (let y = 0; y < m.size; y++) for (let x = 0; x < m.size; x++) {
      if (!m.func[y][x] && maskBit(mask, x, y)) modules[y][x] = !modules[y][x];
    }
    applyFormat({ ...m, modules }, mask);
    const score = penalty(modules);
    if (score < bestScore) { bestScore = score; best = { modules, mask, version }; }
  }
  return best.modules;
}

/** 生成 SVG 字符串（白底黑块，可直接放进 innerHTML）。 */
export function qrSVG(text, { scale = 4, margin = 2 } = {}) {
  const m = qrMatrix(text);
  const n = m.length;
  const size = (n + margin * 2) * scale;
  let path = '';
  for (let y = 0; y < n; y++) for (let x = 0; x < n; x++) {
    if (m[y][x]) path += `M${(x + margin) * scale},${(y + margin) * scale}h${scale}v${scale}h-${scale}z`;
  }
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}" viewBox="0 0 ${size} ${size}" shape-rendering="crispEdges"><rect width="${size}" height="${size}" fill="#fff"/><path d="${path}" fill="#000"/></svg>`;
}
