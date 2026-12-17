//go:build windows

package voice

// Windows 录音/放音:经 winmm 波形音频 API(轮询模式,不回调)。
// 设备优先以 8kHz 打开;老设备不支持时退 16kHz 并在软件里升/降采样。

import (
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	winmm              = syscall.NewLazyDLL("winmm.dll")
	pWaveInOpen        = winmm.NewProc("waveInOpen")
	pWaveInPrepare     = winmm.NewProc("waveInPrepareHeader")
	pWaveInUnprepare   = winmm.NewProc("waveInUnprepareHeader")
	pWaveInAddBuffer   = winmm.NewProc("waveInAddBuffer")
	pWaveInStart       = winmm.NewProc("waveInStart")
	pWaveInStop        = winmm.NewProc("waveInStop")
	pWaveInReset       = winmm.NewProc("waveInReset")
	pWaveInClose       = winmm.NewProc("waveInClose")
	pWaveOutOpen       = winmm.NewProc("waveOutOpen")
	pWaveOutPrepare    = winmm.NewProc("waveOutPrepareHeader")
	pWaveOutUnprepare  = winmm.NewProc("waveOutUnprepareHeader")
	pWaveOutWrite      = winmm.NewProc("waveOutWrite")
	pWaveOutReset      = winmm.NewProc("waveOutReset")
	pWaveOutClose      = winmm.NewProc("waveOutClose")
	pWaveInGetNumDevs  = winmm.NewProc("waveInGetNumDevs")
	pWaveOutGetNumDevs = winmm.NewProc("waveOutGetNumDevs")
	pWaveInGetDevCaps  = winmm.NewProc("waveInGetDevCapsW")
	pWaveOutGetDevCaps = winmm.NewProc("waveOutGetDevCapsW")
)

const (
	waveMapper   = 0xFFFFFFFF
	callbackNull = 0
	whdrDone     = 0x00000001
	formatPCM    = 1
	numBuffers   = 8
)

type waveFormatEx struct {
	Tag            uint16
	Channels       uint16
	SamplesPerSec  uint32
	AvgBytesPerSec uint32
	BlockAlign     uint16
	BitsPerSample  uint16
	Size           uint16
}

type waveHdr struct {
	Data     *byte
	Length   uint32
	Recorded uint32
	User     uintptr
	Flags    uint32
	Loops    uint32
	Next     *waveHdr
	Reserved uintptr
}

type waveBuf struct {
	hdr  waveHdr
	data []byte
}

type pcmDevice struct {
	rate    int
	inDev   uintptr
	outDev  uintptr
	inBufs  []*waveBuf
	outBufs []*waveBuf
	playCh  chan []byte
	stopCh  chan struct{}
	wg      sync.WaitGroup
	once    sync.Once
}

func newPcmDeviceAt(inID, outID int) (*pcmDevice, error) {
	var lastErr error
	for _, rate := range []int{8000, 16000} {
		d, err := tryOpenDevice(rate, inID, outID)
		if err == nil {
			d.wg.Add(1)
			go d.playLoop()
			return d, nil
		}
		lastErr = err
	}
	return nil, fmt.Errorf("voice: 打开录音/放音设备失败: %w", lastErr)
}

func deviceIDArg(id int) uintptr {
	if id < 0 {
		return waveMapper
	}
	return uintptr(id)
}

