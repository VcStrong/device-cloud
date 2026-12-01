// Package store 是 SQLite 访问层（modernc.org/sqlite，WAL 模式，goose 迁移）。
package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"

	"github.com/VcStrong/device-cloud/migrations"
)

// TimeFmt 存储时间格式：UTC、毫秒、定长，可按字符串比较。
const TimeFmt = "2006-01-02T15:04:05.000Z"

type DB struct {
	*sql.DB
}

// Open 打开数据库并执行迁移。path 为 ":memory:" 时用于测试（共享缓存，单连接）。
func Open(path string) (*DB, error) {
	dsn := path
	memory := path == ":memory:" || path == ""
	if memory {
		dsn = fmt.Sprintf("file:mem%d?mode=memory&cache=shared", time.Now().UnixNano())
	}
	dsn += sep(dsn) + "_pragma=busy_timeout(10000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// SQLite 单写者：限制连接数避免 SQLITE_BUSY。
	db.SetMaxOpenConns(1)
	if !memory {
		db.SetMaxOpenConns(4)
	}
	goose.SetBaseFS(migrations.FS)
	goose.SetLogger(goose.NopLogger())
	if err := goose.SetDialect("sqlite3"); err != nil {
		return nil, err
	}
	if err := goose.Up(db, "."); err != nil {
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return &DB{db}, nil
}

func sep(dsn string) string {
	for _, c := range dsn {
		if c == '?' {
			return "&"
		}
	}
	return "?"
}

// Tx 在事务里执行 fn。
func (d *DB) Tx(ctx context.Context, fn func(tx *sql.Tx) error) error {
	tx, err := d.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// Setting 读设置。
func (d *DB) Setting(key string) (string, bool) {
	var v string
	if err := d.QueryRow(`SELECT value FROM settings WHERE key=?`, key).Scan(&v); err != nil {
		return "", false
	}
	return v, true
}

func (d *DB) SetSetting(key, value string) error {
	_, err := d.Exec(`INSERT INTO settings(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, value)
	return err
}

// T 格式化时间用于存储。
func T(t time.Time) string { return t.UTC().Format(TimeFmt) }

// Now 当前时间（存储格式）。
func Now() string { return T(time.Now()) }

// P 解析存储的时间；空串返回零值。
func P(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(TimeFmt, s)
	if err != nil {
		t, _ = time.Parse(time.RFC3339Nano, s)
	}
	return t.UTC()
}

// PN 解析可空时间，返回指针（JSON 里为 null）。
func PN(s sql.NullString) *time.Time {
	if !s.Valid || s.String == "" {
		return nil
	}
	t := P(s.String)
	return &t
}

// JSON 序列化为字符串。
func JSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

// FromJSON 反序列化，失败时保留零值。
func FromJSON(s string, v any) {
	if s == "" {
		return
	}
	_ = json.Unmarshal([]byte(s), v)
}
