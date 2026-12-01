package lease

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/store"
)

// 预约约束（REQ-007）。
const (
	ResMin    = 15 * time.Minute
	ResMax    = 8 * time.Hour
	ResAhead  = 7 * 24 * time.Hour
	ResBlock  = 5 * time.Minute
	ResNoShow = 15 * time.Minute
)

type Reservation struct {
	ID        int64     `json:"id"`
	DeviceID  int64     `json:"deviceId"`
	UserID    int64     `json:"userId"`
	Username  string    `json:"username"`
	StartAt   time.Time `json:"startAt"`
	EndAt     time.Time `json:"endAt"`
	Status    string    `json:"status"` // pending | waiting | active | done | canceled | expired
	LeaseID   int64     `json:"leaseId,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
}

const resCols = `id,device_id,user_id,username,start_at,end_at,status,lease_id,created_at`

func scanRes(sc interface{ Scan(...any) error }) (*Reservation, error) {
	var r Reservation
	var st, en, c string
	if err := sc.Scan(&r.ID, &r.DeviceID, &r.UserID, &r.Username, &st, &en, &r.Status, &r.LeaseID, &c); err != nil {
		return nil, err
	}
	r.StartAt, r.EndAt, r.CreatedAt = store.P(st), store.P(en), store.P(c)
	return &r, nil
}

func (s *Service) GetReservation(id int64) (*Reservation, error) {
	r, err := scanRes(s.db.QueryRow(`SELECT `+resCols+` FROM reservations WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("预约不存在")
	}
	return r, err
}

func (s *Service) queryRes(where string, args ...any) []*Reservation {
	rows, err := s.db.Query(`SELECT `+resCols+` FROM reservations WHERE `+where+` ORDER BY start_at`, args...)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []*Reservation{}
	for rows.Next() {
		if r, err := scanRes(rows); err == nil {
			out = append(out, r)
		}
	}
	return out
}

// ListReservations 预约列表；from/to 取与时间窗有交集的预约。
func (s *Service) ListReservations(deviceID int64, from, to time.Time) []*Reservation {
	w := []string{"1=1"}
	var a []any
	if deviceID > 0 {
		w = append(w, "device_id=?")
		a = append(a, deviceID)
	}
	if !from.IsZero() {
		w = append(w, "end_at>?")
		a = append(a, store.T(from))
	}
	if !to.IsZero() {
		w = append(w, "start_at<?")
		a = append(a, store.T(to))
	}
	return s.queryRes(strings.Join(w, " AND "), a...)
}

// blockingReservation 预约开始前 5 分钟起到结束，非预约人不能新租。
func (s *Service) blockingReservation(deviceID int64, p *auth.Principal, now time.Time) *Reservation {
	list := s.queryRes(`device_id=? AND status IN ('pending','waiting','active') AND start_at<=? AND end_at>?`, deviceID, store.T(now.Add(ResBlock)), store.T(now))
	for _, r := range list {
		if p.Type == "user" && r.UserID == p.ID {
			continue
		}
		return r
	}
	return nil
}

