package mesh

import (
	"net"
	"testing"
)

func TestPingFrames(t *testing.T) {
	var nonce [8]byte
	copy(nonce[:], []byte{1, 2, 3, 4, 5, 6, 7, 8})
	ip := net.ParseIP("10.66.7.2")

	q := packPing(pingMagic, nonce, ip)
	if len(q) != len(pingMagic)+12 {
		t.Fatalf("ping frame len = %d", len(q))
	}
	gotNonce, gotIP, ok := parsePing(q, pingMagic)
	if !ok || gotNonce != nonce || !gotIP.Equal(ip) {
		t.Fatalf("ping roundtrip: ok=%v nonce=%v ip=%v", ok, gotNonce, gotIP)
	}
	if !isPingQuery(q) || isPingResult(q) {
		t.Fatal("ping kind classification wrong")
	}
	// 零地址目标(探测主机)往返。
	q0 := packPing(pingMagic, nonce, nil)
	_, ip0, ok := parsePing(q0, pingMagic)
	if !ok || !ip0.IsUnspecified() {
		t.Fatalf("zero target roundtrip: %v %v", ip0, ok)
	}
	// IP 包不得被误判为探测帧。
	if isPingQuery([]byte{0x45, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}) {
		t.Fatal("IPv4 packet misclassified as ping")
	}
}

func TestVoiceFrames(t *testing.T) {
	audio := []byte{0xFF, 0x80, 0x00, 0x55}
	p := packVoice(net.ParseIP("10.66.7.3"), 513, audio)
	sender, seq, got, ok := parseVoice(p)
	if !ok || sender != "10.66.7.3" || seq != 513 || len(got) != len(audio) {
		t.Fatalf("voice roundtrip: ok=%v sender=%s seq=%d len=%d", ok, sender, seq, len(got))
	}
	if _, _, _, ok := parseVoice([]byte("EGV1\x01")); ok {
		t.Fatal("short voice frame accepted")
	}
	if _, _, _, ok := parseVoice([]byte{0x45, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}); ok {
		t.Fatal("IPv4 packet misclassified as voice")
	}
}
