// Package adbtest 测试用的假 adb：不需要真机即可跑通接口测试。
package adbtest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"os"
	"os/exec"
	"strings"
	"sync"

	"github.com/VcStrong/device-cloud/internal/adb"
)

type Dev struct {
	Serial   string
	SerialNo string // ro.serialno（为空时等于 Serial；Wi-Fi 切换测试用）
	State    string
	Brand    string
	Model    string
	SDK      int
	Rel      string
	W, H     int
}

type Fake struct {
	mu    sync.Mutex
	devs  map[string]*Dev
	ch    chan []adb.Entry
	Calls []string
	// FailInstall 包含这个子串的 apk 路径安装失败
	FailInstall string
	// FailShell 命令包含这个子串时返回退出码 1
	FailShell string
	// FailPairPattern 配对地址/配对码包含这个子串时配对失败
	FailPairPattern string
	Files     map[string][]byte
	shellLog  string
	brk       chan struct{}
	// StartServerCalls adb start-server 被调用的次数
	StartServerCalls int
	// NoIP 模拟 adb tcpip 成功但取不到手机 IP
	NoIP bool
	// FailConnects 前 N 次 adb connect 失败（模拟 adbd 重启中）
	FailConnects int
	// StaleAddrs 这些地址在 adb server 里留着失效的旧连接：connect 回「already connected」但命令执行不了，
	// 要先 disconnect 才能真正连上（模拟手机 adbd 重启后的残留连接）
	StaleAddrs map[string]bool
	// DeadAddrs 这些地址连得上但执行不了命令（模拟手机拔线后关闭了调试）
	DeadAddrs map[string]bool
	// OnShell 每次 shell 调用时回调（测试里模拟控制程序被拉起后的行为）
	OnShell func(serial, cmd string)
}

func New() *Fake {
	return &Fake{devs: map[string]*Dev{}, ch: make(chan []adb.Entry, 16), Files: map[string][]byte{}, brk: make(chan struct{}, 1)}
}

func (d *Dev) id() string {
	if d.SerialNo != "" {
		return d.SerialNo
	}
	return d.Serial
}

func (f *Fake) entries() []adb.Entry {
	var out []adb.Entry
	for _, d := range f.devs {
		out = append(out, adb.Entry{Serial: d.Serial, State: d.State})
	}
	return out
}

// Plug 接上（或改状态）一台设备。
func (f *Fake) Plug(d Dev) {
	f.mu.Lock()
	if d.State == "" {
		d.State = "device"
	}
	if d.W == 0 {
		d.W, d.H = 1080, 2400
	}
	if d.SDK == 0 {
		d.SDK, d.Rel = 33, "13"
	}
	f.devs[d.Serial] = &d
	e := f.entries()
	f.mu.Unlock()
	f.ch <- e
}

func (f *Fake) Unplug(serial string) {
	f.mu.Lock()
	delete(f.devs, serial)
	e := f.entries()
	f.mu.Unlock()
	f.ch <- e
}

func (f *Fake) log(s string) {
	f.mu.Lock()
	f.Calls = append(f.Calls, s)
	f.mu.Unlock()
}

func (f *Fake) patFile() string {
	return f.logFile() + ".pat"
}

// SetFailShell 命令包含 pat 时返回退出码 1（普通 shell 和常驻 shell 都生效）；空串取消。
func (f *Fake) SetFailShell(pat string) {
	p := f.patFile()
	f.mu.Lock()
	f.FailShell = pat
	f.mu.Unlock()
	_ = os.WriteFile(p, []byte(pat), 0o644)
}

func (f *Fake) logFile() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.shellLog == "" {
		tf, _ := os.CreateTemp("", "fake-adb-shell-*.log")
		tf.Close()
		f.shellLog = tf.Name()
	}
	return f.shellLog
}

// Called 是否调用过包含 sub 的命令（含常驻 shell 里执行的）。
func (f *Fake) Called(sub string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.shellLog != "" {
		if b, err := os.ReadFile(f.shellLog); err == nil && strings.Contains(string(b), sub) {
			return true
		}
	}
	for _, c := range f.Calls {
		if strings.Contains(c, sub) {
			return true
		}
	}
	return false
}

func (f *Fake) dev(serial string) (*Dev, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d := f.devs[serial]
	if d == nil || d.State != "device" {
		return nil, fmt.Errorf("error: device '%s' not found", serial)
	}
	return d, nil
}

func (f *Fake) Version(ctx context.Context) (string, error) {
	return "Android Debug Bridge version fake", nil
}
func (f *Fake) StartServer(ctx context.Context) error {
	f.mu.Lock()
	f.StartServerCalls++
	f.mu.Unlock()
	return nil
}