// Reserve 新建预约（REQ-007）。
func (s *Service) Reserve(p *auth.Principal, deviceID int64, start, end time.Time, ip string) (*Reservation, error) {
	if p.Type != "user" {
		return nil, errs.Forbidden("只有登录用户可以预约")
	}
	if _, err := s.dev.Get(deviceID); err != nil {
		return nil, err
	}
	now := s.now()
	start, end = start.UTC(), end.UTC()
	d := end.Sub(start)
	switch {
	case start.IsZero() || end.IsZero():
		return nil, errs.BadRequest("startAt / endAt 必填（RFC3339）")
	case d < ResMin:
		return nil, errs.BadRequest("预约最短 15 分钟")
	case d > ResMax:
		return nil, errs.BadRequest("预约最长 8 小时")
	case start.Before(now.Add(-time.Minute)):
		return nil, errs.BadRequest("预约开始时间不能早于现在")
	case start.After(now.Add(ResAhead)):
		return nil, errs.BadRequest("最多提前 7 天预约")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if c := s.queryRes(`device_id=? AND status IN ('pending','waiting','active') AND start_at<? AND end_at>?`, deviceID, store.T(end), store.T(start)); len(c) > 0 {
		return nil, errs.Reserved("和 %s 的预约时间重叠（%s ~ %s）", c[0].Username, c[0].StartAt.Format(time.RFC3339), c[0].EndAt.Format(time.RFC3339))
	}
	res, err := s.db.Exec(`INSERT INTO reservations(device_id,user_id,username,start_at,end_at,status,created_at) VALUES(?,?,?,?,?,?,?)`,
		deviceID, p.ID, p.Name, store.T(start), store.T(end), "pending", store.T(now))
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	s.audit.Log(p, ip, "reservation.create", deviceID, fmt.Sprintf("reservationId=%d %s~%s", id, start.Format(time.RFC3339), end.Format(time.RFC3339)), "ok")
	r, _ := s.GetReservation(id)
	s.bus.Publish("reservation.created", r)
	return r, nil
}

// CancelReservation 取消预约：本人或 admin。
func (s *Service) CancelReservation(p *auth.Principal, id int64, ip string) (*Reservation, error) {
	r, err := s.GetReservation(id)
	if err != nil {
		return nil, err
	}
	if !(p.Type == "user" && p.ID == r.UserID) && !p.IsAdmin() {
		return nil, errs.Forbidden("只能取消自己的预约")
	}
	switch r.Status {
	case "done", "canceled", "expired":
		return r, nil
	}
	_, _ = s.db.Exec(`UPDATE reservations SET status='canceled' WHERE id=?`, id)
	if r.LeaseID > 0 {
		s.ReleaseSystem(r.LeaseID, ReasonReservation)
	}
	s.clearNoRenew(r.DeviceID)
	s.audit.Log(p, ip, "reservation.cancel", r.DeviceID, fmt.Sprintf("reservationId=%d", id), "ok")
	r, _ = s.GetReservation(id)
	s.bus.Publish("reservation.canceled", r)
	return r, nil
}

func (s *Service) clearNoRenew(deviceID int64) {
	if len(s.queryRes(`device_id=? AND status='waiting'`, deviceID)) == 0 {
		_, _ = s.db.Exec(`UPDATE leases SET no_renew=0 WHERE device_id=? AND released_at IS NULL`, deviceID)
	}
}

func (s *Service) tickReservations(now time.Time) {
	nowS := store.T(now)
	// 过了结束时间还没开始的：过期
	for _, r := range s.queryRes(`status IN ('pending','waiting') AND end_at<=?`, nowS) {
		_, _ = s.db.Exec(`UPDATE reservations SET status='expired' WHERE id=?`, r.ID)
		s.clearNoRenew(r.DeviceID)
		s.bus.PublishTo(r.UserID, "reservation.expired", r)
	}
	// 到点：尝试生成租约
	for _, r := range s.queryRes(`status IN ('pending','waiting') AND start_at<=? AND end_at>?`, nowS, nowS) {
		s.startReservation(r, now)
	}
	// 预约生成的租约 15 分钟内没打开设备：自动取消并释放。从租约生成（预约人真正拿到设备）时开始算，
	// 不从预约开始时间算——预约人可能等了前一个占用人很久（REQ-007）。
	for _, r := range s.queryRes(`status='active'`) {
		l, err := s.Get(r.LeaseID)
		if err != nil || !l.Active() {
			_, _ = s.db.Exec(`UPDATE reservations SET status='done' WHERE id=? AND status='active'`, r.ID)
			continue
		}
		since := l.CreatedAt
		if r.StartAt.After(since) {
			since = r.StartAt // 预约人提前就占着设备：从预约开始算
		}
		if l.OpenedAt == nil && !now.Before(since.Add(ResNoShow)) {
			s.release(l, ReasonNoShow)
			_, _ = s.db.Exec(`UPDATE reservations SET status='canceled' WHERE id=?`, r.ID)
			s.audit.Log(nil, "", "reservation.no_show", r.DeviceID, fmt.Sprintf("reservationId=%d user=%s", r.ID, r.Username), "自动取消")
			s.bus.PublishTo(r.UserID, "reservation.canceled", map[string]any{"reservation": r, "message": reasonText[ReasonNoShow]})
		}
	}
}

func (s *Service) startReservation(r *Reservation, now time.Time) {
	p := &auth.Principal{Type: "user", ID: r.UserID, Name: r.Username, Role: auth.RoleMember}
	cur := s.ActiveFor(r.DeviceID)
	if cur != nil {
		if IsHolder(cur, p) {
			// 预约人本来就占着：直接把这个租约延到预约结束
			_, _ = s.db.Exec(`UPDATE leases SET expires_at=?, reservation_id=? WHERE id=?`, store.T(r.EndAt), r.ID, cur.ID)
			_, _ = s.db.Exec(`UPDATE reservations SET status='active', lease_id=? WHERE id=?`, cur.ID, r.ID)
			s.bus.PublishTo(r.UserID, "reservation.started", map[string]any{"reservation": r, "leaseId": cur.ID})
			return
		}
		if r.Status == "pending" {
			// 设备被别人占着：通知双方，原租约不再续期（REQ-007）
			_, _ = s.db.Exec(`UPDATE leases SET no_renew=1 WHERE id=?`, cur.ID)
			_, _ = s.db.Exec(`UPDATE reservations SET status='waiting' WHERE id=?`, r.ID)
			msg := map[string]any{"reservation": r, "deviceId": r.DeviceID, "holder": cur.Holder,
				"message": fmt.Sprintf("预约已开始，设备还被 %s 占用；原租约到期后不再续期，然后转给 %s", cur.Holder, r.Username)}
			s.bus.PublishTo(r.UserID, "reservation.waiting", msg)
			if cur.HolderType == "user" {
				s.bus.PublishTo(cur.HolderID, "reservation.waiting", msg)
			}
		}
		return
	}
	if s.dev.Leasable(r.DeviceID) != nil {
		if r.Status == "pending" {
			_, _ = s.db.Exec(`UPDATE reservations SET status='waiting' WHERE id=?`, r.ID)
			s.bus.PublishTo(r.UserID, "reservation.waiting", map[string]any{"reservation": r, "message": "预约已开始，但设备当前不可用，恢复后自动生成租约"})
		}
		return
	}
	res, err := s.Acquire(p, []int64{r.DeviceID}, AcquireOpts{Purpose: PurposeManual, ReservationID: r.ID, ExpiresAt: r.EndAt, TTL: r.EndAt.Sub(now)})
	if err != nil || len(res.Granted) == 0 {
		return
	}
	l := res.Granted[0]
	_, _ = s.db.Exec(`UPDATE reservations SET status='active', lease_id=? WHERE id=?`, l.ID, r.ID)
	r.Status, r.LeaseID = "active", l.ID
	s.bus.PublishTo(r.UserID, "reservation.started", map[string]any{"reservation": r, "lease": l, "message": "预约已开始，已为你生成租约"})
	s.bus.Publish("reservation.updated", r)
}
