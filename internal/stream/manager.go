// Package stream 远程投屏与控制：scrcpy-server、adb forward、视频 WS（H.264 NAL 透传）/
// 控制 WS（seq+ACK+幂等）、快照模式、截图、录屏封装 MP4（REQ-008～REQ-010）。
package stream

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/lease"
	"github.com/VcStrong/device-cloud/internal/report"
)

// WS 关闭码。
const (
	CloseUnauthorized = 4401 // token 无效 / 过期
	CloseNoLease      = 4403 // 没有租约 / 租约不是你的 / 租约被释放（REQ-009）
	CloseUnavailable  = 4409 // 设备离线 / 不可用（客户端应退避重连）
)

type Manager struct {
	dev        *device.Service
	leases     *lease.Service
	arts       *report.Artifacts
	bus        *events.Bus
	serverPath string
	maxLive    int
	recordMax  time.Duration

	mu       sync.Mutex
	sessions map[int64]*session
	starting map[int64]chan struct{}
	live     []*viewer
	conns    map[int64]map[*websocket.Conn]struct{}
	idem     map[int64]*idemCache
	recs     map[int64]*recorder
	lastRec  map[int64]lastRecording
}

type lastRecording struct {
	leaseID  int64
	artifact *report.Artifact
}

func NewManager(dev *device.Service, leases *lease.Service, arts *report.Artifacts, bus *events.Bus, serverPath string, maxLive int, recordMax time.Duration) *Manager {
	if maxLive <= 0 {
		maxLive = 6
	}
	if recordMax <= 0 {
		recordMax = 10 * time.Minute
	}
	m := &Manager{dev: dev, leases: leases, arts: arts, bus: bus, serverPath: serverPath, maxLive: maxLive, recordMax: recordMax,
		sessions: map[int64]*session{}, starting: map[int64]chan struct{}{}, conns: map[int64]map[*websocket.Conn]struct{}{},
		idem: map[int64]*idemCache{}, recs: map[int64]*recorder{}, lastRec: map[int64]lastRecording{}}
	// 租约释放：5 秒内关掉控制 / 视频通道（REQ-006）
	leases.OnRelease(func(l *lease.Lease, reason string) {
		m.CloseDevice(l.DeviceID, CloseNoLease, lease.ReasonText(reason))
		m.mu.Lock()
		delete(m.idem, l.ID)
		m.mu.Unlock()
		if reason != lease.ReasonOffline {
			if _, err := m.StopRecording(l.DeviceID, l.ID); err == nil {
				slog.Info("租约释放，录屏已停止", "device", l.DeviceID)
			}
		}
	})
	return m
}

// getSession 取（或启动）设备的 scrcpy 会话。
func (m *Manager) getSession(ctx context.Context, deviceID int64, q string) (*session, error) {
	for {
		m.mu.Lock()
		if s := m.sessions[deviceID]; s != nil && s.alive() {
			m.mu.Unlock()
			return s, nil
		}
		if ch, ok := m.starting[deviceID]; ok {
			m.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		ch := make(chan struct{})
		m.starting[deviceID] = ch
		m.mu.Unlock()

		s, err := m.startSession(deviceID, q)
		m.mu.Lock()
		delete(m.starting, deviceID)
		if err == nil {
			m.sessions[deviceID] = s
		}
		m.mu.Unlock()
		close(ch)
		return s, err
	}
}

func (m *Manager) startSession(deviceID int64, q string) (*session, error) {
	t, err := m.dev.Target(deviceID)
	if err != nil {
		return nil, err
	}
	qual, ok := Qualities[q]
	if !ok {
		qual = Qualities["medium"]
	}
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{m: m, deviceID: deviceID, target: t, quality: qual, ctx: ctx, cancel: cancel,
		subs: map[*viewer]struct{}{}, done: make(chan struct{})}
	if err := s.start(); err != nil {
		s.close("start failed")
		return nil, errs.DeviceFailed("%v", err)
	}
	slog.Info("scrcpy 会话已启动", "device", deviceID, "size", fmt.Sprintf("%dx%d", s.width, s.height), "quality", qual.Name)
	return s, nil
}

func (m *Manager) removeSession(s *session) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.sessions[s.deviceID] == s {
		delete(m.sessions, s.deviceID)
	}
}

