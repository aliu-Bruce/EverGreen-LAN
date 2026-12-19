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

// captureJPEG 经 GDI 把主屏幕直接缩放到目标宽度拷到位图,再编码 JPEG。
// 在驱动里缩放(StretchBlt)而不是先全分辨率落地再用 Go 缩:全分辨率位图本身
// 在 2560×1440 上就有 14MB,逐像素搬运是先前 50ms/帧的主要来源。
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
	tw, th := w, h
	if maxWidth > 0 && w > maxWidth {
		tw = maxWidth
		th = h * maxWidth / w
		if th < 1 {
			th = 1
		}
	}

	memDC, _, _ := procCreateCompatDC.Call(dc)
	if memDC == 0 {
		return nil, fmt.Errorf("screencap: 创建兼容 DC 失败")
	}
	defer procDeleteDC.Call(memDC)

	bmp, _, _ := procCreateCompatBmp.Call(dc, uintptr(tw), uintptr(th))
	if bmp == 0 {
		return nil, fmt.Errorf("screencap: 创建兼容位图失败")
	}
	defer procDeleteObject.Call(bmp)

	old, _, _ := procSelectObject.Call(memDC, bmp)
	defer procSelectObject.Call(memDC, old)

	// COLORONCOLOR(3):缩放最快、不产生色晕,屏幕内容足够。
	procSetStretchMode.Call(memDC, 3)
	if r, _, _ := procStretchBlt.Call(memDC, 0, 0, uintptr(tw), uintptr(th), dc, 0, 0,
		uintptr(w), uintptr(h), uintptr(srcCopy|captureBlnk)); r == 0 {
		return nil, fmt.Errorf("screencap: StretchBlt 失败")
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
		return nil, fmt.Errorf("screencap: GetDIBits 失败")
	}

	// 位图字节序是 BGRA,原地按 uint32 交换最低/第三字节变成 RGBA,
	// 缓冲直接当 NRGBA 用,不再逐像素搬到新图。
	words := unsafe.Slice((*uint32)(unsafe.Pointer(&pixels[0])), len(pixels)/4)
	for i, v := range words {
		words[i] = (v & 0xFF00FF00) | ((v & 0x000000FF) << 16) | ((v >> 16) & 0x000000FF)
	}
	img := rgbaToYCbCr420(pixels, tw, th)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}); err != nil {
		return nil, fmt.Errorf("screencap: JPEG 编码失败: %w", err)
	}
	return buf.Bytes(), nil
}

// rgbaToYCbCr420 把 RGBA 像素紧凑转为 4:2:0 YCbCr 平面。
// 直接喂给 jpeg 编码器的快速路径:对 NRGBA 调用 Encode 会逐像素走接口转换
// (一帧近百万次分配),自建 YCbCr 只需要整数运算的两趟扫描。
func rgbaToYCbCr420(pix []byte, w, h int) *image.YCbCr {
	img := image.NewYCbCr(image.Rect(0, 0, w, h), image.YCbCrSubsampleRatio420)
	// Y 平面:BT.601 定点近似。
	for y := 0; y < h; y++ {
		srcRow := pix[y*w*4:]
		dstRow := img.Y[y*img.YStride:]
		for x := 0; x < w; x++ {
			s := srcRow[x*4:]
			r, g, b := int(s[0]), int(s[1]), int(s[2])
			dstRow[x] = byte((77*r + 150*g + 29*b) >> 8)
		}
	}
	// 色度平面:2×2 块平均。
	cw := (w + 1) / 2
	ch := (h + 1) / 2
	for by := 0; by < ch; by++ {
		for bx := 0; bx < cw; bx++ {
			var sr, sg, sb, n int
			for dy := 0; dy < 2; dy++ {
				y := by*2 + dy
				if y >= h {
					break
				}
				row := pix[y*w*4:]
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
			img.Cb[by*img.CStride+bx] = clampByte(128 + ((-43*r - 85*g + 128*b) >> 8))
			img.Cr[by*img.CStride+bx] = clampByte(128 + ((128*r - 107*g - 21*b) >> 8))
		}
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
