// Package screencap 负责屏幕采集:把主显示器画面压成 JPEG 帧。
// 屏幕查看(只读)专用:平台差异收在本包,上层只看到 CaptureJPEG。
package screencap

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"unsafe"
)

// ErrUnsupported 表示当前平台还没有屏幕采集实现。
var ErrUnsupported = errors.New("screencap: 当前平台暂不支持屏幕共享")

// CaptureJPEG 抓取一帧主屏幕,下采样到 maxWidth 像素宽后编码为 JPEG。
// maxWidth <= 0 表示不下采样;quality 为 JPEG 质量(1~100),越界自动修正。
func CaptureJPEG(maxWidth, quality int) ([]byte, error) {
	return captureJPEG(maxWidth, quality)
}

// CaptureIYUV 抓取一帧并返回 I420 平面(Y 全尺寸,U/V 各四分之一,尺寸为偶数),
// 供硬件 H.264 编码器直接入帧;maxWidth <= 0 表示不下采样。
func CaptureIYUV(maxWidth int) (y, u, v []byte, w, h int, err error) {
	return captureIYUV(maxWidth)
}

// DecodedFrame 是解码器吐出的一帧画面:要么是 I420 平面(Y/U/V),要么是 BGRA 行序像素。
type DecodedFrame struct {
	Y, U, V []byte
	BGRA    []byte
	W, H    int
}

// ToJPEG 把解码帧编码为 JPEG(JPEG 仍是我们送到界面的显示格式)。
// quality 越界时修正为 70。
func (f DecodedFrame) ToJPEG(quality int) ([]byte, error) {
	if quality <= 0 || quality > 100 {
		quality = 70
	}
	var img *image.YCbCr
	if f.BGRA != nil {
		// BGRA → RGBA 原地交换(副本上操作,不动解码器缓冲)。
		pix := append([]byte(nil), f.BGRA...)
		words := unsafe.Slice((*uint32)(unsafe.Pointer(&pix[0])), len(pix)/4)
		for i, v := range words {
			words[i] = (v & 0xFF00FF00) | ((v & 0x000000FF) << 16) | ((v >> 16) & 0x000000FF)
		}
		y, u, v := rgbaToPlanes(pix, f.W, f.H)
		img = planesToYCbCr(y, u, v, f.W, f.H)
	} else {
		img = planesToYCbCr(f.Y, f.U, f.V, f.W, f.H)
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("screencap: JPEG 编码失败: %w", err)
	}
	return buf.Bytes(), nil
}

// rgbaToPlanes 把 RGBA 像素紧凑转为 I420 三平面(Y 全尺寸,U/V 各四分之一)。
// 自建平面喂给 jpeg 编码器快速路径:对 NRGBA 调用 Encode 会逐像素走接口转换
// (一帧近百万次分配),定点整数两趟扫描只要几次毫秒。
func rgbaToPlanes(pix []byte, w, h int) (yPlane, uPlane, vPlane []byte) {
	cw := (w + 1) / 2
	ch := (h + 1) / 2
	yPlane = make([]byte, w*h)
	uPlane = make([]byte, cw*ch)
	vPlane = make([]byte, cw*ch)
	for yy := 0; yy < h; yy++ {
		srcRow := pix[yy*w*4:]
		dstRow := yPlane[yy*w:]
		for x := 0; x < w; x++ {
			s := srcRow[x*4:]
			r, g, b := int(s[0]), int(s[1]), int(s[2])
			dstRow[x] = byte((77*r + 150*g + 29*b) >> 8)
		}
	}
	for by := 0; by < ch; by++ {
		for bx := 0; bx < cw; bx++ {
			var sr, sg, sb, n int
			for dy := 0; dy < 2; dy++ {
				yy := by*2 + dy
				if yy >= h {
					break
				}
				row := pix[yy*w*4:]
				for dx := 0; dx < 2; dx++ {
					x := bx*2 + dx
					if x >= w {
						break
					}
					s := row[x*4:]
					sr += int(s[0])
					sg += int(s[1])
					sb += int(s[2])
					n++
				}
			}
			r, g, b := sr/n, sg/n, sb/n
			// BT.601:Cb = -0.169R -0.331G +0.5B +128;Cr = +0.5R -0.419G -0.081B +128(×256 定点)
			uPlane[by*cw+bx] = clampByte(128 + ((-43*r - 85*g + 128*b) >> 8))
			vPlane[by*cw+bx] = clampByte(128 + ((128*r - 107*g - 21*b) >> 8))
		}
	}
	return yPlane, uPlane, vPlane
}

// planesToYCbCr 把紧凑三平面装进 image.YCbCr(行拷贝,处理步幅)。
func planesToYCbCr(yPlane, uPlane, vPlane []byte, w, h int) *image.YCbCr {
	img := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	cw := (w + 1) / 2
	ch := (h + 1) / 2
	for yy := 0; yy < h; yy++ {
		copy(img.Y[yy*img.YStride:], yPlane[yy*w:yy*w+min(w, img.YStride)])
	}
	for yy := 0; yy < ch; yy++ {
		copy(img.Cb[yy*img.CStride:], uPlane[yy*cw:yy*cw+min(cw, img.CStride)])
		copy(img.Cr[yy*img.CStride:], vPlane[yy*cw:yy*cw+min(cw, img.CStride)])
	}
	return img
}

func clampByte(v int) byte {
	if v < 0 {
		return 0
	}
	if v > 255 {
		return 255
	}
	return byte(v)
}
