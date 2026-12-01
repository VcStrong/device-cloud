// 简单的发布订阅：全局事件（/ws/events）、网络状态、登录态。
const map = new Map();
export function on(type, fn) {
  if (!map.has(type)) map.set(type, new Set());
  map.get(type).add(fn);
  return () => map.get(type)?.delete(fn);
}
export function emit(type, data) {
  for (const fn of [...(map.get(type) || [])]) {
    try { fn(data); } catch (e) { console.error(e); }
  }
}
