// Command hub 群测平台主服务：API + WS + 调度 + 内置本地 Provider（单进程部署）。
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/VcStrong/device-cloud/internal/adb"
	"github.com/VcStrong/device-cloud/internal/api"
	"github.com/VcStrong/device-cloud/internal/config"
	"github.com/VcStrong/device-cloud/internal/provider"
	"github.com/VcStrong/device-cloud/internal/store"
)

func main() {
	cfgPath := flag.String("config", "config.yaml", "配置文件（可不存在）")
	debug := flag.Bool("debug", false, "调试日志")
	flag.Parse()
	level := slog.LevelInfo
	if *debug {
		level = slog.LevelDebug
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level})))

	cfg, err := config.Load(*cfgPath)
	if err != nil {
		fatal("读取配置失败", err)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		fatal("创建数据目录失败", err)
	}
	db, err := store.Open(cfg.Path("device-cloud.db"))
	if err != nil {
		fatal("打开数据库失败", err)
	}
	defer db.Close()

	adbc := adb.NewExec(cfg.ADBPath)
	srv, err := api.New(cfg, db, adbc)
	if err != nil {
		fatal("初始化失败", err)
	}
	var n int
	_ = db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n)
	if n == 0 {
		slog.Warn("还没有任何账号：请用环境变量 DC_ADMIN_USER / DC_ADMIN_PASSWORD 初始化首个 admin 后重启")
	}
	srv.Hub.MarkAllOffline()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	srv.Start(ctx)

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		fatal("监听失败", err)
	}
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	scheme := "ws"
	go func() {
		var err error
		if cfg.TLSCert != "" {
			err = hs.ServeTLS(ln, cfg.TLSCert, cfg.TLSKey)
		} else {
			err = hs.Serve(ln)
		}
		if err != nil && !errors.Is(err, http.ErrServerClosed) {
			fatal("HTTP 服务异常", err)
		}
	}()
	if cfg.TLSCert != "" {
		scheme = "wss"
	}
	slog.Info("device-cloud hub 已启动", "listen", ln.Addr().String(), "data", cfg.DataDir, "tz", cfg.Timezone)

	if cfg.EmbeddedProvider {
		port := ln.Addr().(*net.TCPAddr).Port
		url := fmt.Sprintf("%s://127.0.0.1:%d/ws/provider", scheme, port)
		localToken := srv.Hub.RegisterLocal(cfg.ProviderName, adbc)
		agent := provider.NewAgent(adbc, cfg.ProviderName, url, localToken)
		if scheme == "wss" {
			agent.HTTPClient = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}} //nolint:gosec // 本机回环
		}
		go agent.Run(ctx)
		slog.Info("内置 Provider 已启动", "name", cfg.ProviderName, "adb", cfg.ADBPath)
	} else {
		slog.Info("未启用内置 Provider；独立 Provider 用 provider token 连接 /ws/provider")
	}

	<-ctx.Done()
	slog.Info("正在停止…")
	srv.Shutdown(15 * time.Second)
	sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = hs.Shutdown(sctx)
}

func fatal(msg string, err error) {
	slog.Error(msg, "err", strings.TrimSpace(err.Error()))
	os.Exit(1)
}