// restartSession 切换画质：重启会话，订阅者自动迁移。
func (m *Manager) restartSession(deviceID int64, q string) error {
	m.mu.Lock()
	old := m.sessions[deviceID]
	m.mu.Unlock()
	if old != nil && old.quality.Name == q {
		return nil
	}
	var viewers []*viewer
	var rec *recorder
	if old != nil {
		old.mu.Lock()
		for v := range old.subs {
			viewers = append(viewers, v)
		}
		old.subs = map[*viewer]struct{}{}
		rec = old.recorder
		old.recorder = nil
		old.refs++ // 防止旧会话关闭时通知离线
		old.mu.Unlock()
		old.close("quality change")
	}
	s, err := m.getSession(context.Background(), deviceID, q)
	if err != nil {
		for _, v := range viewers {
			v.sessionEnded("切换画质失败")
		}
		if rec != nil {
			rec.finish("device_offline")
		}
		return err
	}
	if rec != nil {
		s.mu.Lock()
		s.recorder = rec
		rec.s = s
		s.mu.Unlock()
	}
	for _, v := range viewers {
		v.sess = s
		s.addViewer(v)
		info, pk := s.bootstrap()
		v.sendText(info)
		for _, p := range pk {
			v.sendPacket(p)
		}
	}
	return nil
}

func (m *Manager) track(deviceID int64, c *websocket.Conn) func() {
	m.mu.Lock()
	if m.conns[deviceID] == nil {
		m.conns[deviceID] = map[*websocket.Conn]struct{}{}
	}
	m.conns[deviceID][c] = struct{}{}
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		delete(m.conns[deviceID], c)
		m.mu.Unlock()
	}
}

// CloseDevice 关闭某设备的全部视频 / 控制 WS。
func (m *Manager) CloseDevice(deviceID int64, code int, reason string) {
	m.mu.Lock()
	var list []*websocket.Conn
	for c := range m.conns[deviceID] {
		list = append(list, c)
	}
	m.mu.Unlock()
	// 每条连接各自关（关闭握手最多等几秒），互不拖累
	for _, c := range list {
		go func(c *websocket.Conn) { _ = c.Close(websocket.StatusCode(code), truncReason(reason)) }(c)
	}
}

func truncReason(s string) string {
	// close reason 最长 123 字节
	b := []byte(s)
	for len(b) > 120 {
		s = string([]rune(s)[:len([]rune(s))-1])
		b = []byte(s)
	}
	return s
}

// LiveCount 当前实时投屏路数。
func (m *Manager) LiveCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.live)
}

// addLive 第 7 路打开时，把最早打开的那一路转成快照模式（REQ-020）。
func (m *Manager) addLive(v *viewer) {
	m.mu.Lock()
	m.live = append(m.live, v)
	var demote []*viewer
	for len(m.live) > m.maxLive {
		demote = append(demote, m.live[0])
		m.live = m.live[1:]
	}
	m.mu.Unlock()
	for _, d := range demote {
		d.switchMode("snapshot", 1, fmt.Sprintf("实时投屏已达 %d 路上限，已转为快照模式", m.maxLive))
	}
}

func (m *Manager) removeLive(v *viewer) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, x := range m.live {
		if x == v {
			m.live = append(m.live[:i], m.live[i+1:]...)
			return
		}
	}
}

// AuthResult API 层鉴权 + 租约校验结果。
type AuthResult struct {
	Principal *auth.Principal
	Lease     *lease.Lease
	Err       error
	// Recheck 定期复查登录态（Token 被删 / JWT 过期就断开）
	Recheck func() error
}

func closeFor(c *websocket.Conn, err error) {
	e := errs.As(err)
	code := CloseNoLease
	switch e.Code {
	case errs.CodeUnauthorized:
		code = CloseUnauthorized
	case errs.CodeUnavailable, errs.CodeDeviceFailed, errs.CodeNotFound:
		code = CloseUnavailable
	}
	_ = c.Close(websocket.StatusCode(code), truncReason(e.Msg))
}

