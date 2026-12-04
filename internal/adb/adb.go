// Package adb 封装 adb 命令行（platform-tools）。Hub 通过 Client 接口操作设备，测试里用 Fake 代替。
package adb

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Entry 一条 track-devices 记录。
type Entry struct {
	Serial string // adb 传输序列号（USB 序列号或 ip:port）
	State  string // device | unauthorized | offline | ...
}

// Client 设备操作接口。serial 为 adb 传输序列号。
type Client interface {
	Version(ctx context.Context) (string, error)
	StartServer(ctx context.Context) error
	// TrackDevices 持续推送设备列表，adb server 挂了时通道关闭。
	TrackDevices(ctx context.Context) (<-chan []Entry, error)
	// Shell 执行 adb shell，返回标准输出（含 stderr）和退出码。
	Shell(ctx context.Context, serial, cmd string) (string, int, error)
	// ExecOut 执行 adb exec-out，返回二进制输出（截图用）。
	ExecOut(ctx context.Context, serial, cmd string) ([]byte, error)
	Push(ctx context.Context, serial, local, remote string) error
	Pull(ctx context.Context, serial, remote, local string) error
	// Install 安装 APK，失败时 error 带 adb 返回的原因（INSTALL_FAILED_xxx）。
	Install(ctx context.Context, serial, apk string, reinstall bool) (string, error)
	Forward(ctx context.Context, serial, local, remote string) error
	ForwardRemove(ctx context.Context, serial, local string) error
	Connect(ctx context.Context, addr string) error
	// Disconnect 断开一条无线连接（adb disconnect ip:port）；本来就没连也不算错。
	Disconnect(ctx context.Context, addr string) error
	Reconnect(ctx context.Context, serial string) error
	// Pair Android 11+ 无线调试配对：addr 是「无线调试 → 使用配对码配对设备」里的 ip:port，code 是 6 位配对码。
	Pair(ctx context.Context, addr, code string) error
	// Tcpip Android 10 及以下：在 USB 连接上启用 tcpip 端口，返回可供 Connect 的 ip:port。
	Tcpip(ctx context.Context, serial string, port int) (string, error)
	// Command 构造长时间运行的 adb 命令（logcat、scrcpy-server、常驻 shell）。
	Command(ctx context.Context, serial string, args ...string) *exec.Cmd
}

// Exec 用本机 adb 可执行文件实现 Client。
type Exec struct {
	Path string
}

func NewExec(path string) *Exec {
	if path == "" {
		path = "adb"
	}
	return &Exec{Path: path}
}

func (e *Exec) cmd(ctx context.Context, serial string, args ...string) *exec.Cmd {
	if serial != "" {
		args = append([]string{"-s", serial}, args...)
	}
	return exec.CommandContext(ctx, e.Path, args...)
}

func (e *Exec) Command(ctx context.Context, serial string, args ...string) *exec.Cmd {
	return e.cmd(ctx, serial, args...)
}

func (e *Exec) run(ctx context.Context, serial string, args ...string) ([]byte, error) {
	c := e.cmd(ctx, serial, args...)
	var out bytes.Buffer
	c.Stdout = &out
	c.Stderr = &out
	err := c.Run()
	if ctx.Err() != nil {
		return out.Bytes(), ctx.Err()
	}
	if err != nil {
		return out.Bytes(), fmt.Errorf("adb %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(out.String()))
	}
	return out.Bytes(), nil
}

func (e *Exec) Version(ctx context.Context) (string, error) {
	b, err := e.run(ctx, "", "version")
	if err != nil {
		return "", err
	}
	line, _, _ := strings.Cut(string(b), "\n")
	return strings.TrimSpace(line), nil
}

func (e *Exec) StartServer(ctx context.Context) error {
	_, err := e.run(ctx, "", "start-server")
	return err
}

func (e *Exec) Shell(ctx context.Context, serial, cmd string) (string, int, error) {
	c := e.cmd(ctx, serial, "shell", cmd)
	var out bytes.Buffer
	c.Stdout = &out
	c.Stderr = &out
	err := c.Run()
	if ctx.Err() != nil {
		return out.String(), -1, ctx.Err()
	}
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		// adb shell（shell_v2）会透传远端退出码；adb 自身错误（设备没了）也走这里。
		s := out.String()
		if strings.Contains(s, "error: device") || strings.Contains(s, "no devices") {
			return s, ee.ExitCode(), fmt.Errorf("%s", strings.TrimSpace(s))
		}
		return s, ee.ExitCode(), nil
	}
	if err != nil {
		return out.String(), -1, err
	}
	return out.String(), 0, nil
}

