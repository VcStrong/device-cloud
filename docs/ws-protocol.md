# WebSocket 与实现约定（对 docs/openapi.yaml 的补充说明，不改契约）

所有 WS 用 `?token=<JWT 或 API Token>` 鉴权。关闭码：

| 关闭码 | 含义 | 客户端建议 |
|---|---|---|
| 4401 | token 无效 / 过期 | 跳登录页 |
| 4403 | 没有租约 / 租约不是你的 / 租约已释放（reason 里带中文原因，如「已被管理员释放」「租约已过期」） | 提示先申请设备，不重连 |
| 4409 | 设备离线 / 不可用 | 保持最后一帧，指数退避重连（1s→30s） |

## /ws/devices/{id}/video?token=&leaseId=&mode=live|snapshot&fps=1|2&quality=high|medium|low（REQ-008）

- 服务端文本消息：
  - `{type:"codec", codec:"h264", format:"annexb", width, height, orientation, deviceName, quality}`：首条；旋转或切画质后会再发。
  - `{type:"mode", mode:"live"|"snapshot", fps?, reason?}`：当前模式；第 7 路实时投屏打开时，最早那一路收到 `mode=snapshot` + reason。scrcpy 启动失败也会自动退到快照模式。
  - `{type:"rotation", width, height, orientation}`：手机旋转。
  - `{type:"offline", reason}`：设备断开（随后 4409 关闭）。
  - `{type:"pong", t}`：回应客户端 ping（用来算 RTT）。
- 服务端二进制消息：
  - live：一条消息 = 一个 H.264 包（Annex-B，带 00 00 00 01 起始码）。SPS/PPS 单独一条（NAL 7/8），关键帧 NAL 5。新连上会先收到 SPS/PPS + 最近一个 GOP，可立即解码。客户端处理不过来时服务端丢帧直到下一个关键帧。
  - snapshot：一条消息 = 一张 JPEG（宽 720）。
- 客户端文本消息：`{type:"ping", t}`、`{type:"mode", mode:"snapshot"|"live", fps}`、`{type:"quality", quality:"high"|"medium"|"low"}`（降码率 / 帧率 / 分辨率，服务端重启编码会话）。

## /ws/devices/{id}/control?token=&leaseId=（REQ-009）

- 连上后服务端发 `{type:"ready"}`；scrcpy 不可用时发 `{type:"mode", mode:"adb", reason}`（退到 adb input，不支持中文）。
- 客户端：`{seq, idem, type, ...}`，服务端按收到顺序执行并回 `{ack:seq, ok, error?, dup?}`；同一 `idem` 重放只回缓存的 ACK（`dup:true`），不重复执行。
- 坐标：默认 0~1 归一化（相对当前画面）；或者带 `w`/`h`（客户端画面像素尺寸）传像素坐标。
- type：
  - `tap {x,y}`、`longPress {x,y,durationMs=800}`、`swipe {x,y,x2,y2,durationMs=300}`
  - `touch {action:"down"|"move"|"up", x, y}`（自己拼手势）
  - `key {key:"back"|"home"|"recents"|"power"|"volumeUp"|"volumeDown"|"enter"|"delete"|..., action?:"down"|"up"}` 或 `keycode`
  - `text {text}`：ASCII 直接注入；中文等 Unicode 走剪贴板粘贴
  - `clipboard {text, paste?}`：本机 → 手机；`getClipboard`：手机 → 本机，服务端推 `{type:"clipboard", text}`（手机剪贴板变化也会推）
  - `rotate`、`screen {on}`、`backOrScreenOn`

## /ws/devices/{id}/logcat?token=&level=V|D|I|W|E|F&q=（REQ-011）

- 服务端文本消息：一条或多条 `logcat -v threadtime` 行，以 `\n` 分隔（约 100ms 一批）。
- 客户端：`{type:"filter", level, q}` 立即改过滤；`{type:"pause"}` / `{type:"resume"}`。

## /ws/events?token=

`{type, data, at}`。type：`hello`、`ping`、`device.status`（data=Device）、`alert`（`{level, kind, deviceId?, message}`，kind=device.offline/device.online/device.unauthorized/provider.offline）、`lease.acquired`、`lease.renewed`、`lease.released`（`{lease, reason, message}`）、`lease.revoked`（只发给原占用人，message 如「已被管理员释放」）、`reservation.created/started/waiting/canceled/expired/updated`、`batch.progress`/`batch.done`、`group.step`/`group.execution_done`/`group.device_kicked`/`group.ended`、`recording.started`/`recording.stopped`（掉线 / 10 分钟自动停止时带 artifact）、`run.progress`、`group.changed`（分组增删改）、`provider.online`。

