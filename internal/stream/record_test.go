package stream

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/VcStrong/device-cloud/internal/adb/adbtest"
	"github.com/VcStrong/device-cloud/internal/audit"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/lease"
	"github.com/VcStrong/device-cloud/internal/report"
	"github.com/VcStrong/device-cloud/internal/store"
)

func newRecEnv(t *testing.T, recordMax time.Duration) (*Manager, *report.Artifacts) {
	db, err := store.Open(t.TempDir() + "/s.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	bus := events.NewBus()
	au := audit.New(db, 0)
	dev := device.New(db, bus, au, 30)
	ls := lease.New(db, dev, bus, au, lease.Config{})
	arts := report.NewArtifacts(db, t.TempDir(), 0)
	return NewManager(dev, ls, arts, bus, "/nonexistent", 6, recordMax), arts
}

// fakeSession 绕过 scrcpy：直接把一个“活着”的会话挂到 Manager 上。
func fakeSession(m *Manager, deviceID int64) *session {
	ctx, cancel := context.WithCancel(context.Background())
	s := &session{m: m, deviceID: deviceID, target: &device.Target{ID: deviceID, Model: "Pixel", Client: adbtest.New()},
		quality: Qualities["medium"], ctx: ctx, cancel: cancel, subs: map[*viewer]struct{}{}, done: make(chan struct{})}
	m.mu.Lock()
	m.sessions[deviceID] = s
	m.mu.Unlock()
	return s
}

func feed(t *testing.T, s *session) {
	raw, err := os.ReadFile("testdata/sample.h264")
	if err != nil {
		t.Skip("no sample")
	}
	var pts int64
	for _, n := range SplitNALs(raw) {
		au := append([]byte{0, 0, 0, 1}, n...)
		switch NALType(n) {
		case 7, 8:
			s.onPacket(Packet{Data: au, Config: true})
		case 5:
			s.onPacket(Packet{Data: au, Key: true, PTS: pts})
			pts += 33333
		case 1:
			s.onPacket(Packet{Data: au, PTS: pts})
			pts += 33333
		}
	}
}

// REQ-010 录屏成功路径 + 不返回上一个占用人的录屏
func TestRecordingStartStop(t *testing.T) {
	m, _ := newRecEnv(t, time.Minute)
	s := fakeSession(m, 1)
	if _, err := m.StartRecording(1, 100); err != nil {
		t.Fatal(err)
	}
	feed(t, s)
	st, err := m.StopRecording(1, 100)
	if err != nil || st.Artifact == nil || st.Artifact.Kind != report.KindVideo || st.Artifact.Size < 1000 {
		t.Fatalf("%+v %v", st, err)
	}
	// 再 stop：同一租约返回这次的结果
	if st2, err := m.StopRecording(1, 100); err != nil || st2.Artifact.ID != st.Artifact.ID {
		t.Fatal("同一租约应返回这次录屏", err)
	}
	// 换了占用人：不能拿到上一个人的录屏
	if _, err := m.StopRecording(1, 200); !errs.Is(err, errs.CodeBadRequest) {
		t.Fatal("不应返回上一个占用人的录屏", err)
	}
}

// REQ-010 最长 10 分钟自动停止（这里用 300ms 模拟）
func TestRecordingMaxDuration(t *testing.T) {
	m, _ := newRecEnv(t, 300*time.Millisecond)
	s := fakeSession(m, 1)
	if _, err := m.StartRecording(1, 1); err != nil {
		t.Fatal(err)
	}
	feed(t, s)
	time.Sleep(600 * time.Millisecond)
	if m.Recording(1).Recording {
		t.Fatal("应已自动停止")
	}
	st, err := m.StopRecording(1, 1)
	if err != nil || st.Artifact == nil {
		t.Fatal("自动停止后应能拿到 MP4", err)
	}
}

// REQ-010 录屏中设备掉线：保存已录部分
func TestRecordingDeviceOffline(t *testing.T) {
	m, _ := newRecEnv(t, time.Minute)
	s := fakeSession(m, 1)
	if _, err := m.StartRecording(1, 1); err != nil {
		t.Fatal(err)
	}
	feed(t, s)
	s.close("video eof")
	st, err := m.StopRecording(1, 1)
	if err != nil || st.Artifact == nil || st.Artifact.Size < 1000 {
		t.Fatal("掉线应保存已录部分", st, err)
	}
}
