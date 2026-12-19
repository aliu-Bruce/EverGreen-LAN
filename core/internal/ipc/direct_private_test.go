package ipc

import (
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 双成员私聊/文件端到端:成员↔成员私聊文字与文件都应送达(有直连走直连,无则回退中继)。
func TestDirectPrivateChatAndFile(t *testing.T) {
	useFakeCapabilities(t)
	host := newHarness(t)
	g1 := newHarness(t)
	g2 := newHarness(t)
	port := freeUDPPort(t)
	const code = "eglan2222"

	if got := host.request(t, "start-host", map[string]any{
		"code": code, "name": "房主", "listen": port,
	}); got["state"] != "hosting" {
		t.Fatalf("开房失败: %v", got)
	}
	joinOne := func(g *harness, name string) string {
		id := "j-" + name
		b, _ := json.Marshal(map[string]any{
			"op": "join", "id": id, "code": code,
			"peer": net.JoinHostPort("127.0.0.1", itoa(port)), "name": name,
		})
		if _, err := g.in.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
		g.wait(t, func(m map[string]any) bool { return m["id"] == id && m["type"] == "ok" })
		up := g.event(t, "room-up", id)
		return strings.Split(str(up, "self"), "/")[0]
	}
	ip1 := joinOne(g1, "甲")
	ip2 := joinOne(g2, "乙")
	if ip1 == "" || ip2 == "" || ip1 == ip2 {
		t.Fatalf("tunnel ips: %q %q", ip1, ip2)
	}
	// 等直连在回环上建起来(主机撮合后双向探测,通常几百毫秒)。
	time.Sleep(1200 * time.Millisecond)

	// 同步聊天流:群聊互通一次,确认两边流都活着。
	if got := g2.request(t, "chat-send", map[string]any{"to": "", "text": "sync"}); got["type"] != "ok" {
		t.Fatalf("sync chat-send: %v", got)
	}
	g1.wait(t, func(m map[string]any) bool {
		return m["type"] == "event" && m["name"] == "chat-msg" && m["text"] == "sync"
	})

	// 成员→成员私聊文字。
	if got := g2.request(t, "chat-send", map[string]any{"to": ip1, "text": "secret-direct"}); got["type"] != "ok" {
		t.Fatalf("dm chat-send: %v", got)
	}
	dm := g1.wait(t, func(m map[string]any) bool {
		return m["type"] == "event" && m["name"] == "chat-msg" && m["text"] == "secret-direct"
	})
	if dm["from"] != ip2 || dm["to"] != ip1 {
		t.Fatalf("dm envelope wrong: %v", dm)
	}

	// 成员→成员发文件(修门禁前会被核心直接拒绝)。
	src := filepath.Join(t.TempDir(), "hello.txt")
	content := []byte("direct file payload 0123456789")
	if err := os.WriteFile(src, content, 0o644); err != nil {
		t.Fatal(err)
	}
	ack := g2.request(t, "send-file", map[string]any{"to": ip1, "path": src})
	if ack["type"] != "ok" {
		t.Fatalf("send-file to member: %v", ack)
	}
	tid := str(ack, "transfer")
	if tid == "" {
		t.Fatalf("no transfer id: %v", ack)
	}
	offer := g1.wait(t, func(m map[string]any) bool {
		return m["type"] == "event" && m["name"] == "file-offer" && m["transfer"] == tid
	})
	if str(offer, "file") == "" {
		t.Fatalf("offer missing file name: %v", offer)
	}
	dest := filepath.Join(t.TempDir(), "recv.txt")
	if got := g1.request(t, "accept-file", map[string]any{"transfer": tid, "path": dest}); got["type"] != "ok" {
		t.Fatalf("accept-file: %v", got)
	}
	done := g1.wait(t, func(m map[string]any) bool {
		return m["type"] == "event" && m["name"] == "file-done" && m["transfer"] == tid
	})
	if done["ok"] != true {
		t.Fatalf("file-done not ok: %v", done)
	}
	got, err := os.ReadFile(dest)
	if err != nil {
		t.Fatalf("read received file: %v", err)
	}
	if string(got) != string(content) {
		t.Fatalf("file content mismatch: %q", got)
	}

	for _, h := range []*harness{g2, g1, host} {
		if s := h.request(t, "stop", nil); s["state"] != "idle" {
			t.Fatalf("stop失败: %v", s)
		}
	}
}
