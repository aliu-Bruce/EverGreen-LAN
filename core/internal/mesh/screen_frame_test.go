package mesh

import (
	"bytes"
	"net"
	"testing"
)

// 屏幕分片帧打包/解包往返:字段位置与分片合法性校验。
func TestScreenFrameRoundTrip(t *testing.T) {
	sender := net.ParseIP("10.66.7.2").To4()
	receiver := net.ParseIP("10.66.7.1").To4()
	chunk := []byte("hello-fragment")
	packed := packScreen(sender, receiver, 0x01020304, 3, 7, 1, chunk)

	gotSender, gotReceiver, fid, idx, cnt, mode, gotChunk, ok := parseScreen(packed)
	if !ok {
		t.Fatal("parseScreen rejected packed frame")
	}
	if !gotSender.Equal(sender) || !gotReceiver.Equal(receiver) {
		t.Fatalf("addr mismatch: %v -> %v", gotSender, gotReceiver)
	}
	if fid != 0x01020304 || idx != 3 || cnt != 7 || mode != 1 {
		t.Fatalf("header mismatch: fid=%x idx=%d cnt=%d mode=%d", fid, idx, cnt, mode)
	}
	if !bytes.Equal(gotChunk, chunk) {
		t.Fatalf("chunk mismatch: %q", gotChunk)
	}

	// 分片序号越界应判假。
	bad := packScreen(sender, receiver, 1, 7, 7, 0, chunk)
	if _, _, _, _, _, _, _, ok := parseScreen(bad); ok {
		t.Fatal("out-of-range fragment accepted")
	}
	// 截断帧应判假。
	if _, _, _, _, _, _, _, ok := parseScreen(packed[:10]); ok {
		t.Fatal("truncated frame accepted")
	}
}
