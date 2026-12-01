package stream

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"os"
)

// MP4Writer 把 H.264 Annex-B 访问单元封装成 MP4（REQ-010）。纯 Go，不依赖 ffmpeg。
// 布局：ftyp | mdat(64 位长度，边写边追加) | moov（结束时写在末尾）。
type MP4Writer struct {
	f        *os.File
	w        *bufio.Writer
	mdatPos  int64
	offset   int64
	sps, pps []byte
	width    int
	height   int

	sizes   []uint32
	offsets []uint64
	pts     []int64
	keys    []uint32
	started bool
}

func NewMP4Writer(path string) (*MP4Writer, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	m := &MP4Writer{f: f, w: bufio.NewWriterSize(f, 1<<20)}
	ftyp := box("ftyp", cat([]byte("isom"), u32(0x200), []byte("isomiso2avc1mp41")))
	m.w.Write(ftyp)
	m.mdatPos = int64(len(ftyp))
	// mdat largesize 头：size=1, type, 64 位长度（结束时回填）
	m.w.Write(cat(u32(1), []byte("mdat"), u64(0)))
	m.offset = m.mdatPos + 16
	return m, nil
}

// Samples 已写入的帧数。
func (m *MP4Writer) Samples() int { return len(m.sizes) }

// Write 写一个访问单元（Annex-B），ptsUs 为微秒时间戳。config 包（SPS/PPS）只更新参数集。
func (m *MP4Writer) Write(data []byte, ptsUs int64, config bool) error {
	nals := SplitNALs(data)
	var payload []byte
	key := false
	for _, n := range nals {
		switch NALType(n) {
		case 7:
			m.sps = append([]byte(nil), n...)
			if w, h, err := ParseSPS(n); err == nil && m.width == 0 {
				m.width, m.height = w, h
			}
		case 8:
			m.pps = append([]byte(nil), n...)
		case 5:
			key = true
		}
		if config {
			continue
		}
		payload = append(payload, u32(uint32(len(n)))...)
		payload = append(payload, n...)
	}
	if config || len(payload) == 0 {
		return nil
	}
	if !m.started {
		if !key || m.sps == nil || m.pps == nil {
			return nil // 等第一个关键帧
		}
		m.started = true
	}
	if key && m.sps != nil && m.pps != nil {
		// 关键帧前带上参数集（旋转后分辨率变化也能解码）
		ps := cat(u32(uint32(len(m.sps))), m.sps, u32(uint32(len(m.pps))), m.pps)
		payload = append(ps, payload...)
	}
	if _, err := m.w.Write(payload); err != nil {
		return err
	}
	m.offsets = append(m.offsets, uint64(m.offset))
	m.sizes = append(m.sizes, uint32(len(payload)))
	m.pts = append(m.pts, ptsUs)
	if key {
		m.keys = append(m.keys, uint32(len(m.sizes)))
	}
	m.offset += int64(len(payload))
	return nil
}

// Close 写 moov 并回填 mdat 长度。没有任何帧时返回错误（文件删除）。
func (m *MP4Writer) Close() error {
	if len(m.sizes) == 0 {
		m.w.Flush()
		name := m.f.Name()
		m.f.Close()
		os.Remove(name)
		return errors.New("录屏没有收到视频帧")
	}
	const ts = 90000
	n := len(m.sizes)
	durs := make([]uint32, n)
	var total uint64
	for i := 0; i < n; i++ {
		var d int64
		if i+1 < n {
			d = (m.pts[i+1] - m.pts[i]) * ts / 1_000_000
		}
		if d <= 0 {
			d = ts / 30
			if i > 0 && durs[i-1] > 0 {
				d = int64(durs[i-1])
			}
		}
		durs[i] = uint32(d)
		total += uint64(d)
	}
	moov := m.moov(durs, total, ts)
	if _, err := m.w.Write(moov); err != nil {
		return err
	}
	if err := m.w.Flush(); err != nil {
		return err
	}
	mdatSize := uint64(m.offset - m.mdatPos)
	if _, err := m.f.WriteAt(u64(mdatSize), m.mdatPos+8); err != nil {
		return err
	}
	return m.f.Close()
}

