package stream

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/VcStrong/device-cloud/internal/device"
)

// ScrcpyVersion 锁定的 scrcpy-server 版本（assets/scrcpy）。
const ScrcpyVersion = "3.3.3"

const devicePath = "/data/local/tmp/dc-scrcpy-server.jar"

// Quality 码率 / 帧率 / 分辨率档位（REQ-008 自适应，浏览器按丢帧率 / RTT 请求切换）。
type Quality struct {
	Name    string `json:"name"`
	MaxSize int    `json:"maxSize"`
	Bitrate int    `json:"bitrate"`
	MaxFps  int    `json:"maxFps"`
}

var Qualities = map[string]Quality{
	"high":   {"high", 1920, 8_000_000, 60},
	"medium": {"medium", 1280, 4_000_000, 30},
	"low":    {"low", 800, 1_500_000, 15},
}

// Packet 一个视频包。
type Packet struct {
	Data   []byte
	PTS    int64
	Config bool
	Key    bool
}

// session 一台设备的 scrcpy 会话：一个视频流多路订阅，一个控制通道。
type session struct {
	m        *Manager
	deviceID int64
	target   *device.Target
	quality  Quality

	ctx    context.Context
	cancel context.CancelFunc
	proc   *exec.Cmd
	port   int
	video  net.Conn
	ctrl   net.Conn
	ctrlMu sync.Mutex

	mu         sync.Mutex
	name       string
	width      int
	height     int
	config     []byte
	gop        []Packet
	subs       map[*viewer]struct{}
	recorder   *recorder
	refs       int
	done       chan struct{}
	clipSeq    uint64
	clipListen map[chan string]struct{}
	idle       *time.Timer
}

func randSCID() uint32 {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:]) & 0x7fffffff
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

// start 推送 scrcpy-server、adb forward、启动并连上视频 / 控制 socket（REQ-008）。
func (s *session) start() error {
	t := s.target
	c := t.Client
	ctx := s.ctx
	pctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err := c.Push(pctx, t.AdbSerial, s.m.serverPath, devicePath); err != nil {
		return fmt.Errorf("推送 scrcpy-server 失败：%w", err)
	}
	scid := randSCID()
	sock := fmt.Sprintf("scrcpy_%08x", scid)
	port, err := freePort()
	if err != nil {
		return err
	}
	s.port = port
	if err := c.Forward(pctx, t.AdbSerial, fmt.Sprintf("tcp:%d", port), "localabstract:"+sock); err != nil {
		return fmt.Errorf("adb forward 失败：%w", err)
	}
	q := s.quality
	args := []string{"shell", "CLASSPATH=" + devicePath, "app_process", "/", "com.genymobile.scrcpy.Server", ScrcpyVersion,
		fmt.Sprintf("scid=%08x", scid), "log_level=info", "tunnel_forward=true", "audio=false", "control=true",
		fmt.Sprintf("max_size=%d", q.MaxSize), fmt.Sprintf("video_bit_rate=%d", q.Bitrate), fmt.Sprintf("max_fps=%d", q.MaxFps),
		"video_codec=h264", "video_codec_options=i-frame-interval=2", "stay_awake=true", "clipboard_autosync=true", "power_on=true"}
	s.proc = c.Command(ctx, t.AdbSerial, args...)
	var stderr strings.Builder
	s.proc.Stdout = &stderr
	s.proc.Stderr = &stderr
	if err := s.proc.Start(); err != nil {
		return fmt.Errorf("启动 scrcpy-server 失败：%w", err)
	}
	go func() {
		_ = s.proc.Wait()
		if out := strings.TrimSpace(stderr.String()); out != "" {
			slog.Debug("scrcpy-server exited", "device", s.deviceID, "out", out)
		}
	}()

	// 视频 socket：forward 模式下第一个 socket 先收到 1 字节 dummy
	deadline := time.Now().Add(8 * time.Second)
	for {
		conn, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), time.Second)
		if err == nil {
			_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
			var b [1]byte
			if _, err = io.ReadFull(conn, b[:]); err == nil {
				_ = conn.SetReadDeadline(time.Time{})
				s.video = conn
				break
			}
			conn.Close()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("连接 scrcpy 视频通道超时：%s", strings.TrimSpace(stderr.String()))
		}
		time.Sleep(150 * time.Millisecond)
	}
	ctrl, err := net.DialTimeout("tcp", fmt.Sprintf("127.0.0.1:%d", port), 3*time.Second)
	if err != nil {
		return fmt.Errorf("连接 scrcpy 控制通道失败：%w", err)
	}
	s.ctrl = ctrl
	r := bufio.NewReaderSize(s.video, 1<<20)
	_ = s.video.SetReadDeadline(time.Now().Add(10 * time.Second))
	meta := make([]byte, 64)
	if _, err := io.ReadFull(r, meta); err != nil {
		return fmt.Errorf("读取设备信息失败：%w", err)
	}
	s.name = strings.TrimRight(string(meta), "\x00")
	codec := make([]byte, 12)
	if _, err := io.ReadFull(r, codec); err != nil {
		return fmt.Errorf("读取编码信息失败：%w", err)
	}
	_ = s.video.SetReadDeadline(time.Time{})
	if id := binary.BigEndian.Uint32(codec); id != 0x68323634 { // "h264"
		return fmt.Errorf("不支持的视频编码 %08x", id)
	}
	s.width = int(binary.BigEndian.Uint32(codec[4:]))
	s.height = int(binary.BigEndian.Uint32(codec[8:]))
	go s.readVideo(r)
	go s.readControl()
	return nil
}

