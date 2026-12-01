package api

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/VcStrong/device-cloud/internal/errs"
)

// REQ-001 登录、角色与 API Token
func TestAuth(t *testing.T) {
	e := newEnv(t)

	t.Run("登录成功返回 token 和用户", func(t *testing.T) {
		r := e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "admin", "password": "admin12345"})
		e.ok(r)
		m := r.m()
		if m["token"] == "" || m["expiresAt"] == nil || m["user"].(map[string]any)["role"] != "admin" {
			t.Fatalf("%v", m)
		}
		exp, _ := time.Parse(time.RFC3339, m["expiresAt"].(string))
		if d := time.Until(exp); d < 11*time.Hour || d > 13*time.Hour {
			t.Fatalf("默认 12 小时过期，got %v", d)
		}
	})
	t.Run("密码错 401 账号或密码错误，连错 5 次锁定 429", func(t *testing.T) {
		e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": "bob", "password": "bob123456", "role": "member"})
		for i := 0; i < 4; i++ {
			r := e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "bob", "password": "wrong"})
			e.fail(r, 401, errs.CodeUnauthorized)
			if r.Msg != "账号或密码错误" {
				t.Fatal(r.Msg)
			}
		}
		r := e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "bob", "password": "wrong"})
		e.fail(r, 429, errs.CodeTooMany)
		// 锁定期间正确密码也不行
		r = e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "bob", "password": "bob123456"})
		e.fail(r, 429, errs.CodeTooMany)
		if !e.auditHas("auth.login", "锁定") {
			t.Fatal("登录失败应写审计")
		}
	})
	t.Run("不存在的用户 401，缺参数 400", func(t *testing.T) {
		e.fail(e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "nobody", "password": "x"}), 401, errs.CodeUnauthorized)
		e.fail(e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": "admin"}), 400, errs.CodeBadRequest)
	})
	t.Run("me", func(t *testing.T) {
		r := e.do("GET", "/api/v1/auth/me", e.member, nil)
		e.ok(r)
		if r.m()["username"] != "alice" || r.m()["role"] != "member" {
			t.Fatal(string(r.Data))
		}
		e.fail(e.do("GET", "/api/v1/auth/me", "", nil), 401, errs.CodeUnauthorized)
		e.fail(e.do("GET", "/api/v1/auth/me", "garbage", nil), 401, errs.CodeUnauthorized)
	})
	t.Run("token 过期返回 401/40101", func(t *testing.T) {
		e.srv.Auth.SetClock(func() time.Time { return time.Now().Add(13 * time.Hour) })
		defer e.srv.Auth.SetClock(time.Now)
		e.fail(e.do("GET", "/api/v1/auth/me", e.member, nil), 401, errs.CodeUnauthorized)
	})
	t.Run("用户管理：admin 可以，member 403 并写审计", func(t *testing.T) {
		r := e.do("GET", "/api/v1/users?page=1&pageSize=10", e.admin, nil)
		e.ok(r)
		if r.m()["total"].(float64) < 2 {
			t.Fatal(string(r.Data))
		}
		e.fail(e.do("GET", "/api/v1/users", e.member, nil), 403, errs.CodeForbidden)
		e.fail(e.do("POST", "/api/v1/users", e.member, map[string]any{"username": "x", "password": "12345678", "role": "admin"}), 403, errs.CodeForbidden)
		if !e.auditHas("denied:user.create", "403") {
			t.Fatal("member 调 admin 接口应写审计")
		}
		e.fail(e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": "short", "password": "123", "role": "member"}), 400, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": "alice", "password": "12345678", "role": "member"}), 409, errs.CodeBadRequest)
		e.fail(e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": "r", "password": "12345678", "role": "root"}), 400, errs.CodeBadRequest)
	})
	t.Run("API Token：明文只返回一次，库里存哈希，删除后 401", func(t *testing.T) {
		r := e.do("POST", "/api/v1/tokens", e.admin, map[string]any{"name": "jenkins"})
		e.ok(r)
		plain := r.m()["token"].(string)
		id := int64(r.m()["id"].(float64))
		if !strings.HasPrefix(plain, "dct_") {
			t.Fatal(plain)
		}
		var hash string
		_ = e.srv.DB.QueryRow(`SELECT token_hash FROM api_tokens WHERE id=?`, id).Scan(&hash)
		if hash == plain || len(hash) != 64 {
			t.Fatal("应只存 sha256 哈希")
		}
		l := e.do("GET", "/api/v1/tokens", e.admin, nil)
		e.ok(l)
		if strings.Contains(string(l.Raw), plain) {
			t.Fatal("列表不能返回明文")
		}
		e.ok(e.do("GET", "/api/v1/devices", plain, nil))
		e.fail(e.do("GET", "/api/v1/tokens", e.member, nil), 403, errs.CodeForbidden)
		e.fail(e.do("POST", "/api/v1/tokens", e.admin, map[string]any{"name": ""}), 400, errs.CodeBadRequest)
		e.ok(e.do("DELETE", fmt.Sprintf("/api/v1/tokens/%d", id), e.admin, nil))
		e.fail(e.do("GET", "/api/v1/devices", plain, nil), 401, errs.CodeUnauthorized)
		e.fail(e.do("DELETE", fmt.Sprintf("/api/v1/tokens/%d", id), e.admin, nil), 404, errs.CodeNotFound)
		e.fail(e.do("DELETE", fmt.Sprintf("/api/v1/tokens/%d", id), e.member, nil), 403, errs.CodeForbidden)
		if !e.auditHas("token.create", "jenkins") || !e.auditHas("token.delete", "jenkins") {
			t.Fatal("Token 管理应写审计")
		}
	})
}

