// Package scheduler 自动化任务：Job / Run / RunItem、设备匹配、优先级队列、重试、取消、cron、
// 每台设备起 Appium 子进程执行脚本、JUnit 解析、CI Webhook 回调（REQ-015、REQ-016）。
package scheduler

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/store"
)

type Match struct {
	DeviceIDs []int64  `json:"deviceIds,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Brands    []string `json:"brands,omitempty"`
	MinSdk    int      `json:"minSdk,omitempty"`
	MaxSdk    int      `json:"maxSdk,omitempty"`
	Count     int      `json:"count,omitempty"`
}

type JobInput struct {
	Key         string            `json:"key"`
	Name        string            `json:"name"`
	ApkID       int64             `json:"apkId"`
	Command     string            `json:"command"`
	Workdir     string            `json:"workdir"`
	RepoURL     string            `json:"repoUrl"`
	Branch      string            `json:"branch"`
	Match       Match             `json:"match"`
	Params      map[string]string `json:"params"`
	Priority    int               `json:"priority"`
	Retries     *int              `json:"retries"`
	TimeoutSec  int               `json:"timeoutSec"`
	Cron        string            `json:"cron"`
	CallbackURL string            `json:"callbackUrl"`
}

type Job struct {
	ID          int64             `json:"id"`
	Key         string            `json:"key"`
	Name        string            `json:"name"`
	ApkID       int64             `json:"apkId"`
	Command     string            `json:"command"`
	Workdir     string            `json:"workdir"`
	RepoURL     string            `json:"repoUrl"`
	Branch      string            `json:"branch"`
	Match       Match             `json:"match"`
	Params      map[string]string `json:"params"`
	Priority    int               `json:"priority"`
	Retries     int               `json:"retries"`
	TimeoutSec  int               `json:"timeoutSec"`
	Cron        string            `json:"cron"`
	CallbackURL string            `json:"callbackUrl"`
	CreatedBy   string            `json:"createdBy"`
	CreatedAt   time.Time         `json:"createdAt"`
	UpdatedAt   time.Time         `json:"updatedAt"`
	NextRunAt   *time.Time        `json:"nextRunAt,omitempty"`
	LastRun     *RunSummary       `json:"lastRun,omitempty"`
}

var keyRe = regexp.MustCompile(`^[A-Za-z0-9_.\-]{1,64}$`)

func (in *JobInput) normalize() error {
	in.Key = strings.TrimSpace(in.Key)
	in.Name = strings.TrimSpace(in.Name)
	in.Command = strings.TrimSpace(in.Command)
	in.Cron = strings.TrimSpace(in.Cron)
	switch {
	case !keyRe.MatchString(in.Key):
		return errs.BadRequest("key 只能是 1~64 位字母、数字、_ . -")
	case in.Name == "":
		return errs.BadRequest("name 不能为空")
	case in.Command == "":
		return errs.BadRequest("command 不能为空")
	}
	if in.Priority == 0 {
		in.Priority = 3
	}
	if in.Priority < 1 || in.Priority > 5 {
		return errs.BadRequest("priority 1~5")
	}
	if in.Retries != nil && (*in.Retries < 0 || *in.Retries > 3) {
		return errs.BadRequest("retries 0~3")
	}
	if in.TimeoutSec == 0 {
		in.TimeoutSec = 1800
	}
	if in.TimeoutSec < 10 || in.TimeoutSec > 24*3600 {
		return errs.BadRequest("timeoutSec 10~86400")
	}
	if in.Cron != "" {
		if _, err := cron.ParseStandard(in.Cron); err != nil {
			return errs.BadRequest("cron 表达式不合法：%v", err)
		}
	}
	if in.CallbackURL != "" && !strings.HasPrefix(in.CallbackURL, "http://") && !strings.HasPrefix(in.CallbackURL, "https://") {
		return errs.BadRequest("callbackUrl 只支持 http / https")
	}
	if in.RepoURL == "" && in.Workdir != "" {
		if st, err := os.Stat(in.Workdir); err != nil || !st.IsDir() {
			return errs.BadRequest("工作目录不存在：%s", in.Workdir)
		}
	}
	if in.RepoURL != "" && in.Branch == "" {
		in.Branch = "main"
	}
	m := in.Match
	if m.MinSdk < 0 || m.MaxSdk < 0 || (m.MaxSdk > 0 && m.MinSdk > m.MaxSdk) || m.Count < 0 || m.Count > 30 {
		return errs.BadRequest("match 条件不合法（sdk 范围 / count 0~30）")
	}
	if in.Params == nil {
		in.Params = map[string]string{}
	}
	return nil
}

const jobCols = `id,key,name,apk_id,command,workdir,repo_url,branch,match,params,priority,retries,timeout_sec,cron,callback_url,created_by,created_at,updated_at`

func scanJob(sc interface{ Scan(...any) error }) (*Job, error) {
	var j Job
	var match, params, c, u string
	if err := sc.Scan(&j.ID, &j.Key, &j.Name, &j.ApkID, &j.Command, &j.Workdir, &j.RepoURL, &j.Branch, &match, &params, &j.Priority, &j.Retries, &j.TimeoutSec, &j.Cron, &j.CallbackURL, &j.CreatedBy, &c, &u); err != nil {
		return nil, err
	}
	store.FromJSON(match, &j.Match)
	j.Params = map[string]string{}
	store.FromJSON(params, &j.Params)
	j.CreatedAt, j.UpdatedAt = store.P(c), store.P(u)
	return &j, nil
}

func (s *Service) GetJob(id int64) (*Job, error) {
	j, err := scanJob(s.db.QueryRow(`SELECT `+jobCols+` FROM jobs WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("任务不存在")
	}
	if err != nil {
		return nil, err
	}
	s.decorate(j)
	return j, nil
}

