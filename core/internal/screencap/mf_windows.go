//go:build windows

package screencap

// Media Foundation 硬件/软件 H.264 编码器(MFT)封装。
// 调用全走 syscall 的 COM vtable 调用(项目无 cgo 约定),索引都按本机 SDK
// 头文件(mfobjects.h/mftransform.h/codecapi.h)核对过:
//   IMFTransform:   SetInputType=15 SetOutputType=16 GetInputAvailableType=13
//                   GetOutputAvailableType=14 ProcessMessage=23 ProcessInput=24 ProcessOutput=25
//                   GetAttributes=8 GetOutputStreamInfo=7
//   IMFAttributes:  GetGUID=10 GetUINT64=8 SetUINT32=21 SetUINT64=22 SetGUID=24 CopyAllItems=32
//   IMFSample:      SetSampleTime=36 SetSampleDuration=38 GetBufferByIndex=40
//                   ConvertToContiguousBuffer=41 AddBuffer=42
//   IMFMediaBuffer: Lock=3 Unlock=4 SetCurrentLength=6
//   IMFActivate:    ActivateObject=33
//   ICodecAPI:      SetValue=9

import (
	"fmt"
	"sync"
	"syscall"
	"unsafe"
)

type mfGUID struct {
	D1 uint32
	D2 uint16
	D3 uint16
	D4 [8]byte
}

func mfFourCC(s string) mfGUID {
	return mfGUID{
		uint32(s[0]) | uint32(s[1])<<8 | uint32(s[2])<<16 | uint32(s[3])<<24,
		0, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71},
	}
}

