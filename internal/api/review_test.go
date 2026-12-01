package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/VcStrong/device-cloud/internal/adb/adbtest"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/netguard"
	"github.com/VcStrong/device-cloud/internal/stream"
)

// 审查第 1 轮问题的回归测试
func TestReviewAuthAudit(t *testing.T) {
	e := newEnv(t)

	t.Run("REQ-001 并发输错也会在 5 次内锁定（计数原子）", func(t *testing.T) {
		e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": "conc", "password": "conc12345", "role": "member"})
		var wg sync.WaitGroup
		for i := 0; i < 12; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "conc", "password": "wrong"})
			}()
		}
		wg.Wait()
		e.fail(e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "conc", "password": "conc12345"}), 429, errs.CodeTooMany)
	})
	t.Run("REQ-001 弱口令不能初始化 admin", func(t *testing.T) {
		if err := e.srv.Auth.EnsureAdmin("root2", "CHANGE_ME"); err == nil {
			t.Fatal("CHANGE_ME 应被拒绝")
		}
	})
	t.Run("REQ-001 Token 创建者被删后 Token 失效", func(t *testing.T) {
		e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": "adm2", "password": "adm212345", "role": "admin"})
		adm2 := e.login("adm2", "adm212345")
		tok := e.do("POST", "/api/v1/tokens", adm2, map[string]any{"name": "t"}).m()["token"].(string)
		e.ok(e.do("GET", "/api/v1/devices", tok, nil))
		_, _ = e.srv.DB.Exec(`DELETE FROM users WHERE username='adm2'`)
		e.fail(e.do("GET", "/api/v1/devices", tok, nil), 401, errs.CodeUnauthorized)
	})
	t.Run("REQ-018 不信任客户端伪造的 X-Forwarded-For", func(t *testing.T) {
		e.do("POST", "/api/v1/groups", e.member, map[string]any{"name": "xff"}, map[string]string{"X-Forwarded-For": "6.6.6.6", "X-Real-IP": "7.7.7.7"})
		var ip string
		_ = e.srv.DB.QueryRow(`SELECT ip FROM audit_logs WHERE action='devicegroup.create' ORDER BY id DESC LIMIT 1`).Scan(&ip)
		if ip != "127.0.0.1" {
			t.Fatal(ip)
		}
	})
	t.Run("REQ-018 CSV 防公式注入", func(t *testing.T) {
		e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "=HYPERLINK(\"http://x\")", "password": "x"})
		r := e.do("GET", "/api/v1/audit-logs?format=csv&action=auth.login", e.admin, nil)
		if !strings.Contains(string(r.Raw), `'=HYPERLINK`) {
			t.Fatal(string(r.Raw))
		}
	})
	t.Run("REQ-001 Token 删除后已建立的 events WS 断开（4401）", func(t *testing.T) {
		old := WSAuthRecheck
		WSAuthRecheck = 200 * time.Millisecond
		defer func() { WSAuthRecheck = old }()
		r := e.do("POST", "/api/v1/tokens", e.admin, map[string]any{"name": "ws"})
		tok, id := r.m()["token"].(string), r.m()["id"]
		c, err := e.ws("/ws/events?token=" + tok)
		if err != nil {
			t.Fatal(err)
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/tokens/%v", id), e.admin, nil))
		if code := readClose(c); code != stream.CloseUnauthorized {
			t.Fatal(code)
		}
	})
}

