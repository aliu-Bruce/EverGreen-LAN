// Package ipc 是界面与核心之间的通道:界面以子进程拉起 egland -ipc,
// 通过 stdin/stdout 一行一个 JSON 通信(行协议,UTF-8)。
// 需要管理员权限时,旧核心用 runas 拉起新的核心,新核心经
// -ipc-connect 连回界面提供的本机回环端口;界面本身始终保持普通权限。
//
// 协议约定:
//
//	请求  {"op":"start-host", "code":"…", "name":"…"}   开房间;code 留空自动生成
//	      {"op":"join", "code":"…", "peer":"host:port"} 入房;先回执 joining,完成后发 room-up 事件
//	      {"op":"stop"} {"op":"status"} {"op":"members"}
//	      {"op":"stun","server":"stun.example:3478"} 从房间套接字探测公网映射
//	      {"op":"test-stun","server":"stun.example:3478"} 用独立套接字试连,不进入房间
//	      {"op":"env"} {"op":"elevate-core","addr":"127.0.0.1:port","token":"…"}
//	      {"op":"send-file","to":"10.66.7.2","path":"…"} 向成员发文件
//	      {"op":"ping","peer":"10.66.7.2"} 测与成员往返时延(peer 空 = 主机)
//	      {"op":"chat-send","to":"…","text":"…"} 发聊天(to 空 = 群聊)
//	      {"op":"call-invite","peer":"…"} / {"op":"call-respond","accept":true}
//	      {"op":"call-hangup"} / {"op":"call-mute","muted":true}
//	      {"op":"accept-file","transfer":"t1","path":"…"} 接受并指定保存路径
//	      {"op":"reject-file","transfer":"t1","reason":"…"} 拒绝接收
//	      {"op":"pick-file","title":"…"} / {"op":"pick-save","title":"…","name":"…"}
//	应答  {"type":"ok", …} / {"type":"err","message":"…"}
//	      {"type":"env","admin":false,"canElevate":true}
//	      {"type":"ok","path":"…"} 文件对话框结果;取消时带 "cancel":true
//	事件  {"type":"event","name":"room-up|room-down", …}
//	      {"type":"event","name":"discovered","rooms":[{"name","code","peer","members"}]}
//	      {"type":"event","name":"file-offer","transfer":"t1","peer":"…","file":"…","size":123}
//	      {"type":"event","name":"file-progress","transfer":"t1","done":456,…}
//	      {"type":"event","name":"file-done","transfer":"t1","ok":true,"path":"…",…}
//	名册  {"type":"members","list":[{"name":"…","ip":"…","pub":"…"}]}
//
// 回环通道的第一行固定为 {"type":"auth","token":"…"},由界面核对令牌,
// 防止本机其它进程抢先接管这条连接。
//
// 空闲时核心监听局域网发现端口,把同网段的房间推给界面;开房后改播报,
// 离房后恢复监听。发现只负责列出房间,加入仍走 join。
//
// 每条请求可带 "id":核心在应答与该请求引发的错误、room-up 里原样带回,
// 供界面把异步结果与请求关联;不带 id 则应答也不含 id。
//
// 一次一个房间:同进程串行承载 host 或 client 之一;
// 界面关闭管道或回环连接即视为退出指令,核心打扫干净(关网卡、关监听)再走。
package ipc

import (
	"bufio"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"eglan/internal/chat"
	"eglan/internal/crypto"
	"eglan/internal/disc"
	"eglan/internal/elevate"
	"eglan/internal/filedialog"
	"eglan/internal/firewall"
	"eglan/internal/mesh"
	"eglan/internal/music"
	"eglan/internal/room"
	"eglan/internal/screencap"
	"eglan/internal/stream"
	"eglan/internal/stun"
	"eglan/internal/transfer"
	"eglan/internal/tun"
	"eglan/internal/voice"
)

// DefaultName 给未指定名字的成员起默认名:Player-系统用户名。
func DefaultName() string {
	base := "anon"
	if u, err := user.Current(); err == nil && u.Username != "" {
		base = u.Username
	}
	var b strings.Builder
	// 只保留安全字符:名字只进房间名册,不当任何控制面输入
	for _, r := range base {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
			r == '_' || r == '.' || r == '-' {
			b.WriteRune(r)
		}
	}
	clean := b.String()
	if len(clean) > 17 { // 总长上限 24:Player- 前缀 + 17 字符
		clean = clean[:17]
	}
	return "Player-" + clean
}

// request 是界面发来的一条请求;缺省字段由核心补齐。
// ID 由界面侧生成,核心原样带回,用于异步应答的关联。
type request struct {
	Op       string   `json:"op"`
	ID       string   `json:"id"`
	Code     string   `json:"code"`
	Name     string   `json:"name"`
	Peer     string   `json:"peer"`
	Listen   int      `json:"listen"`
	Adapter  string   `json:"adapter"`
	MTU      int      `json:"mtu"`
	CIDR     string   `json:"cidr"`
	Addr     string   `json:"addr"`
	Token    string   `json:"token"`
	Server   string   `json:"server"`
	To       string   `json:"to"`
	Path     string   `json:"path"`
	Transfer string   `json:"transfer"`
	Reason   string   `json:"reason"`
	Title    string   `json:"title"`
	Text     string   `json:"text"`
	Accept   bool     `json:"accept"`
	Muted    bool     `json:"muted"`
	Rotate   bool     `json:"rotate"`
	Enabled  bool     `json:"enabled"`
	Pub      string   `json:"pub"`
	MsgID    string   `json:"msgId"`
	Join     bool     `json:"join"`
	Peers    []string `json:"peers"`
	InDev    *int     `json:"inDev"`
	OutDev   *int     `json:"outDev"`
	Gate     *bool    `json:"gate"`
}

// 平台能力以函数变量注入:生产走真实实现,测试可换成不建网卡的假设备。
var (
	newTun        = tun.New
	openFirewall  = firewall.Open
	closeFirewall = firewall.Close
)

// Bridge 持有房间状态机与全部连接;方法并发安全。
type Bridge struct {
	in       io.Reader
	out      *json.Encoder
	wmu      sync.Mutex    // 输出串行化,一行一个 JSON
	quit     chan struct{} // 关闭后 Run 打扫并退出
	quitOnce sync.Once

	mu    sync.Mutex
	state string // idle / hosting / joining / joined
	code  string // 归一前原码
	self  string
	host  *mesh.Host
	guest *mesh.Guest
	xfer  *transfer.Manager
	chat  *chat.Manager
	dev   tun.Device
	disc  *disc.Listener  // 空闲时的发现监听
	discA *disc.Announcer // 开房时的信标播报

	roomName   string // 本机在房显示名,供聊天署名
	listenPort int    // 开房监听端口,换码后重启信标播报时复用

	muteMu sync.Mutex
	muted  map[string]bool // 房主禁言的成员隧道 IP(会话级,内存)

	tmpMu    sync.Mutex
	tmpFiles map[string]string // 文件夹打包的临时 zip:传输 ID → 路径,完成后回收

	voice *voice.Manager // 通话音频面(随房间启停由呼叫状态机驱动)

	// 屏幕查看(只读)会话状态,由 scrMu 守护。
	scrMu       sync.Mutex
	scrPhase    string // idle / outgoing / incoming / connecting / sharing / viewing
	scrPeerIP   string
	scrPeerName string
	scrStop     chan struct{} // 分享端采集循环停止信号
	// 观看端分片重组(scrMu 守护):未集齐的帧在新帧到达时直接丢弃。
	scrFragID   uint32
	scrFragCnt  int
	scrFrags    map[uint16][]byte
	scrDoneID   uint32
	scrFragMode byte
	scrEnc      *screencap.H264Encoder // 分享端硬件编码器(scrMu 守护引用)

	// 全局音乐(musMu 守护):聆听/广播状态与本地播放器、解码器。
	musMu       sync.Mutex
	musPhase    string // idle/requesting/requested/approved/broadcasting/listening
	musPeerIP   string
	musPeerName string
	musTitle    string
	musStop     chan struct{}
	musPlayer   *music.Player
	musDec      *music.Decoder
	musDecFail  bool
	musMuted    bool
	musLastSeq  uint32
	decMu       sync.Mutex
	scrDec      *screencap.H264Decoder
	decFailed   bool
	lastKF      time.Time // 上次向分享端请求关键帧的时刻(decMu 守护)

	// 语音发送路由快照:采集协程只读这里,避免与持 b.mu 的拆房路径互等。
	routeMu    sync.Mutex
	routeHost  *mesh.Host
	routeGuest *mesh.Guest
	routePeer  string // 主机侧通话对端 IP,供采集协程发送语音时读

	callMu       sync.Mutex
	callPhase    string // idle / outgoing / incoming / active
	callPeerIP   string
	callPeerName string
	callTimer    *time.Timer

	audioInID  int // 本机录音设备序号,-1 = 系统默认(界面点击呼叫时传入)
	audioOutID int

	vcMu            sync.Mutex
	voiceChannel    bool            // 本机是否在群语音频道内
	vcMembers       map[string]bool // 频道成员隧道 IP 集合(含本机)
	requireApproval bool            // 房主入房审批开关(由 b.mu 守护)
}

const bridgeVersion = "0.1.0-dev"

// Run 从 in 逐行读请求、向 out 写应答,直到输入关闭;
// 返回前打扫房间,保证不留虚拟网卡与监听。
func Run(in io.Reader, out io.Writer) error {
	b := &Bridge{in: in, state: "idle", quit: make(chan struct{}), audioInID: -1, audioOutID: -1, vcMembers: map[string]bool{}}
	b.voice = voice.New(b.sendVoiceFrame)
	enc := json.NewEncoder(out)
	enc.SetEscapeHTML(false)
	b.out = enc
	// 发现端口也要能收:规则一次装好,失败不阻断(可能未提权或已手工放行)
	go func() { _ = openFirewall(disc.Port) }()
	b.mu.Lock()
	b.startDiscoveryLocked()
	b.mu.Unlock()

	lines := make(chan string)
	scanDone := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(in)
		sc.Buffer(make([]byte, 0, 64*1024), 64*1024)
		for sc.Scan() {
			select {
			case lines <- sc.Text():
			case <-b.quit:
				return
			}
		}
		scanDone <- sc.Err()
	}()

	for {
		select {
		case line := <-lines:
			line = strings.TrimSpace(line)
			if line != "" {
				b.dispatchSafe(line)
			}
		case err := <-scanDone:
			b.shutdown()
			return err
		case <-b.quit:
			b.shutdown()
			return nil
		}
	}
}

// shutdown 统一打扫房间与发现监听。
func (b *Bridge) shutdown() {
	b.mu.Lock()
	b.teardownLocked()
	b.stopDiscoveryLocked()
	b.mu.Unlock()
	// 退出时一并回收发现端口的防火墙规则(主机监听端口在 teardown 里回收)。
	_ = closeFirewall(disc.Port)
}

// Connect 连接界面监听的本地端口,首行携带令牌,随后使用同一行协议。
// 只用于界面以管理员权限拉起核心的场景:界面保持普通权限,核心单独提权。
func Connect(addr, token string) error {
	if addr == "" || token == "" {
		return fmt.Errorf("缺少回调地址或令牌")
	}
	conn, err := net.DialTimeout("tcp", addr, 10*time.Second)
	if err != nil {
		return fmt.Errorf("连接界面失败: %w", err)
	}
	defer conn.Close()
	enc := json.NewEncoder(conn)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(map[string]string{"type": "auth", "token": token}); err != nil {
		return fmt.Errorf("向界面认证失败: %w", err)
	}
	return Run(conn, conn)
}

// dispatchSafe 是 dispatch 的兜底:单个请求处理慌了只回报该请求的错误,
// 不让核心进程整体陪葬(其余请求与房间状态保持)。
func (b *Bridge) dispatchSafe(line string) {
	defer func() {
		if r := recover(); r != nil {
			var req struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal([]byte(line), &req)
			if req.ID != "" {
				b.errID(req.ID, "内部错误: %v", r)
			}
		}
	}()
	b.dispatch(line)
}

