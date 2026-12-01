package api

import (
	"net/http"
	"strconv"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/groupctl"
)

func (s *Server) createGroupSession(c *Ctx) (any, error) {
	var in struct {
		DeviceIDs      []int64            `json:"deviceIds"`
		MasterDeviceID int64              `json:"masterDeviceId"`
		Settings       *groupctl.Settings `json:"settings"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	return s.Group.Create(c.P, in.DeviceIDs, in.MasterDeviceID, in.Settings, c.IP)
}

func (s *Server) getGroupSession(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	return s.Group.Get(id)
}

func (s *Server) endGroupSession(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	return s.Group.End(c.P, id, c.IP)
}

func (s *Server) executeGroup(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		TemplateID      int64           `json:"templateId"`
		TemplateVersion int             `json:"templateVersion"`
		Steps           []groupctl.Step `json:"steps"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	execID, err := s.Group.Execute(c.P, id, in.TemplateID, in.TemplateVersion, in.Steps, c.IP)
	if err != nil {
		return nil, err
	}
	c.Status = http.StatusAccepted
	return map[string]any{"sessionId": id, "executionId": execID}, nil
}

func (s *Server) listTemplates(c *Ctx) (any, error) { return s.Group.ListTemplates() }

func (s *Server) createTemplate(c *Ctx) (any, error) {
	var in groupctl.TemplateInput
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	c.AuditParams = "name=" + in.Name
	return s.Group.CreateTemplate(c.P.HolderName(), in)
}

func (s *Server) getTemplate(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	v := 0
	if q := c.R.URL.Query().Get("version"); q != "" {
		if v, err = strconv.Atoi(q); err != nil || v < 1 {
			return nil, errs.BadRequest("version 必须是正整数")
		}
	}
	t, err := s.Group.GetTemplate(id, v, true)
	if err != nil {
		return nil, err
	}
	if t.Deleted {
		return nil, errs.NotFound("模板不存在")
	}
	return t, nil
}

func (s *Server) updateTemplate(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	var in groupctl.TemplateInput
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	c.AuditParams = "id=" + strconv.FormatInt(id, 10)
	if in.RollbackTo > 0 {
		c.AuditParams += " rollbackTo=" + strconv.Itoa(in.RollbackTo)
	}
	return s.Group.UpdateTemplate(c.P.HolderName(), id, in)
}

func (s *Server) deleteTemplate(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	c.AuditParams = "id=" + strconv.FormatInt(id, 10)
	return s.Group.DeleteTemplate(id)
}
