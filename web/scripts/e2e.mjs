// 自测脚本：node scripts/e2e.mjs <baseUrl> <outDir>
// 需要一个跑着的 Hub（DC_WEB_DIST 指向 web/dist），admin 账号用环境变量 E2E_ADMIN / E2E_PASSWORD。
// 1) 真实 Hub：登录 / 401 / 分组 / 用户 / Token / 任务 / 审计 / 成员权限
// 2) 设备相关页面用 route / routeWebSocket 模拟设备数据（不碰共享真机），截图留证据
// 3) 浏览器里用 VideoEncoder 编出 Annex-B H.264，喂给 src/lib/h264.js 解码，验证 WebCodecs 链路
import { chromium } from 'playwright-core';
import fs from 'node:fs';
import path from 'node:path';

const BASE = process.argv[2] || 'http://127.0.0.1:18080';
const OUT = process.argv[3] || '/tmp/dcweb/shots';
const ADMIN = process.env.E2E_ADMIN || 'admin';
const PASS = process.env.E2E_PASSWORD;
fs.mkdirSync(OUT, { recursive: true });

const results = [];
const check = (name, ok, extra = '') => { results.push({ name, ok, extra }); console.log(`${ok ? '✓' : '✗'} ${name}${extra ? ' — ' + extra : ''}`); };
const api = async (method, p, body, token) => {
  const r = await fetch(BASE + '/api/v1' + p, { method, headers: { 'Content-Type': 'application/json', ...(token ? { Authorization: 'Bearer ' + token } : {}) }, body: body ? JSON.stringify(body) : undefined });
  return { status: r.status, ...(await r.json().catch(() => ({}))) };
};

const browser = await chromium.launch({ channel: 'chrome', headless: true });
const ctx = await browser.newContext({ viewport: { width: 1440, height: 900 }, locale: 'zh-CN', timezoneId: 'Asia/Shanghai' });
const page = await ctx.newPage();
const errors = [];
page.on('pageerror', (e) => errors.push(e.message));
page.on('console', (m) => { if (m.type() === 'error' && !/Failed to load resource|WebSocket/.test(m.text())) errors.push(m.text()); });
const shot = async (name) => { const f = path.join(OUT, name + '.png'); await page.screenshot({ path: f }); return f; };

