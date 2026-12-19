package ipc

import (
	"encoding/json"
	"net"
	"testing"
)

// 屏幕查看端到端:成员邀请 → 房主同意 → 帧到达观看端(或平台不支持时明确收尾)。
// 两侧都用假网卡的完整房间,不碰真实屏幕外的系统状态;采集本身在 Windows 上真跑。
func TestScreenShareLifecycle(t *testing.T) {
	useFakeCapabilities(t)
	host := newHarness(t)
	guest := newHarness(t)
	port := freeUDPPort(t)
	const code = "eglan9999"

	if got := host.request(t, "start-host", map[string]any{
		"code": code, "name": "房主", "listen": port,
	}); got["state"] != "hosting" {
		t.Fatalf("开房失败: %v", got)
	}

	joinID := "sj1"
	b, _ := json.Marshal(map[string]any{
		"op": "join", "id": joinID, "code": code,
		"peer": net.JoinHostPort("127.0.0.1", itoa(port)), "name": "访客",
	})
	if _, err := guest.in.Write(append(b, '\n')); err != nil {
		t.Fatal(err)
	}
	guest.wait(t, func(m map[string]any) bool { return m["id"] == joinID && m["type"] == "ok" })
	guest.event(t, "room-up", joinID)

	// 成员向主机(10.66.7.1)发起屏幕查看邀请。
	if got := guest.request(t, "screen-invite", map[string]any{"peer": "10.66.7.1"}); got["type"] != "ok" {
		t.Fatalf("screen-invite 应答不符: %v", got)
	}
	incoming := host.event(t, "screen-state", "")
	if incoming["state"] != "incoming" {
		t.Fatalf("主机未收到 incoming: %v", incoming)
	}

	// 房主同意。
	if got := host.request(t, "screen-respond", map[string]any{"accept": true}); got["type"] != "ok" {
		t.Fatalf("screen-respond 应答不符: %v", got)
	}

	// 观看端应等到第一帧(Widnows 真采集)或明确的失败收尾(不支持采集的平台)。
	first := host.wait(t, func(m map[string]any) bool {
		if m["type"] != "event" {
			return false
		}
		if m["name"] == "screen-frame" {
			return true
		}
		return m["name"] == "screen-state" && m["state"] == "ended"
	})
	if first["name"] == "screen-frame" {
		if str(first, "data") == "" {
			t.Fatalf("screen-frame 缺 data: %v", first)
		}
		// 分享端主动停:观看端应收到 ended(remote)。
		if got := guest.request(t, "screen-stop", nil); got["type"] != "ok" {
			t.Fatalf("screen-stop 应答不符(get): %v", got)
		}
		ended := host.wait(t, func(m map[string]any) bool {
			return m["type"] == "event" && m["name"] == "screen-state" && m["state"] == "ended"
		})
		if ended["reason"] != "remote" {
			t.Fatalf("远端停止原因应为 remote: %v", ended)
		}
	} else {
		t.Logf("screen capture unsupported here, ended as expected: %v", first)
	}

	if s := guest.request(t, "stop", nil); s["state"] != "idle" {
		t.Fatalf("成员 stop 失败: %v", s)
	}
	if s := host.request(t, "stop", nil); s["state"] != "idle" {
		t.Fatalf("主机 stop 失败: %v", s)
	}
}