// KillServer 模拟 adb server 挂掉：当前 track-devices 流断开。
func (f *Fake) KillServer() { f.brk <- struct{}{} }

// ServerStarts start-server 调用次数。
func (f *Fake) ServerStarts() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.StartServerCalls
}

func (f *Fake) TrackDevices(ctx context.Context) (<-chan []adb.Entry, error) {
	out := make(chan []adb.Entry, 16)
	f.mu.Lock()
	first := f.entries()
	f.mu.Unlock()
	go func() {
		defer close(out)
		out <- first
		for {
			select {
			case <-ctx.Done():
				return
			case <-f.brk:
				return
			case e := <-f.ch:
				out <- e
			}
		}
	}()
	return out, nil
}

func (f *Fake) Shell(ctx context.Context, serial, cmd string) (string, int, error) {
	f.log("shell " + serial + " " + cmd)
	if f.OnShell != nil {
		f.OnShell(serial, cmd)
	}
	d, err := f.dev(serial)
	if err != nil {
		return "", 1, err
	}
	if f.FailShell != "" && strings.Contains(cmd, f.FailShell) {
		return "fake failure", 1, nil
	}
	switch {
	case strings.HasPrefix(cmd, "getprop;"):
		props := fmt.Sprintf("[ro.serialno]: [%s]\n[ro.product.brand]: [%s]\n[ro.product.model]: [%s]\n[ro.build.version.release]: [%s]\n[ro.build.version.sdk]: [%d]\n[ro.product.cpu.abi]: [arm64-v8a]\n", d.id(), d.Brand, d.Model, d.Rel, d.SDK)
		return props + "__DC_SEP__\nPhysical size: " + fmt.Sprintf("%dx%d", d.W, d.H) + "\n__DC_SEP__\n" + battery + "__DC_SEP__\n  NetworkAgentInfo{ ni{[type: WIFI[]] }\n", 0, nil
	case strings.HasPrefix(cmd, "getprop ro.serialno"):
		return d.id() + "\n", 0, nil
	case strings.HasPrefix(cmd, "dumpsys battery"):
		return battery + "__DC_SEP__\n  NetworkAgentInfo{ WIFI }\n", 0, nil
	case strings.HasPrefix(cmd, "head -1 /proc/stat"):
		return "cpu  100 0 100 800 0 0 0 0 0 0\n__SEP__\nMemTotal: 4000 kB\nMemFree: 1000 kB\nMemAvailable: 2000 kB\n__SEP__\n" + battery, 0, nil
	case cmd == "echo ok":
		return "ok\n", 0, nil
	case strings.HasPrefix(cmd, "pm list packages"):
		return "package:com.example.demo versionCode:12\npackage:com.foo.bar versionCode:3\n", 0, nil
	case strings.HasPrefix(cmd, "pm uninstall"), strings.HasPrefix(cmd, "pm clear"):
		return "Success\n", 0, nil
	case strings.HasPrefix(cmd, "monkey"):
		return "Events injected: 1\n", 0, nil
	case strings.HasPrefix(cmd, "ls -la"):
		return "total 8\ndrwxrwx--x 2 root sdcard_rw 4096 2026-12-01 10:00 Download\n-rw-rw---- 1 root sdcard_rw 12 2026-12-01 10:01 a.txt\n", 0, nil
	case strings.HasPrefix(cmd, "sleep"):
		<-ctx.Done()
		return "", -1, ctx.Err()
	}
	return "", 0, nil
}

const battery = "Current Battery Service state:\n  AC powered: false\n  USB powered: true\n  status: 2\n  level: 88\n  temperature: 301\n"

// PNG 生成一张测试截图。
func PNG(w, h int) []byte {
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{uint8(x), uint8(y), 128, 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, img)
	return b.Bytes()
}

func (f *Fake) ExecOut(ctx context.Context, serial, cmd string) ([]byte, error) {
	f.log("exec-out " + serial + " " + cmd)
	d, err := f.dev(serial)
	if err != nil {
		return nil, err
	}
	if strings.HasPrefix(cmd, "screencap") {
		return PNG(d.W/10, d.H/10), nil
	}
	return nil, errors.New("unsupported")
}

func (f *Fake) Push(ctx context.Context, serial, local, remote string) error {
	f.log("push " + serial + " " + remote)
	if _, err := f.dev(serial); err != nil {
		return err
	}
	if strings.Contains(remote, "scrcpy") {
		return errors.New("fake: no scrcpy")
	}
	b, err := os.ReadFile(local)
	if err != nil {
		return err
	}
	f.mu.Lock()
	f.Files[remote] = b
	f.mu.Unlock()
	return nil
}

