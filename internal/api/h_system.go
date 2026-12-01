package api

import (
	"context"
	"encoding/json"
	"net/http"
	"os/exec"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/devops"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/lease"
	"github.com/VcStrong/device-cloud/internal/stream"
)

// health 健康检查：adb / appium / provider（REQ-019）。
func (s *Server) health(c *Ctx) (any, error) {
	ctx, cancel := context.WithTimeout(c.R.Context(), 5*time.Second)
	defer cancel()
	status := "ok"
	adbInfo := map[string]any{"ok": false}
	if s.ADB != nil {
		if v, err := s.ADB.Version(ctx); err == nil {
			adbInfo = map[string]any{"ok": true, "version": v}
		} else {
			adbInfo["error"] = err.Error()
			status = "degraded"
		}
	}
	appium := map[string]any{"ok": false}
	if p, err := exec.LookPath(s.Cfg.AppiumPath); err == nil {
		appium = map[string]any{"ok": true, "path": p}
	} else {
		appium["error"] = "没找到 appium（自动化任务会以空 DC_APPIUM_URL 运行）"
	}
	providers := s.Hub.Providers()
	online := 0
	for _, p := range providers {
		if p.Status == "online" {
			online++
		}
	}
	if s.Cfg.EmbeddedProvider && online == 0 {
		status = "degraded"
	}
	return map[string]any{
		"status":      status,
		"time":        time.Now().UTC(),
		"timezone":    s.Cfg.Timezone,
		"adb":         adbInfo,
		"appium":      appium,
		"scrcpy":      map[string]any{"version": stream.ScrcpyVersion, "path": s.Cfg.ScrcpyPath},
		"providers":   providers,
		"liveStreams": s.Stream.LiveCount(),
	}, nil
}

// WSAuthRecheck 已建立的 WS 复查登录态的间隔。
var WSAuthRecheck = 30 * time.Second

// --- WebSocket：token 走 ?token=（浏览器 WS 不能带 Header）---

func (s *Server) wsAuth(r *http.Request) (*auth.Principal, error) {
	t := r.URL.Query().Get("token")
	if t == "" {
		t = bearer(r)
	}
	return s.Auth.Authenticate(t)
}

func (s *Server) wsDevice(r *http.Request) (int64, stream.AuthResult) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		return 0, stream.AuthResult{Err: errs.BadRequest("设备 ID 不合法")}
	}
	p, err := s.wsAuth(r)
	if err != nil {
		return id, stream.AuthResult{Err: err}
	}
	lid, _ := strconv.ParseInt(r.URL.Query().Get("leaseId"), 10, 64)
	l, err := s.Leases.Validate(p, lid, id)
	if err != nil {
		return id, stream.AuthResult{Principal: p, Err: err}
	}
	if _, err := s.Devices.Target(id); err != nil {
		return id, stream.AuthResult{Principal: p, Lease: l, Err: err}
	}
	return id, stream.AuthResult{Principal: p, Lease: l, Recheck: s.recheck(r)}
}

// recheck 返回一个复查函数：Token 被删除、JWT 过期、用户被删后返回 401 错误。
func (s *Server) recheck(r *http.Request) func() error {
	t := r.URL.Query().Get("token")
	if t == "" {
		t = bearer(r)
	}
	return func() error {
		_, err := s.Auth.Authenticate(t)
		return err
	}
}

// watchAuth 已建立的 WS 每 30 秒复查一次登录态，失效以 4401 关闭（REQ-001）。
func (s *Server) watchAuth(ctx context.Context, c *websocket.Conn, r *http.Request) {
	check := s.recheck(r)
	go func() {
		t := time.NewTicker(WSAuthRecheck)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if err := check(); err != nil {
					wsCloseErr(c, err)
					return
				}
			}
		}
	}()
}

func (s *Server) wsVideo(w http.ResponseWriter, r *http.Request) {
	id, a := s.wsDevice(r)
	s.Stream.ServeVideo(w, r, id, a)
}

