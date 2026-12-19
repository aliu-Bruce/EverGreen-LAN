package voice

import (
	"encoding/binary"
	"testing"
	"time"
)

func pcmConst(v int16, n int) []byte {
	b := make([]byte, n*2)
	for i := 0; i < n; i++ {
		binary.LittleEndian.PutUint16(b[i*2:], uint16(v))
	}
	return b
}

func TestFrameRMS(t *testing.T) {
	if got := frameRMS(pcmConst(0, 100)); got != 0 {
		t.Fatalf("silence rms=%v, want 0", got)
	}
	if got := frameRMS(pcmConst(16384, 100)); got < 0.49 || got > 0.51 {
		t.Fatalf("half-scale rms=%v, want ~0.5", got)
	}
	if got := frameRMS(nil); got != 0 {
		t.Fatalf("empty rms=%v, want 0", got)
	}
}

// 噪声门:安静帧拦截、够响帧放行并滞留 200ms、超时再静默才重新拦截;关时恒放行。
func TestNoiseGate(t *testing.T) {
	m := &Manager{gate: true}
	now := time.Now()
	if m.gatePassLocked(0.001, now) {
		t.Fatal("quiet frame passed gate")
	}
	if !m.gatePassLocked(0.1, now) {
		t.Fatal("loud frame blocked by gate")
	}
	if !m.gatePassLocked(0.001, now.Add(100*time.Millisecond)) {
		t.Fatal("quiet frame within hangover should pass")
	}
	if m.gatePassLocked(0.001, now.Add(300*time.Millisecond)) {
		t.Fatal("quiet frame after hangover should be blocked")
	}
	m.gate = false
	if !m.gatePassLocked(0, now.Add(time.Hour)) {
		t.Fatal("gate off should always pass")
	}
}

// SelfLevel:无活动时归零(界面电平条熄灭)。
func TestSelfLevelIdle(t *testing.T) {
	m := &Manager{}
	if got := m.SelfLevel(); got != 0 {
		t.Fatalf("idle self level=%v, want 0", got)
	}
}
