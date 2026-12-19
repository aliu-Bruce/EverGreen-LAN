// Package mesh 实现多成员的加密星型局域网。
// 原则:主机持房间码(预共享密钥)与地址池;成员身份是公钥,地址变化自动跟随;
// 一个数据报一帧;广播与组播向全房间洪水;转发只看 IP 头的目的地址,不解释内容。
package mesh

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"eglan/internal/crypto"
	"eglan/internal/stream"
	"eglan/internal/stun"
)

// 帧魔数取 7~8 字节,远长于常见前缀,避免与真实 IP 包撞形:
// 控制帧长度(7/13 字节)都小于最小 IPv4 包(20 字节),数据帧不会误判成控制帧。
const (
	helloMagic  = "EGLANH1" // 成员 → 主机(明文):公钥 + 名字
	replyMagic  = "EGLANH2" // 主机 → 成员(明文):公钥 + 名字
	readyMagic  = "EGLANR1" // 成员 → 主机(加密):入房证明,凭房间码才造得出
	assignMagic = "EGLANA1" // 主机 → 成员(加密):分配的隧道地址
	leaveMagic  = "EGLANE1" // 成员 → 主机(加密):离房,撤销已分配的地址与名册记录
	kickMagic   = "EGLANK1" // 主机 → 成员(加密):被房主移出房间,成员据此收尾退出
	// 延迟探测与语音帧同为加密短帧;ping/pong 长度固定 19 字节(< 最小 IP 包),
	// 语音帧带独立魔数前缀,在 IP 转发之前识别。
	pingMagic   = "EGLANQ1" // 探测请求:nonce(8) + 目标隧道地址(4,零地址=探测主机自身)
	pongMagic   = "EGLANP2" // 探测回音:nonce(8) + 回音方隧道地址(4)
	rejectMagic = "EGLANJ2" // 主机 → 成员(加密):入房审批被拒绝
	voiceMagic  = "EGV1"    // 语音帧:发送方地址(4) + 序号(2) + μ-law 音频
	screenMagic = "EGS1"    // 屏幕分片帧:发送方(4) + 接收方(4) + 帧号(4) + 分片序(2) + 分片数(2) + 模式(1) + 分片
	musicMagic  = "EGM1"    // 音乐帧:发送方(4) + 时间戳(8,100ns) + 序号(4) + AAC 访问单元
	// 成员间直连控制帧(均在与主机的加密会话内,序号类按长度精确匹配):
	dirInfoMagic  = "EGLDIR1"  // 主机→成员:对端信息 = 隧道IP(4)+公钥(32)+公网地址IP(4)+端口(2)
	dirReadyMagic = "EGLDRED1" // 成员→主机:直连探测已通 = 对端隧道IP(4)
	dirUpMagic    = "EGLDIRU1" // 主机→成员:直连对已激活 = 对端隧道IP(4)
	dirDownMagic  = "EGLDIRX1" // 双向:直连断开 = 对端隧道IP(4)
	dirProbeMagic = "EGLDPNG1" // 直连探测(直连会话内加密):nonce(8)+零地址(4)
	dirPongMagic  = "EGLDPONG" // 探测回音(直连会话内加密):nonce(8)+零地址(4)

	pingTimeout = 2500 * time.Millisecond
	// 成员心跳与陈旧清理:成员每 5 秒发一次探测帧保活,主机 25 秒无任何帧即判离线。
	heartbeatInterval = 5 * time.Second
	memberStaleAfter  = 25 * time.Second

	nameMax    = 32
	pendingTTL = 10 * time.Second
	pendingCap = 8
)

// MemberInfo 是在房成员的对外快照,供界面与日志展示;JSON 名即为协议字段。
type MemberInfo struct {
	Name  string `json:"name"`
	IP    string `json:"ip"`
	Pub   string `json:"pub"`
	Muted bool   `json:"muted"`
	// Tx/Rx 是该成员的累计流量(加密通道里的明文负载字节):
	// Tx 为该成员发出的,Rx 为该成员收到的。均为会话累计值。
	Tx int64 `json:"tx"`
	Rx int64 `json:"rx"`
	// Direct 为真表示与该成员之间走直连路径(主机行恒为真:成员↔主机本就是直达 socket)。
	Direct bool `json:"direct"`
}

// ErrKicked 表示成员已被房主移出房间(Guest.Recv 收到踢出帧后返回)。
var ErrKicked = errors.New("mesh: 已被房主移出房间")

// clipName 截断超长名字并保持 UTF-8 完整。
func clipName(name string) string {
	name = strings.TrimSpace(name)
	for len(name) > nameMax {
		name = name[:len(name)-1]
	}
	for len(name) > 0 && !utf8.ValidString(name) {
		name = name[:len(name)-1]
	}
	return name
}

// packHello 打包握手帧:魔数 + 32 字节公钥 + 1 字节名字长 + 名字。
func packHello(magic string, pub []byte, name string) []byte {
	b := make([]byte, 0, len(magic)+33+len(name))
	b = append(b, magic...)
	b = append(b, pub...)
	b = append(b, byte(len(name)))
	b = append(b, name...)
	return b
}

// parseHello 解析握手帧;名字长度不符即拒绝。
func parseHello(frame []byte, magic string) (pub []byte, name string, ok bool) {
	base := len(magic)
	if len(frame) < base+33 || string(frame[:base]) != magic {
		return nil, "", false
	}
	nl := int(frame[base+32])
	if nl > nameMax || len(frame) < base+33+nl {
		return nil, "", false
	}
	return frame[base : base+32], string(frame[base+33 : base+33+nl]), true
}

// cloneAddr 复制对端地址,避免引用读缓冲里的临时对象。
func cloneAddr(a *net.UDPAddr) *net.UDPAddr {
	return &net.UDPAddr{IP: append(net.IP(nil), a.IP...), Port: a.Port, Zone: a.Zone}
}

// Bind 只绑定 UDP 端口,不参与组网;需要先拿到端口号的调用方先 Bind 再 NewHostOn。
func Bind(port int) (*net.UDPConn, error) {
	return net.ListenUDP("udp", &net.UDPAddr{Port: port})
}

// ------------------------------------------------------------
// 成员一端:Guest
// ------------------------------------------------------------

// Guest 是房间里普通成员的一端:与主机一条加密通道,包都经主机中转。
type Guest struct {
	pc          *net.UDPConn
	remote      *net.UDPAddr
	sess        *crypto.Session
	pub         []byte
	hostName    string
	selfNet     *net.IPNet
	flow        *stream.Session
	pingMu      sync.Mutex
	pingPending map[[8]byte]chan struct{}

	outBytes atomic.Int64 // 本端发出(去往主机)
	inBytes  atomic.Int64 // 本端收到(来自主机)

	voiceMu   sync.RWMutex
	voiceSink func(fromIP string, seq uint16, audio []byte)
	scrMu     sync.RWMutex
	scrSink   func(fromIP string, frameID uint32, fragIdx, fragCnt int, mode byte, chunk []byte)
	musMu     sync.RWMutex
	musSink   func(fromIP string, pts int64, seq uint32, au []byte)
	hbStop    chan struct{}

	// 与主机通道的收包已拆成 hostLoop 独占读 socket,IP 包统一进 inq,
	// 直连 socket 的包也汇入同一队列,Recv 只从队列里取。
	id                *crypto.Identity
	psk               []byte
	inq               chan []byte
	recvErr           error
	directsMu         sync.Mutex
	directs           map[string]*directLink
	directStreamFn    func(peerIP string, sess *stream.Session) // 直连会话已建(桥接层挂接受循环)
	directActivatedFn func(peerIP string)                       // 直连被主机激活(桥接层切换既有流)
	closeOnce         sync.Once
}

// DialGuest 向主机发起加入:握手 → 入房证明 → 领取地址。
// 握手与证明都按固定间隔重发:单个数据报在网络上就是可能丢的。
func DialGuest(addr string, psk []byte, id *crypto.Identity, name string, timeout time.Duration) (*Guest, error) {
	raddr, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, fmt.Errorf("mesh: 主机地址无效 %q: %w", addr, err)
	}
	pc, err := net.ListenUDP("udp", nil)
	if err != nil {
		return nil, fmt.Errorf("mesh: 打开本地端口失败: %w", err)
	}
	_ = pc.SetReadBuffer(4 << 20)
	_ = pc.SetWriteBuffer(4 << 20)
	deadline := time.Now().Add(timeout)
	if timeout == 0 {
		deadline = time.Now().Add(time.Hour)
	}
	hello := packHello(helloMagic, id.Pub, clipName(name))
	buf := make([]byte, 65535)

	// 阶段一:重复握手直到主机应答
	var hpub []byte
	var from *net.UDPAddr
	var hostName string
	for {
		attempt := min(2*time.Second, time.Until(deadline))
		if attempt <= 0 {
			pc.Close()
			return nil, fmt.Errorf("mesh: 等待主机应答超时(地址不通或房间码不对)")
		}
		if _, err := pc.WriteToUDP(hello, raddr); err != nil {
			pc.Close()
			return nil, fmt.Errorf("mesh: 发送握手失败: %w", err)
		}
		_ = pc.SetReadDeadline(time.Now().Add(attempt))
		n, rep, err := pc.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		pub, hname, ok := parseHello(buf[:n], replyMagic)
		if !ok {
			continue // 无关流量
		}
		hpub, from, hostName = pub, rep, hname
		break
	}
	sess, err := crypto.Exchange(id, hpub, true, psk)
	if err != nil {
		pc.Close()
		return nil, err
	}

	// 阶段二:重复入房证明直到拿到地址;主机对重复证明幂等重发
	for {
		attempt := min(2*time.Second, time.Until(deadline))
		if attempt <= 0 {
			// 主机可能已收到证明并分配了地址,只是回包丢了;先撤销登记。
			_, _ = pc.WriteToUDP(sess.Seal([]byte(leaveMagic)), from)
			pc.Close()
			return nil, fmt.Errorf("mesh: 等待地址分配超时(房间码不对或主机已满)")
		}
		if _, err := pc.WriteToUDP(sess.Seal([]byte(readyMagic)), from); err != nil {
			pc.Close()
			return nil, fmt.Errorf("mesh: 发送入房证明失败: %w", err)
		}
		_ = pc.SetReadDeadline(time.Now().Add(attempt))
		n, _, err := pc.ReadFromUDP(buf)
		if err != nil {
			continue
		}
		payload, err := sess.Open(buf[:n])
		if err != nil {
			continue
		}
		if isReject(payload) {
			pc.Close()
			return nil, fmt.Errorf("mesh: 房主拒绝了加入请求")
		}
		ip, prefix, ok := parseAssign(payload)
		if !ok {
			continue
		}
		_ = pc.SetDeadline(time.Time{})
		cloneIP := append(net.IP(nil), ip...)
		g := &Guest{
			pc: pc, remote: cloneAddr(from), sess: sess,
			pub:         append([]byte(nil), hpub...),
			hostName:    clipName(hostName),
			pingPending: map[[8]byte]chan struct{}{},
			hbStop:      make(chan struct{}),
			selfNet:     &net.IPNet{IP: cloneIP, Mask: net.CIDRMask(prefix, 32)},
			id:          id,
			psk:         append([]byte(nil), psk...),
			inq:         make(chan []byte, 1024),
			directs:     map[string]*directLink{},
		}
		g.flow = stream.NewSession(guestFlow{g})
		go g.hostLoop()
		return g, nil
	}
}

