// 设备可用性判断（设备墙批量条 / 群控 / 远程控制共用）
import { session } from './session.js';
import { STATUS_TEXT, PURPOSE_TEXT } from './format.js';

export function heldByMe(d) {
  return !!d?.lease && !!session.user && d.lease.holder === session.user.username;
}

/** 返回不可用原因；可用返回 '' */
export function unavailableReason(d) {
  if (!d) return '不存在';
  if (d.maintenance || d.status === 'maintenance') return '维护中';
  if (d.status === 'offline') return '离线';
  if (d.status === 'unauthorized') return '待授权';
  if (d.status === 'fault') return '故障';
  if (d.lease && !heldByMe(d)) return `被 ${d.lease.holder} 占用（${PURPOSE_TEXT[d.lease.purpose] || d.lease.purpose}）`;
  if (d.status === 'running') return '执行中';
  return '';
}

export const isOnline = (d) => ['idle', 'leased', 'running'].includes(d?.status);
export const statusText = (d) => d.statusText || STATUS_TEXT[d.status] || d.status;

/** 当前是不是 USB 线连（adbSerial 是 ip:port 或 mDNS 无线调试名的算无线） */
export const isUsbDevice = (d) => !!d?.adbSerial && !d.adbSerial.includes(':') && !d.adbSerial.includes('_adb-tls-connect');
/** 能一键转无线的设备：在线 + USB 线连 */
export const usbConvertible = (list) => (list || []).filter((d) => isOnline(d) && isUsbDevice(d));
