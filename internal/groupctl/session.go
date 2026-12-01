package groupctl

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coder/websocket"

	"github.com/VcStrong/device-cloud/internal/adb"
	"github.com/VcStrong/device-cloud/internal/apk"
	"github.com/VcStrong/device-cloud/internal/audit"
	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/devops"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/lease"
	"github.com/VcStrong/device-cloud/internal/report"
	"github.com/VcStrong/device-cloud/internal/store"
)

// TextInjector 输入非 ASCII 文本（由 stream 提供 scrcpy 剪贴板粘贴）。
type TextInjector func(ctx context.Context, deviceID int64, text string) error

type Service struct {
	db     *store.DB
	dev    *device.Service
	leases *lease.Service
	arts   *report.Artifacts
	lib    *apk.Library
	ops    *devops.Service
	bus    *events.Bus
	audit  *audit.Service
	Text   TextInjector

	mu       sync.Mutex
	sessions map[int64]*gsession
	wg       sync.WaitGroup
}

func New(db *store.DB, dev *device.Service, leases *lease.Service, arts *report.Artifacts, lib *apk.Library, ops *devops.Service, bus *events.Bus, au *audit.Service) *Service {
	s := &Service{db: db, dev: dev, leases: leases, arts: arts, lib: lib, ops: ops, bus: bus, audit: au, sessions: map[int64]*gsession{}}
	// 群控租约被释放（过期 / 掉线 / 强制释放）：这台踢出会话
	leases.OnRelease(func(l *lease.Lease, reason string) {
		if l.Purpose != lease.PurposeGroup {
			return
		}
		s.mu.Lock()
		gs := s.sessions[l.RefID]
		s.mu.Unlock()
		if gs != nil {
			gs.kick(l.DeviceID, lease.ReasonText(reason))
		}
	})
	return s
}

type devInfo struct {
	id       int64
	label    string
	model    string
	w, h     int
	at       time.Time
	shell    *adb.ShellSession
	leaseID  int64
	released bool
}

type gsession struct {
	s        *Service
	id       int64
	master   int64
	settings Settings
	by       *auth.Principal

	mu      sync.Mutex
	devs    map[int64]*devInfo
	order   []int64
	kicked  map[int64]string
	running bool
	cancel  context.CancelFunc
	ended   bool
	wsConns int
	stop    chan struct{}
}

type DeviceState struct {
	DeviceID int64  `json:"deviceId"`
	Label    string `json:"label"`
	LeaseID  int64  `json:"leaseId"`
	Active   bool   `json:"active"`
	Kicked   string `json:"kicked,omitempty"`
	Master   bool   `json:"master"`
}

type StepResult struct {
	ExecutionID int64            `json:"executionId"`
	StepIndex   int              `json:"stepIndex"`
	DeviceID    int64            `json:"deviceId"`
	Status      string           `json:"status"` // ok | failed | timeout | skipped
	Message     string           `json:"message"`
	Artifact    *report.Artifact `json:"artifact,omitempty"`
	At          time.Time        `json:"at"`
}

type Execution struct {
	ID              int64        `json:"id"`
	TemplateID      int64        `json:"templateId,omitempty"`
	TemplateVersion int          `json:"templateVersion,omitempty"`
	Steps           []Step       `json:"steps"`
	Settings        Settings     `json:"settings"`
	Status          string       `json:"status"` // running | done | stopped | canceled
	CreatedAt       time.Time    `json:"createdAt"`
	FinishedAt      *time.Time   `json:"finishedAt"`
	Results         []StepResult `json:"results"`
	FinalShots      []StepResult `json:"finalScreenshots"`
}

type SessionView struct {
	ID             int64             `json:"id"`
	MasterDeviceID int64             `json:"masterDeviceId"`
	Settings       Settings          `json:"settings"`
	Status         string            `json:"status"` // active | ended
	CreatedBy      string            `json:"createdBy"`
	CreatedAt      time.Time         `json:"createdAt"`
	EndedAt        *time.Time        `json:"endedAt"`
	Devices        []DeviceState     `json:"devices"`
	Selected       int               `json:"selected"`
	Active         int               `json:"active"`
	Running        bool              `json:"running"`
	Rejected       []lease.Rejection `json:"rejected,omitempty"`
	Executions     []Execution       `json:"executions"`
	SyncResults    []StepResult      `json:"syncResults"`
}