// guestFlow 把流帧封进主机通道;目标固定是主机,忽略 dst。
type guestFlow struct{ g *Guest }

func (d guestFlow) Deliver(_ net.IP, data []byte) error { return d.g.Send(data) }

// Flow 返回成员侧的可靠流集合,供文件传输与插件宿主使用。
func (g *Guest) Flow() *stream.Session { return g.flow }

// Stats 返回本端与主机之间的累计流量(发出/收到,明文负载字节)。
func (g *Guest) Stats() (tx, rx int64) {
	return g.outBytes.Load(), g.inBytes.Load()
}

// Send 投递一个 IP 包:已有激活直连的成员走直连 socket,其余经主机中转;
// 流帧(首字节 <0x40)不走 IP 目的解析,恒走主机(可靠流只在主机中继上成立)。
func (g *Guest) Send(pkt []byte) error {
	if len(pkt) >= 20 && pkt[0]>>4 == 4 {
		dst := net.IP(pkt[16:20]).String()
		if link := g.directLinkFor(dst); link != nil && link.activated.Load() {
			_, _ = g.pc.WriteToUDP(link.sess.Seal(pkt), link.remoteAddr())
			g.outBytes.Add(int64(len(pkt)))
			return nil
		}
	}
	if _, err := g.pc.WriteToUDP(g.sess.Seal(pkt), g.remote); err != nil {
		return fmt.Errorf("mesh: 发送失败: %w", err)
	}
	g.outBytes.Add(int64(len(pkt)))
	return nil
}

// hostLoop 独占读主机 socket:控制帧就地处理,IP 包入队;Recv 只从队列取(直连包同样入队)。
func (g *Guest) hostLoop() {
	buf := make([]byte, 65535)
	for {
		n, from, err := g.pc.ReadFromUDP(buf)
		if err != nil {
			g.recvErr = fmt.Errorf("mesh: 接收失败: %w", err)
			close(g.inq)
			return
		}
		payload, err := g.sess.Open(buf[:n])
		if err != nil {
			// 不是主机发的:可能是某条直连的对端(同一 socket 复用,按会解读包)。
			if g.tryDirectPayload(buf[:n], from) {
				continue
			}
			continue // 噪声或伪造帧
		}
		g.inBytes.Add(int64(len(payload)))
		if g.handleHostPayload(payload) {
			return // 被踢出:recvErr 已置、inq 已关
		}
	}
}

// handleHostPayload 处理一条主机通道解出的负载;返回 true 表示应停止收包循环(被踢)。
func (g *Guest) handleHostPayload(payload []byte) bool {
	if isAssign(payload) {
		return false // 主机幂等重发,首帧分配在握手内已消费
	}
	if isKick(payload) {
		g.recvErr = ErrKicked
		close(g.inq)
		return true
	}
	if peerIP, pub, addr, ok := parseDirInfo(payload); ok {
		g.startDirect(peerIP, pub, addr)
		return false
	}
	if peerIP, ok := parseDirCtrl(payload, dirUpMagic); ok {
		g.activateDirect(peerIP)
		return false
	}
	if peerIP, ok := parseDirCtrl(payload, dirDownMagic); ok {
		g.teardownDirect(peerIP, false)
		return false
	}
	if nonce, targetIP, ok := parsePing(payload, pingMagic); ok {
		// 主机转来的探测:目标是本机才回音。
		if targetIP.Equal(g.selfNet.IP) {
			_, _ = g.pc.WriteToUDP(g.sess.Seal(packPing(pongMagic, nonce, g.selfNet.IP)), g.remote)
		}
		return false
	}
	if nonce, _, ok := parsePing(payload, pongMagic); ok {
		g.signalPing(nonce)
		return false
	}
	if fromIP, pts, seq, au, ok := parseMusic(payload); ok {
		g.musMu.RLock()
		sink := g.musSink
		g.musMu.RUnlock()
		if sink != nil {
			sink(fromIP.String(), pts, seq, append([]byte(nil), au...))
		}
		return false
	}
	if fromIP, receiverIP, fid, idx, cnt, mode, chunk, ok := parseScreen(payload); ok {
		_ = receiverIP // 成员侧收到的帧接收方必是本机(主机已按帧头投递)
		g.scrMu.RLock()
		sink := g.scrSink
		g.scrMu.RUnlock()
		if sink != nil {
			sink(fromIP.String(), fid, idx, cnt, mode, append([]byte(nil), chunk...))
		}
		return false
	}
	if fromIP, seq, audio, ok := parseVoice(payload); ok {
		g.voiceMu.RLock()
		sink := g.voiceSink
		g.voiceMu.RUnlock()
		if sink != nil {
			sink(fromIP, seq, append([]byte(nil), audio...))
		}
		return false
	}
	if len(payload) > 0 && payload[0] < 0x40 {
		g.flow.Dispatch(g.hostTunnelIP(), payload)
		return false // 流帧交给可靠流层,不当作 IP 包
	}
	select {
	case g.inq <- payload:
	default: // 队列满即丢(转发不该被慢消费方堵住)
	}
	return false
}

// Recv 取一个来自房间的 IP 包(主机通道或直连汇入同一队列);无效帧与重复分配帧在上游已丢弃。
func (g *Guest) Recv() ([]byte, error) {
	pkt, ok := <-g.inq
	if !ok {
		if g.recvErr != nil {
			return nil, g.recvErr
		}
		return nil, fmt.Errorf("mesh: 连接已关闭")
	}
	return pkt, nil
}

// ---- 成员间直连 ----
// 主机在成员入房时互发对方公钥与公网地址,双方各自建直连 socket 互相探测打洞;
// 两边都探通后向主机报告就绪,主机确认后通知双方改走直连并停止中继该对流量。

type directLink struct {
	peerIP    net.IP
	sess      *crypto.Session
	flow      *stream.Session // 端到端可靠流(仅直连激活后供聊天/文件私聊使用,房主看不见内容)
	pc        *net.UDPConn    // 与主机通道共用同一 socket(打洞必须同一本地端口),teardown 不关它
	remoteMu  sync.Mutex
	remote    *net.UDPAddr
	activated atomic.Bool
	upCh      chan struct{}
	stopCh    chan struct{}
	closeOnce sync.Once

	probeMu     sync.Mutex
	probeNonce  [8]byte
	probeSentAt time.Time
	firstPong   bool
	lastPongNs  atomic.Int64
}

func (l *directLink) remoteAddr() *net.UDPAddr {
	l.remoteMu.Lock()
	defer l.remoteMu.Unlock()
	return l.remote
}

func (g *Guest) directLinkFor(ip string) *directLink {
	g.directsMu.Lock()
	defer g.directsMu.Unlock()
	return g.directs[ip]
}

// HasDirect 报告与指定隧道 IP 的直连是否已激活(界面名册展示用)。
func (g *Guest) HasDirect(peerIP string) bool {
	l := g.directLinkFor(peerIP)
	return l != nil && l.activated.Load()
}

// directFlow 是直连会话的传输层:把流帧用配对会话加密后从同一 socket 发给对端。
type directFlow struct {
	g *Guest
	l *directLink
}

func (d directFlow) Deliver(dst net.IP, data []byte) error {
	if dst == nil || !dst.Equal(d.l.peerIP) {
		return stream.ErrNoRoute
	}
	_, err := d.g.pc.WriteToUDP(d.l.sess.Seal(data), d.l.remoteAddr())
	return err
}

func (g *Guest) startDirect(peerIP net.IP, pub []byte, pubAddr *net.UDPAddr) {
	if peerIP == nil || g.selfNet == nil || peerIP.Equal(g.selfNet.IP) {
		return
	}
	key := peerIP.String()
	if g.directLinkFor(key) != nil {
		return
	}
	initiator := bytes.Compare(g.selfNet.IP.To4(), peerIP.To4()) < 0
	sess, err := crypto.Exchange(g.id, pub, initiator, g.psk)
	if err != nil {
		return
	}
	link := &directLink{
		peerIP: append(net.IP(nil), peerIP...),
		sess:   sess,
		pc:     g.pc, // 与主机共用同一 socket:打洞必须从同一本地端口出去
		remote: cloneAddr(pubAddr),
		upCh:   make(chan struct{}),
		stopCh: make(chan struct{}),
	}
	link.flow = stream.NewSession(directFlow{g, link})
	g.directsMu.Lock()
	if g.directs[key] != nil {
		g.directsMu.Unlock()
		link.flow.Close()
		return
	}
	g.directs[key] = link
	g.directsMu.Unlock()
	if fn := g.directStreamFn; fn != nil {
		go fn(peerIP.String(), link.flow)
	}
	go link.probeLoop(g)
}

func (g *Guest) activateDirect(peerIP net.IP) {
	l := g.directLinkFor(peerIP.String())
	if l != nil && l.activated.CompareAndSwap(false, true) {
		close(l.upCh)
		if fn := g.directActivatedFn; fn != nil {
			fn(peerIP.String())
		}
	}
}

// DirectSession 返回与该成员直连的端到端可靠流;未激活时为 nil(调用方回退主机流)。
func (g *Guest) DirectSession(peerIP string) *stream.Session {
	l := g.directLinkFor(peerIP)
	if l == nil || !l.activated.Load() {
		return nil
	}
	return l.flow
}

// SetDirectStreamHandler 注册直连会话就绪回调(桥接层据此挂接受循环)。
func (g *Guest) SetDirectStreamHandler(fn func(peerIP string, sess *stream.Session)) {
	g.directStreamFn = fn
}

