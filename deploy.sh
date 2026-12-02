#!/usr/bin/env bash
# 群测平台部署脚本（知识库「🚀 部署」识别到根目录 deploy.sh 后按「脚本」配方调用）。
# 本脚本在部署目录里运行（代码由知识库按本期分支提交 checkout 好），负责：
#   1) 构建服务端两个入口（cmd/hub、cmd/provider；仓库根没有 Go 文件）
#   2) 构建 Web 控制台（web/dist 不进 git，部署目录里现编）
#   3) 后台启动 Hub 并做健康检查
# 目标信息由知识库以 KB_DEPLOY_* 环境变量传入；首个 admin 用 DC_ADMIN_USER / DC_ADMIN_PASSWORD
# 在部署目标「环境变量」里配置（不写进脚本 / 提交 / 配置）。
set -euo pipefail
export PATH="$PATH:/usr/local/bin:/opt/homebrew/bin"

PORT="${KB_DEPLOY_PORT:-${PORT:-22555}}"
DIR="$PWD"

echo "▶ 构建服务端（cmd/hub、cmd/provider）"
mkdir -p .kbdeploy
go build -o .kbdeploy/hub ./cmd/hub
go build -o .kbdeploy/provider ./cmd/provider

echo "▶ 构建 Web 控制台"
(cd web && npm ci --no-audit --no-fund && npm run build)

# 停掉上一次起的进程，保证重复部署幂等
if [ -f .kbdeploy/pid ]; then
  old=$(cat .kbdeploy/pid)
  if kill -0 "$old" 2>/dev/null; then
    echo "停掉上一次的 hub（PID ${old}）"
    kill "$old" 2>/dev/null || true
    for _ in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$old" 2>/dev/null || break; sleep 1; done
    kill -KILL "$old" 2>/dev/null || true
  fi
  rm -f .kbdeploy/pid
fi

echo "▶ 后台启动 Hub（端口 ${PORT}）"
export DC_LISTEN=":$PORT"
export DC_WEB_DIST="$DIR/web/dist"
export DC_DATA_DIR="$DIR/data"
export DC_EMBEDDED_PROVIDER="${DC_EMBEDDED_PROVIDER:-true}"
mkdir -p "$DIR/data"
nohup ./.kbdeploy/hub > .kbdeploy/run.log 2>&1 < /dev/null &
echo $! > .kbdeploy/pid

echo "▶ 健康检查 /api/v1/health"
for _ in $(seq 1 30); do
  if curl -fsS -m 2 "http://127.0.0.1:$PORT/api/v1/health" >/dev/null 2>&1; then
    echo "✓ Hub 已启动：http://127.0.0.1:$PORT/（PID $(cat .kbdeploy/pid)）"
    exit 0
  fi
  if ! kill -0 "$(cat .kbdeploy/pid)" 2>/dev/null; then
    echo "✗ Hub 启动后退出，最后日志："
    tail -40 .kbdeploy/run.log
    exit 1
  fi
  sleep 1
done
echo "✗ 30 秒内健康检查没通过，最后日志："
tail -40 .kbdeploy/run.log
exit 1
