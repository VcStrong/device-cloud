// 时间：服务端 RFC3339 UTC，页面按浏览器本地时区显示（REQ-020）。
const pad = (n) => String(n).padStart(2, '0');

/** @param {string|Date|null|undefined} t */
export function fmtTime(t, withSec = false) {
  if (!t) return '—';
  const d = t instanceof Date ? t : new Date(t);
  if (Number.isNaN(d.getTime()) || d.getFullYear() < 2000) return '—';
  const s = `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  return withSec ? `${s}:${pad(d.getSeconds())}` : s;
}

export function fmtAgo(t, now = Date.now()) {
  if (!t) return '—';
  const sec = Math.round((now - new Date(t).getTime()) / 1000);
  if (sec < 60) return '刚刚';
  if (sec < 3600) return `${Math.floor(sec / 60)} 分钟前`;
  if (sec < 86400) return `${Math.floor(sec / 3600)} 小时前`;
  return `${Math.floor(sec / 86400)} 天前`;
}

/** 剩余时间 mm:ss / h:mm:ss */
export function fmtRemain(expiresAt, now = Date.now()) {
  let s = Math.max(0, Math.floor((new Date(expiresAt).getTime() - now) / 1000));
  const hh = Math.floor(s / 3600); s -= hh * 3600;
  const mm = Math.floor(s / 60); const ss = s - mm * 60;
  return hh ? `${hh}:${pad(mm)}:${pad(ss)}` : `${pad(mm)}:${pad(ss)}`;
}

export function fmtDuration(sec) {
  if (sec == null) return '—';
  sec = Math.round(sec);
  if (sec < 60) return `${sec}s`;
  if (sec < 3600) return `${Math.floor(sec / 60)}m${sec % 60 ? (sec % 60) + 's' : ''}`;
  return `${Math.floor(sec / 3600)}h${Math.floor((sec % 3600) / 60)}m`;
}

export function fmtSize(n) {
  if (n == null) return '—';
  const u = ['B', 'KB', 'MB', 'GB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return `${i ? n.toFixed(1) : n} ${u[i]}`;
}

/** datetime-local 输入框的值（本地时间） → RFC3339 UTC */
export function localInputToISO(v) {
  return v ? new Date(v).toISOString() : '';
}
/** Date → datetime-local 值 */
export function toLocalInput(d) {
  d = new Date(d);
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())}T${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

export const STATUS_TEXT = {
  offline: '离线', unauthorized: '待授权', idle: '空闲', leased: '租用中',
  running: '执行中', maintenance: '维护', fault: '故障',
};
export const PURPOSE_TEXT = { manual: '远程控制', group: '群控', batch: '批量安装', job: '自动化任务' };
export const RUN_STATUS_TEXT = { queued: '排队中', running: '执行中', passed: '通过', failed: '失败', canceled: '已取消' };
export const ITEM_STATUS_TEXT = {
  queued: '排队中', running: '执行中', pass: '通过', fail: '失败', skip: '跳过',
  blocked: '阻塞', cancel: '已取消', none: '没跑',
};
export const TRIGGER_TEXT = { manual: '手动', cron: '定时', ci: 'CI' };

export function deviceLabel(d) {
  if (!d) return '';
  return d.alias || [d.brand, d.model].filter(Boolean).join(' ') || d.serial;
}