// Create 建群控会话：申请所有设备租约（能拿到的先拿；样机拿不到返回 409）（REQ-013）。
func (s *Service) Create(p *auth.Principal, deviceIDs []int64, master int64, st *Settings, ip string) (*SessionView, error) {
	settings, err := st.Normalized()
	if err != nil {
		return nil, err
	}
	if master <= 0 {
		return nil, errs.BadRequest("masterDeviceId 必填")
	}
	ids := []int64{master}
	for _, d := range deviceIDs {
		if d != master {
			ids = append(ids, d)
		}
	}
	if len(ids) > 30 {
		return nil, errs.BadRequest("群控最多 30 台")
	}
	res, err := s.db.Exec(`INSERT INTO group_sessions(master_device_id,device_ids,settings,status,created_by,created_at) VALUES(?,?,?,?,?,?)`,
		master, store.JSON(ids), store.JSON(settings), "active", p.HolderName(), store.Now())
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	ar, err := s.leases.Acquire(p, ids, lease.AcquireOpts{Purpose: lease.PurposeGroup, Mode: "partial", RefID: id, IP: ip})
	masterOK := false
	if ar != nil {
		for _, l := range ar.Granted {
			if l.DeviceID == master {
				masterOK = true
			}
		}
	}
	if err != nil || !masterOK {
		if ar != nil {
			for _, l := range ar.Granted {
				s.leases.ReleaseSystem(l.ID, lease.ReasonDone)
			}
		}
		_, _ = s.db.Exec(`UPDATE group_sessions SET status='ended', ended_at=? WHERE id=?`, store.Now(), id)
		if err != nil {
			return nil, err
		}
		var msg string
		for _, r := range ar.Rejected {
			if r.DeviceID == master {
				msg = r.Message
			}
		}
		e := errs.New(409, errs.CodeLeaseConflict, "样机不可用：%s", msg)
		e.Data = ar
		return nil, e
	}
	gs := &gsession{s: s, id: id, master: master, settings: settings, by: p, devs: map[int64]*devInfo{}, kicked: map[int64]string{}, stop: make(chan struct{})}
	for _, l := range ar.Granted {
		d, _ := s.dev.Get(l.DeviceID)
		info := &devInfo{id: l.DeviceID, leaseID: l.ID}
		if d != nil {
			info.label, info.model, info.w, info.h = d.Label(), d.Model, d.Width, d.Height
		}
		gs.devs[l.DeviceID] = info
		gs.order = append(gs.order, l.DeviceID)
	}
	for _, r := range ar.Rejected {
		gs.kicked[r.DeviceID] = r.Message
		gs.order = append(gs.order, r.DeviceID)
	}
	s.mu.Lock()
	s.sessions[id] = gs
	s.mu.Unlock()
	go gs.keepAlive()
	s.audit.Log(p, ip, "group.create", master, fmt.Sprintf("sessionId=%d devices=%v granted=%d", id, ids, len(ar.Granted)), "ok")
	v, err := s.Get(id)
	if v != nil {
		v.Rejected = ar.Rejected
	}
	return v, err
}

