import { get, post, del } from './http.js';
export const listTokens = () => get('/tokens');
/** 明文 token 只在返回里出现这一次（REQ-001） */
export const createToken = (name) => post('/tokens', { name });
export const deleteToken = (id) => del(`/tokens/${id}`);