func (f *Fake) Pull(ctx context.Context, serial, remote, local string) error {
	f.log("pull " + serial + " " + remote)
	if _, err := f.dev(serial); err != nil {
		return err
	}
	f.mu.Lock()
	b, ok := f.Files[remote]
	f.mu.Unlock()
	if !ok {
		return errors.New("remote object '" + remote + "' does not exist")
	}
	return os.WriteFile(local, b, 0o644)
}

func (f *Fake) Install(ctx context.Context, serial, apk string, reinstall bool) (string, error) {
	f.log("install " + serial + " " + apk)
	if _, err := f.dev(serial); err != nil {
		return "", err
	}
	f.mu.Lock()
	fail := f.FailInstall != "" && strings.Contains(serial+apk, f.FailInstall)
	f.mu.Unlock()
	if fail {
		return "Performing Streamed Install\nadb: failed to install: Failure [INSTALL_FAILED_VERSION_DOWNGRADE]", errors.New("INSTALL_FAILED_VERSION_DOWNGRADE")
	}
	return "Performing Streamed Install\nSuccess\n", nil
}

func (f *Fake) Forward(ctx context.Context, serial, local, remote string) error {
	return errors.New("fake: forward unsupported")
}
func (f *Fake) ForwardRemove(ctx context.Context, serial, local string) error { return nil }
func (f *Fake) Connect(ctx context.Context, addr string) error {
	f.log("connect " + addr)
	if f.FailConnects > 0 {
		f.FailConnects--
		return errors.New("failed to connect to " + addr + ": Connection refused")
	}
	f.mu.Lock()
	stale, dead := f.StaleAddrs[addr], f.DeadAddrs[addr]
	_, has := f.devs[addr]
	f.mu.Unlock()
	if !stale && !dead && !has {
		f.Plug(Dev{Serial: addr})
	}
	return nil
}

func (f *Fake) Disconnect(ctx context.Context, addr string) error {
	f.log("disconnect " + addr)
	f.mu.Lock()
	delete(f.StaleAddrs, addr)
	_, has := f.devs[addr]
	f.mu.Unlock()
	if has {
		f.Unplug(addr)
	}
	return nil
}
func (f *Fake) Reconnect(ctx context.Context, serial string) error { return nil }

// Pair 记录配对调用；测试里用 FailPairPattern 模拟配对失败。
func (f *Fake) Pair(ctx context.Context, addr, code string) error {
	f.log("pair " + addr + " " + code)
	if f.FailPairPattern != "" && strings.Contains(addr+code, f.FailPairPattern) {
		return errors.New("pair failed: invalid code")
	}
	return nil
}

// Tcpip 记录调用并返回确定性的测试地址（identity 作为 IP 末段，便于断言）。
func (f *Fake) Tcpip(ctx context.Context, serial string, port int) (string, error) {
	f.log("tcpip " + serial + " " + fmt.Sprint(port))
	if _, err := f.dev(serial); err != nil {
		return "", err
	}
	if port <= 0 {
		port = 5555
	}
	if f.NoIP {
		return "", fmt.Errorf("已开启 TCP 模式（端口 %d），但%w", port, adb.ErrNoIP)
	}
	return "192.168.1.50:" + fmt.Sprint(port), nil
}

// Command logcat 输出几行；shell 是一个回显 marker 的假 shell。
func (f *Fake) Command(ctx context.Context, serial string, args ...string) *exec.Cmd {
	f.log("cmd " + serial + " " + strings.Join(args, " "))
	if len(args) > 0 && args[0] == "logcat" {
		return exec.CommandContext(ctx, "sh", "-c", `echo "12-01 10:00:00.000  100  100 I Demo: hello info"; echo "12-01 10:00:00.001  100  100 E Demo: boom error"; sleep 30`)
	}
	if len(args) == 1 && args[0] == "shell" {
		// 常驻 shell：记录每条命令（Called 能查到）；每条命令都读一次失败模式文件，SetFailShell 随时生效
		c := exec.CommandContext(ctx, "sh", "-c", `while IFS= read -r l; do echo "$l" >> "$DC_LOG"; m="${l##*; echo }"; set -- $m; code=0; pat=$(cat "$DC_PAT" 2>/dev/null); if [ -n "$pat" ]; then case "$l" in *"$pat"*) code=1;; esac; fi; echo "$1 $code"; done`)
		c.Env = append(os.Environ(), "DC_LOG="+f.logFile(), "DC_PAT="+f.patFile())
		return c
	}
	return exec.CommandContext(ctx, "sh", "-c", "exit 0")
}
