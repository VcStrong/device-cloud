// Command provider 独立 Provider：接手机的机器上运行，通过 WSS 主动连 Hub（多机扩展用，REQ-019）。
package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/VcStrong/device-cloud/internal/adb"
	"github.com/VcStrong/device-cloud/internal/provider"
)

func main() {
	hub := flag.String("hub", envOr("DC_HUB_URL", "ws://127.0.0.1:22555/ws/provider"), "Hub 的 Provider WS 地址")
	token := flag.String("token", os.Getenv("DC_PROVIDER_TOKEN"), "Provider Token（Hub 的 provider_token）")
	name := flag.String("name", envOr("DC_PROVIDER_NAME", hostname()), "Provider 名称（唯一）")
	adbPath := flag.String("adb", envOr("DC_ADB", "adb"), "adb 可执行文件")
	flag.Parse()
	if *token == "" {
		slog.Error("缺少 -token / DC_PROVIDER_TOKEN")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a := provider.NewAgent(adb.NewExec(*adbPath), *name, *hub, *token)
	slog.Info("Provider 启动", "name", *name, "hub", *hub)
	a.Run(ctx)
}

func envOr(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func hostname() string {
	h, _ := os.Hostname()
	if h == "" {
		return "provider"
	}
	return h
}
