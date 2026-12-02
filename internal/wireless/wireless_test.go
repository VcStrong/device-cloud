package wireless

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"

	"github.com/VcStrong/device-cloud/internal/adb/adbtest"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/store"
)

func newSvc(t *testing.T) (*Service, *adbtest.Fake) {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	fake := adbtest.New()
	return New(db, fake, events.NewBus(), "http://192.168.1.10:22555", ""), fake
}

func TestTokenOneTimeAndExpiry(t *testing.T) {
	s, fake := newSvc(t)
	tok, plain, err := s.CreateToken("admin", "lab", 1, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(plain) <= len(TokenPrefix) {
		t.Fatalf("token too short: %q", plain)
	}
	if tok.Status != TokenPending || tok.ExpiresAt.Before(tok.CreatedAt) {
		t.Fatalf("bad token: %+v", tok)
	}
	qr := s.QRPayload(plain)
	if !bytes.Contains([]byte(qr), []byte("http://192.168.1.10:22555/e/"+plain)) {
		t.Fatalf("QR payload missing platform addr: %s", qr)
	}
	in := RegisterInput{Token: plain, Serial: "S-WIFI-1", Model: "Pixel 7", Brand: "Google",
		AndroidVersion: "14", IP: "192.168.1.42", Port: 5555}
	id, err := s.Register(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if id <= 0 {
		t.Fatalf("bad device id %d", id)
	}
	if !fake.Called("connect 192.168.1.42:5555") {
		t.Fatalf("adb connect not called: %v", fake.Calls)
	}
	// 一次性：再次注册必须失败
	if _, err := s.Register(context.Background(), in); err == nil {
		t.Fatal("second registration should fail")
	}
	// 令牌已用，明文哈希不在列表里
	list, _ := s.ListTokens()
	if len(list) != 1 || list[0].Status != TokenUsed {
		t.Fatalf("token status: %+v", list)
	}
	// 记忆设备
	devs, _ := s.ListDevices()
	if len(devs) != 1 || devs[0].Status != DevOnline || devs[0].ProviderID != 1 || devs[0].Workspace != "lab" {
		t.Fatalf("remembered: %+v", devs)
	}
	// 默认工作空间 / 非空密码不相关，验证 serial 由业务侧脱敏
}

func TestRevokeAndForget(t *testing.T) {
	s, _ := newSvc(t)
	_, plain, _ := s.CreateToken("admin", "default", 0, time.Minute)
	list, _ := s.ListTokens()
	id := list[0].ID
	ok, err := s.RevokeToken(id)
	if err != nil || !ok {
		t.Fatalf("revoke: %v %v", ok, err)
	}
	if _, err := s.Register(context.Background(), RegisterInput{Token: plain, Serial: "S1", IP: "192.168.1.2", Port: 5555}); err == nil {
		t.Fatal("revoked token should fail")
	}
	if ok, _ := s.RevokeToken(id); ok {
		t.Fatal("repeat revoke should report no change")
	}
	// 手工记忆一条，验证下线 / 删除
	_ = s.remember(context.Background(), "192.168.1.9:5555", "S9", "", "", "", "default", 0)
	devs, _ := s.ListDevices()
	ok, _ = s.SetOffline(devs[0].ID)
	if !ok {
		t.Fatal("set offline failed")
	}
	ok, _ = s.Forget(devs[0].ID)
	if !ok {
		t.Fatal("forget failed")
	}
	devs, _ = s.ListDevices()
	if len(devs) != 0 {
		t.Fatalf("still remembered: %+v", devs)
	}
}

func TestRejectPublicIPAndBadAddr(t *testing.T) {
	s, _ := newSvc(t)
	_, plain, _ := s.CreateToken("admin", "default", 0, time.Minute)
	for _, in := range []RegisterInput{
		{Token: plain, Serial: "S1", IP: "8.8.8.8", Port: 5555},
		{Token: plain, Serial: "S1", Addr: "not-an-addr"},
	} {
		if _, err := s.Register(context.Background(), in); err == nil {
			t.Fatalf("should reject %+v", in)
		}
	}
}

func TestPairAndTcpip(t *testing.T) {
	s, fake := newSvc(t)
	fake.Plug(adbtest.Dev{Serial: "S1"})
	if err := s.PairAndConnect(context.Background(), "192.168.1.42:7135", "123456", "192.168.1.42:5555"); err != nil {
		t.Fatal(err)
	}
	if !fake.Called("pair 192.168.1.42:7135 123456") || !fake.Called("connect 192.168.1.42:5555") {
		t.Fatalf("pair/connect not called: %v", fake.Calls)
	}
	devs, _ := s.ListDevices()
	if len(devs) != 1 || devs[0].Addr != "192.168.1.42:5555" {
		t.Fatalf("pair not remembered: %+v", devs)
	}
	// USB tcpip：fake 里 S1 已插入
	addr, err := s.TcpipAndConnect(context.Background(), "S1", 0)
	if err != nil {
		t.Fatal(err)
	}
	if addr != "192.168.1.50:5555" {
		t.Fatalf("tcpip addr = %s", addr)
	}
	if !fake.Called("tcpip S1 5555") {
		t.Fatalf("tcpip not called: %v", fake.Calls)
	}
}

// 构造一条 mDNS-SD 响应：PTR + SRV + TXT + A，验证解析。
func TestParseMDNSResponse(t *testing.T) {
	var b bytes.Buffer
	b.Write([]byte{0x12, 0x34, 0x84, 0x00, 0, 0, 0, 4, 0, 0, 0, 0}) // response, an=4
	instance := "phone-1._dcloud-agent._tcp.local."
	target := "phone-1.local."
	rr := func(name string, typ uint16, rd []byte) {
		writeName(&b, name)
		_ = binary.Write(&b, binary.BigEndian, typ)
		_ = binary.Write(&b, binary.BigEndian, uint16(1))    // IN
		_ = binary.Write(&b, binary.BigEndian, uint32(120))  // TTL
		_ = binary.Write(&b, binary.BigEndian, uint16(len(rd)))
		b.Write(rd)
	}
	var ptr bytes.Buffer
	writeName(&ptr, instance)
	rr(mdnsService, 12, ptr.Bytes())
	var srv bytes.Buffer
	_ = binary.Write(&srv, binary.BigEndian, uint16(0))
	_ = binary.Write(&srv, binary.BigEndian, uint16(0))
	_ = binary.Write(&srv, binary.BigEndian, uint16(5555))
	writeName(&srv, target)
	rr(instance, 33, srv.Bytes())
	var txt bytes.Buffer
	for _, kv := range []string{"model=Pixel7", "serial=S-WIFI-1", "android=14"} {
		txt.WriteByte(byte(len(kv)))
		txt.WriteString(kv)
	}
	rr(instance, 16, txt.Bytes())
	rr(target, 1, []byte{192, 168, 1, 42})

	got := ParseMDNSResponse(b.Bytes())
	if len(got) != 1 {
		t.Fatalf("discoveries = %+v", got)
	}
	d := got[0]
	if d.Addr != "192.168.1.42:5555" || d.Model != "Pixel7" || d.Serial != "S-WIFI-1" || d.AndroidVersion != "14" {
		t.Fatalf("bad discovery: %+v", d)
	}
}
