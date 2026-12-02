package api

import (
	"fmt"
	"strings"

	"github.com/VcStrong/device-cloud/internal/ai"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/scheduler"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/kb"
	"github.com/VcStrong/device-cloud/internal/store"
)

// --- M4 AI 步骤（REQ-025）---

// aiGenerate 自然语言 → 步骤，存为待确认。
func (s *Server) aiGenerate(c *Ctx) (any, error) {
	var in struct{ Prompt string `json:"prompt"` }
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	r, err := ai.Generate(in.Prompt)
	if err != nil {
		return nil, err
	}
	steps := store.JSON(r.Steps)
	res, err := s.DB.Exec(`INSERT INTO ai_confirmations(username,prompt,steps,status,created_at) VALUES(?,?,?,?,?)`,
		c.P.Name, in.Prompt, steps, "pending", store.Now())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	c.AuditAction = "ai.steps.generate"
	c.AuditParams = fmt.Sprintf("steps=%d", len(r.Steps))
	r.ID = id
	return r, nil
}

// aiConfirm 人工确认：确认后返回步骤供调用方执行；未确认不允许执行（REQ-025）。
func (s *Server) aiConfirm(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	var steps, status, by string
	if err := s.DB.QueryRow(`SELECT steps,status,username FROM ai_confirmations WHERE id=?`, id).Scan(&steps, &status, &by); err != nil {
		return nil, errs.NotFound("生成记录不存在")
	}
	if status != "pending" {
		return nil, errs.BadRequest("该记录已%s", status)
	}
	if !c.P.IsAdmin() && by != c.P.Name {
		return nil, errs.Forbidden("只能确认自己生成的步骤")
	}
	if _, err := s.DB.Exec(`UPDATE ai_confirmations SET status='confirmed' WHERE id=?`, id); err != nil {
		return nil, err
	}
	c.AuditAction = "ai.steps.confirm"
	c.AuditParams = fmt.Sprintf("id=%d", id)
	return map[string]any{"id": id, "steps": jsonRaw(steps), "confirmed": true}, nil
}

// aiClusters 失败聚类。
func (s *Server) aiClusters(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	r, err := s.Reports.Run(id)
	if err != nil {
		return nil, err
	}
	items := []ai.ClusterItem{}
	for _, it := range r.Items {
		if it.Status == "failed" {
			items = append(items, ai.ClusterItem{DeviceLabel: it.DeviceLabel, OSVersion: it.OSVersion, Message: it.Message})
		}
	}
	return map[string]any{"clusters": ai.Cluster(items)}, nil
}

func jsonRaw(s string) any {
	var v any
	store.FromJSON(s, &v)
	return v
}

// --- M4 KB 适配层（REQ-026）---

func (s *Server) kbHealth(c *Ctx) (any, error) { return s.KB.Health(), nil }

func (s *Server) kbContext(c *Ctx) (any, error) {
	project := strings.TrimSpace(c.R.PathValue("project"))
	if project == "" {
		return nil, errs.BadRequest("project 不能为空")
	}
	return s.KB.Context(project)
}

func (s *Server) kbSearch(c *Ctx) (any, error) {
	q := strings.TrimSpace(c.R.URL.Query().Get("q"))
	project := strings.TrimSpace(c.R.URL.Query().Get("project"))
	docs, err := s.KB.Search(project, q)
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": docs}, nil
}

