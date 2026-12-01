// Package devops 装包 / 卸载 / 清数据、文件上传下载、Shell（30 秒超时）、logcat、性能采集（REQ-011）。
package devops

import (
	"context"
	"fmt"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/adb"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/store"
)

type Service struct {
	db           *store.DB
	dev          *device.Service
	shellTimeout time.Duration
	tmpDir       string
	perf         *perfSampler
}

func New(db *store.DB, dev *device.Service, shellTimeout time.Duration, tmpDir string) *Service {
	if shellTimeout <= 0 {
		shellTimeout = 30 * time.Second
	}
	_ = os.MkdirAll(tmpDir, 0o755)
	s := &Service{db: db, dev: dev, shellTimeout: shellTimeout, tmpDir: tmpDir}
	s.perf = newPerfSampler(s)
	return s
}

type App struct {
	Package     string `json:"package"`
	VersionCode int64  `json:"versionCode"`
}

var pkgRe = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]*(\.[A-Za-z0-9_]+)+$`)

// ValidPackage 包名校验（防命令注入）。
func ValidPackage(p string) bool { return pkgRe.MatchString(p) }

// Apps 已装的第三方应用。
func (s *Service) Apps(ctx context.Context, id int64) ([]App, error) {
	t, err := s.dev.Target(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, _, err := t.Client.Shell(ctx, t.AdbSerial, "pm list packages -3 --show-versioncode")
	if err != nil {
		return nil, errs.DeviceFailed("读取应用列表失败：%v", err)
	}
	return ParseApps(out), nil
}

func ParseApps(out string) []App {
	apps := []App{}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "package:") {
			continue
		}
		f := strings.Fields(strings.TrimPrefix(line, "package:"))
		a := App{Package: f[0]}
		for _, x := range f[1:] {
			if v, ok := strings.CutPrefix(x, "versionCode:"); ok {
				a.VersionCode, _ = strconv.ParseInt(v, 10, 64)
			}
		}
		apps = append(apps, a)
	}
	return apps
}

// Install 安装 APK；失败时返回 adb 给出的原因（REQ-011）。
func (s *Service) Install(ctx context.Context, id int64, apkPath string, reinstall bool) (string, error) {
	t, err := s.dev.Target(id)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	out, err := t.Client.Install(ctx, t.AdbSerial, apkPath, reinstall)
	if err != nil {
		reason := adb.InstallFailure(out)
		if reason == "" {
			reason = err.Error()
		}
		return out, errs.DeviceFailed("安装失败：%s", reason)
	}
	return out, nil
}

// AppAction 卸载 / 清数据 / 启动 / 停止。
func (s *Service) AppAction(ctx context.Context, id int64, action, pkg string) (string, error) {
	if !ValidPackage(pkg) {
		return "", errs.BadRequest("包名不合法")
	}
	var cmd string
	switch action {
	case "uninstall":
		cmd = "pm uninstall " + pkg
	case "clear":
		cmd = "pm clear " + pkg
	case "start":
		cmd = "monkey -p " + pkg + " -c android.intent.category.LAUNCHER 1"
	case "stop":
		cmd = "am force-stop " + pkg
	default:
		return "", errs.BadRequest("action 只能是 install / uninstall / clear / start / stop")
	}
	t, err := s.dev.Target(id)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	out, code, err := t.Client.Shell(ctx, t.AdbSerial, cmd)
	out = strings.TrimSpace(out)
	if err != nil {
		return out, errs.DeviceFailed("执行失败：%v", err)
	}
	if code != 0 || strings.Contains(out, "Failure") || strings.Contains(out, "No activities found") || strings.Contains(out, "monkey aborted") {
		msg := out
		if msg == "" {
			msg = fmt.Sprintf("退出码 %d", code)
		}
		return out, errs.DeviceFailed("执行失败：%s", msg)
	}
	return out, nil
}

// --- 文件（/sdcard 下）---

type FileEntry struct {
	Name  string `json:"name"`
	Path  string `json:"path"`
	Dir   bool   `json:"dir"`
	Size  int64  `json:"size"`
	MTime string `json:"mtime"`
}

// SafePath 只允许 /sdcard 下的路径。
func SafePath(p string) (string, error) {
	if p == "" {
		p = "/sdcard"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/sdcard/" + p
	}
	c := path.Clean(p)
	for _, root := range []string{"/sdcard", "/storage/emulated/0"} {
		if c == root || strings.HasPrefix(c, root+"/") {
			if strings.ContainsAny(c, "'\"`$\\;|&<>\n") {
				return "", errs.BadRequest("路径包含非法字符")
			}
			return c, nil
		}
	}
	return "", errs.Forbidden("只能访问 /sdcard 下的文件")
}

