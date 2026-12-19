//go:build windows

package music

// IMFSourceReader 封装:打开任意系统可解的音频文件,统一转成 44.1kHz 双声道 float32。

import (
	"encoding/binary"
	"fmt"
	"math"
	"syscall"
	"unsafe"
)

const (
	srcReaderFirstAudio = 0xFFFFFFFD
	srcReaderFlagEnd    = 0x00000002
	srcReaderFlagError  = 0x00000001
)

type mfSource struct {
	reader uintptr
	kind   int // 0=float32, 1=pcm16, 2=pcm32(当前媒体类型决定)
	done   bool
}

func openSource(path string) (*mfSource, error) {
	if err := mfStartup(); err != nil {
		return nil, err
	}
	path16, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		mfShutdown()
		return nil, err
	}
	var reader uintptr
	hr, _, _ := procCreateSrcReader.Call(uintptr(unsafe.Pointer(path16)), 0, uintptr(unsafe.Pointer(&reader)))
	if hr != 0 || reader == 0 {
		mfShutdown()
		return nil, fmt.Errorf("music: 打不开音频文件(格式不受支持?) 0x%x", uint32(hr))
	}
	s := &mfSource{reader: reader}

	// 尝试把当前媒体类型定成 float32/44.1k/双声道(源读器会自动重采样/混音)。
	mt, merr := mfNewMediaType()
	if merr == nil {
		mtSetGUID(mt, &attrMajorType, &gAudioMajor)
		mtSetGUID(mt, &attrSubtype, &gFloat)
		mtSetU32(mt, &attrChannels, Channels)
		mtSetU32(mt, &attrSampleRate, SampleRate)
		mtSetU32(mt, &attrAvgBps, SampleRate*Channels*4)
		mtSetU32(mt, &attrBlockAlign, Channels*4)
		mtSetU32(mt, &attrBitsPer, 32)
		// SetCurrentMediaType=7(streamIdx, reserved=NULL, type)
		mfCall(reader, 7, srcReaderFirstAudio, 0, mt)
		mfRelease(mt)
	}
	// 读回当前 subtype 决定样本如何解释。
	s.kind = 0
	var cur uintptr
	if hr := mfCall(reader, 6, srcReaderFirstAudio, 0, uintptr(unsafe.Pointer(&cur))); hr == 0 && cur != 0 {
		if sub, serr := mtGetGUID(cur, &attrSubtype); serr == nil {
			switch sub {
			case gPCM:
				s.kind = 1
			case gFloat:
				s.kind = 0
			default:
				s.kind = 0
			}
		}
		mfRelease(cur)
	}
	return s, nil
}

func (s *mfSource) readPCM() ([]float32, int64, bool, error) {
	if s.done {
		return nil, 0, true, nil
	}
	for attempt := 0; attempt < 4; attempt++ {
		var actualIdx uint32
		var flags uint32
		var ts int64
		var sample uintptr
		hr := mfCall(s.reader, 9, srcReaderFirstAudio, 0,
			uintptr(unsafe.Pointer(&actualIdx)), uintptr(unsafe.Pointer(&flags)),
			uintptr(unsafe.Pointer(&ts)), uintptr(unsafe.Pointer(&sample)))
		if hr != 0 {
			return nil, 0, false, fmt.Errorf("music: 读取音频失败 0x%x", uint32(hr))
		}
		eof := flags&srcReaderFlagEnd != 0
		if flags&srcReaderFlagError != 0 {
			if sample != 0 {
				mfRelease(sample)
			}
			return nil, 0, false, fmt.Errorf("music: 音频流错误")
		}
		if sample == 0 {
			if eof {
				s.done = true
				return nil, ts, true, nil
			}
			continue // 偶发空样本,重试几次
		}
		data, err := sampleToBytes(sample)
		mfRelease(sample)
		if err != nil {
			return nil, 0, false, err
		}
		if eof {
			s.done = true
		}
		samples := bytesToFloats(data, s.kind)
		return samples, ts, eof, nil
	}
	return nil, 0, false, fmt.Errorf("music: 读取音频无数据")
}

func bytesToFloats(data []byte, kind int) []float32 {
	switch kind {
	case 1: // PCM16
		n := len(data) / 2
		out := make([]float32, n)
		for i := 0; i < n; i++ {
			v := int16(binary.LittleEndian.Uint16(data[i*2:]))
			out[i] = float32(v) / 32768
		}
		return out
	case 2: // PCM32
		n := len(data) / 4
		out := make([]float32, n)
		for i := 0; i < n; i++ {
			v := int32(binary.LittleEndian.Uint32(data[i*4:]))
			out[i] = float32(v) / 2147483648
		}
		return out
	default: // float32
		n := len(data) / 4
		out := make([]float32, n)
		for i := 0; i < n; i++ {
			out[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[i*4:]))
		}
		return out
	}
}

func (s *mfSource) close() {
	mfRelease(s.reader)
	s.reader = 0
	mfShutdown()
}
