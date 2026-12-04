// Package wireless 无线连接与扫码注册（REQ-028）：一次性配对令牌、控制程序上报注册、
// 记住 ip:port 掉线自动重连、令牌吊销 / 设备下线删除。仅 Android + 同一内网（iOS / relay 按 Q006 延后）。
package wireless

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/adb"
	"github.com/VcStrong/device-cloud/internal/agentapk"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/store"
)

// 令牌状态。
const (
	TokenPending = "pending"
	TokenUsed    = "used"
	TokenRevoked = "revoked"
)

// 记忆设备状态。
const (
	DevRegistered = "registered"
	DevOnline     = "online"
	DevOffline    = "offline"
)

const TokenPrefix = "DCW-"

// Token 一次性配对令牌（回复给前端；明文只返回一次）。
type Token struct {
	ID         int64      `json:"id"`
	Workspace  string     `json:"workspace"`
	ProviderID int64      `json:"providerId"`
	Status     string     `json:"status"`
	CreatedBy  string     `json:"createdBy"`
	CreatedAt  time.Time  `json:"createdAt"`
	ExpiresAt  time.Time  `json:"expiresAt"`
	UsedAt     *time.Time `json:"usedAt,omitempty"`
}

// RegisterResult 注册结果：agentToken 给控制程序做常驻心跳（只返回一次，库里存 hash）。
type RegisterResult struct {
	DeviceID   int64  `json:"deviceId"`
	Status     string `json:"status"`
	Serial     string `json:"serial"`
	AgentToken string `json:"agentToken"`
}

// RegisterInput 手机端控制程序上报注册。
type RegisterInput struct {
	Token          string `json:"token"`
	Serial         string `json:"serial"` // ro.serialno，跨 transport 不变
	Model          string `json:"model"`
	Brand          string `json:"brand"`
	AndroidVersion string `json:"androidVersion"`
	IP             string `json:"ip"`
	Port           int    `json:"port"`
	Addr           string `json:"addr"`      // 可选 ip:port，优先于 ip+port
	Workspace      string `json:"workspace"` // 可选，覆盖令牌里的工作空间
}

// Remembered 平台记忆的无线设备。
type Remembered struct {
	ID             int64      `json:"id"`
	Addr           string     `json:"addr"`
	Identity       string     `json:"serial"`
	Brand          string     `json:"brand"`
	Model          string     `json:"model"`
	AndroidVersion string     `json:"androidVersion"`
	IP             string     `json:"ip"`
	Port           int        `json:"port"`
	Workspace      string     `json:"workspace"`
	ProviderID     int64      `json:"providerId"`
	Status         string     `json:"status"`
	LastSeenAt     *time.Time `json:"lastSeenAt,omitempty"`
	CreatedAt      time.Time  `json:"createdAt"`
}

type Service struct {
	db           *store.DB
	adb          adb.Client
	bus          *events.Bus
	baseURL      string // 对外地址，用于 QR 载荷
	agentURL     string // 控制程序下载地址（外部 APK / 配置）
	agentAPKPath string // 平台内置控制程序 APK（一键接入时 adb 安装）
	now          func() time.Time
}

func New(db *store.DB, adbc adb.Client, bus *events.Bus, baseURL, agentURL, agentAPKPath string) *Service {
	return &Service{db: db, adb: adbc, bus: bus,
		baseURL: strings.TrimRight(baseURL, "/"), agentURL: agentURL, agentAPKPath: agentAPKPath, now: time.Now}
}

// --- 一次性令牌 ---

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand 失败属于系统级故障，不继续签发令牌
	}
	return hex.EncodeToString(b)
}

func hashToken(plain string) string {
	h := sha256.Sum256([]byte(plain))
	return hex.EncodeToString(h[:])
}

