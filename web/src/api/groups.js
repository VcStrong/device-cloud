import { get, post, put, del } from './http.js';
export const listGroups = () => get('/groups');
export const createGroup = (name) => post('/groups', { name });
export const renameGroup = (id, name) => put(`/groups/${id}`, { name });
export const deleteGroup = (id) => del(`/groups/${id}`);
