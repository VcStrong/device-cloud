import { get, post, del, BASE } from './http.js';
import { session } from '../lib/session.js';
export const createSession = (deviceIds, masterDeviceId, settings) => post('/group-sessions', { deviceIds, masterDeviceId, settings });
export const getSession = (id) => get(`/group-sessions/${id}`);
export const endSession = (id) => del(`/group-sessions/${id}`);
/** body: {steps} 或 {templateId, templateVersion} */
export const execute = (id, body) => post(`/group-sessions/${id}/execute`, body);
/** 页面关闭时结束会话：fetch keepalive，页面卸载后请求仍会发出 */
export function endSessionKeepalive(id) {
  try {
    fetch(`${BASE}/group-sessions/${id}`, { method: 'DELETE', keepalive: true, headers: { Authorization: `Bearer ${session.token}` } });
  } catch { /* 尽力而为，失败靠租约到期兜底 */ }
}