func (e *Exec) ExecOut(ctx context.Context, serial, cmd string) ([]byte, error) {
	c := e.cmd(ctx, serial, "exec-out", cmd)
	var out, stderr bytes.Buffer
	c.Stdout = &out
	c.Stderr = &stderr
	if err := c.Run(); err != nil {
		return nil, fmt.Errorf("adb exec-out %s: %w: %s", cmd, err, strings.TrimSpace(stderr.String()))
	}
	return out.Bytes(), nil
}

func (e *Exec) Push(ctx context.Context, serial, local, remote string) error {
	_, err := e.run(ctx, serial, "push", local, remote)
	return err
}

func (e *Exec) Pull(ctx context.Context, serial, remote, local string) error {
	_, err := e.run(ctx, serial, "pull", remote, local)
	return err
}

func (e *Exec) Install(ctx context.Context, serial, apk string, reinstall bool) (string, error) {
	args := []string{"install"}
	if reinstall {
		args = append(args, "-r")
	}
	args = append(args, "-g", apk)
	b, err := e.run(ctx, serial, args...)
	out := string(b)
	if reason := InstallFailure(out); reason != "" {
		return out, errors.New(reason)
	}
	if err != nil {
		return out, err
	}
	return out, nil
}

// InstallFailure 从 adb install 输出里取失败原因，例如 INSTALL_FAILED_VERSION_DOWNGRADE。
func InstallFailure(out string) string {
	if i := strings.Index(out, "Failure ["); i >= 0 {
		rest := out[i+len("Failure ["):]
		if j := strings.Index(rest, "]"); j >= 0 {
			return rest[:j]
		}
		return strings.TrimSpace(rest)
	}
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "INSTALL_FAILED") || strings.Contains(line, "INSTALL_PARSE_FAILED") {
			return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "adb: failed to install"))
		}
	}
	return ""
}

func (e *Exec) Forward(ctx context.Context, serial, local, remote string) error {
	_, err := e.run(ctx, serial, "forward", local, remote)
	return err
}

func (e *Exec) ForwardRemove(ctx context.Context, serial, local string) error {
	_, err := e.run(ctx, serial, "forward", "--remove", local)
	return err
}

func (e *Exec) Connect(ctx context.Context, addr string) error {
	b, err := e.run(ctx, "", "connect", addr)
	if err == nil && strings.Contains(string(b), "failed") {
		return errors.New(strings.TrimSpace(string(b)))
	}
	return err
}

func (e *Exec) Disconnect(ctx context.Context, addr string) error {
	_, _ = e.run(ctx, "", "disconnect", addr)
	return ctx.Err()
}

func (e *Exec) Reconnect(ctx context.Context, serial string) error {
	_, err := e.run(ctx, serial, "reconnect")
	return err
}

// Pair 执行 `adb pair ip:port 123456`（Android 11+ 无线调试配对）。
func (e *Exec) Pair(ctx context.Context, addr, code string) error {
	addr = strings.TrimSpace(addr)
	code = strings.TrimSpace(code)
	if addr == "" || code == "" {
		return errors.New("配对地址和配对码不能为空")
	}
	b, err := e.run(ctx, "", "pair", addr, code)
	if err == nil && strings.Contains(strings.ToLower(string(b)), "failed") {
		return errors.New(strings.TrimSpace(string(b)))
	}
	return err
}

