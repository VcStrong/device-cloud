// Package device 设备中心：状态机、分组 / 标签 / 别名 / 维护、快照缓存（REQ-002～REQ-005）。
package device

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/VcStrong/device-cloud/internal/adb"
	"github.com/VcStrong/device-cloud/internal/audit"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/store"
)

// 状态（REQ-003）。
const (
	StatusOffline      = "offline"
	StatusUnauthorized = "unauthorized"
	StatusIdle         = "idle"
	StatusLeased       = "leased"
	StatusRunning      = "running"
	StatusMaintenance  = "maintenance"
	StatusFault        = "fault"
)

// 连接状态（Provider 上报）。
const (
	ConnOnline       = "online"
	ConnOffline      = "offline"
	ConnUnauthorized = "unauthorized"
	ConnFault        = "fault"
)

// StatusText 中文状态说明。
var StatusText = map[string]string{
	StatusOffline:      "离线",
	StatusUnauthorized: "待授权：请在手机上允许 USB 调试",
	StatusIdle:         "空闲",
	StatusLeased:       "租用中",
	StatusRunning:      "执行中",
	StatusMaintenance:  "维护",
	StatusFault:        "故障",
}

type LeaseInfo struct {
	ID        int64     `json:"id"`
	Holder    string    `json:"holder"`
	HolderID  int64     `json:"-"`
	Purpose   string    `json:"purpose"`
	ExpiresAt time.Time `json:"expiresAt"`
}

type Device struct {
	ID             int64      `json:"id"`
	Serial         string     `json:"serial"`
	ProviderID     int64      `json:"providerId"`
	AdbSerial      string     `json:"adbSerial"`
	Alias          string     `json:"alias"`
	Brand          string     `json:"brand"`
	Model          string     `json:"model"`
	AndroidVersion string     `json:"androidVersion"`
	SDK            int        `json:"sdk"`
	ABI            string     `json:"abi"`
	Width          int        `json:"width"`
	Height         int        `json:"height"`
	Battery        int        `json:"battery"`
	Charging       bool       `json:"charging"`
	Network        string     `json:"network"`
	Status         string     `json:"status"`
	StatusText     string     `json:"statusText"`
	Maintenance    bool       `json:"maintenance"`
	Tags           []string   `json:"tags"`
	GroupIDs       []int64    `json:"groupIds"`
	Lease          *LeaseInfo `json:"lease"`
	LastSeenAt     *time.Time `json:"lastSeenAt"`
	OfflineSince   *time.Time `json:"offlineSince,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`

	connState string
}

// Report Provider 上报的一台设备。
type Report struct {
	Serial         string `json:"serial"`    // 设备身份（ro.serialno），换 transport 不变
	AdbSerial      string `json:"adbSerial"` // 当前 adb 传输序列号
	State          string `json:"state"`     // online | offline | unauthorized | fault
	Full           bool   `json:"full"`      // true 表示带完整信息
	Brand          string `json:"brand,omitempty"`
	Model          string `json:"model,omitempty"`
	AndroidVersion string `json:"androidVersion,omitempty"`
	SDK            int    `json:"sdk,omitempty"`
	ABI            string `json:"abi,omitempty"`
	Width          int    `json:"width,omitempty"`
	Height         int    `json:"height,omitempty"`
	Battery        int    `json:"battery"`
	Charging       bool   `json:"charging"`
	Network        string `json:"network,omitempty"`
	HasPower       bool   `json:"hasPower"` // 本次带电量 / 网络
}

// Target 执行设备操作需要的信息。
type Target struct {
	ID        int64
	Serial    string
	AdbSerial string
	Width     int
	Height    int
	Status    string
	Model     string
	Client    adb.Client
}

type Service struct {
	db     *store.DB
	bus    *events.Bus
	audit  *audit.Service
	maxPer int

	mu      sync.RWMutex
	clients map[int64]adb.Client

	snap *snapCache
}

