// Package lease 设备租约（独占）与预约（REQ-006、REQ-007）。
// 同一设备只有一个有效租约：SQLite 部分唯一索引 + 进程内互斥锁双保险。
package lease

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/VcStrong/device-cloud/internal/audit"
	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/store"
)

const (
	PurposeManual = "manual"
	PurposeGroup  = "group"
	PurposeBatch  = "batch"
	PurposeJob    = "job"
)

// 释放原因。
const (
	ReasonReleased    = "released"
	ReasonExpired     = "expired"
	ReasonForced      = "forced"
	ReasonOffline     = "device_offline"
	ReasonNoShow      = "reservation_no_show"
	ReasonReservation = "reservation_canceled"
	ReasonDone        = "done"
)

var purposeText = map[string]string{PurposeManual: "远程控制", PurposeGroup: "群控", PurposeBatch: "批量安装", PurposeJob: "自动化任务"}

var reasonText = map[string]string{
	ReasonReleased:    "已释放",
	ReasonExpired:     "租约已过期",
	ReasonForced:      "已被管理员释放",
	ReasonOffline:     "设备掉线超过宽限期，租约已释放",
	ReasonNoShow:      "预约开始后 15 分钟内没有打开设备，预约已自动取消",
	ReasonReservation: "预约已取消",
	ReasonDone:        "任务结束",
}

type Lease struct {
	ID            int64      `json:"id"`
	DeviceID      int64      `json:"deviceId"`
	Holder        string     `json:"holder"`
	HolderType    string     `json:"holderType"`
	HolderID      int64      `json:"holderId"`
	Purpose       string     `json:"purpose"`
	RefID         int64      `json:"refId,omitempty"`
	ReservationID int64      `json:"reservationId,omitempty"`
	NoRenew       bool       `json:"noRenew"`
	CreatedAt     time.Time  `json:"createdAt"`
	ExpiresAt     time.Time  `json:"expiresAt"`
	OpenedAt      *time.Time `json:"openedAt,omitempty"`
	ReleasedAt    *time.Time `json:"releasedAt,omitempty"`
	ReleaseReason string     `json:"releaseReason,omitempty"`
}

// Active 租约是否有效。
func (l *Lease) Active() bool { return l.ReleasedAt == nil }

type Rejection struct {
	DeviceID int64  `json:"deviceId"`
	Code     int    `json:"code"`
	Message  string `json:"message"`
}

type AcquireResult struct {
	Granted  []*Lease    `json:"granted"`
	Rejected []Rejection `json:"rejected"`
}

// ReleaseHook 租约释放后的回调（关控制通道、取消任务项等）。
type ReleaseHook func(l *Lease, reason string)

type Config struct {
	DefaultTTL time.Duration
	MaxTTL     time.Duration
	Grace      time.Duration
}

type Service struct {
	db    *store.DB
	dev   *device.Service
	bus   *events.Bus
	audit *audit.Service
	cfg   Config
	now   func() time.Time

	mu    sync.Mutex
	hooks []ReleaseHook
	// AfterRelease 自检：释放后回桌面（可替换，测试里置空）。
	AfterRelease func(deviceID int64)
}

func New(db *store.DB, dev *device.Service, bus *events.Bus, au *audit.Service, cfg Config) *Service {
	if cfg.DefaultTTL <= 0 {
		cfg.DefaultTTL = 30 * time.Minute
	}
	if cfg.MaxTTL <= 0 {
		cfg.MaxTTL = 8 * time.Hour
	}
	if cfg.Grace <= 0 {
		cfg.Grace = 60 * time.Second
	}
	s := &Service{db: db, dev: dev, bus: bus, audit: au, cfg: cfg, now: time.Now}
	s.AfterRelease = s.selfCheck
	return s
}

func (s *Service) SetClock(now func() time.Time) { s.now = now }

func (s *Service) OnRelease(h ReleaseHook) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hooks = append(s.hooks, h)
}

const leaseCols = `id,device_id,holder_name,holder_type,holder_id,purpose,ref_id,reservation_id,no_renew,created_at,expires_at,opened_at,released_at,release_reason`