func (s *Service) JobByKey(key string) (*Job, error) {
	j, err := scanJob(s.db.QueryRow(`SELECT `+jobCols+` FROM jobs WHERE key=?`, key))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("任务 %s 不存在", key)
	}
	return j, err
}

func (s *Service) decorate(j *Job) {
	s.mu.Lock()
	if id, ok := s.cronIDs[j.ID]; ok {
		next := s.cron.Entry(id).Next
		if !next.IsZero() {
			n := next.UTC()
			j.NextRunAt = &n
		}
	}
	s.mu.Unlock()
	if rs, _, _ := s.ListRuns(RunFilter{JobID: j.ID}, 0, 1); len(rs) > 0 {
		j.LastRun = rs[0]
	}
}

func (s *Service) ListJobs(offset, limit int) ([]*Job, int, error) {
	var total int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM jobs`).Scan(&total)
	rows, err := s.db.Query(`SELECT ` + jobCols + fmt.Sprintf(` FROM jobs ORDER BY id DESC LIMIT %d OFFSET %d`, limit, offset))
	if err != nil {
		return nil, 0, err
	}
	out := []*Job{}
	for rows.Next() {
		j, err := scanJob(rows)
		if err != nil {
			rows.Close()
			return nil, 0, err
		}
		out = append(out, j)
	}
	rows.Close()
	for _, j := range out {
		s.decorate(j)
	}
	return out, total, nil
}

func (s *Service) CreateJob(by string, in JobInput) (*Job, error) {
	if err := in.normalize(); err != nil {
		return nil, err
	}
	if err := s.checkApk(in.ApkID); err != nil {
		return nil, err
	}
	retries := 0
	if in.Retries != nil {
		retries = *in.Retries
	}
	now := store.Now()
	res, err := s.db.Exec(`INSERT INTO jobs(key,name,apk_id,command,workdir,repo_url,branch,match,params,priority,retries,timeout_sec,cron,callback_url,created_by,created_at,updated_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		in.Key, in.Name, in.ApkID, in.Command, in.Workdir, in.RepoURL, in.Branch, store.JSON(in.Match), store.JSON(in.Params), in.Priority, retries, in.TimeoutSec, in.Cron, in.CallbackURL, by, now, now)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errs.New(409, errs.CodeBadRequest, "key %s 已存在", in.Key)
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	s.schedule(id, in.Cron)
	return s.GetJob(id)
}