// SetDirectActivatedHandler 注册直连激活回调(桥接层据此把既有私聊流换到直连)。
func (g *Guest) SetDirectActivatedHandler(fn func(peerIP string)) {
	g.directActivatedFn = fn
}

// teardownDirect 拆掉一条直连;notify 为 true 时告知主机恢复中继。
func (g *Guest) teardownDirect(peerIP net.IP, notify bool) {
	key := peerIP.String()
	g.directsMu.Lock()
	l := g.directs[key]
	if l != nil {
		delete(g.directs, key)
	}
	g.directsMu.Unlock()
	if l == nil {
		return
	}
	wasActive := l.activated.Load()
	l.teardown()
	if notify && wasActive {
		_, _ = g.pc.WriteToUDP(g.sess.Seal(packDirCtrl(dirDownMagic, peerIP)), g.remote)
	}
}

func (l *directLink) teardown() {
	l.closeOnce.Do(func() {
		close(l.stopCh)
		if l.flow != nil {
			l.flow.Close()
		}
	})
}

// tryDirectPayload 依次尝试用各条直连会话解包(同一 socket 复用的分流);解开并处理返回 true。
func (g *Guest) tryDirectPayload(data []byte, from *net.UDPAddr) bool {
	g.directsMu.Lock()
	links := make([]*directLink, 0, len(g.directs))
	for _, l := range g.directs {
		links = append(links, l)
	}
	g.directsMu.Unlock()
	for _, l := range links {
		payload, err := l.sess.Open(data)
		if err != nil {
			continue
		}
		g.handleDirectPayload(l, payload, from)
		return true
	}
	return false
}

func (g *Guest) handleDirectPayload(l *directLink, payload []byte, from *net.UDPAddr) {
	if nonce, _, ok := parsePing(payload, dirPongMagic); ok {
		now := time.Now()
		l.lastPongNs.Store(now.UnixNano())
		l.onPong(g, nonce, from, now)
		return
	}
	if nonce, _, ok := parsePing(payload, dirProbeMagic); ok {
		_, _ = g.pc.WriteToUDP(l.sess.Seal(packPing(dirPongMagic, nonce, nil)), from)
		return
	}
	if fromIP, seq, audio, ok := parseVoice(payload); ok {
		g.voiceMu.RLock()
		sink := g.voiceSink
		g.voiceMu.RUnlock()
		if sink != nil {
			sink(fromIP, seq, append([]byte(nil), audio...))
		}
		return
	}
	if len(payload) > 0 && payload[0] < 0x40 {
		// 端到端可靠流帧:交给本直连的流会话(房主不在这条路径上)。
		if l.flow != nil {
			l.flow.Dispatch(l.peerIP, payload)
		}
		return
	}
	if fromIP, receiverIP, fid, idx, cnt, mode, chunk, ok := parseScreen(payload); ok {
		_ = receiverIP
		g.scrMu.RLock()
		sink := g.scrSink
		g.scrMu.RUnlock()
		if sink != nil {
			sink(fromIP.String(), fid, idx, cnt, mode, append([]byte(nil), chunk...))
		}
		return
	}
	if len(payload) > 0 && payload[0]>>4 == 4 {
		g.inBytes.Add(int64(len(payload)))
		select {
		case g.inq <- payload:
		default:
		}
	}
}

// onPong 处理探测回音:首次通时量首包往返,达标(250ms 内)才向主机报告就绪。
func (l *directLink) onPong(g *Guest, nonce [8]byte, from *net.UDPAddr, now time.Time) {
	l.probeMu.Lock()
	if l.firstPong || nonce != l.probeNonce {
		l.probeMu.Unlock()
		return
	}
	l.firstPong = true
	rtt := now.Sub(l.probeSentAt)
	l.probeMu.Unlock()

	l.remoteMu.Lock()
	l.remote = cloneAddr(from)
	l.remoteMu.Unlock()

	if rtt > 250*time.Millisecond {
		// 首包就慢过中继预期:放弃直连,留在中继路径。
		go g.teardownDirect(l.peerIP, false)
		return
	}
	_, _ = g.pc.WriteToUDP(g.sess.Seal(packDirCtrl(dirReadyMagic, l.peerIP)), g.remote)
}

func (l *directLink) sendProbe() {
	var nonce [8]byte
	_, _ = rand.Read(nonce[:])
	l.probeMu.Lock()
	l.probeNonce = nonce
	l.probeSentAt = time.Now()
	l.probeMu.Unlock()
	_, _ = l.pc.WriteToUDP(l.sess.Seal(packPing(dirProbeMagic, nonce, l.peerIP)), l.remoteAddr())
}

// probeLoop 阶段一:100ms 一探直到主机激活或 4 秒超时放弃;阶段二:5 秒保活,15 秒无回音拆链。
func (l *directLink) probeLoop(g *Guest) {
	deadline := time.Now().Add(4 * time.Second)
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	l.sendProbe()
phase1:
	for {
		select {
		case <-l.stopCh:
			return
		case <-l.upCh:
			break phase1
		case <-tick.C:
			if time.Now().After(deadline) {
				g.teardownDirect(l.peerIP, false)
				return
			}
			l.sendProbe()
		}
	}
	if l.lastPongNs.Load() == 0 {
		l.lastPongNs.Store(time.Now().UnixNano())
	}
	keep := time.NewTicker(5 * time.Second)
	defer keep.Stop()
	for {
		select {
		case <-l.stopCh:
			return
		case <-keep.C:
			l.sendProbe()
			if time.Since(time.Unix(0, l.lastPongNs.Load())) > 15*time.Second {
				g.teardownDirect(l.peerIP, true)
				return
			}
		}
	}
}

// ---- 直连控制帧助手 ----

func packDirCtrl(magic string, peerIP net.IP) []byte {
	out := make([]byte, 0, len(magic)+4)
	out = append(out, magic...)
	var b4 [4]byte
	if v4 := peerIP.To4(); v4 != nil {
		copy(b4[:], v4)
	}
	return append(out, b4[:]...)
}

func parseDirCtrl(payload []byte, magic string) (net.IP, bool) {
	if len(payload) != len(magic)+4 || string(payload[:len(magic)]) != magic {
		return nil, false
	}
	return net.IP(payload[len(magic):]), true
}

// parseDirInfo 解主机发的对端信息帧:隧道IP(4) + 公钥(32) + 公网IP(4) + 端口(2)。
func parseDirInfo(payload []byte) (net.IP, []byte, *net.UDPAddr, bool) {
	const head = 7 + 4 + 32 + 4 + 2
	if len(payload) != head || string(payload[:7]) != dirInfoMagic {
		return nil, nil, nil, false
	}
	ip := net.IP(append([]byte(nil), payload[7:11]...))
	pub := append([]byte(nil), payload[11:43]...)
	pubIP := net.IP(append([]byte(nil), payload[43:47]...))
	port := int(binary.BigEndian.Uint16(payload[47:49]))
	return ip, pub, &net.UDPAddr{IP: pubIP, Port: port}, true
}

func pairKey(a, b string) string {
	if a < b {
		return a + "|" + b
	}
	return b + "|" + a
}

func pairHas(key, ip string) bool {
	return strings.HasPrefix(key, ip+"|") || strings.HasSuffix(key, "|"+ip)
}

// isDirectPair 报告该成员对的直连是否已由主机激活(调用方持锁与否均可:内部自锁)。
func (h *Host) isDirectPair(a, b net.IP) bool {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.directPairs[pairKey(a.String(), b.String())]
}

