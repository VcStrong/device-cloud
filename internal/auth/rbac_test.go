package auth

import (
	"strings"
	"testing"
)

func TestValidRole(t *testing.T) {
	for _, r := range []string{RoleAdmin, RoleMember, RoleDeviceAdmin, RoleTester, RoleGuest} {
		if !ValidRole(r) {
			t.Fatalf("%s 应合法", r)
		}
	}
	if ValidRole("hacker") {
		t.Fatal("未知角色应非法")
	}
}

func TestRolePermissions(t *testing.T) {
	if !Can(RoleAdmin, PermUserManage) || !Can(RoleAdmin, PermMCP) {
		t.Fatal("admin 应拥有全部权限")
	}
	if Can(RoleMember, PermUserManage) || Can(RoleMember, PermShell) {
		t.Fatal("member 不应管用户 / 跑 Shell")
	}
	if Can(RoleGuest, PermLease) || !Can(RoleGuest, PermReport) {
		t.Fatal("guest 应只读，不能申请租约")
	}
	if !Can(RoleDeviceAdmin, PermDeviceWrite) || Can(RoleDeviceAdmin, PermTokenManage) {
		t.Fatal("device_admin 应管设备不管 Token")
	}
	if !Can(RoleTester, PermAISteps) || Can(RoleTester, PermJobWrite) {
		t.Fatal("tester 应能 AI 生成步骤但不能建任务")
	}
	if Can("unknown", PermReport) {
		t.Fatal("未知角色 fail-closed")
	}
}

func TestMaskSerial(t *testing.T) {
	if got := MaskSerial("ABCDEF1234"); got != "ABCD****34" {
		t.Fatalf("脱敏结果 = %s", got)
	}
	if got := MaskSerial("short"); got != "****" {
		t.Fatalf("短 serial 应全遮蔽，got %s", got)
	}
	if strings.Contains(MaskSerial("ABCDEF1234"), "EF12") {
		t.Fatal("中间段不应泄露")
	}
}

func TestCanSeeSerial(t *testing.T) {
	if !CanSeeSerial(RoleAdmin) || !CanSeeSerial(RoleDeviceAdmin) {
		t.Fatal("admin/device_admin 应见完整 serial")
	}
	if CanSeeSerial(RoleMember) || CanSeeSerial(RoleTester) || CanSeeSerial(RoleGuest) {
		t.Fatal("其余角色应脱敏")
	}
}
