package api

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/adb"
	"github.com/VcStrong/device-cloud/internal/apk"
	"github.com/VcStrong/device-cloud/internal/audit"
	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/config"
	"github.com/VcStrong/device-cloud/internal/device"
	"github.com/VcStrong/device-cloud/internal/devops"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/events"
	"github.com/VcStrong/device-cloud/internal/groupctl"
	"github.com/VcStrong/device-cloud/internal/lease"
	"github.com/VcStrong/device-cloud/internal/kb"
	"github.com/VcStrong/device-cloud/internal/writeback"
	"github.com/VcStrong/device-cloud/internal/wireless"
	"github.com/VcStrong/device-cloud/internal/netguard"
	"github.com/VcStrong/device-cloud/internal/provider"
	"github.com/VcStrong/device-cloud/internal/report"
	"github.com/VcStrong/device-cloud/internal/scheduler"
	"github.com/VcStrong/device-cloud/internal/store"
	"github.com/VcStrong/device-cloud/internal/stream"
)

// Server 汇总所有服务。
type Server struct {
	Cfg       *config.Config
	DB        *store.DB
	Bus       *events.Bus
	Auth      *auth.Service
	Audit     *audit.Service
	Devices   *device.Service
	Leases    *lease.Service
	Hub       *provider.Hub
	Arts      *report.Artifacts
	Reports   *report.Builder
	Stream    *stream.Manager
	Ops       *devops.Service
	Apks      *apk.Library
	Batch     *apk.BatchService
	Group     *groupctl.Service
	Scheduler *scheduler.Service
	ADB       adb.Client
	KB        *kb.Service       // M4 KB 适配层
	Writeback *writeback.Service // M4 报告回写
	Wireless  *wireless.Service  // 无线连接 / 扫码注册（REQ-028）

	mux     *http.ServeMux
	trusted []*net.IPNet
}

// New 按配置组装全部服务（Hub + 可选内置 Provider 由 cmd/hub 启动）。
func New(cfg *config.Config, db *store.DB, adbc adb.Client) (*Server, error) {
	s := &Server{Cfg: cfg, DB: db, Bus: events.NewBus(), ADB: adbc, trusted: ParseCIDRs(cfg.TrustedProxies)}
	var err error
	s.Audit = audit.New(db, cfg.AuditRetention.Duration)
	if s.Auth, err = auth.New(db, cfg.JWTSecret, cfg.TokenTTL.Duration); err != nil {
		return nil, err
	}
	if cfg.ProviderToken == "" {
		t, ok := db.Setting("provider_token")
		if !ok {
			t = auth.RandomHex(24)
			_ = db.SetSetting("provider_token", t)
		}
		cfg.ProviderToken = t
	}
	s.Devices = device.New(db, s.Bus, s.Audit, cfg.MaxDevices)
	s.Leases = lease.New(db, s.Devices, s.Bus, s.Audit, lease.Config{DefaultTTL: cfg.LeaseTTL.Duration, MaxTTL: cfg.LeaseMaxTTL.Duration, Grace: cfg.LeaseGrace.Duration})
	s.Hub = provider.NewHub(db, s.Devices, s.Bus, s.Audit, cfg.ProviderToken)
	s.Arts = report.NewArtifacts(db, cfg.Path("artifacts"), cfg.ArtifactRetention.Duration)
	s.Reports = report.NewBuilder(db, s.Arts)
	s.Stream = stream.NewManager(s.Devices, s.Leases, s.Arts, s.Bus, cfg.ScrcpyPath, cfg.MaxLiveStreams, cfg.RecordMax.Duration)
	s.Ops = devops.New(db, s.Devices, cfg.ShellTimeout.Duration, cfg.Path("tmp"))
	s.Apks = apk.NewLibrary(db, cfg.Path("apks"), cfg.APKMaxBytes, cfg.APKKeep)
	s.Apks.HTTPClient = netguard.Client(cfg.OutboundAllowPrivate, 20*time.Minute)
	s.Batch = apk.NewBatch(db, s.Apks, s.Devices, s.Leases, s.Ops, s.Bus, s.Audit)
	s.Group = groupctl.New(db, s.Devices, s.Leases, s.Arts, s.Apks, s.Ops, s.Bus, s.Audit)
	s.Group.Text = s.Stream.InjectText
	s.Scheduler = scheduler.New(db, s.Devices, s.Leases, s.Apks, s.Arts, s.Reports, s.Bus, s.Audit, scheduler.Config{
		DataDir: cfg.DataDir, AppiumPath: cfg.AppiumPath, AppiumPorts: cfg.AppiumPorts, Location: cfg.Location(), PublicURL: cfg.PublicURL,
		EnvPassthrough: cfg.JobEnvPassthrough, QueueTimeout: cfg.RunQueueTimeout.Duration, Grace: cfg.LeaseGrace.Duration,
		HTTPClient: netguard.Client(cfg.OutboundAllowPrivate, 10*time.Second),
	})
	s.KB = kb.New(db, cfg.KBMCPURL, cfg.KBMCPToken)
	s.Writeback = writeback.New(db, cfg.OutboundAllowPrivate, cfg.ZentaoURL, cfg.JenkinsURL)
	s.Wireless = wireless.New(db, adbc, s.Bus, cfg.PublicBaseURL(), cfg.WirelessAgentURL, cfg.WirelessAgentAPK)
	if err := s.Auth.EnsureAdmin(cfg.AdminUser, cfg.AdminPassword); err != nil {
		return nil, fmt.Errorf("初始化管理员失败：%w", err)
	}
	s.routes()
	return s, nil
}

