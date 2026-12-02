import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { session } from '../src/lib/session.js';
import * as api from '../src/api/m3m4.js';

describe('M3/M4 API', () => {
  let calls;
  beforeEach(() => {
    session.set('test-token', { id: 1, username: 'admin', role: 'admin' });
    calls = [];
    vi.stubGlobal('fetch', async (url, opts) => {
      calls.push({ url, method: opts.method, body: opts.body ? JSON.parse(opts.body) : null });
      return { status: 200, headers: { get: () => 'application/json' }, text: async () => JSON.stringify({ code: 0, message: 'ok', data: { ok: true } }) };
    });
  });
  afterEach(() => { vi.unstubAllGlobals(); session.clear(); });

  it('changePassword POST /auth/password', async () => {
    await api.changePassword('old', 'newpass123');
    expect(calls[0].url).toBe('/api/v1/auth/password');
    expect(calls[0].method).toBe('POST');
    expect(calls[0].body).toEqual({ oldPassword: 'old', newPassword: 'newpass123' });
  });

  it('RBAC helpers hit right paths', async () => {
    await api.updateUser(2, { role: 'tester' });
    expect(calls[0].url).toBe('/api/v1/users/2');
    expect(calls[0].method).toBe('PATCH');
    await api.resetPassword(2, 'resetpass123');
    expect(calls[1].url).toBe('/api/v1/users/2/password');
    await api.rotateKey();
    expect(calls[2].url).toBe('/api/v1/auth/rotate-key');
    await api.rotateToken(1);
    expect(calls[3].url).toBe('/api/v1/tokens/1/rotate');
  });

  it('linkHealth / providerNodes', async () => {
    await api.linkHealth({ rttMs: 80, lossPct: 0 });
    expect(calls[0].url).toBe('/api/v1/link/health');
    await api.providerNodes();
    expect(calls[1].url).toBe('/api/v1/providers/nodes');
  });

  it('AI generate + confirm', async () => {
    await api.aiGenerate('点击(0.5,0.5)');
    expect(calls[0].body).toEqual({ prompt: '点击(0.5,0.5)' });
    await api.aiConfirm(3);
    expect(calls[1].url).toBe('/api/v1/ai/steps/3/confirm');
  });

  it('KB + MCP + writeback endpoints', async () => {
    await api.kbSearch('登录', '群测平台');
    expect(calls[0].url).toContain('/api/v1/kb/search');
    await api.mcpCall('list_devices', {});
    expect(calls[1].url).toBe('/api/v1/mcp/call');
    expect(calls[1].body.name).toBe('list_devices');
    await api.writebackSend(5, { target: 'zentao' });
    expect(calls[2].url).toBe('/api/v1/runs/5/writeback');
  });
});
