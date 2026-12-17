// Package chat 在房间可靠流上实现群聊、私聊与通话信令。
//
// 每位成员与主机之间一条持久流:成员只连主机,主机按信封里的目标地址转发。
// 群聊(to 为空)广播给其余所有人;私聊与通话信令按目标成员 IP 定向投递。
// 信封为逐行 JSON:
//
//	{"t":"chat"}                                              建流握手(拨号方先发)
//	{"t":"msg","id":"…","from":"10.66.7.2","name":"…","to":"","text":"…","ts":…}
//	{"t":"call","action":"invite","from":"…","name":"…","to":"…"}
//
// 主机转发时以流的对端成员为准重写发送方地址,不信发送方自报。
package chat

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"

	"eglan/internal/stream"
)

const (
	// maxTextBytes 单条消息上限(字节),按 UTF-8 计。
	maxTextBytes = 4000
	// maxLineBytes 协议行上限,防止对端发超长行耗尽内存。
	maxLineBytes = 64 * 1024
)

// Message 是一条聊天消息的对外快照。
type Message struct {
	ID       string
	FromIP   string
	FromName string
	ToIP     string // 空 = 群聊(广播)
	Text     string
	TS       int64 // Unix 毫秒
}

// CallSignal 是一条通话信令的对外快照。
type CallSignal struct {
	Action   string // invite / accept / reject / busy / hangup
	FromIP   string
	FromName string
	ToIP     string
}

// RosterMember 是名册里的一员(主机推送给成员的全员名单)。
type RosterMember struct {
	IP    string
	Name  string
	Muted bool
}

// Event 是聊天管理器的输出事件,Kind 为 msg / call / roster / recall。
type Event struct {
	Kind         string
	Msg          Message
	Call         CallSignal
	Roster       []RosterMember
	RecallID     string
	RecallFromIP string
	RecallToIP   string
}

// Manager 管理本端与各成员的聊天流;一个房间一个。
type Manager struct {
	self   net.IP
	hubIP  string // 成员侧的主机隧道地址;主机侧为空
	isHost bool
	flow   *stream.Session
	nameFn func() string
	emit   func(Event)

	mu        sync.Mutex
	peers     map[string]stream.Stream
	peerNames map[string]string    // 成员 IP → 显示名(从握手与消息信封学习)
	filter    func(ip string) bool // 非 nil 时丢弃被过滤成员发来的消息/信令(禁言)
	writeMu   sync.Mutex           // 串行化各流的整行写入,防多协程交错

	done      chan struct{}
	closeOnce sync.Once
}

// New 构造聊天管理器;emit 不能为 nil。hubIP 仅成员侧需要(主机隧道地址)。
func New(self net.IP, hubIP string, isHost bool, flow *stream.Session, nameFn func() string, emit func(Event)) *Manager {
	return &Manager{
		self: self, hubIP: hubIP, isHost: isHost, flow: flow,
		nameFn: nameFn, emit: emit,
		peers:     map[string]stream.Stream{},
		peerNames: map[string]string{},
		done:      make(chan struct{}),
	}
}

// HandleAccepted 注册一条已读出握手行的来流(供桥的分流器转交),并启动读循环。
// 主机侧在新成员连入后把全员名册发给它,并广播给其余成员。
func (m *Manager) HandleAccepted(st stream.Stream, br *bufio.Reader, helloLine []byte) {
	var hello wireHello
	_ = json.Unmarshal(helloLine, &hello)
	if hello.Name != "" {
		m.noteName(st.Peer(), hello.Name)
	}
	if !m.register(st) {
		_ = st.Close()
		return
	}
	go m.readLoop(st, br)
	if m.isHost {
		m.sendRosterTo(st)
		m.broadcastRoster(st.Peer())
	}
}

func (m *Manager) noteName(ip, name string) {
	if ip == "" || name == "" {
		return
	}
	m.mu.Lock()
	if m.peerNames == nil {
		m.peerNames = map[string]string{}
	}
	m.peerNames[ip] = name
	m.mu.Unlock()
}