func (s *Service) live(id int64) *gsession {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

func (s *Service) activeSession(p *auth.Principal, id int64) (*gsession, error) {
	gs := s.live(id)
	if gs == nil {
		if _, err := s.Get(id); err != nil {
			return nil, err
		}
		return nil, errs.BadRequest("群控会话已结束")
	}
	if !p.IsAdmin() && !(gs.by.Type == p.Type && gs.by.ID == p.ID && gs.by.TokenID == p.TokenID) {
		return nil, errs.Forbidden("只能操作自己建的群控会话")
	}
	return gs, nil
}

// End 结束会话并释放所有群控租约（REQ-013）。
func (s *Service) End(p *auth.Principal, id int64, ip string) (*SessionView, error) {
	gs, err := s.activeSession(p, id)
	if err != nil {
		if errs.Is(err, errs.CodeBadRequest) {
			return s.Get(id) // 已结束：幂等
		}
		return nil, err
	}
	gs.end()
	s.audit.Log(p, ip, "group.end", gs.master, fmt.Sprintf("sessionId=%d", id), "ok")
	return s.Get(id)
}

func (gs *gsession) end() {
	gs.mu.Lock()
	if gs.ended {
		gs.mu.Unlock()
		return
	}
	gs.ended = true
	close(gs.stop)
	if gs.cancel != nil {
		gs.cancel()
	}
	var leases []int64
	var shells []*adb.ShellSession
	for _, d := range gs.devs {
		leases = append(leases, d.leaseID)
		if d.shell != nil {
			shells = append(shells, d.shell)
			d.shell = nil
		}
	}
	gs.mu.Unlock()
	// 锁外关 shell：Close 会杀进程，正在跑的 Run 立即返回，不会卡住广播
	for _, sh := range shells {
		sh.Close()
	}
	s := gs.s
	s.mu.Lock()
	delete(s.sessions, gs.id)
	s.mu.Unlock()
	for _, l := range leases {
		s.leases.ReleaseSystem(l, lease.ReasonDone)
	}
	_, _ = s.db.Exec(`UPDATE group_sessions SET status='ended', ended_at=? WHERE id=?`, store.Now(), gs.id)
	s.bus.Publish("group.ended", map[string]any{"sessionId": gs.id})
}

// releaseKicked 被踢出的设备截完最后一张图后释放群控租约，别人可以用（REQ-013）。
func (gs *gsession) releaseKicked() {
	gs.mu.Lock()
	var ids []int64
	for did := range gs.kicked {
		if d := gs.devs[did]; d != nil && !d.released {
			d.released = true
			ids = append(ids, d.leaseID)
		}
	}
	gs.mu.Unlock()
	for _, l := range ids {
		gs.s.leases.ReleaseSystem(l, lease.ReasonDone)
	}
}

func (gs *gsession) kick(deviceID int64, reason string) {
	gs.mu.Lock()
	if _, ok := gs.kicked[deviceID]; ok || gs.devs[deviceID] == nil {
		gs.mu.Unlock()
		return
	}
	gs.kicked[deviceID] = reason
	d := gs.devs[deviceID]
	sh := d.shell
	d.shell = nil
	gs.mu.Unlock()
	if sh != nil {
		sh.Close()
	}
	gs.s.bus.Publish("group.device_kicked", map[string]any{"sessionId": gs.id, "deviceId": deviceID, "reason": reason})
}

// RenewInterval 群控页面开着（同步 WS 连着）或正在编排执行时自动续期的间隔（REQ-006：每 60 秒）。
var RenewInterval = 60 * time.Second

// keepAlive 群控租约和单机一样默认 30 分钟：页面开着 / 执行中每 60 秒续期；页面关掉不续，租约到期自然释放；
// 所有租约都没了就结束会话（REQ-006/013）。
func (gs *gsession) keepAlive() {
	t := time.NewTicker(RenewInterval)
	defer t.Stop()
	for {
		select {
		case <-gs.stop:
			return
		case <-t.C:
		}
		gs.mu.Lock()
		active := gs.wsConns > 0 || gs.running
		gs.mu.Unlock()
		if active {
			gs.renewAll()
		}
		if !gs.anyLease() {
			gs.end()
			return
		}
	}
}

func (gs *gsession) renewAll() {
	for _, d := range gs.activeDevices(true) {
		_, _ = gs.s.leases.Renew(gs.by, d.leaseID, 0)
	}
}

func (gs *gsession) anyLease() bool {
	for _, d := range gs.participants() {
		if l, err := gs.s.leases.Get(d.leaseID); err == nil && l.Active() {
			return true
		}
	}
	return false
}

// participants 会话里拿到过租约的全部设备（含被踢出的）。
func (gs *gsession) participants() []*devInfo {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	var out []*devInfo
	for _, id := range gs.order {
		if d := gs.devs[id]; d != nil {
			out = append(out, d)
		}
	}
	return out
}

func (gs *gsession) isEnded() bool {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	return gs.ended
}

func (gs *gsession) activeDevices(includeMaster bool) []*devInfo {
	gs.mu.Lock()
	defer gs.mu.Unlock()
	var out []*devInfo
	for _, id := range gs.order {
		d := gs.devs[id]
		if d == nil {
			continue
		}
		if _, k := gs.kicked[id]; k {
			continue
		}
		if !includeMaster && id == gs.master {
			continue
		}
		out = append(out, d)
	}
	return out
}

// Get 会话详情与逐台逐步结果（REQ-013）。
func (s *Service) Get(id int64) (*SessionView, error) {
	var v SessionView
	var ids, settings, c string
	var ended sql.NullString
	err := s.db.QueryRow(`SELECT id,master_device_id,device_ids,settings,status,created_by,created_at,ended_at FROM group_sessions WHERE id=?`, id).
		Scan(&v.ID, &v.MasterDeviceID, &ids, &settings, &v.Status, &v.CreatedBy, &c, &ended)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("群控会话不存在")
	}
	if err != nil {
		return nil, err
	}
	v.CreatedAt, v.EndedAt = store.P(c), store.PN(ended)
	store.FromJSON(settings, &v.Settings)
	var all []int64
	store.FromJSON(ids, &all)
	v.Selected = len(all)
	gs := s.live(id)
	for _, did := range all {
		ds := DeviceState{DeviceID: did, Master: did == v.MasterDeviceID}
		if d, err := s.dev.Get(did); err == nil {
			ds.Label = d.Label()
		}
		if gs != nil {
			gs.mu.Lock()
			if d := gs.devs[did]; d != nil {
				ds.LeaseID = d.leaseID
				ds.Active = true
			}
			if k, ok := gs.kicked[did]; ok {
				ds.Active = false
				ds.Kicked = k
			}
			v.Running = gs.running
			gs.mu.Unlock()
		}
		if ds.Active {
			v.Active++
		}
		v.Devices = append(v.Devices, ds)
	}
	v.Executions = s.executions(id)
	v.SyncResults = s.results(id, 0, -1000)
	return &v, nil
}

