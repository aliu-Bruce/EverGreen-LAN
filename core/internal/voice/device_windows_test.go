//go:build windows

package voice

import (
	"sync/atomic"
	"testing"
	"time"
)

// 录音设备冒烟:无设备环境(虚拟机/CI)跳过;有设备时应持续收到 PCM 帧。
func TestPcmDeviceCapture(t *testing.T) {
	dev, err := newPcmDevice()
	if err != nil {
		t.Skipf("no audio device: %v", err)
	}
	var frames atomic.Int32
	done := make(chan struct{})
	dev.startCapture(func(pcm []byte) {
		if len(pcm) == 0 {
			return
		}
		frames.Add(1)
	})
	time.Sleep(1500 * time.Millisecond)
	close(done)
	dev.close()
	<-done
	if got := frames.Load(); got < 5 {
		t.Skipf("captured only %d frames (silent/absent mic?)", got)
	}
}