func (s *session) readVideo(r *bufio.Reader) {
	defer s.close("video eof")
	hdr := make([]byte, 12)
	for {
		if _, err := io.ReadFull(r, hdr); err != nil {
			return
		}
		ptsFlags := binary.BigEndian.Uint64(hdr)
		n := binary.BigEndian.Uint32(hdr[8:])
		if n == 0 || n > 32<<20 {
			return
		}
		data := make([]byte, n)
		if _, err := io.ReadFull(r, data); err != nil {
			return
		}
		p := Packet{Data: data, Config: ptsFlags&(1<<63) != 0, Key: ptsFlags&(1<<62) != 0, PTS: int64(ptsFlags & (1<<62 - 1))}
		s.onPacket(p)
	}
}

func (s *session) onPacket(p Packet) {
	s.mu.Lock()
	var rotated bool
	if p.Config {
		s.config = p.Data
		s.gop = nil
		for _, n := range SplitNALs(p.Data) {
			if NALType(n) == 7 {
				if w, h, err := ParseSPS(n); err == nil && (w != s.width || h != s.height) {
					rotated = s.width != 0
					s.width, s.height = w, h
				}
			}
		}
	} else if p.Key {
		s.gop = []Packet{p}
	} else if len(s.gop) > 0 && len(s.gop) < 600 {
		s.gop = append(s.gop, p)
	}
	subs := make([]*viewer, 0, len(s.subs))
	for v := range s.subs {
		subs = append(subs, v)
	}
	rec := s.recorder
	w, h := s.width, s.height
	s.mu.Unlock()

	if rotated || p.Config {
		info := s.codecInfo(w, h)
		for _, v := range subs {
			if rotated {
				v.sendText(map[string]any{"type": "rotation", "width": w, "height": h, "orientation": orientation(w, h)})
			}
			v.sendText(info)
		}
	}
	for _, v := range subs {
		v.sendPacket(p)
	}
	if rec != nil {
		rec.write(p)
	}
}

func orientation(w, h int) string {
	if w > h {
		return "landscape"
	}
	return "portrait"
}

func (s *session) codecInfo(w, h int) map[string]any {
	return map[string]any{"type": "codec", "codec": "h264", "width": w, "height": h, "deviceName": s.name,
		"orientation": orientation(w, h), "quality": s.quality.Name, "format": "annexb"}
}

// bootstrap 新订阅者：codec 信息 + SPS/PPS + 最近一个 GOP，立刻能出画面。
func (s *session) bootstrap() (map[string]any, []Packet) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var pk []Packet
	if s.config != nil {
		pk = append(pk, Packet{Data: s.config, Config: true})
	}
	pk = append(pk, s.gop...)
	return s.codecInfo(s.width, s.height), pk
}

