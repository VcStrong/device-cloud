package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/VcStrong/device-cloud/internal/apk"
	"github.com/VcStrong/device-cloud/internal/audit"
	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/lease"
	"github.com/VcStrong/device-cloud/internal/netguard"
	"github.com/VcStrong/device-cloud/internal/report"
	"github.com/VcStrong/device-cloud/internal/store"
)

type Config struct {
	DataDir     string
	AppiumPath  string
	AppiumPorts [2]int
	Location    *time.Location
	PublicURL   string
	// EnvPassthrough 脚本额外继承的环境变量
	EnvPassthrough []string
	// QueueTimeout 任务项排队超过这个时间还拿不到设备就标 blocked（默认 2 小时）
	QueueTimeout time.Duration
	// Grace 指定设备离线超过这个时间就标 blocked（默认 60 秒，同租约宽限期）
	Grace time.Duration
	// HTTPClient CI 回调用（带 SSRF 防护）
	HTTPClient *http.Client
}

type Service struct {
	db      *store.DB
	dev     *device.Service
	leases  *lease.Service
	lib     *apk.Library
	arts    *report.Artifacts
	reports *report.Builder
	bus     *events.Bus
	audit   *audit.Service
	cfg     Config

	cron    *cron.Cron
	mu      sync.Mutex
	cronIDs map[int64]cron.EntryID
	workers map[int64]*worker // itemID → worker
	ports   map[int]bool
	kick    chan struct{}
	closing atomic.Bool
	dmu     sync.Mutex // 调度互斥
	wg      sync.WaitGroup
	// HTTPClient 回调用（测试可替换）
	HTTPClient *http.Client
	// CallbackBackoff 回调重试的初始退避
	CallbackBackoff time.Duration
}

type worker struct {
	itemID  int64
	runID   int64
	leaseID int64
	cancel  context.CancelFunc
	reason  string
	mu      sync.Mutex
}

func (w *worker) stop(reason string) {
	w.mu.Lock()
	if w.reason == "" {
		w.reason = reason
	}
	w.mu.Unlock()
	w.cancel()
}

func New(db *store.DB, dev *device.Service, leases *lease.Service, lib *apk.Library, arts *report.Artifacts, rb *report.Builder, bus *events.Bus, au *audit.Service, cfg Config) *Service {
	if cfg.Location == nil {
		cfg.Location = time.FixedZone("CST", 8*3600)
	}
	if cfg.QueueTimeout <= 0 {
		cfg.QueueTimeout = 2 * time.Hour
	}
	if cfg.Grace <= 0 {
		cfg.Grace = 60 * time.Second
	}
	if cfg.AppiumPorts[0] == 0 {
		cfg.AppiumPorts = [2]int{4723, 4823}
	}
	s := &Service{db: db, dev: dev, leases: leases, lib: lib, arts: arts, reports: rb, bus: bus, audit: au, cfg: cfg,
		cron: cron.New(cron.WithLocation(cfg.Location)), cronIDs: map[int64]cron.EntryID{}, workers: map[int64]*worker{},
		ports: map[int]bool{}, kick: make(chan struct{}, 1), HTTPClient: cfg.HTTPClient, CallbackBackoff: time.Second}
	if s.HTTPClient == nil {
		s.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	// 自动化租约被释放（设备掉线超过宽限期 / 强制释放）：执行中的任务项标「设备掉线」（REQ-003）
	leases.OnRelease(func(l *lease.Lease, reason string) {
		if l.Purpose != lease.PurposeJob || reason == lease.ReasonDone {
			return
		}
		s.mu.Lock()
		w := s.workers[l.RefID]
		s.mu.Unlock()
		if w != nil {
			msg := "设备掉线"
			if reason != lease.ReasonOffline {
				msg = lease.ReasonText(reason)
			}
			w.stop(msg)
		}
	})
	s.loadCron()
	return s
}

// Run 调度循环 + cron。
func (s *Service) Run(ctx context.Context) {
	s.recover()
	s.cron.Start()
	defer s.cron.Stop()
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
		s.Dispatch()
	}
}