// dispatch 解析并执行一条请求;协议错误即时回报,不中断会话。
func (b *Bridge) dispatch(line string) {
	var req request
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		b.errf("无法解析的请求: %v", err)
		return
	}
	switch req.Op {
	case "start-host":
		b.opStartHost(req)
	case "join":
		b.opJoin(req)
	case "stop":
		b.opStop(req)
	case "status":
		b.opStatus(req)
	case "members":
		b.opMembers(req)
	case "stun":
		b.opStun(req)
	case "test-stun":
		b.opTestStun(req)
	case "env":
		b.opEnv(req)
	case "elevate-core":
		b.opElevateCore(req)
	case "send-file":
		b.opSendFile(req)
	case "accept-file":
		b.opAcceptFile(req)
	case "reject-file":
		b.opRejectFile(req)
	case "pick-file":
		b.opPickFile(req)
	case "pick-save":
		b.opPickSave(req)
	case "pick-folder":
		b.opPickFolder(req)
	case "ping":
		go b.opPing(req)
	case "chat-send":
		b.opChatSend(req)
	case "call-invite":
		b.opCallInvite(req)
	case "call-respond":
		b.opCallRespond(req)
	case "call-hangup":
		b.opCallHangup(req)
	case "call-mute":
		b.opCallMute(req)
	case "call-gate":
		b.opCallGate(req)
	case "kick-member":
		b.opKickMember(req)
	case "mute-member":
		b.opMuteMember(req)
	case "set-require-approval":
		b.opSetRequireApproval(req)
	case "approvals":
		b.opApprovals(req)
	case "approve-join":
		b.opApproveJoin(req)
	case "chat-recall":
		b.opChatRecall(req)
	case "voice-channel":
		b.opVoiceChannel(req)
	case "voice-speaking":
		b.opVoiceSpeaking(req)
	case "screen-invite":
		b.opScreenInvite(req)
	case "screen-respond":
		b.opScreenRespond(req)
	case "screen-stop":
		b.opScreenStop(req)
	case "music-play":
		b.opMusicPlay(req)
	case "music-request":
		b.opMusicRequest(req)
	case "music-respond":
		b.opMusicRespond(req)
	case "music-stop":
		b.opMusicStop(req)
	case "music-mute":
		b.opMusicMute(req)
	case "audio-devices":
		b.opAudioDevices(req)
	case "diagnostics":
		go b.opDiagnostics(req)
	default:
		b.errID(req.ID, "未知操作 %q", req.Op)
	}
}

// send 串行化写出。
func (b *Bridge) send(fields map[string]any) {
	b.wmu.Lock()
	defer b.wmu.Unlock()
	_ = b.out.Encode(fields)
}

func (b *Bridge) errf(format string, args ...any) {
	b.send(map[string]any{"type": "err", "message": fmt.Sprintf(format, args...)})
}

// errID 带请求 id 的错误应答,供界面关联。
func (b *Bridge) errID(id, format string, args ...any) {
	fields := map[string]any{"type": "err", "message": fmt.Sprintf(format, args...)}
	if id != "" {
		fields["id"] = id
	}
	b.send(fields)
}

// startDiscoveryLocked 在空闲态监听局域网信标;已有监听或非空闲则不动。
// 发现是增强能力:端口被占用时静默降级,不影响房间功能。
func (b *Bridge) startDiscoveryLocked() {
	if b.state != "idle" || b.disc != nil {
		return
	}
	l, err := disc.Listen(disc.Port, b.discovered)
	if err != nil {
		return
	}
	b.disc = l
}

// stopDiscoveryLocked 停止发现监听;须持 b.mu。
func (b *Bridge) stopDiscoveryLocked() {
	if b.disc != nil {
		b.disc.Close()
		b.disc = nil
	}
}

// discovered 把最新房间快照推给界面;由监听协程调用。
func (b *Bridge) discovered(rooms []disc.Room) {
	if rooms == nil {
		rooms = []disc.Room{}
	}
	b.send(map[string]any{"type": "event", "name": "discovered", "rooms": rooms})
}

// opEnv 报告运行环境:是否已提权、能否一键提权。
func (b *Bridge) opEnv(req request) {
	b.send(map[string]any{
		"type":       "env",
		"id":         req.ID,
		"admin":      elevate.Admin(),
		"canElevate": elevate.Available(),
	})
}

// opElevateCore 用管理员权限拉起新的核心进程,并让它连回界面提供的本地端口。
// 旧核心只在新进程创建成功后退出;界面本身始终保持普通权限。
func (b *Bridge) opElevateCore(req request) {
	if !elevate.Available() {
		b.errID(req.ID, "当前平台暂不支持一键提权")
		return
	}
	if elevate.Admin() {
		b.send(map[string]any{"type": "ok", "id": req.ID, "admin": true, "relaunched": false})
		return
	}
	b.mu.Lock()
	idle := b.state == "idle"
	b.mu.Unlock()
	if !idle {
		b.errID(req.ID, "请先退出房间,再切换管理员核心")
		return
	}
	addr, err := net.ResolveTCPAddr("tcp", req.Addr)
	if err != nil || !addr.IP.IsLoopback() {
		b.errID(req.ID, "回调地址必须是本机回环地址")
		return
	}
	raw, err := hex.DecodeString(req.Token)
	if err != nil || len(raw) < 16 {
		b.errID(req.ID, "回调令牌无效")
		return
	}
	exe, err := os.Executable()
	if err != nil {
		b.errID(req.ID, "找不到核心程序: %v", err)
		return
	}
	args := []string{"-ipc-connect", req.Addr, "-ipc-token", req.Token}
	if err := elevate.RunAs(exe, args, true); err != nil {
		b.errID(req.ID, "%v", err)
		return
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "admin": false, "relaunched": true})
	b.requestQuit()
}

// requestQuit 让 Run 在处理完当前请求后打扫退出;重复调用安全。
func (b *Bridge) requestQuit() {
	b.quitOnce.Do(func() { close(b.quit) })
}

// tunFailure 给建虚拟网卡失败补上下文:未提权时点明需要管理员权限;
// 已经以管理员运行时只保留底层原因,避免界面同时显示“已提权”和“需要管理员”。
func tunFailure(err error) string {
	if elevate.Admin() {
		return fmt.Sprintf("建虚拟网卡失败: %v", err)
	}
	return fmt.Sprintf("建虚拟网卡失败(需要管理员权限): %v", err)
}

// opStartHost 开房间:建卡(需管理员)→ 放行 → 监听 → 收泵。
// 本地操作,同步完成并应答;失败时状态不变。
func (b *Bridge) opStartHost(req request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.state != "idle" {
		b.errID(req.ID, "已在房间中(%s),请先 stop", b.state)
		return
	}
	code := req.Code
	if code == "" {
		generated, err := room.NewCode()
		if err != nil {
			b.errID(req.ID, "生成房间码失败: %v", err)
			return
		}
		code = generated
	}
	psk := room.Normalize(code)
	if len(psk) == 0 {
		b.errID(req.ID, "房间码无效")
		return
	}
	name := req.Name
	if name == "" {
		name = DefaultName()
	}
	listen := req.Listen
	if listen == 0 {
		listen = 47777
	}
	adapter := req.Adapter
	if adapter == "" {
		adapter = "EGLAN"
	}
	mtu := req.MTU
	if mtu == 0 {
		mtu = 1400
	}
	cidr := req.CIDR
	if cidr == "" {
		cidr = "10.66.7.1/24"
	}
	id, err := crypto.NewIdentity()
	if err != nil {
		b.errID(req.ID, "生成本机身份失败: %v", err)
		return
	}
	dev, err := newTun(tun.Config{Name: adapter, CIDR: cidr, MTU: mtu})
	if err != nil {
		b.errID(req.ID, "%s", tunFailure(err))
		return
	}
	_ = openFirewall(listen)
	pc, err := mesh.Bind(listen)
	if err != nil {
		dev.Close()
		b.errID(req.ID, "监听 UDP 端口 %d 失败: %v", listen, err)
		return
	}
	h, err := mesh.NewHostOn(pc, psk, id, name, cidr)
	if err != nil {
		pc.Close()
		dev.Close()
		b.errID(req.ID, "房间初始化失败: %v", err)
		return
	}
	h.SetPendingCallback(func(pub, name string) {
		b.send(map[string]any{"type": "event", "name": "join-request", "pub": pub, "peerName": name})
	})
	h.SetMembersChangedCallback(func() {
		b.mu.Lock()
		mgr := b.chat
		b.mu.Unlock()
		if mgr != nil {
			mgr.BroadcastRoster()
		}
		b.send(map[string]any{"type": "event", "name": "members-changed"})
	})
	h.Start()
	// 房间已起:停发现监听,改由本机播报,避免自己发现自己
	b.stopDiscoveryLocked()
	b.xfer = transfer.New(h.SelfIP(), h.Flow(), b.transferEvent)
	b.chat = chat.New(h.SelfIP(), "", true, h.Flow(), b.chatName, b.onChatEvent)
	b.chat.SetFilter(b.isMutedIP)
	b.chat.SetDirectFn(func(viewer, member string) bool {
		return h.IsDirectPair(viewer, member)
	})
	h.SetVoiceSink(b.onVoiceFrame)
	h.SetMusicSink(b.onMusicAU)
	h.SetScreenSink(b.onScreenChunk)
	go b.acceptLoop(h.Flow(), b.xfer, b.chat)
	if a, err := disc.Announce(disc.AnnounceConfig{
		Name:    name,
		Code:    code,
		Port:    listen,
		Members: func() int { return len(h.Members()) + 1 },
	}); err == nil {
		b.discA = a
	}
	b.host, b.dev, b.code, b.self, b.state = h, dev, code, cidr, "hosting"
	b.roomName = name
	b.setRoute(h, nil)
	b.listenPort = listen
	go b.pumpOut(dev, h)
	go b.pumpIn(dev, localSource{ch: h.LocalOut(), done: h.Done()})
	b.send(map[string]any{
		"type": "ok", "id": req.ID, "state": "hosting",
		"code": room.Display(code), "self": cidr, "name": name,
		"port": listen, "lan": disc.LocalPeers(listen),
	})
}

// opJoin 入房:网络握手可能慢(最多 15 秒),先回执 joining,完成后发 room-up 事件。
func (b *Bridge) opJoin(req request) {
	b.mu.Lock()
	if b.state != "idle" {
		b.mu.Unlock()
		b.errID(req.ID, "已在房间中(%s),请先 stop", b.state)
		return
	}
	if req.Peer == "" || req.Code == "" {
		b.mu.Unlock()
		b.errID(req.ID, "join 需要 code 与 peer(host:port)")
		return
	}
	psk := room.Normalize(req.Code)
	if len(psk) == 0 {
		b.mu.Unlock()
		b.errID(req.ID, "房间码无效")
		return
	}
	name := req.Name
	if name == "" {
		name = DefaultName()
	}
	adapter := req.Adapter
	if adapter == "" {
		adapter = "EGLAN"
	}
	mtu := req.MTU
	if mtu == 0 {
		mtu = 1400
	}
	b.stopDiscoveryLocked()
	b.state = "joining"
	b.mu.Unlock()
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "joining"})

	jid := req.ID
	go func() {
		id, err := crypto.NewIdentity()
		if err != nil {
			b.joinFailed(jid, err)
			return
		}
		g, err := mesh.DialGuest(req.Peer, psk, id, name, 15*time.Second)
		if err != nil {
			b.joinFailed(jid, err)
			return
		}
		cidr := g.SelfNet().String()
		dev, err := newTun(tun.Config{Name: adapter, CIDR: cidr, MTU: mtu})
		if err != nil {
			g.Close()
			b.joinFailed(jid, fmt.Errorf("%s", tunFailure(err)))
			return
		}
		b.mu.Lock()
		if b.state != "joining" { // 等待期间被 stop
			b.mu.Unlock()
			dev.Close()
			g.Close()
			return
		}
		b.guest, b.dev, b.self, b.code, b.state = g, dev, cidr, req.Code, "joined"
		b.setRoute(nil, g)
		xfer := transfer.New(g.HostIP(), g.Flow(), b.transferEvent)
		b.xfer = xfer
		b.chat = chat.New(g.SelfNet().IP, g.HostIP().String(), false, g.Flow(), b.chatName, b.onChatEvent)
		b.chat.SetFilter(b.isMutedIP)
		b.roomName = name
		g.SetVoiceSink(b.onVoiceFrame)
		g.SetMusicSink(b.onMusicAU)
		g.SetScreenSink(b.onScreenChunk)
		// 私聊端到端:chat/文件优先走直连会话(房主不可见内容),未激活回退主机流。
		b.chat.SetDirectFlowFn(func(ip string) *stream.Session { return g.DirectSession(ip) })
		xfer.SetDirectFlowFn(func(peer string) *stream.Session { return g.DirectSession(peer) })
		g.SetDirectStreamHandler(func(peerIP string, sess *stream.Session) {
			go b.acceptLoop(sess, xfer, b.chat)
		})
		g.SetDirectActivatedHandler(func(peerIP string) {
			if b.chat != nil {
				b.chat.ClosePeer(peerIP) // 既有私聊流切换到直连(下一条消息重新建流)
			}
		})
		go b.acceptLoop(g.Flow(), xfer, b.chat)
		g.StartHeartbeat()
		b.mu.Unlock()
		go b.chat.ConnectHub()
		go b.pumpOut(dev, g)
		go b.pumpIn(dev, g)
		fields := map[string]any{"type": "event", "name": "room-up", "state": "joined", "self": cidr, "host": g.HostName()}
		if jid != "" {
			fields["id"] = jid
		}
		b.send(fields)
	}()
}

