// Package screencap 负责屏幕采集:把主显示器画面压成 JPEG 帧。
// 屏幕查看(只读)专用:平台差异收在本包,上层只看到 CaptureJPEG。
package screencap

import "errors"

// ErrUnsupported 表示当前平台还没有屏幕采集实现。
var ErrUnsupported = errors.New("screencap: 当前平台暂不支持屏幕共享")

// CaptureJPEG 抓取一帧主屏幕,下采样到 maxWidth 像素宽后编码为 JPEG。
// maxWidth <= 0 表示不下采样;quality 为 JPEG 质量(1~100),越界自动修正。
func CaptureJPEG(maxWidth, quality int) ([]byte, error) {
	return captureJPEG(maxWidth, quality)
}