// recover 进程重启：上次没跑完的任务项标失败（还有重试次数的重新排队），汇总 Run。
// 自动化 / 群控 / 批量的孤儿租约由 api.Server.Start 在调度启动前统一释放（REQ-003）。
func (s *Service) recover() {
	now := store.Now()
	type it struct {
		id, runID, pinned int64
		slot, attempt     int
	}
	var items []it
	rows, _ := s.db.Query(`SELECT id,run_id,pinned_device_id,slot,attempt FROM run_items WHERE status=?`, ItemRunning)
	if rows != nil {
		for rows.Next() {
			var x it
			if rows.Scan(&x.id, &x.runID, &x.pinned, &x.slot, &x.attempt) == nil {
				items = append(items, x)
			}
		}
		rows.Close()
	}
	runs := map[int64]bool{}
	for _, x := range items {
		_, _ = s.db.Exec(`UPDATE run_items SET status=?, message='平台重启，任务被中断', finished_at=? WHERE id=?`, ItemFail, now, x.id)
		runs[x.runID] = true
		var retries int
		var st string
		_ = s.db.QueryRow(`SELECT j.retries, r.status FROM runs r JOIN jobs j ON j.id=r.job_id WHERE r.id=?`, x.runID).Scan(&retries, &st)
		if x.attempt <= retries && st == RunRunning {
			s.requeue(x.runID, x.slot, x.pinned, x.attempt+1)
		}
	}
	for id := range runs {
		s.maybeFinish(id)
	}
	// 带 apkUrl、重启前还在下载的 Run：重新下载（下载协程随进程没了）（REQ-016）
	type dl struct {
		id  int64
		url string
	}
	var dls []dl
	if rows, err := s.db.Query(`SELECT id, apk_url FROM runs WHERE status=? AND apk_url!=''`, RunQueued); err == nil {
		for rows.Next() {
			var x dl
			if rows.Scan(&x.id, &x.url) == nil {
				dls = append(dls, x)
			}
		}
		rows.Close()
	}
	for _, x := range dls {
		slog.Info("平台重启，重新下载 APK", "run", x.id)
		s.wg.Add(1)
		go func(x dl) {
			defer s.wg.Done()
			s.downloadApk(x.id, x.url)
		}(x)
	}
}

// Shutdown Hub 退出：不再派发新任务，停掉所有正在跑的脚本 / Appium（整个进程组），等它们收尾（REQ-015）。
func (s *Service) Shutdown(timeout time.Duration) {
	s.closing.Store(true)
	s.mu.Lock()
	ws := make([]*worker, 0, len(s.workers))
	for _, w := range s.workers {
		ws = append(ws, w)
	}
	s.mu.Unlock()
	for _, w := range ws {
		w.stop("平台停止，任务被中断")
	}
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
		slog.Warn("等待自动化任务退出超时")
	}
}

// Kick 立即调度一次。
func (s *Service) Kick() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

type queuedItem struct {
	id, runID, pinned int64
	slot, attempt     int
	queuedAt          time.Time
}

// Dispatch 按优先级高、提交早的先跑；同一个任务上一次没跑完时后面的排队（REQ-015）。
func (s *Service) Dispatch() {
	s.dmu.Lock()
	defer s.dmu.Unlock()
	if s.closing.Load() {
		return
	}
	rows, err := s.db.Query(`SELECT id,job_id,apk_url,trigger FROM runs WHERE status IN ('queued','running') ORDER BY priority DESC, queued_at ASC, id ASC`)
	if err != nil {
		return
	}
	type rr struct {
		id, jobID       int64
		apkURL, trigger string
	}
	var runs []rr
	for rows.Next() {
		var r rr
		if rows.Scan(&r.id, &r.jobID, &r.apkURL, &r.trigger) == nil {
			runs = append(runs, r)
		}
	}
	rows.Close()
	first := map[int64]int64{} // jobID → 最早未结束的 runID
	for _, r := range runs {
		if f, ok := first[r.jobID]; !ok || r.id < f {
			first[r.jobID] = r.id
		}
	}
	for _, r := range runs {
		if r.apkURL != "" {
			continue // 还在下载 APK
		}
		// 只有 cron 触发的要等同一任务上一次跑完（「上一次还没跑完时，这次排队不并发」）；
		// 手动 / CI 触发互不阻塞，避免一个卡住的 Run 堵死后面所有触发
		if r.trigger == "cron" && first[r.jobID] != r.id {
			// 还没轮到：排队超时从「可以调度」时才开始算，等待期间不断刷新 queued_at
			_, _ = s.db.Exec(`UPDATE run_items SET queued_at=? WHERE run_id=? AND status=?`, store.Now(), r.id, ItemQueued)
			continue
		}
		j, err := s.GetJob(r.jobID)
		if err != nil {
			continue
		}
		s.dispatchRun(r.id, j)
	}
}