var (
	guidVideoMajor  = mfGUID{0x73646976, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	guidNV12        = mfFourCC("NV12")
	guidIYUV        = mfFourCC("IYUV")
	guidH264        = mfFourCC("H264")
	guidRGB32       = mfGUID{0x00000016, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	guidCatEnc      = mfGUID{0xf79eac7d, 0xe545, 0x4387, [8]byte{0xbd, 0xee, 0xd6, 0x47, 0xd7, 0xbd, 0xe4, 0x2a}}
	guidCatDec      = mfGUID{0xd6c02d4b, 0x6833, 0x45b4, [8]byte{0x97, 0x1a, 0x05, 0xa4, 0xb0, 0x4b, 0xab, 0x91}}
	guidIIDTrans    = mfGUID{0xbf94c121, 0x5b05, 0x4e6f, [8]byte{0x80, 0x00, 0xba, 0x59, 0x89, 0x61, 0x41, 0x4d}}
	guidIIDCodec    = mfGUID{0x901db4c7, 0x31ce, 0x41a2, [8]byte{0x85, 0xdc, 0x8f, 0xa0, 0xbf, 0x41, 0xb8, 0xda}}
	guidIIDIUnknown = mfGUID{0, 0, 0, [8]byte{0xC0, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x46}}

	attrMajorType  = mfGUID{0x48eba18e, 0xf8c9, 0x4687, [8]byte{0xbf, 0x11, 0x0a, 0x74, 0xc9, 0xf9, 0x6a, 0x8f}}
	attrSubtype    = mfGUID{0xf7e34c9a, 0x42e8, 0x4714, [8]byte{0xb7, 0x4b, 0xcb, 0x29, 0xd7, 0x2c, 0x35, 0xe5}}
	attrFrameSize  = mfGUID{0x1652c33d, 0xd6b2, 0x4012, [8]byte{0xb8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xa3, 0x7d}}
	attrFrameRate  = mfGUID{0xc459a2e8, 0x3d2c, 0x4e44, [8]byte{0xb1, 0x32, 0xfe, 0xe5, 0x15, 0x6c, 0x7b, 0xb0}}
	attrInterlace  = mfGUID{0xe2724bb8, 0xe676, 0x4806, [8]byte{0xb4, 0xb2, 0xa8, 0xd6, 0xef, 0xb4, 0x4c, 0xcd}}
	attrPAR        = mfGUID{0xc6376a1e, 0x8d0a, 0x4027, [8]byte{0xbe, 0x45, 0x6d, 0x9a, 0x0a, 0xd3, 0x9b, 0xb6}}
	attrBitrate    = mfGUID{0x20332624, 0xfb0d, 0x4d9e, [8]byte{0xbd, 0x0d, 0xcb, 0xf6, 0x78, 0x6c, 0x10, 0x2e}}
	attrLowLatency = mfGUID{0x9c27891a, 0xed7a, 0x40e1, [8]byte{0x88, 0xe8, 0xb2, 0x27, 0x27, 0xa0, 0x24, 0xee}}
	attrStride     = mfGUID{0x644b4e48, 0x1e02, 0x4516, [8]byte{0xb0, 0xeb, 0xc0, 0x1c, 0xa9, 0xd4, 0x9a, 0xc6}}
	guidForceKF    = mfGUID{0x398c1b98, 0x8353, 0x475a, [8]byte{0x9e, 0xf2, 0x8f, 0x26, 0x5d, 0x26, 0x03, 0x45}}
)

var (
	mfplat             = syscall.NewLazyDLL("mfplat.dll")
	procMFStartup      = mfplat.NewProc("MFStartup")
	procMFShutdown     = mfplat.NewProc("MFShutdown")
	procMFCreateMT     = mfplat.NewProc("MFCreateMediaType")
	procMFCreateSample = mfplat.NewProc("MFCreateSample")
	procMFCreateMemBuf = mfplat.NewProc("MFCreateMemoryBuffer")
	procMFTEnumEx      = mfplat.NewProc("MFTEnumEx")
	ole32CoTaskFree    = syscall.NewLazyDLL("ole32.dll").NewProc("CoTaskMemFree")
)

const (
	hrNeedInput    = 0xC00D6D72
	hrNotAccepting = 0xC00D36C8
)

// mfCall 调用 COM 对象的 vtable 方法(idx 为 vtable 序号,含 IUnknown 三项)。
// 这里的 unsafe.Pointer 往返是 COM 接口调的固有形态,vet 的 unsafeptr 检查会误报,勿改。
func mfCall(obj uintptr, idx int, args ...uintptr) uintptr {
	vt := *(*unsafe.Pointer)(unsafe.Pointer(obj))
	fn := *(*uintptr)(unsafe.Add(vt, uintptr(idx)*8))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return r
}

// activateAt 取枚举数组里第 i 个 IMFActivate 指针。
func activateAt(acts unsafe.Pointer, i int) uintptr {
	return *(*uintptr)(unsafe.Add(acts, uintptr(i)*8))
}

func mfRelease(obj uintptr) {
	if obj != 0 {
		mfCall(obj, 2)
	}
}

func mfQI(obj uintptr, iid *mfGUID, out *uintptr) uintptr {
	return mfCall(obj, 0, uintptr(unsafe.Pointer(iid)), uintptr(unsafe.Pointer(out)))
}

func mfStartup() error {
	hr, _, _ := procMFStartup.Call(0x00020070, 0)
	if hr != 0 {
		return fmt.Errorf("screencap: MFStartup 失败 0x%x", uint32(hr))
	}
	return nil
}

func mfShutdown() { procMFShutdown.Call() }

func mfNewMediaType() (uintptr, error) {
	var mt uintptr
	hr, _, _ := procMFCreateMT.Call(uintptr(unsafe.Pointer(&mt)))
	if hr != 0 || mt == 0 {
		return 0, fmt.Errorf("screencap: MFCreateMediaType 失败 0x%x", uint32(hr))
	}
	return mt, nil
}

func mtSetGUID(mt uintptr, key, val *mfGUID) uintptr {
	return mfCall(mt, 24, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(val)))
}
func mtSetU32(mt uintptr, key *mfGUID, v uint32) uintptr {
	return mfCall(mt, 21, uintptr(unsafe.Pointer(key)), uintptr(v))
}
func mtSetU64(mt uintptr, key *mfGUID, v uint64) uintptr {
	return mfCall(mt, 22, uintptr(unsafe.Pointer(key)), uintptr(v))
}
func mtGetGUID(mt uintptr, key *mfGUID) (mfGUID, error) {
	var g mfGUID
	hr := mfCall(mt, 10, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&g)))
	if hr != 0 {
		return g, fmt.Errorf("0x%x", uint32(hr))
	}
	return g, nil
}
func mtGetU64(mt uintptr, key *mfGUID) (uint64, error) {
	var v uint64
	hr := mfCall(mt, 8, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&v)))
	if hr != 0 {
		return 0, fmt.Errorf("0x%x", uint32(hr))
	}
	return v, nil
}

// enumMFTs 枚举类别下的 MFT 激活器(返回裸指针数组的拥有权,调用方负责逐个 Release 并 CoTaskMemFree)。
func enumMFTs(category *mfGUID, flags uint32, inInfo, outInfo *regTypeInfoX) (acts unsafe.Pointer, count uint32, err error) {
	var inP, outP uintptr
	if inInfo != nil {
		inP = uintptr(unsafe.Pointer(inInfo))
	}
	if outInfo != nil {
		outP = uintptr(unsafe.Pointer(outInfo))
	}
	hr, _, _ := procMFTEnumEx.Call(
		uintptr(unsafe.Pointer(category)), uintptr(flags), inP, outP,
		uintptr(unsafe.Pointer(&acts)), uintptr(unsafe.Pointer(&count)))
	if hr != 0 {
		return nil, 0, fmt.Errorf("screencap: MFTEnumEx 失败 0x%x", uint32(hr))
	}
	return acts, count, nil
}

