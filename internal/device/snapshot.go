package device

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"sync"
	"time"

	"golang.org/x/image/draw"

	"github.com/VcStrong/device-cloud/internal/errs"
)

const snapTTL = 5 * time.Second

type snapEntry struct {
	at   time.Time
	data []byte
}

type snapCache struct {
	s        *Service
	mu       sync.Mutex
	entries  map[string]snapEntry
	inflight map[string]*sync.WaitGroup
}

func newSnapCache(s *Service) *snapCache {
	return &snapCache{s: s, entries: map[string]snapEntry{}, inflight: map[string]*sync.WaitGroup{}}
}

func (c *snapCache) get(ctx context.Context, id int64, width int) ([]byte, error) {
	if width <= 0 {
		width = 240
	}
	if width < 32 {
		width = 32
	}
	if width > 2048 {
		width = 2048
	}
	key := fmt.Sprintf("%d/%d", id, width)
	for {
		c.mu.Lock()
		if e, ok := c.entries[key]; ok && time.Since(e.at) < snapTTL {
			c.mu.Unlock()
			return e.data, nil
		}
		if wg, ok := c.inflight[key]; ok {
			c.mu.Unlock()
			wg.Wait()
			continue
		}
		wg := &sync.WaitGroup{}
		wg.Add(1)
		c.inflight[key] = wg
		c.mu.Unlock()

		data, err := c.capture(ctx, id, width)
		c.mu.Lock()
		delete(c.inflight, key)
		if err == nil {
			c.entries[key] = snapEntry{at: time.Now(), data: data}
		}
		c.mu.Unlock()
		wg.Done()
		return data, err
	}
}

func (c *snapCache) capture(ctx context.Context, id int64, width int) ([]byte, error) {
	t, err := c.s.Target(id)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := t.Client.ExecOut(ctx, t.AdbSerial, "screencap -p")
	if err != nil {
		return nil, errs.DeviceFailed("截屏失败：%v", err)
	}
	return ToJPEG(raw, width, 70)
}

// ToJPEG 把 PNG 缩放到指定宽度并编码为 JPEG。width<=0 保持原尺寸。
func ToJPEG(pngData []byte, width, quality int) ([]byte, error) {
	img, err := png.Decode(bytes.NewReader(pngData))
	if err != nil {
		return nil, errs.DeviceFailed("截屏数据无法解析")
	}
	b := img.Bounds()
	if width > 0 && width < b.Dx() {
		h := b.Dy() * width / b.Dx()
		dst := image.NewRGBA(image.Rect(0, 0, width, h))
		draw.ApproxBiLinear.Scale(dst, dst.Bounds(), img, b, draw.Src, nil)
		img = dst
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Capture 不走缓存的实时截图（快照模式 1–2 fps 用）。
func (s *Service) Capture(ctx context.Context, id int64, width int) ([]byte, error) {
	return s.snap.capture(ctx, id, width)
}
