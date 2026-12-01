import { get, post, put, del } from './http.js';
export const listJobs = (q) => get('/jobs', q);
export const getJob = (id) => get(`/jobs/${id}`);
export const createJob = (body) => post('/jobs', body);
export const updateJob = (id, body) => put(`/jobs/${id}`, body);
export const deleteJob = (id) => del(`/jobs/${id}`);
export const triggerJob = (id, body = {}) => post(`/jobs/${id}/runs`, body);