// ErrNoIP 已开启 TCP 模式，但从 adb 取不到手机的 Wi-Fi 地址（调用方可改用控制程序上报的地址）。
var ErrNoIP = errors.New("取不到手机的 Wi-Fi 地址")

// wifiIPCmds 依次尝试的取 IP 命令：不同厂商 / 系统版本支持的不一样，前面的更准。
var wifiIPCmds = []string{
	"ip -4 addr show wlan0",
	"ip route",
	"ifconfig wlan0",
	"getprop dhcp.wlan0.ipaddress",
	"ip -4 -o addr show scope global",
}

// ParseWifiIP 从 `ip addr` / `ip route` / `ifconfig` / `getprop` 的输出里挑出手机的局域网 IPv4。
// 跳过回环、链路本地和蜂窝 / 虚拟网卡（rmnet、ccmni、dummy、tun、p2p）。
func ParseWifiIP(out string) string {
	usable := func(host string) bool {
		host = strings.Split(host, "/")[0]
		ip := net.ParseIP(host).To4()
		return ip != nil && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified()
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		low := strings.ToLower(line)
		skip := false
		for _, bad := range []string{"rmnet", "ccmni", "dummy", "tun", "p2p", "pdp", "seth"} {
			if strings.Contains(low, bad) {
				skip = true
			}
		}
		if skip {
			continue
		}
		f := strings.Fields(line)
		if len(f) == 1 && usable(f[0]) { // getprop 直接给 IP
			return f[0]
		}
		for k, tok := range f {
			switch {
			case (tok == "inet" || tok == "src") && k+1 < len(f):
				cand := strings.TrimPrefix(f[k+1], "addr:")
				if usable(cand) {
					return strings.Split(cand, "/")[0]
				}
			case strings.HasPrefix(tok, "addr:"):
				if cand := strings.TrimPrefix(tok, "addr:"); usable(cand) {
					return cand
				}
			}
		}
	}
	return ""
}

// WifiIP 取手机当前的局域网 IP；取不到返回空串。
func (e *Exec) WifiIP(ctx context.Context, serial string) string {
	for _, cmd := range wifiIPCmds {
		out, err := e.run(ctx, serial, "shell", cmd)
		if err != nil {
			continue
		}
		if ip := ParseWifiIP(string(out)); ip != "" {
			return ip
		}
	}
	return ""
}

// Tcpip 在 USB 设备上执行 `adb tcpip 5555`，返回 ip:port。
// IP 必须在切 TCP 模式之前取：`adb tcpip` 会让手机上的 adbd 重启，USB 会掉线几秒，
// 这时再执行 shell 一定失败（以前就是这样报「取不到设备 IP」的）。
func (e *Exec) Tcpip(ctx context.Context, serial string, port int) (string, error) {
	if port <= 0 || port > 65535 {
		port = 5555
	}
	ip := e.WifiIP(ctx, serial)
	b, err := e.run(ctx, serial, "tcpip", strconv.Itoa(port))
	if err != nil {
		return "", err
	}
	if strings.Contains(strings.ToLower(string(b)), "failed") {
		return "", errors.New(strings.TrimSpace(string(b)))
	}
	// 之前没取到：等 adbd 重启回来再试几次
	for i := 0; ip == "" && i < 6 && ctx.Err() == nil; i++ {
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
		ip = e.WifiIP(ctx, serial)
	}
	if ip == "" {
		return "", fmt.Errorf("已开启 TCP 模式（端口 %d），但%w", port, ErrNoIP)
	}
	return net.JoinHostPort(ip, strconv.Itoa(port)), nil
}