func (s *Service) executions(sessionID int64) []Execution {
	rows, err := s.db.Query(`SELECT id,template_id,template_version,steps,settings,status,created_at,finished_at FROM group_executions WHERE session_id=? ORDER BY id`, sessionID)
	if err != nil {
		return nil
	}
	var out []Execution
	for rows.Next() {
		var e Execution
		var steps, settings, c string
		var fin sql.NullString
		if rows.Scan(&e.ID, &e.TemplateID, &e.TemplateVersion, &steps, &settings, &e.Status, &c, &fin) == nil {
			store.FromJSON(steps, &e.Steps)
			store.FromJSON(settings, &e.Settings)
			e.CreatedAt, e.FinishedAt = store.P(c), store.PN(fin)
			out = append(out, e)
		}
	}
	rows.Close()
	for i := range out {
		out[i].Results = s.results(sessionID, out[i].ID, 0)
		out[i].FinalShots = s.results(sessionID, out[i].ID, -1)
	}
	return out
}

// results stepFilter: >=0 普通步骤；-1 最后截图；-1000 同步模式（execution_id=0）。
func (s *Service) results(sessionID, execID int64, stepFilter int) []StepResult {
	q := `SELECT execution_id,step_index,device_id,status,message,artifact_id,at FROM group_step_results WHERE session_id=? AND execution_id=?`
	switch stepFilter {
	case -1:
		q += ` AND step_index=-1`
	case 0:
		q += ` AND step_index>=0`
	}
	q += ` ORDER BY id`
	rows, err := s.db.Query(q, sessionID, execID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []StepResult{}
	for rows.Next() {
		var r StepResult
		var aid int64
		var at string
		if rows.Scan(&r.ExecutionID, &r.StepIndex, &r.DeviceID, &r.Status, &r.Message, &aid, &at) == nil {
			r.At = store.P(at)
			if aid > 0 {
				r.Artifact, _ = s.arts.Get(aid)
			}
			out = append(out, r)
		}
	}
	return out
}

func (s *Service) saveResult(sessionID int64, r StepResult) {
	var aid int64
	if r.Artifact != nil {
		aid = r.Artifact.ID
	}
	_, _ = s.db.Exec(`INSERT INTO group_step_results(session_id,execution_id,step_index,device_id,status,message,artifact_id,at) VALUES(?,?,?,?,?,?,?,?)`,
		sessionID, r.ExecutionID, r.StepIndex, r.DeviceID, r.Status, r.Message, aid, store.T(r.At))
}

// Execute 编排模式：逐步广播（前端已二次确认，写审计）（REQ-013/014）。
func (s *Service) Execute(p *auth.Principal, id int64, templateID int64, templateVersion int, steps []Step, ip string) (int64, error) {
	gs, err := s.activeSession(p, id)
	if err != nil {
		return 0, err
	}
	settings := gs.settings
	if templateID > 0 {
		t, err := s.GetTemplate(templateID, templateVersion, false)
		if err != nil {
			return 0, err
		}
		if t.Deleted {
			return 0, errs.NotFound("模板已删除")
		}
		steps = t.Steps
		templateVersion = t.Version
		if st, err := t.Settings.Normalized(); err == nil {
			settings = st
		}
	}
	if err := ValidateSteps(steps, settings); err != nil {
		return 0, err
	}
	gs.mu.Lock()
	if gs.running {
		gs.mu.Unlock()
		return 0, errs.New(409, errs.CodeBadRequest, "上一次执行还没结束")
	}
	gs.running = true
	ctx, cancel := context.WithCancel(context.Background())
	gs.cancel = cancel
	gs.mu.Unlock()
	res, err := s.db.Exec(`INSERT INTO group_executions(session_id,template_id,template_version,steps,settings,status,created_at) VALUES(?,?,?,?,?,?,?)`,
		id, templateID, templateVersion, store.JSON(steps), store.JSON(settings), "running", store.Now())
	if err != nil {
		cancel()
		gs.mu.Lock()
		gs.running = false
		gs.mu.Unlock()
		return 0, err
	}
	execID, _ := res.LastInsertId()
	n := len(gs.activeDevices(true))
	s.audit.Log(p, ip, "group.execute", gs.master, fmt.Sprintf("sessionId=%d executionId=%d devices=%d steps=%d templateId=%d v%d", id, execID, n, len(steps), templateID, templateVersion), "accepted")
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		gs.runExecution(ctx, execID, steps, settings)
	}()
	return execID, nil
}

