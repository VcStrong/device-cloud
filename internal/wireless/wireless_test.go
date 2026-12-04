package wireless

import (
	"bytes"
	"context"
	"encoding/binary"
	"path/filepath"
	"strings"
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
	return New(db, fake, events.NewBus(), "http://192.168.1.10:22555", "", filepath.Join("..", "..", "assets", "agent", "device-cloud-agent.apk")), fake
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
	res, err := s.Register(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.DeviceID <= 0 || res.AgentToken == "" {
		t.Fatalf("bad register result %+v", res)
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
	// 控制程序心跳：令牌有效 → 更新时间；无效 → 拒绝
	if err := s.Heartbeat(context.Background(), HeartbeatInput{AgentToken: res.AgentToken, IP: "192.168.1.42", Network: "Wi-Fi"}); err != nil {
		t.Fatalf("heartbeat: %v", err)
	}
	if err := s.Heartbeat(context.Background(), HeartbeatInput{AgentToken: "bad"}); err == nil {
		t.Fatal("invalid agent token should fail")
	}
}

func TestConvertUSBToWireless(t *testing.T) {
	s, fake := newSvc(t)
	// 一台 USB 在线设备 + 一台已经是无线 + 一台离线
	_, _ = s.db.Exec(`INSERT INTO devices(serial,adb_serial,conn_state,provider_id,created_at) VALUES('S1','S1','online',1,?)`, store.Now())
	_, _ = s.db.Exec(`INSERT INTO devices(serial,adb_serial,conn_state,provider_id,created_at) VALUES('S2','192.168.1.60:5555','online',1,?)`, store.Now())
	_, _ = s.db.Exec(`INSERT INTO devices(serial,adb_serial,conn_state,provider_id,created_at) VALUES('S3','S3','offline',1,?)`, store.Now())
	// adb tcpip / install 走 USB；拉起控制程序走无线地址
	fake.Plug(adbtest.Dev{Serial: "S1"})
	// 上一次留下的旧无线连接：connect 会回 already connected，但其实已经失效
	fake.StaleAddrs = map[string]bool{"192.168.1.50:5555": true}
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = time.Second })
	results, err := s.ConvertUSBToWireless(context.Background(), []int64{1, 2, 3}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 3 || !results[0].OK || results[0].Addr != "192.168.1.50:5555" {
		t.Fatalf("batch results: %+v", results)
	}
	if results[1].OK || results[2].OK {
		t.Fatalf("wireless/offline devices should be skipped: %+v", results)
	}
	if !fake.Called("tcpip S1 5555") || !fake.Called("disconnect 192.168.1.50:5555") || !fake.Called("connect 192.168.1.50:5555") || !fake.Called("shell 192.168.1.50:5555 echo ok") || !fake.Called("install S1") {
		t.Fatalf("adb calls missing: %v", fake.Calls)
	}
	found := false
	for _, c := range fake.Calls {
		if strings.Contains(c, "am start -n com.vcstrong.devicecloud.agent/.MainActivity") {
			found = true
		}
	}
	if !found {
		t.Fatalf("agent not launched: %v", fake.Calls)
	}
	devs, _ := s.ListDevices()
	if len(devs) != 1 || devs[0].Addr != "192.168.1.50:5555" {
		t.Fatalf("not remembered: %+v", devs)
	}
}

// adb 取不到手机 IP：改由装上的控制程序上报地址来连（用户说的「装群测 apk 来连接」）。
func TestConvertUSBToWirelessViaAgent(t *testing.T) {
	retryWait = 5 * time.Millisecond
	t.Cleanup(func() { retryWait = time.Second })
	s, fake := newSvc(t)
	_, _ = s.db.Exec(`INSERT INTO devices(serial,adb_serial,conn_state,provider_id,created_at) VALUES('S1','S1','online',1,?)`, store.Now())
	fake.Plug(adbtest.Dev{Serial: "S1"})
	fake.NoIP = true
	fake.FailConnects = 2 // adbd 重启中，头两次连不上
	fake.OnShell = func(serial, cmd string) {
		i := strings.Index(cmd, "--es token '")
		if serial != "S1" || i < 0 {
			return
		}
		tok := cmd[i+len("--es token '"):]
		tok = tok[:strings.Index(tok, "'")]
		go func() { // 控制程序启动后上报自己的 Wi-Fi 地址
			_, _ = s.Register(context.Background(), RegisterInput{Token: tok, Serial: "S1", Model: "Pixel 7", IP: "192.168.1.77", Port: 5555})
		}()
	}
	results, err := s.ConvertUSBToWireless(context.Background(), []int64{1}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(results) != 1 || !results[0].OK || results[0].Addr != "192.168.1.77:5555" {
		t.Fatalf("agent fallback results: %+v calls=%v", results, fake.Calls)
	}
	if !fake.Called("install S1") || !fake.Called("connect 192.168.1.77:5555") {
		t.Fatalf("adb calls missing: %v", fake.Calls)
	}
	devs, _ := s.ListDevices()
	if len(devs) != 1 || devs[0].Addr != "192.168.1.77:5555" || devs[0].Model != "Pixel 7" {
		t.Fatalf("not remembered: %+v", devs)
	}
}

// 控制程序也没报上来（手机没连 Wi-Fi）：给出能照着做的提示，不让用户去找 IP。
func TestConvertUSBToWirelessNoWifi(t *testing.T) {
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = time.Second })
	s, fake := newSvc(t)
	_, _ = s.db.Exec(`INSERT INTO devices(serial,adb_serial,conn_state,provider_id,created_at) VALUES('S1','S1','online',1,?)`, store.Now())
	fake.Plug(adbtest.Dev{Serial: "S1"})
	fake.NoIP = true
	results, _ := s.ConvertUSBToWireless(context.Background(), []int64{1}, 0)
	if len(results) != 1 || results[0].OK || !strings.Contains(results[0].Message, "同一个 Wi-Fi") || strings.Contains(results[0].Message, "手动连接") {
		t.Fatalf("no-wifi message: %+v", results)
	}
}

