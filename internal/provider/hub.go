package provider

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/VcStrong/device-cloud/internal/adb"
	"github.com/VcStrong/device-cloud/internal/audit"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/store"
)

// Hub 端：接收 Provider 的 WSS 连接（/ws/provider）。
type Hub struct {
	db    *store.DB
	dev   *device.Service
	bus   *events.Bus
	audit *audit.Service
	token string

	mu     sync.Mutex
	conns  map[int64]*pconn
	locals map[string]localProvider
}

// localProvider 内置 Provider：用每次进程启动随机生成的专用 token 认证，
// 远程 Provider 就算同名也拿不到本机 adb（REQ-019）。
type localProvider struct {
	client adb.Client
	token  string
}

type ProviderInfo struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	Host       string     `json:"host"`
	Status     string     `json:"status"`
	Version    string     `json:"version"`
	LastSeenAt *time.Time `json:"lastSeenAt"`
	Devices    int        `json:"devices"`
}

func NewHub(db *store.DB, dev *device.Service, bus *events.Bus, au *audit.Service, token string) *Hub {
	return &Hub{db: db, dev: dev, bus: bus, audit: au, token: token, conns: map[int64]*pconn{}, locals: map[string]localProvider{}}
}

// RegisterLocal 内置 Provider：同进程，设备操作直接走本机 adb。返回内置 Provider 连接 Hub 用的专用 token。
func (h *Hub) RegisterLocal(name string, c adb.Client) string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	tok := "local_" + hex.EncodeToString(b)
	h.mu.Lock()
	defer h.mu.Unlock()
	h.locals[name] = localProvider{client: c, token: tok}
	return tok
}

func presented(r *http.Request) string {
	t := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if t == "" {
		t = r.URL.Query().Get("token")
	}
	return t
}

func eq(a, b string) bool { return b != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }

// checkToken 返回 (通过, 是否内置 Provider 专用 token)。
func (h *Hub) checkToken(r *http.Request) (bool, bool) {
	t := presented(r)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, l := range h.locals {
		if eq(t, l.token) {
			return true, true
		}
	}
	return eq(t, h.token), false
}

// ServeWS 处理 /ws/provider。
func (h *Hub) ServeWS(w http.ResponseWriter, r *http.Request) {
	authOK, isLocal := h.checkToken(r)
	if !authOK {
		http.Error(w, `{"code":40101,"message":"Provider Token 无效"}`, http.StatusUnauthorized)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	c.SetReadLimit(64 << 20)
	defer c.CloseNow()
	ctx := r.Context()

	hctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	var hello Msg
	err = readMsg(hctx, c, &hello)
	cancel()
	if err != nil || hello.Type != "hello" || hello.Name == "" {
		c.Close(websocket.StatusPolicyViolation, "expect hello")
		return
	}
	pid, err := h.upsertProvider(hello)
	if err != nil {
		c.Close(websocket.StatusInternalError, "register failed")
		return
	}
	pc := &pconn{c: c, id: pid, pending: map[int64]chan Msg{}}
	h.mu.Lock()
	if old := h.conns[pid]; old != nil {
		old.c.Close(websocket.StatusGoingAway, "replaced")
	}
	h.conns[pid] = pc
	lp, named := h.locals[hello.Name]
	h.mu.Unlock()
	if isLocal && named && eq(presented(r), lp.token) {
		h.dev.SetClient(pid, lp.client)
	} else {
		h.dev.SetClient(pid, &remoteClient{pc: pc})
	}
	if err := pc.write(ctx, Msg{Type: "welcome", ProviderID: pid}); err != nil {
		return
	}
	slog.Info("Provider 已连接", "id", pid, "name", hello.Name)
	h.bus.Publish("provider.online", map[string]any{"id": pid, "name": hello.Name})

	defer func() {
		h.mu.Lock()
		if h.conns[pid] == pc {
			delete(h.conns, pid)
			h.mu.Unlock()
			_, _ = h.db.Exec(`UPDATE providers SET status='offline' WHERE id=?`, pid)
			h.dev.SetClient(pid, nil)
			// Provider 断开：名下设备标离线，租约按宽限期处理（REQ-019）
			h.dev.ProviderOffline(pid)
			h.bus.Publish("alert", map[string]any{"level": "error", "kind": "provider.offline", "message": fmt.Sprintf("Provider %s 已断开", hello.Name)})
			h.audit.Log(nil, "", "provider.offline", 0, "provider="+hello.Name, "断开")
		} else {
			h.mu.Unlock()
		}
		pc.failPending()
	}()

	// 模式同步：告诉 Provider 哪些设备在执行中（心跳 5 秒）
	mctx, mcancel := context.WithCancel(ctx)
	defer mcancel()
	go h.modesLoop(mctx, pc)

	for {
		// 连续 3 个心跳周期没消息判定断开
		rctx, cancel := context.WithTimeout(ctx, 3*HeartbeatInterval*time.Second+2*time.Second)
		var m Msg
		err := readMsg(rctx, c, &m)
		cancel()
		if err != nil {
			slog.Warn("Provider 连接结束", "id", pid, "err", err)
			return
		}
		_, _ = h.db.Exec(`UPDATE providers SET last_seen_at=?, status='online' WHERE id=?`, store.Now(), pid)
		switch m.Type {
		case "devices":
			h.dev.SyncProvider(pid, m.Devices)
		case "device":
			if m.Device != nil {
				if _, err := h.dev.Apply(pid, *m.Device); err != nil {
					slog.Warn("apply device", "err", err)
				}
			}
		case "result":
			pc.deliver(m)
		}
	}
}

func (h *Hub) modesLoop(ctx context.Context, pc *pconn) {
	last := ""
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		run := h.dev.Running(pc.id)
		key := strings.Join(run, ",")
		if key == last {
			continue
		}
		if pc.write(ctx, Msg{Type: "modes", Running: run}) == nil {
			last = key
		}
	}
}

