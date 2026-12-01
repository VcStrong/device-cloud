import { get, patch, post, request, fetchBlob, download } from './http.js';
export const listDevices = (q) => get('/devices', q);
export const getDevice = (id) => get(`/devices/${id}`);
/** body: {alias?, tags?, groupIds?, maintenance?} */
export const updateDevice = (id, body) => patch(`/devices/${id}`, body);
export const snapshot = (id, w = 240, signal) => fetchBlob(`/devices/${id}/snapshot`, { w }, { signal });
export const screenshot = (id, leaseId) => post(`/devices/${id}/screenshot`, null, { leaseId });
export const recording = (id, leaseId, action) => post(`/devices/${id}/recordings`, { action }, { leaseId });
export const listApps = (id) => get(`/devices/${id}/apps`);
/** action: install|uninstall|clear|start|stop */
export function appAction(id, leaseId, fields, onUploadProgress) {
  const fd = new FormData();
  for (const [k, v] of Object.entries(fields)) if (v != null && v !== '') fd.append(k, v);
  return request('POST', `/devices/${id}/apps`, { body: fd, leaseId, onUploadProgress });
}
export const listFiles = (id, path) => get(`/devices/${id}/files`, { path });
export const downloadFile = (id, path) => download(`/devices/${id}/files`, { path, download: true }, path.split('/').pop());
export function uploadFile(id, leaseId, path, file, onUploadProgress) {
  const fd = new FormData();
  fd.append('path', path);
  fd.append('file', file);
  return request('POST', `/devices/${id}/files`, { body: fd, leaseId, onUploadProgress });
}
export const shell = (id, leaseId, cmd) => post(`/devices/${id}/shell`, { cmd }, { leaseId });
export const perf = (id, minutes = 10) => get(`/devices/${id}/perf`, { minutes });
