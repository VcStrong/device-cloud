// RBAC 角色细分与权限矩阵（REQ-021 M3 权限审计）。
// admin 保留全部；device_admin 管设备/APK/群控但不管用户/Token；tester 看设备、跑任务；guest 只读。
package auth

// 角色（迁移后 users.role 不再有 CHECK 约束）。
const (
	RoleDeviceAdmin = "device_admin"
	RoleTester      = "tester"
	RoleGuest       = "guest"
)

// ValidRole 角色是否合法（含旧 admin/member）。
func ValidRole(role string) bool {
	switch role {
	case RoleAdmin, RoleMember, RoleDeviceAdmin, RoleTester, RoleGuest:
		return true
	}
	return false
}

// RoleText 中文显示。
func RoleText(role string) string {
	switch role {
	case RoleAdmin:
		return "管理员"
	case RoleMember:
		return "成员"
	case RoleDeviceAdmin:
		return "设备管理员"
	case RoleTester:
		return "测试员"
	case RoleGuest:
		return "访客"
	}
	return role
}

// 权限点。
const (
	PermUserManage   = "user.manage"    // 用户 / 角色 / 工作空间
	PermTokenManage  = "token.manage"   // API Token 管理
	PermAuditRead    = "audit.read"     // 审计日志
	PermDeviceWrite  = "device.write"   // 设备维护 / 分组 / 别名
	PermShell        = "shell"          // Shell
	PermJobWrite     = "job.write"      // 建 / 改自动化任务
	PermJobTrigger   = "job.trigger"    // 触发任务
	PermLease        = "lease"          // 申请 / 释放租约
	PermGroupCtl     = "groupctl"       // 群控编排
	PermAPK          = "apk"            // APK 库 / 批量安装
	PermReport       = "report.read"    // 报告
	PermLinkHealth   = "link.health"    // 链路健康（弱网）
	PermProviderNode = "provider.node"  // Provider 节点管理
	PermKBAdmin      = "kb.admin"       // KB 适配层配置 / 绑定
	PermMCP          = "mcp.call"       // MCP 接口
	PermWriteback    = "writeback"      // 报告回写配置
	PermAISteps      = "ai.steps"       // AI 生成测试步骤
	PermWireless     = "wireless.manage" // 无线配对 / 扫码注册 / 记忆设备管理
)

var rolePerms = map[string]map[string]bool{
	RoleAdmin: allPerms(),
	RoleMember: {
		PermLease: true, PermGroupCtl: true, PermJobTrigger: true, PermReport: true,
		PermLinkHealth: true, PermAISteps: true,
	},
	RoleDeviceAdmin: {
		PermDeviceWrite: true, PermShell: true, PermLease: true, PermGroupCtl: true,
		PermAPK: true, PermJobTrigger: true, PermReport: true, PermLinkHealth: true,
		PermProviderNode: true, PermWireless: true,
	},
	RoleTester: {
		PermLease: true, PermGroupCtl: true, PermJobTrigger: true, PermReport: true,
		PermLinkHealth: true, PermAISteps: true,
	},
	RoleGuest: {PermReport: true, PermLinkHealth: true},
}

func allPerms() map[string]bool {
	return map[string]bool{
		PermUserManage: true, PermTokenManage: true, PermAuditRead: true, PermDeviceWrite: true,
		PermShell: true, PermJobWrite: true, PermJobTrigger: true, PermLease: true,
		PermGroupCtl: true, PermAPK: true, PermReport: true, PermLinkHealth: true,
		PermProviderNode: true, PermKBAdmin: true, PermMCP: true, PermWriteback: true, PermAISteps: true, PermWireless: true,
	}
}

// Can 角色是否有某权限。未知角色一律无权（fail-closed）。
func Can(role, perm string) bool {
	return rolePerms[role][perm]
}

// CanSeeSerial 是否可看设备完整 serial（其余角色脱敏，REQ-021）。
func CanSeeSerial(role string) bool {
	return role == RoleAdmin || role == RoleDeviceAdmin
}

// MaskSerial 脱敏：保留前 4 后 2，中间星号。
func MaskSerial(s string) string {
	if len(s) <= 6 {
		return "****"
	}
	return s[:4] + "****" + s[len(s)-2:]
}