// Wait 测试用。
func (s *Service) Wait() { s.wg.Wait() }

func (gs *gsession) runExecution(ctx context.Context, execID int64, steps []Step, st Settings) {
	s := gs.s
	status := "done"
	defer func() {
		// 每台最后一张截图（方便比较差异，REQ-013）：失败 / 被踢出但租约还在的也截，
		// 会话已结束或租约已释放的不截（设备可能已经是别人的了）
		for _, d := range gs.participants() {
			r := StepResult{ExecutionID: execID, StepIndex: -1, DeviceID: d.id, Status: "ok", At: time.Now().UTC()}
			if l, err := s.leases.Get(d.leaseID); gs.isEnded() || err != nil || !l.Active() {
				r.Status, r.Message = "skipped", "群控租约已释放，没有截图"
				s.saveResult(gs.id, r)
				continue
			}
			sctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			a, err := gs.screenshot(sctx, d, execID)
			cancel()
			if err != nil {
				r.Status, r.Message = "failed", errs.As(err).Msg
			}
			r.Artifact = a
			s.saveResult(gs.id, r)
		}
		gs.releaseKicked()
		_, _ = s.db.Exec(`UPDATE group_executions SET status=?, finished_at=? WHERE id=?`, status, store.Now(), execID)
		gs.mu.Lock()
		gs.running = false
		gs.mu.Unlock()
		s.bus.Publish("group.execution_done", map[string]any{"sessionId": gs.id, "executionId": execID, "status": status})
	}()
	for i, step := range steps {
		if ctx.Err() != nil {
			status = "canceled"
			return
		}
		results := gs.broadcast(ctx, execID, i, step, st, true)
		failed := false
		for _, r := range results {
			s.saveResult(gs.id, r)
			s.bus.Publish("group.step", r)
			if r.Status != "ok" {
				failed = true
				if st.FailPolicy == "isolate" {
					gs.kick(r.DeviceID, fmt.Sprintf("第 %d 步失败：%s", i+1, r.Message))
				}
			}
		}
		if failed && st.FailPolicy == "stopAll" {
			status = "stopped"
			return
		}
		if len(gs.activeDevices(true)) == 0 {
			status = "stopped"
			return
		}
	}
}

