// Package voice 实现房间内语音的音频面:本机采集、μ-law 编码、
// 经 mesh 语音帧发送;收到对端帧先经抖动缓冲再解码播放。
// 支持一对一通话与群语音频道两种对端集合,由上层信令决定启停。
//
// 信令(呼叫/应答/挂断/频道进出)不在本包:走 chat 包的信令行,由上层状态机驱动本包启停。
package voice

import (
	"errors"
	"math"
	"sort"
	"sync"
	"time"
)

// FrameSamples 是 20ms 一帧在 8kHz 下的采样数。
const FrameSamples = 160

// DeviceInfo 是一个录音/放音设备(ID 为系统设备序号,-1 表示系统默认)。
type DeviceInfo struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Manager 持有一次通话的设备与抖动缓冲;服务一个对端(1 对 1)或一组对端(群频道)。
type Manager struct {
	sendFn func(seq uint16, audio []byte) error

	mu        sync.Mutex
	peers     map[string]bool
	active    bool
	muted     bool
	dev       *pcmDevice
	jb        *jitterBuffer
	seq       uint16
	lastHeard map[string]time.Time
	levels    map[string]float64 // 对端 IP → 最近帧的平滑 RMS 电平(0~1,供波形/亮度指示)
	selfLevel float64            // 本机麦克风最近帧的平滑 RMS(供通话界面的电平条)
	selfAt    time.Time
	gate      bool      // 噪声门开关:安静帧以静音帧代替发出
	gateLoud  time.Time // 噪声门:最近一次超过阈值的时刻(滞留窗口防吞字头)

	stopCh chan struct{}
	wg     sync.WaitGroup
}

// New 构造语音管理器;sendFn 把编码好的帧经 mesh 发出(序号由本包维护)。
func New(sendFn func(seq uint16, audio []byte) error) *Manager {
	return &Manager{sendFn: sendFn, peers: map[string]bool{}, lastHeard: map[string]time.Time{}, levels: map[string]float64{}}
}

// newPcmDevice 打开系统默认设备(供冒烟测试与无选择场景)。
func newPcmDevice() (*pcmDevice, error) { return newPcmDeviceAt(-1, -1) }

// Start 为单个对端打开设备并开始收发;inID/outID 为设备序号,-1 表示系统默认。
func (m *Manager) Start(peer string, inID, outID int) error {
	return m.startWith([]string{peer}, inID, outID)
}

// StartChannel 为群语音频道打开设备;peers 是频道内其余成员的隧道 IP 集合。
func (m *Manager) StartChannel(peers []string, inID, outID int) error {
	return m.startWith(peers, inID, outID)
}

// SetPeers 更新频道成员集合(频道内有人加入/离开时由上层同步)。
func (m *Manager) SetPeers(peers []string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.active {
		return
	}
	m.peers = peerSet(peers)
}

func peerSet(list []string) map[string]bool {
	out := make(map[string]bool, len(list))
	for _, ip := range list {
		if ip != "" {
			out[ip] = true
		}
	}
	return out
}

func (m *Manager) startWith(peers []string, inID, outID int) error {
	m.mu.Lock()
	if m.active {
		m.mu.Unlock()
		return errors.New("voice: 已有通话进行中")
	}
	m.mu.Unlock()

	dev, err := newPcmDeviceAt(inID, outID)
	if err != nil {
		return err
	}
	m.mu.Lock()
	m.dev = dev
	m.jb = newJitterBuffer()
	m.peers = peerSet(peers)
	m.lastHeard = map[string]time.Time{}
	m.levels = map[string]float64{}
	m.selfLevel = 0
	m.gateLoud = time.Time{}
	m.muted = false
	m.seq = 0
	m.active = true
	m.stopCh = make(chan struct{})
	stopCh := m.stopCh
	m.mu.Unlock()

	dev.startCapture(func(pcm []byte) {
		rms := frameRMS(pcm)
		m.mu.Lock()
		m.selfLevel = 0.6*m.selfLevel + 0.4*rms
		m.selfAt = time.Now()
		muted := m.muted
		open := m.gatePassLocked(rms, m.selfAt)
		m.mu.Unlock()
		if muted {
			return
		}
		m.mu.Lock()
		m.seq++
		seq := m.seq
		m.mu.Unlock()
		if !open {
			pcm = make([]byte, len(pcm)) // 噪声门关时段:发静音帧保持时序与序号连续
		}
		_ = m.sendFn(seq, EncodeFrame(pcm))
	})
	m.wg.Add(1)
	go m.playLoop(dev, stopCh)
	return nil
}

