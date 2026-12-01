// Package provider Provider：adb track-devices 发现设备、采集信息、心跳、adb server 自动拉起，
// 以及 Provider↔Hub 的 WebSocket 协议（REQ-002、REQ-003、REQ-019）。
//
// 协议（JSON 文本帧）：
//
//	Provider → Hub: hello{name,host,version} / devices{devices:[Report]}（全量） / device{device:Report}（增量）
//	                / heartbeat{} / result{id,ok,output,data,code,error}
//	Hub → Provider: welcome{providerId} / modes{running:[serial]} / exec{id,serial,cmd,binary}
package provider

import "github.com/VcStrong/device-cloud/internal/device"

type Msg struct {
	Type string `json:"type"`

	// hello
	Name    string `json:"name,omitempty"`
	Host    string `json:"host,omitempty"`
	Version string `json:"version,omitempty"`

	// welcome
	ProviderID int64 `json:"providerId,omitempty"`

	// devices / device
	Devices []device.Report `json:"devices,omitempty"`
	Device  *device.Report  `json:"device,omitempty"`

	// modes
	Running []string `json:"running,omitempty"`

	// exec / result
	ID     int64  `json:"id,omitempty"`
	Serial string `json:"serial,omitempty"`
	Cmd    string `json:"cmd,omitempty"`
	Binary bool   `json:"binary,omitempty"`
	OK     bool   `json:"ok,omitempty"`
	Output string `json:"output,omitempty"`
	Data   []byte `json:"data,omitempty"`
	Code   int    `json:"code,omitempty"`
	Error  string `json:"error,omitempty"`
}

const (
	// HeartbeatInterval Provider → Hub 心跳间隔；Hub 连续 3 次收不到判定断开。
	HeartbeatInterval = 5
	Version           = "0.1.0"
)