// CreateToken 签发一次性令牌；plain 只在此处返回一次，库里只存 hash。
func (s *Service) CreateToken(actor, workspace string, providerID int64, ttl time.Duration) (*Token, string, error) {
	if ttl <= 0 {
		ttl = 10 * time.Minute
	}
	if ttl > 24*time.Hour {
		ttl = 24 * time.Hour
	}
	if strings.TrimSpace(workspace) == "" {
		workspace = "default"
	}
	plain := TokenPrefix + randomHex(24)
	now := s.now().UTC()
	t := &Token{ID: 0, Workspace: workspace, ProviderID: providerID, Status: TokenPending,
		CreatedBy: actor, CreatedAt: now, ExpiresAt: now.Add(ttl)}
	res, err := s.db.Exec(`INSERT INTO pair_tokens(token_hash,status,workspace,provider_id,created_by,created_at,expires_at)
		VALUES(?,?,?,?,?,?,?)`, hashToken(plain), TokenPending, workspace, providerID, actor, store.T(now), store.T(t.ExpiresAt))
	if err != nil {
		return nil, "", err
	}
	t.ID, _ = res.LastInsertId()
	return t, plain, nil
}

// EnrollURL / QRPayload 供前端生成二维码；二维码内容就是报名 URL（含平台地址），手机扫码直接打开报名页。
func (s *Service) EnrollURL(plain string) string { return s.baseURL + "/e/" + plain }

func (s *Service) QRPayload(plain string) string { return s.EnrollURL(plain) }

// ListTokens 令牌列表（不含明文 / hash）。
func (s *Service) ListTokens() ([]Token, error) {
	rows, err := s.db.Query(`SELECT id,workspace,provider_id,status,created_by,created_at,expires_at,used_at FROM pair_tokens ORDER BY id DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Token{}
	for rows.Next() {
		var t Token
		var created, expires string
		var used sql.NullString
		if err := rows.Scan(&t.ID, &t.Workspace, &t.ProviderID, &t.Status, &t.CreatedBy, &created, &expires, &used); err != nil {
			return nil, err
		}
		t.CreatedAt, t.ExpiresAt = store.P(created), store.P(expires)
		t.UsedAt = store.PN(used)
		out = append(out, t)
	}
	return out, rows.Err()
}

// RevokeToken 吊销未使用的令牌（已使用 / 已吊销的重复调用幂等返回 0）。
func (s *Service) RevokeToken(id int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE pair_tokens SET status=?, revoked_at=? WHERE id=? AND status=?`,
		TokenRevoked, store.Now(), id, TokenPending)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// --- 控制程序上报注册 ---

func (s *Service) Register(ctx context.Context, in RegisterInput) (*RegisterResult, error) {
	if !strings.HasPrefix(in.Token, TokenPrefix) {
		return nil, errs.BadRequest("配对令牌不合法")
	}
	in.Serial = strings.TrimSpace(in.Serial)
	if in.Serial == "" {
		return nil, errs.BadRequest("设备序列号不能为空")
	}
	addr, err := normalizeAddr(in)
	if err != nil {
		return nil, err
	}
	var (
		tokenID, providerID int64
		workspace, status   string
		expires             string
	)
	if err := s.db.QueryRow(`SELECT id,workspace,provider_id,status,expires_at FROM pair_tokens WHERE token_hash=?`, hashToken(in.Token)).
		Scan(&tokenID, &workspace, &providerID, &status, &expires); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, errs.Unauthorized("配对令牌无效")
		}
		return nil, err
	}
	if status != TokenPending {
		return nil, errs.BadRequest("配对令牌已使用或已吊销")
	}
	if s.now().After(store.P(expires)) {
		_, _ = s.db.Exec(`UPDATE pair_tokens SET status='expired' WHERE id=?`, tokenID)
		return nil, errs.BadRequest("配对令牌已过期，请重新生成二维码")
	}
	if in.Workspace != "" {
		workspace = strings.TrimSpace(in.Workspace)
	}
	if providerID <= 0 {
		_ = s.db.QueryRow(`SELECT id FROM providers ORDER BY id LIMIT 1`).Scan(&providerID)
	}
	agentToken := randomHex(24)
	// 原子消费令牌：两条更新在同一事务里，WHERE status='pending' 保证一次性。
	var devID int64
	err = s.db.Tx(ctx, func(tx *sql.Tx) error {
		res, err := tx.Exec(`UPDATE pair_tokens SET status=?,used_at=?,used_by=? WHERE id=? AND status=?`,
			TokenUsed, store.Now(), in.Serial, tokenID, TokenPending)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		if n == 0 {
			return errs.BadRequest("配对令牌已使用或已吊销")
		}
		host, _, _ := net.SplitHostPort(addr)
		res, err = tx.Exec(`INSERT INTO wireless_devices(addr,identity,brand,model,android_version,ip,port,workspace,provider_id,token_id,status,last_seen_at,created_at,agent_token_hash)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)
			ON CONFLICT(addr) DO UPDATE SET identity=excluded.identity,brand=excluded.brand,model=excluded.model,
			  android_version=excluded.android_version,ip=excluded.ip,port=excluded.port,workspace=excluded.workspace,
			  provider_id=excluded.provider_id,token_id=excluded.token_id,status=excluded.status,last_seen_at=excluded.last_seen_at,
			  agent_token_hash=excluded.agent_token_hash`,
			addr, in.Serial, in.Brand, in.Model, in.AndroidVersion, host, portOf(addr), workspace, providerID, tokenID,
			DevRegistered, store.Now(), store.Now(), hashToken(agentToken))
		if err != nil {
			return err
		}
		devID, _ = res.LastInsertId()
		return nil
	})
	if err != nil {
		return nil, err
	}
	// 连接失败不回滚注册：记忆下来由重连循环继续尝试。
	devStatus := DevOnline
	if cerr := s.connect(ctx, addr); cerr != nil {
		devStatus = DevOffline
		_, _ = s.db.Exec(`UPDATE wireless_devices SET status=? WHERE addr=?`, DevOffline, addr)
		s.publish("wireless.connect-failed", map[string]any{"addr": addr, "error": cerr.Error()})
	} else {
		_, _ = s.db.Exec(`UPDATE wireless_devices SET status=?, last_seen_at=? WHERE addr=?`, DevOnline, store.Now(), addr)
		s.publish("wireless.registered", map[string]any{"deviceId": devID, "addr": addr, "serial": in.Serial})
	}
	return &RegisterResult{DeviceID: devID, Status: devStatus, Serial: in.Serial, AgentToken: agentToken}, nil
}

