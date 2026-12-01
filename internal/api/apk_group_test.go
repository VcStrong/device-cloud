package api

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/VcStrong/device-cloud/internal/apk/apktest"
	"github.com/VcStrong/device-cloud/internal/errs"
)

func (e *env) uploadApk(token, pkg string, extra string) map[string]any {
	e.t.Helper()
	r := e.multipart("/api/v1/apks", token, nil, "file", "a.apk", apktest.Build(pkg, 7, "2.0.0", "演示", extra), nil)
	e.ok(r)
	return r.m()
}

// REQ-012 APK 库与批量安装
func TestApksAndBatch(t *testing.T) {
	e := newEnv(t)
	d1, d2 := e.deviceID("S1"), e.deviceID("S2")

	var apkID int64
	t.Run("上传解析 / sha256 去重 / 不合法 422", func(t *testing.T) {
		a := e.uploadApk(e.member, "com.example.demo", "v1")
		apkID = int64(a["id"].(float64))
		if a["package"] != "com.example.demo" || a["versionName"] != "2.0.0" || a["versionCode"].(float64) != 7 || a["label"] != "演示" || len(a["sha256"].(string)) != 64 {
			t.Fatal(a)
		}
		b := e.uploadApk(e.member, "com.example.demo", "v1")
		if int64(b["id"].(float64)) != apkID || b["reused"] != true {
			t.Fatal("同一个 APK 应复用", b)
		}
		e.fail(e.multipart("/api/v1/apks", e.member, nil, "file", "x.apk", []byte("zzz"), nil), 422, errs.CodeInvalidFile)
		e.fail(e.multipart("/api/v1/apks", e.member, map[string]string{"a": "b"}, "", "", nil, nil), 422, errs.CodeInvalidFile)
		if !e.auditHas("apk.upload", "com.example.demo") {
			t.Fatal("上传应写审计")
		}
	})
	t.Run("列表与过滤", func(t *testing.T) {
		e.uploadApk(e.member, "com.other.app", "x")
		r := e.do("GET", "/api/v1/apks?package=example", e.member, nil)
		e.ok(r)
		if r.m()["total"].(float64) != 1 {
			t.Fatal(string(r.Data))
		}
	})
	t.Run("超过 1 GB 422", func(t *testing.T) {
		old := e.srv.Apks
		_ = old
		// 用 1 KB 上限模拟
		e.srv.Apks = newSmallLib(e)
		defer func() { e.srv.Apks = old }()
		e.fail(e.multipart("/api/v1/apks", e.member, nil, "file", "big.apk", make([]byte, 4096), nil), 422, errs.CodeInvalidFile)
	})
	t.Run("批量安装：单台失败隔离、被占用跳过、逐台结果", func(t *testing.T) {
		e.fake.Plug(devS3())
		e.waitFor("S3", func() bool {
			var n int
			_ = e.srv.DB.QueryRow(`SELECT COUNT(*) FROM devices WHERE serial='S3' AND conn_state='online'`).Scan(&n)
			return n == 1
		})
		d3 := e.deviceID("S3")
		busy := e.lease(e.admin, d3)
		e.fake.FailInstall = "S2"
		r := e.do("POST", "/api/v1/batch/install", e.member, map[string]any{"deviceIds": []int64{d1, d2, d3}, "apkId": apkID, "concurrency": 2})
		e.ok(r)
		if r.Status != 202 {
			t.Fatal(r.Status)
		}
		bid := int64(r.m()["batchId"].(float64))
		e.srv.Batch.Wait()
		r = e.do("GET", fmt.Sprintf("/api/v1/batch/%d", bid), e.member, nil)
		e.ok(r)
		var b struct {
			Status string
			Items  []struct {
				DeviceID int64
				Status   string
				Message  string
			}
		}
		r.into(t, &b)
		got := map[int64]string{}
		for _, it := range b.Items {
			got[it.DeviceID] = it.Status + ":" + it.Message
		}
		if b.Status != "done" || !strings.HasPrefix(got[d1], "success") || !strings.Contains(got[d2], "INSTALL_FAILED_VERSION_DOWNGRADE") || got[d3] != "skipped:被占用，已跳过" {
			t.Fatalf("%+v", got)
		}
		// 装完释放租约
		if e.getDev(d1).Status != "idle" {
			t.Fatal("装完应释放")
		}
		// 单台重试
		e.fake.FailInstall = ""
		r = e.do("POST", "/api/v1/batch/install", e.member, map[string]any{"deviceIds": []int64{d2}, "apkId": apkID})
		e.ok(r)
		e.srv.Batch.Wait()
		r = e.do("GET", fmt.Sprintf("/api/v1/batch/%v", r.m()["batchId"]), e.member, nil)
		if !strings.Contains(string(r.Data), `"status":"success"`) {
			t.Fatal(string(r.Data))
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", busy), e.admin, nil))
	})
	t.Run("批量安装参数错误 / 不存在", func(t *testing.T) {
		e.fail(e.do("POST", "/api/v1/batch/install", e.member, map[string]any{"deviceIds": []int64{}, "apkId": apkID}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/batch/install", e.member, map[string]any{"deviceIds": []int64{d1}, "apkId": 999}), 404, errs.CodeNotFound)
		e.fail(e.do("POST", "/api/v1/batch/install", e.member, map[string]any{"deviceIds": []int64{d1}, "apkId": apkID, "concurrency": 31}), 400, errs.CodeBadRequest)
		e.fail(e.do("GET", "/api/v1/batch/999", e.member, nil), 404, errs.CodeNotFound)
	})
	t.Run("删除：被任务引用 409；否则删掉", func(t *testing.T) {
		r := e.do("POST", "/api/v1/jobs", e.admin, map[string]any{"key": "uses-apk", "name": "x", "command": "true", "apkId": apkID, "match": map[string]any{}})
		e.ok(r)
		e.fail(e.do("DELETE", fmt.Sprintf("/api/v1/apks/%d", apkID), e.member, nil), 409, errs.CodeBadRequest)
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/jobs/%v", r.m()["id"]), e.admin, nil))
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/apks/%d", apkID), e.member, nil))
		e.fail(e.do("DELETE", fmt.Sprintf("/api/v1/apks/%d", apkID), e.member, nil), 404, errs.CodeNotFound)
	})
	t.Run("只保留最近 50 个，删最旧没被引用的", func(t *testing.T) {
		for i := 0; i < 52; i++ {
			e.uploadApk(e.member, "com.bulk.app", fmt.Sprint(i))
		}
		var n int
		_ = e.srv.DB.QueryRow(`SELECT COUNT(*) FROM apks`).Scan(&n)
		if n != 50 {
			t.Fatal(n)
		}
	})
}

// REQ-013 / REQ-014 群控与模板
func TestGroupControl(t *testing.T) {
	e := newEnv(t)
	d1, d2 := e.deviceID("S1"), e.deviceID("S2")

	t.Run("样机被别人占着 409", func(t *testing.T) {
		l := e.lease(e.admin, d1)
		e.fail(e.do("POST", "/api/v1/group-sessions", e.member, map[string]any{"deviceIds": []int64{d1, d2}, "masterDeviceId": d1}), 409, errs.CodeLeaseConflict)
		if e.getDev(d2).Status != "idle" {
			t.Fatal("失败时应释放已拿到的")
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", l), e.admin, nil))
		e.fail(e.do("POST", "/api/v1/group-sessions", e.member, map[string]any{"deviceIds": []int64{d2}}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/group-sessions", e.member, map[string]any{"deviceIds": []int64{d2}, "masterDeviceId": d1, "settings": map[string]any{"failPolicy": "x"}}), 400, errs.CodeBadRequest)
	})
	var sid int64
	t.Run("建会话：申请所有设备租约", func(t *testing.T) {
		r := e.do("POST", "/api/v1/group-sessions", e.member, map[string]any{"deviceIds": []int64{d1, d2}, "masterDeviceId": d1})
		e.ok(r)
		sid = int64(r.m()["id"].(float64))
		if r.m()["active"].(float64) != 2 || e.getDev(d2).Lease.Purpose != "group" {
			t.Fatal(string(r.Data))
		}
		s := r.m()["settings"].(map[string]any)
		if s["concurrency"].(float64) != 10 || s["normalize"] != true || s["failPolicy"] != "isolate" || s["stepTimeoutSec"].(float64) != 10 {
			t.Fatal(s)
		}
	})
	t.Run("编排执行：逐台逐步结果 + 最后截图；失败隔离", func(t *testing.T) {
		e.fake.SetFailShell("input keyevent 187")
		defer func() { e.fake.SetFailShell("") }()
		steps := []map[string]any{
			{"type": "tap", "x": 0.123456, "y": 0.5},
			{"type": "key", "key": "home"},
			{"type": "wait", "durationMs": 10},
			{"type": "swipe", "x": 0.5, "y": 0.8, "x2": 0.5, "y2": 0.2},
			{"type": "text", "text": "hello world"},
			{"type": "screenshot"},
			{"type": "launchApp", "package": "com.example.demo"},
		}
		r := e.do("POST", fmt.Sprintf("/api/v1/group-sessions/%d/execute", sid), e.member, map[string]any{"steps": steps})
		e.ok(r)
		if r.Status != 202 {
			t.Fatal(r.Status)
		}
		e.srv.Group.Wait()
		r = e.do("GET", fmt.Sprintf("/api/v1/group-sessions/%d", sid), e.member, nil)
		e.ok(r)
		var v struct {
			Executions []struct {
				Status  string
				Results []struct {
					StepIndex int
					DeviceID  int64
					Status    string
				}
				FinalScreenshots []struct {
					DeviceID int64
					Artifact *struct{ URL string }
				}
			}
		}
		r.into(t, &v)
		ex := v.Executions[0]
		if ex.Status != "done" || len(ex.Results) != 14 || len(ex.FinalScreenshots) != 2 || ex.FinalScreenshots[0].Artifact == nil {
			t.Fatalf("%+v", ex)
		}
		if !e.fake.Called("input tap 133 1200") {
			t.Fatal("归一化坐标（4 位小数）换算不对")
		}
		if !e.auditHas("group.execute", "steps=7") {
			t.Fatal("群控执行应写审计")
		}
		// 让 S2 的某一步失败：隔离继续，S1 继续
		e.fake.SetFailShell("input keyevent 187")
		_ = e.do("POST", "/api/v1/users", e.admin, nil)
		r = e.do("POST", fmt.Sprintf("/api/v1/group-sessions/%d/execute", sid), e.member, map[string]any{"steps": []map[string]any{{"type": "key", "key": "recents"}, {"type": "key", "key": "back"}}})
		e.ok(r)
		e.srv.Group.Wait()
		r = e.do("GET", fmt.Sprintf("/api/v1/group-sessions/%d", sid), e.member, nil)
		if !strings.Contains(string(r.Data), `"kicked"`) {
			t.Fatal("失败的设备应被踢出", string(r.Data))
		}
	})
	t.Run("执行参数错误", func(t *testing.T) {
		e.fail(e.do("POST", fmt.Sprintf("/api/v1/group-sessions/%d/execute", sid), e.member, map[string]any{"steps": []map[string]any{{"type": "tap", "x": 2, "y": 0.5}}}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", fmt.Sprintf("/api/v1/group-sessions/%d/execute", sid), e.member, map[string]any{"steps": []map[string]any{}}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/group-sessions/999/execute", e.member, map[string]any{"steps": []map[string]any{{"type": "wait", "durationMs": 1}}}), 404, errs.CodeNotFound)
		e.fail(e.do("POST", fmt.Sprintf("/api/v1/group-sessions/%d/execute", sid), e.admin, map[string]any{"templateId": 999}), 404, errs.CodeNotFound)
		e.fail(e.do("GET", "/api/v1/group-sessions/999", e.member, nil), 404, errs.CodeNotFound)
	})
	t.Run("结束会话释放所有租约", func(t *testing.T) {
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/group-sessions/%d", sid), e.member, nil))
		e.waitFor("释放", func() bool { return e.getDev(d1).Status == "idle" && e.getDev(d2).Status == "idle" })
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/group-sessions/%d", sid), e.member, nil))
		e.fail(e.do("DELETE", "/api/v1/group-sessions/999", e.member, nil), 404, errs.CodeNotFound)
	})
	t.Run("同步模式 WS：样机操作广播到其他台", func(t *testing.T) {
		r := e.do("POST", "/api/v1/group-sessions", e.member, map[string]any{"deviceIds": []int64{d2}, "masterDeviceId": d1})
		e.ok(r)
		id := int64(r.m()["id"].(float64))
		c, err := e.ws(fmt.Sprintf("/ws/group-sessions/%d?token=%s", id, e.member))
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow()
		b, _ := json.Marshal(map[string]any{"seq": 1, "action": map[string]any{"type": "tap", "x": 0.25, "y": 0.75}})
		_ = c.Write(context.Background(), websocket.MessageText, b)
		devs := map[float64]string{}
		start := time.Now()
		for {
			m := readJSON(t, c, func(m map[string]any) bool { return m["seq"] != nil })
			if m["done"] == true {
				break
			}
			devs[m["deviceId"].(float64)] = m["status"].(string)
		}
		if len(devs) != 2 || devs[float64(d2)] != "ok" || time.Since(start) > 2*time.Second {
			t.Fatal(devs)
		}
		// 别人连 4403
		c2, _ := e.ws(fmt.Sprintf("/ws/group-sessions/%d?token=%s", id, e.loginNew("eve")))
		if code := readClose(c2); code != 4403 {
			t.Fatal(code)
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/group-sessions/%d", id), e.member, nil))
	})

	t.Run("模板：保存 / 加载一致 / 新版本 / 回滚 / 删除后执行记录还在", func(t *testing.T) {
		in := map[string]any{"name": "冒烟", "steps": []map[string]any{{"type": "tap", "x": 0.1, "y": 0.2}, {"type": "wait", "durationMs": 5}}, "settings": map[string]any{"concurrency": 5, "failPolicy": "stopAll"}}
		r := e.do("POST", "/api/v1/templates", e.member, in)
		e.ok(r)
		tid := int64(r.m()["id"].(float64))
		r = e.do("GET", fmt.Sprintf("/api/v1/templates/%d", tid), e.member, nil)
		e.ok(r)
		m := r.m()
		if m["version"].(float64) != 1 || len(m["steps"].([]any)) != 2 || m["settings"].(map[string]any)["failPolicy"] != "stopAll" || m["settings"].(map[string]any)["concurrency"].(float64) != 5 {
			t.Fatal(m)
		}
		e.ok(e.do("PUT", fmt.Sprintf("/api/v1/templates/%d", tid), e.member, map[string]any{"name": "冒烟v2", "steps": []map[string]any{{"type": "key", "key": "home"}}}))
		r = e.do("PUT", fmt.Sprintf("/api/v1/templates/%d", tid), e.member, map[string]any{"rollbackTo": 1})
		e.ok(r)
		if r.m()["version"].(float64) != 3 || r.m()["name"] != "冒烟" || len(r.m()["steps"].([]any)) != 2 {
			t.Fatal(string(r.Data))
		}
		r = e.do("GET", fmt.Sprintf("/api/v1/templates/%d?version=2", tid), e.member, nil)
		if r.m()["name"] != "冒烟v2" || len(r.m()["versions"].([]any)) != 3 {
			t.Fatal(string(r.Data))
		}
		e.fail(e.do("GET", fmt.Sprintf("/api/v1/templates/%d?version=9", tid), e.member, nil), 404, errs.CodeNotFound)
		r = e.do("GET", "/api/v1/templates", e.member, nil)
		if !strings.Contains(string(r.Data), "冒烟") {
			t.Fatal(string(r.Data))
		}
		e.fail(e.do("POST", "/api/v1/templates", e.member, map[string]any{"name": "", "steps": []any{}}), 400, errs.CodeBadRequest)
		e.fail(e.do("PUT", "/api/v1/templates/999", e.member, map[string]any{"name": "x"}), 404, errs.CodeNotFound)

		// 用模板执行，再删模板
		r = e.do("POST", "/api/v1/group-sessions", e.member, map[string]any{"deviceIds": []int64{d2}, "masterDeviceId": d1})
		sid := int64(r.m()["id"].(float64))
		e.ok(e.do("POST", fmt.Sprintf("/api/v1/group-sessions/%d/execute", sid), e.member, map[string]any{"templateId": tid, "templateVersion": 2}))
		e.srv.Group.Wait()
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/templates/%d", tid), e.member, nil))
		e.fail(e.do("GET", fmt.Sprintf("/api/v1/templates/%d", tid), e.member, nil), 404, errs.CodeNotFound)
		e.fail(e.do("DELETE", fmt.Sprintf("/api/v1/templates/%d", tid), e.member, nil), 404, errs.CodeNotFound)
		r = e.do("GET", fmt.Sprintf("/api/v1/group-sessions/%d", sid), e.member, nil)
		if !strings.Contains(string(r.Data), `"templateVersion":2`) || !strings.Contains(string(r.Data), `"key":"home"`) {
			t.Fatal("模板删了执行记录仍要看到当时的步骤", string(r.Data))
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/group-sessions/%d", sid), e.member, nil))
	})
}

func (e *env) loginNew(name string) string {
	e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": name, "password": name + "12345678", "role": "member"})
	return e.login(name, name+"12345678")
}
