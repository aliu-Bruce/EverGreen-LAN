//go:build windows

package music

// winmm 立体声播放器:默认输出设备,44100Hz/16bit/双声道轮询喂数。
// 队列有上限:跟不上就丢最旧块,保证延迟不累积(观看音乐的取舍)。

import (
	"fmt"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	winmm             = syscall.NewLazyDLL("winmm.dll")
	procWaveOutOpen   = winmm.NewProc("waveOutOpen")
	procWaveOutPrep   = winmm.NewProc("waveOutPrepareHeader")
	procWaveOutUnprep = winmm.NewProc("waveOutUnprepareHeader")
	procWaveOutWrite  = winmm.NewProc("waveOutWrite")
	procWaveOutReset  = winmm.NewProc("waveOutReset")
	procWaveOutClose  = winmm.NewProc("waveOutClose")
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

const (
	whdrDone       = 0x00000001
	playerMaxQueue = 12 // 每块约 46ms(AAC 帧),上限约半秒缓冲
	playerMaxLive  = 10
)

type mfPlayer struct {
	wave     uintptr
	mu       sync.Mutex
	queue    [][]byte
	inflight []*waveBuf
	stopped  bool
	done     chan struct{}
}

func newPlayer() (*mfPlayer, error) {
	p := &mfPlayer{done: make(chan struct{})}
	wfx := waveFormatEx{
		Tag:            1, // WAVE_FORMAT_PCM
		Channels:       Channels,
		SamplesPerSec:  SampleRate,
		AvgBytesPerSec: SampleRate * Channels * 2,
		BlockAlign:     Channels * 2,
		BitsPerSample:  16,
	}
	r, _, _ := procWaveOutOpen.Call(
		uintptr(unsafe.Pointer(&p.wave)), ^uintptr(0), // WAVE_MAPPER
		uintptr(unsafe.Pointer(&wfx)), 0, 0, 0)
	if r != 0 || p.wave == 0 {
		return nil, fmt.Errorf("waveOutOpen(0x%x)", r)
	}
	go p.writerLoop()
	return p, nil
}

func (p *mfPlayer) enqueue(pcm16 []byte) {
	if len(pcm16) == 0 {
		return
	}
	cp := append([]byte(nil), pcm16...)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.stopped {
		return
	}
	for len(p.queue) >= playerMaxQueue {
		p.queue = p.queue[1:] // 丢最旧块,延迟不累积
	}
	p.queue = append(p.queue, cp)
}

func (p *mfPlayer) writerLoop() {
	defer close(p.done)
	for {
		p.mu.Lock()
		if p.stopped {
			p.mu.Unlock()
			return
		}
		// 回收已播完的缓冲。
		kept := p.inflight[:0]
		for _, wb := range p.inflight {
			if wb.hdr.Flags&whdrDone != 0 {
				procWaveOutUnprep.Call(p.wave, uintptr(unsafe.Pointer(&wb.hdr)), uintptr(unsafe.Sizeof(wb.hdr)))
			} else {
				kept = append(kept, wb)
			}
		}
		p.inflight = kept

		if len(p.queue) > 0 && len(p.inflight) < playerMaxLive {
			chunk := p.queue[0]
			p.queue = p.queue[1:]
			wb := &waveBuf{data: chunk}
			wb.hdr.Data = &chunk[0]
			wb.hdr.Length = uint32(len(chunk))
			if r, _, _ := procWaveOutPrep.Call(p.wave, uintptr(unsafe.Pointer(&wb.hdr)), uintptr(unsafe.Sizeof(wb.hdr))); r == 0 {
				if r2, _, _ := procWaveOutWrite.Call(p.wave, uintptr(unsafe.Pointer(&wb.hdr)), uintptr(unsafe.Sizeof(wb.hdr))); r2 == 0 {
					p.inflight = append(p.inflight, wb)
				} else {
					procWaveOutUnprep.Call(p.wave, uintptr(unsafe.Pointer(&wb.hdr)), uintptr(unsafe.Sizeof(wb.hdr)))
				}
			}
		}
		p.mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
}

func (p *mfPlayer) close() {
	p.mu.Lock()
	if p.stopped {
		p.mu.Unlock()
		return
	}
	p.stopped = true
	p.queue = nil
	p.mu.Unlock()

	procWaveOutReset.Call(p.wave)
	select {
	case <-p.done:
	case <-time.After(2 * time.Second):
	}
	// 停止后其余在途缓冲统一回收(播放已重置,驱动侧可用)。
	for _, wb := range p.inflight {
		procWaveOutUnprep.Call(p.wave, uintptr(unsafe.Pointer(&wb.hdr)), uintptr(unsafe.Sizeof(wb.hdr)))
	}
	p.inflight = nil
	procWaveOutClose.Call(p.wave)
	p.wave = 0
}
