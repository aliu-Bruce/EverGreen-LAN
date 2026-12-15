//go:build !windows

package voice

import "errors"

// 非 Windows 平台暂未接录音设备:通话信令可用,音频采集/播放明确报错。
// macOS/Linux 适配阶段再补对应实现。
type pcmDevice struct{}

func newPcmDevice() (*pcmDevice, error) {
	return nil, errors.New("voice: 当前平台暂不支持录音设备")
}

func (d *pcmDevice) startCapture(cb func(pcm []byte)) {}

func (d *pcmDevice) writePcm(pcm []byte) {}

func (d *pcmDevice) close() {}
