package devops

import (
	"context"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/provider"
	"github.com/VcStrong/device-cloud/internal/store"
)

// PerfSample 性能采样（每 5 秒，REQ-011）。
type PerfSample struct {
	At      time.Time `json:"at"`
	CPU     float64   `json:"cpu"`     // %
	Mem     float64   `json:"mem"`     // %
	Battery int       `json:"battery"` // %
	Temp    float64   `json:"temp"`    // ℃
}

type cpuStat struct{ idle, total uint64 }

type perfSampler struct {
	s        *Service
	mu       sync.Mutex
	last     map[int64]cpuStat
	interest map[int64]time.Time
}

func newPerfSampler(s *Service) *perfSampler {
	return &perfSampler{s: s, last: map[int64]cpuStat{}, interest: map[int64]time.Time{}}
}

// Perf 最近 N 分钟的采样；调用即表示有人在看，接下来 2 分钟持续采样。
func (s *Service) Perf(id int64, minutes int) ([]PerfSample, error) {
	if _, err := s.dev.Get(id); err != nil {
		return nil, err
	}
	if minutes <= 0 {
		minutes = 10
	}
	if minutes > 1440 {
		minutes = 1440
	}
	s.perf.mu.Lock()
	s.perf.interest[id] = time.Now().Add(2 * time.Minute)
	s.perf.mu.Unlock()
	rows, err := s.db.Query(`SELECT at,cpu,mem,battery,temp FROM perf_samples WHERE device_id=? AND at>=? ORDER BY at`, id, store.T(time.Now().Add(-time.Duration(minutes)*time.Minute)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []PerfSample{}
	for rows.Next() {
		var p PerfSample
		var at string
		if rows.Scan(&at, &p.CPU, &p.Mem, &p.Battery, &p.Temp) == nil {
			p.At = store.P(at)
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

// RunPerf 采样循环：租用中 / 执行中 / 有人在看的设备每 5 秒采一次；样本保留 24 小时。
func (s *Service) RunPerf(ctx context.Context) {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	cleanup := time.NewTicker(time.Hour)
	defer cleanup.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-cleanup.C:
			_, _ = s.db.Exec(`DELETE FROM perf_samples WHERE at<?`, store.T(time.Now().Add(-24*time.Hour)))
		case <-t.C:
			ids := s.perfTargets()
			for _, id := range ids {
				go s.sampleOne(ctx, id)
			}
		}
	}
}

func (s *Service) perfTargets() []int64 {
	set := map[int64]bool{}
	rows, err := s.db.Query(`SELECT id FROM devices WHERE status IN (?,?)`, device.StatusLeased, device.StatusRunning)
	if err == nil {
		for rows.Next() {
			var id int64
			if rows.Scan(&id) == nil {
				set[id] = true
			}
		}
		rows.Close()
	}
	now := time.Now()
	s.perf.mu.Lock()
	for id, until := range s.perf.interest {
		if now.Before(until) {
			set[id] = true
		} else {
			delete(s.perf.interest, id)
		}
	}
	s.perf.mu.Unlock()
	out := make([]int64, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	return out
}

func (s *Service) sampleOne(ctx context.Context, id int64) {
	t, err := s.dev.Target(id)
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	out, _, err := t.Client.Shell(ctx, t.AdbSerial, "head -1 /proc/stat; echo __SEP__; head -3 /proc/meminfo; echo __SEP__; dumpsys battery")
	if err != nil {
		return
	}
	parts := strings.Split(out, "__SEP__")
	if len(parts) < 3 {
		return
	}
	st, ok := parseCPU(parts[0])
	var cpu float64
	s.perf.mu.Lock()
	prev, had := s.perf.last[id]
	if ok {
		s.perf.last[id] = st
	}
	s.perf.mu.Unlock()
	if ok && had && st.total > prev.total {
		dt := float64(st.total - prev.total)
		di := float64(st.idle - prev.idle)
		cpu = round1(100 * (1 - di/dt))
	}
	mem := parseMem(parts[1])
	level, _, temp := provider.ParseBattery(parts[2])
	_, _ = s.db.Exec(`INSERT INTO perf_samples(device_id,at,cpu,mem,battery,temp) VALUES(?,?,?,?,?,?)`, id, store.Now(), cpu, mem, level, temp)
}

func parseCPU(s string) (cpuStat, bool) {
	f := strings.Fields(strings.TrimSpace(s))
	if len(f) < 5 || f[0] != "cpu" {
		return cpuStat{}, false
	}
	var st cpuStat
	for i, x := range f[1:] {
		v, _ := strconv.ParseUint(x, 10, 64)
		st.total += v
		if i == 3 || i == 4 { // idle + iowait
			st.idle += v
		}
	}
	return st, true
}

func parseMem(s string) float64 {
	var total, avail float64
	for _, line := range strings.Split(s, "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		v, _ := strconv.ParseFloat(f[1], 64)
		switch f[0] {
		case "MemTotal:":
			total = v
		case "MemAvailable:":
			avail = v
		}
	}
	if total == 0 {
		return 0
	}
	return round1(100 * (total - avail) / total)
}

func round1(v float64) float64 { return float64(int(v*10+0.5)) / 10 }
