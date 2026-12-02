# device-cloud-web · 群测平台 Web 控制台

原生 JavaScript（ES 模块 + JSDoc）+ 原生 CSS + Vite，不用框架。接口契约见 `../docs/openapi.yaml`，WS 协议见 `../docs/ws-protocol.md`。

## 开发

```sh
cd web
npm install
DC_HUB=http://localhost:22555 npm run dev   # /api、/ws 代理到 Hub
npm test                                   # vitest：h264 / 坐标 / http 解包 / WS 退避 / 控制通道重放 …
npm run build                              # 产物在 web/dist
```

部署：`npm run build` 后在 Hub 配置 `web_dist: web/dist`（或环境变量 `DC_WEB_DIST`），由 Hub 在 `/` 下托管（SPA 回退到 index.html）。

## 自测（E2E）

```sh
# 起一个 Hub（内置 Provider 关掉，不碰共享真机），DC_WEB_DIST 指向 web/dist
E2E_PASSWORD=<admin 密码> node scripts/e2e.mjs http://127.0.0.1:18080 /tmp/shots
```

真实 Hub 覆盖登录 / 401 / 分组 / 用户 / Token / 任务 / 审计 / 成员权限；设备相关页面用 Playwright 的 route / routeWebSocket 模拟设备数据；
另在浏览器里用 VideoEncoder 编出 Annex-B H.264 逐包喂给 `src/lib/h264.js` 验证解码。需要本机装了 Chrome。

## 目录

```
src/
├── main.js          启动、hash 路由、登录态守卫、全局事件（告警 / 租约收回 / 预约）、断网横幅
├── api/             http.js（Bearer、解包 {code,message,data}、401 跳登录）+ 一个资源一个文件
├── lib/             ws.js（指数退避重连、/ws/events）、h264.js（NAL 解析 + VideoDecoder）、control.js（seq+ACK+幂等重放）、coords.js、format.js、router.js
├── components/      Toast、Modal / 二次确认 / 表单弹框、StateView（空 / 加载 / 报错）、Pager、StatusDot、APK 选择、批量安装、设备设置、预约
└── views/           login、devices/DeviceWall、remote/RemoteControl（Screen / panels / actions）、groupctl/GroupControl、jobs/JobList + JobEdit、reports/Report、settings/*
```

## 约定 / 假设

- 时间：服务端 RFC3339 UTC，页面按浏览器本地时区显示；界面只有中文；接口非 0 code 用 message 提示，英文堆栈不直接给用户看。
- 远程控制：进页面先复用自己已有的租约，没有就申请（purpose=manual）；页面开着每 60 秒续期；站内离开时释放本页申请的手工租约（预约生成的不释放）。
- 触控：点击 / 长按（≥500ms）/ 滑动按 canvas 里画面的实际显示区域（contain 留白扣掉）换算成 0~1 归一化坐标（4 位小数）。
- 自适应：每秒 ping 算 RTT、统计解码帧 / 收到帧；连续 2 秒丢帧率 >20% 或 RTT >300ms 依次降 高清→标清→流畅→快照（2 fps）；不支持 WebCodecs 直接快照并提示用新版 Chrome / Edge。
- 群控：离开页面 = 退出群控，释放所有群控租约；执行设置在开始群控时确定。
