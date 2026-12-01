package api

import (
	"fmt"
	"mime"
	"net/http"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/scheduler"
)

func (s *Server) listJobs(c *Ctx) (any, error) {
	page, size, off, err := pageParams(c.R)
	if err != nil {
		return nil, err
	}
	items, total, err := s.Scheduler.ListJobs(off, size)
	if err != nil {
		return nil, err
	}
	return Page{Items: items, Total: total, Page: page, PageSize: size}, nil
}

func (s *Server) createJob(c *Ctx) (any, error) {
	var in scheduler.JobInput
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("key=%s name=%s command=%s", in.Key, in.Name, in.Command)
	return s.Scheduler.CreateJob(c.P.HolderName(), in)
}

func (s *Server) getJob(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	return s.Scheduler.GetJob(id)
}

func (s *Server) updateJob(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	var in scheduler.JobInput
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("id=%d key=%s command=%s", id, in.Key, in.Command)
	return s.Scheduler.UpdateJob(id, in)
}

func (s *Server) deleteJob(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("id=%d", id)
	return s.Scheduler.DeleteJob(id)
}

func (s *Server) triggerJob(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Params map[string]string `json:"params"`
		ApkID  int64             `json:"apkId"`
	}
	if err := decodeOptional(c.R, &in); err != nil {
		return nil, err
	}
	runID, err := s.Scheduler.Trigger(scheduler.TriggerOpts{JobID: id, Trigger: "manual", Params: in.Params, ApkID: in.ApkID, By: c.P.HolderName()})
	c.AuditParams = fmt.Sprintf("jobId=%d runId=%d trigger=manual", id, runID)
	if err != nil {
		return nil, err
	}
	c.Status = http.StatusAccepted
	return map[string]any{"runId": runID}, nil
}

// ciHook CI 触发（API Token 鉴权，REQ-016）。
func (s *Server) ciHook(c *Ctx) (any, error) {
	// CI 用 API Token 调；登录用户只有 admin 能调（member 的 JWT 不行）
	// 契约只有 401 / 404：不是 API Token（也不是 admin）一律按「Token 不对」返回 401
	if c.P.Type != "token" && !c.P.IsAdmin() {
		c.AuditAction = "denied:job.trigger"
		return nil, errs.Unauthorized("CI 触发需要 API Token")
	}
	var in struct {
		JobKey      string            `json:"jobKey"`
		ApkURL      string            `json:"apkUrl"`
		ApkID       int64             `json:"apkId"`
		BuildNo     string            `json:"buildNo"`
		Params      map[string]string `json:"params"`
		CallbackURL string            `json:"callbackUrl"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if in.JobKey == "" {
		return nil, errs.BadRequest("jobKey 必填")
	}
	j, err := s.Scheduler.JobByKey(in.JobKey)
	if err != nil {
		c.AuditParams = "jobKey=" + in.JobKey
		return nil, err
	}
	runID, err := s.Scheduler.Trigger(scheduler.TriggerOpts{JobID: j.ID, Trigger: "ci", Params: in.Params, ApkID: in.ApkID, ApkURL: in.ApkURL,
		BuildNo: in.BuildNo, CallbackURL: in.CallbackURL, By: c.P.HolderName()})
	c.AuditParams = fmt.Sprintf("jobKey=%s runId=%d trigger=ci buildNo=%s apkUrl=%s", in.JobKey, runID, in.BuildNo, in.ApkURL)
	if err != nil {
		return nil, err
	}
	c.Status = http.StatusAccepted
	return map[string]any{"runId": runID, "reportUrl": s.Scheduler.ReportURL(runID)}, nil
}

func (s *Server) listRuns(c *Ctx) (any, error) {
	page, size, off, err := pageParams(c.R)
	if err != nil {
		return nil, err
	}
	f := scheduler.RunFilter{Status: c.R.URL.Query().Get("status")}
	switch f.Status {
	case "", scheduler.RunQueued, scheduler.RunRunning, scheduler.RunPassed, scheduler.RunFailed, scheduler.RunCanceled:
	default:
		return nil, errs.BadRequest("status 不合法")
	}
	if f.JobID, err = queryInt(c.R, "jobId"); err != nil {
		return nil, err
	}
	if f.From, err = queryTime(c.R, "from"); err != nil {
		return nil, err
	}
	if f.To, err = queryTime(c.R, "to"); err != nil {
		return nil, err
	}
	items, total, err := s.Scheduler.ListRuns(f, off, size)
	if err != nil {
		return nil, err
	}
	return Page{Items: items, Total: total, Page: page, PageSize: size}, nil
}

func (s *Server) getRun(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	return s.Reports.Run(id)
}

func (s *Server) cancelRun(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("runId=%d", id)
	return s.Scheduler.Cancel(id)
}

// artifact 下载证据；过期返回 404 / 40401「证据已过期」。
func (s *Server) artifact(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	a, f, err := s.Arts.Open(id)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, _ := f.Stat()
	ct := "application/octet-stream"
	switch a.Kind {
	case "screenshot":
		ct = "image/png"
		if len(a.Name) > 4 && (a.Name[len(a.Name)-4:] == ".jpg" || a.Name[len(a.Name)-5:] == ".jpeg") {
			ct = "image/jpeg"
		}
	case "video":
		ct = "video/mp4"
	case "logcat", "stdout":
		ct = "text/plain; charset=utf-8"
	case "junit":
		ct = "application/xml"
	}
	c.written = true
	c.W.Header().Set("Content-Type", ct)
	disp := "attachment"
	if c.R.URL.Query().Get("inline") == "1" {
		disp = "inline"
	}
	c.W.Header().Set("Content-Disposition", mime.FormatMediaType(disp, map[string]string{"filename": a.Name}))
	http.ServeContent(c.W, c.R, a.Name, st.ModTime(), f)
	return nil, nil
}
