package provider

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"

	"github.com/VcStrong/device-cloud/internal/adb"
	"github.com/VcStrong/device-cloud/internal/device"
)

// 心跳 / 刷新节奏（REQ-002/003）。
var (
	CheckIdle    = 15 * time.Second
	CheckRunning = 5 * time.Second
	PowerIdle    = 60 * time.Second
	PowerRunning = 15 * time.Second
	MaxFailures  = 3
)

type devState struct {
	report     device.Report
	transports map[string]string // adbSerial → adb state
	failures   int
	hbDown     bool // 心跳失败判的离线（adb 仍报 device），恢复后自动回 online
	nextCheck  time.Time
	nextPower  time.Time
}

// Agent Provider 进程（可内置在 Hub 里，也可独立部署）。
type Agent struct {
	ADB     adb.Client
	Name    string
	HubURL  string // ws(s)://host/ws/provider
	Token   string
	Version string
	// HTTPClient 可选（内置 Provider 连本机 TLS 时跳过证书校验）
	HTTPClient *http.Client

	mu         sync.Mutex
	devs       map[string]*devState // identity → state
	byAdb      map[string]string    // adbSerial → identity
	pending    map[string]bool      // 正在采集的 adbSerial
	running    map[string]bool
	conn       *websocket.Conn
	connMu     sync.Mutex
	out        chan Msg    // 设备状态消息按发生顺序发送（单个写协程）
	resync     atomic.Bool // 队列满丢过消息：下次补一份全量
	ProviderID int64
}

func NewAgent(c adb.Client, name, hubURL, token string) *Agent {
	return &Agent{ADB: c, Name: name, HubURL: hubURL, Token: token, Version: Version,
		out: make(chan Msg, 2048), devs: map[string]*devState{}, byAdb: map[string]string{}, pending: map[string]bool{}, running: map[string]bool{}}
}

// Run 运行到 ctx 结束。
func (a *Agent) Run(ctx context.Context) {
	go a.trackLoop(ctx)
	go a.healthLoop(ctx)
	a.hubLoop(ctx)
}

// --- 设备发现 ---