// TrackDevices 运行 `adb track-devices`，解析长度前缀的设备列表流。
func (e *Exec) TrackDevices(ctx context.Context) (<-chan []Entry, error) {
	c := exec.CommandContext(ctx, e.Path, "track-devices")
	stdout, err := c.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := c.Start(); err != nil {
		return nil, err
	}
	ch := make(chan []Entry, 4)
	go func() {
		defer close(ch)
		defer c.Wait() //nolint:errcheck
		r := bufio.NewReader(stdout)
		for {
			list, err := ReadTrackFrame(r)
			if err != nil {
				return
			}
			select {
			case ch <- list:
			case <-ctx.Done():
				return
			}
		}
	}()
	return ch, nil
}

// ReadTrackFrame 读一帧 track-devices 输出：4 位十六进制长度 + "serial\tstate\n"...
func ReadTrackFrame(r io.Reader) ([]Entry, error) {
	var hdr [4]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n, err := strconv.ParseUint(string(hdr[:]), 16, 32)
	if err != nil {
		return nil, fmt.Errorf("bad track frame header %q", hdr)
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return ParseDevices(string(buf)), nil
}

// ParseDevices 解析 "serial\tstate" 多行文本。
func ParseDevices(s string) []Entry {
	out := []Entry{}
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "List of devices") || strings.HasPrefix(line, "*") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		out = append(out, Entry{Serial: f[0], State: f[1]})
	}
	return out
}

// ShellSession 常驻 adb shell：群控等需要低延迟连续执行 input 命令时用，免去每次起进程。
// Run 串行执行（runMu）；Close 不拿 runMu，随时能杀掉进程，让卡住的 Run 立刻返回。
type ShellSession struct {
	runMu     sync.Mutex
	cmd       *exec.Cmd
	stdin     io.WriteCloser
	out       *bufio.Reader
	seq       int
	closed    atomic.Bool
	closeOnce sync.Once
}

func StartShell(ctx context.Context, c Client, serial string) (*ShellSession, error) {
	cmd := c.Command(ctx, serial, "shell")
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &ShellSession{cmd: cmd, stdin: in, out: bufio.NewReader(out)}, nil
}

// Run 执行一条命令并等待结束，返回输出和退出码。
func (s *ShellSession) Run(ctx context.Context, command string) (string, int, error) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if s.closed.Load() {
		return "", -1, errors.New("shell closed")
	}
	s.seq++
	marker := fmt.Sprintf("__DC_DONE_%d__", s.seq)
	if _, err := fmt.Fprintf(s.stdin, "%s ; echo %s $?\n", command, marker); err != nil {
		s.Close()
		return "", -1, err
	}
	type res struct {
		out  string
		code int
		err  error
	}
	done := make(chan res, 1)
	go func() {
		var sb strings.Builder
		for {
			line, err := s.out.ReadString('\n')
			if err != nil {
				done <- res{sb.String(), -1, err}
				return
			}
			if i := strings.Index(line, marker); i >= 0 {
				sb.WriteString(line[:i])
				code, _ := strconv.Atoi(strings.TrimSpace(line[i+len(marker):]))
				done <- res{sb.String(), code, nil}
				return
			}
			sb.WriteString(line)
		}
	}()
	select {
	case r := <-done:
		if r.err != nil {
			s.Close()
		}
		return r.out, r.code, r.err
	case <-ctx.Done():
		// 超时后输出流状态不可知，直接关掉，下次重建。
		s.Close()
		return "", -1, ctx.Err()
	}
}

func (s *ShellSession) Closed() bool { return s.closed.Load() }

// Close 杀掉 shell 进程；可以在 Run 进行中调用。
func (s *ShellSession) Close() {
	s.closeOnce.Do(func() {
		s.closed.Store(true)
		_ = s.stdin.Close()
		if s.cmd.Process != nil {
			_ = s.cmd.Process.Kill()
		}
		go s.cmd.Wait() //nolint:errcheck
	})
}

// WaitTimeout 便捷：带超时的 context。
func WaitTimeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(parent, d)
}
