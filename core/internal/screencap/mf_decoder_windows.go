//go:build windows

package screencap

// Media Foundation H.264 解码器(MFT)封装:喂访问单元,吐解码帧(平面或 BGRA)。
// 输入类型优先只定 subtype 让解码器自己读 SPS;拿不到时回退到解析 SPS 尺寸再定。

import (
	"fmt"
	"sync"
	"unsafe"
)

type outKind int

const (
	outNV12 outKind = iota
	outIYUV
	outRGB32
)

// H264Decoder 是同步 MFT 解码器封装;Decode 串行调用(内部自带锁)。
type H264Decoder struct {
	transform  uintptr
	inMT       uintptr
	outMT      uintptr
	kind       outKind
	outStride  int // 输出默认步幅(正值);0=按宽度紧凑推断
	outW, outH int // 首帧后从输出类型读到的实际尺寸
	inputReady bool
	outBufSz   int
	frameIdx   int64
	closed     bool
	mu         sync.Mutex
}

// NewH264Decoder 枚举并配置一个输出 NV12/IYUV/RGB32 的 H.264 解码器。
func NewH264Decoder() (*H264Decoder, error) {
	if err := mfStartup(); err != nil {
		return nil, err
	}
	dec := &H264Decoder{outBufSz: 8 << 20}
	inInfo := regTypeInfoX{guidVideoMajor, guidH264}
	attempts := []struct {
		flags uint32
		in    *regTypeInfoX
	}{
		{0x11, &inInfo},
		{0x11, nil},
		{0x3F, nil},
	}
	var lastErr error
	for _, at := range attempts {
		acts, count, err := enumMFTs(&guidCatDec, at.flags, at.in, nil)
		if err != nil || count == 0 {
			continue
		}
		for i := 0; i < int(count); i++ {
			act := activateAt(acts, i)
			if err := dec.configure(act); err == nil {
				freeActivates(acts, count)
				return dec, nil
			} else {
				lastErr = err
			}
		}
		freeActivates(acts, count)
	}
	mfShutdown()
	if lastErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, lastErr)
	}
	return nil, ErrUnsupported
}

func (d *H264Decoder) configure(act uintptr) error {
	var transform uintptr
	if hr := mfCall(act, 33, uintptr(unsafe.Pointer(&guidIIDTrans)), uintptr(unsafe.Pointer(&transform))); hr != 0 || transform == 0 {
		return fmt.Errorf("ActivateObject 0x%x", uint32(hr))
	}
	d.transform = transform

	// 解码器的输出类型要等知道画面尺寸(首帧 SPS)才能定,这里只先激活:
	// 输入先试只定 subtype;输出的定型放到首个 AU 到来时(ensureTypes)。
	if d.trySetInputType(0, 0) {
		// 输入已就绪(仅 subtype),尺寸等首帧再补定。
	}
	return nil
}