// joinFailed 把 joining 回退到 idle 并回报原因;id 用于界面关联本次入房请求。
func (b *Bridge) joinFailed(id string, err error) {
	b.mu.Lock()
	if b.state == "joining" {
		b.state = "idle"
		b.startDiscoveryLocked() // 入房未成,回到发现
	}
	b.mu.Unlock()
	b.errID(id, "加入失败: %v", err)
}

// opStop 停止并打扫;幂等。
func (b *Bridge) opStop(req request) {
	b.mu.Lock()
	b.teardownLocked()
	b.startDiscoveryLocked()
	b.mu.Unlock()
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "idle"})
}

// opStatus 报告当前状态与房间信息。
func (b *Bridge) opStatus(req request) {
	b.mu.Lock()
	fields := map[string]any{"type": "status", "id": req.ID, "state": b.state}
	if b.code != "" {
		fields["code"] = room.Display(b.code)
	}
	if b.self != "" {
		fields["self"] = b.self
	}
	b.mu.Unlock()
	b.send(fields)
}

// opMembers 报告在房名册:主机给全员,成员侧只给主机一行。
func (b *Bridge) opMembers(req request) {
	b.mu.Lock()
	var list []mesh.MemberInfo
	switch b.state {
	case "hosting":
		list = b.host.Members()
	case "joined":
		gtx, grx := b.guest.Stats()
		list = []mesh.MemberInfo{{
			Name:   b.guest.HostName(),
			IP:     b.guest.HostIP().String(),
			Pub:    hex.EncodeToString(b.guest.PeerPub()),
			Tx:     grx, // 主机发给本端的
			Rx:     gtx, // 本端发给主机的
			Direct: true,
		}}
	}
	state := b.state
	b.mu.Unlock()
	if list == nil {
		list = []mesh.MemberInfo{}
	}
	b.send(map[string]any{"type": "members", "id": req.ID, "state": state, "list": list})
}

// opSendFile 向房间内成员发起文件传输:主机可指定任一成员;成员侧可发给任意成员
// (有直连走直连流,没有经主机流转发;目标不存在时由流层的投递找不到路由而失败)。
func (b *Bridge) opSendFile(req request) {
	if req.Path == "" {
		b.errID(req.ID, "缺少要发送的文件路径")
		return
	}
	b.mu.Lock()
	mgr, state := b.xfer, b.state
	var target net.IP
	switch state {
	case "hosting":
		if ip4 := net.ParseIP(req.To).To4(); ip4 != nil {
			for _, m := range b.host.Members() {
				if m.IP == ip4.String() {
					target = ip4
					break
				}
			}
		}
	case "joined":
		if req.To == "" {
			target = b.guest.HostIP()
		} else if ip4 := net.ParseIP(req.To).To4(); ip4 != nil {
			target = ip4
		}
	}
	b.mu.Unlock()
	if mgr == nil || (state != "hosting" && state != "joined") {
		b.errID(req.ID, "加入房间后才能发送文件")
		return
	}
	if target == nil {
		b.errID(req.ID, "目标成员不在房间内")
		return
	}
	// 文件夹打包成一个 zip 再按普通文件发送,接收方只确认一次。
	path := req.Path
	var tempZip string
	if info, serr := os.Stat(path); serr == nil && info.IsDir() {
		zipPath, zerr := makeFolderZip(path)
		if zerr != nil {
			b.errID(req.ID, "打包文件夹失败: %v", zerr)
			return
		}
		tempZip, path = zipPath, zipPath
	}
	id, err := mgr.Send(target, path)
	if err != nil {
		if tempZip != "" {
			_ = os.Remove(tempZip)
		}
		b.errID(req.ID, "%v", err)
		return
	}
	if tempZip != "" {
		b.registerTempFile(id, tempZip)
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "transfer": id})
}

// opAcceptFile 接受一条接收请求,并指定本机保存路径(绝对路径)。
func (b *Bridge) opAcceptFile(req request) {
	b.mu.Lock()
	mgr := b.xfer
	b.mu.Unlock()
	if mgr == nil {
		b.errID(req.ID, "不在房间中")
		return
	}
	if req.Transfer == "" || req.Path == "" {
		b.errID(req.ID, "accept-file 需要 transfer 与 path")
		return
	}
	if err := mgr.Accept(req.Transfer, req.Path); err != nil {
		b.errID(req.ID, "%v", err)
		return
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "transfer": req.Transfer})
}

// opRejectFile 拒绝一条接收请求。
func (b *Bridge) opRejectFile(req request) {
	b.mu.Lock()
	mgr := b.xfer
	b.mu.Unlock()
	if mgr == nil {
		b.errID(req.ID, "不在房间中")
		return
	}
	if req.Transfer == "" {
		b.errID(req.ID, "reject-file 需要 transfer")
		return
	}
	if err := mgr.Reject(req.Transfer, req.Reason); err != nil {
		b.errID(req.ID, "%v", err)
		return
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "transfer": req.Transfer})
}

// opPickFile / opPickSave 调系统原生对话框;对话框会阻塞,放到独立协程,
// 避免期间其它请求(例如 stop)无法处理。
func (b *Bridge) opPickFile(req request) {
	title := req.Title
	if title == "" {
		title = "选择文件"
	}
	go func() {
		path, err := filedialog.Open(title)
		b.replyPick(req.ID, path, err)
	}()
}

func (b *Bridge) opPickFolder(req request) {
	title := req.Title
	if title == "" {
		title = "选择文件夹"
	}
	go func() {
		path, err := filedialog.Folder(title)
		b.replyPick(req.ID, path, err)
	}()
}

// makeFolderZip 在系统临时目录建 <文件夹名>.zip 并打包;重名时追加序号。
func makeFolderZip(dir string) (string, error) {
	base := filepath.Base(filepath.Clean(dir))
	var sb strings.Builder
	for _, r := range base {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r > 127:
			sb.WriteRune(r)
		default:
			sb.WriteRune('_')
		}
	}
	name := sb.String()
	if name == "" || name == "." || name == ".." {
		name = "folder"
	}
	for i := 0; ; i++ {
		fileName := name + ".zip"
		if i > 0 {
			fileName = fmt.Sprintf("%s-%d.zip", name, i)
		}
		out := filepath.Join(os.TempDir(), fileName)
		f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			if os.IsExist(err) {
				continue
			}
			return "", err
		}
		_ = f.Close()
		if err := transfer.ZipFolder(dir, out); err != nil {
			_ = os.Remove(out)
			return "", err
		}
		return out, nil
	}
}

func (b *Bridge) registerTempFile(id, path string) {
	b.tmpMu.Lock()
	defer b.tmpMu.Unlock()
	if b.tmpFiles == nil {
		b.tmpFiles = map[string]string{}
	}
	b.tmpFiles[id] = path
}

func (b *Bridge) cleanupTempFile(id string) {
	b.tmpMu.Lock()
	path := b.tmpFiles[id]
	delete(b.tmpFiles, id)
	b.tmpMu.Unlock()
	if path != "" {
		_ = os.Remove(path)
	}
}

func (b *Bridge) opPickSave(req request) {
	title := req.Title
	if title == "" {
		title = "保存文件"
	}
	go func() {
		path, err := filedialog.Save(title, req.Name)
		b.replyPick(req.ID, path, err)
	}()
}

func (b *Bridge) replyPick(id, path string, err error) {
	if errors.Is(err, filedialog.ErrUnsupported) {
		b.errID(id, "当前平台不支持系统文件对话框,请手动输入完整路径")
		return
	}
	if err != nil {
		b.errID(id, "%v", err)
		return
	}
	if path == "" {
		b.send(map[string]any{"type": "ok", "id": id, "cancel": true})
		return
	}
	b.send(map[string]any{"type": "ok", "id": id, "path": path})
}

// transferEvent 把传输状态转为界面事件;回调来自多个传输协程。
func (b *Bridge) transferEvent(e transfer.Event) {
	if e.Kind == "done" {
		b.cleanupTempFile(e.ID)
	}
	fields := map[string]any{
		"type": "event", "name": "file-" + e.Kind,
		"transfer": e.ID, "peer": e.Peer, "file": e.Name,
		"size": e.Size, "incoming": e.Incoming,
	}
	if e.Kind == "progress" || e.Kind == "done" {
		fields["done"] = e.Done
	}
	if e.Kind != "offer" && e.Path != "" {
		fields["path"] = e.Path
	}
	if e.Kind == "done" {
		fields["ok"] = e.OK
		fields["error"] = e.Err
	}
	b.send(fields)
}

// ---- 来流分发:一条接受通道按首行类型分发到传输/聊天 ----

func (b *Bridge) acceptLoop(flow *stream.Session, xfer *transfer.Manager, chatMgr *chat.Manager) {
	for {
		st, err := flow.Accept()
		if err != nil {
			if errors.Is(err, stream.ErrClosed) {
				return
			}
			select {
			case <-b.quit:
				return
			default:
				continue
			}
		}
		go b.dispatchStream(st, xfer, chatMgr)
	}
}

func (b *Bridge) dispatchStream(st stream.Stream, xfer *transfer.Manager, chatMgr *chat.Manager) {
	defer func() {
		if recover() != nil {
			_ = st.Close()
		}
	}()
	br := bufio.NewReaderSize(st, 4096)
	type res struct {
		line []byte
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		line, err := readLineIpc(br)
		ch <- res{line, err}
	}()
	select {
	case r := <-ch:
		if r.err != nil {
			_ = st.Close()
			return
		}
		var head struct {
			T string `json:"t"`
		}
		_ = json.Unmarshal(r.line, &head)
		switch head.T {
		case "offer":
			// 房主侧禁言覆盖文件报价:被禁言成员的 offer 直接关流,不上屏。
			b.mu.Lock()
			hosting := b.state == "hosting"
			b.mu.Unlock()
			if hosting && b.isMutedIP(st.Peer()) {
				_ = st.Close()
				return
			}
			go xfer.HandleAccepted(st, br, r.line)
		case "chat":
			chatMgr.HandleAccepted(st, br, r.line)
		default:
			_ = st.Close()
		}
	case <-time.After(30 * time.Second):
		_ = st.Close()
	}
}

func readLineIpc(br *bufio.Reader) ([]byte, error) {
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
		if len(b) >= 64*1024 {
			return nil, errors.New("ipc: 协议行过长")
		}
		b = append(b, c)
	}
}

// ---- 聊天与通话 ----

func (b *Bridge) setRoute(host *mesh.Host, guest *mesh.Guest) {
	b.routeMu.Lock()
	b.routeHost = host
	b.routeGuest = guest
	b.routePeer = ""
	b.routeMu.Unlock()
}

