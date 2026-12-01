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