// ensureTypes 在首个访问单元上把输入/输出类型补齐:解析 SPS 尺寸 → 定输入 → 挑输出格式。
func (d *H264Decoder) ensureTypes(au []byte) error {
	w, h, err := parseSPSDims(au)
	if err != nil {
		return fmt.Errorf("screencap: 首帧 SPS 解析失败: %w", err)
	}
	if !d.trySetInputType(w, h) {
		return fmt.Errorf("screencap: 解码器拒绝输入类型 %dx%d", w, h)
	}
	for idx := 0; idx < 16; idx++ {
		var avail uintptr
		if hr := mfCall(d.transform, 14, 0, uintptr(idx), uintptr(unsafe.Pointer(&avail))); hr != 0 || avail == 0 {
			continue
		}
		sub, serr := mtGetGUID(avail, &attrSubtype)
		kind, ok := outKindOf(sub)
		if serr != nil || !ok {
			mfRelease(avail)
			continue
		}
		mt, merr := mfNewMediaType()
		if merr != nil {
			mfRelease(avail)
			return merr
		}
		mfCall(avail, 32, mt) // CopyAllItems
		mfRelease(avail)
		mtSetU64(mt, &attrFrameSize, uint64(uint32(w))<<32|uint64(uint32(h)))
		if hr := mfCall(d.transform, 16, 0, mt, 0); hr != 0 {
			mfRelease(mt)
			continue
		}
		d.outMT = mt
		d.kind = kind
		d.outW, d.outH = w, h
		// 步幅从定型后的当前输出类型里读(可用类型里还没有准数)。
		var cur uintptr
		if hr := mfCall(d.transform, 18, 0, uintptr(unsafe.Pointer(&cur))); hr == 0 && cur != 0 {
			if v, err := mtGetU64(cur, &attrStride); err == nil {
				d.outStride = int(int32(uint32(v)))
			}
			if v, err := mtGetU64(cur, &attrFrameSize); err == nil && v != 0 {
				d.outW = int(uint32(v >> 32))
				d.outH = int(uint32(v))
			}
			mfRelease(cur)
		}
		var info struct{ CBSize, CBMaxLen, CBAlign uint32 }
		mfCall(d.transform, 7, 0, uintptr(unsafe.Pointer(&info)))
		if info.CBMaxLen > 0 {
			d.outBufSz = int(info.CBMaxLen)
		} else if info.CBSize > 0 {
			d.outBufSz = int(info.CBSize)
		}
		if d.outBufSz < 1<<20 {
			d.outBufSz = 1 << 20
		}
		mfCall(d.transform, 23, 0x10000000, 0) // NOTIFY_BEGIN_STREAMING
		return nil
	}
	return fmt.Errorf("screencap: 没有可用的解码输出类型(NV12/IYUV/RGB32)")
}

func outKindOf(sub mfGUID) (outKind, bool) {
	switch sub {
	case guidNV12:
		return outNV12, true
	case guidIYUV:
		return outIYUV, true
	case guidRGB32:
		return outRGB32, true
	}
	return 0, false
}

// trySetInputType 定 H.264 输入类型;w/h 为 0 时只定 subtype。
// 每次调用都会释放旧的 inMT(解码器内部另持引用,释放我们这份没问题)。
func (d *H264Decoder) trySetInputType(w, h int) bool {
	mt, err := mfNewMediaType()
	if err != nil {
		return false
	}
	mtSetGUID(mt, &attrMajorType, &guidVideoMajor)
	mtSetGUID(mt, &attrSubtype, &guidH264)
	if w > 0 && h > 0 {
		mtSetU64(mt, &attrFrameSize, uint64(uint32(w))<<32|uint64(uint32(h)))
	}
	if hr := mfCall(d.transform, 15, 0, mt, 0); hr != 0 {
		mfRelease(mt)
		return false
	}
	mfRelease(d.inMT)
	d.inMT = mt
	d.inputReady = true
	return true
}

// Decode 喂一个访问单元,返回本次解出的帧(可能为空:解码器延迟中)。
func (d *H264Decoder) Decode(au []byte) ([]DecodedFrame, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.transform == 0 {
		return nil, fmt.Errorf("screencap: 解码器已关闭")
	}
	if d.outMT == 0 {
		if err := d.ensureTypes(au); err != nil {
			return nil, err
		}
	}
	sample, buf, err := makeSample(au)
	if err != nil {
		return nil, err
	}
	ts := d.frameIdx * 333333
	mfCall(sample, 36, uintptr(ts))
	mfCall(sample, 38, 333333)
	hr := mfCall(d.transform, 24, 0, sample, 0)
	mfRelease(sample)
	mfRelease(buf)
	if hr == hrNotAccepting {
		frames, derr := d.drainLocked()
		if derr != nil {
			return frames, derr
		}
		// 重喂一次(样本已释放,这里重新建一个)。
		sample2, buf2, err2 := makeSample(au)
		if err2 != nil {
			return frames, err2
		}
		mfCall(sample2, 36, uintptr(ts))
		mfCall(sample2, 38, 333333)
		hr = mfCall(d.transform, 24, 0, sample2, 0)
		mfRelease(sample2)
		mfRelease(buf2)
		if hr != 0 {
			return frames, nil
		}
	} else if hr != 0 {
		return nil, fmt.Errorf("screencap: ProcessInput(解码) 0x%x", uint32(hr))
	}
	d.frameIdx++
	return d.drainLocked()
}