// Start 后台循环：租约 / 预约扫描、调度、性能采集、证据 / 审计清理。
func (s *Server) Start(ctx context.Context) {
	s.recoverAfterRestart()
	go s.Leases.Run(ctx)
	go s.Scheduler.Run(ctx)
	go s.Ops.RunPerf(ctx)
	go s.Wireless.ReconnectLoop(ctx, s.Cfg.WirelessReconnect.Duration)
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for {
			s.Arts.Cleanup()
			_, _ = s.Audit.Cleanup()
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// recoverAfterRestart 进程重启：自动化 / 群控 / 批量的租约和会话都没有主人了，统一收尾（REQ-003）。
// 人工租约保留，走 60 秒宽限期（Provider 重连后设备回来租约还在）。
func (s *Server) recoverAfterRestart() {
	if n := s.Leases.ReleaseOrphans("hub_restart"); n > 0 {
		slog.Info("平台重启，释放孤儿租约", "count", n)
	}
	now := store.Now()
	_, _ = s.DB.Exec(`UPDATE group_sessions SET status='ended', ended_at=? WHERE status='active'`, now)
	_, _ = s.DB.Exec(`UPDATE group_executions SET status='canceled', finished_at=? WHERE status='running'`, now)
	_, _ = s.DB.Exec(`UPDATE batch_op_items SET status='failed', message='平台重启，已中断', updated_at=? WHERE status IN ('queued','installing') AND batch_id IN (SELECT id FROM batch_ops WHERE status='running')`, now)
	_, _ = s.DB.Exec(`UPDATE batch_ops SET status='done', finished_at=? WHERE status='running'`, now)
}

// Shutdown 退出前停掉自动化子进程（Appium / 脚本），避免变成孤儿进程。
func (s *Server) Shutdown(timeout time.Duration) {
	s.Scheduler.Shutdown(timeout)
}

func (s *Server) Handler() http.Handler { return s.recoverMW(s.cors(s.mux)) }

// --- 中间件 ---

type opts struct {
	public bool
	admin  bool
	perm   string // 权限点（RBAC，REQ-021）；非空时校验，admin 恒定通过
	audit  string // 非空时自动记审计
}

// Ctx 一次请求。
type Ctx struct {
	W      http.ResponseWriter
	R      *http.Request
	P      *auth.Principal
	IP     string
	Status int // 成功时的 HTTP 状态，默认 200
	// 审计补充信息
	DeviceID    int64
	AuditParams string
	AuditAction string
	written     bool
}

type handler func(c *Ctx) (any, error)

func (s *Server) handle(pattern string, o opts, h handler) {
	s.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		c := &Ctx{W: w, R: r, IP: clientIP(r, s.trusted), Status: http.StatusOK}
		if !o.public {
			p, err := s.Auth.Authenticate(bearer(r))
			if err != nil {
				writeErr(w, err)
				return
			}
			c.P = p
			r = r.WithContext(auth.With(r.Context(), p))
			c.R = r
			if o.admin && !p.IsAdmin() {
				s.denied(c, w, r, o.audit, "需要管理员权限")
				return
			}
			if o.perm != "" && !p.IsAdmin() && !auth.Can(p.Role, o.perm) {
				s.denied(c, w, r, o.audit, "没有权限："+o.perm)
				return
			}
		}
		data, err := h(c)
		action := o.audit
		if c.AuditAction != "" {
			action = c.AuditAction
		}
		if action != "" {
			result := "ok"
			if err != nil {
				e := errs.As(err)
				result = fmt.Sprintf("%d %s", e.Code, e.Msg)
			}
			s.Audit.Log(c.P, c.IP, action, c.DeviceID, c.AuditParams, result)
		}
		if c.written {
			return
		}
		if err != nil {
			writeErr(w, err)
			return
		}
		writeOK(w, c.Status, data)
	})
}

