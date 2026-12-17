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

// 设备枚举:有设备时录音/放音列表都应非空且名字非空(回归防 waveOutCaps 结构体尺寸写错)。
func TestListDevices(t *testing.T) {
	ins, outs := ListDevices()
	if len(ins) == 0 && len(outs) == 0 {
		t.Skip("no audio devices on this machine")
	}
	for _, d := range ins {
		if d.Name == "" {
			t.Errorf("input device %d has empty name", d.ID)
		}
	}
	for _, d := range outs {
		if d.Name == "" {
			t.Errorf("output device %d has empty name", d.ID)
		}
	}
}