// normalizeAddr 校验并归一化 ip:port；只允许内网地址（含回环，便于本机测试），避免对外乱连。
func normalizeAddr(in RegisterInput) (string, error) {
	addr := strings.TrimSpace(in.Addr)
	if addr == "" {
		if in.Port <= 0 || in.Port > 65535 {
			return "", errs.BadRequest("端口必须在 1～65535")
		}
		addr = net.JoinHostPort(strings.TrimSpace(in.IP), fmt.Sprint(in.Port))
	}
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return "", errs.BadRequest("设备地址必须是 ip:port")
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return "", errs.BadRequest("设备 IP 不合法")
	}
	if !ip.IsPrivate() && !ip.IsLoopback() {
		return "", errs.BadRequest("只允许同一内网的无线设备")
	}
	return net.JoinHostPort(host, port), nil
}

// alive 真的在这条无线连接上执行一条命令：adb connect 回「已连接」不代表连接可用。
func (s *Service) alive(ctx context.Context, addr string) bool {
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, _, err := s.adb.Shell(pctx, addr, "echo ok")
	return err == nil && strings.Contains(out, "ok")
}

// connect 连上并确认可用。adb server 里可能留着失效的旧连接（手机 adbd 重启、换过网络后），
// 这时 adb connect 只会回「already connected」而不会真的重连，所以先断开再连，最后实际跑一条命令验证。
func (s *Service) connect(ctx context.Context, addr string) error {
	if s.alive(ctx, addr) {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	_ = s.adb.Disconnect(cctx, addr)
	if err := s.adb.Connect(cctx, addr); err != nil {
		return err
	}
	for i := 0; i < 3; i++ { // 刚连上要一小会儿才从 connecting 变成 device
		if s.alive(ctx, addr) {
			return nil
		}
		s.wait(ctx, retryWait/2)
	}
	return errors.New("已连上 " + addr + " 但执行不了命令（手机可能关闭了调试或还没授权这台电脑）")
}

// --- 配对 / USB 转无线 ---

// PairAndConnect Android 11+：adb pair 配对后 adb connect 连接，并记住地址供自动重连。
func (s *Service) PairAndConnect(ctx context.Context, pairAddr, code, connectAddr string) error {
	if strings.TrimSpace(pairAddr) == "" || strings.TrimSpace(code) == "" {
		return errs.BadRequest("配对地址和配对码不能为空")
	}
	if strings.TrimSpace(connectAddr) == "" {
		return errs.BadRequest("连接地址不能为空")
	}
	if _, _, err := net.SplitHostPort(strings.TrimSpace(connectAddr)); err != nil {
		return errs.BadRequest("连接地址必须是 ip:port")
	}
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	if err := s.adb.Pair(pctx, strings.TrimSpace(pairAddr), strings.TrimSpace(code)); err != nil {
		cancel()
		return errs.BadRequest("配对失败：%s", err.Error())
	}
	cancel()
	if err := s.connect(ctx, connectAddr); err != nil {
		return errs.BadRequest("配对成功但连接失败：%s", err.Error())
	}
	return s.remember(ctx, connectAddr, "", "", "", "", "default", 0)
}

// TcpipAndConnect Android 10 及以下：USB 一次 adb tcpip 5555，再转无线连接。
func (s *Service) TcpipAndConnect(ctx context.Context, serial string, port int) (string, error) {
	serial = strings.TrimSpace(serial)
	if serial == "" {
		return "", errs.BadRequest("USB 序列号不能为空")
	}
	if port <= 0 {
		port = 5555
	}
	tctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	addr, err := s.adb.Tcpip(tctx, serial, port)
	cancel()
	if err != nil {
		return "", errs.BadRequest("开启 TCP 模式失败：%s", err.Error())
	}
	if err := s.connect(ctx, addr); err != nil {
		return "", errs.BadRequest("已开启 TCP 模式但连接失败：%s", err.Error())
	}
	if err := s.remember(ctx, addr, serial, "", "", "", "default", 0); err != nil {
		return "", err
	}
	return addr, nil
}

// remember 记住一条无线连接（幂等）。
func (s *Service) remember(ctx context.Context, addr, identity, brand, model, android, workspace string, providerID int64) error {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return err
	}
	if workspace == "" {
		workspace = "default"
	}
	_, err = s.db.Exec(`INSERT INTO wireless_devices(addr,identity,brand,model,android_version,ip,port,workspace,provider_id,status,last_seen_at,created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(addr) DO UPDATE SET status=excluded.status,last_seen_at=excluded.last_seen_at`,
		addr, identity, brand, model, android, host, portOf(addr), workspace, providerID, DevOnline, store.Now(), store.Now())
	return err
}