func accept(w http.ResponseWriter, r *http.Request) (*websocket.Conn, error) {
	c, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true, CompressionMode: websocket.CompressionDisabled})
	if err != nil {
		return nil, err
	}
	c.SetReadLimit(1 << 20)
	return c, nil
}

// guardLease 接入后再校验一次租约（Accept 前校验到 track 之间可能已被释放），之后每 2 秒复查，
// 失效就以 4403 关闭（REQ-006/009）。返回 false 表示已关闭。
func (m *Manager) guardLease(ctx context.Context, c *websocket.Conn, deviceID int64, a AuthResult) bool {
	if _, err := m.leases.Validate(a.Principal, a.Lease.ID, deviceID); err != nil {
		closeFor(c, err)
		return false
	}
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if _, err := m.leases.Validate(a.Principal, a.Lease.ID, deviceID); err != nil {
					closeFor(c, err)
					return
				}
				if a.Recheck != nil {
					if err := a.Recheck(); err != nil {
						closeFor(c, err)
						return
					}
				}
			}
		}
	}()
	return true
}

// ServeVideo 视频 WS（REQ-008）。query：mode=live|snapshot，fps=1|2，quality=high|medium|low。
// 首条文本消息 {type:codec,...}，之后二进制消息是 H.264 Annex-B 包（config 包含 SPS/PPS）；
// 快照模式下二进制消息是 JPEG。文本消息：mode / rotation / codec / offline / pong。
func (m *Manager) ServeVideo(w http.ResponseWriter, r *http.Request, deviceID int64, a AuthResult) {
	c, err := accept(w, r)
	if err != nil {
		return
	}
	defer c.CloseNow()
	if a.Err != nil {
		closeFor(c, a.Err)
		return
	}
	untrack := m.track(deviceID, c)
	defer untrack()
	gctx, gcancel := context.WithCancel(r.Context())
	defer gcancel()
	if !m.guardLease(gctx, c, deviceID, a) {
		return
	}
	m.leases.MarkOpened(a.Lease.ID)

	q := r.URL.Query()
	mode := q.Get("mode")
	if mode != "snapshot" {
		mode = "live"
	}
	fps, _ := strconv.Atoi(q.Get("fps"))
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	v := newViewer(m, c, deviceID, cancel)
	go v.writeLoop(ctx)

	if mode == "live" {
		s, err := m.getSession(ctx, deviceID, q.Get("quality"))
		if err != nil {
			if errs.Is(err, errs.CodeUnavailable) || errs.Is(err, errs.CodeNotFound) {
				closeFor(c, err)
				return
			}
			// 投屏启动失败：退到快照模式
			v.switchMode("snapshot", 1, "实时投屏启动失败，已切换为快照模式："+errs.As(err).Msg)
		} else {
			v.attach(s)
			m.addLive(v)
			defer m.removeLive(v)
		}
	} else {
		v.switchMode("snapshot", fps, "")
	}
	go v.snapshotLoop(ctx)

	// 读客户端消息：mode / quality / ping
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			v.detach()
			return
		}
		var msg struct {
			Type    string `json:"type"`
			Mode    string `json:"mode"`
			Fps     int    `json:"fps"`
			Quality string `json:"quality"`
			Level   string `json:"level"`
			T       any    `json:"t"`
		}
		if json.Unmarshal(b, &msg) != nil {
			continue
		}
		switch msg.Type {
		case "ping":
			v.sendText(map[string]any{"type": "pong", "t": msg.T})
		case "mode":
			if msg.Mode == "live" {
				s, err := m.getSession(ctx, deviceID, "")
				if err != nil {
					v.sendText(map[string]any{"type": "mode", "mode": "snapshot", "reason": "实时投屏不可用：" + errs.As(err).Msg})
					continue
				}
				v.switchMode("live", 0, "")
				v.attach(s)
				m.removeLive(v)
				m.addLive(v)
			} else {
				m.removeLive(v)
				v.detach()
				v.switchMode("snapshot", msg.Fps, "")
			}
		case "quality":
			level := msg.Quality
			if level == "" {
				level = msg.Level
			}
			if _, ok := Qualities[level]; !ok {
				v.sendText(map[string]any{"type": "error", "message": "quality 只能是 high / medium / low"})
				continue
			}
			if err := m.restartSession(deviceID, level); err != nil {
				v.sendText(map[string]any{"type": "error", "message": errs.As(err).Msg})
			}
		}
	}
}

