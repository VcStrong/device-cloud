import { get, post, del } from './http.js';
export const listLeases = (q) => get('/leases', q);
/** @param {number[]} deviceIds @param {'manual'|'group'|'batch'} purpose @param {'all'|'partial'} [mode] */
export const acquire = (deviceIds, purpose, mode = 'all', ttlSeconds) =>
  post('/leases', { deviceIds, purpose, mode, ttlSeconds });
export const renew = (id, ttlSeconds) => post(`/leases/${id}`, ttlSeconds ? { ttlSeconds } : {});
export const release = (id) => del(`/leases/${id}`);