func makeSample(data []byte) (sample, buf uintptr, err error) {
	if hr, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&sample))); hr != 0 {
		return 0, 0, fmt.Errorf("screencap: MFCreateSample 0x%x", uint32(hr))
	}
	if hr, _, _ := procMFCreateMemBuf.Call(uintptr(len(data)), uintptr(unsafe.Pointer(&buf))); hr != 0 {
		mfRelease(sample)
		return 0, 0, fmt.Errorf("screencap: MFCreateMemoryBuffer 0x%x", uint32(hr))
	}
	var ptr unsafe.Pointer
	var maxLen, curLen uint32
	if hr := mfCall(buf, 3, uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&curLen))); hr != 0 {
		mfRelease(sample)
		mfRelease(buf)
		return 0, 0, fmt.Errorf("screencap: 缓冲 Lock 0x%x", uint32(hr))
	}
	copy(unsafe.Slice((*byte)(ptr), len(data)), data)
	mfCall(buf, 4)
	mfCall(buf, 6, uintptr(len(data)))
	if hr := mfCall(sample, 42, buf); hr != 0 {
		mfRelease(sample)
		mfRelease(buf)
		return 0, 0, fmt.Errorf("screencap: AddBuffer 0x%x", uint32(hr))
	}
	return sample, buf, nil
}

func (d *H264Decoder) drainLocked() ([]DecodedFrame, error) {
	var frames []DecodedFrame
	for i := 0; i < 8; i++ {
		raw, needInput, err := d.processOutputOnce()
		if needInput {
			break
		}
		if err != nil {
			return frames, err
		}
		if len(raw) > 0 {
			if f, ferr := d.rawToFrame(raw); ferr == nil {
				frames = append(frames, f)
			}
		}
	}
	return frames, nil
}

func subOf(mt uintptr) uint32 {
	g, err := mtGetGUID(mt, &attrSubtype)
	if err != nil {
		return 0
	}
	return g.D1
}

