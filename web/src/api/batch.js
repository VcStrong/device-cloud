import { get, post } from './http.js';
export const batchInstall = (deviceIds, apkId, opts = {}) => post('/batch/install', { deviceIds, apkId, ...opts });
export const getBatch = (id) => get(`/batch/${id}`);