// rosterMembers 拼出名册:主机自己 + 已连入流的全部成员,按 IP 排序。
func (m *Manager) rosterMembers() []RosterMember {
	out := []RosterMember{{IP: m.self.String(), Name: m.nameFn()}}
	m.mu.Lock()
	ips := make([]string, 0, len(m.peers))
	names := make(map[string]string, len(m.peers))
	for ip := range m.peers {
		ips = append(ips, ip)
		names[ip] = m.peerNames[ip]
	}
	m.mu.Unlock()
	for _, ip := range ips {
		out = append(out, RosterMember{IP: ip, Name: names[ip], Muted: m.filtered(ip)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].IP < out[j].IP })
	return out
}

func (m *Manager) sendRosterTo(st stream.Stream) {
	members := make([]wireRosterMember, 0)
	for _, r := range m.rosterMembers() {
		members = append(members, wireRosterMember{IP: r.IP, Name: r.Name, Muted: r.Muted})
	}
	_ = m.writeLine(st, wireRoster{T: "roster", Members: members})
}

func (m *Manager) broadcastRoster(exceptIP string) {
	if !m.isHost {
		return
	}
	m.mu.Lock()
	targets := make([]stream.Stream, 0, len(m.peers))
	for ip, st := range m.peers {
		if ip != exceptIP {
			targets = append(targets, st)
		}
	}
	m.mu.Unlock()
	for _, st := range targets {
		m.sendRosterTo(st)
	}
}

// SetFilter 设置成员过滤器(禁言名单):被过滤成员的消息与信令在主机侧直接丢弃。
func (m *Manager) SetFilter(fn func(ip string) bool) {
	m.mu.Lock()
	m.filter = fn
	m.mu.Unlock()
}

func (m *Manager) filtered(ip string) bool {
	m.mu.Lock()
	fn := m.filter
	m.mu.Unlock()
	return fn != nil && fn(ip)
}

// ClosePeer 关闭与指定成员的流(踢人时用;读循环退出后名册自动广播更新)。
func (m *Manager) ClosePeer(ip string) {
	if st, ok := m.peerStream(ip); ok {
		_ = st.Close()
	}
}

// BroadcastRoster 把当前名册推给全部已连成员(禁言状态变化后刷新成员侧显示)。
func (m *Manager) BroadcastRoster() {
	m.broadcastRoster("")
}

// ConnectHub 成员入房后主动连上主机,主机之后才能把消息与呼叫送达本端。
func (m *Manager) ConnectHub() error {
	if m.isHost || m.hubIP == "" {
		return nil
	}
	_, err := m.ensurePeer(m.hubIP)
	return err
}

func (m *Manager) register(st stream.Stream) bool {
	ip := st.Peer()
	if ip == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, dup := m.peers[ip]; dup {
		return false
	}
	m.peers[ip] = st
	return true
}

func (m *Manager) deregister(st stream.Stream) bool {
	ip := st.Peer()
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.peers[ip]; ok && cur == st {
		delete(m.peers, ip)
		delete(m.peerNames, ip)
		return true
	}
	return false
}

func (m *Manager) peerStream(ip string) (stream.Stream, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	st, ok := m.peers[ip]
	return st, ok
}

// ensurePeer 取得(或拨号建立)到成员 ip 的流。
func (m *Manager) ensurePeer(ip string) (stream.Stream, error) {
	if st, ok := m.peerStream(ip); ok {
		return st, nil
	}
	addr := net.ParseIP(ip).To4()
	if addr == nil {
		return nil, fmt.Errorf("chat: 成员地址无效 %q", ip)
	}
	st, err := m.flow.Dial(addr)
	if err != nil {
		return nil, err
	}
	if err := m.writeLine(st, wireHello{T: "chat", From: m.self.String(), Name: m.nameFn()}); err != nil {
		_ = st.Close()
		return nil, err
	}
	if m.register(st) {
		go m.readLoop(st, bufio.NewReaderSize(st, 4096))
		return st, nil
	}
	// 并发下已有一条在用:关掉新建的,用既有的。
	_ = st.Close()
	if existing, ok := m.peerStream(ip); ok {
		return existing, nil
	}
	return nil, errors.New("chat: 建流冲突")
}

