import { get, post } from './http.js';
export const listRuns = (q) => get('/runs', q);
export const getRun = (id) => get(`/runs/${id}`);
export const cancelRun = (id) => post(`/runs/${id}/cancel`);
