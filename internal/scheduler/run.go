package scheduler

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/netguard"
	"github.com/VcStrong/device-cloud/internal/store"
)

// Run 状态。
const (
	RunQueued   = "queued"
	RunRunning  = "running"
	RunPassed   = "passed"
	RunFailed   = "failed"
	RunCanceled = "canceled"
)

// RunItem 状态。
const (
	ItemQueued  = "queued"
	ItemRunning = "running"
	ItemPass    = "pass"
	ItemFail    = "fail"
	ItemSkip    = "skip"
	ItemBlocked = "blocked"
	ItemCancel  = "cancel"
)

type RunSummary struct {
	ID         int64          `json:"id"`
	JobID      int64          `json:"jobId"`
	JobName    string         `json:"jobName"`
	Trigger    string         `json:"trigger"`
	BuildNo    string         `json:"buildNo"`
	Status     string         `json:"status"`
	Message    string         `json:"message"`
	Priority   int            `json:"priority"`
	CreatedBy  string         `json:"createdBy"`
	QueuedAt   time.Time      `json:"queuedAt"`
	StartedAt  *time.Time     `json:"startedAt"`
	FinishedAt *time.Time     `json:"finishedAt"`
	Counts     map[string]int `json:"counts"`
}

type TriggerOpts struct {
	JobID       int64
	Trigger     string // manual | cron | ci
	Params      map[string]string
	ApkID       int64
	ApkURL      string
	BuildNo     string
	CallbackURL string
	By          string
}

// ErrCronSkipped cron 到点时已有一次在排队，本次合并跳过。
var ErrCronSkipped = errors.New("cron skipped")