func (b *Bridge) setRoutePeer(peer string) {
	b.routeMu.Lock()
	b.routePeer = peer
	b.routeMu.Unlock()
}

// selfIPLocked 返回本机隧道 IP(须持 b.mu)。
func (b *Bridge) selfIPLocked() string {
	if i := strings.IndexByte(b.self, '/'); i > 0 {
		return b.self[:i]
	}
	return b.self
}

func (b *Bridge) chatName() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.roomName != "" {
		return b.roomName
	}
	return DefaultName()
}

func (b *Bridge) emitChatMsg(m chat.Message) {
	b.send(map[string]any{
		"type": "event", "name": "chat-msg",
		"id": m.ID, "from": m.FromIP, "peerName": m.FromName,
		"to": m.ToIP, "text": m.Text, "ts": m.TS,
	})
}

func (b *Bridge) onChatEvent(e chat.Event) {
	switch e.Kind {
	case "msg":
		m := e.Msg
		b.mu.Lock()
		hosting := b.state == "hosting"
		self := b.selfIPLocked()
		b.mu.Unlock()
		// 主机只是转发的私聊不在主机界面显示(群聊与发给主机的照常显示)。
		if hosting && m.ToIP != "" && m.ToIP != self {
			return
		}
		b.emitChatMsg(m)
	case "call":
		b.handleCallSignal(e.Call)
	case "recall":
		b.send(map[string]any{
			"type": "event", "name": "chat-recall",
			"id": e.RecallID, "from": e.RecallFromIP, "to": e.RecallToIP,
		})
	case "roster":
		list := make([]map[string]any, 0, len(e.Roster))
		for _, r := range e.Roster {
			list = append(list, map[string]any{"ip": r.IP, "name": r.Name, "muted": r.Muted})
		}
		b.send(map[string]any{"type": "event", "name": "roster", "list": list})
	}
}

// emitCallStateLocked 上报通话状态变化(须持 callMu)。
func (b *Bridge) emitCallStateLocked(state, reason, errText string) {
	fields := map[string]any{
		"type": "event", "name": "call-state",
		"state": state, "peer": b.callPeerIP, "peerName": b.callPeerName,
		"reason": reason,
	}
	if errText != "" {
		fields["error"] = errText
	}
	b.send(fields)
}

func (b *Bridge) startRingTimerLocked() {
	if b.callTimer != nil {
		b.callTimer.Stop()
	}
	b.callTimer = time.AfterFunc(30*time.Second, b.onRingTimeout)
}

func (b *Bridge) stopRingTimerLocked() {
	if b.callTimer != nil {
		b.callTimer.Stop()
		b.callTimer = nil
	}
}

func (b *Bridge) onRingTimeout() {
	b.callMu.Lock()
	phase := b.callPhase
	peer := b.callPeerIP
	if phase == "idle" || phase == "active" {
		b.callMu.Unlock()
		return
	}
	b.callPhase = "idle"
	b.callPeerIP = ""
	b.callPeerName = ""
	b.callTimer = nil
	b.emitCallStateLocked("ended", "timeout", "")
	b.callMu.Unlock()
	if phase == "outgoing" && peer != "" {
		b.sendCallSignal(peer, "hangup")
	}
}

func (b *Bridge) sendCallSignal(peerIP, action string) {
	b.mu.Lock()
	mgr := b.chat
	b.mu.Unlock()
	if mgr != nil {
		_ = mgr.SendCall(peerIP, action)
	}
}

// startVoiceLocked 在呼叫已接通时打开音频;失败时回 idle 并发 ended(failed)。
// 须持 callMu;成功返回 true。
func (b *Bridge) startVoiceLocked() bool {
	if b.voice == nil {
		b.voice = voice.New(b.sendVoiceFrame)
	}
	b.setRoutePeer(b.callPeerIP)
	if err := b.voice.Start(b.callPeerIP, b.audioInID, b.audioOutID); err != nil {
		b.setRoutePeer("")
		b.callPhase = "idle"
		b.callPeerIP = ""
		b.callPeerName = ""
		b.emitCallStateLocked("ended", "failed", err.Error())
		return false
	}
	return true
}

// stopVoiceLocked 停音频并清路由(须持 callMu)。
func (b *Bridge) stopVoiceLocked() {
	b.setRoutePeer("")
	if b.voice != nil {
		b.voice.Stop()
	}
}

func (b *Bridge) handleCallSignal(sig chat.CallSignal) {
	b.mu.Lock()
	hosting := b.state == "hosting"
	self := b.selfIPLocked()
	host := b.host
	b.mu.Unlock()

	if hosting && host != nil {
		switch sig.Action {
		case "invite":
			host.SetVoicePair(sig.FromIP, sig.ToIP)
		case "reject", "busy", "hangup":
			host.ClearVoicePair(sig.FromIP)
			host.ClearVoicePair(sig.ToIP)
		case "channel-join":
			host.SetVoiceChannelMember(sig.FromIP, true)
		case "channel-leave":
			host.SetVoiceChannelMember(sig.FromIP, false)
		}
	}
	// 群频道进出是广播信令(ToIP 为空):更新本端频道集合并上报界面。
	if sig.Action == "channel-join" || sig.Action == "channel-leave" {
		joined := sig.Action == "channel-join"
		b.vcMu.Lock()
		if b.vcMembers == nil {
			b.vcMembers = map[string]bool{}
		}
		if joined {
			b.vcMembers[sig.FromIP] = true
		} else {
			delete(b.vcMembers, sig.FromIP)
		}
		members := b.vcMemberListLocked()
		selfIn := b.voiceChannel
		b.vcMu.Unlock()
		if selfIn && b.voice != nil {
			b.voice.SetPeers(b.vcPeersLocked(self))
		}
		fields := map[string]any{
			"type": "event", "name": "voice-channel", "members": members,
		}
		if joined {
			fields["joined"] = sig.FromIP
		} else {
			fields["left"] = sig.FromIP
		}
		b.send(fields)
		return
	}
	switch sig.Action {
	case "music-request", "music-request-cancel", "music-approve", "music-reject", "music-start", "music-stop":
		b.handleMusicSignal(sig)
		return
	}
	if sig.ToIP != self {
		return
	}

	switch sig.Action {
	case "invite":
		b.callMu.Lock()
		if b.callPhase != "idle" {
			b.callMu.Unlock()
			b.sendCallSignal(sig.FromIP, "busy")
			return
		}
		b.callPhase = "incoming"
		b.callPeerIP = sig.FromIP
		b.callPeerName = sig.FromName
		b.startRingTimerLocked()
		b.emitCallStateLocked("incoming", "", "")
		b.callMu.Unlock()
	case "accept":
		b.callMu.Lock()
		defer b.callMu.Unlock()
		if b.callPhase != "outgoing" || b.callPeerIP != sig.FromIP {
			return
		}
		if sig.FromName != "" {
			b.callPeerName = sig.FromName
		}
		b.stopRingTimerLocked()
		if !b.startVoiceLocked() {
			// 本端音频开不起来也要通知对端已挂断,不让对端停在通话中。
			b.sendCallSignal(sig.FromIP, "hangup")
			return
		}
		b.callPhase = "active"
		b.emitCallStateLocked("active", "", "")
	case "screen-invite":
		b.scrMu.Lock()
		if b.scrPhase != "" && b.scrPhase != "idle" {
			b.scrMu.Unlock()
			b.sendCallSignal(sig.FromIP, "screen-reject")
			return
		}
		b.scrPhase = "incoming"
		b.scrPeerIP = sig.FromIP
		b.scrPeerName = sig.FromName
		b.scrMu.Unlock()
		b.emitScreenState("incoming", "", sig.FromIP, sig.FromName)
	case "screen-accept":
		b.scrMu.Lock()
		ok := b.scrPhase == "outgoing" && b.scrPeerIP == sig.FromIP
		b.scrMu.Unlock()
		if ok {
			go b.startSharing(sig.FromIP)
		}
	case "screen-reject":
		b.scrMu.Lock()
		ok := b.scrPhase == "outgoing" && b.scrPeerIP == sig.FromIP
		b.scrMu.Unlock()
		if ok {
			b.resetScreen("rejected", false, "")
		}
	case "screen-reqkf":
		b.scrMu.Lock()
		enc := b.scrEnc
		sharing := b.scrPhase == "sharing"
		b.scrMu.Unlock()
		if sharing && enc != nil {
			enc.ForceKeyFrame()
		}
	case "screen-stop":
		b.scrMu.Lock()
		active := b.scrPhase == "sharing" || b.scrPhase == "viewing" || b.scrPhase == "connecting"
		match := active && b.scrPeerIP == sig.FromIP
		b.scrMu.Unlock()
		if match {
			b.resetScreen("remote", false, "")
		}
	case "reject", "busy":
		b.callMu.Lock()
		defer b.callMu.Unlock()
		if b.callPhase != "outgoing" || b.callPeerIP != sig.FromIP {
			return
		}
		b.stopRingTimerLocked()
		b.callPhase = "idle"
		b.callPeerIP = ""
		b.callPeerName = ""
		b.emitCallStateLocked("ended", sig.Action, "")
	case "hangup":
		b.callMu.Lock()
		defer b.callMu.Unlock()
		if b.callPhase == "idle" || b.callPeerIP != sig.FromIP {
			return
		}
		b.stopRingTimerLocked()
		b.stopVoiceLocked()
		b.callPhase = "idle"
		b.callPeerIP = ""
		b.callPeerName = ""
		b.emitCallStateLocked("ended", "remote", "")
	}
}

func (b *Bridge) onVoiceFrame(fromIP string, seq uint16, audio []byte) {
	if b.voice != nil {
		b.voice.Play(fromIP, seq, audio)
	}
}

func (b *Bridge) sendVoiceFrame(seq uint16, audio []byte) error {
	b.routeMu.Lock()
	host, guest, peer := b.routeHost, b.routeGuest, b.routePeer
	b.routeMu.Unlock()
	if host != nil {
		b.vcMu.Lock()
		inChannel := b.voiceChannel
		b.vcMu.Unlock()
		if inChannel {
			return host.SendVoiceChannel(seq, audio)
		}
		if peer == "" {
			return errors.New("voice: 无通话对端")
		}
		return host.SendVoiceTo(peer, seq, audio)
	}
	if guest != nil {
		b.vcMu.Lock()
		inChannel := b.voiceChannel
		var members []string
		if inChannel {
			members = b.vcMemberListLocked()
		}
		b.vcMu.Unlock()
		if inChannel {
			// 先给主机一份(聆听 + 中继给无直连成员),再向有直连的成员直发;
			// 主机侧会跳过已直连成员的转发,不会重复。
			if err := guest.SendVoice(seq, audio); err != nil {
				return err
			}
			b.mu.Lock()
			selfIP := b.selfIPLocked()
			b.mu.Unlock()
			hostIP := guest.HostIP().String()
			for _, ip := range members {
				if ip == selfIP || ip == hostIP {
					continue
				}
				if guest.HasDirect(ip) {
					_ = guest.SendVoiceTo(ip, seq, audio)
				}
			}
			return nil
		}
		if peer == "" {
			return errors.New("voice: 无通话对端")
		}
		return guest.SendVoiceTo(peer, seq, audio)
	}
	return errors.New("voice: 未接入房间")
}

func (b *Bridge) lookupPeerName(ip string) string {
	b.mu.Lock()
	hosting := b.state == "hosting"
	host := b.host
	guest := b.guest
	b.mu.Unlock()
	if hosting && host != nil {
		for _, m := range host.Members() {
			if m.IP == ip {
				return m.Name
			}
		}
	}
	if guest != nil && ip == guest.HostIP().String() {
		return guest.HostName()
	}
	return ""
}

func (b *Bridge) opPing(req request) {
	b.mu.Lock()
	host, guest, state := b.host, b.guest, b.state
	b.mu.Unlock()
	var (
		d   time.Duration
		err error
	)
	switch state {
	case "hosting":
		d, err = host.ProbeMember(req.Peer)
	case "joined":
		d, err = guest.Probe(req.Peer, 0)
	default:
		err = errors.New("未在房间中")
	}
	if err != nil {
		b.errID(req.ID, "探测延迟失败: %v", err)
		return
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "target": req.Peer, "ms": d.Milliseconds()})
}

