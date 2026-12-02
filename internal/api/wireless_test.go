package api

import (
	"strconv"
	"testing"

	"github.com/VcStrong/device-cloud/internal/adb/adbtest"
)

func TestWirelessEndpoints(t *testing.T) {
	e := newEnv(t)

	// 权限：member 不能管无线
	r := e.do("POST", "/api/v1/wireless/tokens", e.member, map[string]any{})
	e.fail(r, 403, 40301)

	// admin 生成令牌 + 二维码载荷（含平台地址）
	r = e.do("POST", "/api/v1/wireless/tokens", e.admin, map[string]any{"workspace": "lab"})
	e.ok(r)
	var created struct {
		ID        int64  `json:"id"`
		Token     string `json:"token"`
		QR        string `json:"qr"`
		EnrollURL string `json:"enrollUrl"`
	}
	r.into(t, &created)
	if created.Token == "" || created.QR == "" || created.EnrollURL == "" {
		t.Fatalf("bad create: %+v", created)
	}

	// 报名页（扫码后打开）能展示令牌
	r = e.req("GET", "/e/"+created.Token, "", nil, "", nil)
	if r.Status != 200 || !contains(string(r.Raw), "加入群测平台") {
		t.Fatalf("enroll page: %d %s", r.Status, string(r.Raw)[:120])
	}

	// 手机端控制程序上报注册（公开 + 一次性令牌）
	r = e.do("POST", "/api/v1/wireless/register", "", map[string]any{
		"token": created.Token, "serial": "S-WIFI-1", "model": "Pixel 7", "brand": "Google",
		"androidVersion": "14", "ip": "192.168.1.42", "port": 5555,
	})
	e.ok(r)

	// 一次性：第二次注册失败
	r = e.do("POST", "/api/v1/wireless/register", "", map[string]any{
		"token": created.Token, "serial": "S-WIFI-2", "ip": "192.168.1.43", "port": 5555,
	})
	if r.Status < 400 {
		t.Fatalf("one-time token reused: %d %s", r.Status, string(r.Raw))
	}

	// 记忆设备；工作空间沿用令牌里的 lab
	r = e.do("GET", "/api/v1/wireless/devices", e.admin, nil)
	e.ok(r)
	var list struct {
		Devices []struct {
			Addr      string `json:"addr"`
			Workspace string `json:"workspace"`
			Status    string `json:"status"`
		} `json:"devices"`
	}
	r.into(t, &list)
	if len(list.Devices) != 1 || list.Devices[0].Addr != "192.168.1.42:5555" || list.Devices[0].Workspace != "lab" {
		t.Fatalf("remembered devices: %+v", list.Devices)
	}

	// adb pair + connect（fake）
	r = e.do("POST", "/api/v1/wireless/pair", e.admin, map[string]any{
		"pairAddr": "192.168.1.42:7135", "code": "123456", "connectAddr": "192.168.1.42:5555",
	})
	e.ok(r)
	if !e.fake.Called("pair 192.168.1.42:7135 123456") {
		t.Fatalf("pair not called: %v", e.fake.Calls)
	}

	// USB → tcpip（fake 里 S1 已插入）
	e.fake.Plug(adbtest.Dev{Serial: "S-USB-1"})
	r = e.do("POST", "/api/v1/wireless/tcpip", e.admin, map[string]any{"serial": "S-USB-1", "port": 5555})
	e.ok(r)
	var tcp struct{ Addr string `json:"addr"` }
	r.into(t, &tcp)
	if tcp.Addr != "192.168.1.50:5555" {
		t.Fatalf("tcpip addr: %s", tcp.Addr)
	}

	// 令牌吊销 + 设备下线 / 删除
	r = e.do("DELETE", "/api/v1/wireless/tokens/1", e.admin, nil)
	e.ok(r)
	r = e.do("GET", "/api/v1/wireless/devices", e.admin, nil)
	e.ok(r)
	var after struct {
		Devices []struct {
			ID int64 `json:"id"`
		} `json:"devices"`
	}
	r.into(t, &after)
	id := after.Devices[0].ID
	r = e.do("POST", "/api/v1/wireless/devices/"+strconv.FormatInt(id, 10)+"/offline", e.admin, nil)
	e.ok(r)
	r = e.do("DELETE", "/api/v1/wireless/devices/"+strconv.FormatInt(id, 10), e.admin, nil)
	e.ok(r)
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
