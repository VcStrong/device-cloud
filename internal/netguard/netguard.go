// Package netguard 出站 HTTP 防 SSRF（CI 的 apkUrl 下载、callbackUrl 回调，REQ-016）：
// 连接时按实际解析出的 IP 校验（重定向、DNS 重绑定也逃不掉），始终禁止回环、链路本地（含云元数据
// 169.254.169.254）、组播、未指定地址；内网地址由配置 outbound_allow_private 决定（CI 一般在内网，默认允许）。
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"syscall"
	"time"
)

// ErrBlocked 目标地址不允许访问。
var ErrBlocked = errors.New("目标地址不允许访问")

// Allowed 判断 IP 是否允许访问。
func Allowed(ip net.IP, allowPrivate bool) bool {
	if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() ||
		ip.IsUnspecified() || ip.IsInterfaceLocalMulticast() {
		return false
	}
	if ip4 := ip.To4(); ip4 != nil && ip4[0] == 0 {
		return false // 0.0.0.0/8
	}
	if !allowPrivate && (ip.IsPrivate() || isCGNAT(ip)) {
		return false
	}
	return true
}

func isCGNAT(ip net.IP) bool {
	ip4 := ip.To4()
	return ip4 != nil && ip4[0] == 100 && ip4[1]&0xc0 == 64
}

// Client 返回带防护的 HTTP 客户端：最多跟 3 次重定向，每次连接都校验地址。
func Client(allowPrivate bool, timeout time.Duration) *http.Client {
	d := &net.Dialer{
		Timeout: 10 * time.Second,
		Control: func(network, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if !Allowed(net.ParseIP(host), allowPrivate) {
				return fmt.Errorf("%w：%s", ErrBlocked, host)
			}
			return nil
		},
	}
	tr := &http.Transport{
		Proxy:               nil, // 不走环境代理，避免绕过校验
		DialContext:         func(ctx context.Context, n, a string) (net.Conn, error) { return d.DialContext(ctx, n, a) },
		TLSHandshakeTimeout: 10 * time.Second,
		MaxIdleConns:        4,
	}
	return &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 {
				return errors.New("重定向次数过多")
			}
			if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
				return errors.New("只支持 http / https")
			}
			return nil
		},
	}
}

// Describe 给用户看的出站失败原因（不回显内部细节）。
func Describe(err error) string {
	var he *HTTPError
	switch {
	case errors.Is(err, ErrBlocked):
		return "地址不允许访问（回环 / 链路本地 / 元数据地址，或未开启内网访问）"
	case errors.As(err, &he):
		return fmt.Sprintf("对方返回 HTTP %d", he.Status)
	case errors.Is(err, context.DeadlineExceeded):
		return "超时"
	}
	return "无法连接"
}

// HTTPError 非 2xx 响应。
type HTTPError struct{ Status int }

func (e *HTTPError) Error() string { return fmt.Sprintf("HTTP %d", e.Status) }