func (b *Bridge) opChatSend(req request) {
	b.mu.Lock()
	mgr := b.chat
	b.mu.Unlock()
	if mgr == nil {
		b.errID(req.ID, "未在房间中,无法聊天")
		return
	}
	msg, err := mgr.SendMessage(req.To, req.Text)
	if err != nil {
		b.errID(req.ID, "%v", err)
		return
	}
	b.emitChatMsg(msg)
	b.send(map[string]any{"type": "ok", "id": req.ID})
}

func (b *Bridge) opCallInvite(req request) {
	b.mu.Lock()
	mgr := b.chat
	b.mu.Unlock()
	if mgr == nil {
		b.errID(req.ID, "未在房间中,无法呼叫")
		return
	}
	if req.Peer == "" {
		b.errID(req.ID, "缺少呼叫目标")
		return
	}
	name := b.lookupPeerName(req.Peer)
	b.applyAudioDevs(req)
	b.callMu.Lock()
	if b.callPhase != "idle" {
		b.callMu.Unlock()
		b.errID(req.ID, "已有通话进行中")
		return
	}
	b.callPhase = "outgoing"
	b.callPeerIP = req.Peer
	b.callPeerName = name
	b.startRingTimerLocked()
	b.emitCallStateLocked("outgoing", "", "")
	b.callMu.Unlock()
	if err := mgr.SendCall(req.Peer, "invite"); err != nil {
		b.callMu.Lock()
		if b.callPhase == "outgoing" {
			b.callPhase = "idle"
			b.callPeerIP = ""
			b.callPeerName = ""
			b.stopRingTimerLocked()
			b.emitCallStateLocked("ended", "failed", err.Error())
		}
		b.callMu.Unlock()
		b.errID(req.ID, "呼叫失败: %v", err)
		return
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "outgoing", "peer": req.Peer})
}

func (b *Bridge) opCallRespond(req request) {
	b.mu.Lock()
	mgr := b.chat
	b.mu.Unlock()
	if mgr == nil {
		b.errID(req.ID, "未在房间中")
		return
	}
	b.applyAudioDevs(req)
	b.callMu.Lock()
	defer b.callMu.Unlock()
	if b.callPhase != "incoming" {
		b.errID(req.ID, "当前没有来电")
		return
	}
	peer := b.callPeerIP
	if !req.Accept {
		_ = mgr.SendCall(peer, "reject")
		b.stopRingTimerLocked()
		b.callPhase = "idle"
		b.callPeerIP = ""
		b.callPeerName = ""
		b.emitCallStateLocked("ended", "local", "")
		b.send(map[string]any{"type": "ok", "id": req.ID, "state": "ended"})
		return
	}
	if err := mgr.SendCall(peer, "accept"); err != nil {
		b.errID(req.ID, "接听失败: %v", err)
		return
	}
	b.stopRingTimerLocked()
	if !b.startVoiceLocked() {
		// accept 已经发出去了:补一帧 hangup,免得对端停在通话中对着空气说话。
		_ = mgr.SendCall(peer, "hangup")
		b.errID(req.ID, "打开音频设备失败")
		return
	}
	b.callPhase = "active"
	b.emitCallStateLocked("active", "", "")
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "active"})
}

// ---- 屏幕查看(只读) ----
// 信令走 chat 的 call 通道(screen-* 动作,复用禁言过滤);画面走专用不可靠
// 数据报分片:优先硬件 H.264(mode=1),回退 JPEG(mode=0),观看端解码后上屏。
// 采集只有 Windows 有实现,其余平台发起共享会明确失败收尾。

func (b *Bridge) emitScreenState(phase, reason, peer, name string) {
	fields := map[string]any{
		"type": "event", "name": "screen-state",
		"state": phase, "peer": peer, "peerName": name, "reason": reason,
	}
	b.send(fields)
}

// resetScreen 收尾屏幕会话(关停采集循环与流);notify 为真时通知对端。
func (b *Bridge) resetScreen(reason string, notify bool, errText string) {
	b.scrMu.Lock()
	if b.scrPhase == "" || b.scrPhase == "idle" {
		b.scrMu.Unlock()
		return
	}
	peer, name := b.scrPeerIP, b.scrPeerName
	enc := b.scrEnc
	b.scrEnc = nil
	if b.scrStop != nil {
		close(b.scrStop)
		b.scrStop = nil
	}
	b.scrPhase = "idle"
	b.scrPeerIP = ""
	b.scrPeerName = ""
	b.scrMu.Unlock()
	if enc != nil {
		enc.Close()
	}
	b.decMu.Lock()
	dec := b.scrDec
	b.scrDec = nil
	b.decFailed = false
	b.decMu.Unlock()
	if dec != nil {
		dec.Close()
	}
	if notify && peer != "" {
		b.sendCallSignal(peer, "screen-stop")
	}
	fields := map[string]any{
		"type": "event", "name": "screen-state",
		"state": "ended", "peer": peer, "peerName": name, "reason": reason,
	}
	if errText != "" {
		fields["error"] = errText
	}
	b.send(fields)
}

func (b *Bridge) opScreenInvite(req request) {
	b.mu.Lock()
	mgr, self := b.chat, b.self
	b.mu.Unlock()
	if mgr == nil {
		b.errID(req.ID, "未在房间中,无法发起屏幕共享")
		return
	}
	if req.Peer == "" || req.Peer == self {
		b.errID(req.ID, "缺少共享目标")
		return
	}
	name := b.lookupPeerName(req.Peer)
	b.scrMu.Lock()
	if b.scrPhase != "" && b.scrPhase != "idle" {
		b.scrMu.Unlock()
		b.errID(req.ID, "已有屏幕会话进行中")
		return
	}
	b.scrPhase = "outgoing"
	b.scrPeerIP = req.Peer
	b.scrPeerName = name
	b.scrMu.Unlock()
	if err := mgr.SendCall(req.Peer, "screen-invite"); err != nil {
		b.resetScreen("failed", false, err.Error())
		b.errID(req.ID, "屏幕邀请失败: %v", err)
		return
	}
	b.emitScreenState("outgoing", "", req.Peer, name)
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "outgoing", "peer": req.Peer})
}

func (b *Bridge) opScreenRespond(req request) {
	b.mu.Lock()
	mgr := b.chat
	b.mu.Unlock()
	if mgr == nil {
		b.errID(req.ID, "未在房间中")
		return
	}
	b.scrMu.Lock()
	if b.scrPhase != "incoming" {
		b.scrMu.Unlock()
		b.errID(req.ID, "当前没有屏幕共享邀请")
		return
	}
	peer, name := b.scrPeerIP, b.scrPeerName
	if req.Accept {
		b.scrPhase = "connecting"
	}
	b.scrMu.Unlock()
	if !req.Accept {
		_ = mgr.SendCall(peer, "screen-reject")
		b.resetScreen("local", false, "")
		b.send(map[string]any{"type": "ok", "id": req.ID, "state": "ended"})
		return
	}
	if err := mgr.SendCall(peer, "screen-accept"); err != nil {
		b.resetScreen("failed", false, err.Error())
		b.errID(req.ID, "接受屏幕共享失败: %v", err)
		return
	}
	b.emitScreenState("connecting", "", peer, name)
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "connecting", "peer": peer})
}

func (b *Bridge) opScreenStop(req request) {
	b.scrMu.Lock()
	active := b.scrPhase != "" && b.scrPhase != "idle"
	peer := b.scrPeerIP
	b.scrMu.Unlock()
	if !active {
		b.errID(req.ID, "没有进行中的屏幕会话")
		return
	}
	b.resetScreen("local", true, "")
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "ended", "peer": peer})
}

func (b *Bridge) currentFlow() *stream.Session {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.host != nil {
		return b.host.Flow()
	}
	if b.guest != nil {
		return b.guest.Flow()
	}
	return nil
}

// startSharing 在收到对方同意后启动采集发送循环:优先硬件 H.264,失败回退 JPEG。
func (b *Bridge) startSharing(peerIP string) {
	defer func() {
		if recover() != nil {
			b.resetScreen("failed", true, "内部错误")
		}
	}()
	b.scrMu.Lock()
	if b.scrPhase != "outgoing" {
		b.scrMu.Unlock()
		return
	}
	stop := make(chan struct{})
	b.scrStop = stop
	b.scrPhase = "sharing"
	name := b.scrPeerName
	b.scrMu.Unlock()
	b.emitScreenState("sharing", "", peerIP, name)
	go b.shareLoop(peerIP, stop)
}

// screenChunkSize 单个屏幕分片的负载上限(每片独立封包,留足路径 MTU 余量)。
const screenChunkSize = 1200