func portOf(addr string) int {
	_, p, err := net.SplitHostPort(addr)
	if err != nil {
		return 0
	}
	var n int
	_, _ = fmt.Sscanf(p, "%d", &n)
	return n
}

// --- 记忆设备管理 ---

func (s *Service) ListDevices() ([]Remembered, error) {
	rows, err := s.db.Query(`SELECT id,addr,identity,brand,model,android_version,ip,port,workspace,provider_id,status,last_seen_at,created_at FROM wireless_devices ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Remembered{}
	for rows.Next() {
		var d Remembered
		var last, created string
		var lastNull sql.NullString
		if err := rows.Scan(&d.ID, &d.Addr, &d.Identity, &d.Brand, &d.Model, &d.AndroidVersion, &d.IP, &d.Port,
			&d.Workspace, &d.ProviderID, &d.Status, &lastNull, &created); err != nil {
			return nil, err
		}
		last = lastNull.String
		d.LastSeenAt = store.PN(sql.NullString{String: last, Valid: last != ""})
		d.CreatedAt = store.P(created)
		out = append(out, d)
	}
	return out, rows.Err()
}

// SetOffline 平台侧下线：标记离线，不再自动重连（删除记录才会停止重连；下线仅改状态）。
func (s *Service) SetOffline(id int64) (bool, error) {
	res, err := s.db.Exec(`UPDATE wireless_devices SET status=? WHERE id=? AND status!=?`, DevOffline, id, DevOffline)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Forget 删除记忆（连同自动重连）；平台设备记录由 Provider 上报流程自然转离线。
func (s *Service) Forget(id int64) (bool, error) {
	res, err := s.db.Exec(`DELETE FROM wireless_devices WHERE id=?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// Reconnect 对所有非 online 的记忆地址重试 adb connect。
func (s *Service) Reconnect(ctx context.Context) {
	// 标着在线的也要查：Wi-Fi 断过、手机重启后连接会悄悄失效，不查就永远不会重连
	rows, err := s.db.Query(`SELECT id,addr,status FROM wireless_devices WHERE addr!=''`)
	if err != nil {
		return
	}
	type item struct {
		id           int64
		addr, status string
	}
	var todo []item
	for rows.Next() {
		var it item
		if rows.Scan(&it.id, &it.addr, &it.status) == nil {
			todo = append(todo, it)
		}
	}
	rows.Close()
	for _, it := range todo {
		if ctx.Err() != nil {
			return
		}
		if s.alive(ctx, it.addr) {
			_, _ = s.db.Exec(`UPDATE wireless_devices SET status=?,last_seen_at=? WHERE id=?`, DevOnline, store.Now(), it.id)
			continue
		}
		if err := s.connect(ctx, it.addr); err != nil {
			if it.status != DevOffline {
				_, _ = s.db.Exec(`UPDATE wireless_devices SET status=? WHERE id=?`, DevOffline, it.id)
			}
			continue
		}
		_, _ = s.db.Exec(`UPDATE wireless_devices SET status=?,last_seen_at=? WHERE id=?`, DevOnline, store.Now(), it.id)
		s.publish("wireless.reconnected", map[string]any{"deviceId": it.id, "addr": it.addr})
	}
}

// ReconnectLoop 后台自动重连循环。
func (s *Service) ReconnectLoop(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 30 * time.Second
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Reconnect(ctx)
		}
	}
}