func New(db *store.DB, bus *events.Bus, au *audit.Service, maxPerProvider int) *Service {
	if maxPerProvider <= 0 {
		maxPerProvider = 30
	}
	s := &Service{db: db, bus: bus, audit: au, maxPer: maxPerProvider, clients: map[int64]adb.Client{}}
	s.snap = newSnapCache(s)
	return s
}

// SetClient 登记 Provider 的设备操作客户端。
func (s *Service) SetClient(providerID int64, c adb.Client) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c == nil {
		delete(s.clients, providerID)
		return
	}
	s.clients[providerID] = c
}

func (s *Service) client(providerID int64) adb.Client {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.clients[providerID]
}

const devCols = `d.id,d.serial,d.provider_id,d.adb_serial,d.conn_state,d.alias,d.brand,d.model,d.android_version,d.sdk,d.abi,d.width,d.height,d.battery,d.charging,d.network,d.status,d.maintenance,d.tags,d.last_seen_at,d.offline_since,d.created_at,
 l.id,l.holder_name,l.holder_id,l.purpose,l.expires_at`

const devFrom = ` FROM devices d LEFT JOIN leases l ON l.device_id=d.id AND l.released_at IS NULL`

func scanDevice(sc interface{ Scan(...any) error }) (*Device, error) {
	var (
		d                           Device
		charging, maint             int
		tags, created               string
		last, off                   sql.NullString
		lid, lhid                   sql.NullInt64
		lholder, lpurpose, lexpires sql.NullString
	)
	if err := sc.Scan(&d.ID, &d.Serial, &d.ProviderID, &d.AdbSerial, &d.connState, &d.Alias, &d.Brand, &d.Model, &d.AndroidVersion, &d.SDK, &d.ABI,
		&d.Width, &d.Height, &d.Battery, &charging, &d.Network, &d.Status, &maint, &tags, &last, &off, &created,
		&lid, &lholder, &lhid, &lpurpose, &lexpires); err != nil {
		return nil, err
	}
	d.Charging = charging == 1
	d.Maintenance = maint == 1
	d.Tags = []string{}
	store.FromJSON(tags, &d.Tags)
	d.LastSeenAt = store.PN(last)
	d.OfflineSince = store.PN(off)
	d.CreatedAt = store.P(created)
	d.StatusText = StatusText[d.Status]
	d.GroupIDs = []int64{}
	if lid.Valid {
		d.Lease = &LeaseInfo{ID: lid.Int64, Holder: lholder.String, HolderID: lhid.Int64, Purpose: lpurpose.String, ExpiresAt: store.P(lexpires.String)}
	}
	return &d, nil
}

func (s *Service) fillGroups(list []*Device) {
	if len(list) == 0 {
		return
	}
	idx := map[int64]*Device{}
	ids := make([]string, 0, len(list))
	for _, d := range list {
		idx[d.ID] = d
		ids = append(ids, fmt.Sprint(d.ID))
	}
	rows, err := s.db.Query(`SELECT device_id, group_id FROM device_group_members WHERE device_id IN (` + strings.Join(ids, ",") + `) ORDER BY group_id`)
	if err != nil {
		return
	}
	defer rows.Close()
	for rows.Next() {
		var did, gid int64
		if rows.Scan(&did, &gid) == nil {
			idx[did].GroupIDs = append(idx[did].GroupIDs, gid)
		}
	}
}

