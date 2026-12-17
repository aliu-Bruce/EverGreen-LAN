package chat

import (
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"

	"eglan/internal/stream"
)

func testManager(isHost bool, emit func(Event)) *Manager {
	return &Manager{
		self:      net.ParseIP("10.66.7.1"),
		isHost:    isHost,
		peers:     map[string]stream.Stream{},
		peerNames: map[string]string{},
		recent:    map[string]recentMsg{},
		emit:      emit,
	}
}

// 主机撤回校验:只有账本里有时限内、同发送方的消息才放行。
func TestHostRecallValidation(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		from string
		at   time.Time
		want bool // 是否应发出 recall 事件
	}{
		{"本人时限内", "10.66.7.2", now, true},
		{"他人冒充", "10.66.7.3", now, false},
		{"超时", "10.66.7.2", now.Add(-3 * time.Minute), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []Event
			m := testManager(true, func(e Event) { got = append(got, e) })
			m.recent["m1"] = recentMsg{from: "10.66.7.2", at: tc.at}
			line, _ := json.Marshal(map[string]any{
				"t": "recall", "id": "m1", "from": tc.from, "to": "",
			})
			m.handleLine(tc.from, line)
			any := false
			for _, e := range got {
				if e.Kind == "recall" {
					any = true
				}
			}
			if any != tc.want {
				t.Fatalf("recall emitted=%v want %v (events=%v)", any, tc.want, got)
			}
		})
	}
}

// 主机对不存在账本条目的撤回一律拒绝(防改客户端撤他人/任意 ID)。
func TestHostRecallUnknownID(t *testing.T) {
	var got []Event
	m := testManager(true, func(e Event) { got = append(got, e) })
	line, _ := json.Marshal(map[string]any{"t": "recall", "id": "nope", "from": "10.66.7.2", "to": ""})
	m.handleLine("10.66.7.2", line)
	if len(got) != 0 {
		t.Fatalf("unknown recall emitted events: %v", got)
	}
}

// 接收端消息校验:超长文本丢弃,未来时间戳被修正为本机时刻附近。
func TestReceiveMsgValidation(t *testing.T) {
	var got []Event
	m := testManager(true, func(e Event) { got = append(got, e) })

	long := strings.Repeat("x", maxTextBytes+1)
	line, _ := json.Marshal(map[string]any{
		"t": "msg", "id": "a", "from": "10.66.7.2", "name": "n", "to": "10.66.7.1",
		"text": long, "ts": time.Now().UnixMilli(),
	})
	m.handleLine("10.66.7.2", line)
	if len(got) != 0 {
		t.Fatalf("oversized text not dropped: %d events", len(got))
	}

	future := time.Now().Add(24 * time.Hour).UnixMilli()
	line, _ = json.Marshal(map[string]any{
		"t": "msg", "id": "b", "from": "10.66.7.2", "name": "n", "to": "10.66.7.1",
		"text": "hi", "ts": future,
	})
	m.handleLine("10.66.7.2", line)
	if len(got) != 1 {
		t.Fatalf("valid msg not emitted: %d events", len(got))
	}
	if delta := time.Now().UnixMilli() - got[0].Msg.TS; delta < 0 || delta > 5000 {
		t.Fatalf("future ts not clamped: ts=%d delta=%d", got[0].Msg.TS, delta)
	}
}

// 主机不采信成员发来的名册(只有主机推送的名册算数)。
func TestHostIgnoresGuestRoster(t *testing.T) {
	var got []Event
	m := testManager(true, func(e Event) { got = append(got, e) })
	line, _ := json.Marshal(map[string]any{
		"t": "roster", "members": []map[string]any{{"ip": "10.66.7.9", "name": "fake"}},
	})
	m.handleLine("10.66.7.2", line)
	if len(got) != 0 {
		t.Fatalf("guest roster not ignored: %v", got)
	}
}