func (h *Hub) upsertProvider(m Msg) (int64, error) {
	now := store.Now()
	var id int64
	err := h.db.QueryRow(`SELECT id FROM providers WHERE name=?`, m.Name).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		res, err := h.db.Exec(`INSERT INTO providers(name,host,status,version,last_seen_at,created_at) VALUES(?,?,?,?,?,?)`, m.Name, m.Host, "online", m.Version, now, now)
		if err != nil {
			return 0, err
		}
		return res.LastInsertId()
	}
	if err != nil {
		return 0, err
	}
	_, err = h.db.Exec(`UPDATE providers SET host=?, status='online', version=?, last_seen_at=? WHERE id=?`, m.Host, m.Version, now, id)
	return id, err
}

// Providers 健康检查用。
func (h *Hub) Providers() []ProviderInfo {
	rows, err := h.db.Query(`SELECT p.id,p.name,p.host,p.status,p.version,p.last_seen_at,(SELECT COUNT(*) FROM devices d WHERE d.provider_id=p.id AND d.conn_state!='offline') FROM providers p ORDER BY p.id`)
	if err != nil {
		return nil
	}
	defer rows.Close()
	out := []ProviderInfo{}
	for rows.Next() {
		var p ProviderInfo
		var last sql.NullString
		if rows.Scan(&p.ID, &p.Name, &p.Host, &p.Status, &p.Version, &last, &p.Devices) == nil {
			p.LastSeenAt = store.PN(last)
			h.mu.Lock()
			if h.conns[p.ID] == nil {
				p.Status = "offline"
			}
			h.mu.Unlock()
			out = append(out, p)
		}
	}
	return out
}

// MarkAllOffline 启动时把上次遗留的状态清掉（Provider 会重新上报）。
func (h *Hub) MarkAllOffline() {
	_, _ = h.db.Exec(`UPDATE providers SET status='offline'`)
	now := store.Now()
	_, _ = h.db.Exec(`UPDATE devices SET conn_state='offline', status='offline', offline_since=COALESCE(offline_since, ?) WHERE conn_state!='offline'`, now)
}

// --- 连接与远程 RPC ---

type pconn struct {
	c       *websocket.Conn
	id      int64
	wmu     sync.Mutex
	pmu     sync.Mutex
	pending map[int64]chan Msg
	seq     atomic.Int64
}

func (p *pconn) write(ctx context.Context, m Msg) error {
	p.wmu.Lock()
	defer p.wmu.Unlock()
	wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	b, _ := json.Marshal(m)
	return p.c.Write(wctx, websocket.MessageText, b)
}

func (p *pconn) call(ctx context.Context, m Msg) (Msg, error) {
	m.ID = p.seq.Add(1)
	ch := make(chan Msg, 1)
	p.pmu.Lock()
	p.pending[m.ID] = ch
	p.pmu.Unlock()
	defer func() {
		p.pmu.Lock()
		delete(p.pending, m.ID)
		p.pmu.Unlock()
	}()
	if err := p.write(ctx, m); err != nil {
		return Msg{}, err
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return Msg{}, errors.New("Provider 已断开")
		}
		return r, nil
	case <-ctx.Done():
		return Msg{}, ctx.Err()
	}
}

func (p *pconn) deliver(m Msg) {
	p.pmu.Lock()
	ch := p.pending[m.ID]
	p.pmu.Unlock()
	if ch != nil {
		ch <- m
	}
}

func (p *pconn) failPending() {
	p.pmu.Lock()
	defer p.pmu.Unlock()
	for id, ch := range p.pending {
		close(ch)
		delete(p.pending, id)
	}
}

