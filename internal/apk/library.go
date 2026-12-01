// Package apk APK 库（上传、解析、sha256 去重、保留 50 个）与批量安装（并发池 + 单台隔离）（REQ-012）。
package apk

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/netguard"
	"github.com/VcStrong/device-cloud/internal/store"
)

type Apk struct {
	ID          int64     `json:"id"`
	Sha256      string    `json:"sha256"`
	Package     string    `json:"package"`
	VersionName string    `json:"versionName"`
	VersionCode int64     `json:"versionCode"`
	Label       string    `json:"label"`
	Size        int64     `json:"size"`
	CreatedAt   time.Time `json:"createdAt"`
	Reused      bool      `json:"reused"`

	Path string `json:"-"`
}

type Library struct {
	db      *store.DB
	dir     string
	maxSize int64
	keep    int
	mu      sync.Mutex
	// HTTPClient 下载 apkUrl 用（带 SSRF 防护，见 netguard）
	HTTPClient *http.Client
}

func NewLibrary(db *store.DB, dir string, maxSize int64, keep int) *Library {
	if maxSize <= 0 {
		maxSize = 1 << 30
	}
	if keep <= 0 {
		keep = 50
	}
	_ = os.MkdirAll(filepath.Join(dir, "tmp"), 0o755)
	return &Library{db: db, dir: dir, maxSize: maxSize, keep: keep}
}

func (l *Library) MaxSize() int64 { return l.maxSize }

const apkCols = `id,sha256,package,version_name,version_code,label,size,path,created_at`

func scanApk(sc interface{ Scan(...any) error }) (*Apk, error) {
	var a Apk
	var c string
	if err := sc.Scan(&a.ID, &a.Sha256, &a.Package, &a.VersionName, &a.VersionCode, &a.Label, &a.Size, &a.Path, &c); err != nil {
		return nil, err
	}
	a.CreatedAt = store.P(c)
	return &a, nil
}

