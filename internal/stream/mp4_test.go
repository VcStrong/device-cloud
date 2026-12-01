package stream

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseSPSAndMP4(t *testing.T) {
	raw, err := os.ReadFile("testdata/sample.h264")
	if err != nil {
		t.Skip("no sample")
	}
	nals := SplitNALs(raw)
	var sps []byte
	for _, n := range nals {
		if NALType(n) == 7 {
			sps = n
			break
		}
	}
	w, h, err := ParseSPS(sps)
	if err != nil || w != 360 || h != 640 {
		t.Fatalf("sps %dx%d %v", w, h, err)
	}
	out := filepath.Join(t.TempDir(), "a.mp4")
	m, err := NewMP4Writer(out)
	if err != nil {
		t.Fatal(err)
	}
	var pts int64
	for _, n := range nals {
		au := append([]byte{0, 0, 0, 1}, n...)
		switch NALType(n) {
		case 7, 8:
			if err := m.Write(au, 0, true); err != nil {
				t.Fatal(err)
			}
		case 1, 5:
			if err := m.Write(au, pts, false); err != nil {
				t.Fatal(err)
			}
			pts += 33333
		}
	}
	if m.Samples() != 60 {
		t.Fatalf("samples %d", m.Samples())
	}
	if err := m.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("no ffprobe")
	}
	b, err := exec.Command("ffprobe", "-v", "error", "-count_frames", "-show_entries", "stream=width,height,nb_read_frames,codec_name", "-of", "csv=p=0", out).CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe: %v %s", err, b)
	}
	if got := strings.TrimSpace(string(b)); got != "h264,360,640,60" {
		t.Fatalf("ffprobe got %q", got)
	}
}