func (s *Server) denied(c *Ctx, w http.ResponseWriter, r *http.Request, auditAction, msg string) {
	if auditAction == "" {
		auditAction = r.Method + " " + r.URL.Path
	}
	s.Audit.Log(c.P, c.IP, "denied:"+auditAction, 0, r.Method+" "+r.URL.Path, "403 "+msg)
	writeErr(w, errs.Forbidden("%s", msg))
}

func bearer(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if v, ok := strings.CutPrefix(h, "Bearer "); ok {
		return strings.TrimSpace(v)
	}
	if v, ok := strings.CutPrefix(h, "bearer "); ok {
		return strings.TrimSpace(v)
	}
	return ""
}

func (s *Server) recoverMW(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if v := recover(); v != nil {
				if v == http.ErrAbortHandler {
					panic(v)
				}
				slog.Error("panic", "path", r.URL.Path, "err", v, "stack", string(debug.Stack()))
				writeErr(w, errs.Internal("服务器内部错误"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

// cors 方便 Web 本地开发（Vite dev server 另一个端口）。
func (s *Server) cors(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if o := r.Header.Get("Origin"); o != "" {
			w.Header().Set("Access-Control-Allow-Origin", o)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-Lease-Id")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
			w.Header().Set("Access-Control-Expose-Headers", "Content-Disposition")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// leaseFor 校验 X-Lease-Id（REQ-006）。
func (s *Server) leaseFor(c *Ctx, deviceID int64) (*lease.Lease, error) {
	v := c.R.Header.Get("X-Lease-Id")
	if v == "" {
		v = c.R.URL.Query().Get("leaseId")
	}
	var id int64
	fmt.Sscan(v, &id)
	return s.Leases.Validate(c.P, id, deviceID)
}

// --- 路由 ---

func (s *Server) routes() {
	s.mux = http.NewServeMux()
	pub := opts{public: true}
	user := opts{}
	admin := opts{admin: true}

	// auth（REQ-001）
	s.handle("POST /api/v1/auth/login", pub, s.login)
	s.handle("GET /api/v1/auth/me", user, s.me)
	s.handle("GET /api/v1/users", admin, s.listUsers)
	s.handle("POST /api/v1/users", opts{admin: true, audit: "user.create"}, s.createUser)
	s.handle("GET /api/v1/tokens", admin, s.listTokens)
	s.handle("POST /api/v1/tokens", opts{admin: true, audit: "token.create"}, s.createToken)
	s.handle("DELETE /api/v1/tokens/{id}", opts{admin: true, audit: "token.delete"}, s.deleteToken)
	// M3 权限审计（REQ-021）
	s.handle("POST /api/v1/auth/password", user, s.changePassword)
	s.handle("PUT /api/v1/users/{id}/password", opts{admin: true, audit: "user.password.reset"}, s.resetPassword)
	s.handle("PATCH /api/v1/users/{id}", opts{admin: true, audit: "user.update"}, s.updateUser)
	s.handle("POST /api/v1/auth/rotate-key", opts{admin: true, audit: "auth.key.rotate"}, s.rotateKey)
	s.handle("POST /api/v1/tokens/{id}/rotate", opts{admin: true, audit: "token.rotate"}, s.rotateToken)
	s.handle("GET /api/v1/workspaces", user, s.workspaces)

	// devices（REQ-002～005、008～011）
	s.handle("GET /api/v1/devices", user, s.listDevices)
	s.handle("GET /api/v1/devices/{id}", user, s.getDevice)
	s.handle("PATCH /api/v1/devices/{id}", opts{audit: "device.update"}, s.patchDevice)
	s.handle("GET /api/v1/devices/{id}/snapshot", user, s.snapshot)
	s.handle("POST /api/v1/devices/{id}/screenshot", opts{audit: "device.screenshot"}, s.screenshot)
	s.handle("POST /api/v1/devices/{id}/recordings", opts{audit: "device.recording"}, s.recording)
	s.handle("GET /api/v1/devices/{id}/apps", user, s.listApps)
	s.handle("POST /api/v1/devices/{id}/apps", opts{audit: "app.action"}, s.appAction)
	s.handle("GET /api/v1/devices/{id}/files", user, s.files)
	s.handle("POST /api/v1/devices/{id}/files", opts{audit: "file.upload"}, s.uploadFile)
	s.handle("POST /api/v1/devices/{id}/shell", opts{admin: true, audit: "shell"}, s.shell)
	s.handle("GET /api/v1/devices/{id}/perf", user, s.perf)

	// groups（REQ-005）
	s.handle("GET /api/v1/groups", user, s.listGroups)
	s.handle("POST /api/v1/groups", opts{audit: "devicegroup.create"}, s.createGroup)
	s.handle("PUT /api/v1/groups/{id}", opts{audit: "devicegroup.rename"}, s.renameGroup)
	s.handle("DELETE /api/v1/groups/{id}", opts{audit: "devicegroup.delete"}, s.deleteGroup)

	// leases / reservations（REQ-006、007）
	s.handle("GET /api/v1/leases", user, s.listLeases)
	s.handle("POST /api/v1/leases", opts{perm: "lease"}, s.acquire)
	s.handle("POST /api/v1/leases/{id}", opts{perm: "lease"}, s.renew)
	s.handle("DELETE /api/v1/leases/{id}", opts{perm: "lease"}, s.release)
	s.handle("GET /api/v1/reservations", user, s.listReservations)
	s.handle("POST /api/v1/reservations", user, s.reserve)
	s.handle("DELETE /api/v1/reservations/{id}", user, s.cancelReservation)

	// apks / batch（REQ-012）
	s.handle("GET /api/v1/apks", user, s.listApks)
	s.handle("POST /api/v1/apks", opts{audit: "apk.upload"}, s.uploadApk)
	s.handle("DELETE /api/v1/apks/{id}", opts{audit: "apk.delete"}, s.deleteApk)
	s.handle("POST /api/v1/batch/install", user, s.batchInstall)
	s.handle("GET /api/v1/batch/{id}", user, s.getBatch)

	// groupctl / templates（REQ-013、014）
	s.handle("POST /api/v1/group-sessions", opts{perm: "groupctl"}, s.createGroupSession)
	s.handle("GET /api/v1/group-sessions/{id}", user, s.getGroupSession)
	s.handle("DELETE /api/v1/group-sessions/{id}", opts{perm: "groupctl"}, s.endGroupSession)
	s.handle("POST /api/v1/group-sessions/{id}/execute", opts{perm: "groupctl"}, s.executeGroup)
	s.handle("GET /api/v1/templates", user, s.listTemplates)
	s.handle("POST /api/v1/templates", opts{audit: "template.create"}, s.createTemplate)
	s.handle("GET /api/v1/templates/{id}", user, s.getTemplate)
	s.handle("PUT /api/v1/templates/{id}", opts{audit: "template.update"}, s.updateTemplate)
	s.handle("DELETE /api/v1/templates/{id}", opts{audit: "template.delete"}, s.deleteTemplate)

	// jobs / runs / reports（REQ-015～017）
	s.handle("GET /api/v1/jobs", user, s.listJobs)
	s.handle("POST /api/v1/jobs", opts{admin: true, audit: "job.create"}, s.createJob)
	s.handle("GET /api/v1/jobs/{id}", user, s.getJob)
	s.handle("PUT /api/v1/jobs/{id}", opts{admin: true, audit: "job.update"}, s.updateJob)
	s.handle("DELETE /api/v1/jobs/{id}", opts{admin: true, audit: "job.delete"}, s.deleteJob)
	s.handle("POST /api/v1/jobs/{id}/runs", opts{perm: "job.trigger", audit: "job.trigger"}, s.triggerJob)
	s.handle("GET /api/v1/runs", user, s.listRuns)
	s.handle("GET /api/v1/runs/{id}", user, s.getRun)
	s.handle("POST /api/v1/runs/{id}/cancel", opts{audit: "run.cancel"}, s.cancelRun)
	s.handle("GET /api/v1/artifacts/{id}", user, s.artifact)
	s.handle("POST /api/v1/hooks/ci", opts{audit: "job.trigger"}, s.ciHook) // 只接受 API Token 或 admin（见 ciHook）

	// system（REQ-018、019）
	s.handle("GET /api/v1/audit-logs", admin, s.auditLogs)
	s.handle("GET /api/v1/health", pub, s.health)
	// M3 弱网自适应 + 多 Provider（REQ-022、023）
	s.handle("POST /api/v1/link/health", opts{perm: "link.health"}, s.linkHealth)
	s.handle("GET /api/v1/providers/nodes", opts{perm: "provider.node"}, s.providerNodes)
	s.handle("DELETE /api/v1/providers/nodes/{id}", opts{perm: "provider.node", audit: "provider.evict"}, s.evictProvider)
	// M4 AI 步骤 / MCP / KB 适配层 / 报告回写（REQ-025～027）
	s.handle("POST /api/v1/ai/steps/generate", opts{perm: "ai.steps", audit: "ai.steps.generate"}, s.aiGenerate)
	s.handle("POST /api/v1/ai/steps/{id}/confirm", opts{perm: "ai.steps"}, s.aiConfirm)
	s.handle("GET /api/v1/ai/clusters/{id}", opts{perm: "report.read"}, s.aiClusters)
	s.handle("GET /api/v1/kb/health", user, s.kbHealth)
	s.handle("GET /api/v1/kb/context/{project}", user, s.kbContext)
	s.handle("GET /api/v1/kb/search", user, s.kbSearch)
	s.handle("POST /api/v1/kb/attach", opts{perm: "kb.admin", audit: "kb.attach"}, s.kbAttach)
	s.handle("POST /api/v1/kb/sync-report", opts{perm: "kb.admin", audit: "kb.sync-report"}, s.kbSyncReport)
	s.handle("GET /api/v1/mcp/tools", opts{perm: "mcp.call"}, s.mcpTools)
	s.handle("POST /api/v1/mcp/call", opts{perm: "mcp.call", audit: "mcp.call"}, s.mcpCall)
	s.handle("GET /api/v1/writeback/targets", user, s.writebackTargets)
	s.handle("POST /api/v1/runs/{id}/writeback", opts{perm: "writeback", audit: "writeback.send"}, s.writebackSend)
	s.handle("GET /api/v1/runs/{id}/writeback", user, s.writebackLogs)
	// 无线连接 / 扫码注册（REQ-028）
	s.handle("GET /api/v1/wireless/tokens", opts{perm: auth.PermWireless}, s.wirelessListTokens)
	s.handle("POST /api/v1/wireless/tokens", opts{perm: auth.PermWireless, audit: "wireless.token.create"}, s.wirelessCreateToken)
	s.handle("DELETE /api/v1/wireless/tokens/{id}", opts{perm: auth.PermWireless, audit: "wireless.token.revoke"}, s.wirelessRevokeToken)
	s.handle("POST /api/v1/wireless/pair", opts{perm: auth.PermWireless, audit: "wireless.pair"}, s.wirelessPair)
	s.handle("POST /api/v1/wireless/tcpip", opts{perm: auth.PermWireless, audit: "wireless.tcpip"}, s.wirelessTcpip)
	s.handle("GET /api/v1/wireless/devices", opts{perm: auth.PermWireless}, s.wirelessDevices)
	s.handle("POST /api/v1/wireless/devices/{id}/offline", opts{perm: auth.PermWireless, audit: "wireless.offline"}, s.wirelessOffline)
	s.handle("DELETE /api/v1/wireless/devices/{id}", opts{perm: auth.PermWireless, audit: "wireless.forget"}, s.wirelessForget)
	s.handle("GET /api/v1/wireless/discover", opts{perm: auth.PermWireless}, s.wirelessDiscover)
	s.handle("POST /api/v1/wireless/register", opts{public: true, audit: "wireless.register"}, s.wirelessRegister)
	s.handle("GET /e/{token}", pub, s.wirelessEnrollPage)
	s.handle("POST /api/v1/wireless/usb-to-wireless", opts{perm: auth.PermWireless, audit: "wireless.usb-to-wireless"}, s.wirelessUSBToWireless)
	s.handle("POST /api/v1/wireless/heartbeat", pub, s.wirelessHeartbeat)
	s.handle("GET /api/v1/wireless/agent.apk", pub, s.wirelessAgentAPK)

	// WebSocket
	s.mux.HandleFunc("GET /ws/devices/{id}/video", s.wsVideo)
	s.mux.HandleFunc("GET /ws/devices/{id}/control", s.wsControl)
	s.mux.HandleFunc("GET /ws/devices/{id}/logcat", s.wsLogcat)
	s.mux.HandleFunc("GET /ws/events", s.wsEvents)
	s.mux.HandleFunc("GET /ws/group-sessions/{id}", s.wsGroup)
	s.mux.HandleFunc("GET /ws/provider", s.Hub.ServeWS)

	// 未知接口统一 404 包装
	s.mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, errs.NotFound("接口不存在：%s %s", r.Method, r.URL.Path))
	})
	// Web 控制台静态文件（可选，SPA 回退到 index.html）
	s.mux.HandleFunc("/", s.static)
}

func (s *Server) static(w http.ResponseWriter, r *http.Request) {
	dir := s.Cfg.WebDist
	if dir == "" {
		writeOK(w, 200, map[string]any{"name": "device-cloud", "api": "/api/v1", "health": "/api/v1/health"})
		return
	}
	p := filepath.Join(dir, filepath.Clean("/"+r.URL.Path))
	if st, err := os.Stat(p); err == nil && !st.IsDir() {
		http.ServeFile(w, r, p)
		return
	}
	http.ServeFile(w, r, filepath.Join(dir, "index.html"))
}
