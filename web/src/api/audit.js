import { get, download } from './http.js';
export const listAuditLogs = (q) => get('/audit-logs', q);
export const exportAuditCsv = (q) => download('/audit-logs', { ...q, format: 'csv', page: undefined, pageSize: undefined }, 'audit-logs.csv');
