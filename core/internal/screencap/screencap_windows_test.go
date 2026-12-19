//go:build windows

package screencap

import (
	"bytes"
	"image"
	_ "image/jpeg"
	"testing"
)

// 真采集冒烟:有显示器时应拿到可解码的 JPEG 且宽度不超上限;无显示会话跳过。
func TestCaptureJPEG(t *testing.T) {
	b, err := CaptureJPEG(640, 55)
	if err != nil {
		t.Skipf("capture unavailable: %v", err)
	}
	if len(b) == 0 {
		t.Fatal("empty jpeg")
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || format != "jpeg" {
		t.Fatalf("decode config: %v (%s)", err, format)
	}
	if cfg.Width <= 0 || cfg.Width > 640 || cfg.Height <= 0 {
		t.Fatalf("unexpected size %dx%d", cfg.Width, cfg.Height)
	}
}
