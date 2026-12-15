// Package voice 实现房间内一对一语音通话的音频面:本机采集、μ-law 编码、
// 经 mesh 语音帧发送;收到对端帧先经抖动缓冲再解码播放。
//
// 信令(呼叫/应答/挂断)不在本包:走 chat 包的信令行,由上层状态机驱动本包启停。
package voice

import (
	"errors"
	"sync"
	"time"
)

// FrameSamples 是 20ms 一帧在 8kHz 下的采样数。
const FrameSamples = 160

// Manager 持有一次通话的设备与抖动缓冲;一个时刻只服务一个对端。
type Manager struct {
	sendFn func(seq uint16, audio []byte) error

	mu     sync.Mutex
	peer   string
	active bool
	muted  bool
	dev    *pcmDevice
	jb     *jitterBuffer
	seq    uint16

	stopCh chan struct{}
	wg     sync.WaitGroup
}

// New 构造语音管理器;sendFn 把编码好的帧经 mesh 发出(序号由本包维护)。
func New(sendFn func(seq uint16, audio []byte) error) *Manager {
	return &Manager{sendFn: sendFn}
}

// Start 为对端 peer 打开录音与放音设备并开始收发。
func (m *Manager) Start(peer string) error {
	m.mu.Lock()
	if m.active {
		m.mu.Unlock()
		return errors.New("voice: 已有通话进行中")
	}
	m.mu.Unlock()

	dev, err := newPcmDevice()
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.dev = dev
	m.jb = newJitterBuffer()
	m.peer = peer
	m.seq = 0
	m.active = true
	m.stopCh = make(chan struct{})
	stopCh := m.stopCh
	m.mu.Unlock()

	dev.startCapture(func(pcm []byte) {
		m.mu.Lock()
		muted := m.muted
		m.mu.Unlock()
		if muted {
			return
		}
		m.mu.Lock()
		m.seq++
		seq := m.seq
		m.mu.Unlock()
		_ = m.sendFn(seq, EncodeFrame(pcm))
	})
	m.wg.Add(1)
	go m.playLoop(dev, stopCh)
	return nil
}

// Play 把对端的一帧语音喂给抖动缓冲;非通话对端或未通话时静默丢弃。
func (m *Manager) Play(fromIP string, seq uint16, audio []byte) {
	m.mu.Lock()
	if !m.active || fromIP != m.peer {
		m.mu.Unlock()
		return
	}
	jb := m.jb
	m.mu.Unlock()
	if jb != nil {
		jb.Push(seq, audio)
	}
}

// SetMuted 静音本机麦克风(停发、不停收)。
func (m *Manager) SetMuted(muted bool) {
	m.mu.Lock()
	m.muted = muted
	m.mu.Unlock()
}

// Stop 停止设备并清空通话状态;幂等。
func (m *Manager) Stop() {
	m.mu.Lock()
	if !m.active {
		m.mu.Unlock()
		return
	}
	m.active = false
	m.peer = ""
	close(m.stopCh)
	dev := m.dev
	m.dev = nil
	m.mu.Unlock()
	if dev != nil {
		dev.close()
	}
	m.wg.Wait()
}

// Active 报告是否处于通话中。
func (m *Manager) Active() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

func (m *Manager) playLoop(dev *pcmDevice, stopCh chan struct{}) {
	defer m.wg.Done()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-stopCh:
			return
		case <-ticker.C:
			m.mu.Lock()
			jb := m.jb
			m.mu.Unlock()
			var pcm []byte
			if jb != nil {
				if frame := jb.Pop(); frame != nil {
					pcm = DecodeFrame(frame)
				}
			}
			if pcm == nil {
				pcm = make([]byte, FrameSamples*2) // 缺帧补静音
			}
			dev.writePcm(pcm)
		}
	}
}

// ---- 抖动缓冲 ----

// jitterBuffer 按序号存放语音帧,播放侧每 20ms 取下一帧;缺帧返回 nil(补静音),
// 落后太多则跳到最旧的已到达帧重新对齐。
type jitterBuffer struct {
	mu      sync.Mutex
	frames  map[uint16][]byte
	next    uint16
	started bool
	primed  bool
}

func newJitterBuffer() *jitterBuffer {
	return &jitterBuffer{frames: map[uint16][]byte{}}
}

func (j *jitterBuffer) Push(seq uint16, audio []byte) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.started {
		j.next = seq
		j.started = true
	}
	if _, dup := j.frames[seq]; dup {
		return
	}
	// 明显过期的帧(序号已播过)直接丢弃。
	if int16(seq-j.next) < 0 {
		return
	}
	cp := make([]byte, len(audio))
	copy(cp, audio)
	j.frames[seq] = cp
	if len(j.frames) > 25 {
		// 队列爆了:丢掉最旧的若干帧,给实时性让路。
		for len(j.frames) > 10 {
			delete(j.frames, j.next)
			j.next++
		}
	}
}

// Pop 取下一帧;无帧返回 nil。
func (j *jitterBuffer) Pop() []byte {
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.started {
		return nil
	}
	if f, ok := j.frames[j.next]; ok {
		delete(j.frames, j.next)
		j.next++
		return f
	}
	// 缺当前帧:若已有帧在后面不远处,等一拍(补静音);落后太多则直接跳过去。
	best := uint16(0)
	bestDist := int16(0x7FFF)
	for seq := range j.frames {
		if d := int16(seq - j.next); d > 0 && d < bestDist {
			bestDist = d
			best = seq
		}
	}
	if len(j.frames) > 0 && bestDist > 5 {
		j.next = best
		if f, ok := j.frames[j.next]; ok {
			delete(j.frames, j.next)
			j.next++
			return f
		}
	}
	j.next++
	return nil
}