func (d *H264Decoder) processOutputOnce() ([]byte, bool, error) {
	for attempt := 0; attempt < 3; attempt++ {
		var sample uintptr
		if hr, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&sample))); hr != 0 {
			return nil, false, fmt.Errorf("screencap: 输出样本失败 0x%x", uint32(hr))
		}
		var buf uintptr
		if hr, _, _ := procMFCreateMemBuf.Call(uintptr(d.outBufSz), uintptr(unsafe.Pointer(&buf))); hr != 0 {
			mfRelease(sample)
			return nil, false, fmt.Errorf("screencap: 输出缓冲失败 0x%x", uint32(hr))
		}
		mfCall(sample, 42, buf)
		mfRelease(buf)

		od := mfOutputData{Sample: sample}
		var status uint32
		hr := mfCall(d.transform, 25, 0, 1, uintptr(unsafe.Pointer(&od)), uintptr(unsafe.Pointer(&status)))
		if hr == 0xC00D6D61 { // STREAM_CHANGE:按解码器给的新输出类型重定型,换新样本重试
			mfRelease(sample)
			var cur uintptr
			if hr2 := mfCall(d.transform, 18, 0, uintptr(unsafe.Pointer(&cur))); hr2 != 0 || cur == 0 {
				return nil, false, fmt.Errorf("screencap: STREAM_CHANGE 后取当前类型失败 0x%x", uint32(hr2))
			}
			sameKind := false
			if sub, err := mtGetGUID(cur, &attrSubtype); err == nil {
				if k, ok := outKindOf(sub); ok && k == d.kind {
					sameKind = true
				}
			}
			sameSize := false
			if v, err := mtGetU64(cur, &attrFrameSize); err == nil && v != 0 {
				if int(uint32(v>>32)) == d.outW && int(uint32(v)) == d.outH {
					sameSize = true
				}
			}
			if v, err := mtGetU64(cur, &attrStride); err == nil {
				d.outStride = int(int32(uint32(v)))
			}
			if sameKind && sameSize {
				// 类型实质没变:不必重置管线(重置会丢掉解码器状态,等到下一个关键帧才有画面)。
				mfRelease(cur)
				continue
			}
			if sub, err := mtGetGUID(cur, &attrSubtype); err == nil {
				if k, ok := outKindOf(sub); ok {
					d.kind = k
				}
			}
			if v, err := mtGetU64(cur, &attrFrameSize); err == nil && v != 0 {
				d.outW = int(uint32(v >> 32))
				d.outH = int(uint32(v))
			}
			// 输入侧也按当前类型重设一次(解码器在 SPS 变化后常要求两边同步)。
			var curIn uintptr
			if hrIn := mfCall(d.transform, 17, 0, uintptr(unsafe.Pointer(&curIn))); hrIn == 0 && curIn != 0 {
				mfCall(d.transform, 15, 0, curIn, 0)
				mfRelease(curIn)
			}
			hr3 := mfCall(d.transform, 16, 0, cur, 0)
			mfRelease(cur)
			if hr3 != 0 {
				return nil, false, fmt.Errorf("screencap: STREAM_CHANGE 重定输出类型失败 0x%x", uint32(hr3))
			}
			continue
		}
		if hr == hrNeedInput {
			mfRelease(sample)
			return nil, true, nil
		}
		if hr != 0 {
			mfRelease(sample)
			return nil, false, fmt.Errorf("screencap: ProcessOutput(解码) 0x%x", uint32(hr))
		}
		var cont uintptr
		if hr := mfCall(sample, 41, uintptr(unsafe.Pointer(&cont))); hr != 0 || cont == 0 {
			mfRelease(sample)
			return nil, false, fmt.Errorf("screencap: ConvertToContiguousBuffer(解码) 0x%x", uint32(hr))
		}
		var ptr unsafe.Pointer
		var maxLen, curLen uint32
		if hr := mfCall(cont, 3, uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&curLen))); hr != 0 {
			mfRelease(cont)
			mfRelease(sample)
			return nil, false, fmt.Errorf("screencap: 输出 Lock(解码) 0x%x", uint32(hr))
		}
		data := append([]byte(nil), unsafe.Slice((*byte)(ptr), curLen)...)
		mfCall(cont, 4)
		mfRelease(cont)
		mfRelease(sample)
		return data, false, nil
	}
	return nil, false, fmt.Errorf("screencap: STREAM_CHANGE 重试次数耗尽")
}