// broadcast 在所有在会话中的设备上并发执行一步。
func (gs *gsession) broadcast(ctx context.Context, execID int64, idx int, step Step, st Settings, includeMaster bool) []StepResult {
	devs := gs.activeDevices(includeMaster && !step.ExcludeMaster)
	out := make([]StepResult, len(devs))
	sem := make(chan struct{}, st.Concurrency)
	var wg sync.WaitGroup
	timeout := time.Duration(st.StepTimeoutSec) * time.Second
	if step.Type == "wait" {
		timeout += time.Duration(step.DurationMs) * time.Millisecond
	}
	if step.Type == "install" {
		timeout += 5 * time.Minute
	}
	for i, d := range devs {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, d *devInfo) {
			defer wg.Done()
			defer func() { <-sem }()
			sctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			r := StepResult{ExecutionID: execID, StepIndex: idx, DeviceID: d.id, Status: "ok"}
			a, err := gs.runStep(sctx, d, step, *st.Normalize, execID)
			r.Artifact = a
			if err != nil {
				r.Status = "failed"
				r.Message = errs.As(err).Msg
				if sctx.Err() == context.DeadlineExceeded {
					r.Status, r.Message = "timeout", fmt.Sprintf("超过 %d 秒没完成", int(timeout.Seconds()))
				}
				if _, uerr := gs.s.dev.Target(d.id); uerr != nil {
					r.Status, r.Message = "failed", "设备掉线"
				}
			}
			r.At = time.Now().UTC()
			out[i] = r
		}(i, d)
	}
	wg.Wait()
	return out
}

// currentSize 当前方向下的屏幕尺寸（横屏时宽高互换），10 秒缓存。
func (gs *gsession) currentSize(ctx context.Context, d *devInfo, t *device.Target) (int, int) {
	gs.mu.Lock()
	if !d.at.IsZero() && time.Since(d.at) < 10*time.Second && d.w > 0 {
		w, h := d.w, d.h
		gs.mu.Unlock()
		return w, h
	}
	gs.mu.Unlock()
	w, h := t.Width, t.Height
	out, _, err := t.Client.Shell(ctx, t.AdbSerial, "dumpsys window displays | grep -m1 -o 'cur=[0-9]*x[0-9]*'")
	if err == nil {
		if g := curRe.FindStringSubmatch(out); g != nil {
			w, _ = strconv.Atoi(g[1])
			h, _ = strconv.Atoi(g[2])
		}
	}
	gs.mu.Lock()
	d.w, d.h, d.at = w, h, time.Now()
	gs.mu.Unlock()
	return w, h
}

var curRe = regexp.MustCompile(`cur=(\d+)x(\d+)`)

