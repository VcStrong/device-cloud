package apk

import (
	"archive/zip"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf16"
)

// Info APK 基本信息。
type Info struct {
	Package     string
	VersionName string
	VersionCode int64
	Label       string
}

// 属性的资源 ID（混淆过的 manifest 里属性名可能为空，靠资源 ID 识别）。
const (
	attrLabel       = 0x01010001
	attrVersionCode = 0x0101021b
	attrVersionName = 0x0101021c
)

// ParseAPK 纯 Go 解析 APK：AndroidManifest.xml（二进制 XML）+ resources.arsc（解析 label 引用）。
func ParseAPK(path string) (*Info, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, errors.New("不是合法的 APK（无法按 zip 打开）")
	}
	defer zr.Close()
	var manifest, arsc []byte
	for _, f := range zr.File {
		switch f.Name {
		case "AndroidManifest.xml":
			manifest, err = readZip(f, 16<<20)
		case "resources.arsc":
			arsc, _ = readZip(f, 64<<20)
		}
		if err != nil {
			return nil, err
		}
	}
	if manifest == nil {
		return nil, errors.New("不是合法的 APK（缺少 AndroidManifest.xml）")
	}
	info, labelRef, err := parseManifest(manifest)
	if err != nil {
		return nil, fmt.Errorf("不是合法的 APK（%v）", err)
	}
	if info.Package == "" {
		return nil, errors.New("不是合法的 APK（没有包名）")
	}
	if info.Label == "" && labelRef != 0 && arsc != nil {
		info.Label = resolveString(arsc, labelRef)
	}
	if info.Label == "" {
		info.Label = info.Package
	}
	return info, nil
}

func readZip(f *zip.File, max int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, max))
}

type stringPool struct {
	strs []string
}

func parseStringPool(b []byte) (*stringPool, error) {
	if len(b) < 28 {
		return nil, errors.New("string pool too short")
	}
	hdrSize := int(binary.LittleEndian.Uint16(b[2:]))
	count := int(binary.LittleEndian.Uint32(b[8:]))
	flags := binary.LittleEndian.Uint32(b[16:])
	strStart := int(binary.LittleEndian.Uint32(b[20:]))
	utf8 := flags&(1<<8) != 0
	if count > 1<<20 {
		return nil, errors.New("too many strings")
	}
	sp := &stringPool{strs: make([]string, count)}
	for i := 0; i < count; i++ {
		off := hdrSize + i*4
		if off+4 > len(b) {
			break
		}
		so := strStart + int(binary.LittleEndian.Uint32(b[off:]))
		if so >= len(b) {
			continue
		}
		if utf8 {
			p := so
			_, n := decLen8(b, p) // utf16 长度
			p += n
			l, n := decLen8(b, p)
			p += n
			if p+l <= len(b) {
				sp.strs[i] = string(b[p : p+l])
			}
		} else {
			l, n := decLen16(b, so)
			p := so + n
			if p+l*2 <= len(b) {
				u := make([]uint16, l)
				for j := 0; j < l; j++ {
					u[j] = binary.LittleEndian.Uint16(b[p+j*2:])
				}
				sp.strs[i] = string(utf16.Decode(u))
			}
		}
	}
	return sp, nil
}

func decLen8(b []byte, p int) (int, int) {
	if p >= len(b) {
		return 0, 1
	}
	l := int(b[p])
	if l&0x80 != 0 && p+1 < len(b) {
		return (l&0x7f)<<8 | int(b[p+1]), 2
	}
	return l, 1
}

func decLen16(b []byte, p int) (int, int) {
	if p+2 > len(b) {
		return 0, 2
	}
	l := int(binary.LittleEndian.Uint16(b[p:]))
	if l&0x8000 != 0 && p+4 <= len(b) {
		return (l&0x7fff)<<16 | int(binary.LittleEndian.Uint16(b[p+2:])), 4
	}
	return l, 2
}

func (sp *stringPool) get(i uint32) string {
	if sp == nil || int(i) >= len(sp.strs) {
		return ""
	}
	return sp.strs[i]
}

