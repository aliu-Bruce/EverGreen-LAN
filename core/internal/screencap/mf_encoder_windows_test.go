//go:build windows

package screencap

import "testing"

// 扫 Annex B 码流里的 NAL 类型集合。
func nalTypes(data []byte) map[int]bool {
	found := map[int]bool{}
	for i := 0; i+3 < len(data); i++ {
		var naluAt int
		if data[i] == 0 && data[i+1] == 0 && data[i+2] == 1 {
			naluAt = i + 3
		} else if data[i] == 0 && data[i+1] == 0 && data[i+2] == 0 && i+3 < len(data) && data[i+3] == 1 {
			naluAt = i + 4
		} else {
			continue
		}
		if naluAt < len(data) {
			found[int(data[naluAt]&0x1F)] = true
		}
	}
	return found
}

func synthIYUV(w, h, frame int) (y, u, v []byte) {
	y = make([]byte, w*h)
	u = make([]byte, (w/2)*(h/2))
	v = make([]byte, (w/2)*(h/2))
	for yy := 0; yy < h; yy++ {
		for xx := 0; xx < w; xx++ {
			y[yy*w+xx] = byte((xx + yy + frame*3) % 256)
		}
	}
	for i := range u {
		u[i] = 128
		v[i] = 128
	}
	return y, u, v
}

func TestMFH264Encode(t *testing.T) {
	enc, err := NewH264Encoder(640, 360, 30, 2_000_000)
	if err != nil {
		t.Skipf("encoder unavailable: %v", err)
	}
	defer enc.Close()

	var firstAU []byte
	idrCount := 0
	total := 0
	for f := 0; f < 35; f++ {
		y, u, v := synthIYUV(640, 360, f)
		aus, err := enc.Encode(y, u, v)
		if err != nil {
			t.Fatalf("frame %d encode: %v", f, err)
		}
		for _, au := range aus {
			total += len(au)
			if firstAU == nil {
				firstAU = au
			}
			if nalTypes(au)[5] {
				idrCount++
			}
		}
	}
	if firstAU == nil {
		t.Fatal("no AU produced in 35 frames")
	}
	types := nalTypes(firstAU)
	if !types[7] || !types[8] {
		t.Fatalf("first AU missing SPS/PPS, types=%v", types)
	}
	if idrCount == 0 {
		t.Fatal("no IDR slice in any AU")
	}
	t.Logf("total=%d bytes over 35 frames, IDR count=%d", total, idrCount)

	// 强制关键帧后应再出一个 IDR。
	enc.ForceKeyFrame()
	for f := 35; f < 50 && idrCount < 2; f++ {
		y, u, v := synthIYUV(640, 360, f)
		aus, err := enc.Encode(y, u, v)
		if err != nil {
			t.Fatalf("forced frame %d: %v", f, err)
		}
		for _, au := range aus {
			if nalTypes(au)[5] {
				idrCount++
			}
		}
	}
	if idrCount < 2 {
		t.Fatalf("forced keyframe not produced, IDR count=%d", idrCount)
	}
}