func (l *Library) Get(id int64) (*Apk, error) {
	a, err := scanApk(l.db.QueryRow(`SELECT `+apkCols+` FROM apks WHERE id=?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("APK 不存在")
	}
	return a, err
}

func (l *Library) List(pkg string, offset, limit int) ([]*Apk, int, error) {
	where, args := "", []any{}
	if pkg != "" {
		where = " WHERE package LIKE ?"
		args = append(args, "%"+pkg+"%")
	}
	var total int
	_ = l.db.QueryRow(`SELECT COUNT(*) FROM apks`+where, args...).Scan(&total)
	rows, err := l.db.Query(`SELECT `+apkCols+` FROM apks`+where+fmt.Sprintf(` ORDER BY id DESC LIMIT %d OFFSET %d`, limit, offset), args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []*Apk{}
	for rows.Next() {
		a, err := scanApk(rows)
		if err != nil {
			return nil, 0, err
		}
		out = append(out, a)
	}
	return out, total, rows.Err()
}

// Upload 保存并解析 APK；同 sha256 复用已有记录（REQ-012）。不合法或超过 1 GB 返回 422 / 42201。
func (l *Library) Upload(r io.Reader) (*Apk, error) {
	tmp, err := os.CreateTemp(filepath.Join(l.dir, "tmp"), "up-*.apk")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, l.maxSize+1))
	tmp.Close()
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, errs.InvalidFile("APK 超过 %d MB", l.maxSize>>20)
		}
		return nil, errs.InvalidFile("上传失败：%v", err)
	}
	if n > l.maxSize {
		return nil, errs.InvalidFile("APK 超过 %d MB", l.maxSize>>20)
	}
	if n == 0 {
		return nil, errs.InvalidFile("文件为空")
	}
	sum := hex.EncodeToString(h.Sum(nil))
	l.mu.Lock()
	defer l.mu.Unlock()
	if a, err := scanApk(l.db.QueryRow(`SELECT `+apkCols+` FROM apks WHERE sha256=?`, sum)); err == nil {
		l.Touch(a.ID) // 复用也算「最近用过」
		if _, err := os.Stat(a.Path); err == nil {
			a.Reused = true
			return a, nil
		}
		// 文件丢了：用这次上传的补上
		_ = os.Rename(tmp.Name(), a.Path)
		a.Reused = true
		return a, nil
	}
	info, err := ParseAPK(tmp.Name())
	if err != nil {
		return nil, errs.InvalidFile("%v", err)
	}
	dst := filepath.Join(l.dir, sum+".apk")
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return nil, err
	}
	now := store.Now()
	res, err := l.db.Exec(`INSERT INTO apks(sha256,package,version_name,version_code,label,size,path,created_at,touched_at) VALUES(?,?,?,?,?,?,?,?,?)`,
		sum, info.Package, info.VersionName, info.VersionCode, info.Label, n, dst, now, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	l.pruneLocked(id)
	return l.Get(id)
}

// Touch 记一次使用（上传复用、批量安装、任务装包），清理时按它排新旧。
func (l *Library) Touch(id int64) {
	_, _ = l.db.Exec(`UPDATE apks SET touched_at=? WHERE id=?`, store.Now(), id)
}

// Download 从 URL 下载 APK 存进库（CI 用，REQ-016）。
func (l *Library) Download(ctx context.Context, url string) (*Apk, error) {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return nil, errs.BadRequest("apkUrl 只支持 http / https")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	c := l.HTTPClient
	if c == nil {
		c = netguard.Client(true, 20*time.Minute)
	}
	resp, err := c.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, &netguard.HTTPError{Status: resp.StatusCode}
	}
	return l.Upload(resp.Body)
}

// Referenced 是否被引用：任务、排队 / 执行中的 Run、执行中的批量安装、群控模板里的 install 步骤。
func (l *Library) Referenced(id int64) bool {
	var n int
	p1, p2 := fmt.Sprintf(`%%"apkId":%d,%%`, id), fmt.Sprintf(`%%"apkId":%d}%%`, id)
	_ = l.db.QueryRow(`SELECT (SELECT COUNT(*) FROM jobs WHERE apk_id=?)
		+ (SELECT COUNT(*) FROM runs WHERE apk_id=? AND status IN ('queued','running'))
		+ (SELECT COUNT(*) FROM batch_ops WHERE apk_id=? AND status='running')
		+ (SELECT COUNT(*) FROM template_versions v JOIN templates t ON t.id=v.template_id WHERE t.deleted_at IS NULL AND (v.steps LIKE ? OR v.steps LIKE ?))
		+ (SELECT COUNT(*) FROM group_executions WHERE status='running' AND (steps LIKE ? OR steps LIKE ?))`,
		id, id, id, p1, p2, p1, p2).Scan(&n)
	return n > 0
}

func (l *Library) Delete(id int64) (*Apk, error) {
	a, err := l.Get(id)
	if err != nil {
		return nil, err
	}
	if l.Referenced(id) {
		return nil, errs.New(409, errs.CodeBadRequest, "APK 正被任务引用，不能删除")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = l.db.Exec(`DELETE FROM apks WHERE id=?`, id)
	_ = os.Remove(a.Path)
	return a, nil
}

// pruneLocked 保留最近 50 个，超出删最旧且没被引用的（REQ-012）；刚上传的那个不删。
func (l *Library) pruneLocked(keepID int64) {
	var total int
	_ = l.db.QueryRow(`SELECT COUNT(*) FROM apks`).Scan(&total)
	if total <= l.keep {
		return
	}
	rows, err := l.db.Query(`SELECT id,path FROM apks ORDER BY COALESCE(touched_at, created_at) ASC, id ASC`)
	if err != nil {
		return
	}
	type it struct {
		id   int64
		path string
	}
	var list []it
	for rows.Next() {
		var x it
		if rows.Scan(&x.id, &x.path) == nil {
			list = append(list, x)
		}
	}
	rows.Close()
	excess := total - l.keep
	for _, x := range list {
		if excess <= 0 {
			break
		}
		if x.id == keepID || l.Referenced(x.id) {
			continue
		}
		_, _ = l.db.Exec(`DELETE FROM apks WHERE id=?`, x.id)
		_ = os.Remove(x.path)
		excess--
		slog.Info("APK 库超出上限，删除最旧版本", "id", x.id)
	}
}
