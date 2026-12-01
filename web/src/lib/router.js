// hash 路由：#/path/:id?query
/** @typedef {(el:HTMLElement, ctx:{params:Record<string,string>, query:URLSearchParams, path:string}) => (void|(()=>void))} View */

/** @param {string} hash */
export function parseHash(hash) {
  const raw = (hash || '').replace(/^#/, '') || '/devices';
  const [path, qs = ''] = raw.split('?');
  return { path: path || '/', query: new URLSearchParams(qs) };
}

/**
 * @param {{pattern:string, view:View, auth?:boolean, admin?:boolean, layout?:boolean, nav?:string}[]} routes
 */
export function matchRoute(routes, path) {
  for (const r of routes) {
    const keys = [];
    const re = new RegExp('^' + r.pattern.replace(/:(\w+)/g, (_, k) => { keys.push(k); return '([^/]+)'; }) + '/?$');
    const m = path.match(re);
    if (m) {
      const params = {};
      keys.forEach((k, i) => { params[k] = decodeURIComponent(m[i + 1]); });
      return { route: r, params };
    }
  }
  return null;
}

/** 改 URL 查询参数但不触发重新渲染（筛选条件写进 URL，REQ-004） */
export function replaceQuery(path, query) {
  const sp = new URLSearchParams();
  for (const [k, v] of Object.entries(query)) if (v != null && v !== '') sp.set(k, String(v));
  const s = sp.toString();
  history.replaceState(null, '', `#${path}${s ? '?' + s : ''}`);
}

export const go = (to) => { location.hash = '#' + to; };
