package devops

import (
	"bufio"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

var levelRank = map[string]int{"V": 0, "D": 1, "I": 2, "W": 3, "E": 4, "F": 5, "A": 5}

// LogFilter 级别（V/D/I/W/E/F）+ 关键字。
type LogFilter struct {
	Level string
	Q     string
}

// Match threadtime 格式：MM-DD HH:MM:SS.mmm PID TID L TAG: msg
func (f LogFilter) Match(line string) bool {
	if f.Level != "" {
		fs := strings.Fields(line)
		if len(fs) >= 5 {
			if r, ok := levelRank[fs[4]]; ok && r < levelRank[strings.ToUpper(f.Level)] {
				return false
			}
		}
	}
	if f.Q != "" && !strings.Contains(strings.ToLower(line), strings.ToLower(f.Q)) {
		return false
	}
	return true
}

// ServeLogcat 实时日志 WS（REQ-011）：服务端推文本消息（一条或多条日志行，以 \n 分隔，约 100ms 一批）；
// 客户端可发 {type:filter, level, q} 立即改过滤条件，{type:pause}/{type:resume} 暂停 / 继续。
func (s *Service) ServeLogcat(ctx context.Context, c *websocket.Conn, id int64, f LogFilter) error {
	t, err := s.dev.Target(id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := t.Client.Command(ctx, t.AdbSerial, "logcat", "-v", "threadtime", "-T", "300")
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer cmd.Wait() //nolint:errcheck

	var mu sync.Mutex
	filter := f
	paused := false
	go func() {
		defer cancel()
		for {
			_, b, err := c.Read(ctx)
			if err != nil {
				return
			}
			var m struct {
				Type  string `json:"type"`
				Level string `json:"level"`
				Q     string `json:"q"`
			}
			if json.Unmarshal(b, &m) != nil {
				continue
			}
			mu.Lock()
			switch m.Type {
			case "filter":
				filter = LogFilter{Level: m.Level, Q: m.Q}
			case "pause":
				paused = true
			case "resume":
				paused = false
			}
			mu.Unlock()
		}
	}()

	lines := make(chan string, 4096)
	go func() {
		defer close(lines)
		sc := bufio.NewScanner(out)
		sc.Buffer(make([]byte, 64*1024), 1<<20)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			default: // 太快时丢弃
			}
		}
	}()
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var batch []string
	for {
		select {
		case <-ctx.Done():
			return nil
		case l, ok := <-lines:
			if !ok {
				_ = c.Write(ctx, websocket.MessageText, []byte("（logcat 已结束：设备可能已断开）"))
				return nil
			}
			mu.Lock()
			keep := !paused && filter.Match(l)
			mu.Unlock()
			if keep {
				batch = append(batch, l)
			}
		case <-tick.C:
			if len(batch) == 0 {
				continue
			}
			wctx, wcancel := context.WithTimeout(ctx, 5*time.Second)
			err := c.Write(wctx, websocket.MessageText, []byte(strings.Join(batch, "\n")))
			wcancel()
			batch = batch[:0]
			if err != nil {
				return nil
			}
		}
	}
}
