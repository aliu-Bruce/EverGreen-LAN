//go:build !windows

package screencap

// 非 Windows 平台暂未接屏幕采集(macOS 走 ScreenCaptureKit、Linux 走 PipeWire/X11,待适配阶段再补)。
func captureJPEG(maxWidth, quality int) ([]byte, error) {
	return nil, ErrUnsupported
}
