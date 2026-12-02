package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"path/filepath"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/VcStrong/device-cloud/internal/adb/adbtest"
	"github.com/VcStrong/device-cloud/internal/config"
	"github.com/VcStrong/device-cloud/internal/provider"
	"github.com/VcStrong/device-cloud/internal/store"
)

type env struct {
	t      *testing.T
	srv    *Server
	ts     *httptest.Server
	fake   *adbtest.Fake
	admin  string
	member string
	cancel context.CancelFunc
	agent  context.CancelFunc
	cfg    *config.Config
}

type resp struct {
	Status int
	Code   int             `json:"code"`
	Msg    string          `json:"message"`
	Data   json.RawMessage `json:"data"`
	Raw    []byte
	Header http.Header
}

func (r *resp) into(t *testing.T, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Data, v); err != nil {
		t.Fatalf("decode %s: %v", r.Data, err)
	}
}

func (r *resp) m() map[string]any {
	var m map[string]any
	_ = json.Unmarshal(r.Data, &m)
	return m
}

func newEnv(t *testing.T) *env {
	t.Helper()
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	cfg.AdminUser, cfg.AdminPassword = "admin", "admin12345"
	cfg.ScrcpyPath = "/nonexistent/scrcpy-server"
	cfg.AppiumPath = "appium-not-installed-for-test"
	cfg.ProviderName = "test-provider"
	cfg.PublicURL = "http://dc.test"
	cfg.WirelessAgentAPK = filepath.Join("..", "..", "assets", "agent", "device-cloud-agent.apk")
	db, err := store.Open(cfg.Path("test.db"))
	if err != nil {
		t.Fatal(err)
	}
	fake := adbtest.New()
	fake.Plug(adbtest.Dev{Serial: "S1", Brand: "Xiaomi", Model: "MI 9", SDK: 30, Rel: "11"})
	fake.Plug(adbtest.Dev{Serial: "S2", Brand: "HUAWEI", Model: "WLZ-AN00", SDK: 31, Rel: "12"})
	srv, err := New(cfg, db, fake)
	if err != nil {
		t.Fatal(err)
	}
	srv.Scheduler.CallbackBackoff = 50 * time.Millisecond
	// 测试里的回调 / 下载服务器在 127.0.0.1；生产配置的 SSRF 防护单独测（TestCIHookSSRF）
	srv.Scheduler.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	srv.Apks.HTTPClient = &http.Client{Timeout: 5 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	srv.Start(ctx)
	ts := httptest.NewServer(srv.Handler())
	e := &env{t: t, srv: srv, ts: ts, fake: fake, cancel: cancel, cfg: cfg}
	e.startAgent()
	t.Cleanup(func() {
		e.agent()
		cancel()
		srv.Batch.Wait()
		srv.Group.Wait()
		ts.Close()
		time.Sleep(50 * time.Millisecond)
		db.Close()
	})
	e.waitFor("两台设备上线", func() bool {
		var n int
		_ = db.QueryRow(`SELECT COUNT(*) FROM devices WHERE conn_state='online'`).Scan(&n)
		return n == 2
	})
	e.admin = e.login("admin", "admin12345")
	r := e.do("POST", "/api/v1/users", e.admin, map[string]any{"username": "alice", "password": "alice12345", "role": "member"})
	e.ok(r)
	e.member = e.login("alice", "alice12345")
	return e
}

func (e *env) startAgent() {
	ctx, cancel := context.WithCancel(context.Background())
	tok := e.srv.Hub.RegisterLocal(e.cfg.ProviderName, e.fake)
	a := provider.NewAgent(e.fake, e.cfg.ProviderName, "ws"+strings.TrimPrefix(e.ts.URL, "http")+"/ws/provider", tok)
	go a.Run(ctx)
	e.agent = cancel
}

func (e *env) waitFor(what string, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	e.t.Fatalf("超时：%s", what)
}

func (e *env) login(u, p string) string {
	e.t.Helper()
	r := e.do("POST", "/api/v1/auth/login", "", map[string]any{"username": u, "password": p})
	e.ok(r)
	return r.m()["token"].(string)
}

func (e *env) req(method, path, token string, body io.Reader, ctype string, hdr map[string]string) *resp {
	e.t.Helper()
	req, _ := http.NewRequest(method, e.ts.URL+path, body)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	r := &resp{Status: res.StatusCode, Raw: b, Header: res.Header}
	if strings.HasPrefix(res.Header.Get("Content-Type"), "application/json") {
		_ = json.Unmarshal(b, r)
	}
	return r
}

func (e *env) do(method, path, token string, body any, hdr ...map[string]string) *resp {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	var h map[string]string
	if len(hdr) > 0 {
		h = hdr[0]
	}
	return e.req(method, path, token, rd, "application/json", h)
}

func (e *env) multipart(path, token string, fields map[string]string, fileField, fileName string, file []byte, hdr map[string]string) *resp {
	e.t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	if fileField != "" {
		w, _ := mw.CreateFormFile(fileField, fileName)
		_, _ = w.Write(file)
	}
	_ = mw.Close()
	return e.req("POST", path, token, &buf, mw.FormDataContentType(), hdr)
}

func (e *env) ok(r *resp) {
	e.t.Helper()
	if r.Code != 0 || r.Status >= 300 {
		e.t.Fatalf("want ok, got http=%d code=%d msg=%s body=%s", r.Status, r.Code, r.Msg, r.Raw)
	}
}

func (e *env) fail(r *resp, httpStatus, code int) {
	e.t.Helper()
	if r.Status != httpStatus || r.Code != code {
		e.t.Fatalf("want http=%d code=%d, got http=%d code=%d msg=%s", httpStatus, code, r.Status, r.Code, r.Msg)
	}
}

// deviceID 按序列号取设备 ID。
func (e *env) deviceID(serial string) int64 {
	e.t.Helper()
	var id int64
	if err := e.srv.DB.QueryRow(`SELECT id FROM devices WHERE serial=?`, serial).Scan(&id); err != nil {
		e.t.Fatalf("device %s: %v", serial, err)
	}
	return id
}

// lease 申请租约，返回租约 ID。
func (e *env) lease(token string, ids ...int64) int64 {
	e.t.Helper()
	r := e.do("POST", "/api/v1/leases", token, map[string]any{"deviceIds": ids, "purpose": "manual"})
	e.ok(r)
	var res struct {
		Granted []struct {
			ID int64 `json:"id"`
		} `json:"granted"`
	}
	r.into(e.t, &res)
	return res.Granted[0].ID
}

func lh(id int64) map[string]string { return map[string]string{"X-Lease-Id": fmt.Sprint(id)} }

func (e *env) auditHas(action, contains string) bool {
	var n int
	_ = e.srv.DB.QueryRow(`SELECT COUNT(*) FROM audit_logs WHERE action=? AND (params LIKE ? OR result LIKE ?)`, action, "%"+contains+"%", "%"+contains+"%").Scan(&n)
	return n > 0
}

func (e *env) ws(path string) (*websocket.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.ts.URL, "http")+path, nil)
	if c != nil {
		c.SetReadLimit(32 << 20)
	}
	return c, err
}

// readClose 读到连接关闭，返回关闭码。
func readClose(c *websocket.Conn) websocket.StatusCode {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for {
		if _, _, err := c.Read(ctx); err != nil {
			return websocket.CloseStatus(err)
		}
	}
}

func readJSON(t *testing.T, c *websocket.Conn, match func(map[string]any) bool) map[string]any {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	for {
		typ, b, err := c.Read(ctx)
		if err != nil {
			t.Fatalf("ws read: %v", err)
		}
		if typ != websocket.MessageText {
			continue
		}
		var m map[string]any
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		if match(m) {
			return m
		}
	}
}
