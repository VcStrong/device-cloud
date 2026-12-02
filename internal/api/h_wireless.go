package api

import (
	"fmt"
	"html"
	"net/http"
	"os"
	"strconv"
	"time"

	"github.com/VcStrong/device-cloud/internal/agentapk"
	"github.com/VcStrong/device-cloud/internal/auth"
	"github.com/VcStrong/device-cloud/internal/errs"
	"github.com/VcStrong/device-cloud/internal/wireless"
)

// wirelessCreateToken POST /api/v1/wireless/tokens：生成一次性配对令牌和二维码载荷（REQ-028）。
func (s *Server) wirelessCreateToken(c *Ctx) (any, error) {
	var in struct {
		Workspace  string `json:"workspace"`
		ProviderID int64  `json:"providerId"`
		TTLMinutes int    `json:"ttlMinutes"`
	}
	_ = decodeOptional(c.R, &in)
	if in.Workspace == "" {
		in.Workspace = s.userWorkspace(c.P)
	}
	ttl := time.Duration(in.TTLMinutes) * time.Minute
	tok, plain, err := s.Wireless.CreateToken(c.P.HolderName(), in.Workspace, in.ProviderID, ttl)
	if err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("tokenId=%d workspace=%s", tok.ID, in.Workspace)
	return map[string]any{
		"id": tok.ID, "token": plain, "qr": s.Wireless.QRPayload(plain),
		"enrollUrl": s.Wireless.EnrollURL(plain), "expiresAt": tok.ExpiresAt, "workspace": tok.Workspace,
	}, nil
}

// userWorkspace 注册 / 配对时把设备归到调用者的工作空间；取不到就回 default。
func (s *Server) userWorkspace(p *auth.Principal) string {
	if p == nil || p.ID <= 0 {
		return "default"
	}
	var w string
	if err := s.DB.QueryRow(`SELECT workspace FROM users WHERE id=?`, p.ID).Scan(&w); err != nil || w == "" {
		return "default"
	}
	return w
}

func (s *Server) wirelessListTokens(c *Ctx) (any, error) {
	tokens, err := s.Wireless.ListTokens()
	if err != nil {
		return nil, err
	}
	return map[string]any{"tokens": tokens}, nil
}

func (s *Server) wirelessRevokeToken(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	ok, err := s.Wireless.RevokeToken(id)
	if err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("tokenId=%d", id)
	return map[string]any{"id": id, "revoked": ok}, nil
}

// wirelessRegister POST /api/v1/wireless/register：手机端控制程序凭一次性令牌上报注册（公开 + 能力令牌）。
func (s *Server) wirelessRegister(c *Ctx) (any, error) {
	var in wireless.RegisterInput
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	res, err := s.Wireless.Register(c.R.Context(), in)
	if err != nil {
		return nil, err
	}
	c.DeviceID = res.DeviceID
	c.AuditParams = fmt.Sprintf("serial=%s addr=%s", in.Serial, in.Addr)
	return map[string]any{"deviceId": res.DeviceID, "status": res.Status, "serial": res.Serial, "agentToken": res.AgentToken}, nil
}

