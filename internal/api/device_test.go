package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/VcStrong/device-cloud/internal/adb/adbtest"
	"github.com/VcStrong/device-cloud/internal/errs"
)

type devJSON struct {
	ID             int64    `json:"id"`
	Serial         string   `json:"serial"`
	AdbSerial      string   `json:"adbSerial"`
	Alias          string   `json:"alias"`
	Brand          string   `json:"brand"`
	Model          string   `json:"model"`
	AndroidVersion string   `json:"androidVersion"`
	SDK            int      `json:"sdk"`
	Width          int      `json:"width"`
	Battery        int      `json:"battery"`
	Charging       bool     `json:"charging"`
	Network        string   `json:"network"`
	Status         string   `json:"status"`
	StatusText     string   `json:"statusText"`
	Tags           []string `json:"tags"`
	GroupIDs       []int64  `json:"groupIds"`
	Lease          *struct {
		Holder  string `json:"holder"`
		Purpose string `json:"purpose"`
	} `json:"lease"`
}

func (e *env) getDev(id int64) devJSON {
	e.t.Helper()
	r := e.do("GET", fmt.Sprintf("/api/v1/devices/%d", id), e.admin, nil)
	e.ok(r)
	var d devJSON
	r.into(e.t, &d)
	return d
}

// REQ-002 / REQ-003 / REQ-019 设备发现、状态机、Provider
func TestDiscoveryAndStatus(t *testing.T) {
	e := newEnv(t)
	d1 := e.deviceID("S1")

	t.Run("信息字段齐全", func(t *testing.T) {
		d := e.getDev(d1)
		if d.Brand != "Xiaomi" || d.Model != "MI 9" || d.AndroidVersion != "11" || d.SDK != 30 || d.Width != 1080 || d.Battery != 88 || !d.Charging || d.Network != "wifi" || d.Status != "idle" {
			t.Fatalf("%+v", d)
		}
	})
	t.Run("未授权设备：待授权且不可租用", func(t *testing.T) {
		e.fake.Plug(adbtest.Dev{Serial: "S3", State: "unauthorized"})
		e.waitFor("S3 出现", func() bool {
			var n int
			_ = e.srv.DB.QueryRow(`SELECT COUNT(*) FROM devices WHERE serial='S3' AND status='unauthorized'`).Scan(&n)
			return n == 1
		})
		d := e.getDev(e.deviceID("S3"))
		if !strings.Contains(d.StatusText, "待授权") {
			t.Fatal(d.StatusText)
		}
		r := e.do("POST", "/api/v1/leases", e.member, map[string]any{"deviceIds": []int64{d.ID}, "purpose": "manual"})
		e.fail(r, 409, errs.CodeUnavailable)
		// 授权后变空闲，记录不重复
		e.fake.Plug(adbtest.Dev{Serial: "S3", Brand: "OPPO", Model: "Find"})
		e.waitFor("S3 空闲", func() bool { return e.getDev(d.ID).Status == "idle" })
	})
	t.Run("拔线后离线并告警、写审计；60 秒内回来租约还在", func(t *testing.T) {
		ws, err := e.ws("/ws/events?token=" + e.admin)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		lid := e.lease(e.member, d1)
		e.fake.Unplug("S1")
		readJSON(t, ws, func(m map[string]any) bool {
			d, _ := m["data"].(map[string]any)
			return m["type"] == "alert" && d["kind"] == "device.offline"
		})
		e.waitFor("S1 离线", func() bool { return e.getDev(d1).Status == "offline" })
		if !e.auditHas("device.offline", "S1") {
			t.Fatal("离线应写审计")
		}
		e.fake.Plug(adbtest.Dev{Serial: "S1", Brand: "Xiaomi", Model: "MI 9", SDK: 30, Rel: "11"})
		e.waitFor("S1 回来", func() bool { return e.getDev(d1).Status == "leased" })
		r := e.do("GET", fmt.Sprintf("/api/v1/leases?deviceId=%d", d1), e.member, nil)
		if !strings.Contains(string(r.Data), fmt.Sprintf(`"id":%d`, lid)) {
			t.Fatal("宽限期内租约应保留")
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", lid), e.member, nil))
	})
	t.Run("掉线超过宽限期释放租约", func(t *testing.T) {
		lid := e.lease(e.member, d1)
		e.fake.Unplug("S1")
		e.waitFor("S1 离线", func() bool { return e.getDev(d1).Status == "offline" })
		_, _ = e.srv.DB.Exec(`UPDATE devices SET offline_since='2000-01-01T00:00:00.000Z' WHERE id=?`, d1)
		e.waitFor("租约释放", func() bool {
			l, _ := e.srv.Leases.Get(lid)
			return l != nil && !l.Active() && l.ReleaseReason == "device_offline"
		})
		e.fake.Plug(adbtest.Dev{Serial: "S1", Brand: "Xiaomi", Model: "MI 9", SDK: 30, Rel: "11"})
		e.waitFor("S1 空闲", func() bool { return e.getDev(d1).Status == "idle" })
	})
	t.Run("USB 切到 Wi-Fi：同一条记录", func(t *testing.T) {
		e.ok(e.do("PATCH", fmt.Sprintf("/api/v1/devices/%d", d1), e.admin, map[string]any{"alias": "机柜A-1"}))
		e.fake.Plug(adbtest.Dev{Serial: "192.168.1.9:5555", SerialNo: "S1", Brand: "Xiaomi", Model: "MI 9", SDK: 30, Rel: "11"})
		time.Sleep(300 * time.Millisecond)
		e.fake.Unplug("S1")
		e.waitFor("走 Wi-Fi", func() bool { return e.getDev(d1).AdbSerial == "192.168.1.9:5555" })
		d := e.getDev(d1)
		if d.Alias != "机柜A-1" || d.Status != "idle" {
			t.Fatalf("%+v", d)
		}
		var n int
		_ = e.srv.DB.QueryRow(`SELECT COUNT(*) FROM devices WHERE serial='S1'`).Scan(&n)
		if n != 1 {
			t.Fatal("记录不应重复")
		}
	})
	t.Run("Provider 重启后重新注册，设备不重复", func(t *testing.T) {
		e.agent()
		e.waitFor("provider 断开 → 设备离线", func() bool { return e.getDev(d1).Status == "offline" })
		e.startAgent()
		e.waitFor("设备回来", func() bool { return e.getDev(d1).Status == "idle" })
		var n, p int
		_ = e.srv.DB.QueryRow(`SELECT COUNT(*) FROM devices`).Scan(&n)
		_ = e.srv.DB.QueryRow(`SELECT COUNT(*) FROM providers`).Scan(&p)
		if n != 3 || p != 1 {
			t.Fatalf("devices=%d providers=%d", n, p)
		}
	})
	t.Run("Provider token 错误 401", func(t *testing.T) {
		r := e.req("GET", "/ws/provider", "", nil, "", map[string]string{"Authorization": "Bearer wrong"})
		if r.Status != 401 {
			t.Fatal(r.Status)
		}
	})
}

// REQ-004 / REQ-005 设备墙、分组、标签、别名、维护
func TestDevicesAndGroups(t *testing.T) {
	e := newEnv(t)
	d1, d2 := e.deviceID("S1"), e.deviceID("S2")

	t.Run("列表筛选与搜索", func(t *testing.T) {
		cases := map[string]int{
			"":                   2,
			"?brand=xiaomi":      1,
			"?androidVersion=12": 1,
			"?status=idle":       2,
			"?status=offline":    0,
			"?q=WLZ":             1,
			"?q=S1":              1,
			"?page=2&pageSize=1": 1,
		}
		for q, want := range cases {
			r := e.do("GET", "/api/v1/devices"+q, e.member, nil)
			e.ok(r)
			var p struct {
				Items []devJSON
				Total int
			}
			r.into(t, &p)
			if len(p.Items) != want {
				t.Fatalf("%s: got %d", q, len(p.Items))
			}
		}
		e.fail(e.do("GET", "/api/v1/devices?status=bad", e.member, nil), 400, errs.CodeBadRequest)
		e.fail(e.do("GET", "/api/v1/devices", "", nil), 401, errs.CodeUnauthorized)
	})
	t.Run("详情 404", func(t *testing.T) {
		e.fail(e.do("GET", "/api/v1/devices/999", e.member, nil), 404, errs.CodeNotFound)
		e.fail(e.do("GET", "/api/v1/devices/abc", e.member, nil), 400, errs.CodeBadRequest)
	})
	var gid int64
	t.Run("分组增删改，删分组不删设备", func(t *testing.T) {
		r := e.do("POST", "/api/v1/groups", e.member, map[string]any{"name": "机柜A"})
		e.ok(r)
		gid = int64(r.m()["id"].(float64))
		e.fail(e.do("POST", "/api/v1/groups", e.member, map[string]any{"name": "机柜A"}), 409, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/groups", e.member, map[string]any{"name": ""}), 400, errs.CodeBadRequest)
		e.ok(e.do("PUT", fmt.Sprintf("/api/v1/groups/%d", gid), e.member, map[string]any{"name": "机柜B"}))
		e.fail(e.do("PUT", "/api/v1/groups/999", e.member, map[string]any{"name": "x"}), 404, errs.CodeNotFound)
		e.ok(e.do("PATCH", fmt.Sprintf("/api/v1/devices/%d", d1), e.member, map[string]any{"alias": "一号机", "tags": []string{"5G", "折叠屏", "5G"}, "groupIds": []int64{gid}}))
		d := e.getDev(d1)
		if d.Alias != "一号机" || len(d.Tags) != 2 || len(d.GroupIDs) != 1 {
			t.Fatalf("%+v", d)
		}
		r = e.do("GET", "/api/v1/groups", e.member, nil)
		e.ok(r)
		if !strings.Contains(string(r.Data), `"deviceCount":1`) || !strings.Contains(string(r.Data), "机柜B") {
			t.Fatal(string(r.Data))
		}
		r = e.do("GET", fmt.Sprintf("/api/v1/devices?groupId=%d", gid), e.member, nil)
		if r.m()["total"].(float64) != 1 {
			t.Fatal(string(r.Data))
		}
		r = e.do("GET", "/api/v1/devices?tag=5G", e.member, nil)
		if r.m()["total"].(float64) != 1 {
			t.Fatal(string(r.Data))
		}
		r = e.do("GET", "/api/v1/devices?q=一号", e.member, nil)
		if r.m()["total"].(float64) != 1 {
			t.Fatal(string(r.Data))
		}
		e.fail(e.do("PATCH", fmt.Sprintf("/api/v1/devices/%d", d1), e.member, map[string]any{"groupIds": []int64{999}}), 400, errs.CodeBadRequest)
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/groups/%d", gid), e.member, nil))
		e.fail(e.do("DELETE", fmt.Sprintf("/api/v1/groups/%d", gid), e.member, nil), 404, errs.CodeNotFound)
		if len(e.getDev(d1).GroupIDs) != 0 {
			t.Fatal("删分组后成员关系应清掉")
		}
	})
	t.Run("维护：只有 admin；维护中不可租", func(t *testing.T) {
		e.fail(e.do("PATCH", fmt.Sprintf("/api/v1/devices/%d", d2), e.member, map[string]any{"maintenance": true}), 403, errs.CodeForbidden)
		e.ok(e.do("PATCH", fmt.Sprintf("/api/v1/devices/%d", d2), e.admin, map[string]any{"maintenance": true}))
		d := e.getDev(d2)
		if d.Status != "maintenance" || d.StatusText != "维护" {
			t.Fatalf("%+v", d)
		}
		e.fail(e.do("POST", "/api/v1/leases", e.member, map[string]any{"deviceIds": []int64{d2}, "purpose": "manual"}), 409, errs.CodeUnavailable)
		if !e.auditHas("device.maintenance", "maintenance") {
			t.Fatal("维护设置应写审计")
		}
		e.ok(e.do("PATCH", fmt.Sprintf("/api/v1/devices/%d", d2), e.admin, map[string]any{"maintenance": false}))
		e.fail(e.do("PATCH", "/api/v1/devices/999", e.admin, map[string]any{"alias": "x"}), 404, errs.CodeNotFound)
	})
	t.Run("快照 JPEG（5 秒缓存）", func(t *testing.T) {
		r := e.do("GET", fmt.Sprintf("/api/v1/devices/%d/snapshot?w=64", d1), e.member, nil)
		if r.Status != 200 || r.Header.Get("Content-Type") != "image/jpeg" || len(r.Raw) < 100 {
			t.Fatalf("%d %s", r.Status, r.Header.Get("Content-Type"))
		}
		n := 0
		for _, c := range e.fake.Calls {
			if strings.Contains(c, "screencap") {
				n++
			}
		}
		e.do("GET", fmt.Sprintf("/api/v1/devices/%d/snapshot?w=64", d1), e.member, nil)
		m := 0
		for _, c := range e.fake.Calls {
			if strings.Contains(c, "screencap") {
				m++
			}
		}
		if m != n {
			t.Fatal("5 秒内应走缓存")
		}
		e.fail(e.do("GET", "/api/v1/devices/999/snapshot", e.member, nil), 404, errs.CodeNotFound)
		e.fake.Unplug("S2")
		e.waitFor("S2 离线", func() bool { return e.getDev(d2).Status == "offline" })
		e.fail(e.do("GET", fmt.Sprintf("/api/v1/devices/%d/snapshot", d2), e.member, nil), 409, errs.CodeUnavailable)
	})
	_ = context.Background
}