// REQ-018 审计、REQ-019 健康检查、REQ-020 通用约定
func TestAuditAndSystem(t *testing.T) {
	e := newEnv(t)
	d1 := e.deviceID("S1")
	e.lease(e.member, d1)

	t.Run("审计查询与筛选", func(t *testing.T) {
		r := e.do("GET", "/api/v1/audit-logs?actor=alice&action=lease&pageSize=5", e.admin, nil)
		e.ok(r)
		var p struct {
			Items []struct {
				Actor, Action string
				DeviceID      int64
				IP            string
			}
			Total int
		}
		r.into(t, &p)
		if p.Total == 0 || p.Items[0].Actor != "alice" || p.Items[0].Action != "lease.acquire" || p.Items[0].DeviceID != d1 || p.Items[0].IP == "" {
			t.Fatalf("%+v", p)
		}
		from := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
		r = e.do("GET", fmt.Sprintf("/api/v1/audit-logs?deviceId=%d&from=%s", d1, from), e.admin, nil)
		e.ok(r)
		if r.m()["total"].(float64) < 1 {
			t.Fatal(string(r.Data))
		}
		r = e.do("GET", "/api/v1/audit-logs?to=2000-01-01T00:00:00Z", e.admin, nil)
		e.ok(r)
		if r.m()["total"].(float64) != 0 {
			t.Fatal("时间筛选不对")
		}
		e.fail(e.do("GET", "/api/v1/audit-logs?from=bad", e.admin, nil), 400, errs.CodeBadRequest)
	})
	t.Run("导出 CSV", func(t *testing.T) {
		r := e.do("GET", "/api/v1/audit-logs?format=csv", e.admin, nil)
		if r.Status != 200 || !strings.Contains(r.Header.Get("Content-Type"), "text/csv") || !strings.Contains(string(r.Raw), "lease.acquire") {
			t.Fatalf("%d %s", r.Status, r.Raw)
		}
	})
	t.Run("member 打开审计 403", func(t *testing.T) {
		e.fail(e.do("GET", "/api/v1/audit-logs", e.member, nil), 403, errs.CodeForbidden)
	})
	t.Run("审计只追加：不能改、不能删", func(t *testing.T) {
		if _, err := e.srv.DB.Exec(`UPDATE audit_logs SET result='x'`); err == nil {
			t.Fatal("UPDATE 应失败")
		}
		if _, err := e.srv.DB.Exec(`DELETE FROM audit_logs`); err == nil {
			t.Fatal("180 天内 DELETE 应失败")
		}
	})
	t.Run("health", func(t *testing.T) {
		r := e.do("GET", "/api/v1/health", "", nil)
		e.ok(r)
		m := r.m()
		if m["adb"].(map[string]any)["ok"] != true || len(m["providers"].([]any)) != 1 {
			t.Fatal(string(r.Data))
		}
	})
	t.Run("分页上限与未知接口", func(t *testing.T) {
		e.fail(e.do("GET", "/api/v1/devices?pageSize=101", e.admin, nil), 400, errs.CodeBadRequest)
		e.fail(e.do("GET", "/api/v1/devices?page=0", e.admin, nil), 400, errs.CodeBadRequest)
		e.fail(e.do("GET", "/api/v1/nope", e.admin, nil), 404, errs.CodeNotFound)
	})
	t.Run("时间是 RFC3339 UTC", func(t *testing.T) {
		r := e.do("GET", fmt.Sprintf("/api/v1/devices/%d", d1), e.admin, nil)
		if !strings.Contains(string(r.Data), "Z\"") {
			t.Fatal(string(r.Data))
		}
	})
}