// IsDirectPair 对外版(名册 Direct 标记用):任一端是主机自己也算直连(主机通道本就是直达 socket)。
func (h *Host) IsDirectPair(aIP, bIP string) bool {
	if aIP == h.selfIP.String() || bIP == h.selfIP.String() {
		return true
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	return h.directPairs[pairKey(aIP, bIP)]
}

// sendDirInfo 把 peer 的信息发给 dst(加密走 dst 的会话)。
func (h *Host) sendDirInfo(dst, peer *member) {
	if peer.ip == nil || len(peer.pubRaw) != 32 || peer.addr == nil {
		return
	}
	p := make([]byte, 0, 49)
	p = append(p, dirInfoMagic...)
	var b4 [4]byte
	copy(b4[:], peer.ip.To4())
	p = append(p, b4[:]...)
	p = append(p, peer.pubRaw...)
	ipv4 := peer.addr.IP.To4()
	if ipv4 == nil {
		return
	}
	copy(b4[:], ipv4)
	p = append(p, b4[:]...)
	var b2 [2]byte
	binary.BigEndian.PutUint16(b2[:], uint16(peer.addr.Port))
	p = append(p, b2[:]...)
	h.rawSend(dst, p)
}

// broadcastDirectInfos 新成员入房后与每个已有正式成员互发直连信息。
func (h *Host) broadcastDirectInfos(m *member) {
	h.mu.RLock()
	others := make([]*member, 0, len(h.byIP))
	for _, o := range h.byIP {
		if o != m && !o.pend && o.ip != nil {
			others = append(others, o)
		}
	}
	h.mu.RUnlock()
	for _, o := range others {
		h.sendDirInfo(m, o)
		h.sendDirInfo(o, m)
	}
}

// handleDirReady 记录单向就绪;双向齐了就激活对并停掉中继(通知两端)。
func (h *Host) handleDirReady(from *member, peerIP net.IP) {
	if from.ip == nil {
		return
	}
	key := from.ip.String() + "|" + peerIP.String()
	h.mu.Lock()
	h.directReady[key] = true
	pk := pairKey(from.ip.String(), peerIP.String())
	both := h.directReady[from.ip.String()+"|"+peerIP.String()] &&
		h.directReady[peerIP.String()+"|"+from.ip.String()]
	peer := h.byIP[peerIP.String()]
	if both {
		h.directPairs[pk] = true
	}
	h.mu.Unlock()
	if both && peer != nil {
		h.rawSend(from, packDirCtrl(dirUpMagic, peer.ip))
		h.rawSend(peer, packDirCtrl(dirUpMagic, from.ip))
	}
}

// handleDirDown 拆对并恢复中继。
func (h *Host) handleDirDown(from *member, peerIP net.IP) {
	if from.ip == nil {
		return
	}
	h.mu.Lock()
	delete(h.directPairs, pairKey(from.ip.String(), peerIP.String()))
	delete(h.directReady, from.ip.String()+"|"+peerIP.String())
	delete(h.directReady, peerIP.String()+"|"+from.ip.String())
	h.mu.Unlock()
}

// hostTunnelIP 推算主机在房间内的隧道地址(子网首个可用地址)。
func (g *Guest) hostTunnelIP() net.IP {
	ip := g.selfNet.IP.To4()
	if ip == nil {
		return nil
	}
	base := make(net.IP, 4)
	for i := 0; i < 4; i++ {
		base[i] = ip[i] & g.selfNet.Mask[i]
	}
	base[3] |= 1
	return base
}

// SelfNet 返回主机分配的隧道地址副本。
func (g *Guest) SelfNet() *net.IPNet {
	return &net.IPNet{IP: append(net.IP(nil), g.selfNet.IP...), Mask: append(net.IPMask(nil), g.selfNet.Mask...)}
}

// HostName 返回主机显示名。
func (g *Guest) HostName() string { return g.hostName }

// HostIP 返回主机在房间内的隧道地址。
func (g *Guest) HostIP() net.IP { return g.hostTunnelIP() }

// PeerPub 返回主机公钥副本。
func (g *Guest) PeerPub() []byte { return append([]byte(nil), g.pub...) }

// signalPing 唤醒等待该 nonce 的 Probe。
func (g *Guest) signalPing(nonce [8]byte) {
	g.pingMu.Lock()
	ch := g.pingPending[nonce]
	g.pingMu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Probe 测量到目标成员的往返时延;targetIP 为空表示测主机。
// 测其他成员时经主机中继,测得的是往返全程,正是两人之间可达时延。
func (g *Guest) Probe(targetIP string, timeout time.Duration) (time.Duration, error) {
	if timeout <= 0 {
		timeout = pingTimeout
	}
	var target net.IP
	if targetIP != "" {
		target = net.ParseIP(targetIP).To4()
		if target == nil {
			return 0, fmt.Errorf("mesh: 探测目标无效 %q", targetIP)
		}
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return 0, err
	}
	ch := make(chan struct{}, 1)
	g.pingMu.Lock()
	if g.pingPending == nil {
		g.pingPending = map[[8]byte]chan struct{}{}
	}
	g.pingPending[nonce] = ch
	g.pingMu.Unlock()
	defer func() {
		g.pingMu.Lock()
		delete(g.pingPending, nonce)
		g.pingMu.Unlock()
	}()
	start := time.Now()
	if _, err := g.pc.WriteToUDP(g.sess.Seal(packPing(pingMagic, nonce, target)), g.remote); err != nil {
		return 0, fmt.Errorf("mesh: 发送探测失败: %w", err)
	}
	select {
	case <-ch:
		return time.Since(start), nil
	case <-time.After(timeout):
		return 0, fmt.Errorf("mesh: 探测超时")
	}
}

// SetVoiceSink 设置语音帧接收回调;传 nil 停收。
func (g *Guest) SetVoiceSink(fn func(fromIP string, seq uint16, audio []byte)) {
	g.voiceMu.Lock()
	defer g.voiceMu.Unlock()
	g.voiceSink = fn
}

// SetScreenSink 设置屏幕分片接收回调;传 nil 停收。
func (g *Guest) SetScreenSink(fn func(fromIP string, frameID uint32, fragIdx, fragCnt int, mode byte, chunk []byte)) {
	g.scrMu.Lock()
	defer g.scrMu.Unlock()
	g.scrSink = fn
}

// SendScreen 把一个屏幕分片发给观看方:与观看方直连已激活时走直连,否则经主机转交。
func (g *Guest) SendScreen(receiverIP net.IP, frameID uint32, fragIdx, fragCnt uint16, mode byte, chunk []byte) error {
	if link := g.directLinkFor(receiverIP.String()); link != nil && link.activated.Load() {
		_, err := g.pc.WriteToUDP(link.sess.Seal(packScreen(g.selfNet.IP, receiverIP, frameID, fragIdx, fragCnt, mode, chunk)), link.remoteAddr())
		return err
	}
	if _, err := g.pc.WriteToUDP(g.sess.Seal(packScreen(g.selfNet.IP, receiverIP, frameID, fragIdx, fragCnt, mode, chunk)), g.remote); err != nil {
		return fmt.Errorf("mesh: 发送屏幕分片失败: %w", err)
	}
	return nil
}

// SetMusicSink 设置音乐帧接收回调;传 nil 停收。
func (g *Guest) SetMusicSink(fn func(fromIP string, pts int64, seq uint32, au []byte)) {
	g.musMu.Lock()
	defer g.musMu.Unlock()
	g.musSink = fn
}

// SendMusic 把一个 AAC 访问单元发给主机(由主机中继给全员;pts 为歌曲时间线 100ns)。
func (g *Guest) SendMusic(pts int64, seq uint32, au []byte) error {
	if _, err := g.pc.WriteToUDP(g.sess.Seal(packMusic(g.selfNet.IP, pts, seq, au)), g.remote); err != nil {
		return fmt.Errorf("mesh: 发送音乐失败: %w", err)
	}
	return nil
}

// SendVoiceTo 把一帧语音发给指定成员:与对端直连已激活时走直连 socket,
// 否则回退经主机中继(主机按通话配对/频道名单转发)。
func (g *Guest) SendVoiceTo(peerIP string, seq uint16, audio []byte) error {
	if link := g.directLinkFor(peerIP); link != nil && link.activated.Load() {
		_, err := g.pc.WriteToUDP(link.sess.Seal(packVoice(g.selfNet.IP, seq, audio)), link.remoteAddr())
		return err
	}
	return g.SendVoice(seq, audio)
}

// SendVoice 把一帧语音发给主机(直连主机或经主机转给通话对方)。
func (g *Guest) SendVoice(seq uint16, audio []byte) error {
	if _, err := g.pc.WriteToUDP(g.sess.Seal(packVoice(g.selfNet.IP, seq, audio)), g.remote); err != nil {
		return fmt.Errorf("mesh: 发送语音失败: %w", err)
	}
	return nil
}

// StartHeartbeat 启动心跳:每 5 秒向主机发一帧探测,主机据此判断成员存活。
// 入房成功后由桥接层调用;Close 后自动停止。
func (g *Guest) StartHeartbeat() {
	if g.hbStop == nil {
		return
	}
	go func() {
		ticker := time.NewTicker(heartbeatInterval)
		defer ticker.Stop()
		for {
			select {
			case <-g.hbStop:
				return
			case <-ticker.C:
				var nonce [8]byte
				_, _ = rand.Read(nonce[:])
				_, _ = g.pc.WriteToUDP(g.sess.Seal(packPing(pingMagic, nonce, nil)), g.remote)
			}
		}
	}()
}

// Close 通知主机撤销自己的名册记录,然后关闭套接字与全部流。
// 主机在入房证明通过时就已把成员写入名册;不通知会让失败重连逐个留下幽灵成员。
func (g *Guest) Close() error {
	var err error
	g.closeOnce.Do(func() {
		if g.hbStop != nil {
			close(g.hbStop)
		}
		g.directsMu.Lock()
		links := make([]*directLink, 0, len(g.directs))
		for _, l := range g.directs {
			links = append(links, l)
		}
		g.directs = map[string]*directLink{}
		g.directsMu.Unlock()
		for _, l := range links {
			l.teardown()
		}
		if g.flow != nil {
			g.flow.Close()
		}
		if g.pc != nil {
			if g.sess != nil && g.remote != nil {
				_, _ = g.pc.WriteToUDP(g.sess.Seal([]byte(leaveMagic)), g.remote)
			}
			err = g.pc.Close()
		}
	})
	return err
}

// ------------------------------------------------------------
// 帧助手
// ------------------------------------------------------------

// parseAssign 解析分配帧:魔数 + 4 字节地址 + 1 字节前缀长。
func parseAssign(payload []byte) (net.IP, int, bool) {
	if len(payload) != len(assignMagic)+5 || string(payload[:len(assignMagic)]) != assignMagic {
		return nil, 0, false
	}
	prefix := int(payload[len(assignMagic)+4])
	if prefix < 1 || prefix > 32 {
		return nil, 0, false
	}
	return net.IP(payload[len(assignMagic) : len(assignMagic)+4]), prefix, true
}

// isAssign 与 isReady 依赖"控制帧长度必小于最小 IPv4 包"这一点区分数据。
func isAssign(payload []byte) bool {
	return len(payload) == len(assignMagic)+5 && string(payload[:len(assignMagic)]) == assignMagic
}

func isReady(payload []byte) bool {
	return len(payload) == len(readyMagic) && string(payload) == readyMagic
}

func isLeave(payload []byte) bool {
	return len(payload) == len(leaveMagic) && string(payload) == leaveMagic
}

func isKick(payload []byte) bool {
	return len(payload) == len(kickMagic) && string(payload) == kickMagic
}

func isReject(payload []byte) bool {
	return len(payload) == len(rejectMagic) && string(payload) == rejectMagic
}

// packPing 打包探测帧(请求/回音共用形状):魔数 + 8 字节 nonce + 地址(空地址填零)。
func packPing(magic string, nonce [8]byte, ip net.IP) []byte {
	p := make([]byte, 0, len(magic)+12)
	p = append(p, magic...)
	p = append(p, nonce[:]...)
	var b [4]byte
	if v4 := ip.To4(); v4 != nil {
		copy(b[:], v4)
	}
	p = append(p, b[:]...)
	return p
}

func parsePing(payload []byte, magic string) (nonce [8]byte, ip net.IP, ok bool) {
	if len(payload) != len(magic)+12 || string(payload[:len(magic)]) != magic {
		return nonce, nil, false
	}
	copy(nonce[:], payload[len(magic):len(magic)+8])
	ip = net.IP(append([]byte(nil), payload[len(magic)+8:]...))
	return nonce, ip, true
}

func isPingQuery(payload []byte) bool {
	_, _, ok := parsePing(payload, pingMagic)
	return ok
}

func isPingResult(payload []byte) bool {
	_, _, ok := parsePing(payload, pongMagic)
	return ok
}

// packVoice 打包语音帧:魔数 + 发送方隧道地址 + 序号 + 音频载荷(μ-law)。
func packVoice(sender net.IP, seq uint16, audio []byte) []byte {
	p := make([]byte, 0, len(voiceMagic)+6+len(audio))
	p = append(p, voiceMagic...)
	var b [4]byte
	if v4 := sender.To4(); v4 != nil {
		copy(b[:], v4)
	}
	p = append(p, b[:]...)
	var s [2]byte
	binary.BigEndian.PutUint16(s[:], seq)
	p = append(p, s[:]...)
	p = append(p, audio...)
	return p
}

// packMusic 打包音乐帧:魔数 + 发送方(4) + 时间戳(8) + 序号(4) + AAC 访问单元。
func packMusic(sender net.IP, pts int64, seq uint32, au []byte) []byte {
	p := make([]byte, 0, 20+len(au))
	p = append(p, musicMagic...)
	var b4 [4]byte
	if v4 := sender.To4(); v4 != nil {
		copy(b4[:], v4)
	}
	p = append(p, b4[:]...)
	var b8 [8]byte
	binary.BigEndian.PutUint64(b8[:], uint64(pts))
	p = append(p, b8[:]...)
	binary.BigEndian.PutUint32(b4[:], seq)
	p = append(p, b4[:]...)
	return append(p, au...)
}

// parseMusic 解包音乐帧;长度不足或魔数不符判假。
func parseMusic(payload []byte) (sender net.IP, pts int64, seq uint32, au []byte, ok bool) {
	const head = 4 + 4 + 8 + 4
	if len(payload) < head || string(payload[:4]) != musicMagic {
		return nil, 0, 0, nil, false
	}
	return net.IP(payload[4:8]), int64(binary.BigEndian.Uint64(payload[8:16])),
		binary.BigEndian.Uint32(payload[16:20]), payload[head:], true
}

// SetMusicSink 设置主机聆听音乐时的接收回调;传 nil 停收。
func (h *Host) SetMusicSink(fn func(fromIP string, pts int64, seq uint32, au []byte)) {
	h.musMu.Lock()
	defer h.musMu.Unlock()
	h.musSink = fn
}

// SetMusicFrom 设定获批 DJ 成员 IP(仅其音乐帧被中继给全员);空字符串 = 无人被批。
func (h *Host) SetMusicFrom(ip string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.musicFrom = ip
}

// SendMusicAll 主机作为 DJ 把一个 AAC 访问单元广播给全体成员(不含主机自己)。
func (h *Host) SendMusicAll(pts int64, seq uint32, au []byte) error {
	packed := packMusic(h.selfIP, pts, seq, au)
	h.mu.RLock()
	targets := make([]*member, 0, len(h.byIP))
	for _, m := range h.byIP {
		if !m.pend {
			targets = append(targets, m)
		}
	}
	h.mu.RUnlock()
	for _, m := range targets {
		h.rawSend(m, packed)
	}
	return nil
}

// forwardMusic 中继成员的音乐帧:只转发获批 DJ 的,发到其余全体 + 主机聆听回调;
// 头里的发送方必须与会话成员一致(伪造直接丢)。
func (h *Host) forwardMusic(from *member, senderIP net.IP, pts int64, seq uint32, au []byte) {
	if from.ip == nil || !senderIP.Equal(from.ip) {
		return
	}
	h.mu.RLock()
	allowed := h.musicFrom
	h.mu.RUnlock()
	if allowed == "" || senderIP.String() != allowed {
		return
	}
	h.voiceMu.RLock()
	muted := h.mutedPeers[senderIP.String()]
	h.voiceMu.RUnlock()
	if muted {
		return
	}
	h.musMu.RLock()
	sink := h.musSink
	h.musMu.RUnlock()
	if sink != nil {
		sink(senderIP.String(), pts, seq, append([]byte(nil), au...))
	}
	packed := packMusic(senderIP, pts, seq, au)
	h.mu.RLock()
	targets := make([]*member, 0, len(h.byIP))
	for _, m := range h.byIP {
		if m != from && !m.pend {
			targets = append(targets, m)
		}
	}
	h.mu.RUnlock()
	for _, m := range targets {
		h.rawSend(m, packed)
	}
}

// packScreen 打包屏幕分片帧:魔数 + 发送方 + 接收方 + 帧号 + 分片序/数 + 模式 + 分片。
// mode:0 = JPEG 整帧分片;1 = H.264 访问单元分片。
func packScreen(sender, receiver net.IP, frameID uint32, fragIdx, fragCnt uint16, mode byte, chunk []byte) []byte {
	p := make([]byte, 0, 21+len(chunk))
	p = append(p, screenMagic...)
	var b4 [4]byte
	if v4 := sender.To4(); v4 != nil {
		copy(b4[:], v4)
	}
	p = append(p, b4[:]...)
	if v4 := receiver.To4(); v4 != nil {
		copy(b4[:], v4)
	}
	p = append(p, b4[:]...)
	var tmp [4]byte
	binary.BigEndian.PutUint32(tmp[:], frameID)
	p = append(p, tmp[:]...)
	binary.BigEndian.PutUint16(tmp[:2], fragIdx)
	p = append(p, tmp[:2]...)
	binary.BigEndian.PutUint16(tmp[:2], fragCnt)
	p = append(p, tmp[:2]...)
	p = append(p, mode)
	return append(p, chunk...)
}

// parseScreen 解包屏幕分片;分片数或序号不合法即判假。
func parseScreen(payload []byte) (sender, receiver net.IP, frameID uint32, fragIdx, fragCnt int, mode byte, chunk []byte, ok bool) {
	const head = 4 + 4 + 4 + 4 + 2 + 2 + 1
	if len(payload) < head || string(payload[:4]) != screenMagic {
		return nil, nil, 0, 0, 0, 0, nil, false
	}
	fragIdx = int(binary.BigEndian.Uint16(payload[16:18]))
	fragCnt = int(binary.BigEndian.Uint16(payload[18:20]))
	mode = payload[20]
	if fragCnt < 1 || fragCnt > 4096 || fragIdx >= fragCnt {
		return nil, nil, 0, 0, 0, 0, nil, false
	}
	return net.IP(payload[4:8]), net.IP(payload[8:12]),
		binary.BigEndian.Uint32(payload[12:16]), fragIdx, fragCnt, mode, payload[head:], true
}

// SetScreenSink 设置主机观看屏幕时的分片接收回调;传 nil 停收。
func (h *Host) SetScreenSink(fn func(fromIP string, frameID uint32, fragIdx, fragCnt int, mode byte, chunk []byte)) {
	h.scrMu.Lock()
	defer h.scrMu.Unlock()
	h.scrSink = fn
}

// SendScreen 主机把一个屏幕分片发给指定成员观看方。
func (h *Host) SendScreen(receiverIP net.IP, frameID uint32, fragIdx, fragCnt uint16, mode byte, chunk []byte) error {
	h.mu.RLock()
	target := h.byIP[receiverIP.String()]
	h.mu.RUnlock()
	if target == nil {
		return fmt.Errorf("mesh: 屏幕观看方不在房间内: %s", receiverIP)
	}
	h.rawSend(target, packScreen(h.selfIP, receiverIP, frameID, fragIdx, fragCnt, mode, chunk))
	return nil
}

// forwardScreen 按帧头把成员发来的分片转给观看方;观看方是主机则交回调。
// 被禁言成员的屏幕帧与语音同口径丢弃(邀请信令那层也已过滤,这里防绕过)。
func (h *Host) forwardScreen(from *member, senderIP, receiverIP net.IP, frameID uint32, fragIdx, fragCnt int, mode byte, chunk []byte) {
	h.voiceMu.RLock()
	muted := h.mutedPeers[senderIP.String()]
	h.voiceMu.RUnlock()
	if muted {
		return
	}
	if receiverIP.Equal(h.selfIP) {
		h.scrMu.RLock()
		sink := h.scrSink
		h.scrMu.RUnlock()
		if sink != nil {
			sink(senderIP.String(), frameID, fragIdx, fragCnt, mode, append([]byte(nil), chunk...))
		}
		return
	}
	h.mu.RLock()
	target := h.byIP[receiverIP.String()]
	h.mu.RUnlock()
	if target != nil {
		h.rawSend(target, packScreen(senderIP, receiverIP, frameID, uint16(fragIdx), uint16(fragCnt), mode, chunk))
	}
}

func parseVoice(payload []byte) (sender string, seq uint16, audio []byte, ok bool) {
	const head = 4 + 4 + 2
	if len(payload) < head || string(payload[:len(voiceMagic)]) != voiceMagic {
		return "", 0, nil, false
	}
	sender = net.IP(payload[4:8]).String()
	seq = binary.BigEndian.Uint16(payload[8:10])
	return sender, seq, payload[10:], true
}

// isFlood 判断目的地址是否要向全房间复制:受限广播、子网广播、组播。
// 游戏的局域网发现靠广播与组播,这一类包必须全员可达。
func isFlood(dst net.IP, sub *net.IPNet) bool {
	if dst.Equal(net.IPv4bcast) || dst[0]&0xF0 == 0xE0 {
		return true
	}
	if len(sub.IP) == 4 && len(sub.Mask) == 4 {
		b := make(net.IP, 4)
		for i := 0; i < 4; i++ {
			b[i] = sub.IP[i] | ^sub.Mask[i]
		}
		return dst.Equal(b)
	}
	return false
}

// ------------------------------------------------------------
// 主机一端:Host
// ------------------------------------------------------------

// member 是主机关心的单个成员;pend 期间未通过入房证明,不占地址。
type member struct {
	addr     *net.UDPAddr
	pub      string
	pubRaw   []byte // 原始公钥字节(签发直连信息用)
	sess     *crypto.Session
	name     string
	ip       net.IP
	at       time.Time
	outBytes atomic.Int64 // 成员发出、主机收到
	inBytes  atomic.Int64 // 主机发出、成员收到
	pend     bool
	awaiting bool // 已交入房证明、等房主批准(仅 requireApproval 时)
}

// Host 是房间主端:掌管地址池,凭入房证明验证成员,在成员之间转发 IP 包。
type Host struct {
	pc     *net.UDPConn
	psk    []byte
	id     *crypto.Identity
	name   string
	subnet *net.IPNet
	selfIP net.IP

	mu     sync.RWMutex
	byAddr map[string]*member
	byPub  map[string]*member
	byIP   map[string]*member
	next   byte

	stunMu sync.Mutex
	stuns  map[stun.TransactionID]stunPending

	localOut  chan []byte
	done      chan struct{}
	closeOnce sync.Once
	sendMu    sync.Mutex // 会话封包内含发送计数器,并发封包必须串行

	flow *stream.Session

	probeMu sync.Mutex
	probes  map[[8]byte]chan struct{} // 主机主动探测的等待者
	relays  map[[8]byte]string        // 代成员转探的 nonce → 发起成员 IP

	voiceMu      sync.RWMutex
	voicePairs   map[string]string // 成员 IP ↔ 通话对方 IP(主机 IP 表示与主机通话)
	scrMu        sync.RWMutex
	scrSink      func(fromIP string, frameID uint32, fragIdx, fragCnt int, mode byte, chunk []byte) // 主机观看屏幕时的接收回调
	musMu        sync.RWMutex
	musSink      func(fromIP string, pts int64, seq uint32, au []byte) // 主机聆听音乐时的接收回调
	musicFrom    string                                                // 获批的 DJ 成员 IP(仅其音乐帧被转发);空 = 无人被批
	directPairs  map[string]bool                                       // 已激活直连的成员对(键为 pairKey)
	directReady  map[string]bool                                       // 单向就绪标记:主动方IP|对端IP
	mutedPeers   map[string]bool                                       // 被房主禁言的成员 IP(语音在此丢弃,聊天由 chat 包过滤)
	voiceSink    func(fromIP string, seq uint16, audio []byte)
	voiceChannel map[string]bool // 群语音频道成员 IP 集合(含主机自)

	// 入房审批(由 h.mu 守护):开启后 pend 成员须经房主批准才分配地址。
	requireApproval  bool
	approvals        map[string]bool
	denied           map[string]bool
	onPending        func(pub, name string)
	onMembersChanged func()
}

// NewHost 绑定端口并构造主机;调用 Start 开始收包。
func NewHost(port int, psk []byte, id *crypto.Identity, name, cidr string) (*Host, error) {
	pc, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
	if err != nil {
		return nil, fmt.Errorf("mesh: 监听端口 %d 失败: %w", port, err)
	}
	return NewHostOn(pc, psk, id, name, cidr)
}

// NewHostOn 在已绑定的套接字上构造主机。
// cidr 形如 10.66.7.1/24:本机取其中地址,成员从同段依次分配。
func NewHostOn(pc *net.UDPConn, psk []byte, id *crypto.Identity, name, cidr string) (*Host, error) {
	_ = pc.SetReadBuffer(4 << 20)
	_ = pc.SetWriteBuffer(4 << 20)
	ip, ipnet, err := net.ParseCIDR(cidr)
	if err != nil {
		pc.Close()
		return nil, fmt.Errorf("mesh: 地址段无效 %q: %w", cidr, err)
	}
	selfIP := ip.To4()
	if selfIP == nil {
		pc.Close()
		return nil, fmt.Errorf("mesh: 仅支持 IPv4 地址段")
	}
	h := &Host{
		pc: pc, psk: psk, id: id, name: clipName(name),
		subnet: ipnet, selfIP: selfIP,
		byAddr: map[string]*member{}, byPub: map[string]*member{}, byIP: map[string]*member{},
		next:         2,
		stuns:        map[stun.TransactionID]stunPending{},
		probes:       map[[8]byte]chan struct{}{},
		relays:       map[[8]byte]string{},
		voicePairs:   map[string]string{},
		mutedPeers:   map[string]bool{},
		voiceChannel: map[string]bool{},
		approvals:    map[string]bool{},
		denied:       map[string]bool{},
		directPairs:  map[string]bool{},
		directReady:  map[string]bool{},
		localOut:     make(chan []byte, 256),
		done:         make(chan struct{}),
	}
	h.flow = stream.NewSession(hostFlow{h})
	return h, nil
}

// hostFlow 把流帧加密投递给房间成员;成员地址即隧道地址。
type hostFlow struct{ h *Host }

func (d hostFlow) Deliver(dst net.IP, data []byte) error {
	if dst == nil {
		return stream.ErrNoRoute
	}
	d.h.mu.RLock()
	m := d.h.byIP[dst.String()]
	d.h.mu.RUnlock()
	if m == nil {
		return stream.ErrNoRoute
	}
	d.h.rawSend(m, data)
	return nil
}

// Flow 返回主机侧的可靠流集合,供文件传输与插件宿主使用。
func (h *Host) Flow() *stream.Session { return h.flow }

// SelfIP 返回主机在房间内的隧道地址。
func (h *Host) SelfIP() net.IP { return append(net.IP(nil), h.selfIP...) }

// Start 启动接收循环与陈旧成员清理,直到 Close 或套接字出错。
func (h *Host) Start() {
	go h.loop()
	go h.pruneLoop()
}

func (h *Host) pruneLoop() {
	// 兜底:清理协程慌了也不能带走整个核心(协程退出仅意味着清扫停摆)。
	defer func() { _ = recover() }()
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-h.done:
			return
		case <-ticker.C:
			h.pruneStale()
		}
	}
}

