package api

import (
	"fmt"

	"github.com/VcStrong/device-cloud/internal/auth"
)

// changePassword 自助改密（REQ-021）。
func (s *Server) changePassword(c *Ctx) (any, error) {
	var in struct {
		Old     string `json:"oldPassword"`
		New     string `json:"newPassword"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if err := s.Auth.ChangePassword(c.P.ID, in.Old, in.New); err != nil {
		return nil, err
	}
	c.AuditAction = "auth.password.change"
	c.AuditParams = fmt.Sprintf("user=%s", c.P.Name)
	return map[string]any{"ok": true}, nil
}

// resetPassword admin 重置他人密码（REQ-021）。
func (s *Server) resetPassword(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	var in struct{ Password string `json:"password"` }
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if err := s.Auth.ResetPassword(id, in.Password); err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("userId=%d", id)
	return map[string]any{"id": id}, nil
}

// updateUser 改角色 / 工作空间（REQ-021）。
func (s *Server) updateUser(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Role      string `json:"role"`
		Workspace string `json:"workspace"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if err := s.Auth.UpdateUser(id, in.Role, in.Workspace); err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("userId=%d role=%s workspace=%s", id, in.Role, in.Workspace)
	return s.Auth.GetUser(id)
}

// rotateKey 轮换 JWT 密钥：当前请求已鉴权通过，返回新 token 让调用方续上（REQ-021）。
func (s *Server) rotateKey(c *Ctx) (any, error) {
	if err := s.Auth.RotateJWTSecret(); err != nil {
		return nil, err
	}
	u, err := s.Auth.GetUser(c.P.ID)
	if err != nil {
		return nil, err
	}
	res, err := s.Auth.SignToken(u)
	if err != nil {
		return nil, err
	}
	c.AuditAction = "auth.key.rotate"
	return map[string]any{"ok": true, "token": res.Token, "expiresAt": res.ExpiresAt}, nil
}

// rotateToken 轮换 API Token（REQ-021）。
func (s *Server) rotateToken(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	plain, err := s.Auth.RotateToken(id)
	if err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("id=%d", id)
	return map[string]any{"id": id, "token": plain}, nil
}

// workspaces / roles 选项（REQ-021）。
func (s *Server) workspaces(c *Ctx) (any, error) {
	ws, err := s.Auth.ListWorkspaces()
	if err != nil {
		return nil, err
	}
	return map[string]any{"workspaces": ws, "roles": []map[string]string{
		{"role": auth.RoleAdmin, "text": auth.RoleText(auth.RoleAdmin)},
		{"role": auth.RoleMember, "text": auth.RoleText(auth.RoleMember)},
		{"role": auth.RoleDeviceAdmin, "text": auth.RoleText(auth.RoleDeviceAdmin)},
		{"role": auth.RoleTester, "text": auth.RoleText(auth.RoleTester)},
		{"role": auth.RoleGuest, "text": auth.RoleText(auth.RoleGuest)},
	}}, nil
}