func (s *Service) publish(kind string, data map[string]any) {
	if s.bus == nil {
		return
	}
	data["kind"] = kind
	s.bus.Publish("alert", map[string]any{"level": "info", "kind": kind, "message": kind, "data": data})
}

// TokenInfo 只读查询令牌状态（报名页展示用，不消费令牌）。
func (s *Service) TokenInfo(plain string) (*Token, error) {
	var t Token
	var created, expires string
	var used sql.NullString
	err := s.db.QueryRow(`SELECT id,workspace,provider_id,status,created_by,created_at,expires_at,used_at FROM pair_tokens WHERE token_hash=?`, hashToken(plain)).
		Scan(&t.ID, &t.Workspace, &t.ProviderID, &t.Status, &t.CreatedBy, &created, &expires, &used)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errs.NotFound("配对令牌不存在或已失效")
	}
	if err != nil {
		return nil, err
	}
	t.CreatedAt, t.ExpiresAt = store.P(created), store.P(expires)
	t.UsedAt = store.PN(used)
	if t.Status == TokenPending && s.now().After(t.ExpiresAt) {
		t.Status = "expired"
	}
	return &t, nil
}

// --- 一键转无线 / 控制程序心跳（REQ-028 简化）---

// BatchResult 批量转无线逐台结果。
type BatchResult struct {
	DeviceID int64  `json:"deviceId"`
	Serial   string `json:"serial,omitempty"`
	Addr     string `json:"addr,omitempty"`
	OK       bool   `json:"ok"`
	Message  string `json:"message"`
}

// agentAPKFile 优先用配置的路径；找不到时用编进二进制的内置 APK（写到临时文件供 adb install）。
func (s *Service) agentAPKFile() (string, func(), error) {
	if s.agentAPKPath != "" {
		if _, err := os.Stat(s.agentAPKPath); err == nil {
			return s.agentAPKPath, func() {}, nil
		}
	}
	if len(agentapk.APK) == 0 {
		return "", func() {}, errs.NotFound("控制程序安装包不存在")
	}
	f, err := os.CreateTemp("", "dc-agent-*.apk")
	if err != nil {
		return "", func() {}, err
	}
	if _, err := f.Write(agentapk.APK); err != nil {
		_ = f.Close()
		_ = os.Remove(f.Name())
		return "", func() {}, err
	}
	_ = f.Close()
	return f.Name(), func() { _ = os.Remove(f.Name()) }, nil
}