type regTypeInfoX struct {
	Major   mfGUID
	Subtype mfGUID
}

func freeActivates(acts unsafe.Pointer, count uint32) {
	for i := 0; i < int(count); i++ {
		mfRelease(activateAt(acts, i))
	}
	if acts != nil {
		ole32CoTaskFree.Call(uintptr(acts))
	}
}

// H264Encoder 是同步 Media Foundation H.264 编码器的一帧进一段出的封装。
// 同一实例只能串行调用 Encode(内部自带锁)。
type H264Encoder struct {
	transform uintptr
	codecAPI  uintptr
	inSample  uintptr
	inBuf     uintptr
	outBufSz  int
	width     int
	height    int
	step100ns int64
	isNV12    bool
	frameIdx  int64
	closed    bool
	mu        sync.Mutex
}

// NewH264Encoder 枚举并配置一个能接受 NV12/IYUV 输入、输出 H.264 的 MFT。
// 找不到可用编码器时返回 ErrUnsupported,调用方回退到 JPEG。
func NewH264Encoder(width, height, fps, bitrate int) (*H264Encoder, error) {
	if err := mfStartup(); err != nil {
		return nil, err
	}
	enc := &H264Encoder{width: width, height: height}
	if fps > 0 {
		enc.step100ns = 10_000_000 / int64(fps)
	}
	if enc.step100ns <= 0 {
		enc.step100ns = 333333
	}
	outInfo := regTypeInfoX{guidVideoMajor, guidH264}
	inNV12 := regTypeInfoX{guidVideoMajor, guidNV12}
	attempts := []struct {
		flags uint32
		in    *regTypeInfoX
		out   *regTypeInfoX
	}{
		{0x11, &inNV12, &outInfo},
		{0x11, nil, &outInfo},
		{0x3F, nil, &outInfo},
		{0x3F, nil, nil},
	}
	var lastErr error
	for _, at := range attempts {
		acts, count, err := enumMFTs(&guidCatEnc, at.flags, at.in, at.out)
		if err != nil || count == 0 {
			continue
		}
		for i := 0; i < int(count); i++ {
			act := activateAt(acts, i)
			if err := enc.configure(act, bitrate); err == nil {
				freeActivates(acts, count)
				return enc, nil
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

// configure 对一个候选激活器完成选型与类型设置;失败时内部已释放干净。
func (e *H264Encoder) configure(act uintptr, bitrate int) error {
	var transform uintptr
	if hr := mfCall(act, 33, uintptr(unsafe.Pointer(&guidIIDTrans)), uintptr(unsafe.Pointer(&transform))); hr != 0 || transform == 0 {
		return fmt.Errorf("ActivateObject 0x%x", uint32(hr))
	}
	fail := func(err error) error {
		mfRelease(e.codecAPI)
		e.codecAPI = 0
		mfRelease(transform)
		if e.transform == transform {
			e.transform = 0
		}
		return err
	}
	e.transform = transform

	// 属性对象上尽量开低延迟(不是每个 MFT 都支持,失败忽略)。
	var attrs uintptr
	if mfCall(transform, 8, uintptr(unsafe.Pointer(&attrs))) == 0 && attrs != 0 {
		mtSetU32(attrs, &attrLowLatency, 1)
		mfRelease(attrs)
		attrs = 0
	}
	// 编码控制 API(强制关键帧用),拿不到就靠周期 flush 代替。
	var codec uintptr
	if mfQI(transform, &guidIIDCodec, &codec) == 0 {
		e.codecAPI = codec
	}

	setCommon := func(mt uintptr) {
		mtSetU64(mt, &attrFrameSize, uint64(uint32(e.width))<<32|uint64(uint32(e.height)))
		mtSetU64(mt, &attrFrameRate, uint64(30)<<32|1)
		mtSetU64(mt, &attrPAR, uint64(1)<<32|1)
		mtSetU32(mt, &attrInterlace, 2)
	}

	// 输出类型:从可用类型里挑 H264 的拷一份改参数。
	var availOut uintptr
	if hr := mfCall(transform, 14, 0, 0, uintptr(unsafe.Pointer(&availOut))); hr != 0 || availOut == 0 {
		return fail(fmt.Errorf("GetOutputAvailableType 0x%x", uint32(hr)))
	}
	outMT, err := mfNewMediaType()
	if err != nil {
		mfRelease(availOut)
		return fail(err)
	}
	mfCall(availOut, 32, outMT) // CopyAllItems
	mfRelease(availOut)
	setCommon(outMT)
	if bitrate > 0 {
		mtSetU32(outMT, &attrBitrate, uint32(bitrate))
	}
	if hr := mfCall(transform, 16, 0, outMT, 0); hr != 0 {
		mfRelease(outMT)
		return fail(fmt.Errorf("SetOutputType 0x%x", uint32(hr)))
	}
	mfRelease(outMT)

	// 输入类型:遍历可用类型挑本实现能喂的(NV12/IYUV)。
	var inMT uintptr
	found := false
	for idx := 0; idx < 8 && !found; idx++ {
		var availIn uintptr
		if hr := mfCall(transform, 13, 0, uintptr(idx), uintptr(unsafe.Pointer(&availIn))); hr != 0 || availIn == 0 {
			continue
		}
		sub, serr := mtGetGUID(availIn, &attrSubtype)
		if serr == nil && (sub == guidNV12 || sub == guidIYUV) {
			e.isNV12 = sub == guidNV12
			mt, merr := mfNewMediaType()
			if merr != nil {
				mfRelease(availIn)
				return fail(merr)
			}
			mfCall(availIn, 32, mt)
			setCommon(mt)
			if hr := mfCall(transform, 15, 0, mt, 0); hr == 0 {
				inMT = mt
				found = true
			} else {
				mfRelease(mt)
			}
		}
		mfRelease(availIn)
	}
	if !found {
		return fail(fmt.Errorf("没有可用的输入类型(NV12/IYUV)"))
	}
	mfRelease(inMT)

	// 输出缓冲大小(GetOutputStreamInfo idx=7)。
	var info struct{ CBSize, CBMaxLen, CBAlign uint32 }
	mfCall(transform, 7, 0, uintptr(unsafe.Pointer(&info)))
	e.outBufSz = int(info.CBMaxLen)
	if e.outBufSz <= 0 {
		e.outBufSz = int(info.CBSize)
	}
	if e.outBufSz < 1<<20 {
		e.outBufSz = 1 << 20
	}
	if e.outBufSz > 16<<20 {
		e.outBufSz = 16 << 20
	}

	// 输入样本与缓冲复用一份。
	var sample, buf uintptr
	if hr, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&sample))); hr != 0 {
		return fail(fmt.Errorf("MFCreateSample 0x%x", uint32(hr)))
	}
	e.inSample = sample
	if hr, _, _ := procMFCreateMemBuf.Call(uintptr(e.width*e.height*3/2), uintptr(unsafe.Pointer(&buf))); hr != 0 {
		mfRelease(sample)
		e.inSample = 0
		return fail(fmt.Errorf("MFCreateMemoryBuffer 0x%x", uint32(hr)))
	}
	e.inBuf = buf
	if hr := mfCall(sample, 42, buf); hr != 0 {
		mfRelease(buf)
		mfRelease(sample)
		e.inBuf, e.inSample = 0, 0
		return fail(fmt.Errorf("AddBuffer 0x%x", uint32(hr)))
	}
	// 开始流式处理(FLUSH 失败常见于未开始前,忽略)。
	mfCall(transform, 23, 0x10000000, 0)
	return nil
}

// Encode 把一帧 I420 平面编码,返回本次吐出的全部访问单元(可能为空:编码器内部缓冲中)。
func (e *H264Encoder) Encode(y, u, v []byte) ([][]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.transform == 0 {
		return nil, fmt.Errorf("screencap: 编码器已关闭")
	}
	if e.frameIdx > 0 && e.frameIdx%30 == 0 {
		e.forceKeyFrameLocked()
	}

	var ptr unsafe.Pointer
	var maxLen, curLen uint32
	if hr := mfCall(e.inBuf, 3, uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&curLen))); hr != 0 {
		return nil, fmt.Errorf("screencap: 输入缓冲 Lock 失败 0x%x", uint32(hr))
	}
	dst := unsafe.Slice((*byte)(ptr), e.width*e.height*3/2)
	copy(dst, y)
	if e.isNV12 {
		uv := dst[e.width*e.height:]
		np := len(u)
		if len(v) < np {
			np = len(v)
		}
		for i := 0; i < np; i++ {
			uv[i*2] = u[i]
			uv[i*2+1] = v[i]
		}
	} else {
		off := e.width * e.height
		copy(dst[off:], u)
		copy(dst[off+len(u):], v)
	}
	mfCall(e.inBuf, 4) // Unlock
	mfCall(e.inBuf, 6, uintptr(len(dst)))
	ts := e.frameIdx * e.step100ns
	mfCall(e.inSample, 36, uintptr(ts))
	mfCall(e.inSample, 38, uintptr(e.step100ns))

	var aus [][]byte
	hr := mfCall(e.transform, 24, 0, e.inSample, 0)
	if hr == hrNotAccepting {
		drained, derr := e.drainLocked()
		aus = append(aus, drained...)
		if derr == nil {
			hr = mfCall(e.transform, 24, 0, e.inSample, 0)
		}
	}
	if hr != 0 {
		return aus, nil // 本帧没吃进去也不要紧:下一帧的引用链靠周期关键帧恢复;先把已有输出交出去
	}
	e.frameIdx++
	drained, derr := e.drainLocked()
	aus = append(aus, drained...)
	if derr != nil {
		return aus, derr
	}
	return aus, nil
}