func scanLease(sc interface{ Scan(...any) error }) (*Lease, error) {
	var l Lease
	var noRenew int
	var created, expires string
	var opened, released sql.NullString
	if err := sc.Scan(&l.ID, &l.DeviceID, &l.Holder, &l.HolderType, &l.HolderID, &l.Purpose, &l.RefID, &l.ReservationID, &noRenew, &created, &expires, &opened, &released, &l.ReleaseReason); err != nil {
		return nil, err
	}
	l.NoRenew = noRenew == 1
	l.CreatedAt = store.P(created)
	l.ExpiresAt = store.P(expires)
	l.OpenedAt = store.PN(opened)
	l.ReleasedAt = store.PN(released)
	return &l, nil
}

func (s *Service) Get(id int64) (*Lease, error) {
	l, err := scanLease(s.db.QueryRow(`SELECT `+leaseCols+` FROM leases WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("租约不存在")
	}
	return l, err
}

// ActiveFor 设备当前有效租约（没有返回 nil）。
func (s *Service) ActiveFor(deviceID int64) *Lease {
	l, err := scanLease(s.db.QueryRow(`SELECT `+leaseCols+` FROM leases WHERE device_id=? AND released_at IS NULL`, deviceID))
	if err != nil {
		return nil
	}
	return l
}

type ListFilter struct {
	HolderType string
	HolderID   int64
	DeviceID   int64
	ActiveOnly bool
}

func (s *Service) List(f ListFilter) ([]*Lease, error) {
	var w []string
	var a []any
	if f.HolderType != "" {
		w = append(w, "holder_type=? AND holder_id=?")
		a = append(a, f.HolderType, f.HolderID)
	}
	if f.DeviceID > 0 {
		w = append(w, "device_id=?")
		a = append(a, f.DeviceID)
	}
	if f.ActiveOnly {
		w = append(w, "released_at IS NULL")
	}
	q := `SELECT ` + leaseCols + ` FROM leases`
	if len(w) > 0 {
		q += " WHERE " + strings.Join(w, " AND ")
	}
	q += " ORDER BY id DESC LIMIT 200"
	rows, err := s.db.Query(q, a...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []*Lease{}
	for rows.Next() {
		l, err := scanLease(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func holderOf(p *auth.Principal) (typ string, id int64) {
	switch p.Type {
	case "token":
		return "token", p.TokenID
	case "user":
		return "user", p.ID
	default:
		return "system", 0
	}
}

// IsHolder 判断 p 是否是租约持有人。
func IsHolder(l *Lease, p *auth.Principal) bool {
	if p == nil {
		return false
	}
	t, id := holderOf(p)
	return l.HolderType == t && l.HolderID == id
}

// AcquireOpts 申请参数。
type AcquireOpts struct {
	Purpose string
	TTL     time.Duration
	Mode    string // all | partial
	RefID   int64
	IP      string
	// 由预约生成的租约
	ReservationID int64
	ExpiresAt     time.Time
}

// Acquire 申请租约（单台或多台，REQ-006）。
func (s *Service) Acquire(p *auth.Principal, deviceIDs []int64, o AcquireOpts) (*AcquireResult, error) {
	if len(deviceIDs) == 0 {
		return nil, errs.BadRequest("deviceIds 不能为空")
	}
	if _, ok := purposeText[o.Purpose]; !ok {
		return nil, errs.BadRequest("purpose 只能是 manual / group / batch / job")
	}
	if o.Mode == "" {
		o.Mode = "all"
	}
	if o.Mode != "all" && o.Mode != "partial" {
		return nil, errs.BadRequest("mode 只能是 all 或 partial")
	}
	if o.TTL <= 0 {
		o.TTL = s.cfg.DefaultTTL
	}
	if o.TTL > s.cfg.MaxTTL {
		return nil, errs.BadRequest("租约最长 %d 小时", int(s.cfg.MaxTTL.Hours()))
	}
	res := &AcquireResult{Granted: []*Lease{}, Rejected: []Rejection{}}
	seen := map[int64]bool{}

	s.mu.Lock()
	for _, id := range deviceIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		l, err := s.acquireOne(p, id, o)
		if err != nil {
			e := errs.As(err)
			res.Rejected = append(res.Rejected, Rejection{DeviceID: id, Code: e.Code, Message: e.Msg})
			if o.Mode == "all" {
				break
			}
			continue
		}
		res.Granted = append(res.Granted, l)
	}
	if o.Mode == "all" && len(res.Rejected) > 0 {
		for _, l := range res.Granted {
			_, _ = s.db.Exec(`UPDATE leases SET released_at=?, release_reason=? WHERE id=?`, store.T(s.now()), "rollback", l.ID)
		}
		granted := res.Granted
		res.Granted = []*Lease{}
		s.mu.Unlock()
		for _, l := range granted {
			s.dev.Refresh(l.DeviceID)
		}
		return res, s.rejectErr(res)
	}
	s.mu.Unlock()

	for _, l := range res.Granted {
		s.dev.Refresh(l.DeviceID)
		s.bus.Publish("lease.acquired", l)
		if p.Type != "system" {
			s.audit.Log(p, o.IP, "lease.acquire", l.DeviceID, fmt.Sprintf("leaseId=%d purpose=%s ttl=%ds", l.ID, l.Purpose, int(l.ExpiresAt.Sub(l.CreatedAt).Seconds())), "ok")
		}
	}
	if len(res.Granted) == 0 {
		return res, s.rejectErr(res)
	}
	return res, nil
}

func (s *Service) rejectErr(res *AcquireResult) error {
	r := res.Rejected[0]
	e := errs.New(409, r.Code, "%s", r.Message)
	if r.Code == errs.CodeNotFound {
		e.HTTP = 404
	}
	if len(res.Rejected) > 1 || len(res.Granted) > 0 {
		e.Msg = fmt.Sprintf("%d 台设备申请失败：%s", len(res.Rejected), r.Message)
	}
	e.Data = res
	return e
}

func (s *Service) acquireOne(p *auth.Principal, deviceID int64, o AcquireOpts) (*Lease, error) {
	if err := s.dev.Leasable(deviceID); err != nil {
		return nil, err
	}
	now := s.now()
	if cur := s.ActiveFor(deviceID); cur != nil {
		return nil, errs.LeaseConflict("设备正被 %s 使用（%s）", cur.Holder, purposeText[cur.Purpose])
	}
	// 预约开始前 5 分钟内，别人不能新租（REQ-007）。
	if o.ReservationID == 0 {
		if r := s.blockingReservation(deviceID, p, now); r != nil {
			return nil, errs.Reserved("设备已被 %s 预约（%s 开始），暂不能租用", r.Username, r.StartAt.Format(time.RFC3339))
		}
	}
	typ, hid := holderOf(p)
	exp := now.Add(o.TTL)
	if !o.ExpiresAt.IsZero() {
		exp = o.ExpiresAt
	}
	if o.ReservationID == 0 {
		exp = s.capByReservation(deviceID, p, exp)
	}
	res, err := s.db.Exec(`INSERT INTO leases(device_id,holder_type,holder_id,holder_name,purpose,ref_id,reservation_id,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		deviceID, typ, hid, p.HolderName(), o.Purpose, o.RefID, o.ReservationID, store.T(now), store.T(exp))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errs.LeaseConflict("设备正被其他人使用")
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return s.Get(id)
}

// Renew 续期（REQ-006）。
func (s *Service) Renew(p *auth.Principal, id int64, ttl time.Duration) (*Lease, error) {
	l, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	if !l.Active() {
		return nil, errs.LeaseConflict("租约已失效（%s）", reasonText[l.ReleaseReason])
	}
	if !IsHolder(l, p) {
		return nil, errs.Forbidden("只能续期自己的租约")
	}
	if l.NoRenew {
		return nil, errs.Reserved("设备已被他人预约，租约到期后不再续期")
	}
	if ttl <= 0 {
		ttl = s.cfg.DefaultTTL
	}
	if ttl > s.cfg.MaxTTL {
		return nil, errs.BadRequest("租约最长 %d 小时", int(s.cfg.MaxTTL.Hours()))
	}
	exp := s.now().Add(ttl)
	if exp.Before(l.ExpiresAt) {
		exp = l.ExpiresAt
	}
	if l.ReservationID == 0 {
		// 续期延长的部分不能越过别人下一个预约的开始时间（REQ-007）；但不会比原到期时间更早——
		// 原租约本来就越过预约的，到预约开始时按「通知双方、到期后不再续期、转给预约人」处理
		if capped := s.capByReservation(l.DeviceID, p, exp); capped.Before(exp) {
			exp = capped
			if exp.Before(l.ExpiresAt) {
				exp = l.ExpiresAt
			}
		}
	}
	if _, err := s.db.Exec(`UPDATE leases SET expires_at=? WHERE id=? AND released_at IS NULL`, store.T(exp), id); err != nil {
		return nil, err
	}
	l, _ = s.Get(id)
	s.dev.Refresh(l.DeviceID)
	s.bus.Publish("lease.renewed", l)
	return l, nil
}

// capByReservation 到期时间截到别人下一个预约的开始时间。
func (s *Service) capByReservation(deviceID int64, p *auth.Principal, exp time.Time) time.Time {
	now := s.now()
	for _, r := range s.queryRes(`device_id=? AND status IN ('pending','waiting') AND start_at<? AND end_at>?`, deviceID, store.T(exp), store.T(now)) {
		if p != nil && p.Type == "user" && r.UserID == p.ID {
			continue
		}
		if r.StartAt.Before(exp) {
			exp = r.StartAt
		}
	}
	return exp
}

// ReleaseOrphans 进程重启：任务 / 群控 / 批量的租约没有主人了，全部释放（REQ-003）。
func (s *Service) ReleaseOrphans(reason string) int {
	list := s.queryLeases(`released_at IS NULL AND purpose IN ('job','group','batch')`)
	for _, l := range list {
		s.release(l, reason)
	}
	return len(list)
}

// Release 主动释放；非本人只有 admin 能强制释放并写审计（REQ-006）。
func (s *Service) Release(p *auth.Principal, id int64, ip string) (*Lease, error) {
	l, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	if !l.Active() {
		return l, nil
	}
	reason := ReasonReleased
	if !IsHolder(l, p) {
		if !p.IsAdmin() {
			return nil, errs.Forbidden("只能释放自己的租约，强制释放需要管理员")
		}
		reason = ReasonForced
	}
	s.release(l, reason)
	action := "lease.release"
	if reason == ReasonForced {
		action = "lease.force_release"
	}
	s.audit.Log(p, ip, action, l.DeviceID, fmt.Sprintf("leaseId=%d holder=%s purpose=%s", l.ID, l.Holder, l.Purpose), "ok")
	return s.Get(id)
}

// ReleaseSystem 系统释放（任务结束、群控结束、批量安装结束等）。
func (s *Service) ReleaseSystem(id int64, reason string) {
	l, err := s.Get(id)
	if err != nil || !l.Active() {
		return
	}
	s.release(l, reason)
}

func (s *Service) release(l *Lease, reason string) {
	res, err := s.db.Exec(`UPDATE leases SET released_at=?, release_reason=? WHERE id=? AND released_at IS NULL`, store.T(s.now()), reason, l.ID)
	if err != nil {
		slog.Error("release lease", "id", l.ID, "err", err)
		return
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return
	}
	now := s.now().UTC()
	l.ReleasedAt = &now
	l.ReleaseReason = reason
	if l.ReservationID > 0 {
		st := "done"
		if reason == ReasonNoShow {
			st = "canceled"
		}
		_, _ = s.db.Exec(`UPDATE reservations SET status=? WHERE id=? AND status='active'`, st, l.ReservationID)
	}
	s.dev.Refresh(l.DeviceID)
	payload := map[string]any{"lease": l, "reason": reason, "message": reasonText[reason]}
	s.bus.Publish("lease.released", payload)
	if l.HolderType == "user" && reason != ReasonReleased {
		s.bus.PublishTo(l.HolderID, "lease.revoked", payload)
	}
	s.mu.Lock()
	hooks := append([]ReleaseHook(nil), s.hooks...)
	s.mu.Unlock()
	// 回调异步执行：关 WS（关闭握手）、停任务进程、踢出群控都可能耗时，不能拖住过期扫描（REQ-006 5 秒内关通道）
	for _, h := range hooks {
		lc := *l
		go h(&lc, reason)
	}
	if reason != ReasonOffline && s.AfterRelease != nil {
		go s.AfterRelease(l.DeviceID)
	}
}

// selfCheck 释放后自检：回桌面（REQ-006）。
func (s *Service) selfCheck(deviceID int64) {
	t, err := s.dev.Target(deviceID)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, _, _ = t.Client.Shell(ctx, t.AdbSerial, "input keyevent KEYCODE_HOME")
}

// Validate 校验 X-Lease-Id / WS leaseId：有效、属于这台设备、属于调用者（REQ-006/009）。
func (s *Service) Validate(p *auth.Principal, leaseID, deviceID int64) (*Lease, error) {
	if leaseID <= 0 {
		return nil, errs.LeaseConflict("没有租约，请先申请设备")
	}
	l, err := s.Get(leaseID)
	if err != nil {
		return nil, errs.LeaseConflict("租约不存在，请先申请设备")
	}
	if !l.Active() {
		return nil, errs.LeaseConflict("租约已失效（%s），请重新申请", reasonText[l.ReleaseReason])
	}
	if l.DeviceID != deviceID {
		return nil, errs.LeaseConflict("租约不属于这台设备")
	}
	if !IsHolder(l, p) {
		return nil, errs.LeaseConflict("设备正被 %s 使用（%s）", l.Holder, purposeText[l.Purpose])
	}
	return l, nil
}

// MarkOpened 记录预约人已打开设备（远程控制页连上视频 / 控制通道）。
func (s *Service) MarkOpened(id int64) {
	_, _ = s.db.Exec(`UPDATE leases SET opened_at=COALESCE(opened_at, ?) WHERE id=?`, store.T(s.now()), id)
}

// Tick 过期扫描、掉线宽限期、预约调度。每秒调一次。
func (s *Service) Tick() {
	now := s.now()
	// 1. 过期
	for _, l := range s.queryLeases(`released_at IS NULL AND expires_at<=?`, store.T(now)) {
		s.release(l, ReasonExpired)
		s.audit.Log(nil, "", "lease.expire", l.DeviceID, fmt.Sprintf("leaseId=%d holder=%s", l.ID, l.Holder), "ok")
	}
	// 2. 掉线超过宽限期（REQ-003）
	for _, l := range s.queryLeases(`released_at IS NULL AND device_id IN (SELECT id FROM devices WHERE conn_state!='online' AND offline_since IS NOT NULL AND offline_since<=?)`, store.T(now.Add(-s.cfg.Grace))) {
		s.release(l, ReasonOffline)
		s.audit.Log(nil, "", "lease.offline_release", l.DeviceID, fmt.Sprintf("leaseId=%d holder=%s", l.ID, l.Holder), "ok")
	}
	// 3. 预约
	s.tickReservations(now)
}

func (s *Service) queryLeases(where string, args ...any) []*Lease {
	rows, err := s.db.Query(`SELECT `+leaseCols+` FROM leases WHERE `+where, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []*Lease
	for rows.Next() {
		if l, err := scanLease(rows); err == nil {
			out = append(out, l)
		}
	}
	return out
}

// Run 后台循环。
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Tick()
		}
	}
}

// PurposeText 用途中文。
func PurposeText(p string) string { return purposeText[p] }

// ReasonText 释放原因中文。
func ReasonText(r string) string { return reasonText[r] }

// ActiveListForTest 测试用：所有有效租约 ID。
func (s *Service) ActiveListForTest() []int64 {
	var out []int64
	for _, l := range s.queryLeases(`released_at IS NULL`) {
		out = append(out, l.ID)
	}
	return out
}
