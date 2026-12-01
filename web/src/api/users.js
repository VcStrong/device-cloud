import { get, post } from './http.js';
export const listUsers = (q) => get('/users', q);
export const createUser = (body) => post('/users', body);