func (s *session) readControl() {
	r := bufio.NewReader(s.ctrl)
	for {
		typ, err := r.ReadByte()
		if err != nil {
			return
		}
		switch typ {
		case 0: // clipboard
			var l [4]byte
			if _, err := io.ReadFull(r, l[:]); err != nil {
				return
			}
			n := binary.BigEndian.Uint32(l[:])
			if n > 1<<20 {
				return
			}
			b := make([]byte, n)
			if _, err := io.ReadFull(r, b); err != nil {
				return
			}
			s.mu.Lock()
			for ch := range s.clipListen {
				select {
				case ch <- string(b):
				default:
				}
			}
			s.mu.Unlock()
		case 1: // ack clipboard
			var b [8]byte
			if _, err := io.ReadFull(r, b[:]); err != nil {
				return
			}
		case 2: // uhid output
			var b [4]byte
			if _, err := io.ReadFull(r, b[:]); err != nil {
				return
			}
			n := binary.BigEndian.Uint16(b[2:])
			if _, err := io.CopyN(io.Discard, r, int64(n)); err != nil {
				return
			}
		default:
			return
		}
	}
}

// sendControl 写控制 socket。
func (s *session) sendControl(b []byte) error {
	s.ctrlMu.Lock()
	defer s.ctrlMu.Unlock()
	if s.ctrl == nil {
		return errors.New("控制通道未连接")
	}
	_ = s.ctrl.SetWriteDeadline(time.Now().Add(3 * time.Second))
	_, err := s.ctrl.Write(b)
	return err
}

func (s *session) frameSize() (int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.width, s.height
}

// Exec 执行一条控制指令（REQ-009）。
func (s *session) Exec(ctx context.Context, m ControlMsg) error {
	fw, fh := s.frameSize()
	pt := func(x, y float64) (int, int) { return MapPoint(x, y, m.W, m.H, fw, fh) }
	switch m.Type {
	case "touch":
		if fw == 0 {
			return errNoFrame
		}
		act := map[string]byte{"down": actionDown, "up": actionUp, "move": actionMove}
		a, ok := act[m.Action]
		if !ok {
			return fmt.Errorf("touch.action 只能是 down / move / up")
		}
		x, y := pt(m.X, m.Y)
		return s.sendControl(encTouch(a, x, y, fw, fh))
	case "tap":
		if fw == 0 {
			return errNoFrame
		}
		x, y := pt(m.X, m.Y)
		if err := s.sendControl(encTouch(actionDown, x, y, fw, fh)); err != nil {
			return err
		}
		time.Sleep(30 * time.Millisecond)
		return s.sendControl(encTouch(actionUp, x, y, fw, fh))
	case "longPress":
		if fw == 0 {
			return errNoFrame
		}
		d := m.DurationMs
		if d <= 0 {
			d = 800
		}
		x, y := pt(m.X, m.Y)
		if err := s.sendControl(encTouch(actionDown, x, y, fw, fh)); err != nil {
			return err
		}
		sleepCtx(ctx, time.Duration(d)*time.Millisecond)
		return s.sendControl(encTouch(actionUp, x, y, fw, fh))
	case "swipe":
		if fw == 0 {
			return errNoFrame
		}
		d := m.DurationMs
		if d <= 0 {
			d = 300
		}
		x1, y1 := pt(m.X, m.Y)
		x2, y2 := pt(m.X2, m.Y2)
		if err := s.sendControl(encTouch(actionDown, x1, y1, fw, fh)); err != nil {
			return err
		}
		steps := d / 16
		if steps < 2 {
			steps = 2
		}
		for i := 1; i <= steps; i++ {
			x := x1 + (x2-x1)*i/steps
			y := y1 + (y2-y1)*i/steps
			if err := s.sendControl(encTouch(actionMove, x, y, fw, fh)); err != nil {
				return err
			}
			sleepCtx(ctx, time.Duration(d/steps)*time.Millisecond)
		}
		return s.sendControl(encTouch(actionUp, x2, y2, fw, fh))
	case "key":
		code, err := keyCode(m)
		if err != nil {
			return err
		}
		switch m.Action {
		case "down":
			return s.sendControl(encKey(actionDown, code))
		case "up":
			return s.sendControl(encKey(actionUp, code))
		}
		if err := s.sendControl(encKey(actionDown, code)); err != nil {
			return err
		}
		return s.sendControl(encKey(actionUp, code))
	case "text":
		if m.Text == "" {
			return nil
		}
		if isASCIIPrintable(m.Text) {
			// 注入文本，每段最多 300 字节
			t := m.Text
			for len(t) > 0 {
				n := len(t)
				if n > 300 {
					n = 300
				}
				if err := s.sendControl(encText(t[:n])); err != nil {
					return err
				}
				t = t[n:]
			}
			return nil
		}
		// 中文等 Unicode：走剪贴板粘贴（REQ-009）
		s.mu.Lock()
		s.clipSeq++
		seq := s.clipSeq
		s.mu.Unlock()
		return s.sendControl(encSetClipboard(seq, m.Text, true))
	case "clipboard":
		paste := false
		if m.Paste != nil {
			paste = *m.Paste
		}
		s.mu.Lock()
		s.clipSeq++
		seq := s.clipSeq
		s.mu.Unlock()
		return s.sendControl(encSetClipboard(seq, m.Text, paste))
	case "getClipboard":
		return s.sendControl([]byte{msgGetClipboard, 0})
	case "rotate":
		return s.sendControl([]byte{msgRotateDevice})
	case "screen":
		on := true
		if m.On != nil {
			on = *m.On
		}
		b := byte(0)
		if on {
			b = 1
		}
		return s.sendControl([]byte{msgSetDisplayPwr, b})
	case "backOrScreenOn":
		if err := s.sendControl([]byte{msgBackOrScreenOn, actionDown}); err != nil {
			return err
		}
		return s.sendControl([]byte{msgBackOrScreenOn, actionUp})
	}
	return fmt.Errorf("不支持的指令类型 %q", m.Type)
}