func (s *Server) kbAttach(c *Ctx) (any, error) {
	var in struct {
		kb.Doc
		EntityType string `json:"entityType"`
		EntityID   int64  `json:"entityId"`
		Base       string `json:"base"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if err := s.KB.Attach(in.Doc, in.EntityType, in.EntityID, in.Base); err != nil {
		return nil, err
	}
	c.AuditAction = "kb.attach"
	c.AuditParams = fmt.Sprintf("doc=%s v=%s entity=%s/%d", in.DocumentID, in.Version, in.EntityType, in.EntityID)
	return map[string]any{"ok": true}, nil
}

func (s *Server) kbSyncReport(c *Ctx) (any, error) {
	var in struct {
		Project string `json:"project"`
		Key     string `json:"key"`
		Doc     kb.Doc `json:"doc"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if in.Project == "" || in.Key == "" {
		return nil, errs.BadRequest("project / key 必填")
	}
	if err := s.KB.PutCache(in.Project, in.Key, in.Doc); err != nil {
		return nil, err
	}
	c.AuditAction = "kb.sync-report"
	c.AuditParams = fmt.Sprintf("project=%s key=%s", in.Project, in.Key)
	return map[string]any{"ok": true}, nil
}

// --- MCP Server（REQ-026 对外暴露）---

// mcpTools 工具清单（MCP tools/list 语义，简化为 JSON）。
func (s *Server) mcpTools(c *Ctx) (any, error) {
	return map[string]any{"tools": []map[string]any{
		{"name": "list_devices", "description": "查询设备列表（serial 脱敏）", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"status": map[string]any{"type": "string"}}}},
		{"name": "trigger_job", "description": "触发已有自动化任务", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"jobKey": map[string]any{"type": "string"}}}},
		{"name": "read_report", "description": "读取测试报告", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"runId": map[string]any{"type": "integer"}}}},
		{"name": "kb_search", "description": "检索知识库文档", "inputSchema": map[string]any{"type": "object", "properties": map[string]any{"q": map[string]any{"type": "string"}}}},
	}}, nil
}

// mcpCall 调用工具（简化 JSON-RPC：{name,arguments}）。
func (s *Server) mcpCall(c *Ctx) (any, error) {
	var in struct {
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	c.AuditAction = "mcp.call"
	c.AuditParams = in.Name
	switch in.Name {
	case "list_devices":
		f := device.Filter{}
		if st, ok := in.Arguments["status"].(string); ok {
			f.Status = st
		}
		items, _, err := s.Devices.List(f, 0, 100)
		if err != nil {
			return nil, err
		}
		maskSerials(c.P, items)
		return map[string]any{"devices": items}, nil
	case "trigger_job":
		key, _ := in.Arguments["jobKey"].(string)
		j, err := s.Scheduler.JobByKey(key)
		if err != nil {
			return nil, err
		}
		runID, err := s.Scheduler.Trigger(scheduler.TriggerOpts{JobID: j.ID, Trigger: "manual", By: c.P.HolderName()})
		if err != nil {
			return nil, err
		}
		return map[string]any{"runId": runID}, nil
	case "read_report":
		id := int64(0)
		if v, ok := in.Arguments["runId"].(float64); ok {
			id = int64(v)
		}
		return s.Reports.Run(id)
	case "kb_search":
		q, _ := in.Arguments["q"].(string)
		docs, err := s.KB.Search("", q)
		if err != nil {
			return nil, err
		}
		return map[string]any{"items": docs}, nil
	default:
		return nil, errs.BadRequest("未知工具：%s", in.Name)
	}
}

// --- M4 报告回写（REQ-027）---

func (s *Server) writebackTargets(c *Ctx) (any, error) {
	return map[string]any{"targets": s.Writeback.Targets()}, nil
}

func (s *Server) writebackSend(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Target string `json:"target"`
		Title  string `json:"title"`
		Detail string `json:"detail"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if err := s.Writeback.Send(id, in.Target, in.Title, in.Detail); err != nil {
		return nil, err
	}
	c.AuditAction = "writeback.send"
	c.AuditParams = fmt.Sprintf("runId=%d target=%s", id, in.Target)
	return map[string]any{"ok": true}, nil
}

func (s *Server) writebackLogs(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	logs, err := s.Writeback.Logs(id)
	if err != nil {
		return nil, err
	}
	return map[string]any{"items": logs}, nil
}