func (m *MP4Writer) moov(durs []uint32, total uint64, ts uint32) []byte {
	movieDur := total * 1000 / uint64(ts)
	matrix := cat(u32(0x00010000), u32(0), u32(0), u32(0), u32(0x00010000), u32(0), u32(0), u32(0), u32(0x40000000))
	mvhd := fullbox("mvhd", 0, 0, cat(u32(0), u32(0), u32(1000), u32(uint32(movieDur)), u32(0x00010000), u16(0x0100), make([]byte, 10), matrix, make([]byte, 24), u32(2)))
	w, h := m.width, m.height
	tkhd := fullbox("tkhd", 0, 3, cat(u32(0), u32(0), u32(1), u32(0), u32(uint32(movieDur)), make([]byte, 8), u16(0), u16(0), u16(0), u16(0), matrix, u32(uint32(w)<<16), u32(uint32(h)<<16)))
	mdhd := fullbox("mdhd", 0, 0, cat(u32(0), u32(0), u32(ts), u32(uint32(total)), u16(0x55c4), u16(0)))
	hdlr := fullbox("hdlr", 0, 0, cat(u32(0), []byte("vide"), make([]byte, 12), []byte("VideoHandler\x00")))
	vmhd := fullbox("vmhd", 0, 1, make([]byte, 8))
	dinf := box("dinf", fullbox("dref", 0, 0, cat(u32(1), fullbox("url ", 0, 1, nil))))

	avcC := box("avcC", cat([]byte{1, m.sps[1], m.sps[2], m.sps[3], 0xff, 0xe1}, u16(uint16(len(m.sps))), m.sps, []byte{1}, u16(uint16(len(m.pps))), m.pps))
	compressor := make([]byte, 32)
	avc1 := box("avc1", cat(make([]byte, 6), u16(1), u16(0), u16(0), make([]byte, 12), u16(uint16(w)), u16(uint16(h)),
		u32(0x00480000), u32(0x00480000), u32(0), u16(1), compressor, u16(0x18), u16(0xffff), avcC))
	stsd := fullbox("stsd", 0, 0, cat(u32(1), avc1))

	// stts：相同时长合并
	var stts []byte
	cnt := 0
	for i := 0; i < len(durs); {
		j := i
		for j < len(durs) && durs[j] == durs[i] {
			j++
		}
		stts = append(stts, cat(u32(uint32(j-i)), u32(durs[i]))...)
		cnt++
		i = j
	}
	sttsBox := fullbox("stts", 0, 0, cat(u32(uint32(cnt)), stts))
	stss := make([]byte, 0, 4+4*len(m.keys))
	stss = append(stss, u32(uint32(len(m.keys)))...)
	for _, k := range m.keys {
		stss = append(stss, u32(k)...)
	}
	stssBox := fullbox("stss", 0, 0, stss)
	stsz := cat(u32(0), u32(uint32(len(m.sizes))))
	for _, s := range m.sizes {
		stsz = append(stsz, u32(s)...)
	}
	stszBox := fullbox("stsz", 0, 0, stsz)
	stscBox := fullbox("stsc", 0, 0, cat(u32(1), u32(1), u32(1), u32(1)))
	co64 := u32(uint32(len(m.offsets)))
	for _, o := range m.offsets {
		co64 = append(co64, u64(o)...)
	}
	co64Box := fullbox("co64", 0, 0, co64)
	stbl := box("stbl", cat(stsd, sttsBox, stssBox, stszBox, stscBox, co64Box))
	minf := box("minf", cat(vmhd, dinf, stbl))
	mdia := box("mdia", cat(mdhd, hdlr, minf))
	trak := box("trak", cat(tkhd, mdia))
	return box("moov", cat(mvhd, trak))
}

func box(typ string, payload []byte) []byte {
	return cat(u32(uint32(8+len(payload))), []byte(typ), payload)
}

func fullbox(typ string, version byte, flags uint32, payload []byte) []byte {
	return box(typ, cat([]byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}, payload))
}

func cat(parts ...[]byte) []byte {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	out := make([]byte, 0, n)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func u16(v uint16) []byte { b := make([]byte, 2); binary.BigEndian.PutUint16(b, v); return b }
func u32(v uint32) []byte { b := make([]byte, 4); binary.BigEndian.PutUint32(b, v); return b }
func u64(v uint64) []byte { b := make([]byte, 8); binary.BigEndian.PutUint64(b, v); return b }

var _ io.Closer = (*os.File)(nil)