func (s *Service) dispatchRun(runID int64, j *Job) {
	rows, err := s.db.Query(`SELECT i.id,i.slot,i.pinned_device_id,i.attempt,COALESCE(i.queued_at,r.queued_at) FROM run_items i JOIN runs r ON r.id=i.run_id WHERE i.run_id=? AND i.status=? ORDER BY i.slot, i.attempt`, runID, ItemQueued)
	if err != nil {
		return
	}
	var items []queuedItem
	for rows.Next() {
		var q queuedItem
		var qa string
		q.runID = runID
		if rows.Scan(&q.id, &q.slot, &q.pinned, &q.attempt, &qa) == nil {
			q.queuedAt = store.P(qa)
			items = append(items, q)
		}
	}
	rows.Close()
	blocked := false
	defer func() {
		if blocked {
			s.maybeFinish(runID)
		}
	}()
	if len(items) == 0 {
		return
	}
	// 这个 Run 已经在用的设备（同一 Run 不在一台设备上并行两个槽位）
	used := map[int64]bool{}
	ur, _ := s.db.Query(`SELECT device_id FROM run_items WHERE run_id=? AND status=?`, runID, ItemRunning)
	if ur != nil {
		for ur.Next() {
			var d int64
			if ur.Scan(&d) == nil {
				used[d] = true
			}
		}
		ur.Close()
	}
	now := time.Now()
	for _, it := range items {
		var candidates []int64
		if !it.queuedAt.IsZero() && now.Sub(it.queuedAt) > s.cfg.QueueTimeout {
			s.finishItem(it.id, ItemBlocked, fmt.Sprintf("排队超过 %s 仍拿不到设备（设备离线或一直被占用）", s.cfg.QueueTimeout), nil)
			blocked = true
			continue
		}
		if it.pinned > 0 {
			d, err := s.dev.Get(it.pinned)
			if err != nil {
				s.finishItem(it.id, ItemBlocked, "设备不存在", nil)
				blocked = true
				continue
			}
			if d.Maintenance {
				s.finishItem(it.id, ItemBlocked, "设备维护中，不参加任务", nil)
				blocked = true
				continue
			}
			// 指定设备离线 / 待授权 / 故障超过宽限期：不再等，标 blocked（REQ-015）
			if conn, since := s.dev.ConnState(d.ID); conn != device.ConnOnline && !since.IsZero() && now.Sub(since) > s.cfg.Grace {
				s.finishItem(it.id, ItemBlocked, "设备"+device.StatusText[d.Status]+"，已跳过", nil)
				blocked = true
				continue
			}
			if d.Status == device.StatusIdle && !used[d.ID] {
				candidates = []int64{d.ID}
			}
		} else {
			for _, d := range s.matching(j.Match, true) {
				if !used[d.ID] {
					candidates = append(candidates, d.ID)
				}
			}
		}
		for _, did := range candidates {
			p := &auth.Principal{Type: "system", Name: "自动化:" + j.Name, Role: auth.RoleAdmin}
			res, err := s.leases.Acquire(p, []int64{did}, lease.AcquireOpts{Purpose: lease.PurposeJob, TTL: time.Duration(j.TimeoutSec)*time.Second + 10*time.Minute, RefID: it.id})
			if err != nil || len(res.Granted) == 0 {
				continue
			}
			used[did] = true
			s.startItem(it, j, did, res.Granted[0].ID)
			break
		}
	}
}