// rawToFrame 按输出格式把一帧原始字节拆成紧凑平面(行步幅可能大于宽度)。
func (d *H264Decoder) rawToFrame(raw []byte) (DecodedFrame, error) {
	// 首次输出时从当前输出类型读实际尺寸。
	if d.outW == 0 {
		var cur uintptr
		if hr := mfCall(d.transform, 18, 0, uintptr(unsafe.Pointer(&cur))); hr == 0 && cur != 0 {
			if v, err := mtGetU64(cur, &attrFrameSize); err == nil && v != 0 {
				d.outW = int(uint32(v >> 32))
				d.outH = int(uint32(v))
			}
			mfRelease(cur)
		}
	}
	w, h := d.outW, d.outH
	stride := d.outStride
	switch d.kind {
	case outRGB32:
		if stride == 0 {
			stride = w * 4
		}
		if w <= 0 || h <= 0 || len(raw) < abs(stride)*h {
			return DecodedFrame{}, fmt.Errorf("screencap: 解码帧尺寸不符")
		}
		bgra := make([]byte, w*h*4)
		as := abs(stride)
		for y := 0; y < h; y++ {
			sy := y
			if stride < 0 {
				sy = h - 1 - y // 负步幅自底向上
			}
			copy(bgra[y*w*4:], raw[sy*as:sy*as+w*4])
		}
		return DecodedFrame{BGRA: bgra, W: w, H: h}, nil
	case outNV12:
		if stride == 0 {
			stride = w
		}
		if w <= 0 || h <= 0 || len(raw) < stride*h*3/2 {
			return DecodedFrame{}, fmt.Errorf("screencap: 解码帧尺寸不符")
		}
		yPlane := make([]byte, w*h)
		for yy := 0; yy < h; yy++ {
			copy(yPlane[yy*w:], raw[yy*stride:yy*stride+w])
		}
		cw, ch := (w+1)/2, (h+1)/2
		uPlane := make([]byte, cw*ch)
		vPlane := make([]byte, cw*ch)
		uvBase := stride * h
		uvStride := stride
		for yy := 0; yy < ch; yy++ {
			row := raw[uvBase+yy*uvStride:]
			for xx := 0; xx < cw; xx++ {
				uPlane[yy*cw+xx] = row[xx*2]
				vPlane[yy*cw+xx] = row[xx*2+1]
			}
		}
		return DecodedFrame{Y: yPlane, U: uPlane, V: vPlane, W: w, H: h}, nil
	default: // IYUV
		if stride == 0 {
			stride = w
		}
		if w <= 0 || h <= 0 || len(raw) < stride*h*3/2 {
			return DecodedFrame{}, fmt.Errorf("screencap: 解码帧尺寸不符")
		}
		cw, ch := (w+1)/2, (h+1)/2
		cstride := stride / 2
		if cstride < cw {
			cstride = cw
		}
		yPlane := make([]byte, w*h)
		for yy := 0; yy < h; yy++ {
			copy(yPlane[yy*w:], raw[yy*stride:yy*stride+w])
		}
		uOff := stride * h
		vOff := uOff + cstride*ch
		uPlane := make([]byte, cw*ch)
		vPlane := make([]byte, cw*ch)
		for yy := 0; yy < ch; yy++ {
			copy(uPlane[yy*cw:], raw[uOff+yy*cstride:uOff+yy*cstride+cw])
			copy(vPlane[yy*cw:], raw[vOff+yy*cstride:vOff+yy*cstride+cw])
		}
		return DecodedFrame{Y: yPlane, U: uPlane, V: vPlane, W: w, H: h}, nil
	}
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

// Close 收尾释放(可重复调用)。
func (d *H264Decoder) Close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.closed = true
	if d.transform != 0 {
		mfCall(d.transform, 23, 0x10000002, 0)
		mfCall(d.transform, 23, 0x10000001, 0)
	}
	mfRelease(d.inMT)
	mfRelease(d.outMT)
	d.inMT, d.outMT = 0, 0
	mfRelease(d.transform)
	d.transform = 0
	mfShutdown()
}

// ---- SPS 尺寸解析(兜底:解码器不接受无尺寸输入类型时用) ----

type bitReader struct {
	data []byte
	pos  int // bit 位
}

func (b *bitReader) u(n int) uint32 {
	var v uint32
	for i := 0; i < n; i++ {
		byteIdx := b.pos / 8
		if byteIdx >= len(b.data) {
			return v
		}
		bit := (b.data[byteIdx] >> (7 - uint(b.pos%8))) & 1
		v = v<<1 | uint32(bit)
		b.pos++
	}
	return v
}

