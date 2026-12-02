// M3/M4 新增接口（REQ-021～027）。
import { get, post, put, patch, del } from './http.js';

// 权限 / 账号
export const changePassword = (oldPassword, newPassword) => post('/auth/password', { oldPassword, newPassword });
export const resetPassword = (id, password) => put(`/users/${id}/password`, { password });
export const updateUser = (id, body) => patch(`/users/${id}`, body);
export const rotateKey = () => post('/auth/rotate-key', {});
export const rotateToken = (id) => post(`/tokens/${id}/rotate`, {});
export const workspaces = () => get('/workspaces');

// 弱网 / Provider
export const linkHealth = (body) => post('/link/health', body);
export const providerNodes = () => get('/providers/nodes');
export const evictProvider = (id) => del(`/providers/nodes/${id}`);

// AI / KB / MCP
export const aiGenerate = (prompt) => post('/ai/steps/generate', { prompt });
export const aiConfirm = (id) => post(`/ai/steps/${id}/confirm`, {});
export const aiClusters = (runId) => get(`/ai/clusters/${runId}`);
export const kbHealth = () => get('/kb/health');
export const kbContext = (project) => get(`/kb/context/${encodeURIComponent(project)}`);
export const kbSearch = (q, project) => get('/kb/search', { q, project });
export const kbAttach = (body) => post('/kb/attach', body);
export const kbSyncReport = (body) => post('/kb/sync-report', body);
export const mcpTools = () => get('/mcp/tools');
export const mcpCall = (name, args) => post('/mcp/call', { name, arguments: args });

// 回写
export const writebackTargets = () => get('/writeback/targets');
export const writebackSend = (runId, body) => post(`/runs/${runId}/writeback`, body);
export const writebackLogs = (runId) => get(`/runs/${runId}/writeback`);
