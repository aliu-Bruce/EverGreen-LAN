package mesh

import (
	"bytes"
	"net"
	"testing"
	"time"

	"eglan/internal/crypto"
)

// 成员间直连端到端(回环):主机撮合 → 双向探测通 → 数据直发互达,且经主机的路径不变。
func TestDirectGuestToGuest(t *testing.T) {
	psk := []byte("TESTCODE1")
	hostID, err := crypto.NewIdentity()
	if err != nil {
		t.Fatal(err)
	}
	pc, err := Bind(0)
	if err != nil {
		t.Fatal(err)
	}
	port := pc.LocalAddr().(*net.UDPAddr).Port
	host, err := NewHostOn(pc, psk, hostID, "host", "10.66.7.1/24")
	if err != nil {
		t.Fatal(err)
	}
	host.Start()
	defer host.Close()

	addr := net.JoinHostPort("127.0.0.1", itoaTest(port))
	id1, _ := crypto.NewIdentity()
	g1, err := DialGuest(addr, psk, id1, "alice", 10*time.Second)
	if err != nil {
		t.Fatalf("g1 dial: %v", err)
	}
	defer g1.Close()
	id2, _ := crypto.NewIdentity()
	g2, err := DialGuest(addr, psk, id2, "bob", 10*time.Second)
	if err != nil {
		t.Fatalf("g2 dial: %v", err)
	}
	defer g2.Close()

	ip1 := g1.SelfNet().IP
	ip2 := g2.SelfNet().IP

	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if g1.HasDirect(ip2.String()) && g2.HasDirect(ip1.String()) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !g1.HasDirect(ip2.String()) || !g2.HasDirect(ip1.String()) {
		t.Fatalf("direct not established: g1->g2=%v g2->g1=%v hostPair=%v",
			g1.HasDirect(ip2.String()), g2.HasDirect(ip1.String()), host.IsDirectPair(ip1.String(), ip2.String()))
	}
	if !host.IsDirectPair(ip1.String(), ip2.String()) {
		t.Fatal("host did not activate direct pair")
	}

	// 直发一包到对方隧道地址,对方应从 Recv 拿到。
	pkt := make([]byte, 20+12)
	pkt[0] = 0x45
	copy(pkt[12:16], ip1.To4())
	copy(pkt[16:20], ip2.To4())
	copy(pkt[20:], "hello-direct")
	if err := g1.Send(pkt); err != nil {
		t.Fatalf("g1 send: %v", err)
	}
	type res struct {
		pkt []byte
		err error
	}
	ch := make(chan res, 1)
	go func() {
		p, e := g2.Recv()
		ch <- res{p, e}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			t.Fatalf("g2 recv: %v", r.err)
		}
		if !bytes.Equal(r.pkt, pkt) {
			t.Fatalf("direct pkt mismatch: %v", r.pkt)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("direct packet not delivered in 5s")
	}

	// 语音直发:对方 sink 应收到,且主机 sink 不应收到(已绕开中继)。
	type voiceHit struct {
		from string
		seq  uint16
	}
	vch := make(chan voiceHit, 4)
	g2.SetVoiceSink(func(fromIP string, seq uint16, audio []byte) {
		vch <- voiceHit{fromIP, seq}
	})
	hostVoice := make(chan struct{}, 4)
	host.SetVoiceSink(func(fromIP string, seq uint16, audio []byte) {
		hostVoice <- struct{}{}
	})
	if err := g1.SendVoiceTo(ip2.String(), 7, []byte{1, 2, 3}); err != nil {
		t.Fatalf("g1 SendVoiceTo: %v", err)
	}
	select {
	case hit := <-vch:
		if hit.from != ip1.String() || hit.seq != 7 {
			t.Fatalf("voice hit mismatch: %+v", hit)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("direct voice not delivered in 5s")
	}
	select {
	case <-hostVoice:
		t.Fatal("host unexpectedly received direct voice frame")
	case <-time.After(300 * time.Millisecond):
	}

	// 发往主机的普通单播仍经主机到达本机协议栈队列。
	pkt2 := make([]byte, 20+5)
	pkt2[0] = 0x45
	copy(pkt2[12:16], ip1.To4())
	copy(pkt2[16:20], net.ParseIP("10.66.7.1").To4())
	copy(pkt2[20:], "relay")
	if err := g1.Send(pkt2); err != nil {
		t.Fatalf("g1 send to host: %v", err)
	}
	select {
	case got := <-host.LocalOut():
		if !bytes.Equal(got, pkt2) {
			t.Fatalf("host local pkt mismatch: %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("relayed packet to host not delivered in 5s")
	}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var b [12]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