// pruneStale 清理超过阈值无任何帧的正式成员(崩溃/断网幽灵成员)。
func (h *Host) pruneStale() {
	now := time.Now()
	var stale []*member
	h.mu.RLock()
	for _, m := range h.byIP {
		if !m.pend && now.Sub(m.at) > memberStaleAfter {
			stale = append(stale, m)
		}
	}
	h.mu.RUnlock()
	if len(stale) == 0 {
		return
	}
	for _, m := range stale {
		h.removeMember(m)
	}
	if h.onMembersChanged != nil {
		h.onMembersChanged()
	}
}

func (h *Host) touchMember(m *member) {
	h.mu.Lock()
	m.at = time.Now()
	h.mu.Unlock()
}

func (h *Host) loop() {
	// 兜底:单个畸形帧处理慌了收尾本循环,不要让整个核心进程陪葬。
	defer func() { _ = recover() }()
	buf := make([]byte, 65535)
	for {
		n, from, err := h.pc.ReadFromUDP(buf)
		if err != nil {
			return // Close 已关闭套接字,循环自然结束
		}
		h.handle(from, buf[:n])
	}
}

// handle 按帧类型分派:STUN 探测响应优先,握手登记,数据转发。
func (h *Host) handle(from *net.UDPAddr, frame []byte) {
	if h.handleSTUN(from, frame) {
		return
	}
	if _, name, ok := parseHello(frame, helloMagic); ok {
		h.handshake(from, frame[len(helloMagic):len(helloMagic)+32], name)
		return
	}
	h.mu.RLock()
	m := h.byAddr[from.String()]
	h.mu.RUnlock()
	if m == nil {
		return // 未握手的来源,丢弃
	}
	payload, err := m.sess.Open(frame)
	if err != nil {
		return // 无效帧
	}
	h.touchMember(m)
	if !m.pend {
		m.outBytes.Add(int64(len(payload)))
	}
	if m.pend {
		if !isReady(payload) {
			return // 入房前只认入房证明
		}
		h.mu.Lock()
		if h.requireApproval && !h.approvals[m.pub] {
			if h.denied[m.pub] {
				h.mu.Unlock()
				h.rawSend(m, []byte(rejectMagic))
				return
			}
			already := m.awaiting
			m.awaiting = true
			cb := h.onPending
			pub, name := m.pub, m.name
			h.mu.Unlock()
			if !already && cb != nil {
				cb(pub, name)
			}
			return
		}
		h.admit(m)
		h.mu.Unlock()
		h.sendAssign(m)
		h.broadcastDirectInfos(m)
		return
	}
	if peerIP, ok := parseDirCtrl(payload, dirReadyMagic); ok {
		h.handleDirReady(m, peerIP)
		return
	}
	if peerIP, ok := parseDirCtrl(payload, dirDownMagic); ok {
		h.handleDirDown(m, peerIP)
		return
	}
	if isLeave(payload) {
		h.removeMember(m) // 成员离房或建网卡失败,撤销名册与地址
		return
	}
	if isReady(payload) {
		h.sendAssign(m) // 成员丢了分配帧,幂等重发
		return
	}
	if nonce, targetIP, ok := parsePing(payload, pingMagic); ok {
		h.handlePingQuery(m, nonce, targetIP)
		return
	}
	if nonce, fromIP, ok := parsePing(payload, pongMagic); ok {
		h.handlePingResult(nonce, fromIP)
		return
	}
	if _, seq, audio, ok := parseVoice(payload); ok {
		h.handleVoice(m, seq, audio)
		return
	}
	if senderIP, pts, seq, au, ok := parseMusic(payload); ok {
		h.forwardMusic(m, senderIP, pts, seq, au)
		return
	}
	if senderIP, receiverIP, fid, idx, cnt, mode, chunk, ok := parseScreen(payload); ok {
		h.forwardScreen(m, senderIP, receiverIP, fid, idx, cnt, mode, chunk)
		return
	}
	h.dispatch(m, payload)
}