// Play 把对端的一帧语音喂给抖动缓冲;不属于当前通话/频道对端时静默丢弃。
func (m *Manager) Play(fromIP string, seq uint16, audio []byte) {
	m.mu.Lock()
	if !m.active || !m.peers[fromIP] {
		m.mu.Unlock()
		return
	}
	if m.lastHeard == nil {
		m.lastHeard = map[string]time.Time{}
	}
	if m.levels == nil {
		m.levels = map[string]float64{}
	}
	m.lastHeard[fromIP] = time.Now()
	// 电平指示:按本帧 PCM 算 RMS 再指数平滑(界面波形/亮度用)。
	if rms := frameRMS(DecodeFrame(audio)); rms > 0 {
		if old, ok := m.levels[fromIP]; ok {
			rms = 0.55*old + 0.45*rms
		}
		m.levels[fromIP] = rms
	}
	jb := m.jb
	m.mu.Unlock()
	if jb != nil {
		jb.Push(seq, audio)
	}
}

// Levels 返回最近 400ms 内有帧到达的对端的平滑 RMS 电平(0~1 归一化在界面侧做)。
func (m *Manager) Levels() map[string]float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	out := map[string]float64{}
	for ip, t := range m.lastHeard {
		if now.Sub(t) < 400*time.Millisecond {
			if lv, ok := m.levels[ip]; ok && lv > 0.005 {
				out[ip] = lv
			}
		}
	}
	return out
}

// Speaking 返回最近 400ms 内有语音帧到达的对端 IP 列表(供说话指示)。
func (m *Manager) Speaking() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now()
	out := []string{}
	for ip, t := range m.lastHeard {
		if now.Sub(t) < 400*time.Millisecond {
			out = append(out, ip)
		}
	}
	sort.Strings(out)
	return out
}

// frameRMS 计算一段 16-bit 小端 PCM 的归一化 RMS(0~1)。
func frameRMS(pcm []byte) float64 {
	n := len(pcm) / 2
	if n == 0 {
		return 0
	}
	var sum float64
	for i := 0; i < n; i++ {
		v := float64(int16(uint16(pcm[i*2])|uint16(pcm[i*2+1])<<8)) / 32768
		sum += v * v
	}
	return math.Sqrt(sum / float64(n))
}

// gateThresholdRMS 噪声门阈值:低于此电平视为环境声(约 -38dBFS)。
const gateThresholdRMS = 0.012

// gatePassLocked 判定本帧是否放行(须已持 m.mu)。
// 关时永远放行;开时:本帧够响立刻放行并刷新滞留时刻,否则在最近响过 200ms 内仍放行(防吞字头/尾)。
func (m *Manager) gatePassLocked(rms float64, now time.Time) bool {
	if !m.gate {
		return true
	}
	if rms >= gateThresholdRMS {
		m.gateLoud = now
		return true
	}
	return now.Sub(m.gateLoud) < 200*time.Millisecond
}

// SelfLevel 返回本机麦克风的平滑 RMS 电平;600ms 无新帧时视为静默归零。
func (m *Manager) SelfLevel() float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !m.active || m.selfAt.IsZero() || time.Since(m.selfAt) > 600*time.Millisecond {
		return 0
	}
	return m.selfLevel
}

// SetGate 开关噪声门(安静时段以静音帧代替发出,滤掉键盘/风扇等环境声)。
func (m *Manager) SetGate(on bool) {
	m.mu.Lock()
	m.gate = on
	if on {
		m.gateLoud = time.Time{}
	}
	m.mu.Unlock()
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
	m.peers = map[string]bool{}
	m.lastHeard = map[string]time.Time{}
	m.levels = map[string]float64{}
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