func (e *H264Encoder) forceKeyFrameLocked() {
	if e.codecAPI != 0 {
		type variant struct {
			VT    uint16
			_     [6]byte
			Value uint64
		}
		v := variant{VT: 19, Value: 1} // VT_UI4 = 1
		mfCall(e.codecAPI, 9, uintptr(unsafe.Pointer(&guidForceKF)), uintptr(unsafe.Pointer(&v)))
	}
}

// drainLocked 反复 ProcessOutput 直到编码器要新输入为止,收集全部访问单元。
func (e *H264Encoder) drainLocked() ([][]byte, error) {
	var out [][]byte
	for i := 0; i < 16; i++ {
		au, needInput, err := e.processOutputOnce()
		if needInput {
			break
		}
		if err != nil {
			return out, err
		}
		if len(au) > 0 {
			out = append(out, au)
		}
	}
	return out, nil
}

type mfOutputData struct {
	StreamID uint32
	_        uint32
	Sample   uintptr
	Status   uint32
	_        uint32
	Events   uintptr
}

func (e *H264Encoder) processOutputOnce() ([]byte, bool, error) {
	var sample uintptr
	if hr, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&sample))); hr != 0 {
		return nil, false, fmt.Errorf("screencap: 输出样本失败 0x%x", uint32(hr))
	}
	defer mfRelease(sample)
	var buf uintptr
	if hr, _, _ := procMFCreateMemBuf.Call(uintptr(e.outBufSz), uintptr(unsafe.Pointer(&buf))); hr != 0 {
		return nil, false, fmt.Errorf("screencap: 输出缓冲失败 0x%x", uint32(hr))
	}
	mfCall(sample, 42, buf)
	mfRelease(buf)

	od := mfOutputData{Sample: sample}
	var status uint32
	hr := mfCall(e.transform, 25, 0, 1, uintptr(unsafe.Pointer(&od)), uintptr(unsafe.Pointer(&status)))
	if hr == hrNeedInput {
		return nil, true, nil
	}
	if hr != 0 {
		return nil, false, fmt.Errorf("screencap: ProcessOutput 失败 0x%x", uint32(hr))
	}
	var cont uintptr
	if hr := mfCall(sample, 41, uintptr(unsafe.Pointer(&cont))); hr != 0 || cont == 0 {
		return nil, false, fmt.Errorf("screencap: ConvertToContiguousBuffer 0x%x", uint32(hr))
	}
	defer mfRelease(cont)
	var ptr unsafe.Pointer
	var maxLen, curLen uint32
	if hr := mfCall(cont, 3, uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&curLen))); hr != 0 {
		return nil, false, fmt.Errorf("screencap: 输出 Lock 失败 0x%x", uint32(hr))
	}
	data := append([]byte(nil), unsafe.Slice((*byte)(ptr), curLen)...)
	mfCall(cont, 4)
	return data, false, nil
}

// Close 收尾并释放全部 COM 对象(可重复调用)。
func (e *H264Encoder) Close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed = true
	if e.transform != 0 {
		mfCall(e.transform, 23, 0x10000002, 0) // NOTIFY_END_OF_STREAM
		mfCall(e.transform, 23, 0x10000001, 0) // NOTIFY_END_STREAMING
	}
	mfRelease(e.inSample)
	mfRelease(e.inBuf)
	e.inSample, e.inBuf = 0, 0
	mfRelease(e.codecAPI)
	e.codecAPI = 0
	mfRelease(e.transform)
	e.transform = 0
	mfShutdown()
}

// ForceKeyFrame 请求下一帧为关键帧(供外部在网络恢复后调用,失败忽略)。
func (e *H264Encoder) ForceKeyFrame() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.closed {
		e.forceKeyFrameLocked()
	}
}
