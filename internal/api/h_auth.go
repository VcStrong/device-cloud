package api

import (
	"fmt"

	"github.com/VcStrong/device-cloud/internal/audit"
	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/errs"
)

func (s *Server) login(c *Ctx) (any, error) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if in.Username == "" || in.Password == "" {
		return nil, errs.BadRequest("账号和密码不能为空")
	}
	res, err := s.Auth.Login(in.Username, in.Password)
	actor := &auth.Principal{Type: "anonymous", Name: audit.SanitizeName(in.Username)}
	if err == nil {
		actor = &auth.Principal{Type: "user", ID: res.User.ID, Name: res.User.Username, Role: res.User.Role}
		s.Audit.Log(actor, c.IP, "auth.login", 0, "", "ok")
	} else {
		s.Audit.Log(actor, c.IP, "auth.login", 0, "", errs.As(err).Msg)
	}
	return res, err
}

func (s *Server) me(c *Ctx) (any, error) {
	if c.P.Type == "token" {
		return map[string]any{"id": c.P.ID, "username": c.P.HolderName(), "role": c.P.Role, "type": "token"}, nil
	}
	return s.Auth.GetUser(c.P.ID)
}

func (s *Server) listUsers(c *Ctx) (any, error) {
	page, size, off, err := pageParams(c.R)
	if err != nil {
		return nil, err
	}
	items, total, err := s.Auth.ListUsers(off, size)
	if err != nil {
		return nil, err
	}
	return Page{Items: items, Total: total, Page: page, PageSize: size}, nil
}

func (s *Server) createUser(c *Ctx) (any, error) {
	var in struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("username=%s role=%s", in.Username, in.Role)
	return s.Auth.CreateUser(in.Username, in.Password, in.Role)
}

func (s *Server) listTokens(c *Ctx) (any, error) { return s.Auth.ListTokens() }

func (s *Server) createToken(c *Ctx) (any, error) {
	var in struct {
		Name string `json:"name"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	c.AuditParams = "name=" + in.Name
	id, plain, err := s.Auth.CreateToken(c.P, in.Name)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id, "name": in.Name, "token": plain}, nil
}

func (s *Server) deleteToken(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	name, err := s.Auth.DeleteToken(id)
	c.AuditParams = fmt.Sprintf("id=%d name=%s", id, name)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": id}, nil
}

func (s *Server) auditLogs(c *Ctx) (any, error) {
	page, size, off, err := pageParams(c.R)
	if err != nil {
		return nil, err
	}
	q := c.R.URL.Query()
	f := audit.Filter{Actor: q.Get("actor"), Action: q.Get("action")}
	if f.DeviceID, err = queryInt(c.R, "deviceId"); err != nil {
		return nil, err
	}
	if f.From, err = queryTime(c.R, "from"); err != nil {
		return nil, err
	}
	if f.To, err = queryTime(c.R, "to"); err != nil {
		return nil, err
	}
	switch q.Get("format") {
	case "csv":
		c.W.Header().Set("Content-Type", "text/csv; charset=utf-8")
		c.W.Header().Set("Content-Disposition", `attachment; filename="audit-logs.csv"`)
		c.written = true
		return nil, s.Audit.WriteCSV(c.W, f)
	case "", "json":
	default:
		return nil, errs.BadRequest("format 只能是 json 或 csv")
	}
	items, total, err := s.Audit.Query(f, off, size)
	if err != nil {
		return nil, err
	}
	return Page{Items: items, Total: total, Page: page, PageSize: size}, nil
}
