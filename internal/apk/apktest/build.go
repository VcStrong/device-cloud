// Package apktest 生成最小可解析的 APK（二进制 AndroidManifest.xml），测试用。
package apktest

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"unicode/utf16"
)

func le16(b *bytes.Buffer, v uint16) { _ = binary.Write(b, binary.LittleEndian, v) }
func le32(b *bytes.Buffer, v uint32) { _ = binary.Write(b, binary.LittleEndian, v) }

func stringPool(strs []string) []byte {
	var data bytes.Buffer
	offs := make([]uint32, len(strs))
	for i, s := range strs {
		offs[i] = uint32(data.Len())
		u := utf16.Encode([]rune(s))
		le16(&data, uint16(len(u)))
		for _, c := range u {
			le16(&data, c)
		}
		le16(&data, 0)
	}
	for data.Len()%4 != 0 {
		data.WriteByte(0)
	}
	hdr := 28
	start := hdr + 4*len(strs)
	var b bytes.Buffer
	le16(&b, 0x0001)
	le16(&b, uint16(hdr))
	le32(&b, uint32(start+data.Len()))
	le32(&b, uint32(len(strs)))
	le32(&b, 0)
	le32(&b, 0)
	le32(&b, uint32(start))
	le32(&b, 0)
	for _, o := range offs {
		le32(&b, o)
	}
	b.Write(data.Bytes())
	return b.Bytes()
}

type attr struct {
	name, raw uint32
	typ       byte
	data      uint32
}

func element(name uint32, attrs []attr) []byte {
	var b bytes.Buffer
	size := 16 + 20 + 20*len(attrs)
	le16(&b, 0x0102)
	le16(&b, 16)
	le32(&b, uint32(size))
	le32(&b, 1)
	le32(&b, 0xffffffff)
	le32(&b, 0xffffffff)
	le32(&b, name)
	le16(&b, 20)
	le16(&b, 20)
	le16(&b, uint16(len(attrs)))
	le16(&b, 0)
	le16(&b, 0)
	le16(&b, 0)
	for _, a := range attrs {
		le32(&b, 0xffffffff)
		le32(&b, a.name)
		le32(&b, a.raw)
		le16(&b, 8)
		b.WriteByte(0)
		b.WriteByte(a.typ)
		le32(&b, a.data)
	}
	return b.Bytes()
}

// Manifest 生成二进制 AndroidManifest.xml。
func Manifest(pkg string, versionCode int, versionName, label string) []byte {
	strs := []string{"versionCode", "versionName", "label", "package", "manifest", "application", pkg, versionName, label}
	pool := stringPool(strs)
	var rm bytes.Buffer
	le16(&rm, 0x0180)
	le16(&rm, 8)
	le32(&rm, 8+3*4)
	le32(&rm, 0x0101021b)
	le32(&rm, 0x0101021c)
	le32(&rm, 0x01010001)
	m := element(4, []attr{
		{name: 0, raw: 0xffffffff, typ: 0x10, data: uint32(versionCode)},
		{name: 1, raw: 7, typ: 0x03, data: 7},
		{name: 3, raw: 6, typ: 0x03, data: 6},
	})
	a := element(5, []attr{{name: 2, raw: 8, typ: 0x03, data: 8}})
	body := append(append(append(pool, rm.Bytes()...), m...), a...)
	var out bytes.Buffer
	le16(&out, 0x0003)
	le16(&out, 8)
	le32(&out, uint32(8+len(body)))
	out.Write(body)
	return out.Bytes()
}

// Build 生成 APK 字节；extra 用来让 sha256 不同。
func Build(pkg string, versionCode int, versionName, label, extra string) []byte {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("AndroidManifest.xml")
	_, _ = w.Write(Manifest(pkg, versionCode, versionName, label))
	w, _ = zw.Create("classes.dex")
	_, _ = w.Write([]byte("dex\n035\x00" + extra))
	_ = zw.Close()
	return buf.Bytes()
}