// stunPending 是一次等待中的 STUN 探测:只接受来自目标服务器的响应。
type stunPending struct {
	server *net.UDPAddr
	reply  chan stunResult
}

type stunResult struct {
	addr *net.UDPAddr
	err  error
}

// ProbeSTUN 从房间自身的 UDP 套接字向 STUN 服务器发一次 Binding 请求,
// 返回该套接字在 NAT 上被映射到的公网地址。响应在 Host 收包循环里按
// 事务标识与来源地址双重匹配,其他来源的报文一律不当成探测结果。
func (h *Host) ProbeSTUN(server string, timeout time.Duration) (*net.UDPAddr, error) {
	raddr, err := resolveSTUNServer(server)
	if err != nil {
		return nil, err
	}
	tx, err := stun.NewTransactionID()
	if err != nil {
		return nil, err
	}
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	reply := make(chan stunResult, 1)
	h.stunMu.Lock()
	h.stuns[tx] = stunPending{server: raddr, reply: reply}
	h.stunMu.Unlock()
	defer func() {
		h.stunMu.Lock()
		delete(h.stuns, tx)
		h.stunMu.Unlock()
	}()

	if _, err := h.pc.WriteToUDP(stun.BuildBindingRequest(tx), raddr); err != nil {
		return nil, fmt.Errorf("stun: 发送探测请求失败: %w", err)
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case r := <-reply:
		if r.err != nil {
			return nil, r.err
		}
		return r.addr, nil
	case <-timer.C:
		return nil, fmt.Errorf("stun: 等待 %s 响应超时", raddr)
	case <-h.done:
		return nil, fmt.Errorf("stun: 房间已结束")
	}
}

// handleSTUN 在收包循环里消费 STUN 响应;返回 true 表示该报文不应再按房间帧处理。
func (h *Host) handleSTUN(from *net.UDPAddr, frame []byte) bool {
	if !stun.IsMessage(frame) {
		return false
	}
	tx, ok := stun.TransactionIDOf(frame)
	if !ok {
		return true
	}
	h.stunMu.Lock()
	p, waiting := h.stuns[tx]
	if !waiting || !from.IP.Equal(p.server.IP) || from.Port != p.server.Port {
		h.stunMu.Unlock()
		return true // 未知事务或非目标服务器:静默丢弃
	}
	delete(h.stuns, tx)
	h.stunMu.Unlock()
	addr, err := stun.ParseSuccess(frame)
	p.reply <- stunResult{addr: addr, err: err}
	return true
}

