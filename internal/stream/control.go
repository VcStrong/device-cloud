package stream

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode"
)

// scrcpy v3.3 控制消息类型。
const (
	msgInjectKeycode  = 0
	msgInjectText     = 1
	msgInjectTouch    = 2
	msgBackOrScreenOn = 4
	msgGetClipboard   = 8
	msgSetClipboard   = 9
	msgSetDisplayPwr  = 10
	msgRotateDevice   = 11
)

// Android 常量。
const (
	actionDown = 0
	actionUp   = 1
	actionMove = 2
)

// pointerIDFinger scrcpy 的 POINTER_ID_GENERIC_FINGER（-2）：按触摸屏注入。
const pointerIDFinger = ^uint64(1)

// KeyCodes 支持的按键。
var KeyCodes = map[string]uint32{
	"back": 4, "home": 3, "recents": 187, "appSwitch": 187, "power": 26,
	"volumeUp": 24, "volumeDown": 25, "enter": 66, "delete": 67, "del": 67,
	"menu": 82, "tab": 61, "escape": 111, "forwardDelete": 112,
	"up": 19, "down": 20, "left": 21, "right": 22, "mute": 164, "wakeup": 224, "sleep": 223,
}

func encKey(action byte, code uint32) []byte {
	b := make([]byte, 14)
	b[0] = msgInjectKeycode
	b[1] = action
	binary.BigEndian.PutUint32(b[2:], code)
	return b
}

func encText(s string) []byte {
	b := make([]byte, 5+len(s))
	b[0] = msgInjectText
	binary.BigEndian.PutUint32(b[1:], uint32(len(s)))
	copy(b[5:], s)
	return b
}

func encTouch(action byte, x, y, w, h int) []byte {
	b := make([]byte, 32)
	b[0] = msgInjectTouch
	b[1] = action
	binary.BigEndian.PutUint64(b[2:], pointerIDFinger)
	binary.BigEndian.PutUint32(b[10:], uint32(int32(x)))
	binary.BigEndian.PutUint32(b[14:], uint32(int32(y)))
	binary.BigEndian.PutUint16(b[18:], uint16(w))
	binary.BigEndian.PutUint16(b[20:], uint16(h))
	if action != actionUp {
		binary.BigEndian.PutUint16(b[22:], 0xffff)
	}
	// action_button / buttons = 0
	return b
}

func encSetClipboard(seq uint64, text string, paste bool) []byte {
	b := make([]byte, 14+len(text))
	b[0] = msgSetClipboard
	binary.BigEndian.PutUint64(b[1:], seq)
	if paste {
		b[9] = 1
	}
	binary.BigEndian.PutUint32(b[10:], uint32(len(text)))
	copy(b[14:], text)
	return b
}

// ControlMsg 控制 WS 上的一条指令（REQ-009）。坐标默认是 0~1 归一化；带 w/h 时按客户端画面像素换算。
type ControlMsg struct {
	Seq        int64   `json:"seq"`
	Idem       string  `json:"idem"`
	Type       string  `json:"type"` // touch | tap | longPress | swipe | key | text | clipboard | getClipboard | rotate | screen
	Action     string  `json:"action,omitempty"`
	X          float64 `json:"x,omitempty"`
	Y          float64 `json:"y,omitempty"`
	X2         float64 `json:"x2,omitempty"`
	Y2         float64 `json:"y2,omitempty"`
	W          float64 `json:"w,omitempty"`
	H          float64 `json:"h,omitempty"`
	DurationMs int     `json:"durationMs,omitempty"`
	Key        string  `json:"key,omitempty"`
	KeyCode    int     `json:"keycode,omitempty"`
	Text       string  `json:"text,omitempty"`
	Paste      *bool   `json:"paste,omitempty"`
	On         *bool   `json:"on,omitempty"`
}

// Ack 回执。
type Ack struct {
	Ack   int64  `json:"ack"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	Dup   bool   `json:"dup,omitempty"`
}

// MapPoint 把客户端坐标换算到视频帧坐标（误差 ≤1 像素比例，REQ-009）。
func MapPoint(x, y, cw, ch float64, fw, fh int) (int, int) {
	nx, ny := x, y
	if cw > 0 && ch > 0 {
		nx, ny = x/cw, y/ch
	}
	nx = math.Max(0, math.Min(1, nx))
	ny = math.Max(0, math.Min(1, ny))
	px := int(math.Round(nx * float64(fw-1)))
	py := int(math.Round(ny * float64(fh-1)))
	return px, py
}

func isASCIIPrintable(s string) bool {
	for _, r := range s {
		if r > unicode.MaxASCII || (r < 0x20 && r != '\n' && r != '\t') {
			return false
		}
	}
	return true
}

// keyCode 解析按键名或数字。
func keyCode(m ControlMsg) (uint32, error) {
	if m.KeyCode > 0 {
		return uint32(m.KeyCode), nil
	}
	if c, ok := KeyCodes[m.Key]; ok {
		return c, nil
	}
	if c, ok := KeyCodes[strings.ToLower(m.Key)]; ok {
		return c, nil
	}
	return 0, fmt.Errorf("不支持的按键 %q", m.Key)
}

var errNoFrame = errors.New("画面尚未就绪")