func (s *Service) startItem(it queuedItem, j *Job, deviceID, leaseID int64) {
	now := store.Now()
	// 只启动仍在排队、且所属 Run 没被取消的项（Cancel 也持有 dmu，这里再兜底一次）
	res, _ := s.db.Exec(`UPDATE run_items SET status=?, device_id=?, started_at=? WHERE id=? AND status=? AND run_id IN (SELECT id FROM runs WHERE status IN ('queued','running'))`, ItemRunning, deviceID, now, it.id, ItemQueued)
	if n, _ := res.RowsAffected(); n == 0 {
		s.leases.ReleaseSystem(leaseID, lease.ReasonDone)
		return
	}
	_, _ = s.db.Exec(`UPDATE runs SET status=?, started_at=COALESCE(started_at, ?), message='' WHERE id=? AND status IN ('queued','running')`, RunRunning, now, it.runID)
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(j.TimeoutSec)*time.Second)
	w := &worker{itemID: it.id, runID: it.runID, leaseID: leaseID, cancel: cancel}
	s.mu.Lock()
	s.workers[it.id] = w
	s.mu.Unlock()
	s.bus.Publish("run.progress", map[string]any{"runId": it.runID, "itemId": it.id, "deviceId": deviceID, "status": ItemRunning})
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer cancel()
		s.execItem(ctx, w, it, j, deviceID)
	}()
}

// Wait 测试用：等所有执行结束。
func (s *Service) Wait() { s.wg.Wait() }

func (s *Service) allocPort() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	for p := s.cfg.AppiumPorts[0]; p <= s.cfg.AppiumPorts[1]; p += 2 {
		if s.ports[p] {
			continue
		}
		l, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", p))
		if err != nil {
			continue
		}
		l.Close()
		s.ports[p] = true
		return p
	}
	return 0
}

func (s *Service) freePort(p int) {
	s.mu.Lock()
	delete(s.ports, p)
	s.mu.Unlock()
}

type itemResult struct {
	status, msg                         string
	junit                               *JUnitResult
	target                              *device.Target
	dir, artDir, stdout, stderr, logcat string
}

// execItem 在一台设备上执行：装包 → 起 Appium → 跑脚本（env 白名单）→ 采集 logcat / stdout / 截图 / JUnit（REQ-015）。
// 收尾顺序：进程全部停掉 → 失败截图（取消 / 掉线不截）→ 释放租约 → RunItem 定状态 → 存证据 → 重试 / 汇总，
// 保证取消时 10 秒内释放租约、状态变成 cancel。
func (s *Service) execItem(ctx context.Context, w *worker, it queuedItem, j *Job, deviceID int64) {
	res := &itemResult{status: ItemFail}
	func() {
		defer func() {
			if r := recover(); r != nil {
				res.status, res.msg = ItemFail, fmt.Sprintf("内部错误：%v", r)
			}
		}()
		s.runItem(ctx, it, j, deviceID, res)
	}()
	w.mu.Lock()
	reason := w.reason
	w.mu.Unlock()
	status, msg := res.status, res.msg
	switch {
	case reason == "canceled":
		status, msg = ItemCancel, "已取消"
	case reason != "":
		status, msg = ItemFail, reason
	case ctx.Err() == context.DeadlineExceeded && status != ItemPass:
		status, msg = ItemFail, fmt.Sprintf("超时（%d 秒）", j.TimeoutSec)
	}
	// 失败截图要在还持有租约时截；取消、掉线、平台停止都不截
	if status == ItemFail && reason == "" && res.target != nil {
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		png, err := res.target.Client.ExecOut(sctx, res.target.AdbSerial, "screencap -p")
		cancel()
		if err == nil && len(png) > 8 {
			_, _ = s.arts.Save("run_item", it.id, deviceID, report.KindScreenshot, "failure.png", bytes.NewReader(png))
		}
	}
	s.mu.Lock()
	delete(s.workers, it.id)
	s.mu.Unlock()
	s.leases.ReleaseSystem(w.leaseID, lease.ReasonDone)
	s.finishItem(it.id, status, msg, res.junit)
	if res.dir != "" {
		s.collect(it.id, deviceID, res)
	}
	var runSt string
	_ = s.db.QueryRow(`SELECT status FROM runs WHERE id=?`, it.runID).Scan(&runSt)
	if status == ItemFail && it.attempt <= j.Retries && runSt == RunRunning && !s.closing.Load() {
		// 自动重试：同一台或另一台匹配设备（REQ-015）
		s.requeue(it.runID, it.slot, it.pinned, it.attempt+1)
		s.Kick()
	} else {
		s.maybeFinish(it.runID)
		s.Kick()
	}
}