func (s *Server) wsControl(w http.ResponseWriter, r *http.Request) {
	id, a := s.wsDevice(r)
	s.Stream.ServeControl(w, r, id, a)
}

func wsAccept(w http.ResponseWriter, r *http.Request) (*websocket.Conn, error) {
	return websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
}

func wsCloseErr(c *websocket.Conn, err error) {
	e := errs.As(err)
	code := stream.CloseNoLease
	switch e.Code {
	case errs.CodeUnauthorized:
		code = stream.CloseUnauthorized
	case errs.CodeUnavailable, errs.CodeNotFound, errs.CodeDeviceFailed:
		code = stream.CloseUnavailable
	}
	_ = c.Close(websocket.StatusCode(code), e.Msg)
}

// wsLogcat 实时日志（REQ-011）：?token=&level=&q=
func (s *Server) wsLogcat(w http.ResponseWriter, r *http.Request) {
	c, err := wsAccept(w, r)
	if err != nil {
		return
	}
	defer c.CloseNow()
	p, err := s.wsAuth(r)
	if err != nil {
		wsCloseErr(c, err)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		wsCloseErr(c, errs.BadRequest("设备 ID 不合法"))
		return
	}
	// 只有这台设备当前租约的持有人（或 admin）能看日志（REQ-006）；租约没了就断开
	if err := s.logcatAllowed(p, id); err != nil {
		wsCloseErr(c, err)
		return
	}
	lctx, lcancel := context.WithCancel(r.Context())
	defer lcancel()
	s.watchAuth(lctx, c, r)
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-lctx.Done():
				return
			case <-t.C:
				if err := s.logcatAllowed(p, id); err != nil {
					wsCloseErr(c, err)
					return
				}
			}
		}
	}()
	q := r.URL.Query()
	if err := s.Ops.ServeLogcat(lctx, c, id, devops.LogFilter{Level: q.Get("level"), Q: q.Get("q")}); err != nil {
		wsCloseErr(c, err)
		return
	}
	_ = c.Close(websocket.StatusNormalClosure, "")
}

func (s *Server) logcatAllowed(p *auth.Principal, deviceID int64) error {
	if _, err := s.Devices.Get(deviceID); err != nil {
		return err
	}
	if p.IsAdmin() && p.Type == "user" {
		return nil
	}
	l := s.Leases.ActiveFor(deviceID)
	if l == nil || !lease.IsHolder(l, p) {
		return errs.LeaseConflict("没有这台设备的租约，不能看日志")
	}
	return nil
}

// wsEvents 全局事件（REQ-003/006/007/015）：{type, data, at}。
func (s *Server) wsEvents(w http.ResponseWriter, r *http.Request) {
	c, err := wsAccept(w, r)
	if err != nil {
		return
	}
	defer c.CloseNow()
	p, err := s.wsAuth(r)
	if err != nil {
		wsCloseErr(c, err)
		return
	}
	ctx := c.CloseRead(r.Context())
	s.watchAuth(ctx, c, r)
	ch, cancel := s.Bus.Subscribe()
	defer cancel()
	write := func(v any) error {
		b, _ := json.Marshal(v)
		wctx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		return c.Write(wctx, websocket.MessageText, b)
	}
	if write(map[string]any{"type": "hello", "data": map[string]any{"user": p.HolderName()}, "at": time.Now().UTC()}) != nil {
		return
	}
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ping.C:
			if write(map[string]any{"type": "ping", "at": time.Now().UTC()}) != nil {
				return
			}
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if ev.UserID != 0 && !(p.Type == "user" && p.ID == ev.UserID) {
				continue
			}
			if write(ev) != nil {
				return
			}
		}
	}
}

// wsGroup 群控同步模式（REQ-013）。
func (s *Server) wsGroup(w http.ResponseWriter, r *http.Request) {
	p, err := s.wsAuth(r)
	id, perr := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err == nil && perr != nil {
		err = errs.BadRequest("会话 ID 不合法")
	}
	s.Group.ServeSync(w, r, p, id, clientIP(r, s.trusted), s.recheck(r), err)
}