func (b *bitReader) ue() uint32 {
	zeros := 0
	for b.u(1) == 0 {
		zeros++
		if zeros > 31 {
			break
		}
	}
	if zeros == 0 {
		return 0
	}
	return (1<<zeros - 1) + b.u(zeros)
}

func (b *bitReader) se() int {
	v := b.ue()
	if v%2 == 1 {
		return -int((v + 1) / 2)
	}
	return int(v / 2)
}

// parseSPSDims 从访问单元中找到 SPS 并算出画面宽高(EMULATION 防御字节已去除)。
func parseSPSDims(au []byte) (int, int, error) {
	var rbsp []byte
	for i := 0; i+3 < len(au); i++ {
		var hdr int
		if au[i] == 0 && au[i+1] == 0 && au[i+2] == 1 {
			hdr = i + 3
		} else if au[i] == 0 && au[i+1] == 0 && au[i+2] == 0 && i+3 < len(au) && au[i+3] == 1 {
			hdr = i + 4
		} else {
			continue
		}
		if hdr >= len(au) || au[hdr]&0x1F != 7 {
			continue
		}
		raw := au[hdr+1:]
		rbsp = make([]byte, 0, len(raw))
		for j := 0; j < len(raw); j++ {
			if j+2 < len(raw) && raw[j] == 0 && raw[j+1] == 0 && raw[j+2] == 3 {
				continue // 跳过防竞争字节
			}
			rbsp = append(rbsp, raw[j])
		}
		break
	}
	if len(rbsp) < 4 {
		return 0, 0, fmt.Errorf("未找到 SPS")
	}
	br := &bitReader{data: rbsp}
	profile := br.u(8)
	br.u(8) // constraint flags
	br.u(8) // level
	br.ue() // sps id
	chroma := uint32(1)
	if profile == 100 || profile == 110 || profile == 122 || profile == 244 || profile == 44 ||
		profile == 83 || profile == 86 || profile == 118 || profile == 128 || profile == 138 || profile == 139 || profile == 134 || profile == 135 {
		chroma = br.ue()
		if chroma == 3 {
			br.u(1) // separate_colour_plane_flag
		}
		br.ue() // bit_depth_luma_minus8
		br.ue() // bit_depth_chroma_minus8
		br.u(1) // qpprime_y_zero_transform_bypass_flag
		if br.u(1) == 1 {
			return 0, 0, fmt.Errorf("SPS 含缩放矩阵,不支持解析")
		}
	}
	br.ue() // log2_max_frame_num_minus4
	pocType := br.ue()
	if pocType == 0 {
		br.ue()
	} else if pocType == 1 {
		br.u(1)
		br.se()
		br.se()
		n := br.ue()
		for i := uint32(0); i < n; i++ {
			br.se()
		}
	}
	br.ue() // max_num_ref_frames
	br.u(1) // gaps
	widthMbs := int(br.ue()) + 1
	heightMapUnits := int(br.ue()) + 1
	frameMbsOnly := br.u(1)
	if frameMbsOnly == 0 {
		br.u(1) // mb_adaptive_frame_field_flag
	}
	br.u(1) // direct_8x8_inference_flag
	var cropL, cropR, cropT, cropB uint32
	if br.u(1) == 1 {
		cropL = br.ue()
		cropR = br.ue()
		cropT = br.ue()
		cropB = br.ue()
	}
	cropUnitX := 2
	if chroma == 0 {
		cropUnitX = 1
	}
	cropUnitY := 2 * (2 - int(frameMbsOnly))
	if chroma == 0 {
		cropUnitY = 2 - int(frameMbsOnly)
	}
	w := widthMbs*16 - int(cropL+cropR)*cropUnitX
	h := (2-int(frameMbsOnly))*heightMapUnits*16 - int(cropT+cropB)*cropUnitY
	if w <= 0 || h <= 0 {
		return 0, 0, fmt.Errorf("SPS 尺寸异常 %dx%d", w, h)
	}
	return w, h, nil
}
