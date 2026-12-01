import { get, post, put, del } from './http.js';
export const listTemplates = () => get('/templates');
export const getTemplate = (id, version) => get(`/templates/${id}`, { version });
export const createTemplate = (body) => post('/templates', body);
export const updateTemplate = (id, body) => put(`/templates/${id}`, body);
export const rollbackTemplate = (id, version, name, steps) => put(`/templates/${id}`, { name, steps, rollbackTo: version });
export const deleteTemplate = (id) => del(`/templates/${id}`);
