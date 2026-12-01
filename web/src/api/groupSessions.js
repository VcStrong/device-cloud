import { get, post, del } from './http.js';
export const createSession = (deviceIds, masterDeviceId, settings) => post('/group-sessions', { deviceIds, masterDeviceId, settings });
export const getSession = (id) => get(`/group-sessions/${id}`);
export const endSession = (id) => del(`/group-sessions/${id}`);
/** body: {steps} 或 {templateId, templateVersion} */
export const execute = (id, body) => post(`/group-sessions/${id}/execute`, body);