// Trigger 触发一次：生成 Run 和每个设备槽位的 RunItem，进入优先级队列（REQ-015）。
func (s *Service) Trigger(o TriggerOpts) (int64, error) {
	j, err := s.GetJob(o.JobID)
	if err != nil {
		return 0, err
	}
	params := map[string]string{}
	for k, v := range j.Params {
		params[k] = v
	}
	for k, v := range o.Params {
		params[k] = v
	}
	apkID := j.ApkID
	if o.ApkID > 0 {
		if _, err := s.lib.Get(o.ApkID); err != nil {
			return 0, err
		}
		apkID = o.ApkID
	}
	if o.ApkURL != "" {
		if !strings.HasPrefix(o.ApkURL, "http://") && !strings.HasPrefix(o.ApkURL, "https://") {
			return 0, errs.BadRequest("apkUrl 只支持 http / https")
		}
		apkID = 0
	}
	cb := j.CallbackURL
	if o.CallbackURL != "" {
		if !strings.HasPrefix(o.CallbackURL, "http://") && !strings.HasPrefix(o.CallbackURL, "https://") {
			return 0, errs.BadRequest("callbackUrl 只支持 http / https")
		}
		cb = o.CallbackURL
	}
	if o.Trigger == "" {
		o.Trigger = "manual"
	}
	if o.Trigger == "cron" {
		// cron 间隔比任务耗时短时不无限堆积：同一任务最多一个在跑 + 一个排队，再来的这次跳过（REQ-015）
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM runs WHERE job_id=? AND trigger='cron' AND status IN ('queued','running')`, j.ID).Scan(&n)
		if n >= 2 {
			s.audit.Log(nil, "", "job.cron_skip", 0, fmt.Sprintf("jobId=%d", j.ID), "上一次还没跑完且已有一次在排队，本次跳过")
			return 0, ErrCronSkipped
		}
	}
	if o.By == "" {
		o.By = o.Trigger
	}
	// 设备槽位：指定设备逐台固定；按条件且给了 count 取 N 台（调度时挑空闲的）；否则当前全部匹配设备
	var pins []int64
	if len(j.Match.DeviceIDs) > 0 {
		pins = j.Match.DeviceIDs
	} else if j.Match.Count > 0 {
		pins = make([]int64, j.Match.Count)
	} else {
		for _, d := range s.matching(j.Match, false) {
			pins = append(pins, d.ID)
		}
	}
	now := store.Now()
	status, msg := RunQueued, ""
	if len(pins) == 0 {
		status, msg = RunFailed, "没有匹配的设备"
	}
	var runID int64
	err = s.db.Tx(context.Background(), func(tx *sql.Tx) error {
		res, err := tx.Exec(`INSERT INTO runs(job_id,job_name,trigger,build_no,params,apk_id,apk_url,callback_url,priority,status,message,created_by,queued_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			j.ID, j.Name, o.Trigger, o.BuildNo, store.JSON(params), apkID, o.ApkURL, cb, j.Priority, status, msg, o.By, now)
		if err != nil {
			return err
		}
		runID, _ = res.LastInsertId()
		for i, pin := range pins {
			if _, err := tx.Exec(`INSERT INTO run_items(run_id,slot,pinned_device_id,attempt,status,queued_at) VALUES(?,?,?,1,?,?)`, runID, i, pin, ItemQueued, now); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if status == RunFailed {
		_, _ = s.db.Exec(`UPDATE runs SET finished_at=? WHERE id=?`, now, runID)
		s.finishRun(runID)
		return runID, nil
	}
	if o.ApkURL != "" {
		_, _ = s.db.Exec(`UPDATE runs SET message='正在下载 APK' WHERE id=?`, runID)
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.downloadApk(runID, o.ApkURL)
		}()
	}
	s.bus.Publish("run.progress", map[string]any{"runId": runID, "status": status})
	s.Kick()
	return runID, nil
}

// downloadApk CI 带 apkUrl：下载、存进 APK 库后再执行；失败时 Run 标失败（REQ-016）。
func (s *Service) downloadApk(runID int64, url string) {
	a, err := s.lib.Download(context.Background(), url)
	if err != nil {
		reason := netguard.Describe(err) // 不回显内部网络错误细节（SSRF 探测）
		if e := errs.As(err); e.Code != errs.CodeInternal {
			reason = e.Msg
		}
		_, _ = s.db.Exec(`UPDATE runs SET status=?, message=?, finished_at=? WHERE id=? AND status=?`, RunFailed, "APK 下载失败："+reason, store.Now(), runID, RunQueued)
		_, _ = s.db.Exec(`UPDATE run_items SET status=?, message='APK 下载失败' WHERE run_id=? AND status=?`, ItemBlocked, runID, ItemQueued)
		s.finishRun(runID)
		return
	}
	_, _ = s.db.Exec(`UPDATE runs SET apk_id=?, apk_url='', message='' WHERE id=?`, a.ID, runID)
	s.Kick()
}

// matching 按条件匹配设备（维护中的不参加，REQ-003/005）。onlyFree=true 时只要在线空闲的。
func (s *Service) matching(m Match, onlyFree bool) []*device.Device {
	list, _, err := s.dev.List(device.Filter{}, 0, 0)
	if err != nil {
		return nil
	}
	var out []*device.Device
	for _, d := range list {
		if d.Maintenance {
			continue
		}
		if onlyFree && d.Status != device.StatusIdle {
			continue
		}
		if !onlyFree && (d.Status == device.StatusOffline || d.Status == device.StatusUnauthorized || d.Status == device.StatusFault) {
			continue
		}
		if !MatchDevice(m, d) {
			continue
		}
		out = append(out, d)
	}
	return out
}

// MatchDevice 标签全部包含、品牌任一、SDK 范围。
func MatchDevice(m Match, d *device.Device) bool {
	if len(m.DeviceIDs) > 0 {
		for _, id := range m.DeviceIDs {
			if id == d.ID {
				return true
			}
		}
		return false
	}
	for _, t := range m.Tags {
		found := false
		for _, dt := range d.Tags {
			if dt == t {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if len(m.Brands) > 0 {
		ok := false
		for _, b := range m.Brands {
			if strings.EqualFold(b, d.Brand) {
				ok = true
				break
			}
		}
		if !ok {
			return false
		}
	}
	if m.MinSdk > 0 && d.SDK < m.MinSdk {
		return false
	}
	if m.MaxSdk > 0 && d.SDK > m.MaxSdk {
		return false
	}
	return true
}

type RunFilter struct {
	JobID    int64
	Status   string
	From, To time.Time
}

func (s *Service) ListRuns(f RunFilter, offset, limit int) ([]*RunSummary, int, error) {
	var w []string
	var a []any
	if f.JobID > 0 {
		w = append(w, "job_id=?")
		a = append(a, f.JobID)
	}
	if f.Status != "" {
		w = append(w, "status=?")
		a = append(a, f.Status)
	}
	if !f.From.IsZero() {
		w = append(w, "queued_at>=?")
		a = append(a, store.T(f.From))
	}
	if !f.To.IsZero() {
		w = append(w, "queued_at<=?")
		a = append(a, store.T(f.To))
	}
	where := ""
	if len(w) > 0 {
		where = " WHERE " + strings.Join(w, " AND ")
	}
	var total int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM runs`+where, a...).Scan(&total)
	rows, err := s.db.Query(`SELECT id,job_id,job_name,trigger,build_no,status,message,priority,created_by,queued_at,started_at,finished_at FROM runs`+where+fmt.Sprintf(` ORDER BY id DESC LIMIT %d OFFSET %d`, limit, offset), a...)
	if err != nil {
		return nil, 0, err
	}
	out := []*RunSummary{}
	for rows.Next() {
		r, err := scanRun(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		out = append(out, r)
	}
	rows.Close()
	for _, r := range out {
		r.Counts = s.counts(r.ID)
	}
	return out, total, nil
}

func scanRun(sc interface{ Scan(...any) error }) (*RunSummary, error) {
	var r RunSummary
	var q string
	var st, fin sql.NullString
	if err := sc.Scan(&r.ID, &r.JobID, &r.JobName, &r.Trigger, &r.BuildNo, &r.Status, &r.Message, &r.Priority, &r.CreatedBy, &q, &st, &fin); err != nil {
		return nil, err
	}
	r.QueuedAt, r.StartedAt, r.FinishedAt = store.P(q), store.PN(st), store.PN(fin)
	return &r, nil
}

func (s *Service) GetRun(id int64) (*RunSummary, error) {
	r, err := scanRun(s.db.QueryRow(`SELECT id,job_id,job_name,trigger,build_no,status,message,priority,created_by,queued_at,started_at,finished_at FROM runs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("Run 不存在")
	}
	if err != nil {
		return nil, err
	}
	r.Counts = s.counts(id)
	return r, nil
}

// counts 每个槽位最后一次尝试的状态计数。
func (s *Service) counts(runID int64) map[string]int {
	out := map[string]int{}
	rows, err := s.db.Query(`SELECT status FROM run_items i WHERE run_id=? AND attempt=(SELECT MAX(attempt) FROM run_items j WHERE j.run_id=i.run_id AND j.slot=i.slot)`, runID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var st string
		if rows.Scan(&st) == nil {
			out[st]++
		}
	}
	return out
}