func tryOpenDevice(rate int, inID, outID int) (*pcmDevice, error) {
	wfx := waveFormatEx{
		Tag: formatPCM, Channels: 1,
		SamplesPerSec: uint32(rate), AvgBytesPerSec: uint32(rate * 2),
		BlockAlign: 2, BitsPerSample: 16,
	}
	var inDev uintptr
	r, _, _ := pWaveInOpen.Call(
		uintptr(unsafe.Pointer(&inDev)), deviceIDArg(inID),
		uintptr(unsafe.Pointer(&wfx)), 0, 0, callbackNull)
	if r != 0 {
		return nil, fmt.Errorf("waveInOpen(0x%x)", r)
	}
	var outDev uintptr
	r, _, _ = pWaveOutOpen.Call(
		uintptr(unsafe.Pointer(&outDev)), deviceIDArg(outID),
		uintptr(unsafe.Pointer(&wfx)), 0, 0, callbackNull)
	if r != 0 {
		pWaveInClose.Call(inDev)
		return nil, fmt.Errorf("waveOutOpen(0x%x)", r)
	}
	frameBytes := rate * 2 / 50
	d := &pcmDevice{
		rate: rate, inDev: inDev, outDev: outDev,
		playCh: make(chan []byte, 25),
		stopCh: make(chan struct{}),
	}
	for i := 0; i < numBuffers; i++ {
		in := &waveBuf{data: make([]byte, frameBytes)}
		in.hdr.Data = &in.data[0]
		in.hdr.Length = uint32(frameBytes)
		r, _, _ := pWaveInPrepare.Call(inDev, uintptr(unsafe.Pointer(&in.hdr)), uintptr(unsafe.Sizeof(in.hdr)))
		if r != 0 {
			d.closeHandles()
			return nil, fmt.Errorf("waveInPrepareHeader(0x%x)", r)
		}
		d.inBufs = append(d.inBufs, in)

		out := &waveBuf{data: make([]byte, frameBytes)}
		out.hdr.Data = &out.data[0]
		out.hdr.Length = uint32(frameBytes)
		r, _, _ = pWaveOutPrepare.Call(outDev, uintptr(unsafe.Pointer(&out.hdr)), uintptr(unsafe.Sizeof(out.hdr)))
		if r != 0 {
			d.closeHandles()
			return nil, fmt.Errorf("waveOutPrepareHeader(0x%x)", r)
		}
		d.outBufs = append(d.outBufs, out)
	}
	return d, nil
}

func (d *pcmDevice) closeHandles() {
	pWaveInReset.Call(d.inDev)
	for _, b := range d.inBufs {
		pWaveInUnprepare.Call(d.inDev, uintptr(unsafe.Pointer(&b.hdr)), uintptr(unsafe.Sizeof(b.hdr)))
	}
	pWaveInClose.Call(d.inDev)
	pWaveOutReset.Call(d.outDev)
	for _, b := range d.outBufs {
		pWaveOutUnprepare.Call(d.outDev, uintptr(unsafe.Pointer(&b.hdr)), uintptr(unsafe.Sizeof(b.hdr)))
	}
	pWaveOutClose.Call(d.outDev)
}

// startCapture 把所有录音缓冲入队并开始采集;回调收到的是 8kHz 的 20ms PCM。
func (d *pcmDevice) startCapture(cb func(pcm []byte)) {
	for _, b := range d.inBufs {
		pWaveInAddBuffer.Call(d.inDev, uintptr(unsafe.Pointer(&b.hdr)), uintptr(unsafe.Sizeof(b.hdr)))
	}
	pWaveInStart.Call(d.inDev)
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		for {
			select {
			case <-d.stopCh:
				return
			default:
			}
			progressed := false
			for _, b := range d.inBufs {
				if b.hdr.Flags&whdrDone == 0 {
					continue
				}
				progressed = true
				n := int(b.hdr.Recorded)
				if n > len(b.data) {
					n = len(b.data)
				}
				raw := append([]byte(nil), b.data[:n]...)
				b.hdr.Recorded = 0
				b.hdr.Flags &^= whdrDone
				pWaveInAddBuffer.Call(d.inDev, uintptr(unsafe.Pointer(&b.hdr)), uintptr(unsafe.Sizeof(b.hdr)))
				if pcm := d.to8k(raw); len(pcm) > 0 {
					cb(pcm)
				}
			}
			if !progressed {
				time.Sleep(4 * time.Millisecond)
			}
		}
	}()
}