// shareLoop 采集→编码→分片发送同一协程串行:硬件编码每帧只要一两毫秒,
// 瓶颈在采集本身;发不出去的代码路径不存在(数据报不阻塞),慢了就降帧率档。
func (b *Bridge) shareLoop(peerIP string, stop <-chan struct{}) {
	defer func() { _ = recover() }()
	receiver := net.ParseIP(peerIP).To4()
	if receiver == nil {
		b.resetScreen("failed", true, "目标地址无效")
		return
	}
	b.mu.Lock()
	host, guest := b.host, b.guest
	b.mu.Unlock()
	sendChunk := func(frameID uint32, idx, cnt uint16, mode byte, chunk []byte) error {
		if host != nil {
			return host.SendScreen(receiver, frameID, idx, cnt, mode, chunk)
		}
		if guest != nil {
			return guest.SendScreen(receiver, frameID, idx, cnt, mode, chunk)
		}
		return fmt.Errorf("不在房间中")
	}
	sendPayload := func(frameID uint32, mode byte, payload []byte) error {
		cnt := (len(payload) + screenChunkSize - 1) / screenChunkSize
		if cnt < 1 || cnt > 65535 {
			return fmt.Errorf("数据帧过大")
		}
		for i := 0; i < cnt; i++ {
			lo := i * screenChunkSize
			hi := lo + screenChunkSize
			if hi > len(payload) {
				hi = len(payload)
			}
			if err := sendChunk(frameID, uint16(i), uint16(cnt), mode, payload[lo:hi]); err != nil {
				return err
			}
		}
		return nil
	}

	// 先探一帧拿尺寸并尝试建硬件编码器;建不起就回退 JPEG(老路径)。
	var enc *screencap.H264Encoder
	encW, encH := 0, 0
	if _, _, _, w0, h0, err0 := screencap.CaptureIYUV(1280); err0 == nil {
		encW, encH = w0, h0
		bitrate := w0 * h0 * 60 * 12 / 100
		if bitrate < 1_500_000 {
			bitrate = 1_500_000
		}
		if bitrate > 12_000_000 {
			bitrate = 12_000_000
		}
		if e2, err2 := screencap.NewH264Encoder(w0, h0, 60, bitrate); err2 == nil {
			enc = e2
			b.scrMu.Lock()
			if b.scrPhase == "sharing" {
				b.scrEnc = enc
			}
			b.scrMu.Unlock()
		}
	}

	interval := 33 * time.Millisecond // JPEG 回退档约 30fps
	if enc != nil {
		interval = 16 * time.Millisecond // 硬件编码档冲 60fps 上限,编不动由 ticker 自动跳帧
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	// JPEG 回退档的自适应参数(硬件编码档不使用)。
	widths := []int{1280, 1152, 960, 854}
	quals := []int{55, 48, 40, 32}
	lvl := 0
	fastStreak := 0

	var frameID uint32
	for {
		select {
		case <-stop:
			return
		case <-ticker.C:
		}
		if enc != nil {
			y, u, v, w, h, err := screencap.CaptureIYUV(1280)
			if err != nil {
				b.resetScreen("failed", true, err.Error())
				return
			}
			if w != encW || h != encH {
				// 分辨率变了(换屏/改缩放):关掉旧编码器,本会话余下时间走 JPEG 回退,
				// 观看端收到关键帧断档后会由下一关键帧恢复(JPEG 帧不依赖前帧)。
				enc.Close()
				b.scrMu.Lock()
				if b.scrEnc == enc {
					b.scrEnc = nil
				}
				b.scrMu.Unlock()
				enc = nil
				continue
			}
			aus, err := enc.Encode(y, u, v)
			if err != nil {
				b.resetScreen("failed", true, err.Error())
				return
			}
			for _, au := range aus {
				frameID++
				if err := sendPayload(frameID, 1, au); err != nil {
					b.resetScreen("failed", false, "")
					return
				}
			}
			continue
		}
		// JPEG 回退。
		start := time.Now()
		jpg, err := screencap.CaptureJPEG(widths[lvl], quals[lvl])
		dur := time.Since(start)
		if err != nil {
			b.resetScreen("failed", true, err.Error())
			return
		}
		if dur > 45*time.Millisecond && lvl < len(widths)-1 {
			lvl++
			fastStreak = 0
		} else if dur < 25*time.Millisecond {
			fastStreak++
			if fastStreak >= 90 && lvl > 0 {
				lvl--
				fastStreak = 0
			}
		} else {
			fastStreak = 0
		}
		frameID++
		if err := sendPayload(frameID, 0, jpg); err != nil {
			b.resetScreen("failed", false, "")
			return
		}
	}
}

// onScreenChunk 是观看端分片重组入口:集齐一帧才上屏,新帧到达即弃未齐旧帧。
// mode 0 = JPEG 整帧;mode 1 = H.264 访问单元,解码后转 JPEG 上屏。
func (b *Bridge) onScreenChunk(fromIP string, frameID uint32, fragIdx, fragCnt int, mode byte, chunk []byte) {
	defer func() { _ = recover() }()
	b.scrMu.Lock()
	if b.scrPhase != "incoming" && b.scrPhase != "connecting" && b.scrPhase != "viewing" {
		b.scrMu.Unlock()
		return
	}
	if fromIP != b.scrPeerIP {
		b.scrMu.Unlock()
		return
	}
	if b.scrDoneID != 0 && frameID <= b.scrDoneID {
		b.scrMu.Unlock()
		return // 已处理完的旧帧分片
	}
	if frameID != b.scrFragID {
		b.scrFragID = frameID
		b.scrFragCnt = fragCnt
		b.scrFragMode = mode
		b.scrFrags = map[uint16][]byte{}
	}
	if fragCnt != b.scrFragCnt || fragIdx < 0 || fragIdx >= fragCnt || mode != b.scrFragMode {
		b.scrMu.Unlock()
		return
	}
	b.scrFrags[uint16(fragIdx)] = chunk
	if len(b.scrFrags) < fragCnt {
		b.scrMu.Unlock()
		return
	}
	parts := make([][]byte, fragCnt)
	for i := 0; i < fragCnt; i++ {
		parts[i] = b.scrFrags[uint16(i)]
	}
	b.scrDoneID = frameID
	b.scrFrags = nil
	b.scrFragID = 0
	assembledMode := mode
	prev := b.scrPhase
	b.scrPhase = "viewing"
	peer, name := b.scrPeerIP, b.scrPeerName
	b.scrMu.Unlock()

	if prev != "viewing" {
		b.emitScreenState("viewing", "", peer, name)
	}
	joined := make([]byte, 0, fragCnt*screenChunkSize)
	for _, part := range parts {
		joined = append(joined, part...)
	}
	if assembledMode == 0 {
		b.emitScreenFrame(peer, joined)
		return
	}
	// H.264:解码后逐帧转 JPEG 上屏;解码失败或长时间无画面则要关键帧自愈。
	b.decMu.Lock()
	if b.decFailed {
		b.decMu.Unlock()
		return
	}
	if b.scrDec == nil {
		dec, err := screencap.NewH264Decoder()
		if err != nil {
			b.decFailed = true
			b.decMu.Unlock()
			b.resetScreen("failed", true, err.Error())
			return
		}
		b.scrDec = dec
	}
	frames, err := b.scrDec.Decode(joined)
	needKF := err != nil || len(frames) == 0
	if needKF && time.Since(b.lastKF) > 3*time.Second {
		b.lastKF = time.Now()
		go b.sendCallSignal(peer, "screen-reqkf")
	}
	b.decMu.Unlock()
	if err != nil {
		return
	}
	for _, fr := range frames {
		jpg, jerr := fr.ToJPEG(70)
		if jerr == nil {
			b.emitScreenFrame(peer, jpg)
		}
	}
}

func (b *Bridge) emitScreenFrame(peer string, jpegBytes []byte) {
	b.send(map[string]any{
		"type": "event", "name": "screen-frame", "from": peer,
		"data": base64.StdEncoding.EncodeToString(jpegBytes),
	})
}

// ---- 全局音乐(本地文件,房主把关) ----
// 模型:房主开播全员听;成员想当 DJ 先申请,房主批准后其流经主机中继给全员,
// 主机 mesh 层只转发获批 DJ 的音乐帧(见 mesh.forwardMusic)。

func (b *Bridge) emitMusicState(phase, reason, peer, name, title string) {
	b.send(map[string]any{
		"type": "event", "name": "music-state",
		"state": phase, "peer": peer, "peerName": name, "title": title, "reason": reason,
	})
}

func (b *Bridge) resetMusic(reason string, notify bool) {
	b.resetMusicErr(reason, notify, "")
}

func (b *Bridge) resetMusicErr(reason string, notify bool, errText string) {
	b.musMu.Lock()
	if b.musPhase == "" || b.musPhase == "idle" {
		b.musMu.Unlock()
		return
	}
	peer, name := b.musPeerIP, b.musPeerName
	if b.musStop != nil {
		close(b.musStop)
		b.musStop = nil
	}
	player := b.musPlayer
	b.musPlayer = nil
	dec := b.musDec
	b.musDec = nil
	b.musDecFail = false
	b.musLastSeq = 0
	b.musPhase = "idle"
	b.musPeerIP = ""
	b.musPeerName = ""
	b.musTitle = ""
	b.musMu.Unlock()

	b.mu.Lock()
	host := b.host
	b.mu.Unlock()
	if host != nil {
		host.SetMusicFrom("")
	}
	if player != nil {
		player.Close()
	}
	if dec != nil {
		dec.Close()
	}
	if notify {
		b.sendCallSignal("", "music-stop")
	}
	fields := map[string]any{
		"type": "event", "name": "music-state",
		"state": "ended", "peer": peer, "peerName": name, "reason": reason,
	}
	if errText != "" {
		fields["error"] = errText
	}
	b.send(fields)
}

func (b *Bridge) opMusicPlay(req request) {
	if req.Path == "" {
		b.errID(req.ID, "缺少音频文件路径")
		return
	}
	b.mu.Lock()
	hosting := b.state == "hosting"
	b.mu.Unlock()
	b.musMu.Lock()
	phase := b.musPhase
	allowed := (hosting && (phase == "" || phase == "idle")) || (!hosting && phase == "approved")
	if !allowed {
		b.musMu.Unlock()
		if !hosting && (phase == "" || phase == "idle") {
			b.errID(req.ID, "需要房主批准后才能播放")
		} else {
			b.errID(req.ID, "已有音乐会话进行中")
		}
		return
	}
	stop := make(chan struct{})
	b.musStop = stop
	b.musMu.Unlock()
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "starting"})
	go b.broadcastLoop(req.Path, stop)
}

func (b *Bridge) opMusicRequest(req request) {
	b.mu.Lock()
	mgr, guest := b.chat, b.guest
	hosting := b.state == "hosting"
	b.mu.Unlock()
	if mgr == nil || guest == nil || hosting {
		b.errID(req.ID, "只有成员可以申请播放")
		return
	}
	b.musMu.Lock()
	if b.musPhase != "" && b.musPhase != "idle" {
		b.musMu.Unlock()
		b.errID(req.ID, "已有音乐会话进行中")
		return
	}
	b.musPhase = "requesting"
	b.musPeerIP = guest.HostIP().String()
	b.musMu.Unlock()
	if err := mgr.SendCall(b.musPeerIP, "music-request"); err != nil {
		b.resetMusicErr("failed", false, err.Error())
		b.errID(req.ID, "申请失败: %v", err)
		return
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "requesting"})
}

func (b *Bridge) opMusicRespond(req request) {
	b.mu.Lock()
	mgr, host := b.chat, b.host
	hosting := b.state == "hosting"
	b.mu.Unlock()
	if mgr == nil || !hosting {
		b.errID(req.ID, "只有房主可以审批播放申请")
		return
	}
	b.musMu.Lock()
	if b.musPhase != "requested" {
		b.musMu.Unlock()
		b.errID(req.ID, "当前没有待处理的申请")
		return
	}
	peer := b.musPeerIP
	if req.Accept {
		b.musPhase = "listening"
	}
	b.musMu.Unlock()
	if !req.Accept {
		_ = mgr.SendCall(peer, "music-reject")
		b.resetMusic("local", false)
		b.send(map[string]any{"type": "ok", "id": req.ID, "state": "ended"})
		return
	}
	if host != nil {
		host.SetMusicFrom(peer)
	}
	if err := mgr.SendCall(peer, "music-approve"); err != nil {
		b.resetMusicErr("failed", false, err.Error())
		b.errID(req.ID, "批准失败: %v", err)
		return
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "listening", "peer": peer})
}

func (b *Bridge) opMusicStop(req request) {
	b.musMu.Lock()
	phase, peer := b.musPhase, b.musPeerIP
	b.musMu.Unlock()
	if phase == "" || phase == "idle" {
		b.errID(req.ID, "没有进行中的音乐会话")
		return
	}
	if phase == "requesting" {
		// 取消申请要告诉房主清掉待批条。
		b.sendCallSignal(peer, "music-request-cancel")
	}
	// 广播中停 = 通知全员;聆听中停 = 仅本机退出;
	// 房主聆听时停 = 切断 DJ(只通知 DJ 本人,由 resetMusic 的广播带到)。
	b.mu.Lock()
	hosting := b.state == "hosting"
	b.mu.Unlock()
	if phase == "listening" && hosting && peer != "" {
		b.sendCallSignal(peer, "music-stop")
	}
	b.resetMusic("local", phase == "broadcasting")
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "ended", "peer": peer})
}

func (b *Bridge) opMusicMute(req request) {
	b.musMu.Lock()
	b.musMuted = req.Muted
	player := b.musPlayer
	if req.Muted {
		b.musPlayer = nil
	}
	b.musMu.Unlock()
	if req.Muted && player != nil {
		player.Close()
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "muted": req.Muted})
}

func (b *Bridge) handleMusicSignal(sig chat.CallSignal) {
	switch sig.Action {
	case "music-request":
		b.mu.Lock()
		hosting := b.state == "hosting"
		b.mu.Unlock()
		if !hosting {
			return
		}
		b.musMu.Lock()
		if b.musPhase != "" && b.musPhase != "idle" {
			b.musMu.Unlock()
			b.sendCallSignal(sig.FromIP, "music-reject")
			return
		}
		b.musPhase = "requested"
		b.musPeerIP = sig.FromIP
		b.musPeerName = sig.FromName
		b.musMu.Unlock()
		b.emitMusicState("requested", "", sig.FromIP, sig.FromName, "")
	case "music-request-cancel":
		b.musMu.Lock()
		ok := b.musPhase == "requested" && b.musPeerIP == sig.FromIP
		b.musMu.Unlock()
		if ok {
			b.resetMusic("remote", false)
		}
	case "music-approve":
		b.musMu.Lock()
		ok := b.musPhase == "requesting" && b.musPeerIP == sig.FromIP
		if ok {
			b.musPhase = "approved"
		}
		b.musMu.Unlock()
		if ok {
			b.emitMusicState("approved", "", sig.FromIP, sig.FromName, "")
		}
	case "music-reject":
		b.musMu.Lock()
		ok := b.musPhase == "requesting" && b.musPeerIP == sig.FromIP
		b.musMu.Unlock()
		if ok {
			b.resetMusic("rejected", false)
		}
	case "music-start":
		b.musMu.Lock()
		if b.musPhase == "broadcasting" {
			b.musMu.Unlock()
			return
		}
		b.musPhase = "listening"
		b.musPeerIP = sig.FromIP
		b.musPeerName = sig.FromName
		b.musLastSeq = 0
		b.musMu.Unlock()
		b.emitMusicState("listening", "", sig.FromIP, sig.FromName, "")
		// 成员 DJ 的开播广播由 chat 层经主机自动转发给全员,这里不再重复转播。
	case "music-stop":
		b.musMu.Lock()
		phase := b.musPhase
		b.musMu.Unlock()
		if phase == "listening" {
			// DJ 的停止广播已由 chat 层经主机转发给全员,本地直接收尾即可。
			b.resetMusic("remote", false)
		} else if phase == "broadcasting" {
			// DJ 收到房主的切断:停播(不回发,房主已在收尾)。
			b.resetMusic("remote", false)
		}
	}
}

