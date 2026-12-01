package stream

import (
	"encoding/binary"
	"testing"
)

func TestMapPointAndEncode(t *testing.T) {
	x, y := MapPoint(0.5, 0.5, 0, 0, 1080, 2400)
	if x != 540 || y != 1200 {
		t.Fatal(x, y)
	}
	// 客户端像素坐标按画面比例换算
	x, y = MapPoint(270, 600, 540, 1200, 1080, 2400)
	if x != 540 || y != 1200 {
		t.Fatal(x, y)
	}
	x, y = MapPoint(1.5, -1, 0, 0, 100, 100)
	if x != 99 || y != 0 {
		t.Fatal("应夹到画面内", x, y)
	}
	b := encTouch(actionDown, 10, 20, 1080, 2400)
	if len(b) != 32 || b[0] != msgInjectTouch || binary.BigEndian.Uint32(b[10:]) != 10 || binary.BigEndian.Uint16(b[18:]) != 1080 || binary.BigEndian.Uint16(b[22:]) != 0xffff {
		t.Fatalf("%x", b)
	}
	if k := encKey(actionUp, 4); len(k) != 14 || k[1] != actionUp || binary.BigEndian.Uint32(k[2:]) != 4 {
		t.Fatalf("%x", k)
	}
	c := encSetClipboard(1, "测试 123", true)
	if c[0] != msgSetClipboard || c[9] != 1 || int(binary.BigEndian.Uint32(c[10:])) != len("测试 123") {
		t.Fatalf("%x", c)
	}
	if isASCIIPrintable("测试 123") || !isASCIIPrintable("hello 123") {
		t.Fatal("中文应走剪贴板")
	}
}
