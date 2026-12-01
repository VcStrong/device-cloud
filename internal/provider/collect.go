package provider

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/VcStrong/device-cloud/internal/adb"
	"github.com/VcStrong/device-cloud/internal/device"
)

const sep = "__DC_SEP__"

// CollectFull 采集完整设备信息（REQ-002）。只读命令，不改手机状态。
func CollectFull(ctx context.Context, c adb.Client, adbSerial string) (device.Report, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	out, _, err := c.Shell(ctx, adbSerial, "getprop; echo "+sep+"; wm size; echo "+sep+"; dumpsys battery; echo "+sep+"; "+netCmd)
	if err != nil {
		return device.Report{}, err
	}
	parts := strings.Split(out, sep)
	for len(parts) < 4 {
		parts = append(parts, "")
	}
	props := ParseGetprop(parts[0])
	r := device.Report{
		AdbSerial:      adbSerial,
		State:          device.ConnOnline,
		Full:           true,
		HasPower:       true,
		Serial:         firstNonEmpty(props["ro.serialno"], props["ro.boot.serialno"], adbSerial),
		Brand:          firstNonEmpty(props["ro.product.brand"], props["ro.product.manufacturer"]),
		Model:          props["ro.product.model"],
		AndroidVersion: props["ro.build.version.release"],
		ABI:            props["ro.product.cpu.abi"],
	}
	r.SDK, _ = strconv.Atoi(props["ro.build.version.sdk"])
	r.Width, r.Height = ParseWmSize(parts[1])
	r.Battery, r.Charging, _ = ParseBattery(parts[2])
	r.Network = ParseNetwork(parts[3])
	return r, nil
}

const netCmd = "dumpsys connectivity | grep -m 12 -E 'NetworkAgentInfo|Active default network|transports'"

// CollectPower 刷新电量 / 网络（空闲 60 秒，执行中 15 秒，REQ-002）。
func CollectPower(ctx context.Context, c adb.Client, adbSerial string) (battery int, charging bool, network string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	out, _, err := c.Shell(ctx, adbSerial, "dumpsys battery; echo "+sep+"; "+netCmd)
	if err != nil {
		return 0, false, "", err
	}
	parts := strings.SplitN(out, sep, 2)
	battery, charging, _ = ParseBattery(parts[0])
	if len(parts) > 1 {
		network = ParseNetwork(parts[1])
	}
	return battery, charging, network, nil
}

// Identity 设备身份：ro.serialno，取不到用 adb 序列号。
func Identity(ctx context.Context, c adb.Client, adbSerial string) string {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	out, _, err := c.Shell(ctx, adbSerial, "getprop ro.serialno")
	s := strings.TrimSpace(out)
	if err != nil || s == "" || strings.Contains(s, " ") {
		return adbSerial
	}
	return s
}

var propRe = regexp.MustCompile(`^\[([^\]]+)\]: \[(.*)\]$`)

func ParseGetprop(s string) map[string]string {
	m := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		if g := propRe.FindStringSubmatch(strings.TrimSpace(line)); g != nil {
			m[g[1]] = g[2]
		}
	}
	return m
}

var sizeRe = regexp.MustCompile(`(\d+)x(\d+)`)

// ParseWmSize 解析 `wm size`，优先 Physical size。
func ParseWmSize(s string) (int, int) {
	var w, h int
	for _, line := range strings.Split(s, "\n") {
		if g := sizeRe.FindStringSubmatch(line); g != nil {
			if w == 0 || strings.Contains(line, "Physical") {
				w, _ = strconv.Atoi(g[1])
				h, _ = strconv.Atoi(g[2])
			}
		}
	}
	return w, h
}

// ParseBattery 解析 dumpsys battery：电量、是否充电、温度（℃）。
func ParseBattery(s string) (level int, charging bool, temp float64) {
	for _, line := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.TrimSpace(k) {
		case "level":
			level, _ = strconv.Atoi(v)
		case "AC powered", "USB powered", "Wireless powered", "Dock powered":
			if v == "true" {
				charging = true
			}
		case "status":
			// 2 = BATTERY_STATUS_CHARGING, 5 = FULL
			if v == "2" {
				charging = true
			}
		case "temperature":
			t, _ := strconv.Atoi(v)
			temp = float64(t) / 10
		}
	}
	return
}

// ParseNetwork 从 dumpsys connectivity 粗判网络类型：wifi / mobile / ethernet / none。
func ParseNetwork(s string) string {
	u := strings.ToUpper(s)
	switch {
	case strings.Contains(u, "WIFI"):
		return "wifi"
	case strings.Contains(u, "CELLULAR") || strings.Contains(u, "MOBILE"):
		return "mobile"
	case strings.Contains(u, "ETHERNET"):
		return "ethernet"
	case strings.TrimSpace(s) == "":
		return "none"
	}
	return "unknown"
}

func firstNonEmpty(v ...string) string {
	for _, s := range v {
		if strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
