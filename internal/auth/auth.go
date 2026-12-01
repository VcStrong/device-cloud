// Package auth 登录、JWT、bcrypt、API Token（哈希存储）、角色（REQ-001）。
package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"golang.org/x/crypto/bcrypt"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/store"
)

const (
	MaxFailures  = 5
	LockDuration = 10 * time.Minute
	TokenPrefix  = "dct_"
)

type Service struct {
	db     *store.DB
	secret []byte
	ttl    time.Duration
	now    func() time.Time
}

type User struct {
	ID       int64     `json:"id"`
	Username string    `json:"username"`
	Role     string    `json:"role"`
	Created  time.Time `json:"createdAt"`
}

type Token struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	CreatedBy  string     `json:"createdBy"`
	LastUsedAt *time.Time `json:"lastUsedAt"`
	CreatedAt  time.Time  `json:"createdAt"`
}

func New(db *store.DB, secret string, ttl time.Duration) (*Service, error) {
	if secret == "" {
		s, ok := db.Setting("jwt_secret")
		if !ok {
			s = RandomHex(32)
			if err := db.SetSetting("jwt_secret", s); err != nil {
				return nil, err
			}
		}
		secret = s
	}
	if ttl <= 0 {
		ttl = 12 * time.Hour
	}
	return &Service{db: db, secret: []byte(secret), ttl: ttl, now: time.Now}, nil
}

// SetClock 测试用。
func (s *Service) SetClock(now func() time.Time) { s.now = now }

func RandomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// EnsureAdmin 用启动参数 / 环境变量初始化首个 admin（已存在则不改密码）。
func (s *Service) EnsureAdmin(username, password string) error {
	if username == "" || password == "" {
		return nil
	}
	switch strings.ToLower(password) {
	case "change_me", "changeme", "password", "12345678", "admin123", "admin1234":
		return fmt.Errorf("DC_ADMIN_PASSWORD 是公开的弱口令，请换一个")
	}
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM users WHERE username=?`, username).Scan(&n)
	if n > 0 {
		return nil
	}
	_, err := s.CreateUser(username, password, RoleAdmin)
	return err
}

func (s *Service) CreateUser(username, password, role string) (*User, error) {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil, errs.BadRequest("用户名不能为空")
	}
	if len(password) < 8 {
		return nil, errs.BadRequest("密码至少 8 位")
	}
	if role != RoleAdmin && role != RoleMember {
		return nil, errs.BadRequest("角色只能是 admin 或 member")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return nil, err
	}
	now := s.now()
	res, err := s.db.Exec(`INSERT INTO users(username,password_hash,role,created_at) VALUES(?,?,?,?)`, username, string(h), role, store.T(now))
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return nil, errs.New(409, errs.CodeBadRequest, "用户名已存在")
		}
		return nil, err
	}
	id, _ := res.LastInsertId()
	return &User{ID: id, Username: username, Role: role, Created: now.UTC()}, nil
}

func (s *Service) ListUsers(offset, limit int) ([]User, int, error) {
	var total int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&total)
	rows, err := s.db.Query(`SELECT id,username,role,created_at FROM users ORDER BY id LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		var c string
		if err := rows.Scan(&u.ID, &u.Username, &u.Role, &c); err != nil {
			return nil, 0, err
		}
		u.Created = store.P(c)
		out = append(out, u)
	}
	return out, total, rows.Err()
}

func (s *Service) GetUser(id int64) (*User, error) {
	var u User
	var c string
	err := s.db.QueryRow(`SELECT id,username,role,created_at FROM users WHERE id=?`, id).Scan(&u.ID, &u.Username, &u.Role, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("用户不存在")
	}
	if err != nil {
		return nil, err
	}
	u.Created = store.P(c)
	return &u, nil
}

// LoginResult 登录结果。
type LoginResult struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expiresAt"`
	User      User      `json:"user"`
}

// Login 校验账号密码，连错 5 次锁 10 分钟（REQ-001）。
func (s *Service) Login(username, password string) (*LoginResult, error) {
	var (
		u      User
		hash   string
		failed int
		locked sql.NullString
		c      string
	)
	err := s.db.QueryRow(`SELECT id,username,role,password_hash,failed_count,locked_until,created_at FROM users WHERE username=?`, username).
		Scan(&u.ID, &u.Username, &u.Role, &hash, &failed, &locked, &c)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.Unauthorized("账号或密码错误")
	}
	if err != nil {
		return nil, err
	}
	u.Created = store.P(c)
	now := s.now()
	if locked.Valid && store.P(locked.String).After(now) {
		mins := int(store.P(locked.String).Sub(now).Minutes()) + 1
		return nil, errs.TooMany("连续输错 %d 次，账号已锁定，请 %d 分钟后再试", MaxFailures, mins)
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return nil, s.recordFailure(u.ID, now)
	}
	_, _ = s.db.Exec(`UPDATE users SET failed_count=0, locked_until=NULL WHERE id=?`, u.ID)
	exp := now.Add(s.ttl).UTC().Truncate(time.Second)
	claims := jwt.MapClaims{"sub": u.ID, "name": u.Username, "role": u.Role, "exp": exp.Unix(), "iat": now.Unix()}
	tok, err := jwt.NewWithClaims(jwt.SigningMethodHS256, claims).SignedString(s.secret)
	if err != nil {
		return nil, err
	}
	return &LoginResult{Token: tok, ExpiresAt: exp, User: u}, nil
}