// ConvertUSBToWireless 按设备墙勾选的 deviceIds 在服务端解析 adbSerial（用户不用填/找设备号），
// 逐台：adb tcpip → adb connect → adb install 内置控制程序 → 拉起并注册 → 记住地址。
// 单台失败不影响其他设备。
func (s *Service) ConvertUSBToWireless(ctx context.Context, deviceIDs []int64, port int) ([]BatchResult, error) {
	if len(deviceIDs) == 0 {
		return nil, errs.BadRequest("请先勾选设备")
	}
	if len(deviceIDs) > 50 {
		deviceIDs = deviceIDs[:50]
	}
	if port <= 0 || port > 65535 {
		port = 5555
	}
	out := make([]BatchResult, 0, len(deviceIDs))
	for _, id := range deviceIDs {
		r := BatchResult{DeviceID: id}
		var usb, serial, conn string
		var providerID int64
		if err := s.db.QueryRow(`SELECT adb_serial,serial,conn_state,provider_id FROM devices WHERE id=?`, id).
			Scan(&usb, &serial, &conn, &providerID); err != nil {
			r.Message = "设备不存在"
			out = append(out, r)
			continue
		}
		r.Serial = serial
		if conn != "online" {
			r.Message = "设备不在线"
			out = append(out, r)
			continue
		}
		if strings.Contains(usb, ":") {
			r.Message = "已是无线连接"
			out = append(out, r)
			continue
		}
		// 1) 先走 USB 把控制程序装上：USB 最稳，后面取不到 IP 时还要靠它上报地址
		installed, agentOK := "", false
		if apkPath, cleanup, aerr := s.agentAPKFile(); aerr == nil {
			ictx, icancel := context.WithTimeout(ctx, 120*time.Second)
			o, ierr := s.adb.Install(ictx, usb, apkPath, true)
			icancel()
			cleanup()
			if reason := adb.InstallFailure(o); reason != "" {
				installed = "；控制程序安装失败：" + reason
			} else if ierr != nil {
				installed = "；控制程序安装失败：" + ierr.Error()
			} else {
				installed, agentOK = "；已装控制程序", true
			}
		}
		// 2) 开无线调试端口并取手机地址；adb 取不到时让控制程序自己上报
		tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		addr, err := s.adb.Tcpip(tctx, usb, port)
		cancel()
		registered := false
		if err != nil && errors.Is(err, adb.ErrNoIP) {
			if agentOK {
				if a := s.addrViaAgent(ctx, usb, serial, providerID); a != "" {
					addr, err, registered = a, nil, true
				}
			}
			if err != nil {
				r.Message = "手机没连 Wi-Fi，或和这台电脑不在同一个网络：让手机连上同一个 Wi-Fi 后再点一次即可（线先别拔）"
				out = append(out, r)
				continue
			}
		}
		if err != nil {
			r.Message = "开启无线调试失败：" + err.Error()
			out = append(out, r)
			continue
		}
		// 3) 连接：手机上的 adbd 刚重启，头一两秒可能连不上，重试几次
		// adb server 里若留着这台手机的旧无线连接，它会在 adbd 重启的瞬间还「活着」一下，
		// 不能拿它当成功：先断掉、等 adbd 重启完，再重新连并验证。
		dctx, dcancel := context.WithTimeout(ctx, 5*time.Second)
		_ = s.adb.Disconnect(dctx, addr)
		dcancel()
		s.wait(ctx, retryWait)
		if err := s.connectRetry(ctx, addr, 8); err != nil {
			r.Message = "已开启无线调试，但连不上 " + addr + "：请确认手机和这台电脑在同一个 Wi-Fi（没有开 AP 隔离 / 访客网络），再点一次。线先别拔"
			out = append(out, r)
			continue
		}
		r.Addr = addr
		// 4) 拉起控制程序注册并常驻心跳（上一步靠它拿到地址的已经注册过）
		if agentOK && !registered {
			if _, plain, terr := s.CreateToken("usb-to-wireless", "default", providerID, 10*time.Minute); terr == nil {
				s.launchAgent(ctx, addr, plain, serial)
			}
		}
		if err := s.remember(ctx, addr, serial, "", "", "", "default", providerID); err != nil {
			r.Message = "已连接但记住设备失败：" + err.Error()
			out = append(out, r)
			continue
		}
		r.OK = true
		r.Message = "一键转无线成功，已验证无线连接可用，可以拔线" + installed
		s.publish("wireless.usb-converted", map[string]any{"deviceId": id, "addr": addr})
		out = append(out, r)
	}
	return out, nil
}

