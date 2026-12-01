package provider

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/VcStrong/device-cloud/internal/adb/adbtest"
	"github.com/VcStrong/device-cloud/internal/audit"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/store"
)

type penv struct {
	db   *store.DB
	dev  *device.Service
	hub  *Hub
	fake *adbtest.Fake
	url  string
}

func newPenv(t *testing.T) *penv {
	db, err := store.Open(t.TempDir() + "/p.db")
	if err != nil {
		t.Fatal(err)
	}
	bus := events.NewBus()
	au := audit.New(db, 0)
	dev := device.New(db, bus, au, 30)
	hub := NewHub(db, dev, bus, au, "remote-token")
	ts := httptest.NewServer(httpHandler(hub))
	t.Cleanup(func() { ts.Close(); db.Close() })
	f := adbtest.New()
	f.Plug(adbtest.Dev{Serial: "P1", Brand: "Google", Model: "Pixel"})
	return &penv{db: db, dev: dev, hub: hub, fake: f, url: "ws" + strings.TrimPrefix(ts.URL, "http") + "/ws/provider"}
}

func (p *penv) status(t *testing.T) string {
	var st string
	_ = p.db.QueryRow(`SELECT status FROM devices WHERE serial='P1'`).Scan(&st)
	return st
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("超时：%s", what)
}

// REQ-019：adb server 挂了自动重启并重新发现；Provider 断开设备标离线
func TestAgentAdbRestartAndDisconnect(t *testing.T) {
	p := newPenv(t)
	tok := p.hub.RegisterLocal("local", p.fake)
	ctx, cancel := context.WithCancel(context.Background())
	a := NewAgent(p.fake, "local", p.url, tok)
	go a.Run(ctx)
	waitUntil(t, "上线", func() bool { return p.status(t) == "idle" })

	p.fake.KillServer()
	waitUntil(t, "自动 start-server", func() bool { return p.fake.ServerStarts() >= 1 })
	p.fake.Plug(adbtest.Dev{Serial: "P2", Brand: "Google", Model: "Pixel 2"})
	waitUntil(t, "重新发现新设备", func() bool {
		var n int
		_ = p.db.QueryRow(`SELECT COUNT(*) FROM devices WHERE serial='P2' AND conn_state='online'`).Scan(&n)
		return n == 1
	})

	cancel()
	waitUntil(t, "Provider 断开 → 离线", func() bool { return p.status(t) == "offline" })
}

// REQ-003：心跳失败判离线后，设备恢复响应要自动回来（adb 一直报 device）
func TestAgentHeartbeatRecover(t *testing.T) {
	old := [2]time.Duration{CheckIdle, PowerIdle}
	CheckIdle, PowerIdle = 100*time.Millisecond, time.Hour
	defer func() { CheckIdle, PowerIdle = old[0], old[1] }()
	p := newPenv(t)
	tok := p.hub.RegisterLocal("local", p.fake)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go NewAgent(p.fake, "local", p.url, tok).Run(ctx)
	waitUntil(t, "上线", func() bool { return p.status(t) == "idle" })
	p.fake.SetFailShell("echo ok")
	waitUntil(t, "心跳失败判离线", func() bool { return p.status(t) == "offline" })
	p.fake.SetFailShell("")
	waitUntil(t, "恢复后回到空闲", func() bool { return p.status(t) == "idle" })
}

// REQ-019：远程 Provider 同名也不能拿到本机 adb
func TestRemoteProviderSameNameIsNotLocal(t *testing.T) {
	p := newPenv(t)
	p.hub.RegisterLocal("local", p.fake)
	other := adbtest.New()
	other.Plug(adbtest.Dev{Serial: "R1", Brand: "X", Model: "Y"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go NewAgent(other, "local", p.url, "remote-token").Run(ctx)
	var id int64
	waitUntil(t, "远程设备上线", func() bool {
		_ = p.db.QueryRow(`SELECT id FROM devices WHERE serial='R1' AND conn_state='online'`).Scan(&id)
		return id > 0
	})
	tg, err := p.dev.Target(id)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := tg.Client.(*remoteClient); !ok {
		t.Fatalf("同名远程 Provider 不应被当成本机 adb：%T", tg.Client)
	}
}
