# device-cloud · 群测平台服务端

一台 Mac 接 ≤30 台 Android 真机：自动发现、设备墙、单机远程投屏控制、独占租约和预约、APK 批量安装、群控、Appium 自动化任务（含 CI Webhook）、兼容性报告、全程审计。

- 接口契约：[docs/openapi.yaml](docs/openapi.yaml)（v1，锁定）；WS 消息与实现细节：[docs/ws-protocol.md](docs/ws-protocol.md)
- 技术栈：Go 1.26+（标准库路由）、coder/websocket、modernc.org/sqlite（WAL）+ goose、golang-jwt、robfig/cron、adb、scrcpy-server v3.3.3（`assets/scrcpy/`，Apache-2.0）、Appium 2（可选）

## 运行

```sh
deploy/check-env.sh                    # 环境自检
make build
DC_ADMIN_USER=admin DC_ADMIN_PASSWORD='至少8位' ./bin/hub   # 首次启动初始化 admin
open http://localhost:22555/api/v1/health
```

首个 admin 只在第一次启动时用环境变量初始化，不要写进 plist / 配置文件；`CHANGE_ME` 这类公开弱口令会被拒绝。

配置见 `deploy/config.example.yaml`（复制成 `config.yaml`），环境变量 `DC_*` 覆盖同名配置；常驻用 `deploy/com.device-cloud.hub.plist`（launchd）。macOS 的 Docker 不能透传 USB，Hub/Provider 直接跑在宿主机上。

单进程部署：Hub 内置一个本地 Provider，通过 `/ws/provider` 连回自己。多机时在别的机器跑 `bin/provider -hub ws(s)://hub:22555/ws/provider -token <provider_token>`（provider_token 见数据库 settings 表或配置）。远程 Provider 本期只支持发现 / 状态 / 截图 / shell 类操作，投屏、装包、文件传输需要内置 Provider（M3）。

## 开发

```sh
make vet test     # go vet + go test -race（不需要真机：internal/adb/adbtest 是假 adb）
```

目录：`cmd/hub`、`cmd/provider`、`internal/{api,auth,audit,device,lease,provider,stream,devops,apk,groupctl,scheduler,report,store,events,adb,config,errs}`、`migrations/`。

提交说明带需求编号，例如 `feat(lease): 预约调度 REQ-007`。