func (a *Agent) trackLoop(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		ch, err := a.ADB.TrackDevices(ctx)
		if err == nil {
			got := false
			for list := range ch {
				got = true
				backoff = time.Second
				a.onDevices(ctx, list)
			}
			if got {
				slog.Warn("adb track-devices 断开，尝试重启 adb server")
			}
		} else {
			slog.Warn("adb track-devices 启动失败", "err", err)
		}
		if ctx.Err() != nil {
			return
		}
		// adb server 挂了：自动拉起并重新发现（REQ-019）。
		sctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		if err := a.ADB.StartServer(sctx); err != nil {
			slog.Warn("adb start-server 失败", "err", err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 10*time.Second {
			backoff *= 2
		}
	}
}

// collectRetryWait 无线连接采集失败后的重试间隔（测试里调小）。
var collectRetryWait = time.Second

func (a *Agent) onDevices(ctx context.Context, list []adb.Entry) {
	present := map[string]string{}
	for _, e := range list {
		present[e.Serial] = e.State
	}
	a.mu.Lock()
	// 消失的 transport
	for adbSerial, id := range a.byAdb {
		d := a.devs[id]
		if st, ok := present[adbSerial]; !ok || d == nil || st != d.transports[adbSerial] {
			if d != nil {
				delete(d.transports, adbSerial)
			}
			delete(a.byAdb, adbSerial)
			a.afterTransportChangeLocked(id)
		}
	}
	var toCollect []adb.Entry
	for _, e := range list {
		if _, ok := a.byAdb[e.Serial]; ok || a.pending[e.Serial] {
			continue
		}
		switch e.State {
		case "device":
			a.pending[e.Serial] = true
			toCollect = append(toCollect, e)
		case "unauthorized":
			a.addTransportLocked(e.Serial, e.Serial, e.State, device.Report{Serial: e.Serial, AdbSerial: e.Serial, State: device.ConnUnauthorized})
		default:
			// offline / authorizing / connecting：先不上报，等变成 device
		}
	}
	a.mu.Unlock()
	for _, e := range toCollect {
		go a.collectNew(ctx, e)
	}
}

func (a *Agent) collectNew(ctx context.Context, e adb.Entry) {
	r, err := CollectFull(ctx, a.ADB, e.Serial)
	// 无线连接（ip:port）必须读到真实序列号才能和 USB 那条归到同一台设备；
	// 读不到（多半是手机 adbd 正在重启）就重试，仍读不到则不登记，免得设备墙多出一张以 ip:port 命名的假卡片。
	if strings.Contains(e.Serial, ":") {
		for i := 0; i < 3 && (err != nil || r.Serial == e.Serial) && ctx.Err() == nil; i++ {
			select {
			case <-ctx.Done():
			case <-time.After(collectRetryWait):
			}
			r, err = CollectFull(ctx, a.ADB, e.Serial)
		}
		if err != nil || r.Serial == e.Serial {
			slog.Warn("无线连接读不到设备序列号，先不登记", "serial", e.Serial, "err", err)
			a.mu.Lock()
			delete(a.pending, e.Serial)
			a.mu.Unlock()
			return
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.pending, e.Serial)
	if err != nil {
		slog.Warn("采集设备信息失败", "serial", e.Serial, "err", err)
		r = device.Report{Serial: e.Serial, AdbSerial: e.Serial, State: device.ConnFault}
	}
	a.addTransportLocked(e.Serial, r.Serial, e.State, r)
}

func (a *Agent) addTransportLocked(adbSerial, identity, adbState string, r device.Report) {
	d := a.devs[identity]
	if d == nil {
		d = &devState{transports: map[string]string{}}
		a.devs[identity] = d
	}
	// 同一身份的旧记录（例如 unauthorized 时用的是 adb 序列号）合并
	d.transports[adbSerial] = adbState
	a.byAdb[adbSerial] = identity
	if r.Full || d.report.Serial == "" || r.State != device.ConnOnline {
		d.report = r
	}
	d.report.AdbSerial = preferredTransport(d.transports)
	d.report.State = stateOf(d.transports, d.report.State)
	d.failures = 0
	d.hbDown = false
	d.nextCheck = time.Now().Add(a.checkInterval(identity))
	d.nextPower = time.Now().Add(a.powerInterval(identity))
	rep := d.report
	a.enqueue(Msg{Type: "device", Device: &rep})
}

func (a *Agent) afterTransportChangeLocked(identity string) {
	d := a.devs[identity]
	if d == nil {
		return
	}
	if len(d.transports) == 0 {
		rep := device.Report{Serial: identity, State: device.ConnOffline}
		delete(a.devs, identity)
		a.enqueue(Msg{Type: "device", Device: &rep})
		return
	}
	// 还有别的 transport（USB ↔ Wi-Fi 切换）：身份不变，只换 adbSerial（REQ-002）
	d.report.AdbSerial = preferredTransport(d.transports)
	d.report.State = stateOf(d.transports, d.report.State)
	rep := d.report
	a.enqueue(Msg{Type: "device", Device: &rep})
}

func stateOf(tr map[string]string, cur string) string {
	for _, st := range tr {
		if st == "device" {
			if cur == device.ConnFault {
				return cur
			}
			return device.ConnOnline
		}
	}
	for _, st := range tr {
		if st == "unauthorized" {
			return device.ConnUnauthorized
		}
	}
	return device.ConnOffline
}

// preferredTransport 优先已授权的 USB（非 ip:port），其次 Wi-Fi，最后任意一个。
func preferredTransport(tr map[string]string) string {
	best, bestScore := "", -1
	for s, st := range tr {
		score := 0
		if st == "device" {
			score += 2
		}
		if !strings.Contains(s, ":") {
			score++
		}
		if score > bestScore || (score == bestScore && s < best) {
			best, bestScore = s, score
		}
	}
	return best
}

func (a *Agent) checkInterval(id string) time.Duration {
	if a.running[id] {
		return CheckRunning
	}
	return CheckIdle
}

func (a *Agent) powerInterval(id string) time.Duration {
	if a.running[id] {
		return PowerRunning
	}
	return PowerIdle
}

// --- 心跳与刷新 ---

func (a *Agent) healthLoop(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		now := time.Now()
		type job struct {
			id, serial string
			check      bool
			power      bool
			recover    string // "" | "heartbeat" | "fault"
		}
		var jobs []job
		a.mu.Lock()
		for id, d := range a.devs {
			if d.report.AdbSerial == "" || !hasDeviceTransport(d.transports) {
				continue
			}
			j := job{id: id, serial: d.report.AdbSerial}
			switch {
			case d.report.State == device.ConnOnline:
			case d.report.State == device.ConnFault:
				j.recover = "fault" // 采集失败：定期重试，成功就恢复（REQ-002）
			case d.report.State == device.ConnOffline && d.hbDown:
				j.recover = "heartbeat" // 心跳失败判离线：adb 还报 device，继续探测（REQ-003）
			default:
				continue
			}
			if now.After(d.nextCheck) {
				j.check = true
				d.nextCheck = now.Add(a.checkInterval(id))
			}
			if j.recover == "" && now.After(d.nextPower) {
				j.power = true
				d.nextPower = now.Add(a.powerInterval(id))
			}
			if j.check || j.power {
				jobs = append(jobs, j)
			}
		}
		a.mu.Unlock()
		for _, j := range jobs {
			switch j.recover {
			case "fault":
				go a.retryFault(ctx, j.id, j.serial)
			case "heartbeat":
				go a.probe(ctx, j.id, j.serial)
			default:
				go a.checkDevice(ctx, j.id, j.serial, j.check, j.power)
			}
		}
	}
}

func hasDeviceTransport(tr map[string]string) bool {
	for _, st := range tr {
		if st == "device" {
			return true
		}
	}
	return false
}

func (a *Agent) retryFault(ctx context.Context, id, serial string) {
	r, err := CollectFull(ctx, a.ADB, serial)
	if err != nil {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	d := a.devs[id]
	if d == nil || d.report.State != device.ConnFault {
		return
	}
	r.Serial = id
	d.report = r
	d.report.AdbSerial = preferredTransport(d.transports)
	d.report.State = device.ConnOnline
	d.failures = 0
	rep := d.report
	a.enqueue(Msg{Type: "device", Device: &rep})
}

func (a *Agent) probe(ctx context.Context, id, serial string) {
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	out, _, err := a.ADB.Shell(cctx, serial, "echo ok")
	cancel()
	if err != nil || !strings.Contains(out, "ok") {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	d := a.devs[id]
	if d == nil || !d.hbDown {
		return
	}
	d.hbDown = false
	d.failures = 0
	d.report.State = device.ConnOnline
	rep := d.report
	a.enqueue(Msg{Type: "device", Device: &rep})
}

func (a *Agent) checkDevice(ctx context.Context, id, serial string, check, power bool) {
	if power {
		b, ch, net, err := CollectPower(ctx, a.ADB, serial)
		a.mu.Lock()
		if d := a.devs[id]; d != nil && d.report.State == device.ConnOnline {
			if err != nil {
				d.failures++
			} else {
				d.failures = 0
				d.report.Battery, d.report.Charging, d.report.Network = b, ch, net
				rep := d.report
				rep.Full = false
				rep.HasPower = true
				a.enqueue(Msg{Type: "device", Device: &rep})
			}
		}
		a.mu.Unlock()
		if err == nil {
			return
		}
	}
	if check {
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		out, _, err := a.ADB.Shell(cctx, serial, "echo ok")
		cancel()
		a.mu.Lock()
		d := a.devs[id]
		if d == nil {
			a.mu.Unlock()
			return
		}
		if err == nil && strings.Contains(out, "ok") {
			d.failures = 0
			a.mu.Unlock()
			return
		}
		d.failures++
		fails := d.failures
		a.mu.Unlock()
		if fails < MaxFailures {
			return
		}
		// 连续 3 次没响应：先尝试重连，重连不上再判离线（REQ-003）。
		slog.Warn("设备心跳失败，尝试重连", "serial", serial)
		rctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		if strings.Contains(serial, ":") {
			_ = a.ADB.Connect(rctx, serial)
		} else {
			_ = a.ADB.Reconnect(rctx, serial)
		}
		cancel()
		vctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		out, _, err = a.ADB.Shell(vctx, serial, "echo ok")
		cancel()
		a.mu.Lock()
		defer a.mu.Unlock()
		d = a.devs[id]
		if d == nil || d.report.State != device.ConnOnline {
			return
		}
		if err == nil && strings.Contains(out, "ok") {
			d.failures = 0
			return
		}
		d.report.State = device.ConnOffline
		d.hbDown = true
		rep := d.report
		a.enqueue(Msg{Type: "device", Device: &rep})
	}
}

// enqueue 按状态变化的先后顺序排队（调用方持有 a.mu），不阻塞；满了丢弃并标记重新全量同步。
func (a *Agent) enqueue(m Msg) {
	select {
	case a.out <- m:
	default:
		a.resync.Store(true)
	}
}

// Snapshot 当前全部设备（重连后全量上报，Hub 比对）。
func (a *Agent) Snapshot() []device.Report {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]device.Report, 0, len(a.devs))
	for _, d := range a.devs {
		r := d.report
		out = append(out, r)
	}
	return out
}

// --- Hub 连接 ---

func (a *Agent) hubLoop(ctx context.Context) {
	backoff := time.Second
	for ctx.Err() == nil {
		err := a.session(ctx)
		if ctx.Err() != nil {
			return
		}
		slog.Warn("Provider 与 Hub 断开，稍后重连", "err", err, "retryIn", backoff)
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		if backoff < 10*time.Second {
			backoff *= 2
		}
	}
}

func (a *Agent) session(ctx context.Context) error {
	dctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	c, _, err := websocket.Dial(dctx, a.HubURL, &websocket.DialOptions{HTTPClient: a.HTTPClient, HTTPHeader: http.Header{"Authorization": {"Bearer " + a.Token}}})
	cancel()
	if err != nil {
		return err
	}
	c.SetReadLimit(64 << 20)
	defer c.CloseNow()
	host, _ := os.Hostname()
	if err := writeMsg(ctx, c, Msg{Type: "hello", Name: a.Name, Host: host, Version: a.Version}); err != nil {
		return err
	}
	var welcome Msg
	if err := readMsg(ctx, c, &welcome); err != nil {
		return err
	}
	a.ProviderID = welcome.ProviderID
	a.connMu.Lock()
	a.conn = c
	a.connMu.Unlock()
	defer func() {
		a.connMu.Lock()
		a.conn = nil
		a.connMu.Unlock()
	}()
	// 连接前积压的增量消息丢掉，以全量为准；之后单个写协程按顺序发
drain:
	for {
		select {
		case <-a.out:
		default:
			break drain
		}
	}
	a.resync.Store(false)
	if err := a.sendErr(Msg{Type: "devices", Devices: a.Snapshot()}); err != nil {
		return err
	}
	wctx, wcancel := context.WithCancel(ctx)
	defer wcancel()
	go func() {
		for {
			select {
			case <-wctx.Done():
				return
			case m := <-a.out:
				if a.sendErr(m) != nil {
					c.CloseNow()
					return
				}
				if a.resync.Swap(false) {
					_ = a.sendErr(Msg{Type: "devices", Devices: a.Snapshot()})
				}
			}
		}
	}()
	slog.Info("Provider 已注册到 Hub", "providerId", a.ProviderID, "devices", len(a.Snapshot()))

	hctx, hcancel := context.WithCancel(ctx)
	defer hcancel()
	go func() {
		t := time.NewTicker(HeartbeatInterval * time.Second)
		defer t.Stop()
		for {
			select {
			case <-hctx.Done():
				return
			case <-t.C:
				if a.sendErr(Msg{Type: "heartbeat"}) != nil {
					c.CloseNow()
					return
				}
			}
		}
	}()
	for {
		var m Msg
		if err := readMsg(ctx, c, &m); err != nil {
			return err
		}
		switch m.Type {
		case "modes":
			a.mu.Lock()
			a.running = map[string]bool{}
			for _, s := range m.Running {
				a.running[s] = true
			}
			a.mu.Unlock()
		case "exec":
			go a.exec(ctx, m)
		}
	}
}

func (a *Agent) exec(ctx context.Context, m Msg) {
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	res := Msg{Type: "result", ID: m.ID}
	if m.Binary {
		b, err := a.ADB.ExecOut(ctx, m.Serial, m.Cmd)
		res.OK, res.Data = err == nil, b
		if err != nil {
			res.Error = err.Error()
		}
	} else {
		out, code, err := a.ADB.Shell(ctx, m.Serial, m.Cmd)
		res.OK, res.Output, res.Code = err == nil, out, code
		if err != nil {
			res.Error = err.Error()
		}
	}
	a.send(res)
}

func (a *Agent) send(m Msg) { _ = a.sendErr(m) }

func (a *Agent) sendErr(m Msg) error {
	a.connMu.Lock()
	defer a.connMu.Unlock()
	if a.conn == nil {
		return nil // 断开期间丢弃，重连后全量上报
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return writeMsg(ctx, a.conn, m)
}

func writeMsg(ctx context.Context, c *websocket.Conn, m Msg) error {
	b, _ := json.Marshal(m)
	return c.Write(ctx, websocket.MessageText, b)
}

func readMsg(ctx context.Context, c *websocket.Conn, m *Msg) error {
	_, b, err := c.Read(ctx)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, m)
}