// --- 幂等缓存 ---

type idemCache struct {
	order []string
	m     map[string]Ack
}

func (m *Manager) idemGet(leaseID int64, key string) (Ack, bool) {
	if key == "" {
		return Ack{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.idem[leaseID]
	if c == nil {
		return Ack{}, false
	}
	a, ok := c.m[key]
	return a, ok
}

func (m *Manager) idemPut(leaseID int64, key string, a Ack) {
	if key == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	c := m.idem[leaseID]
	if c == nil {
		c = &idemCache{m: map[string]Ack{}}
		m.idem[leaseID] = c
	}
	if _, ok := c.m[key]; !ok {
		c.order = append(c.order, key)
	}
	c.m[key] = a
	for len(c.order) > 2000 {
		delete(c.m, c.order[0])
		c.order = c.order[1:]
	}
}

// ServeControl 控制 WS（REQ-009）：{seq,idem,type,...} → {ack:seq,ok,error}；按 seq 顺序执行，按 idem 去重。
func (m *Manager) ServeControl(w http.ResponseWriter, r *http.Request, deviceID int64, a AuthResult) {
	c, err := accept(w, r)
	if err != nil {
		return
	}
	defer c.CloseNow()
	if a.Err != nil {
		closeFor(c, a.Err)
		return
	}
	untrack := m.track(deviceID, c)
	defer untrack()
	ctx := r.Context()
	gctx, gcancel := context.WithCancel(ctx)
	defer gcancel()
	if !m.guardLease(gctx, c, deviceID, a) {
		return
	}
	m.leases.MarkOpened(a.Lease.ID)
	var wmu sync.Mutex
	send := func(v any) {
		b, _ := json.Marshal(v)
		wmu.Lock()
		defer wmu.Unlock()
		wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = c.Write(wctx, websocket.MessageText, b)
	}

	var s *session
	ensure := func() (*session, error) {
		if s != nil && s.alive() {
			return s, nil
		}
		if s != nil {
			s.releaseRef()
		}
		ns, err := m.getSession(ctx, deviceID, "")
		if err != nil {
			s = nil
			return nil, err
		}
		ns.acquireRef()
		s = ns
		ch, stop := ns.listenClipboard()
		go func() {
			defer stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ns.done:
					return
				case t := <-ch:
					send(map[string]any{"type": "clipboard", "text": t})
				}
			}
		}()
		return s, nil
	}
	defer func() {
		if s != nil {
			s.releaseRef()
		}
	}()
	adbMode := false
	if _, err := ensure(); err != nil {
		adbMode = true
		send(map[string]any{"type": "mode", "mode": "adb", "reason": "实时控制通道不可用，改用 adb input：" + errs.As(err).Msg})
	} else {
		send(map[string]any{"type": "ready"})
	}
	var lastSeq int64
	for {
		_, b, err := c.Read(ctx)
		if err != nil {
			return
		}
		var msg ControlMsg
		if err := json.Unmarshal(b, &msg); err != nil {
			send(Ack{Ack: 0, OK: false, Error: "消息格式错误"})
			continue
		}
		// 每条指令执行前都校验租约（REQ-009）
		if _, err := m.leases.Validate(a.Principal, a.Lease.ID, deviceID); err != nil {
			send(Ack{Ack: msg.Seq, OK: false, Error: errs.As(err).Msg})
			closeFor(c, err)
			return
		}
		if cached, ok := m.idemGet(a.Lease.ID, msg.Idem); ok {
			cached.Dup = true
			cached.Ack = msg.Seq
			send(cached)
			continue
		}
		if msg.Seq > 0 && msg.Seq <= lastSeq && msg.Idem == "" {
			send(Ack{Ack: msg.Seq, OK: true, Dup: true})
			continue
		}
		if msg.Seq > lastSeq {
			lastSeq = msg.Seq
		}
		ack := Ack{Ack: msg.Seq, OK: true}
		ectx, cancel := context.WithTimeout(ctx, 15*time.Second)
		if adbMode {
			if err := m.fallbackExec(ectx, deviceID, msg); err != nil {
				ack.OK, ack.Error = false, err.Error()
			}
		} else if sess, err := ensure(); err == nil {
			err = sess.Exec(ectx, msg)
			if err != nil {
				ack.OK, ack.Error = false, err.Error()
			}
		} else if err := m.fallbackExec(ectx, deviceID, msg); err != nil {
			ack.OK, ack.Error = false, err.Error()
		}
		cancel()
		m.idemPut(a.Lease.ID, msg.Idem, ack)
		send(ack)
	}
}

