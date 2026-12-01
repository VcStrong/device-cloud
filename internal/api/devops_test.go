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
	"github.com/VcStrong/device-cloud/internal/stream"
)

// REQ-010 / REQ-011 截图、录屏、装包、文件、Shell、性能
func TestDeviceOps(t *testing.T) {
	e := newEnv(t)
	d1 := e.deviceID("S1")
	path := func(p string) string { return fmt.Sprintf("/api/v1/devices/%d%s", d1, p) }

	t.Run("没有租约 409/40901", func(t *testing.T) {
		e.fail(e.do("POST", path("/screenshot"), e.member, nil), 409, errs.CodeLeaseConflict)
		e.fail(e.do("POST", path("/recordings"), e.member, map[string]any{"action": "start"}), 409, errs.CodeLeaseConflict)
		e.fail(e.multipart(path("/apps"), e.member, map[string]string{"action": "uninstall", "package": "com.example.demo"}, "", "", nil, nil), 409, errs.CodeLeaseConflict)
		e.fail(e.multipart(path("/files"), e.member, map[string]string{"path": "/sdcard/"}, "file", "a.txt", []byte("x"), nil), 409, errs.CodeLeaseConflict)
	})
	lid := e.lease(e.member, d1)
	h := lh(lid)
	t.Run("别人的租约 409", func(t *testing.T) {
		e.fail(e.do("POST", path("/screenshot"), e.admin, nil, h), 409, errs.CodeLeaseConflict)
	})
	t.Run("截图：原分辨率 PNG 存证据并可下载", func(t *testing.T) {
		r := e.do("POST", path("/screenshot"), e.member, nil, h)
		e.ok(r)
		m := r.m()
		if m["kind"] != "screenshot" || !strings.HasPrefix(m["url"].(string), "/api/v1/artifacts/") {
			t.Fatal(m)
		}
		dl := e.do("GET", m["url"].(string), e.member, nil)
		if dl.Status != 200 || string(dl.Raw[1:4]) != "PNG" {
			t.Fatal(dl.Status)
		}
		e.fail(e.do("GET", "/api/v1/artifacts/999", e.member, nil), 404, errs.CodeNotFound)
	})
	t.Run("证据过期 404/40401「证据已过期」", func(t *testing.T) {
		r := e.do("POST", path("/screenshot"), e.member, nil, h)
		id := int64(r.m()["id"].(float64))
		e.srv.Arts.ExpireNow(id)
		e.srv.Arts.Cleanup()
		r = e.do("GET", fmt.Sprintf("/api/v1/artifacts/%d", id), e.member, nil)
		e.fail(r, 404, errs.CodeNotFound)
		if r.Msg != "证据已过期" {
			t.Fatal(r.Msg)
		}
	})
	t.Run("录屏：参数错 400；投屏不可用 502；没在录 stop 400", func(t *testing.T) {
		e.fail(e.do("POST", path("/recordings"), e.member, map[string]any{"action": "pause"}, h), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", path("/recordings"), e.member, map[string]any{"action": "start"}, h), 502, errs.CodeDeviceFailed)
		e.fail(e.do("POST", path("/recordings"), e.member, map[string]any{"action": "stop"}, h), 400, errs.CodeBadRequest)
	})
	t.Run("应用列表 / 卸载 / 清数据 / 启动 / 停止（写审计）", func(t *testing.T) {
		r := e.do("GET", path("/apps"), e.member, nil)
		e.ok(r)
		if !strings.Contains(string(r.Data), "com.example.demo") {
			t.Fatal(string(r.Data))
		}
		for _, a := range []string{"uninstall", "clear", "start", "stop"} {
			e.ok(e.multipart(path("/apps"), e.member, map[string]string{"action": a, "package": "com.example.demo"}, "", "", nil, h))
		}
		if !e.auditHas("app.uninstall", "com.example.demo") || !e.auditHas("app.clear", "com.example.demo") {
			t.Fatal("卸载 / 清数据应写审计")
		}
		e.fail(e.multipart(path("/apps"), e.member, map[string]string{"action": "uninstall", "package": "bad;rm"}, "", "", nil, h), 400, errs.CodeBadRequest)
		e.fail(e.multipart(path("/apps"), e.member, map[string]string{"action": "explode"}, "", "", nil, h), 400, errs.CodeBadRequest)
		e.fail(e.multipart(path("/apps"), e.member, map[string]string{"action": "install"}, "", "", nil, h), 400, errs.CodeBadRequest)
	})
	t.Run("装包：上传 APK 安装成功；不合法 422/42201；失败显示 adb 原因 502", func(t *testing.T) {
		apkBytes := apktest.Build("com.example.demo", 5, "1.0.5", "Demo", "a")
		r := e.multipart(path("/apps"), e.member, map[string]string{"action": "install"}, "file", "demo.apk", apkBytes, h)
		e.ok(r)
		if !e.fake.Called("install S1") {
			t.Fatal("没调 adb install")
		}
		r = e.multipart(path("/apps"), e.member, map[string]string{"action": "install"}, "file", "x.apk", []byte("not apk"), h)
		e.fail(r, 422, errs.CodeInvalidFile)
		e.fake.FailInstall = "S1"
		r = e.multipart(path("/apps"), e.member, map[string]string{"action": "install"}, "file", "demo.apk", apkBytes, h)
		e.fail(r, 502, errs.CodeDeviceFailed)
		if !strings.Contains(r.Msg, "INSTALL_FAILED_VERSION_DOWNGRADE") {
			t.Fatal(r.Msg)
		}
		e.fake.FailInstall = ""
	})
	t.Run("文件：列目录 / 上传 / 下载 / 只能 /sdcard", func(t *testing.T) {
		r := e.do("GET", path("/files?path=/sdcard"), e.member, nil)
		e.ok(r)
		if !strings.Contains(string(r.Data), "Download") || !strings.Contains(string(r.Data), `"dir":true`) {
			t.Fatal(string(r.Data))
		}
		e.fail(e.do("GET", path("/files?path=/data/data"), e.member, nil), 403, errs.CodeForbidden)
		e.fail(e.do("GET", path("/files?path=/sdcard/../data"), e.member, nil), 403, errs.CodeForbidden)
		e.fail(e.do("GET", path("/files"), e.member, nil), 400, errs.CodeBadRequest)
		r = e.multipart(path("/files"), e.member, map[string]string{"path": "/sdcard/Download/"}, "file", "hello.txt", []byte("hello device"), h)
		e.ok(r)
		if r.m()["path"] != "/sdcard/Download/hello.txt" {
			t.Fatal(string(r.Data))
		}
		dl := e.do("GET", path("/files?path=/sdcard/Download/hello.txt&download=true"), e.member, nil)
		if dl.Status != 200 || string(dl.Raw) != "hello device" {
			t.Fatalf("%d %s", dl.Status, dl.Raw)
		}
		e.fail(e.do("GET", path("/files?path=/sdcard/none.txt&download=true"), e.member, nil), 404, errs.CodeNotFound)
		if !e.auditHas("file.upload", "hello.txt") || !e.auditHas("file.download", "hello.txt") {
			t.Fatal("文件传输应写审计")
		}
	})
	t.Run("Shell：member 403「需要管理员权限」；admin 执行写审计含命令原文", func(t *testing.T) {
		r := e.do("POST", path("/shell"), e.member, map[string]any{"cmd": "echo ok"}, h)
		e.fail(r, 403, errs.CodeForbidden)
		if r.Msg != "需要管理员权限" {
			t.Fatal(r.Msg)
		}
		e.fail(e.do("POST", path("/shell"), e.admin, map[string]any{"cmd": "echo ok"}), 409, errs.CodeLeaseConflict)
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", lid), e.member, nil))
		al := e.lease(e.admin, d1)
		r = e.do("POST", path("/shell"), e.admin, map[string]any{"cmd": "echo ok"}, lh(al))
		e.ok(r)
		if r.m()["output"] != "ok\n" || r.m()["exitCode"].(float64) != 0 {
			t.Fatal(string(r.Data))
		}
		if !e.auditHas("shell", "echo ok") {
			t.Fatal("Shell 应写审计（含命令）")
		}
		e.fail(e.do("POST", path("/shell"), e.admin, map[string]any{"cmd": ""}, lh(al)), 400, errs.CodeBadRequest)
	})
	t.Run("性能采样", func(t *testing.T) {
		r := e.do("GET", path("/perf?minutes=10"), e.member, nil)
		e.ok(r)
		e.fail(e.do("GET", path("/perf?minutes=99999"), e.member, nil), 400, errs.CodeBadRequest)
		e.fail(e.do("GET", "/api/v1/devices/999/perf", e.member, nil), 404, errs.CodeNotFound)
	})
}

// REQ-008 / REQ-009 / REQ-011 WebSocket
func TestWebSockets(t *testing.T) {
	e := newEnv(t)
	d1 := e.deviceID("S1")
	ctx := context.Background()

	t.Run("token 无效 4401；没有租约 4403", func(t *testing.T) {
		c, err := e.ws(fmt.Sprintf("/ws/devices/%d/control?token=bad&leaseId=1", d1))
		if err != nil {
			t.Fatal(err)
		}
		if code := readClose(c); code != stream.CloseUnauthorized {
			t.Fatal(code)
		}
		c, _ = e.ws(fmt.Sprintf("/ws/devices/%d/video?token=%s", d1, e.member))
		if code := readClose(c); code != stream.CloseNoLease {
			t.Fatal(code)
		}
		other := e.lease(e.admin, d1)
		c, _ = e.ws(fmt.Sprintf("/ws/devices/%d/control?token=%s&leaseId=%d", d1, e.member, other))
		if code := readClose(c); code != stream.CloseNoLease {
			t.Fatal("别人的租约应 4403：", code)
		}
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", other), e.admin, nil))
	})
	lid := e.lease(e.member, d1)
	t.Run("控制通道：seq+ACK，幂等键去重（scrcpy 不可用时走 adb input）", func(t *testing.T) {
		c, err := e.ws(fmt.Sprintf("/ws/devices/%d/control?token=%s&leaseId=%d", d1, e.member, lid))
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow()
		send := func(v any) {
			b, _ := json.Marshal(v)
			_ = c.Write(ctx, websocket.MessageText, b)
		}
		send(map[string]any{"seq": 1, "idem": "a1", "type": "tap", "x": 0.5, "y": 0.5})
		m := readJSON(t, c, func(m map[string]any) bool { return m["ack"] != nil })
		if m["ack"].(float64) != 1 || m["ok"] != true {
			t.Fatal(m)
		}
		if !e.fake.Called("input tap 540 1200") {
			t.Fatal("坐标换算不对", e.fake.Calls)
		}
		send(map[string]any{"seq": 1, "idem": "a1", "type": "tap", "x": 0.5, "y": 0.5})
		m = readJSON(t, c, func(m map[string]any) bool { return m["ack"] != nil })
		if m["dup"] != true {
			t.Fatal("重放应去重：", m)
		}
		send(map[string]any{"seq": 2, "idem": "a2", "type": "key", "key": "back"})
		m = readJSON(t, c, func(m map[string]any) bool { return m["ack"] != nil })
		if m["ok"] != true || !e.fake.Called("input keyevent 4") {
			t.Fatal(m)
		}
		send(map[string]any{"seq": 3, "idem": "a3", "type": "key", "key": "nope"})
		m = readJSON(t, c, func(m map[string]any) bool { return m["ack"] != nil })
		if m["ok"] != false {
			t.Fatal(m)
		}
	})
	t.Run("视频通道：投屏失败自动退到快照模式（JPEG）", func(t *testing.T) {
		c, err := e.ws(fmt.Sprintf("/ws/devices/%d/video?token=%s&leaseId=%d", d1, e.member, lid))
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow()
		readJSON(t, c, func(m map[string]any) bool { return m["type"] == "mode" && m["mode"] == "snapshot" })
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		for {
			typ, b, err := c.Read(cctx)
			if err != nil {
				t.Fatal(err)
			}
			if typ == websocket.MessageBinary {
				if b[0] != 0xFF || b[1] != 0xD8 {
					t.Fatal("应是 JPEG")
				}
				break
			}
		}
	})
	t.Run("租约释放后 5 秒内关掉通道（4403）", func(t *testing.T) {
		c, _ := e.ws(fmt.Sprintf("/ws/devices/%d/control?token=%s&leaseId=%d", d1, e.member, lid))
		readJSON(t, c, func(m map[string]any) bool { return m["type"] != nil })
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/leases/%d", lid), e.admin, nil))
		start := time.Now()
		if code := readClose(c); code != stream.CloseNoLease || time.Since(start) > 5*time.Second {
			t.Fatal(code)
		}
	})
	t.Run("logcat：按级别过滤", func(t *testing.T) {
		e.lease(e.member, d1)
		c, err := e.ws(fmt.Sprintf("/ws/devices/%d/logcat?token=%s&level=E", d1, e.member))
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow()
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_, b, err := c.Read(cctx)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), "boom error") || strings.Contains(string(b), "hello info") {
			t.Fatal(string(b))
		}
	})
	t.Run("events：token 无效 4401", func(t *testing.T) {
		c, _ := e.ws("/ws/events?token=bad")
		if code := readClose(c); code != stream.CloseUnauthorized {
			t.Fatal(code)
		}
	})
}
