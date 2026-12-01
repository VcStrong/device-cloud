import { get, del, request } from './http.js';
export const listApks = (q) => get('/apks', q);
export function uploadApk(file, onUploadProgress) {
  const fd = new FormData();
  fd.append('file', file);
  return request('POST', '/apks', { body: fd, onUploadProgress });
}
export const deleteApk = (id) => del(`/apks/${id}`);