func (s *Service) requeue(runID int64, slot int, pinned int64, attempt int) {
	_, _ = s.db.Exec(`INSERT INTO run_items(run_id,slot,pinned_device_id,attempt,status,queued_at) VALUES(?,?,?,?,?,?)`, runID, slot, pinned, attempt, ItemQueued, store.Now())
}

// jobEnv 脚本环境变量白名单 + 配置里额外放行的。
func jobEnv(extra []string) []string {
	allow := map[string]bool{}
	for _, k := range []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "LANG", "LC_ALL", "LC_CTYPE", "TMPDIR", "TZ", "TERM",
		"ANDROID_HOME", "ANDROID_SDK_ROOT", "JAVA_HOME", "NODE_PATH", "NVM_DIR", "PYTHONPATH", "VIRTUAL_ENV", "GOPATH", "GOROOT",
		"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"} {
		allow[k] = true
	}
	for _, k := range extra {
		if k = strings.TrimSpace(k); k != "" && !strings.HasPrefix(k, "DC_") {
			allow[k] = true
		}
	}
	var out []string
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if allow[k] {
			out = append(out, kv)
		}
	}
	return out
}

func (s *Service) runItem(ctx context.Context, it queuedItem, j *Job, deviceID int64, res *itemResult) {
	t, err := s.dev.Target(deviceID)
	if err != nil {
		res.msg = errs.As(err).Msg
		return
	}
	res.target = t
	dir := filepath.Join(s.cfg.DataDir, "runs", fmt.Sprint(it.runID), fmt.Sprintf("%d-a%d", it.id, it.attempt))
	artDir := filepath.Join(dir, "artifacts")
	_ = os.MkdirAll(artDir, 0o755)
	stdoutPath := filepath.Join(dir, "stdout.txt")
	stderrPath := filepath.Join(dir, "stderr.txt")
	logcatPath := filepath.Join(dir, "logcat.txt")
	stdout, _ := os.Create(stdoutPath)
	stderr, _ := os.Create(stderrPath)
	note := func(format string, a ...any) {
		fmt.Fprintf(stdout, "[device-cloud] "+format+"\n", a...)
	}
	res.dir, res.artDir, res.stdout, res.stderr, res.logcat = dir, artDir, stdoutPath, stderrPath, logcatPath
	defer func() {
		stdout.Close()
		stderr.Close()
	}()
	note("run=%d item=%d attempt=%d device=%s(%s)", it.runID, it.id, it.attempt, t.Model, t.AdbSerial)

	// logcat 全程采集
	lctx, lcancel := context.WithCancel(context.Background())
	defer lcancel()
	_, _, _ = t.Client.Shell(ctx, t.AdbSerial, "logcat -c")
	if lf, err := os.Create(logcatPath); err == nil {
		lc := t.Client.Command(lctx, t.AdbSerial, "logcat", "-v", "threadtime")
		lc.Stdout = lf
		if lc.Start() == nil {
			go func() { _ = lc.Wait(); lf.Close() }()
		} else {
			lf.Close()
		}
	}

	// 装包
	var runApk int64
	_ = s.db.QueryRow(`SELECT apk_id FROM runs WHERE id=?`, it.runID).Scan(&runApk)
	if runApk > 0 {
		a, err := s.lib.Get(runApk)
		if err != nil {
			res.msg = "APK 不存在"
			return
		}
		note("install %s %s", a.Package, a.VersionName)
		ictx, icancel := context.WithTimeout(ctx, 10*time.Minute)
		out, err := t.Client.Install(ictx, t.AdbSerial, a.Path, true)
		icancel()
		fmt.Fprintln(stdout, strings.TrimSpace(out))
		if err != nil {
			res.msg = "安装 APK 失败：" + err.Error()
			return
		}
	}

	// 工作目录
	workdir := j.Workdir
	if j.RepoURL != "" {
		workdir = filepath.Join(dir, "src")
		note("git clone %s (%s)", j.RepoURL, j.Branch)
		gc := exec.CommandContext(ctx, "git", "clone", "--depth", "1", "-b", j.Branch, j.RepoURL, workdir)
		gc.Stdout, gc.Stderr = stdout, stderr
		if err := gc.Run(); err != nil {
			res.msg = "拉取代码失败：" + err.Error()
			return
		}
	}
	if workdir == "" {
		workdir = dir
	}

	// Appium（每台设备一个，uiautomator2）
	appiumURL := ""
	if path, err := exec.LookPath(s.cfg.AppiumPath); err == nil {
		if port := s.allocPort(); port > 0 {
			defer s.freePort(port)
			alog, _ := os.Create(filepath.Join(dir, "appium.log"))
			actx, acancel := context.WithCancel(context.Background())
			ac := exec.CommandContext(actx, path, "--port", fmt.Sprint(port), "--log-no-colors", "--default-capabilities",
				fmt.Sprintf(`{"appium:udid":%q,"appium:automationName":"UiAutomator2","platformName":"Android","appium:systemPort":%d}`, t.AdbSerial, port+1000))
			ac.Stdout, ac.Stderr = alog, alog
			ac.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
			if err := ac.Start(); err == nil {
				defer func() {
					if ac.Process != nil {
						_ = syscall.Kill(-ac.Process.Pid, syscall.SIGKILL)
					}
					acancel()
					_ = ac.Wait()
					if alog != nil {
						alog.Close()
					}
				}()
				url := fmt.Sprintf("http://127.0.0.1:%d", port)
				if waitHTTP(ctx, url+"/status", 60*time.Second) {
					appiumURL = url
					note("appium ready %s", url)
				} else {
					note("appium 启动超时，继续执行脚本（DC_APPIUM_URL 为空）")
				}
			} else {
				acancel()
				note("appium 启动失败：%v", err)
			}
		}
	} else {
		note("本机没装 appium（%s），DC_APPIUM_URL 为空", s.cfg.AppiumPath)
	}

	var params map[string]string
	var paramsJSON string
	_ = s.db.QueryRow(`SELECT params FROM runs WHERE id=?`, it.runID).Scan(&paramsJSON)
	store.FromJSON(paramsJSON, &params)
	cmd := exec.Command("/bin/sh", "-c", j.Command)
	cmd.Dir = workdir
	// 只给脚本白名单环境变量：Hub 的 DC_JWT_SECRET / DC_ADMIN_PASSWORD / DC_PROVIDER_TOKEN 等不能泄露（REQ-015）
	cmd.Env = append(jobEnv(s.cfg.EnvPassthrough),
		"DC_APPIUM_URL="+appiumURL,
		"DC_UDID="+t.AdbSerial,
		"DC_PARAMS="+paramsJSON,
		"DC_ARTIFACT_DIR="+artDir,
		fmt.Sprintf("DC_DEVICE_ID=%d", deviceID),
		fmt.Sprintf("DC_RUN_ID=%d", it.runID),
		"ANDROID_SERIAL="+t.AdbSerial,
	)
	for k, v := range params {
		cmd.Env = append(cmd.Env, "DC_PARAM_"+strings.ToUpper(k)+"="+v)
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	note("exec: %s (cwd=%s)", j.Command, workdir)
	if err := cmd.Start(); err != nil {
		res.msg = "启动脚本失败：" + err.Error()
		return
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var werr error
	select {
	case werr = <-done:
	case <-ctx.Done():
		// 取消 / 超时 / 掉线：先 TERM 整个进程组，3 秒后 KILL（10 秒内停掉，REQ-015）
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		select {
		case werr = <-done:
		case <-time.After(3 * time.Second):
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			werr = <-done
		}
	}
	code := 0
	if werr != nil {
		code = -1
		if ee, ok := werr.(*exec.ExitError); ok {
			code = ee.ExitCode()
		}
	}
	_, _ = s.db.Exec(`UPDATE run_items SET exit_code=? WHERE id=?`, code, it.id)
	res.junit = ParseJUnitDir(artDir)
	if ctx.Err() != nil {
		return // 外层按原因定状态
	}
	if code == 0 {
		res.status = ItemPass
	} else {
		res.status, res.msg = ItemFail, fmt.Sprintf("脚本退出码 %d", code)
	}
}

func waitHTTP(ctx context.Context, url string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	c := &http.Client{Timeout: 2 * time.Second}
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return false
		}
		if resp, err := c.Get(url); err == nil {
			resp.Body.Close()
			if resp.StatusCode == 200 {
				return true
			}
		}
		time.Sleep(500 * time.Millisecond)
	}
	return false
}