// fallbackExec scrcpy 不可用时用 adb shell input 兜底（不支持中文 / 剪贴板）。
func (m *Manager) fallbackExec(ctx context.Context, deviceID int64, msg ControlMsg) error {
	t, err := m.dev.Target(deviceID)
	if err != nil {
		return err
	}
	pt := func(x, y float64) (int, int) { return MapPoint(x, y, msg.W, msg.H, t.Width, t.Height) }
	var cmd string
	switch msg.Type {
	case "tap":
		x, y := pt(msg.X, msg.Y)
		cmd = fmt.Sprintf("input tap %d %d", x, y)
	case "longPress":
		x, y := pt(msg.X, msg.Y)
		d := msg.DurationMs
		if d <= 0 {
			d = 800
		}
		cmd = fmt.Sprintf("input swipe %d %d %d %d %d", x, y, x, y, d)
	case "swipe":
		x, y := pt(msg.X, msg.Y)
		x2, y2 := pt(msg.X2, msg.Y2)
		d := msg.DurationMs
		if d <= 0 {
			d = 300
		}
		cmd = fmt.Sprintf("input swipe %d %d %d %d %d", x, y, x2, y2, d)
	case "key":
		code, err := keyCode(msg)
		if err != nil {
			return err
		}
		cmd = fmt.Sprintf("input keyevent %d", code)
	case "text":
		if !isASCIIPrintable(msg.Text) {
			return fmt.Errorf("实时控制通道不可用，暂不能输入中文")
		}
		cmd = "input text " + shellQuote(strings.ReplaceAll(msg.Text, " ", "%s"))
	default:
		return fmt.Errorf("实时控制通道不可用，暂不支持 %s", msg.Type)
	}
	out, code, err := t.Client.Shell(ctx, t.AdbSerial, cmd)
	if err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("adb input 执行失败（退出码 %d）：%s", code, strings.TrimSpace(out))
	}
	return nil
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// Screenshot 原分辨率 PNG 截图并存证据（REQ-010）。
func (m *Manager) Screenshot(ctx context.Context, deviceID int64) (*report.Artifact, error) {
	t, err := m.dev.Target(deviceID)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	png, err := t.Client.ExecOut(ctx, t.AdbSerial, "screencap -p")
	if err != nil || len(png) < 8 || string(png[1:4]) != "PNG" {
		return nil, errs.DeviceFailed("截图失败：%v", err)
	}
	name := fmt.Sprintf("screenshot-%s-%s.png", safeName(t.Model), time.Now().UTC().Format("20060102-150405"))
	return m.arts.Save("device", deviceID, deviceID, report.KindScreenshot, name, strings.NewReader(string(png)))
}

func safeName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r == ' ' || r == '/' {
			return '_'
		}
		return r
	}, s)
	if s == "" {
		return "device"
	}
	return s
}

// InjectText 通过 scrcpy 剪贴板粘贴输入任意 Unicode 文本（群控输入中文用）。
func (m *Manager) InjectText(ctx context.Context, deviceID int64, text string) error {
	s, err := m.getSession(ctx, deviceID, "low")
	if err != nil {
		return err
	}
	s.acquireRef()
	defer s.releaseRef()
	return s.Exec(ctx, ControlMsg{Type: "text", Text: text})
}