// resolveSTUNServer 交给 stun 包统一处理默认端口与解析规则。
func resolveSTUNServer(server string) (*net.UDPAddr, error) {
	return stun.ResolveServer(server)
}

// handshake 登记 or 刷新成员:老成员按公钥认出,换地址换会话,保留隧道地址。
// 新成员先记为 pending:只有随后第一帧入房证明能通过认证,通过才分配地址;
// 未证明者按期清理,不占地址池。
func (h *Host) handshake(from *net.UDPAddr, pub []byte, name string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.prunePending()
	key := hex.EncodeToString(pub)
	if m, ok := h.byPub[key]; ok {
		if old := m.addr.String(); old != from.String() {
			delete(h.byAddr, old)
			h.byAddr[from.String()] = m
		}
		m.addr = cloneAddr(from)
		sess, err := crypto.Exchange(h.id, pub, false, h.psk)
		if err != nil {
			return
		}
		m.sess, m.at, m.pend = sess, time.Now(), true
		m.pubRaw = append([]byte(nil), pub...)
		m.name = clipName(name) // 重连可换名,以最新一次握手为准
	} else {
		if h.pendingCount() >= pendingCap {
			return // 握手洪泛上限,丢弃
		}
		sess, err := crypto.Exchange(h.id, pub, false, h.psk)
		if err != nil {
			return
		}
		m := &member{addr: cloneAddr(from), pub: key, pubRaw: append([]byte(nil), pub...), sess: sess, name: clipName(name), at: time.Now(), pend: true}
		h.byAddr[from.String()] = m
		h.byPub[key] = m
	}
	h.writeTo(from, packHello(replyMagic, h.id.Pub, h.name))
}

// admit 通过入房证明:从地址池分配隧道地址,晋升为正式成员。
func (h *Host) admit(m *member) {
	m.pend = false
	m.awaiting = false
	if m.ip == nil {
		ip := h.allocate()
		if ip == nil {
			m.pend = true // 地址池满:不入房,成员将因拿不到地址而自行退避
			return
		}
		m.ip = ip
		h.byIP[ip.String()] = m
	}
	m.at = time.Now()
}

// PendingInfo 是一条待批准入房请求的对外快照。
type PendingInfo struct {
	Pub  string `json:"pub"`
	Name string `json:"name"`
}

// SetPendingCallback 注册入房审批回调(新请求到达时调用)。
func (h *Host) SetPendingCallback(fn func(pub, name string)) {
	h.mu.Lock()
	h.onPending = fn
	h.mu.Unlock()
}

// SetMembersChangedCallback 注册成员名册变化回调(陈旧清理时调用)。
func (h *Host) SetMembersChangedCallback(fn func()) {
	h.mu.Lock()
	h.onMembersChanged = fn
	h.mu.Unlock()
}

// SetRequireApproval 开关入房审批;关闭时把当前等待中的请求全部放行。
func (h *Host) SetRequireApproval(on bool) {
	h.mu.Lock()
	h.requireApproval = on
	if on {
		h.mu.Unlock()
		return
	}
	var toAdmit []*member
	for _, m := range h.byPub {
		if m.pend && m.awaiting && !h.denied[m.pub] {
			toAdmit = append(toAdmit, m)
		}
	}
	for _, m := range toAdmit {
		h.admit(m)
	}
	h.mu.Unlock()
	for _, m := range toAdmit {
		h.sendAssign(m)
	}
}

// PendingApprovals 返回当前待批准的入房请求列表。
func (h *Host) PendingApprovals() []PendingInfo {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := []PendingInfo{}
	for _, m := range h.byPub {
		if m.pend && m.awaiting {
			out = append(out, PendingInfo{Pub: m.pub, Name: m.name})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Pub < out[j].Pub })
	return out
}

// Approve 对一条入房请求做批准/拒绝;拒绝后成员重试证明会被回绝帧顶回。
func (h *Host) Approve(pub string, allow bool) {
	h.mu.Lock()
	m := h.byPub[pub]
	if h.approvals == nil {
		h.approvals = map[string]bool{}
	}
	if h.denied == nil {
		h.denied = map[string]bool{}
	}
	var toAdmit *member
	if allow {
		h.approvals[pub] = true
		delete(h.denied, pub)
		if m != nil && m.pend {
			h.admit(m)
			toAdmit = m
		}
	} else {
		h.denied[pub] = true
		delete(h.approvals, pub)
		if m != nil {
			m.awaiting = false
		}
	}
	h.mu.Unlock()
	if toAdmit != nil {
		h.sendAssign(toAdmit)
	} else if !allow && m != nil {
		h.rawSend(m, []byte(rejectMagic))
	}
}

// SetVoiceChannelMember 把成员加入/移出群语音频道(主机 IP 亦可)。
func (h *Host) SetVoiceChannelMember(ip string, in bool) {
	h.voiceMu.Lock()
	defer h.voiceMu.Unlock()
	if h.voiceChannel == nil {
		h.voiceChannel = map[string]bool{}
	}
	if in {
		h.voiceChannel[ip] = true
	} else {
		delete(h.voiceChannel, ip)
	}
}

// VoiceChannelMembers 返回当前频道成员 IP 列表(不含排序保证)。
func (h *Host) VoiceChannelMembers() []string {
	h.voiceMu.RLock()
	defer h.voiceMu.RUnlock()
	out := make([]string, 0, len(h.voiceChannel))
	for ip := range h.voiceChannel {
		out = append(out, ip)
	}
	sort.Strings(out)
	return out
}

// allocate 从地址段按序取空闲地址;全满返回 nil。
func (h *Host) allocate() net.IP {
	for i := 0; i < 253; i++ {
		octet := h.next
		h.next++
		if h.next > 254 {
			h.next = 2
		}
		ip := net.IPv4(h.selfIP[0], h.selfIP[1], h.selfIP[2], octet).To4()
		if _, taken := h.byIP[ip.String()]; !taken {
			return ip
		}
	}
	return nil
}

// dispatch 把成员发来的数据分派:流帧交给可靠流层,其余按 IPv4 处理。
// 本机地址交给本机协议栈;广播与组播向全房间洪水;其余按目的地址单播转发。
func (h *Host) dispatch(m *member, pkt []byte) {
	if len(pkt) > 0 && pkt[0] < 0x40 {
		h.flow.Dispatch(m.ip, pkt) // 流帧首字节为帧类型(1~4),与 IPv4 首字节(0x4x)不重叠
		return
	}
	if len(pkt) < 20 || pkt[0]>>4 != 4 {
		return // 只转发 IPv4
	}
	dst := net.IP(pkt[16:20])
	if dst.Equal(h.selfIP) {
		h.emit(pkt)
		return
	}
	if isFlood(dst, h.subnet) {
		h.flood(m.addr.String(), pkt)
		h.emit(pkt)
		return
	}
	h.mu.RLock()
	to := h.byIP[dst.String()]
	h.mu.RUnlock()
	if to != nil && !h.isDirectPair(m.ip, dst) {
		h.rawSend(to, pkt)
	}
	// 未知目的(段外等)按无路由丢弃;已激活直连的成员对不在这里转发(防重复投递)
}

// Send 把本机协议栈发出的 IP 包送进房间:单播按目的转发,广播与组播洪水全房间。
func (h *Host) Send(pkt []byte) error {
	if len(pkt) < 20 || pkt[0]>>4 != 4 {
		return nil
	}
	dst := net.IP(pkt[16:20])
	if !isFlood(dst, h.subnet) {
		h.mu.RLock()
		to := h.byIP[dst.String()]
		h.mu.RUnlock()
		if to != nil {
			h.rawSend(to, pkt)
		}
		return nil
	}
	h.mu.RLock()
	targets := make([]*member, 0, len(h.byAddr))
	for _, m := range h.byAddr {
		if !m.pend && m.ip != nil {
			targets = append(targets, m)
		}
	}
	h.mu.RUnlock()
	for _, m := range targets {
		h.rawSend(m, pkt)
	}
	return nil
}

// handlePingQuery 处理成员发来的探测:测主机就地回音,测他人则转探并登记发起者。
func (h *Host) handlePingQuery(from *member, nonce [8]byte, targetIP net.IP) {
	if targetIP == nil || targetIP.IsUnspecified() || targetIP.Equal(h.selfIP) {
		h.rawSend(from, packPing(pongMagic, nonce, h.selfIP))
		return
	}
	h.mu.RLock()
	target := h.byIP[targetIP.String()]
	h.mu.RUnlock()
	if target == nil {
		return
	}
	h.probeMu.Lock()
	if h.relays == nil {
		h.relays = map[[8]byte]string{}
	}
	h.relays[nonce] = from.ip.String()
	h.probeMu.Unlock()
	time.AfterFunc(3*time.Second, func() {
		h.probeMu.Lock()
		delete(h.relays, nonce)
		h.probeMu.Unlock()
	})
	h.rawSend(target, packPing(pingMagic, nonce, targetIP))
}

// handlePingResult 处理探测回音:唤醒主机自己的探测,或把结果转回发起成员。
func (h *Host) handlePingResult(nonce [8]byte, fromIP net.IP) {
	h.probeMu.Lock()
	ch := h.probes[nonce]
	relayFrom, isRelay := h.relays[nonce]
	if isRelay {
		delete(h.relays, nonce)
	}
	h.probeMu.Unlock()
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
		return
	}
	if !isRelay {
		return
	}
	h.mu.RLock()
	orig := h.byIP[relayFrom]
	h.mu.RUnlock()
	if orig != nil {
		h.rawSend(orig, packPing(pongMagic, nonce, fromIP))
	}
}

// ProbeMember 测量到某成员的往返时延。
func (h *Host) ProbeMember(ipStr string) (time.Duration, error) {
	return h.ProbeMemberTimeout(ipStr, pingTimeout)
}