func sleepCtx(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// close 结束会话：通知订阅者「离线」，录屏保存已录部分（REQ-010）。
func (s *session) close(reason string) {
	s.mu.Lock()
	select {
	case <-s.done:
		s.mu.Unlock()
		return
	default:
	}
	close(s.done)
	subs := s.subs
	s.subs = map[*viewer]struct{}{}
	rec := s.recorder
	s.recorder = nil
	if s.idle != nil {
		s.idle.Stop()
	}
	s.mu.Unlock()

	s.cancel()
	if s.video != nil {
		s.video.Close()
	}
	if s.ctrl != nil {
		s.ctrl.Close()
	}
	if s.port > 0 {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		_ = s.target.Client.ForwardRemove(ctx, s.target.AdbSerial, fmt.Sprintf("tcp:%d", s.port))
		cancel()
	}
	for v := range subs {
		v.sessionEnded(reason)
	}
	if rec != nil {
		rec.finish("device_offline")
	}
	s.m.removeSession(s)
	slog.Info("scrcpy 会话结束", "device", s.deviceID, "reason", reason)
}

func (s *session) alive() bool {
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

// --- 订阅者 ---

func (s *session) addViewer(v *viewer) {
	s.mu.Lock()
	s.subs[v] = struct{}{}
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	s.mu.Unlock()
}

func (s *session) removeViewer(v *viewer) {
	s.mu.Lock()
	delete(s.subs, v)
	s.mu.Unlock()
	s.maybeIdle()
}

func (s *session) acquireRef() {
	s.mu.Lock()
	s.refs++
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	s.mu.Unlock()
}

func (s *session) releaseRef() {
	s.mu.Lock()
	s.refs--
	s.mu.Unlock()
	s.maybeIdle()
}

// maybeIdle 没人用 10 秒后关掉会话（省设备电量 / 编码器）。
func (s *session) maybeIdle() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.subs) > 0 || s.refs > 0 || s.recorder != nil || s.idle != nil {
		return
	}
	s.idle = time.AfterFunc(10*time.Second, func() {
		s.mu.Lock()
		busy := len(s.subs) > 0 || s.refs > 0 || s.recorder != nil
		s.mu.Unlock()
		if !busy {
			s.close("idle")
		}
	})
}

func (s *session) listenClipboard() (chan string, func()) {
	ch := make(chan string, 8)
	s.mu.Lock()
	if s.clipListen == nil {
		s.clipListen = map[chan string]struct{}{}
	}
	s.clipListen[ch] = struct{}{}
	s.mu.Unlock()
	return ch, func() {
		s.mu.Lock()
		delete(s.clipListen, ch)
		s.mu.Unlock()
	}
}

var _ = json.Marshal
