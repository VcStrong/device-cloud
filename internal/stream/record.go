package stream

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"

	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/report"
)

// recorder 录屏：把 H.264 流封装成 MP4，最长 10 分钟（REQ-010）。
type recorder struct {
	m        *Manager
	leaseID  int64
	s        *session
	deviceID int64
	w        *MP4Writer
	pending  *report.Pending
	started  time.Time
	timer    *time.Timer

	mu     sync.Mutex
	done   bool
	doneCh chan struct{}
	result *report.Artifact
	err    error
}

type RecordingState struct {
	DeviceID   int64            `json:"deviceId"`
	Recording  bool             `json:"recording"`
	StartedAt  *time.Time       `json:"startedAt,omitempty"`
	MaxSeconds int              `json:"maxSeconds"`
	Artifact   *report.Artifact `json:"artifact,omitempty"`
	Reason     string           `json:"reason,omitempty"`
}

func (r *recorder) write(p Packet) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done {
		return
	}
	if err := r.w.Write(p.Data, p.PTS, p.Config); err != nil {
		slog.Warn("录屏写入失败", "err", err)
	}
}

// finish 结束录屏并入证据库；设备掉线时保存已录部分。
func (r *recorder) finish(reason string) {
	r.mu.Lock()
	if r.done {
		r.mu.Unlock()
		return
	}
	r.done = true
	r.timer.Stop()
	err := r.w.Close()
	r.mu.Unlock()

	if err == nil {
		r.result, r.err = r.pending.Commit()
	} else {
		r.err = errs.DeviceFailed("%v", err)
	}
	m := r.m
	m.mu.Lock()
	if m.recs[r.deviceID] == r {
		delete(m.recs, r.deviceID)
	}
	if r.result != nil {
		m.lastRec[r.deviceID] = lastRecording{leaseID: r.leaseID, artifact: r.result}
	}
	m.mu.Unlock()
	if s := r.s; s != nil {
		s.mu.Lock()
		if s.recorder == r {
			s.recorder = nil
		}
		s.mu.Unlock()
		s.maybeIdle()
	}
	m.bus.Publish("recording.stopped", map[string]any{"deviceId": r.deviceID, "artifact": r.result, "reason": reason,
		"error": errString(r.err)})
	close(r.doneCh)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return errs.As(err).Msg
}

// StartRecording 开始录屏（已在录则返回当前状态）。
func (m *Manager) StartRecording(deviceID, leaseID int64) (*RecordingState, error) {
	m.mu.Lock()
	if r := m.recs[deviceID]; r != nil {
		m.mu.Unlock()
		st := r.started
		return &RecordingState{DeviceID: deviceID, Recording: true, StartedAt: &st, MaxSeconds: int(m.recordMax.Seconds())}, nil
	}
	m.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	s, err := m.getSession(ctx, deviceID, "")
	if err != nil {
		return nil, err
	}
	name := fmt.Sprintf("record-%s-%s.mp4", safeName(s.target.Model), time.Now().UTC().Format("20060102-150405"))
	p, err := m.arts.Begin("device", deviceID, deviceID, report.KindVideo, name)
	if err != nil {
		return nil, err
	}
	w, err := NewMP4Writer(p.Path)
	if err != nil {
		return nil, err
	}
	r := &recorder{m: m, s: s, deviceID: deviceID, leaseID: leaseID, w: w, pending: p, started: time.Now().UTC(), doneCh: make(chan struct{})}
	r.timer = time.AfterFunc(m.recordMax, func() { r.finish("max_duration") })
	_, pk := s.bootstrap()
	for _, x := range pk {
		r.write(x)
	}
	s.mu.Lock()
	if s.recorder != nil {
		s.mu.Unlock()
		r.timer.Stop()
		_ = w.Close()
		_ = os.Remove(p.Path) // 并发 start 失败的一方清掉临时文件
		return nil, errs.BadRequest("这台设备已经在录屏")
	}
	s.recorder = r
	if s.idle != nil {
		s.idle.Stop()
		s.idle = nil
	}
	s.mu.Unlock()
	m.mu.Lock()
	m.recs[deviceID] = r
	m.mu.Unlock()
	st := r.started
	m.bus.Publish("recording.started", map[string]any{"deviceId": deviceID, "startedAt": st, "maxSeconds": int(m.recordMax.Seconds())})
	return &RecordingState{DeviceID: deviceID, Recording: true, StartedAt: &st, MaxSeconds: int(m.recordMax.Seconds())}, nil
}

// StopRecording 停止录屏，返回 MP4 证据；本租约内已自动停止（10 分钟 / 掉线）的返回那一次结果，
// 不会返回上一个占用人的录屏。
func (m *Manager) StopRecording(deviceID, leaseID int64) (*RecordingState, error) {
	m.mu.Lock()
	r := m.recs[deviceID]
	last, hasLast := m.lastRec[deviceID]
	m.mu.Unlock()
	if r == nil {
		if hasLast && last.leaseID == leaseID && last.artifact != nil {
			return &RecordingState{DeviceID: deviceID, Recording: false, Artifact: last.artifact, MaxSeconds: int(m.recordMax.Seconds())}, nil
		}
		return nil, errs.BadRequest("当前没有在录屏")
	}
	r.finish("stopped")
	<-r.doneCh
	if r.err != nil {
		return nil, r.err
	}
	return &RecordingState{DeviceID: deviceID, Recording: false, Artifact: r.result, MaxSeconds: int(m.recordMax.Seconds())}, nil
}

// Recording 当前录屏状态。
func (m *Manager) Recording(deviceID int64) *RecordingState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if r := m.recs[deviceID]; r != nil {
		st := r.started
		return &RecordingState{DeviceID: deviceID, Recording: true, StartedAt: &st, MaxSeconds: int(m.recordMax.Seconds())}
	}
	return &RecordingState{DeviceID: deviceID, MaxSeconds: int(m.recordMax.Seconds())}
}