func (b *Bridge) sendMusicAU(pts int64, seq uint32, au []byte) error {
	b.mu.Lock()
	host, guest := b.host, b.guest
	b.mu.Unlock()
	if host != nil {
		return host.SendMusicAll(pts, seq, au)
	}
	if guest != nil {
		return guest.SendMusic(pts, seq, au)
	}
	return fmt.Errorf("不在房间中")
}

// broadcastLoop 解码本地文件 → 本地播放原件 + AAC 编码分发,按音频时钟节拍推进。
func (b *Bridge) broadcastLoop(path string, stop <-chan struct{}) {
	defer func() { _ = recover() }()
	src, err := music.Open(path)
	if err != nil {
		b.resetMusicErr("failed", false, err.Error())
		return
	}
	defer src.Close()
	enc, err := music.NewAACEncoder(music.SampleRate, music.Channels, 128000)
	if err != nil {
		b.resetMusicErr("failed", false, err.Error())
		return
	}
	defer enc.Close()
	player, _ := music.NewPlayer() // 本地播放失败不中断分发

	title := filepath.Base(path)
	b.musMu.Lock()
	b.musPhase = "broadcasting"
	b.musTitle = title
	b.musPlayer = player
	b.musMu.Unlock()
	b.sendCallSignal("", "music-start")
	b.emitMusicState("broadcasting", "", "", "", title)

	var pending []float32
	var samplePos int64
	var seq uint32
	start := time.Now()
	for {
		select {
		case <-stop:
			return
		default:
		}
		chunk, _, eof, err := src.ReadPCM()
		if err != nil {
			b.resetMusicErr("failed", true, err.Error())
			return
		}
		if len(chunk) > 0 {
			if player != nil {
				player.Enqueue(music.FloatToPCM16(chunk))
			}
			pending = append(pending, chunk...)
			for len(pending) >= music.FrameSamples*music.Channels {
				frame := append([]float32(nil), pending[:music.FrameSamples*music.Channels]...)
				pending = pending[music.FrameSamples*music.Channels:]
				aus, err := enc.Encode(frame)
				if err != nil {
					b.resetMusicErr("failed", true, err.Error())
					return
				}
				pts := samplePos * 10_000_000 / music.SampleRate
				for _, au := range aus {
					seq++
					if err := b.sendMusicAU(pts, seq, au); err != nil {
						b.resetMusicErr("failed", false, "")
						return
					}
				}
				samplePos += music.FrameSamples
			}
			// 节拍:发送进度对齐墙钟,落后就等,超前(解码跟不上)自然跳过等待。
			target := start.Add(time.Duration(samplePos) * time.Second / music.SampleRate)
			if d := time.Until(target); d > 0 {
				select {
				case <-stop:
					return
				case <-time.After(d):
				}
			}
		}
		if eof {
			if len(pending) > 0 {
				frame := make([]float32, music.FrameSamples*music.Channels)
				copy(frame, pending)
				if aus, err := enc.Encode(frame); err == nil {
					pts := samplePos * 10_000_000 / music.SampleRate
					for _, au := range aus {
						seq++
						_ = b.sendMusicAU(pts, seq, au)
					}
				}
			}
			b.resetMusic("local", true)
			return
		}
	}
}

// onMusicAU 是聆听端入口:解码 → 本地播放(缓冲由播放器队列吸收,丢旧不堆积)。
func (b *Bridge) onMusicAU(fromIP string, pts int64, seq uint32, au []byte) {
	defer func() { _ = recover() }()
	b.musMu.Lock()
	if b.musPhase != "listening" {
		b.musMu.Unlock()
		return
	}
	if b.musLastSeq != 0 && seq <= b.musLastSeq {
		b.musMu.Unlock()
		return
	}
	b.musLastSeq = seq
	if b.musPeerIP == "" {
		b.musPeerIP = fromIP
	}
	muted := b.musMuted
	dec := b.musDec
	failed := b.musDecFail
	b.musMu.Unlock()
	if muted || failed {
		return
	}
	if dec == nil {
		d2, err := music.NewAACDecoder()
		if err != nil {
			b.musMu.Lock()
			b.musDecFail = true
			b.musMu.Unlock()
			b.resetMusicErr("failed", true, err.Error())
			return
		}
		dec = d2
		b.musMu.Lock()
		if b.musDec == nil {
			b.musDec = dec
		} else {
			dec = b.musDec
			d2.Close()
		}
		b.musMu.Unlock()
	}
	pcm, err := dec.Decode(au)
	if err != nil || len(pcm) == 0 {
		return
	}
	b.musMu.Lock()
	player := b.musPlayer
	if player == nil && !b.musMuted {
		if p2, perr := music.NewPlayer(); perr == nil {
			player = p2
			b.musPlayer = p2
		}
	}
	b.musMu.Unlock()
	if player != nil {
		player.Enqueue(music.FloatToPCM16(pcm))
	}
}

func (b *Bridge) opCallHangup(req request) {
	b.mu.Lock()
	mgr := b.chat
	b.mu.Unlock()
	b.callMu.Lock()
	defer b.callMu.Unlock()
	if b.callPhase != "idle" {
		peer := b.callPeerIP
		if mgr != nil && peer != "" {
			_ = mgr.SendCall(peer, "hangup")
		}
		b.stopRingTimerLocked()
		b.stopVoiceLocked()
		b.callPhase = "idle"
		b.callPeerIP = ""
		b.callPeerName = ""
		b.emitCallStateLocked("ended", "local", "")
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "ended"})
}

func (b *Bridge) opCallMute(req request) {
	if b.voice != nil {
		b.voice.SetMuted(req.Muted)
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "muted": req.Muted})
}

// vcMemberListLocked 持 vcMu 时取频道成员列表。
func (b *Bridge) vcMemberListLocked() []string {
	out := make([]string, 0, len(b.vcMembers))
	for ip := range b.vcMembers {
		out = append(out, ip)
	}
	sort.Strings(out)
	return out
}

// vcPeersLocked 持 vcMu 时取频道内除自己外的成员(语音播放白名单)。
func (b *Bridge) vcPeersLocked(selfIP string) []string {
	out := []string{}
	for ip := range b.vcMembers {
		if ip != selfIP {
			out = append(out, ip)
		}
	}
	return out
}

func (b *Bridge) applyAudioDevs(req request) {
	b.callMu.Lock()
	defer b.callMu.Unlock()
	if req.InDev != nil {
		b.audioInID = *req.InDev
	}
	if req.OutDev != nil {
		b.audioOutID = *req.OutDev
	}
	if req.Gate != nil && b.voice != nil {
		b.voice.SetGate(*req.Gate)
	}
}

// opSetRequireApproval 房主开关入房审批(本场会话级)。
func (b *Bridge) opSetRequireApproval(req request) {
	b.mu.Lock()
	host, state := b.host, b.state
	if state == "hosting" && host != nil {
		b.requireApproval = req.Enabled
	}
	b.mu.Unlock()
	if state != "hosting" || host == nil {
		b.errID(req.ID, "只有房主可以设置入房审批")
		return
	}
	host.SetRequireApproval(req.Enabled)
	b.send(map[string]any{"type": "ok", "id": req.ID, "enabled": req.Enabled})
}

// opApprovals 列出待批准的入房请求(房主审批面板轮询)。
func (b *Bridge) opApprovals(req request) {
	b.mu.Lock()
	host, state := b.host, b.state
	b.mu.Unlock()
	list := []mesh.PendingInfo{}
	if state == "hosting" && host != nil {
		list = host.PendingApprovals()
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "list": list, "requireApproval": b.requireApprovalLocked()})
}

func (b *Bridge) requireApprovalLocked() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.requireApproval
}

// opApproveJoin 房主批准/拒绝一条入房请求。
func (b *Bridge) opApproveJoin(req request) {
	b.mu.Lock()
	host, state := b.host, b.state
	b.mu.Unlock()
	if state != "hosting" || host == nil {
		b.errID(req.ID, "只有房主可以审批入房")
		return
	}
	host.Approve(req.Pub, req.Accept)
	b.send(map[string]any{"type": "ok", "id": req.ID, "pub": req.Pub, "accept": req.Accept})
}

// opChatRecall 请求撤回自己的一条消息(按原投递范围转发撤回信令)。
func (b *Bridge) opChatRecall(req request) {
	b.mu.Lock()
	mgr := b.chat
	self := b.selfIPLocked()
	b.mu.Unlock()
	if mgr == nil {
		b.errID(req.ID, "未在房间中")
		return
	}
	if err := mgr.SendRecall(req.To, req.MsgID); err != nil {
		b.errID(req.ID, "撤回失败: %v", err)
		return
	}
	b.send(map[string]any{
		"type": "event", "name": "chat-recall",
		"id": req.MsgID, "from": self, "to": req.To,
	})
	b.send(map[string]any{"type": "ok", "id": req.ID})
}

// opVoiceChannel 加入/离开群语音频道。
func (b *Bridge) opVoiceChannel(req request) {
	b.mu.Lock()
	mgr, state, host := b.chat, b.state, b.host
	self := b.selfIPLocked()
	b.mu.Unlock()
	if mgr == nil || state == "idle" {
		b.errID(req.ID, "未在房间中")
		return
	}
	b.vcMu.Lock()
	selfIn := b.voiceChannel
	b.vcMu.Unlock()
	if !req.Join {
		if !selfIn {
			b.send(map[string]any{"type": "ok", "id": req.ID, "state": "ended"})
			return
		}
		_ = mgr.SendCall("", "channel-leave")
		if state == "hosting" && host != nil {
			host.SetVoiceChannelMember(self, false)
		}
		if b.voice != nil {
			b.voice.Stop()
		}
		b.vcMu.Lock()
		b.voiceChannel = false
		b.vcMembers = map[string]bool{}
		b.vcMu.Unlock()
		b.send(map[string]any{"type": "event", "name": "voice-channel", "left": self, "members": []string{}})
		b.send(map[string]any{"type": "ok", "id": req.ID, "state": "ended"})
		return
	}
	if selfIn {
		b.vcMu.Lock()
		members := b.vcMemberListLocked()
		b.vcMu.Unlock()
		b.send(map[string]any{"type": "ok", "id": req.ID, "state": "channel", "members": members})
		return
	}
	b.callMu.Lock()
	busy := b.callPhase != "" && b.callPhase != "idle"
	b.callMu.Unlock()
	if busy {
		b.errID(req.ID, "已有通话进行中")
		return
	}
	b.applyAudioDevs(req)
	peers := []string{}
	for _, ip := range req.Peers {
		if ip != "" && ip != self {
			peers = append(peers, ip)
		}
	}
	if b.voice == nil {
		b.voice = voice.New(b.sendVoiceFrame)
	}
	b.callMu.Lock()
	inID, outID := b.audioInID, b.audioOutID
	b.callMu.Unlock()
	if err := b.voice.StartChannel(peers, inID, outID); err != nil {
		b.errID(req.ID, "打开音频设备失败: %v", err)
		return
	}
	b.vcMu.Lock()
	b.voiceChannel = true
	if b.vcMembers == nil {
		b.vcMembers = map[string]bool{}
	}
	for _, ip := range req.Peers {
		if ip != "" {
			b.vcMembers[ip] = true
		}
	}
	b.vcMembers[self] = true
	members := b.vcMemberListLocked()
	b.vcMu.Unlock()
	if state == "hosting" && host != nil {
		host.SetVoiceChannelMember(self, true)
	}
	_ = mgr.SendCall("", "channel-join")
	b.send(map[string]any{"type": "event", "name": "voice-channel", "joined": self, "members": members})
	b.send(map[string]any{"type": "ok", "id": req.ID, "state": "channel", "members": members})
}