func (m *Manager) writeLine(st stream.Stream, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	m.writeMu.Lock()
	defer m.writeMu.Unlock()
	_, err = st.Write(b)
	return err
}

// route 把信封送达目标:主机直发目标成员(或广播其余全部),成员一律先发主机。
func (m *Manager) route(toIP string, envelope any, exceptIP string) error {
	if !m.isHost {
		st, err := m.ensurePeer(m.hubIP)
		if err != nil {
			return err
		}
		return m.writeLine(st, envelope)
	}
	if toIP == "" {
		m.mu.Lock()
		targets := make([]stream.Stream, 0, len(m.peers))
		for ip, st := range m.peers {
			if ip != exceptIP {
				targets = append(targets, st)
			}
		}
		m.mu.Unlock()
		var firstErr error
		for _, st := range targets {
			if err := m.writeLine(st, envelope); err != nil && firstErr == nil {
				firstErr = err
			}
		}
		return firstErr
	}
	st, err := m.ensurePeer(toIP)
	if err != nil {
		return err
	}
	return m.writeLine(st, envelope)
}

// SendMessage 发送一条聊天消息(toIP 为空 = 群聊);返回消息快照供本端界面回显。
func (m *Manager) SendMessage(toIP, text string) (Message, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return Message{}, errors.New("chat: 消息为空")
	}
	if len(text) > maxTextBytes {
		return Message{}, errors.New("chat: 消息过长")
	}
	msg := Message{
		ID:       newID(),
		FromIP:   m.self.String(),
		FromName: m.nameFn(),
		ToIP:     toIP,
		Text:     text,
		TS:       time.Now().UnixMilli(),
	}
	env := wireMsg{T: "msg", ID: msg.ID, From: msg.FromIP, Name: msg.FromName, To: msg.ToIP, Text: msg.Text, TS: msg.TS}
	if err := m.route(toIP, env, m.self.String()); err != nil {
		return Message{}, fmt.Errorf("chat: 发送失败: %w", err)
	}
	return msg, nil
}

// SendCall 发出一条通话信令给指定成员。
func (m *Manager) SendCall(toIP, action string) error {
	env := wireCall{T: "call", Action: action, From: m.self.String(), Name: m.nameFn(), To: toIP}
	return m.route(toIP, env, m.self.String())
}

// SendRecall 请求撤回一条自己发送的消息(按原消息的投递范围转发)。
func (m *Manager) SendRecall(toIP, id string) error {
	env := wireRecall{T: "recall", ID: id, From: m.self.String(), To: toIP}
	return m.route(toIP, env, m.self.String())
}

// Close 关闭全部聊天流;幂等。
func (m *Manager) Close() {
	m.closeOnce.Do(func() {
		close(m.done)
		m.mu.Lock()
		list := make([]stream.Stream, 0, len(m.peers))
		for _, st := range m.peers {
			list = append(list, st)
		}
		m.peers = map[string]stream.Stream{}
		m.mu.Unlock()
		for _, st := range list {
			_ = st.Close()
		}
	})
}

func (m *Manager) readLoop(st stream.Stream, br *bufio.Reader) {
	defer func() {
		removed := m.deregister(st)
		_ = st.Close()
		if removed && m.isHost {
			m.broadcastRoster("")
		}
	}()
	for {
		line, err := readLine(br)
		if err != nil {
			return
		}
		m.handleLine(st.Peer(), line)
	}
}

