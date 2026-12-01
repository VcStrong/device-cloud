// Package events 是进程内事件总线，供 /ws/events 推送（REQ-003/006/007/015）。
package events

import (
	"sync"
	"time"
)

// Event 推给浏览器的事件：{type, data}。
type Event struct {
	Type string    `json:"type"`
	Data any       `json:"data"`
	At   time.Time `json:"at"`
	// UserID 非 0 时只推给这个用户（例如「已被管理员释放」）；0 表示广播。
	UserID int64 `json:"-"`
}

type Bus struct {
	mu   sync.RWMutex
	subs map[chan Event]struct{}
}

func NewBus() *Bus { return &Bus{subs: map[chan Event]struct{}{}} }

// Publish 非阻塞发布；订阅方处理不过来时丢弃（前端会定时刷新兜底）。
func (b *Bus) Publish(typ string, data any) { b.PublishTo(0, typ, data) }

func (b *Bus) PublishTo(userID int64, typ string, data any) {
	if b == nil {
		return
	}
	ev := Event{Type: typ, Data: data, At: time.Now().UTC(), UserID: userID}
	b.mu.RLock()
	defer b.mu.RUnlock()
	for ch := range b.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

// Subscribe 返回事件通道和取消函数。
func (b *Bus) Subscribe() (<-chan Event, func()) {
	ch := make(chan Event, 256)
	b.mu.Lock()
	b.subs[ch] = struct{}{}
	b.mu.Unlock()
	return ch, func() {
		b.mu.Lock()
		if _, ok := b.subs[ch]; ok {
			delete(b.subs, ch)
			close(ch)
		}
		b.mu.Unlock()
	}
}