// opVoiceSpeaking 回报最近有发声的对端列表、各自电平与本机电平(说话指示轮询)。
func (b *Bridge) opVoiceSpeaking(req request) {
	speaking := []string{}
	levels := map[string]float64{}
	selfLevel := 0.0
	if b.voice != nil {
		speaking = b.voice.Speaking()
		levels = b.voice.Levels()
		selfLevel = b.voice.SelfLevel()
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "speaking": speaking, "levels": levels, "selfLevel": selfLevel})
}

// opCallGate 开关噪声门(通话中从设置页切换时用)。
func (b *Bridge) opCallGate(req request) {
	if b.voice != nil {
		b.voice.SetGate(req.Enabled)
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "gate": req.Enabled})
}

// opAudioDevices 列出系统录音/放音设备。
func (b *Bridge) opAudioDevices(req request) {
	ins, outs := voice.ListDevices()
	b.send(map[string]any{"type": "ok", "id": req.ID, "ins": ins, "outs": outs})
}

// opDiagnostics 一键自检:权限、端口绑定、公网映射与到成员的往返/丢包。
func (b *Bridge) opDiagnostics(req request) {
	b.mu.Lock()
	state, self, host, guest := b.state, b.self, b.host, b.guest
	b.mu.Unlock()

	diag := map[string]any{
		"version":    bridgeVersion,
		"admin":      elevate.Admin(),
		"canElevate": elevate.Available(),
		"state":      state,
		"self":       self,
		"bindOk":     diagBindOk(),
		"stunOk":     false,
		"stunAddr":   "",
		"stunMs":     int64(0),
		"members":    []any{},
	}
	server := req.Server
	if server == "" {
		server = "stun.cloudflare.com:3478"
	}
	if norm, err := stun.NormalizeServer(server); err == nil {
		start := time.Now()
		if addr, perr := stun.Probe(norm, 3*time.Second); perr == nil {
			diag["stunOk"] = true
			diag["stunAddr"] = addr.String()
			diag["stunMs"] = time.Since(start).Milliseconds()
		}
	}
	type probeFn func() (time.Duration, error)
	measure := func(fn probeFn) (int64, int) {
		okCount := 0
		var total time.Duration
		for i := 0; i < 3; i++ {
			if d, err := fn(); err == nil {
				okCount++
				total += d
			}
		}
		if okCount == 0 {
			return 0, 100
		}
		return total.Milliseconds() / int64(okCount), (3 - okCount) * 100 / 3
	}
	members := []any{}
	if state == "hosting" && host != nil {
		for _, m := range host.Members() {
			ip := m.IP
			ms, loss := measure(func() (time.Duration, error) {
				return host.ProbeMemberTimeout(ip, 900*time.Millisecond)
			})
			members = append(members, map[string]any{"ip": ip, "name": m.Name, "ms": ms, "loss": loss})
		}
	} else if state == "joined" && guest != nil {
		ms, loss := measure(func() (time.Duration, error) {
			return guest.Probe("", 900*time.Millisecond)
		})
		members = append(members, map[string]any{
			"ip": guest.HostIP().String(), "name": guest.HostName(), "ms": ms, "loss": loss,
		})
	}
	diag["members"] = members
	b.send(map[string]any{"type": "ok", "id": req.ID, "diag": diag})
}

func diagBindOk() bool {
	pc, err := net.ListenUDP("udp", &net.UDPAddr{Port: 0})
	if err != nil {
		return false
	}
	_ = pc.Close()
	return true
}

func (b *Bridge) isMutedIP(ip string) bool {
	b.muteMu.Lock()
	defer b.muteMu.Unlock()
	return b.muted[ip]
}

// opKickMember 房主把成员移出房间;rotate 为真时同时更换房间码,被踢者无法用旧码再进。
func (b *Bridge) opKickMember(req request) {
	b.mu.Lock()
	host, mgr, state := b.host, b.chat, b.state
	b.mu.Unlock()
	if state != "hosting" || host == nil {
		b.errID(req.ID, "只有房主可以移出成员")
		return
	}
	name, err := host.KickMember(req.Peer)
	if err != nil {
		b.errID(req.ID, "移出成员失败: %v", err)
		return
	}
	if mgr != nil {
		mgr.ClosePeer(req.Peer)
	}
	fields := map[string]any{
		"type": "event", "name": "member-kicked",
		"peer": req.Peer, "peerName": name, "rotated": false,
	}
	reply := map[string]any{"type": "ok", "id": req.ID, "peer": req.Peer, "peerName": name, "rotated": false}
	if req.Rotate {
		newCode, genErr := room.NewCode()
		if genErr == nil {
			host.SetPSK(room.Normalize(newCode))
			b.mu.Lock()
			b.code = newCode
			roomName, listenPort := b.roomName, b.listenPort
			if b.discA != nil {
				b.discA.Close()
				b.discA = nil
			}
			if a, aerr := disc.Announce(disc.AnnounceConfig{
				Name:    roomName,
				Code:    newCode,
				Port:    listenPort,
				Members: func() int { return len(host.Members()) + 1 },
			}); aerr == nil {
				b.discA = a
			}
			b.mu.Unlock()
			fields["rotated"] = true
			fields["code"] = room.Display(newCode)
			reply["rotated"] = true
			reply["code"] = room.Display(newCode)
		}
	}
	b.send(fields)
	b.send(reply)
}

// opMuteMember 房主禁言/解除禁言某成员(拦截其聊天转发与语音)。
func (b *Bridge) opMuteMember(req request) {
	b.mu.Lock()
	host, mgr, state := b.host, b.chat, b.state
	b.mu.Unlock()
	if state != "hosting" || host == nil {
		b.errID(req.ID, "只有房主可以禁言成员")
		return
	}
	b.muteMu.Lock()
	if b.muted == nil {
		b.muted = map[string]bool{}
	}
	if req.Muted {
		b.muted[req.Peer] = true
	} else {
		delete(b.muted, req.Peer)
	}
	b.muteMu.Unlock()
	host.SetMutedMember(req.Peer, req.Muted)
	if mgr != nil {
		mgr.BroadcastRoster()
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "peer": req.Peer, "muted": req.Muted})
}

// opStun 从房间自身的 UDP 套接字探测公网映射;只有开房后套接字才存在。
// 探测是一次用户显式动作,不做后台轮询。
func (b *Bridge) opStun(req request) {
	b.mu.Lock()
	host, state := b.host, b.state
	b.mu.Unlock()
	if state != "hosting" || host == nil {
		b.errID(req.ID, "只有开房后才能探测公网地址")
		return
	}
	addr, err := host.ProbeSTUN(req.Server, 4*time.Second)
	if err != nil {
		b.errID(req.ID, "探测公网地址失败: %v", err)
		return
	}
	b.send(map[string]any{"type": "ok", "id": req.ID, "ip": addr.IP.String(), "port": addr.Port})
}

// opTestStun 用独立套接字试连 STUN 服务器,供设置页在保存前验证。
// 不需要房间,也不需要管理员权限;失败不改动任何设置。
func (b *Bridge) opTestStun(req request) {
	server, err := stun.NormalizeServer(req.Server)
	if err != nil {
		b.errID(req.ID, "%v", err)
		return
	}
	addr, err := stun.Probe(server, 5*time.Second)
	if err != nil {
		b.errID(req.ID, "测试 STUN 服务器失败: %v", err)
		return
	}
	b.send(map[string]any{
		"type":   "ok",
		"id":     req.ID,
		"server": server,
		"ip":     addr.IP.String(),
		"port":   addr.Port,
	})
}

// roomDown 房间因内部错误终止:打扫并广播事件;stop 已打扫时静默。
func (b *Bridge) roomDown(message string) {
	b.mu.Lock()
	if b.state == "idle" {
		b.mu.Unlock()
		return
	}
	b.teardownLocked()
	b.startDiscoveryLocked()
	b.mu.Unlock()
	b.send(map[string]any{"type": "event", "name": "room-down", "message": message})
}

// teardownLocked 关闭房间连接与网卡,状态回 idle;须持 b.mu。
func (b *Bridge) teardownLocked() {
	// 先撤语音路由快照:采集回调只读该快照,不碰 b.mu,停设备时不会互等。
	b.setRoute(nil, nil)
	// 通话与聊天先停(须在关流之前):停音频、停响铃计时、撤语音接收。
	b.callMu.Lock()
	if b.callTimer != nil {
		b.callTimer.Stop()
		b.callTimer = nil
	}
	b.callPhase = "idle"
	b.callPeerIP = ""
	b.callPeerName = ""
	b.callMu.Unlock()
	b.vcMu.Lock()
	b.voiceChannel = false
	b.vcMembers = map[string]bool{}
	b.vcMu.Unlock()
	b.requireApproval = false // teardownLocked 调用方已持有 b.mu
	b.resetScreen("local", false, "")
	if b.voice != nil {
		b.voice.Stop()
	}
	if b.chat != nil {
		b.chat.Close()
		b.chat = nil
	}
	b.resetMusic("local", false)
	if b.host != nil {
		b.host.SetMusicSink(nil)
		b.host.SetScreenSink(nil)
		b.host.SetVoiceSink(nil)
		b.host.ClearVoicePair(b.selfIPLocked())
	}
	if b.guest != nil {
		b.guest.SetMusicSink(nil)
		b.guest.SetScreenSink(nil)
		b.guest.SetVoiceSink(nil)
	}
	b.roomName = ""
	b.muteMu.Lock()
	b.muted = nil
	b.muteMu.Unlock()
	if b.xfer != nil {
		b.xfer.Close()
		b.xfer = nil
	}
	if b.listenPort > 0 {
		_ = closeFirewall(b.listenPort)
		b.listenPort = 0
	}
	if b.discA != nil {
		b.discA.Close()
		b.discA = nil
	}
	if b.host != nil {
		b.host.Close()
		b.host = nil
	}
	if b.guest != nil {
		b.guest.Close()
		b.guest = nil
	}
	if b.dev != nil {
		b.dev.Close()
		b.dev = nil
	}
	b.state = "idle"
	b.code = ""
	b.self = ""
}

// packetSender / packetReceiver 是主机与成员共用的转发接口。
type (
	packetSender   interface{ Send(pkt []byte) error }
	packetReceiver interface{ Recv() ([]byte, error) }
)

// localSource 把主机的本机交付队列适配成接收器:泵只认 Recv。
type localSource struct {
	ch   <-chan []byte
	done <-chan struct{}
}

func (s localSource) Recv() ([]byte, error) {
	select {
	case pkt := <-s.ch:
		return pkt, nil
	case <-s.done:
		return nil, fmt.Errorf("房间已结束")
	}
}

// pumpOut 从网卡读 IP 包送入房间。
func (b *Bridge) pumpOut(dev tun.Device, to packetSender) {
	for {
		pkt, err := dev.Read()
		if err != nil {
			b.roomDown(fmt.Sprintf("网卡读取结束: %v", err))
			return
		}
		if err := to.Send(pkt); err != nil {
			b.roomDown(fmt.Sprintf("房间发送结束: %v", err))
			return
		}
	}
}

// pumpIn 从房间收 IP 包,注入本机协议栈。
func (b *Bridge) pumpIn(dev tun.Device, from packetReceiver) {
	for {
		pkt, err := from.Recv()
		if err != nil {
			if errors.Is(err, mesh.ErrKicked) {
				b.roomDown("已被房主移出房间")
			} else {
				b.roomDown(fmt.Sprintf("房间接收结束: %v", err))
			}
			return
		}
		if err := dev.Write(pkt); err != nil {
			b.roomDown(fmt.Sprintf("网卡写入结束: %v", err))
			return
		}
	}
}
