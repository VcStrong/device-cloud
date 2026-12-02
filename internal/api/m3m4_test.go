package api

import (
	"testing"

	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/errs"
)

func TestM3RBAC(t *testing.T) {
	e := newEnv(t)

	// 自助改密：原密码错 → 401；改成功后新密码可登录
	e.fail(e.do("POST", "/api/v1/auth/password", e.member, map[string]any{"oldPassword": "wrong", "newPassword": "newpass123"}), 401, errs.CodeUnauthorized)
	e.ok(e.do("POST", "/api/v1/auth/password", e.member, map[string]any{"oldPassword": "alice12345", "newPassword": "newpass123"}))
	e.login("alice", "newpass123")

	// admin 建 device_admin / guest，验证权限矩阵
	e.ok(e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": "da", "password": "deviceadmin123", "role": auth.RoleDeviceAdmin}))
	e.ok(e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": "ga", "password": "guest12345", "role": auth.RoleGuest}))
	da := e.login("da", "deviceadmin123")
	ga := e.login("ga", "guest12345")

	e.fail(e.do("GET", "/api/v1/users", da, nil), 403, errs.CodeForbidden) // device_admin 不管用户
	e.ok(e.do("GET", "/api/v1/devices", ga, nil))                        // guest 可读
	e.fail(e.do("POST", "/api/v1/leases", ga, map[string]any{"deviceIds": []int64{e.deviceID("S1")}, "purpose": "manual"}), 403, errs.CodeForbidden)

	// admin 重置密码 + 改角色 / 工作空间
	e.ok(e.do("PUT", "/api/v1/users/2/password", e.admin, map[string]any{"password": "resetpass123"}))
	e.login("alice", "resetpass123")
	e.ok(e.do("PATCH", "/api/v1/users/2", e.admin, map[string]any{"role": auth.RoleTester, "workspace": "team1"}))

	// API Token 轮换：旧失效、新可用
	tokResp := e.do("POST", "/api/v1/tokens", e.admin, map[string]any{"name": "rotate-me"})
	e.ok(tokResp)
	tok := tokResp.m()["token"].(string)
	rot := e.do("POST", "/api/v1/tokens/1/rotate", e.admin, map[string]any{})
	e.ok(rot)
	newTok := rot.m()["token"].(string)
	if newTok == tok {
		t.Fatal("轮换后 Token 应变化")
	}
	e.fail(e.do("GET", "/api/v1/devices", tok, nil), 401, errs.CodeUnauthorized)
	e.ok(e.do("GET", "/api/v1/devices", newTok, nil))

	// JWT 密钥轮换：旧 token 失效，返回新 token
	rk := e.do("POST", "/api/v1/auth/rotate-key", e.admin, map[string]any{})
	e.ok(rk)
	newAdmin := rk.m()["token"].(string)
	e.fail(e.do("GET", "/api/v1/devices", e.admin, nil), 401, errs.CodeUnauthorized)
	e.ok(e.do("GET", "/api/v1/devices", newAdmin, nil))
}

func TestM3SerialMasking(t *testing.T) {
	e := newEnv(t)
	e.ok(e.do("PATCH", "/api/v1/users/2", e.admin, map[string]any{"role": auth.RoleGuest}))
	ga := e.login("alice", "alice12345")
	rg := e.do("GET", "/api/v1/devices", ga, nil)
	e.ok(rg)
	var page Page
	rg.into(t, &page)
	items, _ := page.Items.([]any)
	found := false
	for _, it := range items {
		m := it.(map[string]any)
		if s, ok := m["serial"].(string); ok && s != "" {
			if s == "S1" || s == "S2" {
				t.Fatalf("guest 不应看到完整 serial：%s", s)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("应至少有一台设备")
	}
}

func TestM3LinkHealthAndProviders(t *testing.T) {
	e := newEnv(t)
	r := e.do("POST", "/api/v1/link/health", e.admin, map[string]any{"deviceId": e.deviceID("S1"), "rttMs": 500, "lossPct": 12, "webCodecs": true})
	e.ok(r)
	if r.m()["grade"] == nil || r.m()["policy"] == nil {
		t.Fatalf("应有 grade/policy：%s", r.Data)
	}
	if r.m()["policy"].(map[string]any)["mode"] != "snapshot" {
		t.Fatalf("差链路应转快照：%s", r.Data)
	}
	e.ok(e.do("GET", "/api/v1/providers/nodes", e.admin, nil))
	e.fail(e.do("GET", "/api/v1/providers/nodes", e.member, nil), 403, errs.CodeForbidden)
}

func TestM4AIAndKB(t *testing.T) {
	e := newEnv(t)

	r := e.do("POST", "/api/v1/ai/steps/generate", e.admin, map[string]any{"prompt": "点击(0.5,0.5)\n等待2秒\n返回"})
	e.ok(r)
	if r.m()["needConfirm"] != true {
		t.Fatal("AI 生成应需确认")
	}
	if len(r.m()["steps"].([]any)) != 3 {
		t.Fatalf("应 3 步：%s", r.Data)
	}
	e.ok(e.do("PATCH", "/api/v1/users/2", e.admin, map[string]any{"role": auth.RoleGuest}))
	ga := e.login("alice", "alice12345")
	e.fail(e.do("POST", "/api/v1/ai/steps/generate", ga, map[string]any{"prompt": "点击(0.5,0.5)"}), 403, errs.CodeForbidden)

	e.ok(e.do("POST", "/api/v1/ai/steps/1/confirm", e.admin, map[string]any{}))
	e.fail(e.do("POST", "/api/v1/ai/steps/1/confirm", e.admin, map[string]any{}), 400, errs.CodeBadRequest)

	e.ok(e.do("POST", "/api/v1/kb/sync-report", e.admin, map[string]any{"project": "群测平台", "key": "prd", "doc": map[string]any{"documentId": "d1", "version": "v2", "kind": "prd", "title": "登录"}}))
	e.ok(e.do("POST", "/api/v1/kb/sync-report", e.admin, map[string]any{"project": "群测平台", "key": "api", "doc": map[string]any{"documentId": "d2", "version": "v1", "kind": "api", "title": "接口"}}))
	ctx := e.do("GET", "/api/v1/kb/context/群测平台", e.admin, nil)
	e.ok(ctx)
	if ctx.m()["hardGate"] == true {
		t.Fatal("prd+api 齐全不应硬门禁")
	}
	srch := e.do("GET", "/api/v1/kb/search?q=登录&project=群测平台", e.admin, nil)
	e.ok(srch)
	if len(srch.m()["items"].([]any)) == 0 {
		t.Fatal("应检索到文档")
	}
	e.ok(e.do("POST", "/api/v1/kb/attach", e.admin, map[string]any{"documentId": "d1", "version": "v2", "entityType": "job", "entityId": 1, "base": ""}))
	e.fail(e.do("POST", "/api/v1/kb/attach", e.admin, map[string]any{"documentId": "d1", "version": "v3", "entityType": "job", "entityId": 1, "base": "v1"}), 409, errs.CodeLeaseConflict)

	tools := e.do("GET", "/api/v1/mcp/tools", e.admin, nil)
	e.ok(tools)
	if len(tools.m()["tools"].([]any)) < 4 {
		t.Fatal("应暴露至少 4 个工具")
	}
	call := e.do("POST", "/api/v1/mcp/call", e.admin, map[string]any{"name": "list_devices", "arguments": map[string]any{}})
	e.ok(call)
	if call.m()["devices"] == nil {
		t.Fatal("list_devices 应返回设备")
	}
	e.fail(e.do("POST", "/api/v1/mcp/call", e.admin, map[string]any{"name": "unknown", "arguments": map[string]any{}}), 400, errs.CodeBadRequest)

	h := e.do("GET", "/api/v1/kb/health", e.admin, nil)
	e.ok(h)
	if h.m()["configured"] != false {
		t.Fatal("测试环境未配置 KB 连接器")
	}
}

func TestM4Writeback(t *testing.T) {
	e := newEnv(t)
	tg := e.do("GET", "/api/v1/writeback/targets", e.admin, nil)
	e.ok(tg)
	if len(tg.m()["targets"].([]any)) != 0 {
		t.Fatal("未配置回写目标时应为空")
	}
	e.fail(e.do("POST", "/api/v1/runs/1/writeback", e.admin, map[string]any{"target": "zentao", "title": "x", "detail": "y"}), 400, errs.CodeBadRequest)
	logs := e.do("GET", "/api/v1/runs/1/writeback", e.admin, nil)
	e.ok(logs)
}