var errRemoteUnsupported = errors.New("远程 Provider 暂不支持该操作（本期只支持内置 Provider 的完整能力）")

// remoteClient 远程 Provider 的设备操作：本期支持 shell / exec-out（截图、信息、群控命令），
// 投屏、装包、文件传输需要内置 Provider（多机部署放到 M3）。
type remoteClient struct{ pc *pconn }

func (r *remoteClient) Version(ctx context.Context) (string, error) { return "remote", nil }
func (r *remoteClient) StartServer(ctx context.Context) error       { return nil }
func (r *remoteClient) TrackDevices(ctx context.Context) (<-chan []adb.Entry, error) {
	return nil, errRemoteUnsupported
}
func (r *remoteClient) Shell(ctx context.Context, serial, cmd string) (string, int, error) {
	m, err := r.pc.call(ctx, Msg{Type: "exec", Serial: serial, Cmd: cmd})
	if err != nil {
		return "", -1, err
	}
	if !m.OK {
		return m.Output, m.Code, errors.New(m.Error)
	}
	return m.Output, m.Code, nil
}
func (r *remoteClient) ExecOut(ctx context.Context, serial, cmd string) ([]byte, error) {
	m, err := r.pc.call(ctx, Msg{Type: "exec", Serial: serial, Cmd: cmd, Binary: true})
	if err != nil {
		return nil, err
	}
	if !m.OK {
		return nil, errors.New(m.Error)
	}
	return m.Data, nil
}
func (r *remoteClient) Push(ctx context.Context, serial, local, remote string) error {
	return errRemoteUnsupported
}
func (r *remoteClient) Pull(ctx context.Context, serial, remote, local string) error {
	return errRemoteUnsupported
}
func (r *remoteClient) Install(ctx context.Context, serial, apk string, reinstall bool) (string, error) {
	return "", errRemoteUnsupported
}
func (r *remoteClient) Forward(ctx context.Context, serial, local, remote string) error {
	return errRemoteUnsupported
}
func (r *remoteClient) ForwardRemove(ctx context.Context, serial, local string) error { return nil }
func (r *remoteClient) Connect(ctx context.Context, addr string) error                { return errRemoteUnsupported }
func (r *remoteClient) Disconnect(ctx context.Context, addr string) error             { return errRemoteUnsupported }
func (r *remoteClient) Reconnect(ctx context.Context, serial string) error {
	return errRemoteUnsupported
}
func (r *remoteClient) Pair(ctx context.Context, addr, code string) error {
	return errRemoteUnsupported
}
func (r *remoteClient) Tcpip(ctx context.Context, serial string, port int) (string, error) {
	return "", errRemoteUnsupported
}
func (r *remoteClient) Command(ctx context.Context, serial string, args ...string) *exec.Cmd {
	return exec.CommandContext(ctx, "sh", "-c", "echo '远程 Provider 暂不支持该操作' >&2; exit 1")
}

// ProviderNode Provider 节点视图（REQ-023 M3 多 Provider）。
type ProviderNode struct {
	ProviderInfo
	Healthy bool   `json:"healthy"`
	Role    string `json:"role"` // local | remote
}

// Nodes 节点列表 + 健康标记（近 30 秒有心跳为健康）。
func (h *Hub) Nodes() []ProviderNode {
	ps := h.Providers()
	out := make([]ProviderNode, 0, len(ps))
	for _, p := range ps {
		healthy := p.Status == "online" && p.LastSeenAt != nil && time.Since(*p.LastSeenAt) < 30*time.Second
		role := "remote"
		// 内置 Provider 名匹配本机 hostname 的视为 local（仅用于展示，不影响权限）
		if hostname, _ := os.Hostname(); hostname != "" && p.Name == hostname {
			role = "local"
		}
		out = append(out, ProviderNode{ProviderInfo: p, Healthy: healthy, Role: role})
	}
	return out
}

// Evict 摘除节点：断开连接、清客户端、名下设备标离线、租约走宽限期（REQ-023）。
func (h *Hub) Evict(id int64) error {
	h.mu.Lock()
	pc := h.conns[id]
	if pc != nil {
		delete(h.conns, id)
	}
	h.mu.Unlock()
	if pc != nil {
		pc.c.Close(websocket.StatusGoingAway, "节点被摘除")
		pc.failPending()
	}
	h.dev.SetClient(id, nil)
	h.dev.ProviderOffline(id)
	_, err := h.db.Exec(`UPDATE providers SET status='offline' WHERE id=?`, id)
	if err != nil {
		return err
	}
	h.audit.Log(nil, "", "provider.evict", 0, fmt.Sprintf("providerId=%d", id), "ok")
	h.bus.Publish("alert", map[string]any{"level": "warn", "kind": "provider.evicted", "message": fmt.Sprintf("Provider %d 已被摘除", id)})
	return nil
}
