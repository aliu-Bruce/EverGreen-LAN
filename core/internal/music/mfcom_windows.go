//go:build windows

package music

// Media Foundation COM 调用底子(与 screencap 包同构:syscall vtable 直调,无 cgo)。
// 索引与 GUID 均按本机 Windows SDK 头文件核对。

import (
	"fmt"
	"syscall"
	"unsafe"
)

type mguid struct {
	D1 uint32
	D2 uint16
	D3 uint16
	D4 [8]byte
}

func mfourcc(s string) mguid {
	return mguid{
		uint32(s[0]) | uint32(s[1])<<8 | uint32(s[2])<<16 | uint32(s[3])<<24,
		0, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71},
	}
}

// WAVE_FORMAT_PCM/IEEE_FLOAT 的 MEDIASUBTYPE:Data1 即 wFormatTag。
func mwaveFmt(tag uint32) mguid {
	return mguid{tag, 0, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
}

var (
	gAudioMajor   = mguid{0x73647561, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
	gPCM          = mwaveFmt(1)
	gFloat        = mwaveFmt(3)
	gAAC          = mwaveFmt(0x1610) // WAVE_FORMAT_MPEG_HEAAC
	gCatAudioEnc  = mguid{0x91c64bd0, 0xf91e, 0x4d8c, [8]byte{0x92, 0x76, 0xdb, 0x24, 0x82, 0x79, 0xd9, 0x75}}
	gCatAudioDec  = mguid{0x9ea73fb4, 0xef7a, 0x4559, [8]byte{0x8d, 0x5d, 0x71, 0x9d, 0x8f, 0x04, 0x26, 0xc7}}
	gIIDTransform = mguid{0xbf94c121, 0x5b05, 0x4e6f, [8]byte{0x80, 0x00, 0xba, 0x59, 0x89, 0x61, 0x41, 0x4d}}

	attrMajorType  = mguid{0x48eba18e, 0xf8c9, 0x4687, [8]byte{0xbf, 0x11, 0x0a, 0x74, 0xc9, 0xf9, 0x6a, 0x8f}}
	attrSubtype    = mguid{0xf7e34c9a, 0x42e8, 0x4714, [8]byte{0xb7, 0x4b, 0xcb, 0x29, 0xd7, 0x2c, 0x35, 0xe5}}
	attrChannels   = mguid{0x37e48bf5, 0x645e, 0x4c5b, [8]byte{0x89, 0xde, 0xad, 0xa9, 0xe2, 0x9b, 0x69, 0x6a}}
	attrSampleRate = mguid{0x5faeeae7, 0x0290, 0x4c31, [8]byte{0x9e, 0x8a, 0xc5, 0x34, 0xf6, 0x8d, 0x9d, 0xba}}
	attrAvgBps     = mguid{0x1aab75c8, 0xcfef, 0x451c, [8]byte{0xab, 0x95, 0xac, 0x03, 0x4b, 0x8e, 0x17, 0x31}}
	attrBitrate    = mguid{0x20332624, 0xfb0d, 0x4d9e, [8]byte{0xbd, 0x0d, 0xcb, 0xf6, 0x78, 0x6c, 0x10, 0x2e}}
	attrBlockAlign = mguid{0x322de230, 0x9eeb, 0x43bd, [8]byte{0xab, 0x7a, 0xff, 0x41, 0x22, 0x51, 0x54, 0x1d}}
	attrBitsPer    = mguid{0xf2deb57f, 0x40fa, 0x4764, [8]byte{0xaa, 0x33, 0xed, 0x4f, 0x2d, 0x1f, 0xf6, 0x69}}
)

var (
	mfplat              = syscall.NewLazyDLL("mfplat.dll")
	mfreadwrite         = syscall.NewLazyDLL("mfreadwrite.dll")
	procMFStartup       = mfplat.NewProc("MFStartup")
	procMFShutdown      = mfplat.NewProc("MFShutdown")
	procMFCreateMT      = mfplat.NewProc("MFCreateMediaType")
	procMFCreateSample  = mfplat.NewProc("MFCreateSample")
	procMFCreateMemBuf  = mfplat.NewProc("MFCreateMemoryBuffer")
	procMFTEnumEx       = mfplat.NewProc("MFTEnumEx")
	procCreateSrcReader = mfreadwrite.NewProc("MFCreateSourceReaderFromURL")
	ole32Free           = syscall.NewLazyDLL("ole32.dll").NewProc("CoTaskMemFree")
)

const (
	hrNeedInput2    = 0xC00D6D72
	hrNotAccepting2 = 0xC00D36C8
	streamChangeHR  = 0xC00D6D61
)

// mfCall 调用 COM vtable 方法(ole32 CoTaskMemFree 等同理);vet unsafeptr 对此固有形态误报,勿改。
func mfCall(obj uintptr, idx int, args ...uintptr) uintptr {
	vt := *(*unsafe.Pointer)(unsafe.Pointer(obj))
	fn := *(*uintptr)(unsafe.Add(vt, uintptr(idx)*8))
	r, _, _ := syscall.SyscallN(fn, append([]uintptr{obj}, args...)...)
	return r
}

func mfRelease(obj uintptr) {
	if obj != 0 {
		mfCall(obj, 2)
	}
}

func mfStartup() error {
	hr, _, _ := procMFStartup.Call(0x00020070, 0)
	if hr != 0 {
		return fmt.Errorf("music: MFStartup 失败 0x%x", uint32(hr))
	}
	return nil
}

func mfShutdown() { procMFShutdown.Call() }

func mfNewMediaType() (uintptr, error) {
	var mt uintptr
	hr, _, _ := procMFCreateMT.Call(uintptr(unsafe.Pointer(&mt)))
	if hr != 0 || mt == 0 {
		return 0, fmt.Errorf("music: MFCreateMediaType 失败 0x%x", uint32(hr))
	}
	return mt, nil
}

func mtSetGUID(mt uintptr, key, val *mguid) uintptr {
	return mfCall(mt, 24, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(val)))
}
func mtSetU32(mt uintptr, key *mguid, v uint32) uintptr {
	return mfCall(mt, 21, uintptr(unsafe.Pointer(key)), uintptr(v))
}
func mtGetGUID(mt uintptr, key *mguid) (mguid, error) {
	var g mguid
	hr := mfCall(mt, 10, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&g)))
	if hr != 0 {
		return g, fmt.Errorf("0x%x", uint32(hr))
	}
	return g, nil
}