// parseManifest 解析二进制 XML，取 manifest 的 package / versionCode / versionName 与 application 的 label。
func parseManifest(b []byte) (*Info, uint32, error) {
	if len(b) < 8 || binary.LittleEndian.Uint16(b) != 0x0003 {
		return nil, 0, errors.New("manifest 格式错误")
	}
	info := &Info{}
	var labelRef uint32
	var pool *stringPool
	var resMap []uint32
	off := int(binary.LittleEndian.Uint16(b[2:]))
	for off+8 <= len(b) {
		typ := binary.LittleEndian.Uint16(b[off:])
		hsz := int(binary.LittleEndian.Uint16(b[off+2:]))
		size := int(binary.LittleEndian.Uint32(b[off+4:]))
		if size < 8 || off+size > len(b) {
			break
		}
		chunk := b[off : off+size]
		switch typ {
		case 0x0001:
			pool, _ = parseStringPool(chunk)
		case 0x0180:
			for p := hsz; p+4 <= len(chunk); p += 4 {
				resMap = append(resMap, binary.LittleEndian.Uint32(chunk[p:]))
			}
		case 0x0102: // start element
			if len(chunk) < hsz+20 {
				break
			}
			ext := chunk[hsz:]
			name := pool.get(binary.LittleEndian.Uint32(ext[4:]))
			attrStart := int(binary.LittleEndian.Uint16(ext[8:]))
			attrSize := int(binary.LittleEndian.Uint16(ext[10:]))
			attrCount := int(binary.LittleEndian.Uint16(ext[12:]))
			if name != "manifest" && name != "application" {
				break
			}
			for i := 0; i < attrCount; i++ {
				a := ext[attrStart+i*attrSize:]
				if len(a) < 20 {
					break
				}
				nameIdx := binary.LittleEndian.Uint32(a[4:])
				raw := binary.LittleEndian.Uint32(a[8:])
				dtype := a[15]
				data := binary.LittleEndian.Uint32(a[16:])
				aname := pool.get(nameIdx)
				var resID uint32
				if int(nameIdx) < len(resMap) {
					resID = resMap[nameIdx]
				}
				str := func() string {
					if raw != 0xffffffff {
						return pool.get(raw)
					}
					if dtype == 0x03 {
						return pool.get(data)
					}
					return ""
				}
				switch {
				case name == "manifest" && aname == "package":
					info.Package = str()
				case name == "manifest" && (resID == attrVersionCode || aname == "versionCode"):
					if dtype >= 0x10 && dtype <= 0x1f {
						info.VersionCode = int64(data)
					} else if v := str(); v != "" {
						fmt.Sscan(v, &info.VersionCode)
					}
				case name == "manifest" && (resID == attrVersionName || aname == "versionName"):
					info.VersionName = str()
				case name == "application" && (resID == attrLabel || aname == "label"):
					if dtype == 0x01 {
						labelRef = data
					} else {
						info.Label = str()
					}
				}
			}
		}
		off += size
	}
	return info, labelRef, nil
}

// resolveString 在 resources.arsc 里找资源 ID 对应的字符串（取第一个配置，通常是默认语言）。
func resolveString(b []byte, ref uint32) (out string) {
	defer func() {
		if recover() != nil {
			out = ""
		}
	}()
	if len(b) < 12 || binary.LittleEndian.Uint16(b) != 0x0002 {
		return ""
	}
	pkgID := ref >> 24
	typeID := (ref >> 16) & 0xff
	entryID := ref & 0xffff
	var global *stringPool
	off := int(binary.LittleEndian.Uint16(b[2:]))
	for off+8 <= len(b) {
		typ := binary.LittleEndian.Uint16(b[off:])
		size := int(binary.LittleEndian.Uint32(b[off+4:]))
		if size < 8 || off+size > len(b) {
			return ""
		}
		chunk := b[off : off+size]
		switch typ {
		case 0x0001:
			global, _ = parseStringPool(chunk)
		case 0x0200: // package
			if binary.LittleEndian.Uint32(chunk[8:]) != pkgID {
				break
			}
			phs := int(binary.LittleEndian.Uint16(chunk[2:]))
			p := phs
			var zhFallback string
			for p+8 <= len(chunk) {
				ct := binary.LittleEndian.Uint16(chunk[p:])
				chs := int(binary.LittleEndian.Uint16(chunk[p+2:]))
				cs := int(binary.LittleEndian.Uint32(chunk[p+4:]))
				if cs < 8 || p+cs > len(chunk) {
					break
				}
				c := chunk[p : p+cs]
				if ct == 0x0201 && uint32(c[8]) == typeID { // RES_TABLE_TYPE_TYPE
					entryCount := binary.LittleEndian.Uint32(c[12:])
					entriesStart := int(binary.LittleEndian.Uint32(c[16:]))
					flags := c[9]
					// config：language 在 config 结构偏移 8 处（size(4) mcc(2) mnc(2) language(2)）
					lang := string(c[20+8 : 20+10])
					if entryID < entryCount && flags&0x01 == 0 { // 非 sparse
						var eo uint32
						if flags&0x02 != 0 { // FLAG_OFFSET16
							o16 := binary.LittleEndian.Uint16(c[chs+int(entryID)*2:])
							eo = uint32(o16) * 4
							if o16 == 0xffff {
								eo = 0xffffffff
							}
						} else {
							eo = binary.LittleEndian.Uint32(c[chs+int(entryID)*4:])
						}
						if eo != 0xffffffff {
							e := c[entriesStart+int(eo):]
							esize := int(binary.LittleEndian.Uint16(e))
							eflags := binary.LittleEndian.Uint16(e[2:])
							if eflags&0x0001 == 0 { // 简单值
								v := e[esize:]
								if v[3] == 0x03 {
									s := global.get(binary.LittleEndian.Uint32(v[4:]))
									if lang == "\x00\x00" && s != "" {
										return s
									}
									if zhFallback == "" || strings.HasPrefix(lang, "zh") {
										zhFallback = s
									}
								}
							}
						}
					}
				}
				p += cs
			}
			return zhFallback
		}
		off += size
	}
	return ""
}