try {
  // ---------------- 登录（REQ-001）----------------
  await page.goto(BASE + '/#/jobs');
  await page.waitForSelector('.login-card');
  check('未登录访问 #/jobs 跳登录并保留原路径', page.url().includes('redirect=%2Fjobs'));
  await page.fill('input[name=username]', ADMIN);
  await page.fill('input[name=password]', 'wrong-password');
  await page.click('button[type=submit]');
  await page.waitForFunction(() => document.querySelector('.form-err')?.textContent);
  const errText = await page.textContent('.form-err');
  check('密码错提示「账号或密码错误」', errText.includes('账号或密码错误'), errText);
  await shot('01-login-error');
  await page.fill('input[name=password]', PASS);
  await page.click('button[type=submit]');
  await page.waitForURL(/#\/jobs/);
  check('登录成功回到原路径 #/jobs', true);
  const token = await page.evaluate(() => localStorage.getItem('dc.token'));

  // ---------------- 设备墙空态（真实 Hub 没有设备）----------------
  await page.goto(BASE + '/#/devices');
  await page.waitForSelector('.state-empty');
  check('设备墙空态文案', (await page.textContent('.state-empty')).includes('还没有设备') && (await page.textContent('.state-empty')).includes('添加设备'));
  await shot('02-devicewall-empty');

  // ---------------- 分组（REQ-005）----------------
  await page.goto(BASE + '/#/groups');
  await page.click('text=新建分组');
  await page.fill('.modal input[name=name]', '兼容性回归组');
  await page.click('.modal button[type=submit]');
  await page.waitForSelector('td >> text=兼容性回归组');
  check('新建分组后列表更新', true);
  await shot('03-groups');

  // ---------------- 用户 / Token（REQ-001）----------------
  await page.goto(BASE + '/#/settings/users');
  await page.click('text=新建用户');
  await page.fill('.modal input[name=username]', 'member1');
  await page.fill('.modal input[name=password]', 'Member#2026x');
  await page.click('.modal button[type=submit]');
  await page.waitForSelector('td >> text=member1');
  check('admin 新建成员用户', true);
  await page.goto(BASE + '/#/settings/tokens');
  await page.click('text=新建 Token');
  await page.fill('.modal input[name=name]', 'jenkins-android');
  await page.click('.modal button[type=submit]');
  await page.waitForSelector('.token-plain');
  const plain = await page.textContent('.token-plain');
  check('Token 明文只在创建时显示一次', plain.length > 20);
  await shot('04-token-created');
  await page.keyboard.press('Escape');
  await page.waitForSelector('td >> text=jenkins-android');
  check('Token 列表不再显示明文', !(await page.content()).includes(plain));
  const ci1 = await api('GET', '/runs', null, plain);
  check('新 Token 能调接口', ci1.code === 0);
  page.once('dialog', (d) => d.accept());
  await page.click('tr:has-text("jenkins-android") >> text=删除');
  await page.click('.modal .btn-danger');
  await page.waitForSelector('.state-empty, td', { timeout: 5000 });
  await page.waitForTimeout(300);
  const ci2 = await api('GET', '/runs', null, plain);
  check('删除 Token 后调用返回 401', ci2.status === 401, `status=${ci2.status}`);

  // ---------------- 自动化任务（REQ-015）----------------
  await page.goto(BASE + '/#/jobs/new');
  await page.waitForSelector('.job-form');
  await page.fill('input[name=name]', '登录兼容性回归');
  await page.fill('input[name=key]', 'login-regression');
  await page.fill('input[name=command]', 'echo hello');
  await page.fill('input[name=workdir]', '/tmp');
  await page.fill('input[name=tags]', '5G');
  await page.fill('input[name=count]', '2');
  await page.fill('input[name=cron]', '0 2 * * *');
  await shot('05-job-edit');
  await page.click('button[type=submit]');
  await page.waitForURL(/#\/jobs\/\d+/);
  check('admin 新建任务', true);
  // 仅改 hash 时 page.goto 不触发 hashchange（Playwright 同文档导航），直接赋值 hash 才重渲染
  await page.evaluate(() => { location.hash = '#/jobs'; });
  await page.waitForSelector('td >> text=登录兼容性回归');
  await shot('06-job-list');
  await page.click('tr:has-text("登录兼容性回归") >> text=触发');
  await page.click('.modal .btn-primary');
  await page.waitForURL(/#\/reports\?.*runId=\d+/);
  await page.waitForSelector('.report-head');
  check('触发任务跳到报告页', true);
  await page.waitForTimeout(800);
  await shot('07-report-real-run');
  const runId = Number(new URL(page.url().replace('#', '')).searchParams.get('runId'));
  const run = await api('GET', `/runs/${runId}`, null, token);
  if (run.data && (run.data.status === 'queued' || run.data.status === 'running')) {
    page.once('dialog', (d) => d.accept());
    await page.click('.report-head >> text=取消');
    await page.click('.modal .btn-danger');
    await page.waitForTimeout(800);
    const r2 = await api('GET', `/runs/${runId}`, null, token);
    check('报告页取消 Run', r2.data.status === 'canceled', r2.data.status);
  } else check('Run 状态', true, run.data?.status);

  // ---------------- 审计（REQ-018）----------------
  await page.goto(BASE + '/#/settings/audit');
  await page.waitForSelector('table');
  const auditText = await page.textContent('table');
  check('审计里能查到登录 / Token / 任务操作', /auth\.login/.test(auditText) && /token/.test(auditText) && /job/.test(auditText));
  await page.fill('input[aria-label=操作]', 'auth.login');
  await page.click('text=查询');
  await page.waitForTimeout(500);
  const rows = await page.$$eval('tbody tr', (trs) => trs.map((t) => t.textContent));
  check('按操作筛选审计', rows.length > 0 && rows.every((r) => r.includes('auth.login')), `${rows.length} 行`);
  await shot('08-audit');
  const [dl] = await Promise.all([page.waitForEvent('download'), page.click('text=导出 CSV')]);
  const csv = fs.readFileSync(await dl.path(), 'utf8');
  check('审计导出 CSV（按当前筛选）', dl.suggestedFilename() === 'audit-logs.csv' && csv.includes('auth.login'), `${csv.split('\n').length} 行`);

  // ---------------- 401 失效跳登录 ----------------
  await page.evaluate(() => localStorage.setItem('dc.token', 'invalid'));
  await page.goto(BASE + '/#/reports');
  await page.waitForURL(/#\/login\?redirect=%2Freports/, { timeout: 8000 });
  check('token 失效跳回登录并保留原路径', true);

  // ---------------- 成员权限 ----------------
  await page.fill('input[name=username]', 'member1');
  await page.fill('input[name=password]', 'Member#2026x');
  await page.click('button[type=submit]');
  await page.waitForFunction(() => location.hash.startsWith('#/reports'), null, { timeout: 10000 });
  await page.goto(BASE + '/#/settings/audit');
  await page.waitForSelector('.state-error');
  check('member 打开审计页提示需要管理员权限', (await page.textContent('.state-error')).includes('需要管理员权限'));
  const memberToken = await page.evaluate(() => localStorage.getItem('dc.token'));
  const a403 = await api('GET', '/audit-logs', null, memberToken);
  check('member 调审计接口 403', a403.status === 403 && a403.code === 40301);
  // 同样只改 hash，直接赋值才能触发重渲染（Playwright 同文档导航不发 hashchange）
  await page.evaluate(() => { location.hash = '#/jobs'; });
  await page.waitForSelector('td >> text=登录兼容性回归');
  check('member 看不到「新建任务」', (await page.$('text=新建任务')) === null);
  await shot('09-member-jobs');
} catch (e) {
  check('真实 Hub 流程', false, e.message);
  await shot('zz-real-failure');
}

// =================== 模拟设备数据 ===================
const mock = await ctx.newPage();
mock.on('pageerror', (e) => errors.push('[mock] ' + e.message));
const shotM = async (name) => { const f = path.join(OUT, name + '.png'); await mock.screenshot({ path: f }); return f; };

// 用 Chrome 画几张"手机画面"当快照 JPEG
const painter = await ctx.newPage();
async function phoneJpeg(color, text, w = 360, hgt = 780) {
  await painter.setViewportSize({ width: w, height: hgt });
  await painter.setContent(`<body style="margin:0;background:${color};font:28px sans-serif;color:#fff;display:flex;flex-direction:column;align-items:center;justify-content:center;height:${hgt}px">
    <div style="position:absolute;top:0;left:0;right:0;height:30px;background:rgba(0,0,0,.2);font-size:14px;padding:6px 12px">12:03 ▮▮▮ 82%</div>
    <div>${text}</div><div style="margin-top:40px;width:70%;height:48px;background:#fff;border-radius:24px;opacity:.85"></div>
    <div style="margin-top:16px;width:70%;height:48px;background:#fff;border-radius:24px;opacity:.6"></div></body>`);
  return painter.screenshot({ type: 'jpeg', quality: 80 });
}
const jpgs = [await phoneJpeg('#2563eb', '设置'), await phoneJpeg('#16a34a', '微信'), await phoneJpeg('#9333ea', '相册'), await phoneJpeg('#ea580c', '商城首页')];
await painter.close();

const now = Date.now();
const iso = (ms) => new Date(ms).toISOString();
const devices = [
  { id: 1, serial: 'R58N123', alias: '', brand: 'Google', model: 'Pixel 7', androidVersion: '14', sdk: 34, width: 1080, height: 2400, battery: 82, charging: true, network: 'Wi-Fi', status: 'idle', tags: ['5G'], groupIds: [1], lease: null },
  { id: 2, serial: 'MI14XX', alias: '机柜A-02', brand: 'Xiaomi', model: '小米 14', androidVersion: '15', sdk: 35, width: 1200, height: 2670, battery: 61, network: 'Wi-Fi', status: 'leased', tags: ['机柜A'], groupIds: [1], lease: { id: 91, holder: 'alice', purpose: 'manual', expiresAt: iso(now + 20 * 60e3) } },
  { id: 3, serial: 'OPR11', alias: '', brand: 'OPPO', model: 'R11', androidVersion: '8.1', sdk: 27, width: 1080, height: 1920, battery: 0, network: '', status: 'offline', offlineSince: iso(now - 2 * 3600e3), tags: [], groupIds: [], lease: null },
  { id: 4, serial: 'VX90', alias: '', brand: 'vivo', model: 'X90', androidVersion: '14', sdk: 34, width: 1260, height: 2800, battery: 77, network: '5G', status: 'running', tags: ['5G'], groupIds: [1], lease: { id: 92, holder: 'ci-token', purpose: 'job', expiresAt: iso(now + 9 * 60e3) } },
  { id: 5, serial: 'K60', adbSerial: 'K60', alias: '', brand: 'Redmi', model: 'K60', androidVersion: '15', sdk: 35, width: 1440, height: 3200, battery: 93, network: 'Wi-Fi', status: 'idle', tags: [], groupIds: [1], lease: null },
  { id: 6, serial: 'HWP60', alias: '', brand: 'HUAWEI', model: 'P60', androidVersion: '12', sdk: 31, width: 1220, height: 2700, battery: 40, network: 'Wi-Fi', status: 'maintenance', maintenance: true, tags: ['折叠屏'], groupIds: [], lease: null },
  { id: 7, serial: 'emulator-5554', alias: '', brand: 'Samsung', model: 'Galaxy S23', androidVersion: '14', sdk: 34, width: 1080, height: 2340, battery: 55, network: 'Wi-Fi', status: 'unauthorized', tags: [], groupIds: [], lease: null },
  { id: 8, serial: 'OPFIND', adbSerial: '192.168.1.48:5555', alias: '', brand: 'OPPO', model: 'Find X7', androidVersion: '14', sdk: 34, width: 1264, height: 2780, battery: 68, network: 'Wi-Fi', status: 'idle', tags: [], groupIds: [1], lease: null },
];
const env = (data, code = 0, message = 'ok') => ({ status: code === 0 ? 200 : Math.floor(code / 100), contentType: 'application/json', body: JSON.stringify({ code, message, data }) });
let myLease = null;
let t0 = 0;
const groupSession = {
  id: 5, masterDeviceId: 1, settings: { concurrency: 10, normalize: true, failPolicy: 'isolate', stepTimeoutSec: 10 }, status: 'active', createdBy: 'admin',
  devices: [{ deviceId: 1, label: 'Google Pixel 7', leaseId: 201, active: true, master: true }, { deviceId: 5, label: 'Redmi K60', leaseId: 202, active: true, master: false }, { deviceId: 8, label: 'OPPO Find X7', leaseId: 203, active: false, kicked: '第 3 步超时', master: false }],
  selected: 3, active: 2, running: false, executions: [], syncResults: [],
};
const steps = [{ type: 'launchApp', package: 'com.example.shop' }, { type: 'tap', x: 0.52, y: 0.31 }, { type: 'swipe', x: 0.5, y: 0.8, x2: 0.5, y2: 0.3, durationMs: 300 }, { type: 'wait', durationMs: 2000 }, { type: 'screenshot' }];
groupSession.executions = [{
  id: 1, steps, settings: groupSession.settings, status: 'done', createdAt: iso(now - 60e3), finishedAt: iso(now - 20e3),
  results: [1, 5, 8].flatMap((d) => steps.map((s, i) => ({ executionId: 1, stepIndex: i, deviceId: d, status: d === 8 && i === 2 ? 'timeout' : d === 8 && i > 2 ? 'skipped' : 'ok', message: d === 8 && i === 2 ? '单步超时 10 秒' : '' }))),
  finalScreenshots: [1, 5, 8].map((d, i) => ({ deviceId: d, stepIndex: -1, status: 'ok', artifact: { id: 300 + i, kind: 'screenshot', name: `final-${d}.jpg` } })),
}];
const runReport = {
  id: 128, jobId: 3, jobName: '支付流程回归', trigger: 'ci', buildNo: '128', status: 'failed', queuedAt: iso(now - 20 * 60e3), startedAt: iso(now - 19 * 60e3), finishedAt: iso(now - 5 * 60e3),
  metrics: { passRate: 0.75, failedCases: 7, deviceCount: 4, durationSec: 840, casesTotal: 120, passed: 3, failed: 1 },
  matrix: { models: ['Pixel 7', '小米 14', 'vivo X90', 'OPPO R11'], osVersions: ['8.1', '12', '14', '15'], cells: [
    { model: 'Pixel 7', osVersion: '14', status: 'pass', runItemIds: [1] }, { model: '小米 14', osVersion: '15', status: 'pass', runItemIds: [2] },
    { model: 'vivo X90', osVersion: '14', status: 'fail', runItemIds: [3, 5] }, { model: 'OPPO R11', osVersion: '8.1', status: 'blocked', runItemIds: [4] }] },
  items: [
    { id: 1, deviceId: 1, deviceLabel: 'Pixel 7', model: 'Pixel 7', osVersion: '14', attempt: 1, latest: true, status: 'pass', casesTotal: 30, casesFailed: 0, startedAt: iso(now - 19 * 60e3), finishedAt: iso(now - 9 * 60e3), artifacts: [{ id: 11, kind: 'logcat', name: 'logcat.txt', size: 20480 }, { id: 12, kind: 'stdout', name: 'stdout.txt', size: 2048 }] },
    { id: 2, deviceId: 2, deviceLabel: '机柜A-02', model: '小米 14', osVersion: '15', attempt: 1, latest: true, status: 'pass', casesTotal: 30, casesFailed: 0, startedAt: iso(now - 19 * 60e3), finishedAt: iso(now - 8 * 60e3), artifacts: [] },
    { id: 5, deviceId: 4, deviceLabel: 'vivo X90', model: 'vivo X90', osVersion: '14', attempt: 1, latest: false, status: 'fail', casesTotal: 30, casesFailed: 9, failedAt: iso(now - 15 * 60e3), message: '支付确认页按钮点击无响应', artifacts: [] },
    { id: 3, deviceId: 4, deviceLabel: 'vivo X90', model: 'vivo X90', osVersion: '14', attempt: 2, latest: true, status: 'fail', casesTotal: 30, casesFailed: 7, exitCode: 1, startedAt: iso(now - 14 * 60e3), finishedAt: iso(now - 6 * 60e3), failedAt: iso(now - 7 * 60e3), message: 'AssertionError: 支付确认页按钮点击无响应 (test_pay.py:88)', artifacts: [{ id: 301, kind: 'screenshot', name: 'fail.jpg', size: 80000 }, { id: 13, kind: 'logcat', name: 'logcat.txt', size: 40960 }, { id: 14, kind: 'video', name: 'record.mp4', size: 3e6 }, { id: 15, kind: 'stdout', name: 'stdout.txt', size: 4096 }] },
    { id: 4, deviceId: 3, deviceLabel: 'OPPO R11', model: 'OPPO R11', osVersion: '8.1', attempt: 1, latest: true, status: 'blocked', message: '设备离线超过 60 秒，任务项标为阻塞', artifactsExpired: true, artifacts: [] },
  ],
};
const calls = []; // {t, m, p, body}
const flags = { delayAcquire: 0, delayGroup: 0, emptyRuns: false, resvTries: 0 };
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const callsSince = (t, re) => calls.filter((c) => c.t >= t && re.test(`${c.m} ${c.p}`));
let templatePut = null;
await ctx.route('**/api/v1/**', async (route) => {
  const u = new URL(route.request().url());
  const p = u.pathname.replace('/api/v1', '');
  const m = route.request().method();
  let body = null;
  try { body = route.request().postDataJSON(); } catch { /* multipart / 空 */ }
  calls.push({ t: Date.now(), m, p, body });
  if (p === '/auth/me') return route.fulfill(env({ id: 1, username: 'admin', role: 'admin' }));
  if (p === '/devices') {
    let list = devices;
    const st = u.searchParams.get('status'), br = u.searchParams.get('brand'), q = u.searchParams.get('q');
    if (st) list = list.filter((d) => d.status === st);
    if (br) list = list.filter((d) => d.brand === br);
    if (q) list = list.filter((d) => (d.alias + d.model + d.serial).includes(q));
    return route.fulfill(env({ items: list, total: list.length, page: 1, pageSize: 100 }));
  }
  let mm;
  if ((mm = p.match(/^\/devices\/(\d+)\/snapshot$/))) return route.fulfill({ status: 200, contentType: 'image/jpeg', body: jpgs[Number(mm[1]) % jpgs.length] });
  if ((mm = p.match(/^\/devices\/(\d+)$/))) return route.fulfill(env(devices.find((d) => d.id === Number(mm[1]))));
  if (p.match(/^\/devices\/\d+\/apps$/)) return route.fulfill(env([{ package: 'com.example.shop', versionCode: 128 }, { package: 'com.tencent.mm', versionCode: 2780 }, { package: 'com.android.chrome', versionCode: 6100 }]));
  if (p.match(/^\/devices\/\d+\/perf$/)) return route.fulfill(env(Array.from({ length: 60 }, (_, i) => ({ at: iso(now - (60 - i) * 10e3), cpu: 30 + 15 * Math.sin(i / 5), mem: 52 + i / 10, battery: 82, temp: 34 + Math.sin(i / 9) }))));
  if (p === '/wireless/usb-to-wireless') return route.fulfill(env({ results: (body?.deviceIds || []).map((id) => ({ deviceId: id, ok: true, addr: `192.168.1.${40 + id}:5555`, message: '一键转无线成功；已装控制程序' })) }));
  if (p === '/groups') return route.fulfill(env([{ id: 1, name: '兼容性回归组', deviceCount: 5 }]));
  if (p === '/leases' && m === 'GET') return route.fulfill(env(myLease ? [myLease] : []));
  if ((mm = p.match(/^\/devices\/(\d+)\/screenshot$/))) return route.fulfill(env({ id: 310, kind: 'screenshot', name: `screenshot-${mm[1]}.png`, size: 120000 }));
  if (p.match(/^\/devices\/\d+\/recordings$/)) {
    return route.fulfill(env(body?.action === 'start' ? { recording: true, startedAt: iso(Date.now()), maxSeconds: 600 } : { recording: false, artifact: { id: 311, kind: 'video', name: 'record.mp4', size: 3e6 } }));
  }
  if (p === '/leases' && m === 'POST') {
    if (flags.delayAcquire) await sleep(flags.delayAcquire);
    const b = route.request().postDataJSON();
    if (b.deviceIds[0] === 2) return route.fulfill(env({ granted: [], rejected: [{ deviceId: 2, code: 40901, message: '设备正被 alice 使用（远程控制）' }] }, 40901, '设备正被 alice 使用（远程控制）'));
    myLease = { id: 77, deviceId: b.deviceIds[0], holder: 'admin', purpose: 'manual', expiresAt: iso(Date.now() + 30 * 60e3) };
    return route.fulfill(env({ granted: [myLease], rejected: [] }));
  }
  if (p.match(/^\/leases\/\d+$/)) return route.fulfill(env(myLease));
  if (p === '/reservations' && m === 'POST') {
    if (flags.resvTries++ === 0) return route.fulfill(env(null, 40903, '和 alice 2026-12-02 10:00~11:00 的预约重叠'));
    return route.fulfill(env({ id: 9, deviceId: body.deviceId, startAt: body.startAt, endAt: body.endAt, status: 'pending' }));
  }
  if (p === '/reservations') return route.fulfill(env([]));
  if (p === '/group-sessions' && m === 'POST') { if (flags.delayGroup) await sleep(flags.delayGroup); return route.fulfill(env(groupSession)); }
  if (p.match(/^\/group-sessions\/\d+$/)) return route.fulfill(env(groupSession));
  if (p === '/templates/1' && m === 'GET') return route.fulfill(env({ id: 1, name: '商城下单回归', currentVersion: 3, version: 3, steps, settings: groupSession.settings,
    versions: [1, 2, 3].map((v) => ({ version: v, name: '商城下单回归', createdBy: 'admin', createdAt: iso(now - (4 - v) * 3600e3) })) }));
  if (p === '/templates/1' && m === 'PUT') { templatePut = body; return route.fulfill(env({ id: 1, name: '商城下单回归', currentVersion: 4, version: 4, steps })); }
  if (p === '/templates') return route.fulfill(env([{ id: 1, name: '商城下单回归', currentVersion: 3, updatedAt: iso(now - 3600e3) }]));
  if ((mm = p.match(/^\/artifacts\/(\d+)$/))) return route.fulfill({ status: 200, contentType: 'image/jpeg', body: jpgs[Number(mm[1]) % jpgs.length] });
  if (p === '/runs' && flags.emptyRuns) return route.fulfill(env({ items: [], total: 0, page: 1, pageSize: 20 }));
  if (p === '/runs/126') return route.fulfill(env({ ...runReport, id: 126, jobName: '首页性能', status: 'running', finishedAt: null }));
  if (p === '/runs') return route.fulfill(env({ items: [
    { id: 128, jobId: 3, jobName: '支付流程回归', trigger: 'ci', buildNo: '128', status: 'failed', queuedAt: iso(now - 20 * 60e3) },
    { id: 127, jobId: 4, jobName: '登录兼容性', trigger: 'manual', status: 'passed', queuedAt: iso(now - 2 * 3600e3) },
    { id: 126, jobId: 5, jobName: '首页性能', trigger: 'cron', status: 'running', queuedAt: iso(now - 3 * 60e3) }], total: 3, page: 1, pageSize: 20 }));
  if (p === '/runs/128') return route.fulfill(env(runReport));
  if (p === '/jobs') return route.fulfill(env({ items: [], total: 0, page: 1, pageSize: 100 }));
  return route.fulfill(env(null, 40401, '接口不存在'));
});
// WS：事件、视频（快照模式发 JPEG）、控制（ready + ACK）、logcat、群控同步
const sentControl = [];
let eventsWs = null;
let eventsConnects = 0;
const videoConnects = {}; // deviceId → [时间戳]
const video8Msgs = [];
await ctx.routeWebSocket(/\/ws\//, (ws) => {
  const u = new URL(ws.url());
  const vm = u.pathname.match(/^\/ws\/devices\/(\d+)\/video$/);
  if (vm) (videoConnects[vm[1]] ||= []).push(Date.now());
  if (vm && vm[1] === '5') {
    // 设备掉线：第一次给一帧然后 offline + 4409；之后每次都先 accept 再立刻 4409（服务端的真实行为）
    if (videoConnects[5].length === 1) {
      ws.send(JSON.stringify({ type: 'codec', codec: 'h264', width: 1080, height: 2400, quality: 'high' }));
      ws.send(JSON.stringify({ type: 'mode', mode: 'snapshot', fps: 2 }));
      ws.send(jpgs[1]);
      setTimeout(() => { try { ws.send(JSON.stringify({ type: 'offline', reason: '设备已断开' })); ws.close({ code: 4409, reason: '设备离线' }); } catch { /* closed */ } }, 600);
    } else setTimeout(() => { try { ws.close({ code: 4409, reason: '设备离线' }); } catch { /* closed */ } }, 50);
    return;
  }
  if (vm && vm[1] === '8') {
    // 弱网：实时模式，pong 延迟 450ms（RTT > 300ms）
    ws.send(JSON.stringify({ type: 'codec', codec: 'h264', width: 1080, height: 2400, quality: 'high' }));
    ws.send(JSON.stringify({ type: 'mode', mode: 'live', quality: 'high' }));
    ws.send(jpgs[2]);
    ws.onMessage((m) => { const j = JSON.parse(m); video8Msgs.push(j); if (j.type === 'ping') setTimeout(() => { try { ws.send(JSON.stringify({ type: 'pong', t: j.t })); } catch { /* closed */ } }, 450); });
    return;
  }
  if (u.pathname === '/ws/events') { eventsWs = ws; eventsConnects++; ws.send(JSON.stringify({ type: 'hello', data: {}, at: iso(Date.now()) })); return; }
  if (u.pathname.endsWith('/video')) {
    ws.send(JSON.stringify({ type: 'codec', codec: 'h264', format: 'annexb', width: 1080, height: 2400, orientation: 0, quality: 'high' }));
    ws.send(JSON.stringify({ type: 'mode', mode: 'snapshot', fps: 2, reason: '已打开 6 路实时投屏，最早打开的这一路转为快照模式' }));
    let i = 0;
    const t = setInterval(() => { try { ws.send(jpgs[(i++) % 2 === 0 ? 0 : 3]); } catch { clearInterval(t); } }, 500);
    ws.onMessage((m) => { try { const j = JSON.parse(m); if (j.type === 'ping') ws.send(JSON.stringify({ type: 'pong', t: j.t })); } catch { /* binary */ } });
    ws.onClose(() => clearInterval(t));
    return;
  }
  if (u.pathname.endsWith('/control')) {
    ws.send(JSON.stringify({ type: 'ready' }));
    ws.onMessage((m) => { const j = JSON.parse(m); sentControl.push(j); ws.send(JSON.stringify({ ack: j.seq, ok: true })); });
    return;
  }
  if (u.pathname.endsWith('/logcat')) {
    let n = 0;
    const t = setInterval(() => { try { ws.send(`12-01 12:03:${String(n % 60).padStart(2, '0')}.123  1234  1290 I ActivityManager: Displayed com.example.shop/.MainActivity +${200 + n}ms\n12-01 12:03:${String(n % 60).padStart(2, '0')}.456  2210  2210 W test.app: onResume slow frame ${n++}`); } catch { clearInterval(t); } }, 300);
    ws.onClose(() => clearInterval(t));
    return;
  }
  if (u.pathname.startsWith('/ws/group-sessions/')) {
    ws.onMessage((m) => { const j = JSON.parse(m);
      if (j.action?.type === 'key') { ws.send(JSON.stringify({ seq: j.seq, status: 'failed', message: '按键不支持', done: true })); return; }
      for (const d of [1, 5]) ws.send(JSON.stringify({ seq: j.seq, deviceId: d, status: 'ok' })); ws.send(JSON.stringify({ seq: j.seq, done: true, elapsedMs: 182, devices: 2 })); });
  }
});

try {
  await mock.goto(BASE + '/#/login');
  await mock.evaluate(() => { localStorage.setItem('dc.token', 'mock'); localStorage.setItem('dc.user', JSON.stringify({ id: 1, username: 'admin', role: 'admin' })); });

  // 设备墙（REQ-004）
  await mock.goto(BASE + '/#/devices');
  await mock.waitForSelector('.device-card');
  await mock.waitForFunction(() => [...document.querySelectorAll('.thumb-img')].some((i) => !i.hidden && i.naturalWidth > 0), null, { timeout: 8000 });
  const cards = await mock.$$('.device-card');
  check('设备墙显示全部设备卡片', cards.length === devices.length, `${cards.length} 张`);
  check('离线卡片变红并显示离线时长', (await mock.textContent('.st-offline .thumb-text')).includes('离线'));
  check('待授权卡片提示', (await mock.textContent('.st-unauthorized .thumb-text')).includes('待授权：请在手机上允许 USB 调试'));
  check('维护卡片显示「维护」', (await mock.textContent('.st-maintenance .thumb-text')).includes('维护'));
  await mock.click('.device-card[data-id="1"] .card-check');
  await mock.click('.device-card[data-id="2"] .card-check');
  await mock.click('.device-card[data-id="3"] .card-check');
  const barText = await mock.textContent('.batch-bar');
  check('批量条「已选 N 台」并提示不可用设备', barText.includes('已选 3 台') && barText.includes('2 台不可用') && barText.includes('alice'), barText.slice(0, 80));
  await shotM('10-devicewall');
  // 一键转无线（REQ-028）：不用先勾选，常驻按钮点开就列出线连的手机
  check('设备墙常驻「一键转无线」按钮并显示线连台数', (await mock.textContent('.usb-wireless-btn')).includes('1 台线连'), await mock.textContent('.usb-wireless-btn'));
  check('卡片标出 USB / 无线连接方式', (await mock.textContent('.device-card[data-id="5"] .conn-tag')) === 'USB' && (await mock.textContent('.device-card[data-id="8"] .conn-tag')) === '无线');
  await mock.click('.usb-wireless-btn');
  await mock.waitForSelector('.modal .usb-list input[type=checkbox]');
  check('弹窗自动列出线连设备并默认全选', (await mock.$$('.modal .usb-list input[type=checkbox]')).length === 1 && await mock.$eval('.modal .usb-list input[type=checkbox]', (i) => i.checked) && (await mock.textContent('.modal .usb-list')).includes('Redmi K60'));
  await shotM('10b-usb-to-wireless');
  const tUsb = Date.now();
  await mock.click('.modal .btn-primary >> text=一键转无线');
  await mock.waitForSelector('.modal .usb-results');
  const usbCall = callsSince(tUsb, /POST \/wireless\/usb-to-wireless/)[0];
  check('一键转无线只提交 deviceIds，逐台显示结果', JSON.stringify(usbCall?.body?.deviceIds) === '[5]' && (await mock.textContent('.modal .usb-results')).includes('一键转无线成功'), await mock.textContent('.modal .usb-results'));
  await mock.click('.modal [aria-label=关闭]');
  await mock.click('text=＋ 添加设备');
  await mock.waitForSelector('.modal .seg-btn.active');
  check('「＋ 添加设备」默认打开「USB 转无线」页签', (await mock.textContent('.modal .seg-btn.active')) === 'USB 转无线');
  await mock.click('.modal [aria-label=关闭]');
  await mock.selectOption('select[aria-label=品牌]', 'OPPO');
  await mock.waitForFunction(() => document.querySelectorAll('.device-card').length === 2);
  check('品牌筛选写进 URL', mock.url().includes('brand=OPPO'));
  await mock.reload();
  await mock.waitForSelector('.device-card');
  check('刷新后筛选保留', (await mock.$$('.device-card')).length === 2 && (await mock.$eval('select[aria-label=品牌]', (s) => s.value)) === 'OPPO');
  await shotM('11-devicewall-filter');

  // 断网：顶部提示「网络已断开，正在重连」，数据停在最后一次；恢复后自动重连（REQ-004 / REQ-020）
  const before = eventsConnects;
  await eventsWs.close({ code: 4000, reason: 'gone' });
  await mock.waitForSelector('.net-banner:not([hidden])', { timeout: 5000 });
  check('断网时顶部显示「网络已断开，正在重连」且卡片保留', (await mock.textContent('.net-banner')).includes('网络已断开') && (await mock.$$('.device-card')).length === 2);
  await shotM('11b-devicewall-offline');
  await mock.waitForSelector('.net-banner[hidden]', { state: 'attached', timeout: 8000 });
  check('WS 指数退避自动重连后提示消失', eventsConnects > before);

  // 预约（REQ-007）：开始时间早于现在拦下；重叠 40903；成功
  await mock.goto(BASE + '/#/devices');
  await mock.waitForSelector('.device-card[data-id="1"]');
  await mock.click('.device-card[data-id="1"] button[aria-label=预约]');
  await mock.waitForSelector('.modal >> text=预约设备');
  const toLocal = (d) => new Date(d.getTime() - d.getTimezoneOffset() * 60e3).toISOString().slice(0, 16);
  await mock.fill('.modal input[type=datetime-local] >> nth=0', toLocal(new Date(Date.now() - 3600e3)));
  await mock.fill('.modal input[type=datetime-local] >> nth=1', toLocal(new Date(Date.now())));
  await mock.click('.modal .btn-primary');
  check('预约：开始时间早于现在被拦下', (await mock.textContent('.modal .form-err')).includes('开始时间不能早于现在'));
  const st0 = new Date(Date.now() + 86400e3);
  await mock.fill('.modal input[type=datetime-local] >> nth=0', toLocal(st0));
  await mock.fill('.modal input[type=datetime-local] >> nth=1', toLocal(new Date(st0.getTime() + 3600e3)));
  await mock.click('.modal .btn-primary');
  await mock.waitForFunction(() => document.querySelector('.modal .form-err')?.textContent.includes('重叠'));
  check('预约：时间段重叠提示（40903）', true);
  await shotM('12a-reserve-conflict');
  await mock.click('.modal .btn-primary');
  await mock.waitForSelector('.toast >> text=预约成功');
  check('预约成功', (await mock.$('.modal')) === null);

  // 远程控制：别人占用（REQ-006）——从设备墙点卡片进去，由远程控制页申请租约拿到 40901
  await mock.click('.device-card[data-id="2"] .card-body');
  await mock.waitForURL(/#\/remote\/2/);
  await mock.waitForSelector('.state-error');
  check('设备被占用时提示「设备正被 xxx 使用（用途）」', (await mock.textContent('.state-error')).includes('设备正被 alice 使用（远程控制）'));
  check('admin 看到强制释放按钮', !!(await mock.$('text=强制释放（管理员）')));
  await shotM('12-remote-busy');

  // 远程控制：正常（REQ-008～REQ-011）
  await mock.goto(BASE + '/#/remote/1');
  await mock.waitForSelector('.screen-canvas');
  await mock.waitForFunction(() => document.querySelector('.screen-canvas').width > 0, null, { timeout: 8000 });
  await mock.waitForTimeout(600);
  check('快照模式画面画到 canvas，并显示当前模式', (await mock.textContent('.screen-badge')).includes('快照模式'));
  check('转快照时提示原因（第 7 路）', (await mock.textContent('.toasts')).includes('转为快照模式'));
  const box = await mock.$eval('.screen-canvas', (c) => { const r = c.getBoundingClientRect(); return { x: r.x, y: r.y, w: r.width, h: r.height, cw: c.width, ch: c.height }; });
  // 画面按 contain 显示，点画面正中 → (0.5, 0.5)
  await mock.mouse.click(box.x + box.w / 2, box.y + box.h / 2);
  await mock.mouse.move(box.x + box.w / 2, box.y + box.h * 0.8);
  await mock.mouse.down();
  await mock.mouse.move(box.x + box.w / 2, box.y + box.h * 0.3, { steps: 8 });
  await mock.mouse.up();
  await mock.click('text=返回');
  await mock.fill('.rc-input input', '测试 123');
  await mock.click('.rc-input >> text=发送');
  await mock.waitForTimeout(300);
  const tap = sentControl.find((c) => c.type === 'tap');
  const swipe = sentControl.find((c) => c.type === 'swipe');
  check('点击按画面比例换算成归一化坐标', tap && Math.abs(tap.x - 0.5) < 0.01 && Math.abs(tap.y - 0.5) < 0.01, JSON.stringify(tap));
  check('滑动发送起止坐标', swipe && swipe.y > swipe.y2, JSON.stringify(swipe));
  check('导航键 / 中文文本', sentControl.some((c) => c.type === 'key' && c.key === 'back') && sentControl.some((c) => c.type === 'text' && c.text === '测试 123'));
  check('控制指令带 seq + idem', sentControl.every((c, i) => c.seq === i + 1 && c.idem));
  await shotM('13-remote-info');
  await mock.click('.tab >> text=日志');
  await mock.waitForFunction(() => document.querySelector('.log-out')?.textContent.includes('ActivityManager'), null, { timeout: 5000 });
  check('logcat 实时滚动', true);
  await shotM('14-remote-logcat');
  await mock.click('.tab >> text=性能');
  await mock.waitForSelector('.perf-grid');
  await shotM('15-remote-perf');
  await mock.click('.tab >> text=应用');
  await mock.waitForSelector('.app-row');
  await mock.click('.app-row >> nth=0 >> text=卸载');
  await mock.waitForSelector('.modal >> text=卸载应用');
  check('卸载先二次确认', true);
  await shotM('16-remote-apps-confirm');
  await mock.keyboard.press('Escape');

  // 截图 / 录屏（REQ-010）
  const [shotDl] = await Promise.all([mock.waitForEvent('download'), mock.click('.rc-toolbar >> text=截图')]);
  check('截图：下载 PNG 并存证据', shotDl.suggestedFilename().endsWith('.png') && calls.some((c) => c.m === 'POST' && /\/screenshot$/.test(c.p)), shotDl.suggestedFilename());
  await mock.click('.rc-toolbar >> text=录屏');
  await mock.waitForSelector('.rec-label:not([hidden])');
  await mock.waitForTimeout(1200);
  check('录屏中显示计时（最长 10 分钟）', /● 00:0\d \/ 10:00/.test(await mock.textContent('.rec-label')), await mock.textContent('.rec-label'));
  await mock.click('.rc-toolbar >> text=停止录屏');
  await mock.waitForSelector('.toast >> text=下载 MP4');
  const [recDl] = await Promise.all([mock.waitForEvent('download'), mock.click('.toast >> text=下载 MP4')]);
  check('停止录屏后能下载 MP4', recDl.suggestedFilename() === 'record.mp4');
  check('本标签页申请的租约记在 sessionStorage', (await mock.evaluate(() => sessionStorage.getItem('dc.tabLeases'))).includes('77'));
  t0 = Date.now();
  await mock.goto(BASE + '/#/devices');
  await mock.waitForTimeout(500);
  check('离开远程控制页释放本页申请的租约', callsSince(t0, /^DELETE \/leases\/77$/).length === 1);

  // 另一个标签页 / 预约生成的手工租约：沿用，但离开时不释放
  myLease = { id: 78, deviceId: 1, holder: 'admin', purpose: 'manual', expiresAt: iso(Date.now() + 20 * 60e3) };
  t0 = Date.now();
  await mock.goto(BASE + '/#/remote/1');
  await mock.waitForSelector('.screen-canvas');
  await mock.waitForTimeout(300);
  await mock.goto(BASE + '/#/devices');
  await mock.waitForTimeout(500);
  check('沿用别的标签页的手工租约：不重新申请、离开也不释放', callsSince(t0, /^POST \/leases$/).length === 0 && callsSince(t0, /^DELETE \/leases\/78$/).length === 0);
  // 群控租约不沿用：按普通申请走
  myLease = { id: 79, deviceId: 1, holder: 'admin', purpose: 'group', expiresAt: iso(Date.now() + 20 * 60e3) };
  t0 = Date.now();
  await mock.goto(BASE + '/#/remote/1');
  await mock.waitForSelector('.screen-canvas');
  check('不沿用群控（group）租约', callsSince(t0, /^POST \/leases$/).length === 1);
  await mock.goto(BASE + '/#/devices');
  await mock.waitForTimeout(300);

  // 申请租约途中离开页面：拿到的租约马上释放，不开 WS、不续期
  myLease = null;
  flags.delayAcquire = 1500;
  t0 = Date.now();
  await mock.goto(BASE + '/#/remote/1');
  await mock.waitForTimeout(200);
  await mock.goto(BASE + '/#/devices');
  await mock.waitForTimeout(2500);
  flags.delayAcquire = 0;
  const v1 = (videoConnects[1] || []).filter((t) => t >= t0);
  check('申请途中离开：租约立即释放、不开视频 WS', callsSince(t0, /^DELETE \/leases\/77$/).length === 1 && v1.length === 0, `video=${v1.length}`);

  // 掉线：保持最后一帧 + 遮罩「离线 · 最后一帧」，服务端 accept 后 4409 也按 1s→2s→4s 指数退避（REQ-008）
  myLease = null;
  await mock.goto(BASE + '/#/remote/5');
  await mock.waitForSelector('.screen-canvas');
  await mock.waitForTimeout(9000);
  const v5 = videoConnects[5] || [];
  const gaps = v5.slice(1).map((t, i) => t - v5[i]);
  const ov = await mock.textContent('.screen-overlay');
  check('掉线后遮罩「离线 · 最后一帧」并保留画面', ov.includes('离线 · 最后一帧') && (await mock.$eval('.screen-canvas', (c) => c.width)) > 0, ov);
  // 首次连接为了显示「最后一帧」先保持 600ms 才发 4409，所以第一个间隔约 1.6s；
  // 之后两次才是纯退避 2s / 4s。断言按 1s→2s→4s 的真实退避，容忍首帧的 600ms。
  check('accept 后被 4409 拒绝也按指数退避重连（间隔递增）', gaps.length >= 3 && gaps[0] >= 1200 && gaps[1] >= 1800 && gaps[2] >= 3600 && gaps[2] > gaps[1] * 1.6, gaps.map((g) => Math.round(g / 100) / 10 + 's').join(' → '));
  await shotM('13b-remote-offline');

  // 弱网：RTT > 300ms 持续 2 秒自动降画质，页面显示当前模式（REQ-008）
  await mock.goto(BASE + '/#/remote/8');
  await mock.waitForSelector('.screen-canvas');
  await mock.waitForFunction(() => document.querySelector('.screen-badge')?.textContent.includes('标清'), null, { timeout: 8000 }).catch(() => {});
  check('弱网自动降码率：发送 quality=medium 并显示「标清」', video8Msgs.some((x) => x.type === 'quality' && x.quality === 'medium') && (await mock.textContent('.screen-badge')).includes('标清'), await mock.textContent('.screen-badge'));
  await shotM('13c-remote-degrade');
  await mock.goto(BASE + '/#/devices');

  // 不支持 WebCodecs：自动快照 + 提示（REQ-008）
  const nowc = await ctx.newPage();
  await nowc.addInitScript(() => { delete window.VideoDecoder; delete window.EncodedVideoChunk; });
  myLease = null;
  await nowc.goto(BASE + '/#/remote/1');
  await nowc.waitForSelector('.screen-canvas');
  await nowc.waitForTimeout(800);
  check('不支持 WebCodecs 时用快照模式并提示用新版 Chrome / Edge', (await nowc.textContent('.toasts')).includes('建议用新版 Chrome / Edge') && (await nowc.textContent('.screen-badge')).includes('快照模式'));
  const vq = await nowc.evaluate(() => performance.getEntriesByType('resource').length); // 占位，保持页面活着到截图
  await nowc.screenshot({ path: path.join(OUT, '13d-remote-no-webcodecs.png') });
  await nowc.goto(BASE + '/#/devices');
  await nowc.waitForTimeout(300);
  await nowc.close();
  void vq;

  // 群控（REQ-013）
  await mock.goto(BASE + '/#/groupctl?devices=1,5,8');
  await mock.waitForSelector('.gc-dev');
  await mock.click('text=开始群控');
  await mock.waitForSelector('.gc-screen .screen-canvas');
  await mock.waitForTimeout(800);
  const gbox = await mock.$eval('.gc-screen .screen-canvas', (c) => { const r = c.getBoundingClientRect(); return { x: r.x, y: r.y, w: r.width, h: r.height }; });
  await mock.mouse.click(gbox.x + gbox.w * 0.5, gbox.y + gbox.h * 0.4);
  await mock.waitForSelector('.sync-row');
  check('同步模式广播并显示逐台结果', (await mock.textContent('.sync-log')).includes('2/2 成功'));
  check('踢出的设备标红', !!(await mock.$('.gc-dev.kicked')));
  check('执行完显示每台每步结果 + 最后一张截图', (await mock.$$('.result-table tbody tr')).length === 3 && (await mock.$$('.res-timeout')).length === 1);
  await shotM('17-groupctl-sync');
  await mock.click('.action-panel >> text=按键');
  await mock.click('.modal button[type=submit]');
  await mock.waitForFunction(() => document.querySelector('.sync-log')?.textContent.includes('没执行'));
  check('同步动作校验失败时显示服务端原因', (await mock.textContent('.sync-log')).includes('没执行：按键不支持'));
  // 模板回滚（REQ-014）
  await mock.click('button:text-is("加载模板")');
  await mock.click('.modal >> text=历史版本');
  await mock.click('.modal tr:has-text("v2") >> text=回滚到此版');
  await mock.click('.modal .btn-primary >> text=确定');
  await mock.waitForSelector('.toast >> text=已回滚');
  check('模板回滚：PUT 带 rollbackTo，生成新版本', templatePut?.rollbackTo === 2, JSON.stringify(templatePut).slice(0, 60));
  await mock.keyboard.press('Escape');
  await mock.click('.seg-btn >> text=编排模式');
  await mock.waitForSelector('.gc-screen .screen-canvas');
  await mock.waitForTimeout(500);
  const gbox2 = await mock.$eval('.gc-screen .screen-canvas', (c) => { const r = c.getBoundingClientRect(); return { x: r.x, y: r.y, w: r.width, h: r.height }; });
  await mock.mouse.click(gbox2.x + gbox2.w * 0.52, gbox2.y + gbox2.h * 0.31);
  await mock.click('.action-panel >> text=等待');
  await mock.click('.modal button[type=submit]');
  await mock.waitForSelector('.step');
  await mock.click('.gc-bottom >> text=执行');
  await mock.waitForSelector('.modal >> text=确认执行');
  const confirmText = await mock.textContent('.modal .confirm-msg');
  check('执行前二次确认「将在 N 台设备上执行 M 步」', confirmText.includes('将在 2 台设备上执行 2 步'), confirmText);
  await shotM('18-groupctl-confirm');
  await mock.keyboard.press('Escape');
  t0 = Date.now();
  await mock.goto(BASE + '/#/devices');
  await mock.waitForTimeout(400);
  check('离开群控页释放所有群控租约（DELETE 会话）', callsSince(t0, /^DELETE \/group-sessions\/5$/).length === 1);

  // 建会话途中离开页面：返回后马上结束会话
  flags.delayGroup = 1500;
  await mock.goto(BASE + '/#/groupctl?devices=1,5');
  await mock.waitForSelector('.gc-bottom >> text=开始群控');
  await mock.click('.gc-bottom >> text=开始群控');
  t0 = Date.now();
  await mock.waitForTimeout(200);
  await mock.goto(BASE + '/#/devices');
  await mock.waitForTimeout(2500);
  flags.delayGroup = 0;
  check('建群控会话途中离开：会话返回后立即结束', callsSince(t0, /^DELETE \/group-sessions\/5$/).length === 1);

  // 设置页断网恢复自动刷新（REQ-020）
  await mock.goto(BASE + '/#/settings/leases');
  await mock.waitForSelector('.tab-page .state, .tab-page table');
  // 重新加载设置页，确保 eventsWs 指向当前这条连接（多次导航后旧变量会失效）
  await mock.reload();
  await mock.waitForSelector('.tab-page .state, .tab-page table');
  await mock.waitForTimeout(600);
  t0 = Date.now();
  const connBefore = eventsConnects;
  await eventsWs.close({ code: 4000, reason: 'gone' });
  await mock.waitForSelector('.net-banner:not([hidden])', { timeout: 5000 });
  await mock.waitForSelector('.net-banner[hidden]', { state: 'attached', timeout: 8000 });
  await mock.waitForTimeout(500);
  check('设置页断网恢复后自动重新加载', callsSince(t0, /^GET \/leases$/).length >= 1, `connects ${connBefore}→${eventsConnects}`);

  // 报告（REQ-017）
  await mock.goto(BASE + '/#/reports?runId=128');
  await mock.waitForSelector('.matrix');
  await mock.waitForTimeout(500);
  check('指标卡：通过率 75%', (await mock.textContent('.metric-cards')).includes('75%'));
  check('证据过期显示「证据已过期」', (await mock.textContent('.report-detail')).includes('证据已过期'));
  await shotM('19-report');
  await mock.click('td.mx-fail');
  await mock.waitForTimeout(300);
  const fl = await mock.textContent('.fail-list');
  check('点红格子打开那台设备的失败明细（含失败时间、证据下载）', fl.includes('vivo X90') && fl.includes('失败时间') && fl.includes('录屏'));
  await shotM('20-report-cell');
  t0 = Date.now();
  await mock.goto(BASE + '/#/reports?runId=126');
  await mock.waitForSelector('.report-head');
  await mock.waitForTimeout(5800);
  check('Run 执行中报告每 5 秒刷新', callsSince(t0, /^GET \/runs\/126$/).length >= 2, `${callsSince(t0, /^GET \/runs\/126$/).length} 次`);
  flags.emptyRuns = true;
  await mock.goto(BASE + '/#/devices');
  await mock.goto(BASE + '/#/reports');
  await mock.waitForSelector('.report-detail .state-empty');
  check('没有 Run 时显示空态', (await mock.textContent('.report-detail')).includes('还没有测试记录，去自动化页新建任务'));
  await shotM('21-report-empty');
  flags.emptyRuns = false;
} catch (e) {
  check('模拟设备页面流程', false, e.message);
  await shotM('zz-mock-failure');
}

// =================== WebCodecs：真实 H.264 编码 → h264.js 解码 ===================
try {
  const wc = await ctx.newPage();
  await wc.goto(BASE + '/favicon.svg');
  const src = fs.readFileSync(new URL('../src/lib/h264.js', import.meta.url), 'utf8').replace(/^export /gm, '');
  const res = await wc.evaluate(async (code) => {
    // eslint-disable-next-line no-new-func
    const lib = new Function(`${code}; return { H264Decoder, splitNalus, nalType };`)();
    if (!('VideoEncoder' in window)) return { skipped: true };
    const W = 360, H = 640, N = 40;
    const cv = new OffscreenCanvas(W, H);
    const g = cv.getContext('2d');
    const packets = [];
    const enc = new VideoEncoder({ output: (chunk) => { const b = new Uint8Array(chunk.byteLength); chunk.copyTo(b); packets.push(b); }, error: (e) => { throw e; } });
    enc.configure({ codec: 'avc1.42e01f', width: W, height: H, avc: { format: 'annexb' }, bitrate: 1e6, framerate: 30, latencyMode: 'realtime' });
    for (let i = 0; i < N; i++) {
      g.fillStyle = `hsl(${i * 9},70%,50%)`; g.fillRect(0, 0, W, H); g.fillStyle = '#fff'; g.font = '48px sans-serif'; g.fillText(String(i), 40, 100);
      const f = new VideoFrame(cv, { timestamp: i * 33333 });
      enc.encode(f, { keyFrame: i % 20 === 0 }); f.close();
    }
    await enc.flush();
    // 模拟服务端：SPS / PPS 单独一条，其余 NAL 一条
    const msgs = [];
    const sc = new Uint8Array([0, 0, 0, 1]);
    const wrap = (nals) => { const out = new Uint8Array(nals.reduce((s, n) => s + 4 + n.length, 0)); let o = 0; for (const n of nals) { out.set(sc, o); out.set(n, o + 4); o += 4 + n.length; } return out; };
    for (const p of packets) {
      const nals = lib.splitNalus(p);
      const ps = nals.filter((n) => [7, 8].includes(lib.nalType(n)));
      ps.forEach((n) => msgs.push(wrap([n])));
      const rest = nals.filter((n) => ![7, 8].includes(lib.nalType(n)));
      if (rest.length) msgs.push(wrap(rest));
    }
    let frames = 0, w = 0;
    const dec = new lib.H264Decoder({ onFrame: (f) => { frames++; w = f.displayWidth; f.close(); }, onError: (e) => { throw e; } });
    // 从中间（非关键帧）开始喂：关键帧之前的帧应被丢掉，不报错
    const pace = () => new Promise((r) => setTimeout(r, 8)); // 按真实流的节奏到达
    for (const m of msgs.slice(3)) { dec.push(m); await pace(); }
    for (const m of msgs) { dec.push(m); await pace(); }
    await dec.decoder.flush();
    return { packets: packets.length, msgs: msgs.length, frames, width: w, dropped: dec.stats.dropped };
  }, src);
  if (res.skipped) check('WebCodecs 解码', true, '浏览器不支持 VideoEncoder，跳过');
  else check('WebCodecs：Annex-B H.264 逐包喂给 h264.js 能解码出画面', res.frames >= 55 && res.width === 360, JSON.stringify(res));
  await wc.close();
} catch (e) { check('WebCodecs 解码', false, e.message); }

check('页面没有未捕获的 JS 错误', errors.length === 0, errors.slice(0, 5).join(' | '));
await browser.close();
const failed = results.filter((r) => !r.ok);
fs.writeFileSync(path.join(OUT, 'results.json'), JSON.stringify(results, null, 2));
console.log(`\n${results.length - failed.length}/${results.length} 通过；截图在 ${OUT}`);
process.exit(failed.length ? 1 : 0);