// collect 把 stdout / stderr / logcat / JUnit / 脚本产物存进证据库（REQ-015/017）。不再访问设备。
func (s *Service) collect(itemID, deviceID int64, res *itemResult) {
	time.Sleep(100 * time.Millisecond) // 等 logcat 进程退出后刷盘
	save := func(kind, name, path string) {
		if st, err := os.Stat(path); err == nil && st.Size() > 0 {
			_, _ = s.arts.SaveFile("run_item", itemID, deviceID, kind, name, path)
		}
	}
	save(report.KindStdout, "stdout.txt", res.stdout)
	save(report.KindStdout, "stderr.txt", res.stderr)
	save(report.KindLogcat, "logcat.txt", res.logcat)
	_ = filepath.Walk(res.artDir, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		name := info.Name()
		switch strings.ToLower(filepath.Ext(name)) {
		case ".xml":
			if isJUnit(p) {
				save(report.KindJUnit, name, p)
			}
		case ".png", ".jpg", ".jpeg":
			save(report.KindScreenshot, name, p)
		case ".mp4":
			save(report.KindVideo, name, p)
		case ".log", ".txt":
			save(report.KindStdout, name, p)
		}
		return nil
	})
	_ = os.RemoveAll(res.dir)
}

func (s *Service) finishItem(id int64, status, msg string, j *JUnitResult) {
	now := store.Now()
	var failedAt any
	if status == ItemFail {
		failedAt = now
	}
	total, failed, skipped := 0, 0, 0
	if j != nil {
		total, failed, skipped = j.Tests, j.Failures+j.Errors, j.Skipped
	}
	_, _ = s.db.Exec(`UPDATE run_items SET status=?, message=?, finished_at=?, failed_at=COALESCE(?, failed_at), cases_total=?, cases_failed=?, cases_skipped=? WHERE id=?`,
		status, msg, now, failedAt, total, failed, skipped, id)
	var runID, deviceID int64
	_ = s.db.QueryRow(`SELECT run_id, device_id FROM run_items WHERE id=?`, id).Scan(&runID, &deviceID)
	s.bus.Publish("run.progress", map[string]any{"runId": runID, "itemId": id, "deviceId": deviceID, "status": status, "message": msg})
}