func (m *Manager) handleLine(peerIP string, line []byte) {
	var head struct {
		T string `json:"t"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return
	}
	switch head.T {
	case "msg":
		if m.isHost && m.filtered(peerIP) {
			return // 禁言成员的消息不转发、不上屏
		}
		var w wireMsg
		if err := json.Unmarshal(line, &w); err != nil {
			return
		}
		msg := Message{ID: w.ID, FromIP: w.From, FromName: w.Name, ToIP: w.To, Text: w.Text, TS: w.TS}
		m.noteName(peerIP, w.Name)
		if m.isHost {
			// 重写发送方为流对端成员,转发副本用同一信封(改写 from)。
			w.From = peerIP
			msg.FromIP = peerIP
			switch {
			case w.To == "":
				_ = m.route("", w, peerIP)
			case w.To != m.self.String():
				_ = m.route(w.To, w, peerIP)
			}
		}
		m.emit(Event{Kind: "msg", Msg: msg})
	case "call":
		if m.isHost && m.filtered(peerIP) {
			return // 禁言成员的呼叫信令同样丢弃
		}
		var w wireCall
		if err := json.Unmarshal(line, &w); err != nil {
			return
		}
		sig := CallSignal{Action: w.Action, FromIP: w.From, FromName: w.Name, ToIP: w.To}
		m.noteName(peerIP, w.Name)
		if m.isHost {
			w.From = peerIP
			sig.FromIP = peerIP
			switch {
			case w.To == "":
				_ = m.route("", w, peerIP) // 频道进出等广播信令发给其余全部
			case w.To != m.self.String():
				_ = m.route(w.To, w, peerIP)
			}
		}
		m.emit(Event{Kind: "call", Call: sig})
	case "recall":
		if m.isHost && m.filtered(peerIP) {
			return
		}
		var w wireRecall
		if err := json.Unmarshal(line, &w); err != nil {
			return
		}
		if m.isHost {
			w.From = peerIP // 转发副本以流对端为准
			switch {
			case w.To == "":
				_ = m.route("", w, peerIP)
			case w.To != m.self.String():
				_ = m.route(w.To, w, peerIP)
			}
		}
		m.emit(Event{Kind: "recall", RecallID: w.ID, RecallFromIP: w.From, RecallToIP: w.To})
	case "roster":
		var w wireRoster
		if err := json.Unmarshal(line, &w); err != nil {
			return
		}
		members := make([]RosterMember, 0, len(w.Members))
		for _, r := range w.Members {
			members = append(members, RosterMember{IP: r.IP, Name: r.Name, Muted: r.Muted})
			m.noteName(r.IP, r.Name)
		}
		m.emit(Event{Kind: "roster", Roster: members})
	}
}

type wireHello struct {
	T    string `json:"t"`
	From string `json:"from"`
	Name string `json:"name"`
}

type wireRosterMember struct {
	IP    string `json:"ip"`
	Name  string `json:"name"`
	Muted bool   `json:"muted"`
}

type wireRoster struct {
	T       string             `json:"t"`
	Members []wireRosterMember `json:"members"`
}

type wireMsg struct {
	T    string `json:"t"`
	ID   string `json:"id"`
	From string `json:"from"`
	Name string `json:"name"`
	To   string `json:"to"`
	Text string `json:"text"`
	TS   int64  `json:"ts"`
}

type wireCall struct {
	T      string `json:"t"`
	Action string `json:"action"`
	From   string `json:"from"`
	Name   string `json:"name"`
	To     string `json:"to"`
}

type wireRecall struct {
	T    string `json:"t"`
	ID   string `json:"id"`
	From string `json:"from"`
	To   string `json:"to"`
}

func newID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%d", time.Now().UnixNano())
}

func readLine(br *bufio.Reader) ([]byte, error) {
	var b []byte
	for {
		c, err := br.ReadByte()
		if err != nil {
			return nil, err
		}
		if c == '\n' {
			if len(b) > 0 && b[len(b)-1] == '\r' {
				b = b[:len(b)-1]
			}
			return b, nil
		}
		if len(b) >= maxLineBytes {
			return nil, errors.New("chat: 协议行过长")
		}
		b = append(b, c)
	}
}