// recordFailure 原子地累计失败次数（单条 UPDATE … RETURNING，在事务里），到 5 次锁 10 分钟（REQ-001）。
func (s *Service) recordFailure(uid int64, now time.Time) error {
	nowS := store.T(now)
	var locked bool
	err := s.db.Tx(context.Background(), func(tx *sql.Tx) error {
		var failed int
		var lockedUntil sql.NullString
		// 上一次锁定已过期：从 1 重新计数；否则 +1
		err := tx.QueryRow(`UPDATE users SET
			failed_count = CASE WHEN locked_until IS NOT NULL AND locked_until<=? THEN 1 ELSE failed_count+1 END,
			locked_until = CASE WHEN locked_until IS NOT NULL AND locked_until<=? THEN NULL ELSE locked_until END
			WHERE id=? RETURNING failed_count, locked_until`, nowS, nowS, uid).Scan(&failed, &lockedUntil)
		if err != nil {
			return err
		}
		if lockedUntil.Valid && store.P(lockedUntil.String).After(now) {
			locked = true // 并发请求里别的请求已经锁上了
			return nil
		}
		if failed >= MaxFailures {
			locked = true
			_, err = tx.Exec(`UPDATE users SET failed_count=0, locked_until=? WHERE id=?`, store.T(now.Add(LockDuration)), uid)
		}
		return err
	})
	if err != nil {
		return err
	}
	if locked {
		return errs.TooMany("连续输错 %d 次，账号已锁定，请 10 分钟后再试", MaxFailures)
	}
	return errs.Unauthorized("账号或密码错误")
}

// Authenticate 校验 Bearer：JWT 或 API Token。
func (s *Service) Authenticate(bearer string) (*Principal, error) {
	bearer = strings.TrimSpace(bearer)
	if bearer == "" {
		return nil, errs.Unauthorized("未登录或登录已过期")
	}
	if strings.HasPrefix(bearer, TokenPrefix) {
		return s.authToken(bearer)
	}
	tok, err := jwt.Parse(bearer, func(t *jwt.Token) (any, error) {
		if _, ok := t.Method.(*jwt.SigningMethodHMAC); !ok {
			return nil, errors.New("bad alg")
		}
		return s.secret, nil
	}, jwt.WithTimeFunc(s.now), jwt.WithValidMethods([]string{"HS256"}))
	if err != nil || !tok.Valid {
		return nil, errs.Unauthorized("未登录或登录已过期")
	}
	claims, _ := tok.Claims.(jwt.MapClaims)
	idf, _ := claims["sub"].(float64)
	// 以库里的用户为准（被删 / 改角色立即生效）。
	u, err := s.GetUser(int64(idf))
	if err != nil {
		return nil, errs.Unauthorized("未登录或登录已过期")
	}
	return &Principal{Type: "user", ID: u.ID, Name: u.Username, Role: u.Role}, nil
}

func (s *Service) authToken(t string) (*Principal, error) {
	var (
		id, uid int64
		name    string
	)
	err := s.db.QueryRow(`SELECT id,name,user_id FROM api_tokens WHERE token_hash=?`, hashToken(t)).Scan(&id, &name, &uid)
	if err != nil {
		return nil, errs.Unauthorized("API Token 无效")
	}
	// 创建者已被删除：Token 一并失效（fail-closed）
	u, err := s.GetUser(uid)
	if err != nil {
		return nil, errs.Unauthorized("API Token 无效")
	}
	// API Token 给 CI 用：不管创建者是谁，一律按 member 权限（不能管用户 / Token、不能跑 Shell、不能建任务），
	// 能调 /hooks/ci、查 Run、触发已有任务（REQ-001/016，契约没有 scope 字段，这里取最小权限）
	_ = u
	role := RoleMember
	_, _ = s.db.Exec(`UPDATE api_tokens SET last_used_at=? WHERE id=?`, store.T(s.now()), id)
	return &Principal{Type: "token", ID: uid, TokenID: id, Name: name, Role: role}, nil
}

// CreateToken 生成 API Token，明文只返回这一次，库里只存 sha256。
func (s *Service) CreateToken(p *Principal, name string) (int64, string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, "", errs.BadRequest("Token 名称不能为空")
	}
	plain := TokenPrefix + RandomHex(24)
	res, err := s.db.Exec(`INSERT INTO api_tokens(name,token_hash,user_id,created_at) VALUES(?,?,?,?)`, name, hashToken(plain), p.ID, store.T(s.now()))
	if err != nil {
		return 0, "", err
	}
	id, _ := res.LastInsertId()
	return id, plain, nil
}

func (s *Service) ListTokens() ([]Token, error) {
	rows, err := s.db.Query(`SELECT t.id,t.name,COALESCE(u.username,''),t.last_used_at,t.created_at FROM api_tokens t LEFT JOIN users u ON u.id=t.user_id ORDER BY t.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		var t Token
		var last sql.NullString
		var c string
		if err := rows.Scan(&t.ID, &t.Name, &t.CreatedBy, &last, &c); err != nil {
			return nil, err
		}
		t.LastUsedAt = store.PN(last)
		t.CreatedAt = store.P(c)
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Service) DeleteToken(id int64) (string, error) {
	var name string
	if err := s.db.QueryRow(`SELECT name FROM api_tokens WHERE id=?`, id).Scan(&name); err != nil {
		return "", errs.NotFound("Token 不存在")
	}
	_, err := s.db.Exec(`DELETE FROM api_tokens WHERE id=?`, id)
	return name, err
}

// Ctx 便捷：从 context 取 Principal，取不到返回 System。
func Ctx(ctx context.Context) *Principal {
	if p := From(ctx); p != nil {
		return p
	}
	return System
}
