//go:build windows

package screencap

import "testing"

func benchCapture(b *testing.B, w, q int) {
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		data, err := CaptureJPEG(w, q)
		if err != nil {
			b.Fatal(err)
		}
		if len(data) == 0 {
			b.Fatal("empty")
		}
	}
}

func BenchmarkCapture1280q55(b *testing.B) { benchCapture(b, 1280, 55) }
func BenchmarkCapture960q45(b *testing.B)  { benchCapture(b, 960, 45) }
func BenchmarkCaptureFullq55(b *testing.B) { benchCapture(b, 0, 55) }