func (s *Service) UpdateJob(id int64, in JobInput) (*Job, error) {
	old, err := s.GetJob(id)
	if err != nil {
		return nil, err
	}
	if in.Retries == nil {
		r := old.Retries
		in.Retries = &r
	}
	if err := in.normalize(); err != nil {
		return nil, err
	}
	if err := s.checkApk(in.ApkID); err != nil {
		return nil, err
	}
	_, err = s.db.Exec(`UPDATE jobs SET key=?,name=?,apk_id=?,command=?,workdir=?,repo_url=?,branch=?,match=?,params=?,priority=?,retries=?,timeout_sec=?,cron=?,callback_url=?,updated_at=? WHERE id=?`,
		in.Key, in.Name, in.ApkID, in.Command, in.Workdir, in.RepoURL, in.Branch, store.JSON(in.Match), store.JSON(in.Params), in.Priority, *in.Retries, in.TimeoutSec, in.Cron, in.CallbackURL, store.Now(), id)
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errs.New(409, errs.CodeBadRequest, "key %s 已存在", in.Key)
		}
		return nil, err
	}
	s.schedule(id, in.Cron)
	return s.GetJob(id)
}

func (s *Service) DeleteJob(id int64) (*Job, error) {
	j, err := s.GetJob(id)
	if err != nil {
		return nil, err
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM runs WHERE job_id=? AND status IN ('queued','running')`, id).Scan(&n)
	if n > 0 {
		return nil, errs.New(409, errs.CodeBadRequest, "任务还有 %d 个 Run 在排队 / 执行，先取消再删除", n)
	}
	_, err = s.db.Exec(`DELETE FROM jobs WHERE id=?`, id)
	s.schedule(id, "")
	return j, err
}

func (s *Service) checkApk(id int64) error {
	if id == 0 {
		return nil
	}
	_, err := s.lib.Get(id)
	return err
}

// schedule 注册 / 取消 cron（服务器时区，默认 Asia/Shanghai）。
func (s *Service) schedule(jobID int64, spec string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id, ok := s.cronIDs[jobID]; ok {
		s.cron.Remove(id)
		delete(s.cronIDs, jobID)
	}
	if spec == "" {
		return
	}
	id, err := s.cron.AddFunc(spec, func() {
		if _, err := s.Trigger(TriggerOpts{JobID: jobID, Trigger: "cron"}); err != nil && !errors.Is(err, ErrCronSkipped) {
			s.bus.Publish("alert", map[string]any{"level": "warn", "message": fmt.Sprintf("定时任务 %d 触发失败：%s", jobID, errs.As(err).Msg)})
		}
	})
	if err == nil {
		s.cronIDs[jobID] = id
	}
}

func (s *Service) loadCron() {
	rows, err := s.db.Query(`SELECT id,cron FROM jobs WHERE cron!=''`)
	if err != nil {
		return
	}
	type jc struct {
		id   int64
		spec string
	}
	var list []jc
	for rows.Next() {
		var x jc
		if rows.Scan(&x.id, &x.spec) == nil {
			list = append(list, x)
		}
	}
	rows.Close()
	for _, x := range list {
		s.schedule(x.id, x.spec)
	}
}

// RunCronNow 测试用：立即执行某任务的 cron 回调（等价于到点触发）。
func (s *Service) RunCronNow(jobID int64) bool {
	s.mu.Lock()
	id, ok := s.cronIDs[jobID]
	s.mu.Unlock()
	if !ok {
		return false
	}
	s.cron.Entry(id).Job.Run()
	return true
}
