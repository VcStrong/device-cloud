package wireless

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"strings"
	"syscall"
	"time"
)

// mDNS-SD 服务名：手机端控制程序上线后在局域网里广播 _dcloud-agent._tcp.local。
const mdnsService = "_dcloud-agent._tcp.local"

// Discovery 局域网里发现的待配对控制程序。
type Discovery struct {
	Addr           string `json:"addr"`
	Name           string `json:"name"`
	Model          string `json:"model,omitempty"`
	Serial         string `json:"serial,omitempty"`
	AndroidVersion string `json:"androidVersion,omitempty"`
}

// Discover 发一条 PTR 查询并收集响应。系统 mDNS 占用 5353 时降级为空列表，不影响主流程。
func (s *Service) Discover(ctx context.Context, timeout time.Duration) ([]Discovery, error) {
	lc := net.ListenConfig{Control: func(network, address string, c syscall.RawConn) error {
		var perr error
		_ = c.Control(func(fd uintptr) {
			perr = syscall.SetsockoptInt(int(fd), syscall.SOL_SOCKET, syscall.SO_REUSEADDR, 1)
		})
		return perr
	}}
	pc, err := lc.ListenPacket(ctx, "udp4", ":5353")
	if err != nil {
		return []Discovery{}, nil
	}
	defer pc.Close()
	if timeout <= 0 {
		timeout = 2 * time.Second
	}
	_ = pc.SetDeadline(time.Now().Add(timeout))
	_, _ = pc.WriteTo(mdnsQuery(), &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: 5353})
	out := []Discovery{}
	seen := map[string]bool{}
	buf := make([]byte, 9000)
	for {
		n, _, rerr := pc.ReadFrom(buf)
		if rerr != nil {
			break
		}
		for _, d := range ParseMDNSResponse(buf[:n]) {
			if !seen[d.Addr] {
				seen[d.Addr] = true
				out = append(out, d)
			}
		}
		if len(out) >= 20 {
			break
		}
	}
	return out, nil
}

func mdnsQuery() []byte {
	var b bytes.Buffer
	b.Write([]byte{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0})
	writeName(&b, mdnsService)
	b.Write([]byte{0, 12, 0, 1}) // PTR + IN
	return b.Bytes()
}

func writeName(b *bytes.Buffer, name string) {
	for _, label := range strings.Split(name, ".") {
		if label == "" { // 容忍尾部点
			continue
		}
		if len(label) > 63 {
			label = label[:63]
		}
		b.WriteByte(byte(len(label)))
		b.WriteString(label)
	}
	b.WriteByte(0)
}

// readName 读 DNS 域名，支持 0xC0 压缩指针；返回名字和 consuming 后的偏移。
func readName(b []byte, off int) (string, int, error) {
	var labels []string
	jumps := 0
	end := -1
	for {
		if off >= len(b) {
			return "", 0, io.ErrUnexpectedEOF
		}
		l := int(b[off])
		if l&0xC0 == 0xC0 {
			if off+1 >= len(b) {
				return "", 0, io.ErrUnexpectedEOF
			}
			ptr := ((l & 0x3F) << 8) | int(b[off+1])
			off += 2
			if end < 0 {
				end = off
			}
			if ptr >= len(b) || jumps > 12 {
				return "", 0, errors.New("bad dns name pointer")
			}
			off = ptr
			jumps++
			continue
		}
		off++
		if l == 0 {
			if end < 0 {
				end = off
			}
			break
		}
		if off+l > len(b) {
			return "", 0, io.ErrUnexpectedEOF
		}
		labels = append(labels, string(b[off:off+l]))
		off += l
	}
	return strings.TrimSuffix(strings.Join(labels, "."), "."), end, nil
}

// ParseMDNSResponse 从 mDNS 响应里拼出「实例名 → SRV 端口/target → A 记录 IP → TXT 属性」。
// 只处理 mDNS-SD 需要的 PTR/SRV/TXT/A 四类记录，其他记录跳过。
func ParseMDNSResponse(b []byte) []Discovery {
	if len(b) < 12 {
		return nil
	}
	qd := int(binary.BigEndian.Uint16(b[4:6]))
	an := int(binary.BigEndian.Uint16(b[6:8]))
	off := 12
	for i := 0; i < qd; i++ {
		_, n, err := readName(b, off)
		if err != nil {
			return nil
		}
		off = n + 4
		if off > len(b) {
			return nil
		}
	}
	type srvRec struct {
		port   int
		target string
	}
	ptrs := map[string]string{}
	srvs := map[string]srvRec{}
	txts := map[string]map[string]string{}
	ips := map[string]string{}
	for i := 0; i < an; i++ {
		name, n, err := readName(b, off)
		if err != nil {
			break
		}
		off = n
		if off+10 > len(b) {
			break
		}
		typ := binary.BigEndian.Uint16(b[off : off+2])
		class := binary.BigEndian.Uint16(b[off+2 : off+4])
		rl := int(binary.BigEndian.Uint16(b[off+8 : off+10])) // type(2)+class(2)+ttl(4) 之后是 rdlength
		off += 10
		if off+rl > len(b) {
			break
		}
		rd := b[off : off+rl]
		off += rl
		if class != 1 {
			continue
		}
		key := strings.ToLower(name)
		switch typ {
		case 12: // PTR
			if t, _, err := readName(rd, 0); err == nil {
				ptrs[key] = t
			}
		case 33: // SRV
			if len(rd) < 7 {
				continue
			}
			port := int(binary.BigEndian.Uint16(rd[4:6]))
			if target, _, err := readName(rd, 6); err == nil {
				srvs[key] = srvRec{port: port, target: target}
			}
		case 16: // TXT
			m := map[string]string{}
			for p := 0; p < len(rd); {
				l := int(rd[p])
				p++
				if l == 0 || p+l > len(rd) {
					break
				}
				if k, v, ok := strings.Cut(string(rd[p:p+l]), "="); ok {
					m[strings.ToLower(k)] = v
				}
				p += l
			}
			txts[key] = m
		case 1: // A
			if len(rd) >= 4 {
				ips[key] = net.IP(rd[:4]).String()
			}
		}
	}
	out := []Discovery{}
	seen := map[string]bool{}
	for _, instance := range ptrs {
		s, ok := srvs[strings.ToLower(instance)]
		if !ok {
			continue
		}
		ip := ips[strings.ToLower(s.target)]
		if ip == "" {
			if parsed := net.ParseIP(s.target); parsed != nil {
				ip = parsed.String()
			}
		}
		if ip == "" || s.port == 0 {
			continue
		}
		addr := net.JoinHostPort(ip, fmt.Sprint(s.port))
		if seen[addr] {
			continue
		}
		seen[addr] = true
		d := Discovery{Addr: addr, Name: instance}
		if m := txts[strings.ToLower(instance)]; m != nil {
			d.Model = m["model"]
			d.Serial = m["serial"]
			d.AndroidVersion = m["android"]
		}
		out = append(out, d)
	}
	return out
}
