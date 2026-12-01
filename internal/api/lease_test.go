package api

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/VcStrong/device-cloud/internal/errs"
)

// REQ-006 租约
func TestLeases(t *testing.T) {
	e := newEnv(t)
	d1, d2 := e.deviceID("S1"), e.deviceID("S2")

	t.Run("并发申请同一台只有一个成功，另一个 409/40901", func(t *testing.T) {
		var wg sync.WaitGroup
		res := make([]*resp, 2)
		for i, tok := range []string{e.admin, e.member} {
			wg.Add(1)
			go func(i int, tok string) {
				defer wg.Done()
				res[i] = e.do("POST", "/api/v1/leases", tok, map[string]any{"deviceIds": []int64{d1}, "purpose": "manual"})
			}(i, tok)
		}
		wg.Wait()
		okN := 0
		for _, r := range res {
			if r.Code == 0 {
				okN++
			} else {
				e.fail(r, 409, errs.CodeLeaseConflict)
				if !strings.Contains(r.Msg, "设备正被") || !strings.Contains(r.Msg, "（远程控制）") {
					t.Fatal(r.Msg)
				}
			}
		}
		if okN != 1 {
			t.Fatalf("ok=%d", okN)
		}
		for _, l := range e.srv.Leases.ActiveListForTest() {
			e.srv.Leases.ReleaseSystem(l, "done")
		}
	})
	t.Run("批量 all：有一台失败则全部不成功；partial：能拿的先拿", func(t *testing.T) {
		l1 := e.lease(e.admin, d1)
		r := e.do("POST", "/api/v1/leases", e.member, map[string]any{"deviceIds": []int64{d2, d1}, "purpose": "group", "mode": "all"})
		e.fail(r, 409, errs.CodeLeaseConflict)
		if st := e.getDev(d2).Status; st != "idle" {
			t.Fatal("all 模式失败要回滚：", st)
		}
		r = e.do("POST", "/api/v1/leases", e.member, map[string]any{"deviceIds": []int64{d2, d1}, "purpose": "group", "mode": "partial"})
		e.ok(r)
		var res struct {
			Granted  []struct{ ID, DeviceID int64 }
			Rejected []struct {
				DeviceID int64
				Code     int
				Message  string
			}
		}
		r.into(t, &res)
		if len(res.Granted) != 1 || res.Granted[0].DeviceID != d2 || len(res.Rejected) != 1 || res.Rejected[0].Code != errs.CodeLeaseConflict {
			t.Fatalf("%+v", res)
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", res.Granted[0].ID), e.member, nil))
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", l1), e.admin, nil))
	})
	t.Run("参数错误", func(t *testing.T) {
		e.fail(e.do("POST", "/api/v1/leases", e.member, map[string]any{"deviceIds": []int64{}, "purpose": "manual"}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/leases", e.member, map[string]any{"deviceIds": []int64{d1}, "purpose": "job"}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/leases", e.member, map[string]any{"deviceIds": []int64{d1}, "purpose": "manual", "ttlSeconds": 99999}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/leases", e.member, map[string]any{"deviceIds": []int64{999}, "purpose": "manual"}), 404, errs.CodeNotFound)
	})
	t.Run("续期 / 列表 / 释放", func(t *testing.T) {
		lid := e.lease(e.member, d1)
		r := e.do("POST", fmt.Sprintf("/api/v1/leases/%d", lid), e.member, map[string]any{"ttlSeconds": 3600})
		e.ok(r)
		exp, _ := time.Parse(time.RFC3339, r.m()["expiresAt"].(string))
		if time.Until(exp) < 55*time.Minute {
			t.Fatal(exp)
		}
		e.ok(e.do("POST", fmt.Sprintf("/api/v1/leases/%d", lid), e.member, nil))
		e.fail(e.do("POST", fmt.Sprintf("/api/v1/leases/%d", lid), e.admin, nil), 403, errs.CodeForbidden)
		e.fail(e.do("POST", "/api/v1/leases/999", e.member, nil), 404, errs.CodeNotFound)
		r = e.do("GET", "/api/v1/leases", e.member, nil)
		e.ok(r)
		if !strings.Contains(string(r.Data), fmt.Sprintf(`"id":%d`, lid)) {
			t.Fatal(string(r.Data))
		}
		r = e.do("GET", "/api/v1/leases", e.admin, nil) // mine 默认 true
		if strings.Contains(string(r.Data), fmt.Sprintf(`"id":%d`, lid)) {
			t.Fatal("mine=true 不应看到别人的")
		}
		r = e.do("GET", "/api/v1/leases?mine=false", e.admin, nil)
		if !strings.Contains(string(r.Data), fmt.Sprintf(`"id":%d`, lid)) {
			t.Fatal(string(r.Data))
		}
		// 设备卡片显示占用人
		d := e.getDev(d1)
		if d.Lease == nil || d.Lease.Holder != "alice" || d.Status != "leased" {
			t.Fatalf("%+v", d)
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", lid), e.member, nil))
		e.waitFor("回到空闲", func() bool { return e.getDev(d1).Status == "idle" })
		e.fail(e.do("POST", fmt.Sprintf("/api/v1/leases/%d", lid), e.member, nil), 409, errs.CodeLeaseConflict)
	})
	t.Run("非本人只能 admin 强制释放，原占用人收到通知并写审计", func(t *testing.T) {
		lid := e.lease(e.member, d1)
		ws, err := e.ws("/ws/events?token=" + e.member)
		if err != nil {
			t.Fatal(err)
		}
		defer ws.CloseNow()
		e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": "carol", "password": "carol12345", "role": "member"})
		carol := e.login("carol", "carol12345")
		e.fail(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", lid), carol, nil), 403, errs.CodeForbidden)
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", lid), e.admin, nil))
		m := readJSON(t, ws, func(m map[string]any) bool { return m["type"] == "lease.revoked" })
		if m["data"].(map[string]any)["message"] != "已被管理员释放" {
			t.Fatal(m)
		}
		if !e.auditHas("lease.force_release", fmt.Sprintf("leaseId=%d", lid)) {
			t.Fatal("强制释放应写审计")
		}
	})
	t.Run("过期自动释放（5 秒内）", func(t *testing.T) {
		r := e.do("POST", "/api/v1/leases", e.member, map[string]any{"deviceIds": []int64{d1}, "purpose": "manual", "ttlSeconds": 1})
		e.ok(r)
		start := time.Now()
		e.waitFor("过期", func() bool { return e.getDev(d1).Status == "idle" })
		if time.Since(start) > 5*time.Second {
			t.Fatal("超过 5 秒")
		}
	})
}

// REQ-007 预约
func TestReservations(t *testing.T) {
	e := newEnv(t)
	d1, d2 := e.deviceID("S1"), e.deviceID("S2")
	at := func(d time.Duration) string { return time.Now().Add(d).UTC().Format(time.RFC3339) }

	var rid int64
	t.Run("新建 / 重叠 409/40903 / 参数校验", func(t *testing.T) {
		r := e.do("POST", "/api/v1/reservations", e.member, map[string]any{"deviceId": d1, "startAt": at(time.Hour), "endAt": at(2 * time.Hour)})
		e.ok(r)
		rid = int64(r.m()["id"].(float64))
		e.fail(e.do("POST", "/api/v1/reservations", e.admin, map[string]any{"deviceId": d1, "startAt": at(90 * time.Minute), "endAt": at(3 * time.Hour)}), 409, errs.CodeReserved)
		e.fail(e.do("POST", "/api/v1/reservations", e.admin, map[string]any{"deviceId": d1, "startAt": at(3 * time.Hour), "endAt": at(3*time.Hour + 10*time.Minute)}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/reservations", e.admin, map[string]any{"deviceId": d1, "startAt": at(3 * time.Hour), "endAt": at(12 * time.Hour)}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/reservations", e.admin, map[string]any{"deviceId": d1, "startAt": at(8 * 24 * time.Hour), "endAt": at(8*24*time.Hour + time.Hour)}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/reservations", e.admin, map[string]any{"deviceId": 999, "startAt": at(time.Hour), "endAt": at(2 * time.Hour)}), 404, errs.CodeNotFound)
		e.fail(e.do("POST", "/api/v1/reservations", e.admin, map[string]any{"deviceId": d1}), 400, errs.CodeBadRequest)
	})
	t.Run("列表与时间窗", func(t *testing.T) {
		r := e.do("GET", fmt.Sprintf("/api/v1/reservations?deviceId=%d&from=%s&to=%s", d1, at(0), at(5*time.Hour)), e.member, nil)
		e.ok(r)
		if !strings.Contains(string(r.Data), fmt.Sprintf(`"id":%d`, rid)) {
			t.Fatal(string(r.Data))
		}
		r = e.do("GET", fmt.Sprintf("/api/v1/reservations?from=%s", at(10*time.Hour)), e.member, nil)
		if strings.Contains(string(r.Data), fmt.Sprintf(`"id":%d`, rid)) {
			t.Fatal("时间窗外不应返回")
		}
	})
	t.Run("取消：本人或 admin", func(t *testing.T) {
		e.fail(e.do("DELETE", "/api/v1/reservations/999", e.member, nil), 404, errs.CodeNotFound)
		e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": "dan", "password": "dan123456", "role": "member"})
		dan := e.login("dan", "dan123456")
		e.fail(e.do("DELETE", fmt.Sprintf("/api/v1/reservations/%d", rid), dan, nil), 403, errs.CodeForbidden)
		r := e.do("DELETE", fmt.Sprintf("/api/v1/reservations/%d", rid), e.member, nil)
		e.ok(r)
		if r.m()["status"] != "canceled" {
			t.Fatal(string(r.Data))
		}
	})
	t.Run("开始前 5 分钟内别人不能新租", func(t *testing.T) {
		r := e.do("POST", "/api/v1/reservations", e.member, map[string]any{"deviceId": d2, "startAt": at(3 * time.Minute), "endAt": at(30 * time.Minute)})
		e.ok(r)
		e.fail(e.do("POST", "/api/v1/leases", e.admin, map[string]any{"deviceIds": []int64{d2}, "purpose": "manual"}), 409, errs.CodeReserved)
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/reservations/%v", r.m()["id"]), e.member, nil))
	})
	t.Run("到点自动生成租约并通知；被占时通知双方、原租约不再续期", func(t *testing.T) {
		ws, _ := e.ws("/ws/events?token=" + e.member)
		defer ws.CloseNow()
		adminLease := e.lease(e.admin, d1)
		r := e.do("POST", "/api/v1/reservations", e.member, map[string]any{"deviceId": d1, "startAt": at(0), "endAt": at(30 * time.Minute)})
		e.ok(r)
		readJSON(t, ws, func(m map[string]any) bool { return m["type"] == "reservation.waiting" })
		e.fail(e.do("POST", fmt.Sprintf("/api/v1/leases/%d", adminLease), e.admin, nil), 409, errs.CodeReserved)
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", adminLease), e.admin, nil))
		m := readJSON(t, ws, func(m map[string]any) bool { return m["type"] == "reservation.started" })
		_ = m
		d := e.getDev(d1)
		if d.Lease == nil || d.Lease.Holder != "alice" {
			t.Fatalf("预约人应拿到租约：%+v", d)
		}
	})
	t.Run("开始后 15 分钟没打开设备：自动取消并释放", func(t *testing.T) {
		var resID int64
		_ = e.srv.DB.QueryRow(`SELECT id FROM reservations WHERE status='active'`).Scan(&resID)
		// 只把预约开始时间往前拨不应触发（要从租约生成时算）
		_, _ = e.srv.DB.Exec(`UPDATE reservations SET start_at='2000-01-01T00:00:00.000Z' WHERE id=?`, resID)
		time.Sleep(1500 * time.Millisecond)
		var st string
		_ = e.srv.DB.QueryRow(`SELECT status FROM reservations WHERE id=?`, resID).Scan(&st)
		if st != "active" {
			t.Fatal("等前一个占用人超过 15 分钟后刚拿到租约，不应被当成没打开：", st)
		}
		_, _ = e.srv.DB.Exec(`UPDATE leases SET created_at='2000-01-01T00:00:00.000Z' WHERE reservation_id=?`, resID)
		e.waitFor("自动取消", func() bool {
			var st string
			_ = e.srv.DB.QueryRow(`SELECT status FROM reservations WHERE id=?`, resID).Scan(&st)
			return st == "canceled"
		})
		e.waitFor("释放", func() bool { return e.getDev(d1).Status == "idle" })
	})
}
