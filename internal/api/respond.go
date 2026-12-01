// Package api 路由（Go 1.22+ net/http 模式路由）、统一返回包装 / 错误码 / 分页、鉴权与角色中间件、
// 审计自动记录、WS 鉴权（REQ-020）。
package api

import (
	"encoding/json"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/errs"
)

// Envelope 统一返回 {code, message, data}。
type Envelope struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data"`
}

// Page 分页返回 {items,total,page,pageSize}。
type Page struct {
	Items    any `json:"items"`
	Total    int `json:"total"`
	Page     int `json:"page"`
	PageSize int `json:"pageSize"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeOK(w http.ResponseWriter, status int, data any) {
	writeJSON(w, status, Envelope{Code: 0, Message: "ok", Data: data})
}

// writeErr 错误只返回中文 message，不暴露内部堆栈（REQ-020）。
func writeErr(w http.ResponseWriter, err error) {
	e := errs.As(err)
	if e.Code == errs.CodeInternal {
		slog.Error("internal error", "err", err)
	}
	writeJSON(w, e.HTTP, Envelope{Code: e.Code, Message: e.Msg, Data: e.Data})
}

// pageParams page 默认 1；pageSize 默认 20，最大 100。
func pageParams(r *http.Request) (page, size, offset int, err error) {
	q := r.URL.Query()
	page, size = 1, 20
	if v := q.Get("page"); v != "" {
		page, err = strconv.Atoi(v)
		if err != nil || page < 1 {
			return 0, 0, 0, errs.BadRequest("page 必须是正整数")
		}
	}
	if v := q.Get("pageSize"); v != "" {
		size, err = strconv.Atoi(v)
		if err != nil || size < 1 {
			return 0, 0, 0, errs.BadRequest("pageSize 必须是正整数")
		}
		if size > 100 {
			return 0, 0, 0, errs.BadRequest("pageSize 最大 100")
		}
	}
	return page, size, (page - 1) * size, nil
}

func pathID(r *http.Request, name string) (int64, error) {
	v, err := strconv.ParseInt(r.PathValue(name), 10, 64)
	if err != nil || v <= 0 {
		return 0, errs.BadRequest("%s 不合法", name)
	}
	return v, nil
}

func queryInt(r *http.Request, name string) (int64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, nil
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return 0, errs.BadRequest("%s 必须是整数", name)
	}
	return n, nil
}

func queryTime(r *http.Request, name string) (time.Time, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, errs.BadRequest("%s 必须是 RFC3339 时间", name)
	}
	return t.UTC(), nil
}

func decode(r *http.Request, v any) error {
	if r.Body == nil {
		return errs.BadRequest("请求体不能为空")
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 4<<20))
	if err := dec.Decode(v); err != nil {
		if err.Error() == "EOF" {
			return errs.BadRequest("请求体不能为空")
		}
		return errs.BadRequest("请求体格式错误：%s", strings.TrimPrefix(err.Error(), "json: "))
	}
	return nil
}

// decodeOptional 允许空 body。
func decodeOptional(r *http.Request, v any) error {
	if r.Body == nil || r.ContentLength == 0 {
		return nil
	}
	err := decode(r, v)
	if e := errs.As(err); err != nil && e.Msg == "请求体不能为空" {
		return nil
	}
	return err
}

// clientIP 来源 IP：只有直连地址在 trusted_proxies 里时才信任 X-Forwarded-For / X-Real-IP（REQ-018）。
func clientIP(r *http.Request, trusted []*net.IPNet) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	host = strings.Trim(host, "[]")
	ip := net.ParseIP(host)
	if ip == nil || !inNets(ip, trusted) {
		return host
	}
	if v := r.Header.Get("X-Forwarded-For"); v != "" {
		// 从右往左取第一个不是可信代理的地址
		parts := strings.Split(v, ",")
		for i := len(parts) - 1; i >= 0; i-- {
			p := strings.TrimSpace(parts[i])
			pip := net.ParseIP(p)
			if pip == nil {
				break
			}
			if !inNets(pip, trusted) || i == 0 {
				return p
			}
		}
	}
	if v := strings.TrimSpace(r.Header.Get("X-Real-IP")); net.ParseIP(v) != nil {
		return v
	}
	return host
}

func inNets(ip net.IP, nets []*net.IPNet) bool {
	for _, n := range nets {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// ParseCIDRs 解析 trusted_proxies（单个 IP 当 /32 或 /128）。
func ParseCIDRs(list []string) []*net.IPNet {
	var out []*net.IPNet
	for _, s := range list {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if !strings.Contains(s, "/") {
			if ip := net.ParseIP(s); ip != nil {
				if ip.To4() != nil {
					s += "/32"
				} else {
					s += "/128"
				}
			}
		}
		if _, n, err := net.ParseCIDR(s); err == nil {
			out = append(out, n)
		}
	}
	return out
}
