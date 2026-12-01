// 统一请求：带 Bearer、解包 {code,message,data}、401 跳登录（REQ-001 / REQ-020）。
import { session, toLogin } from '../lib/session.js';

export class ApiError extends Error {
  /** @param {number} status @param {number} code @param {string} message @param {any} [data] */
  constructor(status, code, message, data) {
    super(message);
    this.status = status;
    this.code = code;
    this.data = data;
  }
}

const FRIENDLY = {
  0: '网络已断开，请检查网络后重试',
  400: '请求参数不对', 401: '登录已失效，请重新登录', 403: '没有权限', 404: '内容不存在',
  409: '资源冲突', 413: '文件太大', 422: '文件不合法', 429: '请求过于频繁，请稍后再试',
  500: '服务器出错了', 502: '设备执行失败', 503: '服务暂不可用', 504: '服务超时',
};

/** 非 JSON / 英文堆栈不直接给用户看（REQ-020） */
export function friendlyMessage(status, msg) {
  if (msg && /[一-龥]/.test(msg)) return msg;
  if (msg && /^INSTALL_[A-Z_]+/.test(msg)) return msg; // adb 原因原样保留（REQ-011）
  return FRIENDLY[status] || (status >= 500 ? FRIENDLY[500] : `请求失败（${status}）`);
}

export const BASE = '/api/v1';

/**
 * @param {string} method
 * @param {string} path  以 / 开头，不含 /api/v1
 * @param {{query?:Record<string,any>, body?:any, headers?:Record<string,string>, raw?:boolean, signal?:AbortSignal, leaseId?:number|string, onUploadProgress?:(p:number)=>void}} [opts]
 */
export async function request(method, path, opts = {}) {
  const url = buildUrl(path, opts.query);
  const headers = { ...(opts.headers || {}) };
  if (session.token) headers.Authorization = `Bearer ${session.token}`;
  if (opts.leaseId) headers['X-Lease-Id'] = String(opts.leaseId);
  let body = opts.body;
  if (body != null && !(body instanceof FormData) && !(body instanceof Blob)) {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(body);
  }
  if (opts.onUploadProgress && body instanceof FormData) {
    return xhrRequest(method, url, headers, body, opts.onUploadProgress, opts.signal);
  }
  let res;
  try {
    res = await fetch(url, { method, headers, body, signal: opts.signal });
  } catch (e) {
    if (e.name === 'AbortError') throw e;
    throw new ApiError(0, 0, FRIENDLY[0]);
  }
  if (opts.raw && res.ok) return res;
  return unwrap(res.status, res.headers.get('Content-Type') || '', await res.text());
}

export function buildUrl(path, query) {
  const u = BASE + path;
  if (!query) return u;
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) {
    if (v === undefined || v === null || v === '') continue;
    if (Array.isArray(v)) v.forEach((x) => sp.append(k, x));
    else sp.set(k, String(v));
  }
  const s = sp.toString();
  return s ? `${u}?${s}` : u;
}

/** 解包统一返回；非 0 code 抛 ApiError */
export function unwrap(status, contentType, text) {
  let env = null;
  if (contentType.includes('json') || /^\s*\{/.test(text)) {
    try { env = JSON.parse(text); } catch { env = null; }
  }
  if (status === 401 || env?.code === 40101) {
    toLogin();
    throw new ApiError(401, env?.code || 40101, friendlyMessage(401, env?.message));
  }
  if (!env || typeof env.code !== 'number') {
    if (status >= 200 && status < 300) return text;
    throw new ApiError(status, status * 100 + 1, friendlyMessage(status, ''));
  }
  if (env.code !== 0 || status >= 400) {
    throw new ApiError(status, env.code, friendlyMessage(status, env.message), env.data);
  }
  return env.data;
}

function xhrRequest(method, url, headers, body, onProgress, signal) {
  return new Promise((resolve, reject) => {
    const xhr = new XMLHttpRequest();
    xhr.open(method, url);
    for (const [k, v] of Object.entries(headers)) xhr.setRequestHeader(k, v);
    xhr.upload.onprogress = (e) => { if (e.lengthComputable) onProgress(e.loaded / e.total); };
    xhr.onload = () => {
      try { resolve(unwrap(xhr.status, xhr.getResponseHeader('Content-Type') || '', xhr.responseText)); }
      catch (e) { reject(e); }
    };
    xhr.onerror = () => reject(new ApiError(0, 0, FRIENDLY[0]));
    xhr.onabort = () => reject(new DOMException('aborted', 'AbortError'));
    signal?.addEventListener('abort', () => xhr.abort());
    xhr.send(body);
  });
}

/** 带鉴权下载文件 / 取 Blob（img 标签带不了 Bearer） */
export async function fetchBlob(path, query, opts = {}) {
  const res = await request('GET', path, { query, raw: true, ...opts });
  if (typeof res === 'string') throw new ApiError(500, 50001, '返回格式不对');
  return res.blob();
}

export async function download(path, query, filename) {
  const res = await request('GET', path, { query, raw: true });
  const blob = await res.blob();
  let name = filename;
  const cd = res.headers.get('Content-Disposition') || '';
  const m = cd.match(/filename\*?=(?:UTF-8'')?"?([^";]+)"?/i);
  if (m) name = decodeURIComponent(m[1]);
  saveBlob(blob, name || 'download');
}

export function saveBlob(blob, name) {
  const a = document.createElement('a');
  a.href = URL.createObjectURL(blob);
  a.download = name;
  document.body.append(a);
  a.click();
  a.remove();
  setTimeout(() => URL.revokeObjectURL(a.href), 30000);
}

export const get = (p, query, o) => request('GET', p, { ...o, query });
export const post = (p, body, o) => request('POST', p, { ...o, body });
export const put = (p, body, o) => request('PUT', p, { ...o, body });
export const patch = (p, body, o) => request('PATCH', p, { ...o, body });
export const del = (p, o) => request('DELETE', p, o);
