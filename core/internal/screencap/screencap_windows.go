//go:build windows

package screencap

import (
	"bytes"
	"fmt"
	"image"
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

// captureJPEG 经 GDI 把主屏幕拷到位图、转 NRGBA 后按上限宽度下采样并编码 JPEG。
func captureJPEG(maxWidth, quality int) ([]byte, error) {
	if quality <= 0 || quality > 100 {
		quality = 55
	}
	dc, _, _ := procGetDC.Call(0)
	if dc == 0 {
		return nil, fmt.Errorf("screencap: 获取屏幕 DC 失败")
	}
	defer procReleaseDC.Call(0, dc)

	wr, _, _ := procGetSystemMetrics.Call(smCXScreen)
	hr, _, _ := procGetSystemMetrics.Call(smCYScreen)
	w, h := int(wr), int(hr)
	if w <= 0 || h <= 0 {
		return nil, fmt.Errorf("screencap: 屏幕尺寸异常 %d×%d", w, h)
	}

	memDC, _, _ := procCreateCompatDC.Call(dc)
	if memDC == 0 {
		return nil, fmt.Errorf("screencap: 创建兼容 DC 失败")
	}
	defer procDeleteDC.Call(memDC)

	bmp, _, _ := procCreateCompatBmp.Call(dc, uintptr(w), uintptr(h))
	if bmp == 0 {
		return nil, fmt.Errorf("screencap: 创建兼容位图失败")
	}
	defer procDeleteObject.Call(bmp)

	old, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, old)

	if r, _, _ := procBitBlt.Call(memDC, 0, 0, uintptr(w), uintptr(h), dc, 0, 0,
		uintptr(srcCopy|captureBlnk)); r == 0 {
		return nil, fmt.Errorf("screencap: BitBlt 失败")
	}

	var bmi bitmapInfo
	bmi.Header.Size = uint32(unsafe.Sizeof(bitmapInfoHeader{}))
	bmi.Header.Width = int32(w)
	bmi.Header.Height = -int32(h)
	bmi.Header.Planes = 1
	bmi.Header.BitCount = 32

	pixels := make([]byte, w*h*4)
	lines, _, _ := procGetDIBits.Call(memDC, bmp, 0, uintptr(h),
		uintptr(unsafe.Pointer(&pixels[0])), uintptr(unsafe.Pointer(&bmi)), dibRGBColors)
	if lines == 0 {
		return nil, fmt.Errorf("screencap: GetDIBits 失败")
	}

	// 位图是 BGRA;转回 NRGBA 的 RGB 顺序。
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		src := pixels[y*w*4:]
		dst := img.Pix[y*img.Stride:]
		for x := 0; x < w; x++ {
			s := src[x*4:]
			d := dst[x*4:]
			d[0] = s[2]
			d[1] = s[1]
			d[2] = s[0]
			d[3] = 0xFF
		}
	}
	if maxWidth > 0 && w > maxWidth {
		img = downscaleNearest(img, maxWidth)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("screencap: JPEG 编码失败: %w", err)
	}
	return buf.Bytes(), nil
}

// downscaleNearest 最近邻下采样到目标宽度(屏幕查看够用,不做插值)。
func downscaleNearest(src *image.NRGBA, maxWidth int) *image.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	if sw <= maxWidth || sw <= 0 {
		return src
	}
	nw := maxWidth
	nh := sh * maxWidth / sw
	if nh < 1 {
		nh = 1
	}
	dst := image.NewNRGBA(image.Rect(0, 0, nw, nh))
	for y := 0; y < nh; y++ {
		sy := y * sh / nh
		for x := 0; x < nw; x++ {
			sx := x * sw / nw
			si := src.PixOffset(sx, sy)
			copy(dst.Pix[dst.PixOffset(x, y):], src.Pix[si:si+4])
		}
	}
	return dst
}