## /ws/group-sessions/{id}?token=（REQ-013）

- 客户端：`{seq, action: Step}`（Step 同 openapi；默认样机也执行，`action.excludeMaster:true` 时只发给其他台）。
- 服务端：每台 `{seq, deviceId, status:"ok"|"failed"|"timeout", message}`，最后 `{seq, done:true, elapsedMs, devices}`。会话结束或不是你的会话：4403。

## REST 补充

- `POST /devices/{id}/recordings`：start 返回 `{recording:true, startedAt, maxSeconds}`；stop 返回 `{recording:false, artifact}`（已自动停止的返回最后一次的 artifact）。
- `POST /devices/{id}/apps`：multipart（或 JSON，install 时用 apkId）；上传的 APK 同时进 APK 库。
- `GET /devices/{id}/files?path=`：返回 `{path, items:[{name,path,dir,size,mtime}]}`；`download=true` 返回文件流。
- `GET /artifacts/{id}?inline=1` 内联展示（图片预览）；默认 attachment。
- `GET /leases`：默认只返回有效租约，`all=true` 带历史。
- 批量申请租约 `mode=all` 失败时返回 409，`data` 里同样带 `{granted:[], rejected:[...]}`。

## 第 1 轮审查后的行为补充

- 所有 WS 建立后会定期复查：登录态（Token 被删 / JWT 过期 / 用户被删 → 4401，events / logcat 每 30 秒，视频 / 控制每 2 秒）；视频 / 控制还复查租约（失效 → 4403），控制通道每条指令执行前都校验租约。
- 群控租约和单机一样默认 30 分钟：同步 WS 连着或编排执行中，服务端每 60 秒自动续期；页面关掉不续，到期释放，所有群控租约都没了会话自动结束。也可以用 `POST /leases/{id}` 续（会话详情 `devices[].leaseId`）。
- 续期 / 新租约的到期时间不会越过别人下一个预约的开始时间（REQ-007）。
- 预约生成的租约 15 分钟内没打开设备才自动取消，从租约生成时开始算。
- `POST /hooks/ci` 只接受 API Token 或 admin 登录态；member 的 JWT 按「Token 不对」返回 401/40101（契约只有 401 / 404）。apkUrl / callbackUrl 有 SSRF 防护（见 deploy/config.example.yaml `outbound_allow_private`），下载失败原因只给分类（地址不允许访问 / 对方返回 HTTP xxx / 超时 / 无法连接）。
- 同一任务只有 cron 触发的 Run 要等上一次跑完；手动 / CI 触发不互相阻塞。指定设备离线超过 60 秒、或排队超过 `run_queue_timeout`（默认 2 小时）的任务项标 blocked，Run 正常结束。
- 录屏 stop 只返回本租约内的录屏，不会返回上一个占用人的。
- 内置 Provider 用进程启动时随机生成的专用 token 连 `/ws/provider`；远程 Provider 用 provider_token，同名也不会被当成本机。

## 第 2 轮审查后的行为补充

- 群控同步 WS 每 30 秒复查登录态，失效以 4401 关闭（不再广播、不再续期）。
- logcat WS 只有这台设备当前租约的持有人（或 admin 账号）能连，没有租约以 4403 关闭；租约释放后 2 秒内断开。
- API Token 一律按 member 权限：能调 `/hooks/ci`、查设备 / Run、触发已有任务；不能管理用户 / Token、不能跑 Shell、不能建 / 改 / 删任务。
- 群控里被踢出的设备：编排执行截完最后一张图后释放租约；同步模式踢出即释放；不再续期。
- 续期只截「延长的部分」到别人下一个预约的开始时间，不会比原到期时间更早；原租约本来就越过预约的，按预约开始时「通知双方、到期后不再续期、转给预约人」处理。
- cron：同一任务最多一个在跑 + 一个排队，再到点的那次合并跳过（审计 `job.cron_skip`）；排队中的 cron Run 排队超时从「轮到它可以调度」时开始算。
- 带 apkUrl 的 Run 下载中途平台重启：重启后重新下载再执行。