func (gs *gsession) shell(ctx context.Context, d *devInfo, t *device.Target, cmd string) (string, error) {
	gs.mu.Lock()
	if gs.ended {
		gs.mu.Unlock()
		return "", errors.New("群控会话已结束")
	}
	_, kicked := gs.kicked[d.id]
	sh := d.shell
	gs.mu.Unlock()
	if sh == nil || sh.Closed() {
		var err error
		sh, err = adb.StartShell(context.Background(), t.Client, t.AdbSerial)
		if err != nil {
			return "", err
		}
		gs.mu.Lock()
		if gs.ended {
			gs.mu.Unlock()
			sh.Close() // 建 shell 期间会话结束了：别泄漏子进程
			return "", errors.New("群控会话已结束")
		}
		if !kicked {
			d.shell = sh
		}
		gs.mu.Unlock()
		if kicked {
			defer sh.Close()
		}
	}
	out, code, err := sh.Run(ctx, cmd)
	if err != nil {
		return out, err
	}
	if code != 0 {
		return out, fmt.Errorf("命令执行失败（退出码 %d）：%s", code, strings.TrimSpace(out))
	}
	return out, nil
}

func (gs *gsession) runStep(ctx context.Context, d *devInfo, step Step, normalize bool, execID int64) (*report.Artifact, error) {
	t, err := gs.s.dev.Target(d.id)
	if err != nil {
		return nil, err
	}
	pt := func(x, y *float64) (int, int) {
		if !normalize {
			return int(*x), int(*y)
		}
		w, h := gs.currentSize(ctx, d, t)
		return int(*x*float64(w-1) + 0.5), int(*y*float64(h-1) + 0.5)
	}
	switch step.Type {
	case "tap":
		x, y := pt(step.X, step.Y)
		_, err = gs.shell(ctx, d, t, fmt.Sprintf("input tap %d %d", x, y))
	case "longPress":
		x, y := pt(step.X, step.Y)
		dur := step.DurationMs
		if dur <= 0 {
			dur = 800
		}
		_, err = gs.shell(ctx, d, t, fmt.Sprintf("input swipe %d %d %d %d %d", x, y, x, y, dur))
	case "swipe":
		x, y := pt(step.X, step.Y)
		x2, y2 := pt(step.X2, step.Y2)
		dur := step.DurationMs
		if dur <= 0 {
			dur = 300
		}
		_, err = gs.shell(ctx, d, t, fmt.Sprintf("input swipe %d %d %d %d %d", x, y, x2, y2, dur))
	case "key":
		_, err = gs.shell(ctx, d, t, fmt.Sprintf("input keyevent %d", keyCodes[step.Key]))
	case "text":
		if isASCII(step.Text) {
			_, err = gs.shell(ctx, d, t, "input text "+quote(strings.ReplaceAll(step.Text, " ", "%s")))
		} else if gs.s.Text != nil {
			err = gs.s.Text(ctx, d.id, step.Text)
		} else {
			err = errors.New("这台设备暂不能输入中文")
		}
	case "wait":
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Duration(step.DurationMs) * time.Millisecond):
		}
	case "screenshot":
		return gs.screenshot(ctx, d, execID)
	case "launchApp":
		if !devops.ValidPackage(step.Package) {
			return nil, errs.BadRequest("包名不合法")
		}
		out, e := gs.shell(ctx, d, t, "monkey -p "+step.Package+" -c android.intent.category.LAUNCHER 1")
		err = e
		if err == nil && (strings.Contains(out, "No activities found") || strings.Contains(out, "aborted")) {
			err = fmt.Errorf("启动失败：没找到 %s 的启动页（没装？）", step.Package)
		}
	case "install":
		a, e := gs.s.lib.Get(step.ApkID)
		if e != nil {
			return nil, e
		}
		_, err = gs.s.ops.Install(ctx, d.id, a.Path, true)
	}
	return nil, err
}

func (gs *gsession) screenshot(ctx context.Context, d *devInfo, execID int64) (*report.Artifact, error) {
	t, err := gs.s.dev.Target(d.id)
	if err != nil {
		return nil, err
	}
	png, err := t.Client.ExecOut(ctx, t.AdbSerial, "screencap -p")
	if err != nil || len(png) < 8 {
		return nil, errs.DeviceFailed("截图失败")
	}
	name := fmt.Sprintf("group-%d-%d-%d.png", gs.id, execID, d.id)
	return gs.s.arts.Save("group_session", gs.id, d.id, report.KindScreenshot, name, strings.NewReader(string(png)))
}