// ProbeMemberTimeout 同上,但可指定超时(诊断批量探测用短超时)。
func (h *Host) ProbeMemberTimeout(ipStr string, timeout time.Duration) (time.Duration, error) {
	h.mu.RLock()
	m := h.byIP[ipStr]
	h.mu.RUnlock()
	if m == nil {
		return 0, fmt.Errorf("mesh: 成员 %s 不在房中", ipStr)
	}
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return 0, err
	}
	ch := make(chan struct{}, 1)
	h.probeMu.Lock()
	if h.probes == nil {
		h.probes = map[[8]byte]chan struct{}{}
	}
	h.probes[nonce] = ch
	h.probeMu.Unlock()
	defer func() {
		h.probeMu.Lock()
		delete(h.probes, nonce)
		h.probeMu.Unlock()
	}()
	start := time.Now()
	h.rawSend(m, packPing(pingMagic, nonce, m.ip))
	select {
	case <-ch:
		return time.Since(start), nil
	case <-time.After(timeout):
		return 0, fmt.Errorf("mesh: 探测成员 %s 超时", ipStr)
	}
}

// SetVoicePair 登记一对通话成员(任一方发送的语音只转给对方)。
func (h *Host) SetVoicePair(a, b string) {
	if a == "" || b == "" || a == b {
		return
	}
	h.voiceMu.Lock()
	defer h.voiceMu.Unlock()
	if h.voicePairs == nil {
		h.voicePairs = map[string]string{}
	}
	h.voicePairs[a] = b
	h.voicePairs[b] = a
}

// ClearVoicePair 解除某成员的全部通话配对。
func (h *Host) ClearVoicePair(ip string) {
	h.voiceMu.Lock()
	defer h.voiceMu.Unlock()
	if partner, ok := h.voicePairs[ip]; ok {
		delete(h.voicePairs, partner)
	}
	delete(h.voicePairs, ip)
}

// SetVoiceSink 设置与主机通话时的语音接收回调;传 nil 停收。
func (h *Host) SetVoiceSink(fn func(fromIP string, seq uint16, audio []byte)) {
	h.voiceMu.Lock()
	defer h.voiceMu.Unlock()
	h.voiceSink = fn
}

// handleVoice 按配对表转发语音帧:对方是主机就交给本机回调,否则转给对方成员。
func (h *Host) handleVoice(from *member, seq uint16, audio []byte) {
	senderIP := from.ip.String()
	h.voiceMu.RLock()
	partner, paired := h.voicePairs[senderIP]
	sink := h.voiceSink
	muted := h.mutedPeers[senderIP]
	inChannel := h.voiceChannel[senderIP]
	selfInChannel := h.voiceChannel[h.selfIP.String()]
	var chanMembers []string
	if inChannel {
		for ip, in := range h.voiceChannel {
			if in && ip != senderIP {
				chanMembers = append(chanMembers, ip)
			}
		}
	}
	h.voiceMu.RUnlock()
	if muted {
		return
	}
	// 群语音频道:发给频道内其余成员;主机在频道内时也喂给本机播放回调。
	if inChannel {
		if selfInChannel && sink != nil {
			sink(senderIP, seq, append([]byte(nil), audio...))
		}
		h.mu.RLock()
		var targets []*member
		for _, ip := range chanMembers {
			if ip == h.selfIP.String() {
				continue
			}
			if t := h.byIP[ip]; t != nil {
				targets = append(targets, t)
			}
		}
		h.mu.RUnlock()
		for _, t := range targets {
			if h.isDirectPair(from.ip, t.ip) {
				continue // 已直连:发送方直发了,中继会造成重复帧
			}
			h.rawSend(t, packVoice(from.ip, seq, audio))
		}
		return
	}
	if !paired {
		return
	}
	if partner == h.selfIP.String() {
		if sink != nil {
			sink(senderIP, seq, append([]byte(nil), audio...))
		}
		return
	}
	h.mu.RLock()
	target := h.byIP[partner]
	h.mu.RUnlock()
	if target != nil && !h.isDirectPair(from.ip, target.ip) {
		h.rawSend(target, packVoice(from.ip, seq, audio))
	}
}

// SendVoiceChannel 把主机的一帧语音发给频道内其余全部成员。
func (h *Host) SendVoiceChannel(seq uint16, audio []byte) error {
	h.voiceMu.RLock()
	var targets []string
	for ip, in := range h.voiceChannel {
		if in && ip != h.selfIP.String() {
			targets = append(targets, ip)
		}
	}
	h.voiceMu.RUnlock()
	h.mu.RLock()
	var ms []*member
	for _, ip := range targets {
		if m := h.byIP[ip]; m != nil {
			ms = append(ms, m)
		}
	}
	h.mu.RUnlock()
	for _, m := range ms {
		h.rawSend(m, packVoice(h.selfIP, seq, audio))
	}
	return nil
}

// SendVoiceTo 把主机的一帧语音发给指定成员。
func (h *Host) SendVoiceTo(peerIP string, seq uint16, audio []byte) error {
	h.mu.RLock()
	m := h.byIP[peerIP]
	h.mu.RUnlock()
	if m == nil {
		return fmt.Errorf("mesh: 成员 %s 不在房中", peerIP)
	}
	h.rawSend(m, packVoice(h.selfIP, seq, audio))
	return nil
}

// SetMutedMember 设置成员禁言状态(语音在此丢弃;聊天由 chat 包按同一名单过滤)。
func (h *Host) SetMutedMember(ip string, muted bool) {
	h.voiceMu.Lock()
	defer h.voiceMu.Unlock()
	if h.mutedPeers == nil {
		h.mutedPeers = map[string]bool{}
	}
	if muted {
		h.mutedPeers[ip] = true
	} else {
		delete(h.mutedPeers, ip)
	}
}

// IsMutedMember 报告成员是否被禁言。
func (h *Host) IsMutedMember(ip string) bool {
	h.voiceMu.RLock()
	defer h.voiceMu.RUnlock()
	return h.mutedPeers[ip]
}

// KickMember 把成员移出房间:先发踢出帧通知对方收尾,再撤销名册与地址。
// 返回被踢成员的显示名(供界面事件使用)。
func (h *Host) KickMember(ipStr string) (string, error) {
	h.mu.RLock()
	m := h.byIP[ipStr]
	h.mu.RUnlock()
	if m == nil {
		return "", fmt.Errorf("mesh: 成员 %s 不在房中", ipStr)
	}
	h.rawSend(m, []byte(kickMagic))
	name := m.name
	h.removeMember(m)
	return name, nil
}

// SetPSK 更换入房凭证(踢人后换码:已在房成员会话不受影响,新成员须持新码)。
func (h *Host) SetPSK(psk []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.psk = append([]byte(nil), psk...)
}

// Members 返回在房成员快照,按隧道地址排序,供界面稳定展示。
func (h *Host) Members() []MemberInfo {
	h.mu.RLock()
	defer h.mu.RUnlock()
	out := make([]MemberInfo, 0, len(h.byIP))
	for _, m := range h.byIP {
		out = append(out, MemberInfo{
			Name: m.name, IP: m.ip.String(), Pub: m.pub,
			Muted: h.IsMutedMember(m.ip.String()),
			Tx:    m.outBytes.Load(), Rx: m.inBytes.Load(), Direct: true,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		return out[i].IP < out[j].IP
	})
	return out
}

// LocalOut 是交付给本机协议栈的包队列(到主机自身的与广播/组播副本)。
func (h *Host) LocalOut() <-chan []byte { return h.localOut }

// Done 返回结束信号,等待方在 Close 后据此及时退出。
func (h *Host) Done() <-chan struct{} { return h.done }

// Close 关闭套接字并发出结束信号;幂等,重复调用安全。
func (h *Host) Close() error {
	h.closeOnce.Do(func() {
		close(h.done)
		if h.flow != nil {
			h.flow.Close()
		}
		_ = h.pc.Close()
	})
	return nil
}

// writeTo 直接写套接字给指定地址,错误忽略(UDP 无重传,按丢包处理)。
func (h *Host) writeTo(to *net.UDPAddr, frame []byte) {
	_, _ = h.pc.WriteToUDP(frame, to)
}

// rawSend 加密后投递给成员;封包串行化,保护会话内的发送计数器。
func (h *Host) rawSend(m *member, pkt []byte) {
	h.sendMu.Lock()
	defer h.sendMu.Unlock()
	m.inBytes.Add(int64(len(pkt)))
	h.writeTo(m.addr, m.sess.Seal(pkt))
}

// sendAssign 把分配帧(加密)发给成员。
func (h *Host) sendAssign(m *member) {
	if m.ip == nil {
		return
	}
	ones, _ := h.subnet.Mask.Size()
	p := make([]byte, 0, len(assignMagic)+5)
	p = append(p, assignMagic...)
	p = append(p, m.ip...)
	p = append(p, byte(ones))
	h.writeTo(m.addr, m.sess.Seal(p))
}

// flood 向除来源以外的全部正式成员复制一份。
func (h *Host) flood(fromKey string, pkt []byte) {
	h.mu.RLock()
	targets := make([]*member, 0, len(h.byAddr))
	for k, m := range h.byAddr {
		if k != fromKey && !m.pend && m.ip != nil {
			targets = append(targets, m)
		}
	}
	h.mu.RUnlock()
	for _, m := range targets {
		h.rawSend(m, pkt)
	}
}

// emit 把包排进本机交付队列;队列满即丢,转发不该被慢消费方堵住。
func (h *Host) emit(pkt []byte) {
	select {
	case <-h.done:
		return
	case h.localOut <- pkt:
	default:
	}
}

// removeMember 从三张索引里彻底摘掉一个成员,并把隧道地址还回地址池。
func (h *Host) removeMember(m *member) {
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.byAddr, m.addr.String())
	delete(h.byPub, m.pub)
	if m.ip != nil {
		delete(h.byIP, m.ip.String())
		h.ClearVoicePair(m.ip.String()) // 成员离房,其通话配对一并解除
		h.voiceMu.Lock()
		delete(h.voiceChannel, m.ip.String())
		h.voiceMu.Unlock()
		// 直连对一并摘除,并通知对端拆直连(回到中继)。
		for k := range h.directPairs {
			if pairHas(k, m.ip.String()) {
				delete(h.directPairs, k)
			}
		}
		for k := range h.directReady {
			if strings.HasPrefix(k, m.ip.String()+"|") || strings.HasSuffix(k, "|"+m.ip.String()) {
				delete(h.directReady, k)
			}
		}
	}
}

func (h *Host) prunePending() {
	now := time.Now()
	for k, m := range h.byAddr {
		if m.pend && now.Sub(m.at) > pendingTTL {
			delete(h.byAddr, k)
			delete(h.byPub, m.pub)
		}
	}
}

func (h *Host) pendingCount() int {
	n := 0
	for _, m := range h.byAddr {
		if m.pend {
			n++
		}
	}
	return n
}