// 用户反馈「显示转无线成功，但瞬间离线」：连得上但执行不了命令时不能报成功。
func TestConvertUSBToWirelessDeadLinkIsNotSuccess(t *testing.T) {
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = time.Second })
	s, fake := newSvc(t)
	_, _ = s.db.Exec(`INSERT INTO devices(serial,adb_serial,conn_state,provider_id,created_at) VALUES('S1','S1','online',1,?)`, store.Now())
	fake.Plug(adbtest.Dev{Serial: "S1"})
	fake.DeadAddrs = map[string]bool{"192.168.1.50:5555": true}
	results, _ := s.ConvertUSBToWireless(context.Background(), []int64{1}, 0)
	if len(results) != 1 || results[0].OK || !strings.Contains(results[0].Message, "线先别拔") {
		t.Fatalf("dead link must not be reported as success: %+v", results)
	}
	if devs, _ := s.ListDevices(); len(devs) != 0 {
		t.Fatalf("dead link should not be remembered: %+v", devs)
	}
}

// 标着在线的无线设备悄悄掉线后，重连循环要能发现并重新连上。
func TestReconnectDetectsSilentDrop(t *testing.T) {
	retryWait = time.Millisecond
	t.Cleanup(func() { retryWait = time.Second })
	s, fake := newSvc(t)
	_ = s.remember(context.Background(), "192.168.1.9:5555", "S9", "", "", "", "default", 0)
	_, _ = s.db.Exec(`UPDATE wireless_devices SET status=?`, DevOnline)
	fake.StaleAddrs = map[string]bool{"192.168.1.9:5555": true} // 连接已失效，但库里还标着在线
	s.Reconnect(context.Background())
	if !fake.Called("disconnect 192.168.1.9:5555") || !fake.Called("connect 192.168.1.9:5555") {
		t.Fatalf("silent drop not reconnected: %v", fake.Calls)
	}
	devs, _ := s.ListDevices()
	if len(devs) != 1 || devs[0].Status != DevOnline {
		t.Fatalf("should be online again: %+v", devs)
	}
	// 手机彻底连不上：标成离线
	fake.Unplug("192.168.1.9:5555")
	fake.DeadAddrs = map[string]bool{"192.168.1.9:5555": true}
	s.Reconnect(context.Background())
	if devs, _ = s.ListDevices(); devs[0].Status != DevOffline {
		t.Fatalf("should be offline: %+v", devs)
	}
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
		_ = binary.Write(&b, binary.BigEndian, uint16(1))   // IN
		_ = binary.Write(&b, binary.BigEndian, uint32(120)) // TTL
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
