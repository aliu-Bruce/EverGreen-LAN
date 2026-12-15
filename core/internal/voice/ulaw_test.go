package voice

import "testing"

// 已知向量(G.711 标准):静音、正满幅、正向最大值、负满幅。
func TestMuLawVectors(t *testing.T) {
	cases := []struct {
		pcm int16
		mu  byte
	}{
		{0, 0xFF},
		{32767, 0x80},
		{-32768, 0x00},
	}
	for _, c := range cases {
		if got := EncodeMuLaw(c.pcm); got != c.mu {
			t.Errorf("Encode(%d) = %#02x, want %#02x", c.pcm, got, c.mu)
		}
	}
	if got := DecodeMuLaw(0xFF); got != 0 {
		t.Errorf("Decode(0xFF) = %d, want 0", got)
	}
	if got := DecodeMuLaw(0x80); got != 32124 {
		t.Errorf("Decode(0x80) = %d, want 32124", got)
	}
	if got := DecodeMuLaw(0x00); got != -32124 {
		t.Errorf("Decode(0x00) = %d, want -32124", got)
	}
}

// 往返:符号保持,大幅值误差在分段量化范围内。
func TestMuLawRoundTrip(t *testing.T) {
	for _, s := range []int16{-20000, -5000, -1000, -100, 100, 1000, 5000, 20000} {
		back := DecodeMuLaw(EncodeMuLaw(s))
		if (s > 0) != (back > 0) && s != 0 {
			t.Errorf("roundtrip(%d) sign lost: %d", s, back)
		}
		diff := int(back) - int(s)
		if diff < 0 {
			diff = -diff
		}
		if diff > 2500 {
			t.Errorf("roundtrip(%d) = %d, error too large", s, back)
		}
	}
	// 帧编解码长度对齐。
	pcm := make([]byte, 320)
	for i := range pcm {
		pcm[i] = byte(i)
	}
	if got := EncodeFrame(pcm); len(got) != 160 {
		t.Errorf("EncodeFrame len = %d, want 160", len(got))
	}
	if got := DecodeFrame(make([]byte, 160)); len(got) != 320 {
		t.Errorf("DecodeFrame len = %d, want 320", len(got))
	}
}