// Get 设备详情。
func (s *Service) Get(id int64) (*Device, error) {
	d, err := scanDevice(s.db.QueryRow(`SELECT `+devCols+devFrom+` WHERE d.id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("设备不存在")
	}
	if err != nil {
		return nil, err
	}
	s.fillGroups([]*Device{d})
	return d, nil
}

type Filter struct {
	Status         string
	Brand          string
	AndroidVersion string
	GroupID        int64
	Tag            string
	Q              string
}

func (f Filter) where() (string, []any) {
	var w []string
	var a []any
	if f.Status != "" {
		w = append(w, "d.status=?")
		a = append(a, f.Status)
	}
	if f.Brand != "" {
		w = append(w, "LOWER(d.brand)=LOWER(?)")
		a = append(a, f.Brand)
	}
	if f.AndroidVersion != "" {
		w = append(w, "(d.android_version=? OR d.android_version LIKE ?)")
		a = append(a, f.AndroidVersion, f.AndroidVersion+".%")
	}
	if f.GroupID > 0 {
		w = append(w, "EXISTS (SELECT 1 FROM device_group_members m WHERE m.device_id=d.id AND m.group_id=?)")
		a = append(a, f.GroupID)
	}
	if f.Tag != "" {
		w = append(w, "EXISTS (SELECT 1 FROM json_each(d.tags) WHERE value=?)")
		a = append(a, f.Tag)
	}
	if f.Q != "" {
		w = append(w, "(d.alias LIKE ? OR d.model LIKE ? OR d.serial LIKE ? OR d.adb_serial LIKE ?)")
		q := "%" + f.Q + "%"
		a = append(a, q, q, q, q)
	}
	if len(w) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(w, " AND "), a
}

// List 设备列表（REQ-004），limit<=0 表示不分页。
func (s *Service) List(f Filter, offset, limit int) ([]*Device, int, error) {
	where, args := f.where()
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM devices d`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	q := `SELECT ` + devCols + devFrom + where + ` ORDER BY d.id`
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d OFFSET %d", limit, offset)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []*Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, d)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}
	rows.Close()
	s.fillGroups(out)
	return out, total, nil
}

// Target 取设备操作目标；要求在线（离线 / 待授权返回 40902）。
func (s *Service) Target(id int64) (*Target, error) {
	d, err := s.Get(id)
	if err != nil {
		return nil, err
	}
	if d.connState != ConnOnline {
		return nil, errs.Unavailable("设备%s，无法操作", StatusText[d.Status])
	}
	c := s.client(d.ProviderID)
	if c == nil {
		return nil, errs.Unavailable("设备所在的 Provider 未连接")
	}
	return &Target{ID: d.ID, Serial: d.Serial, AdbSerial: d.AdbSerial, Width: d.Width, Height: d.Height, Status: d.Status, Model: d.Model, Client: c}, nil
}

// ConnState 连接状态与离线开始时间。
func (s *Service) ConnState(id int64) (string, time.Time) {
	var st string
	var off sql.NullString
	_ = s.db.QueryRow(`SELECT conn_state, offline_since FROM devices WHERE id=?`, id).Scan(&st, &off)
	if off.Valid {
		return st, store.P(off.String)
	}
	return st, time.Time{}
}

// Leasable 检查设备能否被租用（维护 / 离线 / 待授权 / 故障不可租，REQ-002/003/005）。
func (s *Service) Leasable(id int64) error {
	var conn string
	var maint int
	err := s.db.QueryRow(`SELECT conn_state, maintenance FROM devices WHERE id=?`, id).Scan(&conn, &maint)
	if errors.Is(err, sql.ErrNoRows) {
		return errs.NotFound("设备 %d 不存在", id)
	}
	if err != nil {
		return err
	}
	switch {
	case conn == ConnUnauthorized:
		return errs.Unavailable("设备待授权：请在手机上允许 USB 调试")
	case conn == ConnFault:
		return errs.Unavailable("设备故障，不可租用")
	case conn != ConnOnline:
		return errs.Unavailable("设备离线，不可租用")
	case maint == 1:
		return errs.Unavailable("设备维护中，不可租用")
	}
	return nil
}

// ComputeStatus 由连接状态、维护、租约推出对外状态。
func ComputeStatus(conn string, maintenance bool, leasePurpose string) string {
	switch conn {
	case ConnOffline, "":
		return StatusOffline
	case ConnUnauthorized:
		return StatusUnauthorized
	case ConnFault:
		return StatusFault
	}
	if maintenance {
		return StatusMaintenance
	}
	switch leasePurpose {
	case "":
		return StatusIdle
	case "job":
		return StatusRunning
	default:
		return StatusLeased
	}
}

// Refresh 重新计算设备状态，变化时推事件。
func (s *Service) Refresh(id int64) {
	var conn, old string
	var maint int
	var purpose sql.NullString
	err := s.db.QueryRow(`SELECT d.conn_state,d.maintenance,d.status,l.purpose FROM devices d LEFT JOIN leases l ON l.device_id=d.id AND l.released_at IS NULL WHERE d.id=?`, id).
		Scan(&conn, &maint, &old, &purpose)
	if err != nil {
		return
	}
	st := ComputeStatus(conn, maint == 1, purpose.String)
	if st != old {
		_, _ = s.db.Exec(`UPDATE devices SET status=? WHERE id=?`, st, id)
	}
	s.publishStatus(id)
}

func (s *Service) publishStatus(id int64) {
	if d, err := s.Get(id); err == nil {
		s.bus.Publish("device.status", d)
	}
}

// Running 返回某 Provider 下执行中设备的身份序列号（心跳加速用）。
func (s *Service) Running(providerID int64) []string {
	rows, err := s.db.Query(`SELECT serial FROM devices WHERE provider_id=? AND status=?`, providerID, StatusRunning)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []string{}
	for rows.Next() {
		var s string
		if rows.Scan(&s) == nil {
			out = append(out, s)
		}
	}
	return out
}

// Apply 处理 Provider 上报的一台设备（REQ-002/003）。
func (s *Service) Apply(providerID int64, r Report) (int64, error) {
	if r.Serial == "" {
		return 0, errors.New("empty serial")
	}
	now := store.Now()
	var (
		id      int64
		oldConn string
	)
	err := s.db.QueryRow(`SELECT id, conn_state FROM devices WHERE provider_id=? AND serial=?`, providerID, r.Serial).Scan(&id, &oldConn)
	if errors.Is(err, sql.ErrNoRows) {
		if r.State == ConnOffline {
			return 0, nil
		}
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM devices WHERE provider_id=? AND conn_state!='offline'`, providerID).Scan(&n)
		if n >= s.maxPer {
			s.bus.Publish("alert", map[string]any{"level": "warn", "message": fmt.Sprintf("Provider 设备数已达上限 %d 台，设备 %s 未接入", s.maxPer, r.Serial)})
			return 0, errs.BadRequest("超过单个 Provider 设备上限")
		}
		res, err := s.db.Exec(`INSERT INTO devices(serial,provider_id,adb_serial,conn_state,created_at,last_seen_at) VALUES(?,?,?,?,?,?)`,
			r.Serial, providerID, r.AdbSerial, r.State, now, now)
		if err != nil {
			return 0, err
		}
		id, _ = res.LastInsertId()
		oldConn = ""
	} else if err != nil {
		return 0, err
	}

	sets := []string{"conn_state=?"}
	args := []any{r.State}
	if r.AdbSerial != "" {
		sets = append(sets, "adb_serial=?")
		args = append(args, r.AdbSerial)
	}
	// 只有 online 才清掉离线计时；离线 / 待授权 / 故障都从离开 online 那一刻起算宽限期（REQ-003）
	if r.State == ConnOnline {
		sets = append(sets, "last_seen_at=?", "offline_since=NULL")
		args = append(args, now)
	} else {
		if r.State != ConnOffline {
			sets = append(sets, "last_seen_at=?")
			args = append(args, now)
		}
		sets = append(sets, "offline_since=COALESCE(offline_since, ?)")
		args = append(args, now)
	}
	if r.Full {
		sets = append(sets, "brand=?", "model=?", "android_version=?", "sdk=?", "abi=?", "width=?", "height=?")
		args = append(args, r.Brand, r.Model, r.AndroidVersion, r.SDK, r.ABI, r.Width, r.Height)
	}
	if r.Full || r.HasPower {
		sets = append(sets, "battery=?", "charging=?", "network=?")
		args = append(args, r.Battery, b2i(r.Charging), r.Network)
	}
	args = append(args, id)
	if _, err := s.db.Exec(`UPDATE devices SET `+strings.Join(sets, ",")+` WHERE id=?`, args...); err != nil {
		return id, err
	}
	if oldConn != r.State {
		s.onConnChange(id, oldConn, r.State)
	}
	s.Refresh(id)
	return id, nil
}

func (s *Service) onConnChange(id int64, from, to string) {
	d, err := s.Get(id)
	if err != nil {
		return
	}
	label := d.Alias
	if label == "" {
		label = d.Model
	}
	if label == "" {
		label = d.Serial
	}
	switch {
	case to == ConnOffline && from != "":
		s.bus.Publish("alert", map[string]any{"level": "error", "kind": "device.offline", "deviceId": id, "message": fmt.Sprintf("设备 %s 已离线", label)})
		s.audit.Log(nil, "", "device.offline", id, "serial="+d.Serial, "离线")
	case to == ConnOnline && from == ConnOffline:
		s.bus.Publish("alert", map[string]any{"level": "info", "kind": "device.online", "deviceId": id, "message": fmt.Sprintf("设备 %s 已恢复在线", label)})
		s.audit.Log(nil, "", "device.online", id, "serial="+d.Serial, "在线")
	case to == ConnUnauthorized:
		s.bus.Publish("alert", map[string]any{"level": "warn", "kind": "device.unauthorized", "deviceId": id, "message": fmt.Sprintf("设备 %s 待授权：请在手机上允许 USB 调试", label)})
	}
	slog.Info("device conn", "id", id, "serial", d.Serial, "from", from, "to", to)
}

// SyncProvider Provider 全量上报：不在列表里的设备标成离线（REQ-019 重连后比对）。
func (s *Service) SyncProvider(providerID int64, reports []Report) {
	seen := map[string]bool{}
	for _, r := range reports {
		seen[r.Serial] = true
		if _, err := s.Apply(providerID, r); err != nil {
			slog.Warn("apply report", "serial", r.Serial, "err", err)
		}
	}
	rows, err := s.db.Query(`SELECT serial FROM devices WHERE provider_id=? AND conn_state!='offline'`, providerID)
	if err != nil {
		return
	}
	var gone []string
	for rows.Next() {
		var serial string
		if rows.Scan(&serial) == nil && !seen[serial] {
			gone = append(gone, serial)
		}
	}
	rows.Close()
	for _, serial := range gone {
		_, _ = s.Apply(providerID, Report{Serial: serial, State: ConnOffline})
	}
}

// ProviderOffline Provider 断开：名下设备全部标离线（租约走宽限期）。
func (s *Service) ProviderOffline(providerID int64) {
	s.SyncProvider(providerID, nil)
}

// Patch 改别名 / 标签 / 分组 / 维护（REQ-005）。
type Patch struct {
	Alias       *string   `json:"alias"`
	Tags        *[]string `json:"tags"`
	GroupIDs    *[]int64  `json:"groupIds"`
	Maintenance *bool     `json:"maintenance"`
}

func (s *Service) Update(ctx context.Context, id int64, p Patch, isAdmin bool) (*Device, error) {
	if _, err := s.Get(id); err != nil {
		return nil, err
	}
	if p.Maintenance != nil && !isAdmin {
		return nil, errs.Forbidden("只有管理员可以设置维护")
	}
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		if p.Alias != nil {
			a := strings.TrimSpace(*p.Alias)
			if len([]rune(a)) > 64 {
				return errs.BadRequest("别名最长 64 个字")
			}
			if _, err := tx.Exec(`UPDATE devices SET alias=? WHERE id=?`, a, id); err != nil {
				return err
			}
		}
		if p.Tags != nil {
			tags := normTags(*p.Tags)
			if _, err := tx.Exec(`UPDATE devices SET tags=? WHERE id=?`, store.JSON(tags), id); err != nil {
				return err
			}
		}
		if p.GroupIDs != nil {
			if _, err := tx.Exec(`DELETE FROM device_group_members WHERE device_id=?`, id); err != nil {
				return err
			}
			for _, g := range *p.GroupIDs {
				var n int
				_ = tx.QueryRow(`SELECT COUNT(*) FROM device_groups WHERE id=?`, g).Scan(&n)
				if n == 0 {
					return errs.BadRequest("分组 %d 不存在", g)
				}
				if _, err := tx.Exec(`INSERT OR IGNORE INTO device_group_members(group_id,device_id) VALUES(?,?)`, g, id); err != nil {
					return err
				}
			}
		}
		if p.Maintenance != nil {
			if _, err := tx.Exec(`UPDATE devices SET maintenance=? WHERE id=?`, b2i(*p.Maintenance), id); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.Refresh(id)
	return s.Get(id)
}

func normTags(in []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, t := range in {
		t = strings.TrimSpace(t)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// --- 分组 ---

type Group struct {
	ID          int64     `json:"id"`
	Name        string    `json:"name"`
	DeviceCount int       `json:"deviceCount"`
	CreatedAt   time.Time `json:"createdAt"`
}

func (s *Service) Groups() ([]Group, error) {
	rows, err := s.db.Query(`SELECT g.id,g.name,g.created_at,(SELECT COUNT(*) FROM device_group_members m WHERE m.group_id=g.id) FROM device_groups g ORDER BY g.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Group{}
	for rows.Next() {
		var g Group
		var c string
		if err := rows.Scan(&g.ID, &g.Name, &c, &g.DeviceCount); err != nil {
			return nil, err
		}
		g.CreatedAt = store.P(c)
		out = append(out, g)
	}
	return out, rows.Err()
}

func (s *Service) group(id int64) (*Group, error) {
	var g Group
	var c string
	err := s.db.QueryRow(`SELECT g.id,g.name,g.created_at,(SELECT COUNT(*) FROM device_group_members m WHERE m.group_id=g.id) FROM device_groups g WHERE g.id=?`, id).Scan(&g.ID, &g.Name, &c, &g.DeviceCount)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("分组不存在")
	}
	g.CreatedAt = store.P(c)
	return &g, err
}

func (s *Service) CreateGroup(name string) (*Group, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errs.BadRequest("分组名不能为空")
	}
	res, err := s.db.Exec(`INSERT INTO device_groups(name,created_at) VALUES(?,?)`, name, store.Now())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errs.New(409, errs.CodeBadRequest, "分组名已存在")
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	s.bus.Publish("group.changed", map[string]any{"id": id, "action": "create"})
	return s.group(id)
}

func (s *Service) RenameGroup(id int64, name string) (*Group, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, errs.BadRequest("分组名不能为空")
	}
	if _, err := s.group(id); err != nil {
		return nil, err
	}
	if _, err := s.db.Exec(`UPDATE device_groups SET name=? WHERE id=?`, name, id); err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errs.New(409, errs.CodeBadRequest, "分组名已存在")
		}
		return nil, err
	}
	s.bus.Publish("group.changed", map[string]any{"id": id, "action": "rename"})
	return s.group(id)
}

// DeleteGroup 删分组不删设备。
func (s *Service) DeleteGroup(id int64) error {
	if _, err := s.group(id); err != nil {
		return err
	}
	if _, err := s.db.Exec(`DELETE FROM device_groups WHERE id=?`, id); err != nil {
		return err
	}
	s.bus.Publish("group.changed", map[string]any{"id": id, "action": "delete"})
	return nil
}

// Snapshot 缩略屏 JPEG（5 秒缓存，REQ-004）。
func (s *Service) Snapshot(ctx context.Context, id int64, width int) ([]byte, error) {
	return s.snap.get(ctx, id, width)
}

// Label 设备展示名。
func (d *Device) Label() string {
	if d.Alias != "" {
		return d.Alias
	}
	if d.Model != "" {
		return d.Model
	}
	return d.Serial
}

// ConnStateOf 测试 / 内部用。
func (d *Device) ConnStateOf() string { return d.connState }
