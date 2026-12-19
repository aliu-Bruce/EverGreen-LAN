package ipc

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"math"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// 写一段 3 秒 44.1kHz 双声道 PCM16 WAV(440Hz),供音乐端到端测试。
func writeMusicWAV(t *testing.T) string {
	t.Helper()
	const sr = 44100
	const frames = sr * 3
	var buf bytes.Buffer
	data := make([]byte, frames*4)
	for i := 0; i < frames; i++ {
		v := int16(0.4 * 32767 * math.Sin(2*math.Pi*440*float64(i)/sr))
		binary.LittleEndian.PutUint16(data[i*4:], uint16(v))
		binary.LittleEndian.PutUint16(data[i*4+2:], uint16(v))
	}
	buf.WriteString("RIFF")
	binary.Write(&buf, binary.LittleEndian, uint32(36+len(data)))
	buf.WriteString("WAVEfmt ")
	binary.Write(&buf, binary.LittleEndian, uint32(16))
	binary.Write(&buf, binary.LittleEndian, uint16(1))
	binary.Write(&buf, binary.LittleEndian, uint16(2))
	binary.Write(&buf, binary.LittleEndian, uint32(sr))
	binary.Write(&buf, binary.LittleEndian, uint32(sr*4))
	binary.Write(&buf, binary.LittleEndian, uint16(4))
	binary.Write(&buf, binary.LittleEndian, uint16(16))
	buf.WriteString("data")
	binary.Write(&buf, binary.LittleEndian, uint32(len(data)))
	buf.Write(data)
	path := filepath.Join(t.TempDir(), "tone.wav")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func joinPair(t *testing.T) (host, guest *harness) {
	t.Helper()
	host = newHarness(t)
	guest = newHarness(t)
	port := freeUDPPort(t)
	const code = "eglan7777"
	if got := host.request(t, "start-host", map[string]any{
		"code": code, "name": "房主", "listen": port,
	}); got["state"] != "hosting" {
		t.Fatalf("开房失败: %v", got)
	}
	joinID := "mj1"
	b, _ := json.Marshal(map[string]any{
		"op": "join", "id": joinID, "code": code,
		"peer": net.JoinHostPort("127.0.0.1", itoa(port)), "name": "访客",
	})
	if _, err := guest.in.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	guest.wait(t, func(m map[string]any) bool { return m["id"] == joinID && m["type"] == "ok" })
	guest.event(t, "room-up", joinID)
	return host, guest
}

func musicStateIs(state string) func(map[string]any) bool {
	return func(m map[string]any) bool {
		return m["type"] == "event" && m["name"] == "music-state" && m["state"] == state
	}
}

// 音乐端到端(仅 Windows 有音频管线):房主开播→成员聆听;成员申请→批准→开播→房主切断。
func TestMusicBroadcastLifecycle(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("music pipeline is windows-only for now")
	}
	useFakeCapabilities(t)
	host, guest := joinPair(t)
	wav := writeMusicWAV(t)
	// 同步聊天流(后续信令都走它):成员发一条群聊,房主收到即两边通了。
	if got := guest.request(t, "chat-send", map[string]any{"to": "", "text": "hi"}); got["type"] != "ok" {
		t.Skipf("chat unavailable here: %v", got)
	}
	host.event(t, "chat-msg", "")

	// 房主开播。
	if got := host.request(t, "music-play", map[string]any{"path": wav}); got["type"] != "ok" {
		t.Fatalf("music-play 应答不符: %v", got)
	}
	// 成员应进入聆听(开播广播信令或首个音乐帧触发的 listening)。
	guest.wait(t, musicStateIs("listening"))
	// 成员本地停听(不影响房主刷播)。
	if got := guest.request(t, "music-stop", nil); got["type"] != "ok" {
		t.Fatalf("guest music-stop: %v", got)
	}
	// 房主停播。
	if got := host.request(t, "music-stop", nil); got["type"] != "ok" {
		t.Fatalf("host music-stop: %v", got)
	}

	// 成员申请当 DJ。
	if got := guest.request(t, "music-request", nil); got["type"] != "ok" {
		t.Fatalf("music-request 应答不符: %v", got)
	}
	host.wait(t, musicStateIs("requested"))
	// 房主批准。
	if got := host.request(t, "music-respond", map[string]any{"accept": true}); got["type"] != "ok" {
		t.Fatalf("music-respond 应答不符: %v", got)
	}
	guest.wait(t, musicStateIs("approved"))
	// 成员开播。
	if got := guest.request(t, "music-play", map[string]any{"path": wav}); got["type"] != "ok" {
		t.Fatalf("guest music-play 应答不符: %v", got)
	}
	host.wait(t, musicStateIs("listening"))
	// 房主切断 DJ。
	if got := host.request(t, "music-stop", nil); got["type"] != "ok" {
		t.Fatalf("host cut DJ: %v", got)
	}
	guest.wait(t, musicStateIs("ended"))

	if s := guest.request(t, "stop", nil); s["state"] != "idle" {
		t.Fatalf("成员 stop 失败: %v", s)
	}
	if s := host.request(t, "stop", nil); s["state"] != "idle" {
		t.Fatalf("主机 stop 失败: %v", s)
	}
}