// wirelessPair Android 11+：adb pair 配对码 + adb connect 连接地址。
func (s *Server) wirelessPair(c *Ctx) (any, error) {
	var in struct {
		PairAddr    string `json:"pairAddr"`
		Code        string `json:"code"`
		ConnectAddr string `json:"connectAddr"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if err := s.Wireless.PairAndConnect(c.R.Context(), in.PairAddr, in.Code, in.ConnectAddr); err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("pairAddr=%s connectAddr=%s", in.PairAddr, in.ConnectAddr)
	return map[string]any{"addr": in.ConnectAddr, "workspace": s.userWorkspace(c.P)}, nil
}

// wirelessTcpip Android 10-：USB 一次 adb tcpip 后转无线。
func (s *Server) wirelessTcpip(c *Ctx) (any, error) {
	var in struct {
		Serial string `json:"serial"`
		Port   int    `json:"port"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	addr, err := s.Wireless.TcpipAndConnect(c.R.Context(), in.Serial, in.Port)
	if err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("serial=%s addr=%s", in.Serial, addr)
	return map[string]any{"addr": addr, "workspace": s.userWorkspace(c.P)}, nil
}

func (s *Server) wirelessDevices(c *Ctx) (any, error) {
	list, err := s.Wireless.ListDevices()
	if err != nil {
		return nil, err
	}
	// 沿用 REQ-021 的 serial 脱敏。
	if !auth.CanSeeSerial(c.P.Role) {
		for i := range list {
			list[i].Identity = auth.MaskSerial(list[i].Identity)
		}
	}
	return map[string]any{"devices": list}, nil
}

func (s *Server) wirelessOffline(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	ok, err := s.Wireless.SetOffline(id)
	if err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("deviceId=%d", id)
	return map[string]any{"id": id, "offline": ok}, nil
}

func (s *Server) wirelessForget(c *Ctx) (any, error) {
	id, err := pathID(c.R, "id")
	if err != nil {
		return nil, err
	}
	ok, err := s.Wireless.Forget(id)
	if err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("deviceId=%d", id)
	return map[string]any{"id": id, "forgotten": ok}, nil
}

// wirelessDiscover 局域网 mDNS 发现待配对的控制程序。
func (s *Server) wirelessDiscover(c *Ctx) (any, error) {
	ms := 2000
	if v := c.R.URL.Query().Get("timeout"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 500 || n > 10000 {
			return nil, errs.BadRequest("timeout 必须在 500～10000 毫秒")
		}
		ms = n
	}
	found, err := s.Wireless.Discover(c.R.Context(), time.Duration(ms)*time.Millisecond)
	if err != nil {
		return nil, err
	}
	return map[string]any{"devices": found}, nil
}

// wirelessEnrollPage GET /e/{token}：手机扫码后的报名 / 安装页。令牌只校验不消费。
func (s *Server) wirelessEnrollPage(c *Ctx) (any, error) {
	plain := c.R.PathValue("token")
	tok, err := s.Wireless.TokenInfo(plain)
	if err != nil || tok.Status != wireless.TokenPending {
		c.written = true
		c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
		c.W.WriteHeader(http.StatusGone)
		_, _ = c.W.Write([]byte(`<!doctype html><meta charset="utf-8"><title>配对链接已失效</title><h2>配对链接已失效</h2><p>请回到平台「＋ 添加设备」页重新生成二维码。</p>`))
		return nil, nil
	}
	agentURL := s.Cfg.WirelessAgentURL
	if agentURL == "" {
		agentURL = s.Cfg.PublicBaseURL() + "/api/v1/wireless/agent.apk"
	}
	install := `<p><a class="btn" href="` + html.EscapeString(agentURL) + `">下载并安装控制程序</a></p>`
	c.written = true
	c.W.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.W.Header().Set("Cache-Control", "no-store")
	_, _ = c.W.Write([]byte(`<!doctype html><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>群测平台 · 设备注册</title><style>body{font-family:system-ui,sans-serif;max-width:560px;margin:48px auto;padding:0 20px;line-height:1.7}
.btn{display:inline-block;background:#1a73e8;color:#fff;padding:12px 24px;border-radius:8px;text-decoration:none}.muted{color:#666}
code{background:#f2f2f2;padding:2px 6px;border-radius:4px;word-break:break-all}</style>
<h1>加入群测平台</h1><p>本二维码对应一次性配对令牌（工作空间：` + html.EscapeString(tok.Workspace) + `，有效期至 ` + html.EscapeString(tok.ExpiresAt.Format("2006-01-02 15:04")) + `）。</p>` + install + `
<h3>控制程序注册协议</h3><p>安装控制程序后，它需在手机后台保持心跳并向平台上报：</p>
<pre>POST ` + html.EscapeString(s.Cfg.PublicBaseURL()) + `/api/v1/wireless/register
{"token":"` + html.EscapeString(plain) + `","serial":"ro.serialno","model":"机型","brand":"品牌","androidVersion":"系统版本","ip":"手机局域网IP","port":5555}</pre>
<p class="muted">令牌一次性，注册后自动完成设备登记并记住 ip:port，掉线后平台自动重连。请勿把令牌转发给他人。</p>`))
	return nil, nil
}

// wirelessUSBToWireless 设备墙勾选后一键转无线：服务端自己解析设备号，逐台 tcpip+connect+装控制程序（REQ-028）。
func (s *Server) wirelessUSBToWireless(c *Ctx) (any, error) {
	var in struct {
		DeviceIDs []int64 `json:"deviceIds"`
		Port      int     `json:"port"`
	}
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	results, err := s.Wireless.ConvertUSBToWireless(c.R.Context(), in.DeviceIDs, in.Port)
	if err != nil {
		return nil, err
	}
	c.AuditParams = fmt.Sprintf("devices=%d ok=%d", len(in.DeviceIDs), countOK(results))
	return map[string]any{"results": results}, nil
}

func countOK(rs []wireless.BatchResult) int {
	n := 0
	for _, r := range rs {
		if r.OK {
			n++
		}
	}
	return n
}

// wirelessHeartbeat 控制程序常驻心跳（公开，凭注册时下发的 agentToken）。
func (s *Server) wirelessHeartbeat(c *Ctx) (any, error) {
	var in wireless.HeartbeatInput
	if err := decode(c.R, &in); err != nil {
		return nil, err
	}
	if err := s.Wireless.Heartbeat(c.R.Context(), in); err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// wirelessAgentAPK 平台内置控制程序安装包下载。
func (s *Server) wirelessAgentAPK(c *Ctx) (any, error) {
	p := s.Cfg.WirelessAgentAPK
	if p == "" {
		return nil, errs.NotFound("未配置控制程序")
	}
	b, err := os.ReadFile(p)
	if err != nil {
		if len(agentapk.APK) == 0 {
			return nil, errs.NotFound("控制程序安装包不存在")
		}
		b = agentapk.APK
	}
	c.written = true
	c.W.Header().Set("Content-Type", "application/vnd.android.package-archive")
	c.W.Header().Set("Content-Disposition", "attachment; filename=device-cloud-agent.apk")
	c.W.Header().Set("Content-Length", strconv.Itoa(len(b)))
	_, _ = c.W.Write(b)
	return nil, nil
}