// to8k 把设备采样率的 PCM 转成 8kHz(16kHz 时相邻采样平均降采样)。
func (d *pcmDevice) to8k(pcm []byte) []byte {
	if d.rate == 8000 {
		return pcm
	}
	n := len(pcm) / 4
	out := make([]byte, n*2)
	for i := 0; i < n; i++ {
		a := int16(uint16(pcm[4*i]) | uint16(pcm[4*i+1])<<8)
		b := int16(uint16(pcm[4*i+2]) | uint16(pcm[4*i+3])<<8)
		v := uint16(int16((int(a) + int(b)) / 2))
		out[2*i] = byte(v)
		out[2*i+1] = byte(v >> 8)
	}
	return out
}

// from8k 把 8kHz PCM 转成设备采样率(16kHz 时每采样复制一份)。
func (d *pcmDevice) from8k(pcm []byte) []byte {
	if d.rate == 8000 {
		return pcm
	}
	out := make([]byte, len(pcm)*2)
	for i := 0; i+1 < len(pcm); i += 2 {
		out[4*i] = pcm[i]
		out[4*i+1] = pcm[i+1]
		out[4*i+2] = pcm[i]
		out[4*i+3] = pcm[i+1]
	}
	return out
}

func (d *pcmDevice) playLoop() {
	defer d.wg.Done()
	inUse := make([]bool, len(d.outBufs))
	for {
		for i, b := range d.outBufs {
			if inUse[i] && b.hdr.Flags&whdrDone != 0 {
				b.hdr.Flags &^= whdrDone
				inUse[i] = false
			}
		}
		select {
		case <-d.stopCh:
			return
		case pcm := <-d.playCh:
			idx := -1
			for i := range d.outBufs {
				if !inUse[i] {
					idx = i
					break
				}
			}
			if idx < 0 {
				continue // 设备忙:丢这一帧,语音可丢
			}
			b := d.outBufs[idx]
			data := d.from8k(pcm)
			for i := range b.data {
				b.data[i] = 0
			}
			copy(b.data, data)
			r, _, _ := pWaveOutWrite.Call(d.outDev, uintptr(unsafe.Pointer(&b.hdr)), uintptr(unsafe.Sizeof(b.hdr)))
			if r == 0 {
				inUse[idx] = true
			}
		case <-time.After(4 * time.Millisecond):
		}
	}
}

// writePcm 入队一帧 8kHz PCM;队列满时直接丢弃(宁丢勿延迟)。
func (d *pcmDevice) writePcm(pcm []byte) {
	select {
	case d.playCh <- pcm:
	default:
	}
}

func (d *pcmDevice) close() {
	d.once.Do(func() {
		close(d.stopCh)
		d.wg.Wait()
		d.closeHandles()
	})
}

type waveInCapsW struct {
	MID           uint16
	PID           uint16
	DriverVersion uint32
	Name          [32]uint16
	Formats       uint32
	Channels      uint16
	Reserved      uint16
}

type waveOutCapsW struct {
	MID           uint16
	PID           uint16
	DriverVersion uint32
	Name          [32]uint16
	Formats       uint32
	Channels      uint16
	Reserved      uint16
	Support       uint32
}

// ListDevices 枚举系统的录音与放音设备(Windows 实现)。
func ListDevices() (ins, outs []DeviceInfo) {
	ins = []DeviceInfo{}
	outs = []DeviceInfo{}
	if r, _, _ := pWaveInGetNumDevs.Call(); r != 0 {
		for i := 0; i < int(r); i++ {
			var caps waveInCapsW
			if rr, _, _ := pWaveInGetDevCaps.Call(uintptr(i), uintptr(unsafe.Pointer(&caps)), uintptr(unsafe.Sizeof(caps))); rr == 0 {
				ins = append(ins, DeviceInfo{ID: i, Name: syscall.UTF16ToString(caps.Name[:])})
			}
		}
	}
	if r, _, _ := pWaveOutGetNumDevs.Call(); r != 0 {
		for i := 0; i < int(r); i++ {
			var caps waveOutCapsW
			if rr, _, _ := pWaveOutGetDevCaps.Call(uintptr(i), uintptr(unsafe.Pointer(&caps)), uintptr(unsafe.Sizeof(caps))); rr == 0 {
				outs = append(outs, DeviceInfo{ID: i, Name: syscall.UTF16ToString(caps.Name[:])})
			}
		}
	}
	return ins, outs
}
