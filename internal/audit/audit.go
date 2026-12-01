// Package audit 只追加的操作审计：记录、查询、导出 CSV、180 天清理（REQ-018）。
package audit

import (
	"encoding/csv"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/store"
)

type Entry struct {
	ID        int64     `json:"id"`
	At        time.Time `json:"at"`
	ActorType string    `json:"actorType"`
	ActorID   int64     `json:"actorId"`
	Actor     string    `json:"actor"`
	IP        string    `json:"ip"`
	Action    string    `json:"action"`
	DeviceID  int64     `json:"deviceId"`
	Params    string    `json:"params"`
	Result    string    `json:"result"`
}

type Service struct {
	db        *store.DB
	retention time.Duration
}

func New(db *store.DB, retention time.Duration) *Service {
	if retention <= 0 {
		retention = 180 * 24 * time.Hour
	}
	return &Service{db: db, retention: retention}
}

const maxParams = 2000

// Log 追加一条审计。p 为空时记为 system。
func (s *Service) Log(p *auth.Principal, ip, action string, deviceID int64, params, result string) {
	if s == nil {
		return
	}
	if p == nil {
		p = auth.System
	}
	if len(params) > maxParams {
		params = params[:maxParams] + "…"
	}
	actorID := p.ID
	if p.Type == "token" {
		actorID = p.TokenID
	}
	_, _ = s.db.Exec(`INSERT INTO audit_logs(at,actor_type,actor_id,actor_name,ip,action,device_id,params,result) VALUES(?,?,?,?,?,?,?,?,?)`,
		store.Now(), p.Type, actorID, p.HolderName(), ip, action, deviceID, params, result)
}

type Filter struct {
	Actor    string
	DeviceID int64
	Action   string
	From, To time.Time
}

func (f Filter) where() (string, []any) {
	var w []string
	var a []any
	if f.Actor != "" {
		w = append(w, "actor_name LIKE ?")
		a = append(a, "%"+f.Actor+"%")
	}
	if f.DeviceID > 0 {
		w = append(w, "device_id=?")
		a = append(a, f.DeviceID)
	}
	if f.Action != "" {
		w = append(w, "action LIKE ?")
		a = append(a, f.Action+"%")
	}
	if !f.From.IsZero() {
		w = append(w, "at>=?")
		a = append(a, store.T(f.From))
	}
	if !f.To.IsZero() {
		w = append(w, "at<=?")
		a = append(a, store.T(f.To))
	}
	if len(w) == 0 {
		return "", nil
	}
	return " WHERE " + strings.Join(w, " AND "), a
}

func (s *Service) Query(f Filter, offset, limit int) ([]Entry, int, error) {
	where, args := f.where()
	var total int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM audit_logs`+where, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	q := `SELECT id,at,actor_type,actor_id,actor_name,ip,action,device_id,params,result FROM audit_logs` + where + ` ORDER BY id DESC`
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d OFFSET %d", limit, offset)
	}
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []Entry{}
	for rows.Next() {
		var e Entry
		var at string
		if err := rows.Scan(&e.ID, &at, &e.ActorType, &e.ActorID, &e.Actor, &e.IP, &e.Action, &e.DeviceID, &e.Params, &e.Result); err != nil {
			return nil, 0, err
		}
		e.At = store.P(at)
		out = append(out, e)
	}
	return out, total, rows.Err()
}

// WriteCSV 导出 CSV（带 BOM，Excel 打开中文不乱码）。
func (s *Service) WriteCSV(w io.Writer, f Filter) error {
	items, _, err := s.Query(f, 0, 0)
	if err != nil {
		return err
	}
	_, _ = w.Write([]byte("\xEF\xBB\xBF"))
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"时间(UTC)", "操作者类型", "操作者", "来源IP", "操作", "设备ID", "参数", "结果"})
	for _, e := range items {
		dev := ""
		if e.DeviceID > 0 {
			dev = fmt.Sprint(e.DeviceID)
		}
		_ = cw.Write([]string{e.At.Format(time.RFC3339), csvSafe(e.ActorType), csvSafe(e.Actor), csvSafe(e.IP), csvSafe(e.Action), dev, csvSafe(e.Params), csvSafe(e.Result)})
	}
	cw.Flush()
	return cw.Error()
}

// Cleanup 删除超过保留期的审计。
func (s *Service) Cleanup() (int64, error) {
	res, err := s.db.Exec(`DELETE FROM audit_logs WHERE at < ?`, store.T(time.Now().Add(-s.retention)))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// csvSafe 防 CSV 公式注入：以 = + - @ 制表符 回车开头的单元格前面加单引号。
func csvSafe(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
		return "'" + v
	}
	return v
}

// SanitizeName 外部传入的名字（例如登录失败时的用户名）：去控制字符、限长 64。
func SanitizeName(v string) string {
	v = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, v)
	if r := []rune(v); len(r) > 64 {
		v = string(r[:64]) + "…"
	}
	return v
}
