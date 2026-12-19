//go:build windows

package screencap

import (
	"bytes"
	"fmt"
	"image/jpeg"
	"syscall"
	"unsafe"
)

var (
	user32               = syscall.NewLazyDLL("user32.dll")
	gdi32                = syscall.NewLazyDLL("gdi32.dll")
	procGetDC            = user32.NewProc("GetDC")
	procReleaseDC        = user32.NewProc("ReleaseDC")
	procGetSystemMetrics = user32.NewProc("GetSystemMetrics")
	procCreateCompatDC   = gdi32.NewProc("CreateCompatibleDC")
	procCreateCompatBmp  = gdi32.NewProc("CreateCompatibleBitmap")
	procSelectObject     = gdi32.NewProc("SelectObject")
	procDeleteObject     = gdi32.NewProc("DeleteObject")
	procDeleteDC         = gdi32.NewProc("DeleteDC")
	procBitBlt           = gdi32.NewProc("BitBlt")
	procStretchBlt       = gdi32.NewProc("StretchBlt")
	procSetStretchMode   = gdi32.NewProc("SetStretchBltMode")
	procGetDIBits        = gdi32.NewProc("GetDIBits")
)

const (
	smCXScreen   = 0
	smCYScreen   = 1
	srcCopy      = 0x00CC0020
	captureBlnk  = 0x40000000 // 捕获光标区域外的内容(桌面截图惯例)
	dibRGBColors = 0
)

// BITMAPINFOHEADER:32 位顶向下位图(GetDIBits 用)。
type bitmapInfoHeader struct {
	Size         uint32
	Width        int32
	Height       int32 // 负值 = 顶向下、行内不倒序
	Planes       uint16
	BitCount     uint16
	Compression  uint32
	SizeImage    uint32
	XPels        int32
	YPels        int32
	ClrUsed      uint32
	ClrImportant uint32
}

type bitmapInfo struct {
	Header bitmapInfoHeader
	Colors [1]uint32
}

func screenSize() (int, int, error) {
	wr, _, _ := procGetSystemMetrics.Call(smCXScreen)
	hr, _, _ := procGetSystemMetrics.Call(smCYScreen)
	w, h := int(wr), int(hr)
	if w <= 0 || h <= 0 {
		return 0, 0, fmt.Errorf("screencap: 屏幕尺寸异常 %d×%d", w, h)
	}
	return w, h, nil
}

// captureBGRA 经 GDI 把主屏幕直接缩放到 tw×th 拷回内存(返回已交换为 RGBA 的像素)。
// 在驱动里缩放(StretchBlt)而不是先全分辨率落地再用 Go 缩:全分辨率位图本身
// 在 2560×1440 上就有 14MB,逐像素搬运是先前 50ms/帧的主要来源。
func captureBGRA(tw, th int) ([]byte, int, int, error) {
	w, h, err := screenSize()
	if err != nil {
		return nil, 0, 0, err
	}
	dc, _, _ := procGetDC.Call(0)
	if dc == 0 {
		return nil, 0, 0, fmt.Errorf("screencap: 获取屏幕 DC 失败")
	}
	defer procReleaseDC.Call(0, dc)

	memDC, _, _ := procCreateCompatDC.Call(dc)
	if memDC == 0 {
		return nil, 0, 0, fmt.Errorf("screencap: 创建兼容 DC 失败")
	}
	defer procDeleteDC.Call(memDC)

	bmp, _, _ := procCreateCompatBmp.Call(dc, uintptr(tw), uintptr(th))
	if bmp == 0 {
		return nil, 0, 0, fmt.Errorf("screencap: 创建兼容位图失败")
	}
	defer procDeleteObject.Call(bmp)

	old, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, old)

	// COLORONCOLOR(3):缩放最快、不产生色晕,屏幕内容足够。
	procSetStretchMode.Call(memDC, 3)
	if r, _, _ := procStretchBlt.Call(memDC, 0, 0, uintptr(tw), uintptr(th), dc, 0, 0,
		uintptr(w), uintptr(h), uintptr(srcCopy|captureBlnk)); r == 0 {
		return nil, 0, 0, fmt.Errorf("screencap: StretchBlt 失败")
	}

	var bmi bitmapInfo
	bmi.Header.Size = uint32(unsafe.Sizeof(bitmapInfoHeader{}))
	bmi.Header.Width = int32(tw)
	bmi.Header.Height = -int32(th)
	bmi.Header.Planes = 1
	bmi.Header.BitCount = 32

	pixels := make([]byte, tw*th*4)
	lines, _, _ := procGetDIBits.Call(memDC, bmp, 0, uintptr(th),
		uintptr(unsafe.Pointer(&pixels[0])), uintptr(unsafe.Pointer(&bmi)), dibRGBColors)
	if lines == 0 {
		return nil, 0, 0, fmt.Errorf("screencap: GetDIBits 失败")
	}

	// 位图字节序是 BGRA,原地按 uint32 交换最低/第三字节变成 RGBA。
	words := unsafe.Slice((*uint32)(unsafe.Pointer(&pixels[0])), len(pixels)/4)
	for i, v := range words {
		words[i] = (v & 0xFF00FF00) | ((v & 0x000000FF) << 16) | ((v >> 16) & 0x000000FF)
	}
	return pixels, tw, th, nil
}

func evenDown(n int) int { return n &^ 1 }

// captureJPEG 抓取一帧并编码 JPEG(旧路径:软编码回退与无硬件编码平台用)。
func captureJPEG(maxWidth, quality int) ([]byte, error) {
	if quality <= 0 || quality > 100 {
		quality = 55
	}
	w, h, err := screenSize()
	if err != nil {
		return nil, err
	}
	tw, th := w, h
	if maxWidth > 0 && w > maxWidth {
		tw = maxWidth
		th = h * maxWidth / w
		if th < 1 {
			th = 1
		}
	}
	pix, tw, th, err := captureBGRA(tw, th)
	if err != nil {
		return nil, err
	}
	y, u, v := rgbaToPlanes(pix, tw, th)
	img := planesToYCbCr(y, u, v, tw, th)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("screencap: JPEG 编码失败: %w", err)
	}
	return buf.Bytes(), nil
}

// captureIYUV 抓取一帧并返回 I420 平面(供硬件编码器输入),尺寸强制偶数。
func captureIYUV(maxWidth int) (y, u, v []byte, w, h int, err error) {
	sw, sh, err := screenSize()
	if err != nil {
		return nil, nil, nil, 0, 0, err
	}
	tw, th := evenDown(sw), evenDown(sh)
	if maxWidth > 0 && tw > maxWidth {
		tw = evenDown(maxWidth)
		th = evenDown(sh * tw / sw)
	}
	if tw < 2 || th < 2 {
		return nil, nil, nil, 0, 0, fmt.Errorf("screencap: 目标尺寸异常 %dx%d", tw, th)
	}
	pix, tw, th, err := captureBGRA(tw, th)
	if err != nil {
		return nil, nil, nil, 0, 0, err
	}
	y, u, v = rgbaToPlanes(pix, tw, th)
	return y, u, v, tw, th, nil
}
