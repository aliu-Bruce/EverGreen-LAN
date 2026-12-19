//go:build windows

package music

import (
	"math"
	"testing"
)

// AAC 编解码往返:正弦波帧进、解码 PCM 出,能量应保持在合理范围。
func TestAACRoundTrip(t *testing.T) {
	enc, err := NewAACEncoder(SampleRate, Channels, 128_000)
	if err != nil {
		t.Skipf("encoder unavailable: %v", err)
	}
	defer enc.Close()
	dec, err := NewAACDecoder()
	if err != nil {
		t.Skipf("decoder unavailable: %v", err)
	}
	defer dec.Close()
	t.Logf("decoder outFloat=%v", dec.impl.outFloat)

	decoded := 0
	var rms float64
	count := 0
	for f := 0; f < 60; f++ {
		pcm := make([]float32, FrameSamples*Channels)
		for i := 0; i < FrameSamples; i++ {
			v := float32(0.5 * math.Sin(2*math.Pi*440*float64(f*FrameSamples+i)/SampleRate))
			pcm[i*Channels] = v
			pcm[i*Channels+1] = v
		}
		aus, err := enc.Encode(pcm)
		if err != nil {
			t.Fatalf("encode %d: %v", f, err)
		}
		for _, au := range aus {
			if len(au) == 0 {
				continue
			}
			if f < 3 {
				t.Logf("AU from frame %d: %d bytes head=% x", f, len(au), au[:min(8, len(au))])
			}
			out, err := dec.Decode(au)
			if err != nil {
				t.Fatalf("decode %d: %v", f, err)
			}
			if decoded == 0 && len(out) >= 8 {
				t.Logf("first decoded samples (n=%d): %v", len(out), out[:8])
			}
			if decoded < 20000 && decoded+len(out) >= 20000 && len(out) >= 8 {
				off := 20000 - decoded
				t.Logf("mid decoded samples: %v", out[off:off+8])
			}
			for _, s := range out {
				rms += float64(s) * float64(s)
				count++
			}
			decoded += len(out)
		}
	}
	if decoded == 0 {
		t.Fatal("no samples decoded in 60 frames")
	}
	rms = math.Sqrt(rms / float64(count))
	if rms < 0.05 || rms > 0.6 {
		t.Fatalf("decoded RMS out of range: %f (count=%d)", rms, count)
	}
	t.Logf("decoded %d samples, rms=%.4f", decoded, rms)

	// 播放器冒烟:能开就塞一小块再关;无设备则跳过。
	p, err := NewPlayer()
	if err != nil {
		t.Skipf("player unavailable: %v", err)
	}
	p.Enqueue(FloatToPCM16(make([]float32, 2048)))
	p.Close()
}