func TestReviewLeaseAndGroup(t *testing.T) {
	e := newEnv(t)
	d1, d2 := e.deviceID("S1"), e.deviceID("S2")

	t.Run("REQ-007 续期截到别人下一个预约的开始时间", func(t *testing.T) {
		lid := e.lease(e.admin, d1)
		start := time.Now().Add(20 * time.Minute).UTC().Truncate(time.Second)
		e.ok(e.do("POST", "/api/v1/reservations", e.member, map[string]any{"deviceId": d1, "startAt": start.Format(time.RFC3339), "endAt": start.Add(time.Hour).Format(time.RFC3339)}))
		r := e.do("POST", fmt.Sprintf("/api/v1/leases/%d", lid), e.admin, map[string]any{"ttlSeconds": 28800})
		e.ok(r)
		exp, _ := time.Parse(time.RFC3339, r.m()["expiresAt"].(string))
		if exp.After(start.Add(time.Second)) {
			t.Fatalf("续期到 %v，越过了预约开始 %v", exp, start)
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", lid), e.admin, nil))
	})
	t.Run("REQ-003 待授权也走宽限期计时", func(t *testing.T) {
		lid := e.lease(e.member, d2)
		e.fake.Plug(adbtest.Dev{Serial: "S2", State: "unauthorized"})
		e.waitFor("待授权", func() bool { return e.getDev(d2).Status == "unauthorized" })
		var since *string
		_ = e.srv.DB.QueryRow(`SELECT offline_since FROM devices WHERE id=?`, d2).Scan(&since)
		if since == nil {
			t.Fatal("unauthorized 应记 offline_since")
		}
		_, _ = e.srv.DB.Exec(`UPDATE devices SET offline_since='2000-01-01T00:00:00.000Z' WHERE id=?`, d2)
		e.waitFor("宽限期后释放", func() bool { l, _ := e.srv.Leases.Get(lid); return !l.Active() })
		e.fake.Plug(adbtest.Dev{Serial: "S2", Brand: "HUAWEI", Model: "WLZ-AN00", SDK: 31, Rel: "12"})
		e.waitFor("S2 回来", func() bool { return e.getDev(d2).Status == "idle" })
	})
	t.Run("REQ-013 群控租约默认 30 分钟；同步动作写审计；被踢出的设备也有最后截图；删掉的模板不能执行", func(t *testing.T) {
		r := e.do("POST", "/api/v1/group-sessions", e.member, map[string]any{"deviceIds": []int64{d2}, "masterDeviceId": d1})
		e.ok(r)
		sid := int64(r.m()["id"].(float64))
		d := e.getDev(d1)
		_ = d
		var exp string
		_ = e.srv.DB.QueryRow(`SELECT expires_at FROM leases WHERE device_id=? AND released_at IS NULL`, d1).Scan(&exp)
		if left := time.Until(mustTime(exp)); left > 31*time.Minute || left < 29*time.Minute {
			t.Fatal("群控租约应默认 30 分钟：", left)
		}
		// 同步模式审计
		c, _ := e.ws(fmt.Sprintf("/ws/group-sessions/%d?token=%s", sid, e.member))
		_ = c.Write(t.Context(), 1, []byte(`{"seq":1,"action":{"type":"key","key":"home"}}`))
		readJSON(t, c, func(m map[string]any) bool { return m["done"] == true })
		c.CloseNow()
		if !e.auditHas("group.sync", `"key":"home"`) {
			t.Fatal("同步动作应写审计")
		}
		// S2 的步骤失败被踢出，最后截图仍要有
		e.fake.FailShell = "input keyevent 26"
		e.ok(e.do("POST", fmt.Sprintf("/api/v1/group-sessions/%d/execute", sid), e.member, map[string]any{"steps": []map[string]any{{"type": "key", "key": "power"}}}))
		e.srv.Group.Wait()
		e.fake.FailShell = ""
		r = e.do("GET", fmt.Sprintf("/api/v1/group-sessions/%d", sid), e.member, nil)
		var v struct {
			Executions []struct {
				FinalScreenshots []struct {
					DeviceID int64
					Status   string
				}
			}
		}
		r.into(t, &v)
		if len(v.Executions[0].FinalScreenshots) != 2 {
			t.Fatal("失败 / 被踢出的设备也要有最后截图", string(r.Data))
		}
		tr := e.do("POST", "/api/v1/templates", e.member, map[string]any{"name": "del", "steps": []map[string]any{{"type": "wait", "durationMs": 1}}})
		tid := tr.m()["id"]
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/templates/%v", tid), e.member, nil))
		e.fail(e.do("POST", fmt.Sprintf("/api/v1/group-sessions/%d/execute", sid), e.member, map[string]any{"templateId": tid}), 404, errs.CodeNotFound)
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/group-sessions/%d", sid), e.member, nil))
	})
	t.Run("REQ-003 平台重启：自动化 / 群控 / 批量租约释放，会话结束", func(t *testing.T) {
		r := e.do("POST", "/api/v1/group-sessions", e.member, map[string]any{"deviceIds": []int64{d2}, "masterDeviceId": d1})
		sid := int64(r.m()["id"].(float64))
		manual := e.lease(e.member, e.deviceIDAfter("S3", devS3()))
		e.srv.recoverAfterRestart()
		if e.getDev(d1).Status != "idle" || e.getDev(d2).Status != "idle" {
			t.Fatal("群控租约应释放")
		}
		if l, _ := e.srv.Leases.Get(manual); !l.Active() {
			t.Fatal("人工租约应保留（走宽限期）")
		}
		r = e.do("GET", fmt.Sprintf("/api/v1/group-sessions/%d", sid), e.member, nil)
		if r.m()["status"] != "ended" {
			t.Fatal(string(r.Data))
		}
	})
}

func mustTime(s string) time.Time {
	t, _ := time.Parse("2006-01-02T15:04:05.000Z", s)
	return t
}

func (e *env) deviceIDAfter(serial string, d adbtest.Dev) int64 {
	e.fake.Plug(d)
	e.waitFor(serial, func() bool {
		var n int
		_ = e.srv.DB.QueryRow(`SELECT COUNT(*) FROM devices WHERE serial=? AND conn_state='online'`, serial).Scan(&n)
		return n == 1
	})
	return e.deviceID(serial)
}

func TestReviewScheduler(t *testing.T) {
	e := newEnv(t)
	d1, d2 := e.deviceID("S1"), e.deviceID("S2")

	t.Run("REQ-015 脚本拿不到 Hub 的密钥环境变量", func(t *testing.T) {
		t.Setenv("DC_JWT_SECRET", "super-secret-xyz")
		t.Setenv("DC_ADMIN_PASSWORD", "admin-pw-xyz")
		id := e.createJob(map[string]any{"key": "env", "name": "env", "command": "env", "match": map[string]any{"deviceIds": []int64{d1}}})
		x := e.waitRun(e.trigger(e.member, id, nil), "passed")
		for _, a := range x.Items[0].Artifacts {
			if a.Name == "stdout.txt" {
				out := string(e.do("GET", a.URL, e.member, nil).Raw)
				if strings.Contains(out, "super-secret-xyz") || strings.Contains(out, "admin-pw-xyz") || !strings.Contains(out, "DC_UDID=S1") || !strings.Contains(out, "PATH=") {
					t.Fatal(out)
				}
				return
			}
		}
		t.Fatal("没找到 stdout")
	})
	t.Run("REQ-015 指定设备离线超过宽限期：标 blocked，Run 结束；后续手动触发不被堵", func(t *testing.T) {
		id := e.createJob(map[string]any{"key": "pinoff", "name": "pin", "command": "true", "match": map[string]any{}})
		e.fake.Unplug("S2")
		e.waitFor("S2 离线", func() bool { return e.getDev(d2).Status == "offline" })
		rid := e.trigger(e.member, id, nil) // 只匹配到 S1
		e.waitRun(rid, "passed")
		id2 := e.createJob(map[string]any{"key": "pin2", "name": "pin2", "command": "true", "match": map[string]any{"deviceIds": []int64{d2, d1}}})
		r1 := e.trigger(e.member, id2, nil)
		_, _ = e.srv.DB.Exec(`UPDATE devices SET offline_since='2000-01-01T00:00:00.000Z' WHERE id=?`, d2)
		x := e.waitRun(r1, "failed")
		blocked := false
		for _, it := range x.Items {
			if it.DeviceID == 0 && it.Status == "blocked" || strings.Contains(it.Message, "已跳过") {
				blocked = true
			}
		}
		if !blocked {
			t.Fatalf("%+v", x.Items)
		}
		e.fake.Plug(adbtest.Dev{Serial: "S2", Brand: "HUAWEI", Model: "WLZ-AN00", SDK: 31, Rel: "12"})
		e.waitFor("S2 回来", func() bool { return e.getDev(d2).Status == "idle" })
	})
	t.Run("REQ-015 排队超时转 blocked", func(t *testing.T) {
		l := e.lease(e.admin, d1)
		id := e.createJob(map[string]any{"key": "qto", "name": "qto", "command": "true", "match": map[string]any{"deviceIds": []int64{d1}}})
		rid := e.trigger(e.member, id, nil)
		_, _ = e.srv.DB.Exec(`UPDATE run_items SET queued_at='2000-01-01T00:00:00.000Z' WHERE run_id=?`, rid)
		x := e.waitRun(rid, "failed")
		if x.Items[0].Status != "blocked" || !strings.Contains(x.Items[0].Message, "排队超过") {
			t.Fatalf("%+v", x.Items)
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", l), e.admin, nil))
	})
	t.Run("REQ-015 cron 到点触发；上一次没跑完这次排队不并发", func(t *testing.T) {
		id := e.createJob(map[string]any{"key": "cron", "name": "cron", "command": "sleep 2", "cron": "0 3 * * *", "match": map[string]any{"count": 1}})
		if !e.srv.Scheduler.RunCronNow(id) || !e.srv.Scheduler.RunCronNow(id) {
			t.Fatal("cron 没注册")
		}
		r := e.do("GET", fmt.Sprintf("/api/v1/runs?jobId=%d", id), e.member, nil)
		var p struct {
			Items []struct {
				ID      int64
				Trigger string
				Status  string
			}
		}
		r.into(t, &p)
		if len(p.Items) != 2 || p.Items[0].Trigger != "cron" {
			t.Fatal(string(r.Data))
		}
		first, second := p.Items[1].ID, p.Items[0].ID
		e.waitRun(first, "running")
		time.Sleep(2500 * time.Millisecond)
		if st := e.run(second).Status; st != "queued" && e.run(first).Status == "running" {
			t.Fatal("上一次没跑完，这次应排队：", st)
		}
		e.waitRun(first, "passed")
		e.waitRun(second, "passed")
	})
	t.Run("REQ-015 取消：不截失败图，快速释放", func(t *testing.T) {
		id := e.createJob(map[string]any{"key": "cx", "name": "cx", "command": "sleep 60", "match": map[string]any{"deviceIds": []int64{d1}}})
		rid := e.trigger(e.member, id, nil)
		e.waitFor("执行中", func() bool { return e.getDev(d1).Status == "running" })
		start := time.Now()
		e.ok(e.do("POST", fmt.Sprintf("/api/v1/runs/%d/cancel", rid), e.member, nil))
		x := e.run(rid)
		if x.Items[0].Status != "cancel" || time.Since(start) > 6*time.Second {
			t.Fatal(x.Items[0].Status, time.Since(start))
		}
		for _, a := range x.Items[0].Artifacts {
			if a.Name == "failure.png" {
				t.Fatal("取消不应截失败图")
			}
		}
	})
	t.Run("REQ-017 有 JUnit 的设备通过、另一台脚本崩溃：指标不能显示 100%", func(t *testing.T) {
		cmd := `if [ "$DC_UDID" = "S1" ]; then mkdir -p "$DC_ARTIFACT_DIR"; echo '<testsuite><testcase name="a"/><testcase name="b"/></testsuite>' > "$DC_ARTIFACT_DIR/j.xml"; exit 0; else exit 9; fi`
		id := e.createJob(map[string]any{"key": "mix", "name": "mix", "command": cmd, "match": map[string]any{"deviceIds": []int64{d1, d2}}})
		x := e.waitRun(e.trigger(e.member, id, nil), "failed")
		if x.Metrics.PassRate >= 1 || x.Metrics.FailedCases < 1 || x.Metrics.CasesTotal != 3 {
			t.Fatalf("%+v", x.Metrics)
		}
	})
}

// REQ-016 CI：member JWT 不能调；callback 3 次重试；SSRF 防护
func TestReviewCI(t *testing.T) {
	e := newEnv(t)
	e.createJob(map[string]any{"key": "ci", "name": "ci", "command": "true", "match": map[string]any{"count": 1}})
	e.fail(e.do("POST", "/api/v1/hooks/ci", e.member, map[string]any{"jobKey": "ci"}), 403, errs.CodeForbidden)
	tok := e.do("POST", "/api/v1/tokens", e.admin, map[string]any{"name": "ci"}).m()["token"].(string)

	t.Run("callback 一直失败：共 4 次（1 + 重试 3 次），指数退避", func(t *testing.T) {
		var n atomic.Int32
		var times []time.Time
		var mu sync.Mutex
		cb := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			mu.Lock()
			times = append(times, time.Now())
			mu.Unlock()
			w.WriteHeader(503)
		}))
		defer cb.Close()
		r := e.do("POST", "/api/v1/hooks/ci", tok, map[string]any{"jobKey": "ci", "callbackUrl": cb.URL})
		e.ok(r)
		e.waitRun(int64(r.m()["runId"].(float64)), "passed")
		e.waitFor("4 次回调", func() bool { return n.Load() == 4 })
		time.Sleep(300 * time.Millisecond)
		mu.Lock()
		defer mu.Unlock()
		if n.Load() != 4 || times[3].Sub(times[2]) < times[2].Sub(times[1]) {
			t.Fatal("应指数退避", n.Load())
		}
	})
	t.Run("生产配置拦回环 / 元数据地址，失败原因不回显内部细节", func(t *testing.T) {
		e.srv.Apks.HTTPClient = netguard.Client(true, 5*time.Second)
		r := e.do("POST", "/api/v1/hooks/ci", tok, map[string]any{"jobKey": "ci", "apkUrl": "http://169.254.169.254/latest/meta-data"})
		e.ok(r)
		x := e.waitRun(int64(r.m()["runId"].(float64)), "failed")
		if !strings.HasPrefix(x.Message, "APK 下载失败：地址不允许访问") {
			t.Fatal(x.Message)
		}
		r = e.do("POST", "/api/v1/hooks/ci", tok, map[string]any{"jobKey": "ci", "apkUrl": e.ts.URL + "/api/v1/health"})
		e.ok(r)
		x = e.waitRun(int64(r.m()["runId"].(float64)), "failed")
		if !strings.Contains(x.Message, "不允许访问") {
			t.Fatal(x.Message)
		}
	})
	_ = os.Getenv
}
