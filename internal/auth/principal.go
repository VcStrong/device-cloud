package auth

import "context"

// Principal 当前调用者：登录用户、API Token 或系统。
type Principal struct {
	Type    string `json:"type"` // user | token | system
	ID      int64  `json:"id"`   // 用户 ID（token 时为创建 token 的用户）
	TokenID int64  `json:"tokenId,omitempty"`
	Name    string `json:"name"`
	Role    string `json:"role"`
}

func (p *Principal) IsAdmin() bool { return p != nil && p.Role == RoleAdmin }

// HolderName 租约 / 审计里展示的名字。
func (p *Principal) HolderName() string {
	if p == nil {
		return "system"
	}
	if p.Type == "token" {
		return "token:" + p.Name
	}
	return p.Name
}

const (
	RoleAdmin  = "admin"
	RoleMember = "member"
)

// System 系统内部操作者（调度、过期扫描等）。
var System = &Principal{Type: "system", Name: "system", Role: RoleAdmin}

type ctxKey struct{}

func With(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

func From(ctx context.Context) *Principal {
	p, _ := ctx.Value(ctxKey{}).(*Principal)
	return p
}