type regTypeInfoX struct {
	Major   mguid
	Subtype mguid
}

func enumMFTs(category *mguid, flags uint32, inInfo, outInfo *regTypeInfoX) (unsafe.Pointer, uint32, error) {
	var acts unsafe.Pointer
	var count uint32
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
		return nil, 0, fmt.Errorf("music: MFTEnumEx 失败 0x%x", uint32(hr))
	}
	return acts, count, nil
}

func activateAt(acts unsafe.Pointer, i int) uintptr {
	return *(*uintptr)(unsafe.Add(acts, uintptr(i)*8))
}

func freeActivates(acts unsafe.Pointer, count uint32) {
	for i := 0; i < int(count); i++ {
		mfRelease(activateAt(acts, i))
	}
	if acts != nil {
		ole32Free.Call(uintptr(acts))
	}
}

// makeSampleFromBytes 建一个装了 data 的输入样本(调用方负责释放 sample 与 buf)。
func makeSampleFromBytes(data []byte) (sample, buf uintptr, err error) {
	if hr, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&sample))); hr != 0 {
		return 0, 0, fmt.Errorf("music: MFCreateSample 0x%x", uint32(hr))
	}
	if hr, _, _ := procMFCreateMemBuf.Call(uintptr(len(data)), uintptr(unsafe.Pointer(&buf))); hr != 0 {
		mfRelease(sample)
		return 0, 0, fmt.Errorf("music: MFCreateMemoryBuffer 0x%x", uint32(hr))
	}
	var ptr unsafe.Pointer
	var maxLen, curLen uint32
	if hr := mfCall(buf, 3, uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&curLen))); hr != 0 {
		mfRelease(sample)
		mfRelease(buf)
		return 0, 0, fmt.Errorf("music: 缓冲 Lock 0x%x", uint32(hr))
	}
	copy(unsafe.Slice((*byte)(ptr), len(data)), data)
	mfCall(buf, 4)
	mfCall(buf, 6, uintptr(len(data)))
	if hr := mfCall(sample, 42, buf); hr != 0 {
		mfRelease(sample)
		mfRelease(buf)
		return 0, 0, fmt.Errorf("music: AddBuffer 0x%x", uint32(hr))
	}
	return sample, buf, nil
}

// sampleToBytes 把一个 IMFMediaBuffer 样本读成新字节(经 ConvertToContiguousBuffer)。
func sampleToBytes(sample uintptr) ([]byte, error) {
	var cont uintptr
	if hr := mfCall(sample, 41, uintptr(unsafe.Pointer(&cont))); hr != 0 || cont == 0 {
		return nil, fmt.Errorf("music: ConvertToContiguousBuffer 0x%x", uint32(hr))
	}
	defer mfRelease(cont)
	var ptr unsafe.Pointer
	var maxLen, curLen uint32
	if hr := mfCall(cont, 3, uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&curLen))); hr != 0 {
		return nil, fmt.Errorf("music: 输出 Lock 0x%x", uint32(hr))
	}
	data := append([]byte(nil), unsafe.Slice((*byte)(ptr), curLen)...)
	mfCall(cont, 4)
	return data, nil
}

type mfOutputData struct {
	StreamID uint32
	_        uint32
	Sample   uintptr
	Status   uint32
	_        uint32
	Events   uintptr
}