func quote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

// ListDir 列目录。
func (s *Service) ListDir(ctx context.Context, id int64, p string) ([]FileEntry, error) {
	p, err := SafePath(p)
	if err != nil {
		return nil, err
	}
	t, err := s.dev.Target(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, code, err := t.Client.Shell(ctx, t.AdbSerial, "ls -la "+quote(p+"/"))
	if err != nil {
		return nil, errs.DeviceFailed("读取目录失败：%v", err)
	}
	if code != 0 && strings.Contains(out, "No such file") {
		return nil, errs.NotFound("目录不存在：%s", p)
	}
	return ParseLs(p, out), nil
}

// ParseLs 解析 toybox `ls -la` 输出。
func ParseLs(dir, out string) []FileEntry {
	list := []FileEntry{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) < 8 || (f[0][0] != 'd' && f[0][0] != '-' && f[0][0] != 'l') {
			continue
		}
		// perms links owner group size date time name...
		name := strings.Join(f[7:], " ")
		if i := strings.Index(name, " -> "); i >= 0 && f[0][0] == 'l' {
			name = name[:i]
		}
		if name == "." || name == ".." {
			continue
		}
		size, _ := strconv.ParseInt(f[4], 10, 64)
		list = append(list, FileEntry{Name: name, Path: path.Join(dir, name), Dir: f[0][0] == 'd' || f[0][0] == 'l', Size: size, MTime: f[5] + " " + f[6]})
	}
	return list
}

// Pull 下载文件到本地临时文件，调用方负责删除。
func (s *Service) Pull(ctx context.Context, id int64, p string) (string, error) {
	p, err := SafePath(p)
	if err != nil {
		return "", err
	}
	t, err := s.dev.Target(id)
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(s.tmpDir, "pull-*")
	if err != nil {
		return "", err
	}
	f.Close()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := t.Client.Pull(ctx, t.AdbSerial, p, f.Name()); err != nil {
		os.Remove(f.Name())
		if strings.Contains(err.Error(), "No such file") || strings.Contains(err.Error(), "does not exist") {
			return "", errs.NotFound("文件不存在：%s", p)
		}
		return "", errs.DeviceFailed("下载失败：%v", err)
	}
	return f.Name(), nil
}

// Push 上传本地文件到设备 p（目录则保留原文件名）。
func (s *Service) Push(ctx context.Context, id int64, local, p, name string) (string, error) {
	p, err := SafePath(p)
	if err != nil {
		return "", err
	}
	if strings.HasSuffix(p, "/") || !strings.Contains(path.Base(p), ".") && name != "" {
		// 当成目录
		p = path.Join(p, path.Base(name))
		if p, err = SafePath(p); err != nil {
			return "", err
		}
	}
	t, err := s.dev.Target(id)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	if err := t.Client.Push(ctx, t.AdbSerial, local, p); err != nil {
		return "", errs.DeviceFailed("上传失败：%v", err)
	}
	return p, nil
}

type ShellResult struct {
	ExitCode int    `json:"exitCode"`
	Output   string `json:"output"`
	TimedOut bool   `json:"timedOut"`
}

const maxShellOutput = 1 << 20

// Shell 执行 adb shell，单条超时 30 秒（REQ-011）。
func (s *Service) Shell(ctx context.Context, id int64, cmd string) (*ShellResult, error) {
	if strings.TrimSpace(cmd) == "" {
		return nil, errs.BadRequest("cmd 不能为空")
	}
	t, err := s.dev.Target(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.shellTimeout)
	defer cancel()
	out, code, err := t.Client.Shell(ctx, t.AdbSerial, cmd)
	if len(out) > maxShellOutput {
		out = out[:maxShellOutput] + "\n…（输出过长已截断）"
	}
	if ctx.Err() == context.DeadlineExceeded {
		return &ShellResult{ExitCode: -1, Output: out + fmt.Sprintf("\n（超过 %d 秒，已终止）", int(s.shellTimeout.Seconds())), TimedOut: true}, nil
	}
	if err != nil {
		return nil, errs.DeviceFailed("执行失败：%v", err)
	}
	return &ShellResult{ExitCode: code, Output: out}, nil
}
