// canvas 触控 → 设备坐标（REQ-009 / REQ-013）。
// 画面用 object-fit: contain 方式画在 canvas 元素里，要扣掉留白再按比例换算。

/**
 * 计算画面在元素里的实际显示区域。
 * @param {{width:number,height:number}} box  元素 CSS 尺寸
 * @param {{width:number,height:number}} media 画面像素尺寸
 */
export function contentRect(box, media) {
  if (!media.width || !media.height) return { x: 0, y: 0, w: box.width, h: box.height };
  const s = Math.min(box.width / media.width, box.height / media.height);
  const w = media.width * s, h = media.height * s;
  return { x: (box.width - w) / 2, y: (box.height - h) / 2, w, h };
}

/**
 * 元素内坐标 → 归一化坐标（0~1，4 位小数）；落在留白里返回 null。
 * @param {number} px 相对元素左上角
 * @param {number} py
 */
export function toNormalized(px, py, box, media) {
  const r = contentRect(box, media);
  const x = (px - r.x) / r.w, y = (py - r.y) / r.h;
  if (x < 0 || y < 0 || x > 1 || y > 1) return null;
  return { x: round4(x), y: round4(y) };
}

export function clamp01(v) { return Math.min(1, Math.max(0, v)); }
export function round4(v) { return Math.round(clamp01(v) * 10000) / 10000; }

/** 归一化 → 设备像素（用于展示） */
export function toDevicePx(n, dev) {
  return { x: Math.round(n.x * dev.width), y: Math.round(n.y * dev.height) };
}
