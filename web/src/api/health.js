import { get } from './http.js';
export const health = () => get('/health');