func isASCII(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII || r < 0x20 {
			return false
		}
	}
	return true
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// ServeSync 同步模式 WS（REQ-013）：客户端发 {seq, action:Step}；服务端逐台回 {seq,deviceId,status,message}，最后回 {seq,done:true}。
// RecheckInterval 同步 WS 复查登录态的间隔。
var RecheckInterval = 30 * time.Second

func (s *Service) ServeSync(w http.ResponseWriter, r *http.Request, p *auth.Principal, id int64, ip string, recheck func() error, authErr error) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer c.CloseNow()
	if authErr != nil {
		_ = c.Close(4401, errs.As(authErr).Msg)
		return
	}
	gs, err := s.activeSession(p, id)
	if err != nil {
		_ = c.Close(4403, errs.As(err).Msg)
		return
	}
	ctx := r.Context()
	gs.mu.Lock()
	gs.wsConns++
	gs.mu.Unlock()
	defer func() {
		gs.mu.Lock()
		gs.wsConns--
		gs.mu.Unlock()
	}()
	gs.renewAll() // 打开页面立即续一次
	var wmu sync.Mutex
	send := func(v any) {
		b, _ := json.Marshal(v)
		wmu.Lock()
		defer wmu.Unlock()
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = c.Write(wctx, websocket.MessageText, b)
	}
	// 定期复查登录态：Token 被删 / JWT 过期 / 用户被删就断开（不再广播、不再续期）（REQ-001）
	if recheck != nil {
		go func() {
			t := time.NewTicker(RecheckInterval)
			defer t.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-t.C:
					if err := recheck(); err != nil {
						_ = c.Close(4401, errs.As(err).Msg)
						return
					}
				}
			}
		}()
	}
	// 会话结束时关闭
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if s.live(id) == nil {
					_ = c.Close(4403, "群控会话已结束")
					return
				}
			}
		}
	}()
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			return
		}
		var msg struct {
			Seq    int64 `json:"seq"`
			Action Step  `json:"action"`
		}
		if err := json.Unmarshal(b, &msg); err != nil {
			send(map[string]any{"seq": 0, "status": "failed", "message": "消息格式错误"})
			continue
		}
		if err := msg.Action.Validate(*gs.settings.Normalize); err != nil {
			send(map[string]any{"seq": msg.Seq, "status": "failed", "message": errs.As(err).Msg, "done": true})
			continue
		}
		start := time.Now()
		results := gs.broadcast(ctx, 0, int(msg.Seq), msg.Action, gs.settings, true)
		okN := 0
		for _, r := range results {
			if r.Status == "ok" {
				okN++
			}
		}
		// 同步模式每个动作都写审计（含 install）（REQ-018）
		ab, _ := json.Marshal(msg.Action)
		s.audit.Log(p, ip, "group.sync", gs.master, fmt.Sprintf("sessionId=%d seq=%d action=%s devices=%d", id, msg.Seq, ab, len(results)), fmt.Sprintf("成功 %d / %d", okN, len(results)))
		for _, r := range results {
			s.saveResult(id, r)
			send(map[string]any{"seq": msg.Seq, "deviceId": r.DeviceID, "status": r.Status, "message": r.Message})
			if r.Status != "ok" && gs.settings.FailPolicy == "isolate" {
				gs.kick(r.DeviceID, r.Message)
			}
		}
		if gs.settings.FailPolicy == "isolate" {
			gs.releaseKicked() // 同步模式没有最后截图，踢出就释放
		}
		send(map[string]any{"seq": msg.Seq, "done": true, "elapsedMs": time.Since(start).Milliseconds(), "devices": len(results)})
		slog.Debug("group sync", "session", id, "step", describe(msg.Action), "ms", time.Since(start).Milliseconds())
	}
}
