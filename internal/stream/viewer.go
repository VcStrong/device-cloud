package stream

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/coder/websocket"
)

type outMsg struct {
	text bool
	data []byte
}

// viewer 一个视频 WS 订阅者。
type viewer struct {
	m        *Manager
	c        *websocket.Conn
	deviceID int64
	cancel   context.CancelFunc

	mu      sync.Mutex
	sess    *session
	mode    string
	fps     int
	needKey bool
	out     chan outMsg
	wake    chan struct{}
}

func newViewer(m *Manager, c *websocket.Conn, deviceID int64, cancel context.CancelFunc) *viewer {
	return &viewer{m: m, c: c, deviceID: deviceID, cancel: cancel, mode: "live", fps: 1,
		out: make(chan outMsg, 600), wake: make(chan struct{}, 1)}
}

func (v *viewer) enqueue(o outMsg) bool {
	select {
	case v.out <- o:
		return true
	default:
		return false
	}
}

func (v *viewer) sendText(x any) {
	b, _ := json.Marshal(x)
	v.enqueue(outMsg{text: true, data: b})
}

func (v *viewer) sendPacket(p Packet) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.mode != "live" {
		return
	}
	if v.needKey && !p.Key && !p.Config {
		return
	}
	if !v.enqueue(outMsg{data: p.Data}) {
		// 客户端处理不过来：丢到下一个关键帧（弱网，REQ-008）
		v.needKey = true
		return
	}
	if p.Key {
		v.needKey = false
	}
}

func (v *viewer) attach(s *session) {
	v.mu.Lock()
	v.sess = s
	v.mode = "live"
	v.mu.Unlock()
	info, pk := s.bootstrap()
	v.sendText(info)
	v.sendText(map[string]any{"type": "mode", "mode": "live", "quality": s.quality.Name})
	s.addViewer(v)
	for _, p := range pk {
		v.sendPacket(p)
	}
}

func (v *viewer) detach() {
	v.mu.Lock()
	s := v.sess
	v.sess = nil
	v.mu.Unlock()
	if s != nil {
		s.removeViewer(v)
	}
	v.m.removeLive(v)
}

func (v *viewer) switchMode(mode string, fps int, reason string) {
	if fps <= 0 {
		fps = 1
	}
	if fps > 2 {
		fps = 2
	}
	v.mu.Lock()
	v.mode = mode
	v.fps = fps
	s := v.sess
	if mode != "live" {
		v.sess = nil
	}
	v.mu.Unlock()
	if mode != "live" && s != nil {
		s.removeViewer(v)
	}
	msg := map[string]any{"type": "mode", "mode": mode}
	if mode == "snapshot" {
		msg["fps"] = fps
	}
	if reason != "" {
		msg["reason"] = reason
	}
	v.sendText(msg)
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

// sessionEnded 设备掉线：通知「离线」，关闭连接，客户端保持最后一帧并退避重连（REQ-008）。
func (v *viewer) sessionEnded(reason string) {
	v.mu.Lock()
	v.sess = nil
	v.mu.Unlock()
	if reason == "quality change" {
		return
	}
	v.sendText(map[string]any{"type": "offline", "reason": "设备连接已断开"})
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = v.c.Close(CloseUnavailable, "设备连接已断开")
	}()
}

func (v *viewer) writeLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case o := <-v.out:
			typ := websocket.MessageBinary
			if o.text {
				typ = websocket.MessageText
			}
			wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := v.c.Write(wctx, typ, o.data)
			cancel()
			if err != nil {
				v.cancel()
				return
			}
		}
	}
}

// snapshotLoop 快照模式：按 1–2 fps 推 JPEG（REQ-008 弱网降级 / 不支持 WebCodecs）。
func (v *viewer) snapshotLoop(ctx context.Context) {
	for {
		v.mu.Lock()
		mode, fps := v.mode, v.fps
		v.mu.Unlock()
		if mode != "snapshot" {
			select {
			case <-ctx.Done():
				return
			case <-v.wake:
				continue
			}
		}
		start := time.Now()
		cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		jpg, err := v.m.dev.Capture(cctx, v.deviceID, 720)
		cancel()
		if err == nil {
			v.enqueue(outMsg{data: jpg})
		}
		wait := time.Second/time.Duration(fps) - time.Since(start)
		if wait < 100*time.Millisecond {
			wait = 100 * time.Millisecond
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		case <-v.wake:
		}
	}
}
