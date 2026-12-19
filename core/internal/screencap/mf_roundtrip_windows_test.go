//go:build windows

package screencap

import (
	"bytes"
	"image"
	_ "image/jpeg"
	"testing"
)

// 编码→解码往返:合成帧喂编码器,访问单元喂解码器,应解出同尺寸帧并能转 JPEG。
func TestMFH264RoundTrip(t *testing.T) {
	enc, err := NewH264Encoder(640, 360, 30, 2_000_000)
	if err != nil {
		t.Skipf("encoder unavailable: %v", err)
	}
	defer enc.Close()
	dec, err := NewH264Decoder()
	if err != nil {
		t.Skipf("decoder unavailable: %v", err)
	}
	defer dec.Close()

	decoded := 0
	var sample DecodedFrame
	for f := 0; f < 80; f++ {
		y, u, v := synthIYUV(640, 360, f)
		aus, err := enc.Encode(y, u, v)
		if err != nil {
			t.Fatalf("encode %d: %v", f, err)
		}
		for _, au := range aus {
			frames, err := dec.Decode(au)
			if err != nil {
				t.Fatalf("decode %d: %v", f, err)
			}
			for _, fr := range frames {
				decoded++
				sample = fr
			}
		}
	}
	if decoded == 0 {
		t.Fatal("no frames decoded in 80 input frames")
	}
	if sample.W != 640 || sample.H != 360 {
		t.Fatalf("decoded size = %dx%d, want 640x360", sample.W, sample.H)
	}
	jpg, err := sample.ToJPEG(70)
	if err != nil {
		t.Fatalf("ToJPEG: %v", err)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(jpg))
	if err != nil || format != "jpeg" {
		t.Fatalf("jpeg decode: %v (%s)", err, format)
	}
	if cfg.Width != 640 || cfg.Height != 360 {
		t.Fatalf("jpeg size %dx%d", cfg.Width, cfg.Height)
	}
	t.Logf("decoded %d frames, jpeg %d bytes", decoded, len(jpg))
}