// retryWait 连接 / 轮询的间隔（测试里调小）。
var retryWait = time.Second

func (s *Service) wait(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// connectRetry adb connect，失败按间隔重试。
func (s *Service) connectRetry(ctx context.Context, addr string, tries int) error {
	var err error
	for i := 0; i < tries; i++ {
		if err = s.connect(ctx, addr); err == nil {
			return nil
		}
		if ctx.Err() != nil {
			break
		}
		s.wait(ctx, retryWait)
	}
	return err
}

// launchAgent 在手机上拉起控制程序，传入平台地址 / 一次性令牌 / 设备序列号，让它自动注册并常驻心跳。
func (s *Service) launchAgent(ctx context.Context, adbSerial, token, serial string) bool {
	q := func(v string) string { return "'" + strings.ReplaceAll(v, "'", "") + "'" }
	lctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	_, code, err := s.adb.Shell(lctx, adbSerial, "am start -n com.vcstrong.devicecloud.agent/.MainActivity --es url "+q(s.baseURL)+" --es token "+q(token)+" --es serial "+q(serial))
	return err == nil && code == 0
}

// addrViaAgent adb 取不到手机 IP 时的兜底：等 USB 回来 → 拉起控制程序 → 它用一次性令牌上报自己的 IP，
// 平台按令牌查到地址。拿不到返回空串。
func (s *Service) addrViaAgent(ctx context.Context, usb, serial string, providerID int64) string {
	tok, plain, err := s.CreateToken("usb-to-wireless", "default", providerID, 10*time.Minute)
	if err != nil {
		return ""
	}
	launched := false
	for i := 0; i < 10 && !launched && ctx.Err() == nil; i++ { // adb tcpip 之后 USB 要几秒才回来
		if launched = s.launchAgent(ctx, usb, plain, serial); !launched {
			s.wait(ctx, retryWait)
		}
	}
	if !launched {
		return ""
	}
	for i := 0; i < 20 && ctx.Err() == nil; i++ {
		var addr string
		if err := s.db.QueryRow(`SELECT addr FROM wireless_devices WHERE token_id=?`, tok.ID).Scan(&addr); err == nil && addr != "" {
			return addr
		}
		s.wait(ctx, retryWait)
	}
	return ""
}

// HeartbeatInput 控制程序常驻心跳。
type HeartbeatInput struct {
	AgentToken string `json:"agentToken"`
	IP         string `json:"ip"`
	Network    string `json:"network"`
	Battery    int    `json:"battery"`
	Charging   bool   `json:"charging"`
}

// Heartbeat 凭注册时下发的一次性 agentToken 更新在线时间；token 不落明文。
func (s *Service) Heartbeat(ctx context.Context, in HeartbeatInput) error {
	if in.AgentToken == "" {
		return errs.BadRequest("agentToken 不能为空")
	}
	var id int64
	if err := s.db.QueryRow(`SELECT id FROM wireless_devices WHERE agent_token_hash=?`, hashToken(in.AgentToken)).Scan(&id); err != nil {
		return errs.Unauthorized("设备令牌无效")
	}
	sets := []string{"last_seen_at=?", "status=?"}
	args := []any{store.Now(), DevOnline}
	if in.IP != "" && net.ParseIP(in.IP) != nil {
		sets = append(sets, "ip=?")
		args = append(args, in.IP)
	}
	if in.Network != "" {
		sets = append(sets, "network=?")
		args = append(args, in.Network)
	}
	args = append(args, id)
	_, err := s.db.Exec(`UPDATE wireless_devices SET `+strings.Join(sets, ",")+` WHERE id=?`, args...)
	return err
}
