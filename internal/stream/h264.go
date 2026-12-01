package stream

import "errors"

// SplitNALs 把 Annex-B 字节流切成 NAL 单元（不含起始码）。
func SplitNALs(b []byte) [][]byte {
	var out [][]byte
	start := -1
	i := 0
	for i+2 < len(b) {
		if b[i] == 0 && b[i+1] == 0 && (b[i+2] == 1 || (i+3 < len(b) && b[i+2] == 0 && b[i+3] == 1)) {
			sc := 3
			if b[i+2] == 0 {
				sc = 4
			}
			if start >= 0 {
				out = append(out, trimTrailingZeros(b[start:i]))
			}
			i += sc
			start = i
			continue
		}
		i++
	}
	if start >= 0 && start < len(b) {
		out = append(out, b[start:])
	} else if start < 0 && len(b) > 0 {
		out = append(out, b) // 没有起始码，当成一个 NAL
	}
	return out
}

func trimTrailingZeros(b []byte) []byte {
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return b
}

// NALType H.264 NAL 类型（7=SPS，8=PPS，5=IDR）。
func NALType(n []byte) int {
	if len(n) == 0 {
		return -1
	}
	return int(n[0] & 0x1f)
}

type bitReader struct {
	b   []byte
	pos int
}

func (r *bitReader) u1() (uint, error) {
	if r.pos >= len(r.b)*8 {
		return 0, errors.New("eof")
	}
	v := (r.b[r.pos/8] >> (7 - uint(r.pos%8))) & 1
	r.pos++
	return uint(v), nil
}

func (r *bitReader) u(n int) (uint, error) {
	var v uint
	for i := 0; i < n; i++ {
		b, err := r.u1()
		if err != nil {
			return 0, err
		}
		v = v<<1 | b
	}
	return v, nil
}

func (r *bitReader) ue() (uint, error) {
	zeros := 0
	for {
		b, err := r.u1()
		if err != nil {
			return 0, err
		}
		if b == 1 {
			break
		}
		zeros++
		if zeros > 31 {
			return 0, errors.New("bad ue")
		}
	}
	v, err := r.u(zeros)
	return (1<<uint(zeros) - 1) + v, err
}

func (r *bitReader) se() (int, error) {
	v, err := r.ue()
	if err != nil {
		return 0, err
	}
	if v&1 == 1 {
		return int((v + 1) / 2), nil
	}
	return -int(v / 2), nil
}

func unescapeRBSP(b []byte) []byte {
	out := make([]byte, 0, len(b))
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, c)
	}
	return out
}

// ParseSPS 从 SPS NAL（含 NAL 头）解析画面宽高。
func ParseSPS(nal []byte) (width, height int, err error) {
	if len(nal) < 4 || NALType(nal) != 7 {
		return 0, 0, errors.New("not sps")
	}
	r := &bitReader{b: unescapeRBSP(nal[1:])}
	profile, _ := r.u(8)
	_, _ = r.u(8) // constraint flags
	_, _ = r.u(8) // level
	if _, err := r.ue(); err != nil {
		return 0, 0, err
	}
	chroma := uint(1)
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		chroma, _ = r.ue()
		if chroma == 3 {
			_, _ = r.u1()
		}
		_, _ = r.ue() // bit_depth_luma
		_, _ = r.ue() // bit_depth_chroma
		_, _ = r.u1() // qpprime
		scaling, _ := r.u1()
		if scaling == 1 {
			n := 8
			if chroma == 3 {
				n = 12
			}
			for i := 0; i < n; i++ {
				present, _ := r.u1()
				if present == 1 {
					size := 16
					if i >= 6 {
						size = 64
					}
					last, next := 8, 8
					for j := 0; j < size; j++ {
						if next != 0 {
							d, err := r.se()
							if err != nil {
								return 0, 0, err
							}
							next = (last + d + 256) % 256
						}
						if next != 0 {
							last = next
						}
					}
				}
			}
		}
	}
	_, _ = r.ue() // log2_max_frame_num
	poc, _ := r.ue()
	switch poc {
	case 0:
		_, _ = r.ue()
	case 1:
		_, _ = r.u1()
		_, _ = r.se()
		_, _ = r.se()
		n, _ := r.ue()
		for i := uint(0); i < n; i++ {
			_, _ = r.se()
		}
	}
	_, _ = r.ue() // max_num_ref_frames
	_, _ = r.u1() // gaps
	wm, _ := r.ue()
	hm, _ := r.ue()
	fmo, err := r.u1()
	if err != nil {
		return 0, 0, err
	}
	if fmo == 0 {
		_, _ = r.u1()
	}
	_, _ = r.u1() // direct_8x8
	crop, _ := r.u1()
	var cl, cr, ct, cb uint
	if crop == 1 {
		cl, _ = r.ue()
		cr, _ = r.ue()
		ct, _ = r.ue()
		cb, err = r.ue()
		if err != nil {
			return 0, 0, err
		}
	}
	ux, uy := 1, int(2-fmo)
	switch chroma {
	case 1:
		ux, uy = 2, 2*int(2-fmo)
	case 2:
		ux, uy = 2, int(2-fmo)
	}
	width = int(wm+1)*16 - ux*int(cl+cr)
	height = int(2-fmo)*int(hm+1)*16 - uy*int(ct+cb)
	return width, height, nil
}
