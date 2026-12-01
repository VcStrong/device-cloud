// Package report 证据存储（本地目录，30 天清理）与测试报告聚合（REQ-010、REQ-017）。
package report

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/store"
)

// 证据类型。
const (
	KindScreenshot = "screenshot"
	KindVideo      = "video"
	KindLogcat     = "logcat"
	KindStdout     = "stdout"
	KindJUnit      = "junit"
	KindPerf       = "perf"
)

type Artifact struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind"`
	Name      string    `json:"name"`
	Size      int64     `json:"size"`
	URL       string    `json:"url"`
	DeviceID  int64     `json:"deviceId,omitempty"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	Expired   bool      `json:"expired"`

	path string
}

type Artifacts struct {
	db        *store.DB
	dir       string
	retention time.Duration
}

func NewArtifacts(db *store.DB, dir string, retention time.Duration) *Artifacts {
	if retention <= 0 {
		retention = 30 * 24 * time.Hour
	}
	_ = os.MkdirAll(dir, 0o755)
	return &Artifacts{db: db, dir: dir, retention: retention}
}

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9._-]+`)

// Pending 一个正在写入的证据文件。
type Pending struct {
	a                 *Artifacts
	ownerType         string
	ownerID, deviceID int64
	kind, name, Path  string
}

// Begin 分配证据文件路径，写完后调用 Commit 入库。
func (a *Artifacts) Begin(ownerType string, ownerID, deviceID int64, kind, name string) (*Pending, error) {
	dir := filepath.Join(a.dir, ownerType, time.Now().UTC().Format("20060102"))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	safe := unsafeName.ReplaceAllString(name, "_")
	p := filepath.Join(dir, fmt.Sprintf("%d-%d-%s", time.Now().UnixNano(), deviceID, safe))
	return &Pending{a: a, ownerType: ownerType, ownerID: ownerID, deviceID: deviceID, kind: kind, name: name, Path: p}, nil
}

// Commit 入库。
func (p *Pending) Commit() (*Artifact, error) {
	st, err := os.Stat(p.Path)
	if err != nil {
		return nil, err
	}
	now := time.Now()
	res, err := p.a.db.Exec(`INSERT INTO artifacts(owner_type,owner_id,device_id,kind,name,path,size,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		p.ownerType, p.ownerID, p.deviceID, p.kind, p.name, p.Path, st.Size(), store.T(now), store.T(now.Add(p.a.retention)))
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	return p.a.Get(id)
}

// Save 直接保存一段数据。
func (a *Artifacts) Save(ownerType string, ownerID, deviceID int64, kind, name string, r io.Reader) (*Artifact, error) {
	p, err := a.Begin(ownerType, ownerID, deviceID, kind, name)
	if err != nil {
		return nil, err
	}
	f, err := os.Create(p.Path)
	if err != nil {
		return nil, err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return p.Commit()
}

// SaveFile 把已有文件登记为证据（移动到证据目录）。
func (a *Artifacts) SaveFile(ownerType string, ownerID, deviceID int64, kind, name, src string) (*Artifact, error) {
	p, err := a.Begin(ownerType, ownerID, deviceID, kind, name)
	if err != nil {
		return nil, err
	}
	if err := os.Rename(src, p.Path); err != nil {
		in, err := os.Open(src)
		if err != nil {
			return nil, err
		}
		defer in.Close()
		out, err := os.Create(p.Path)
		if err != nil {
			return nil, err
		}
		if _, err := io.Copy(out, in); err != nil {
			out.Close()
			return nil, err
		}
		out.Close()
	}
	return p.Commit()
}

const artCols = `id,kind,name,size,device_id,created_at,expires_at,expired,path`

func scanArt(sc interface{ Scan(...any) error }) (*Artifact, error) {
	var x Artifact
	var c, e string
	var exp int
	if err := sc.Scan(&x.ID, &x.Kind, &x.Name, &x.Size, &x.DeviceID, &c, &e, &exp, &x.path); err != nil {
		return nil, err
	}
	x.CreatedAt, x.ExpiresAt = store.P(c), store.P(e)
	x.Expired = exp == 1 || time.Now().After(x.ExpiresAt)
	x.URL = fmt.Sprintf("/api/v1/artifacts/%d", x.ID)
	return &x, nil
}

func (a *Artifacts) Get(id int64) (*Artifact, error) {
	x, err := scanArt(a.db.QueryRow(`SELECT `+artCols+` FROM artifacts WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("证据不存在")
	}
	return x, err
}

// Open 打开证据文件下载；过期返回 404 / 40401「证据已过期」。
func (a *Artifacts) Open(id int64) (*Artifact, *os.File, error) {
	x, err := a.Get(id)
	if err != nil {
		return nil, nil, err
	}
	if x.Expired {
		return x, nil, errs.NotFound("证据已过期")
	}
	f, err := os.Open(x.path)
	if err != nil {
		return x, nil, errs.NotFound("证据已过期")
	}
	return x, f, nil
}

// ByOwner 某对象的全部证据。
func (a *Artifacts) ByOwner(ownerType string, ownerID int64) []*Artifact {
	rows, err := a.db.Query(`SELECT `+artCols+` FROM artifacts WHERE owner_type=? AND owner_id=? ORDER BY id`, ownerType, ownerID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []*Artifact{}
	for rows.Next() {
		if x, err := scanArt(rows); err == nil {
			out = append(out, x)
		}
	}
	return out
}

// Cleanup 删除过期证据文件（记录保留，报告上显示「证据已过期」）。
func (a *Artifacts) Cleanup() int {
	rows, err := a.db.Query(`SELECT id,path FROM artifacts WHERE expired=0 AND expires_at<=?`, store.Now())
	if err != nil {
		return 0
	}
	type item struct {
		id   int64
		path string
	}
	var list []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.path) == nil {
			list = append(list, it)
		}
	}
	rows.Close()
	for _, it := range list {
		_ = os.Remove(it.path)
		_, _ = a.db.Exec(`UPDATE artifacts SET expired=1 WHERE id=?`, it.id)
	}
	return len(list)
}

// SetRetentionForTest 测试用：让某证据立即过期。
func (a *Artifacts) ExpireNow(id int64) {
	_, _ = a.db.Exec(`UPDATE artifacts SET expires_at=? WHERE id=?`, store.T(time.Now().Add(-time.Second)), id)
}