// maybeFinish 所有槽位的最后一次尝试都结束时汇总 Run 状态。
func (s *Service) maybeFinish(runID int64) {
	var open int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM run_items WHERE run_id=? AND status IN ('queued','running')`, runID).Scan(&open)
	if open > 0 {
		return
	}
	var st string
	_ = s.db.QueryRow(`SELECT status FROM runs WHERE id=?`, runID).Scan(&st)
	if st != RunQueued && st != RunRunning {
		return
	}
	c := s.counts(runID)
	final := RunPassed
	total := 0
	for k, n := range c {
		total += n
		if k != ItemPass {
			final = RunFailed
		}
	}
	if total == 0 {
		final = RunFailed
	}
	res, _ := s.db.Exec(`UPDATE runs SET status=?, finished_at=? WHERE id=? AND status IN ('queued','running')`, final, store.Now(), runID)
	if n, _ := res.RowsAffected(); n > 0 {
		s.finishRun(runID)
	}
}

// finishRun Run 结束：推事件、回调 CI。
func (s *Service) finishRun(runID int64) {
	r, err := s.GetRun(runID)
	if err != nil {
		return
	}
	s.bus.Publish("run.progress", map[string]any{"runId": runID, "status": r.Status, "finished": true})
	var cb string
	_ = s.db.QueryRow(`SELECT callback_url FROM runs WHERE id=?`, runID).Scan(&cb)
	if cb != "" {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.callback(runID, cb)
		}()
	}
}

// callback Run 结束后 POST 结果，失败重试 3 次指数退避（REQ-016）。
func (s *Service) callback(runID int64, url string) {
	rep, err := s.reports.Run(runID)
	if err != nil {
		return
	}
	var jobKey string
	_ = s.db.QueryRow(`SELECT j.key FROM runs r JOIN jobs j ON j.id=r.job_id WHERE r.id=?`, runID).Scan(&jobKey)
	body, _ := json.Marshal(map[string]any{
		"runId": rep.ID, "jobId": rep.JobID, "jobKey": jobKey, "status": rep.Status, "buildNo": rep.BuildNo, "trigger": rep.Trigger,
		"startedAt": rep.StartedAt, "finishedAt": rep.FinishedAt, "metrics": rep.Metrics, "message": rep.Message,
		"reportUrl": s.ReportURL(runID), "items": rep.Items,
	})
	backoff := s.CallbackBackoff
	for attempt := 0; attempt <= 3; attempt++ {
		if attempt > 0 {
			time.Sleep(backoff)
			backoff *= 2
		}
		resp, err := s.HTTPClient.Post(url, "application/json", bytes.NewReader(body))
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode < 300 {
				s.audit.Log(nil, "", "run.callback", 0, fmt.Sprintf("runId=%d url=%s", runID, url), "ok")
				return
			}
			err = fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		slog.Warn("CI 回调失败", "run", runID, "attempt", attempt+1, "err", err)
		if errors.Is(err, netguard.ErrBlocked) {
			break // 地址被拦，重试也没用
		}
	}
	s.audit.Log(nil, "", "run.callback", 0, fmt.Sprintf("runId=%d url=%s", runID, url), "失败（已重试 3 次）")
}

// ReportURL 报告地址。
func (s *Service) ReportURL(runID int64) string {
	return strings.TrimRight(s.cfg.PublicURL, "/") + fmt.Sprintf("/api/v1/runs/%d", runID)
}

// Cancel 取消 Run：10 秒内停掉所有进程、释放租约（REQ-015）。
func (s *Service) Cancel(runID int64) (*RunSummary, error) {
	r, err := s.GetRun(runID)
	if err != nil {
		return nil, err
	}
	if r.Status != RunQueued && r.Status != RunRunning {
		return r, nil
	}
	now := store.Now()
	// 拿调度锁：和 Dispatch / startItem 互斥，避免被取消的 Run 里又启动脚本
	s.dmu.Lock()
	// 先把 Run 标成已取消，避免任务项结束时被汇总成 failed
	res, _ := s.db.Exec(`UPDATE runs SET status=?, message='已取消' WHERE id=? AND status IN ('queued','running')`, RunCanceled, runID)
	if n, _ := res.RowsAffected(); n == 0 {
		s.dmu.Unlock()
		return s.GetRun(runID)
	}
	_, _ = s.db.Exec(`UPDATE run_items SET status=?, message='已取消', finished_at=? WHERE run_id=? AND status=?`, ItemCancel, now, runID, ItemQueued)
	s.mu.Lock()
	var ws []*worker
	for _, w := range s.workers {
		if w.runID == runID {
			ws = append(ws, w)
		}
	}
	s.mu.Unlock()
	s.dmu.Unlock()
	for _, w := range ws {
		w.stop("canceled")
	}
	deadline := time.Now().Add(9 * time.Second)
	for time.Now().Before(deadline) {
		var n int
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM run_items WHERE run_id=? AND status=?`, runID, ItemRunning).Scan(&n)
		if n == 0 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	_, _ = s.db.Exec(`UPDATE runs SET finished_at=? WHERE id=?`, store.Now(), runID)
	s.finishRun(runID)
	return s.GetRun(runID)
}

// RecoverForTest 测试用：模拟进程重启后的恢复。
func (s *Service) RecoverForTest() { s.recover() }
