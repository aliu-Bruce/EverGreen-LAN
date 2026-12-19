package stream

import (
	"net"
	"sync"
	"time"
)

// transmitter 是可靠发送端:窗口内的帧交给传输层,超时重传,
// 累积确认到达后裁剪;Close 后先送完全部数据确认,再发 Close 帧。
type transmitter struct {
	sess *Session
	peer net.IP
	id   uint32

	mu         sync.Mutex
	cond       *sync.Cond
	closed     bool
	closedAt   time.Time
	closeAcked bool
	finSentAt  time.Time
	opened     bool
	openAcked  bool
	openSentAt time.Time
	nextSeq    uint32 // 下一数据帧号
	sendQ      []Frame
	qN         int // 排队待发字节
	out        map[uint32]*outstanding
	outN       int // 已发未确认字节
	rto        time.Duration
	srtt       time.Duration // 平滑往返时延(无样本时为 0)
	rttvar     time.Duration // 往返时延平均偏差
	ackedCum   uint32        // 已见最大累积确认点(下一期望帧号)
	notify     chan struct{} // 事件唤醒(入队/确认/关闭),缓冲 1 实现合并
}

type outstanding struct {
	f      Frame
	sentAt time.Time
	retx   bool // 已重传过
}

func newTransmitter(sess *Session, id uint32, peer net.IP) *transmitter {
	tx := &transmitter{
		sess:   sess,
		peer:   peer,
		id:     id,
		rto:    rtoStart,
		out:    map[uint32]*outstanding{},
		notify: make(chan struct{}, 1),
	}
	tx.cond = sync.NewCond(&tx.mu)
	return tx
}

// write 把 p 切块入队;未确认与排队字节合计达到窗口上限时阻塞(背压)。
func (tx *transmitter) write(p []byte) error {
	tx.mu.Lock()
	defer tx.mu.Unlock()
	if tx.closed {
		return ErrClosed
	}
	for len(p) > 0 {
		for tx.outN+tx.qN >= maxOutstanding {
			tx.cond.Wait()
			if tx.closed {
				return ErrClosed
			}
		}
		n := len(p)
		if n > maxChunk {
			n = maxChunk
		}
		// 一帧之后剩余的字节数在窗口内才入队,避免超大帧击穿窗口。
		// 入队即拷贝:调用方 Write 返回后会复用缓冲区,
		// 排队帧必须持有自己的字节,否则未发出的数据会被后续写入覆盖。
		tx.sendQ = append(tx.sendQ, Frame{Kind: FrameData, ID: tx.id, Seq: tx.nextSeq, Payload: append([]byte(nil), p[:n]...)})
		tx.nextSeq++
		tx.qN += n
		p = p[n:]
	}
	tx.signal()
	return nil
}

// signal 非阻塞唤醒发送守护;守护按当前状态重新计算要发什么和等多久,
// 因此事件可以合并,不必逐个处理。
func (tx *transmitter) signal() {
	select {
	case tx.notify <- struct{}{}:
	default:
	}
}

// open 发出建流帧(仅 Dial 方);未收到确认前由 watch 重发。
func (tx *transmitter) open() {
	tx.mu.Lock()
	tx.opened = true
	tx.openSentAt = time.Now()
	tx.mu.Unlock()
	tx.signal() // 唤醒守护按建流未确认状态计算重发时刻(帧可能丢失需重发)
	_ = tx.deliver(Frame{Kind: FrameOpen, ID: tx.id})
}

// onAck 累积确认 cum:seq < cum 的在途帧全部释放。
// 顺带用本次新确认的未重传帧测一次往返时延,更新重传超时:
// 超时随实际路径走(局域网毫秒级、异地数十毫秒),不再固定 200ms 等待或逐次翻倍到数秒。
func (tx *transmitter) onAck(cum uint32) {
	tx.mu.Lock()
	tx.openAcked = true // 收到任何确认即说明对端已登记该流
	now := time.Now()
	if cum > tx.ackedCum {
		// 取本次确认范围内帧号最大的一帧做样本(最新鲜、未被其后确认污染过)。
		var sample time.Duration
		found := false
		for seq := tx.ackedCum; seq < cum; seq++ {
			if o := tx.out[seq]; o != nil && !o.retx {
				sample = now.Sub(o.sentAt)
				found = true // 循环取到的是范围内最大的未重传帧
			}
		}
		tx.ackedCum = cum
		if found {
			tx.updateRTTLocked(sample)
		}
	}
	for seq := range tx.out {
		if seq < cum {
			tx.outN -= len(tx.out[seq].f.Payload)
			delete(tx.out, seq)
		}
	}
	tx.cond.Broadcast()
	tx.mu.Unlock()
	tx.signal() // 窗口腾空后守护立刻把排队帧发出去,不必等节拍
}

// updateRTTLocked 按 RFC6298 的平滑公式更新往返时延与重传超时(须已持 mu)。
func (tx *transmitter) updateRTTLocked(sample time.Duration) {
	if sample <= 0 {
		sample = time.Millisecond // 回环直递时样本可能为 0
	}
	if tx.srtt == 0 {
		tx.srtt = sample
		tx.rttvar = sample / 2
	} else {
		err := tx.srtt - sample
		if err < 0 {
			err = -err
		}
		tx.rttvar = tx.rttvar*3/4 + err/4
		tx.srtt = tx.srtt*7/8 + sample/8
	}
	tx.rto = tx.srtt + 4*tx.rttvar
	if tx.rto < rtoMin {
		tx.rto = rtoMin
	}
	if tx.rto > rtoMax {
		tx.rto = rtoMax
	}
}

// ack 立即回一帧累积确认。
func (tx *transmitter) ack(cum uint32) {
	_ = tx.deliver(Frame{Kind: FrameAck, ID: tx.id, Ack: cum})
}

// closeAck 回一帧关闭确认。
func (tx *transmitter) closeAck(finSeq uint32) {
	_ = tx.deliver(Frame{Kind: FrameCloseAck, ID: tx.id, Ack: finSeq})
}

// onCloseAck 对端已确认关闭,停止重传 Close。
func (tx *transmitter) onCloseAck(cum uint32) {
	tx.mu.Lock()
	if cum >= tx.nextSeq {
		tx.closeAcked = true
	}
	tx.cond.Broadcast()
	tx.mu.Unlock()
	tx.signal()
}

// close 置关闭标志;Close 帧由 watch 在数据全部确认后补发。
func (tx *transmitter) close() {
	tx.mu.Lock()
	if !tx.closed {
		tx.closed = true
		tx.closedAt = time.Now()
		tx.cond.Broadcast()
	}
	tx.mu.Unlock()
	tx.signal()
}

// watch 是发送守护:把排队帧送进窗口、重传超时帧,关闭且数据清空后发 Close 并退出。
//
// 事件驱动:入队/确认/关闭经 signal 立立刻唤醒,不再固定节拍空转,
// 等待时长按最近的到期时刻(下一帧超时、建流/关闭重发、关闭宽限期)计算;
// 无任何到期时刻时无限等待事件(空闲流零唤醒)。
//
// 纪律:调用 Deliver 绝不持锁——投递可能同步触发对端回调链,
// 对端回执又会拿本结构的锁,持锁会死锁。
func (tx *transmitter) watch() {
	for {
		tx.mu.Lock()
		now := time.Now()
		// 数据已全部确认且关闭握手完成:退出。
		if tx.closed && tx.openAcked && len(tx.sendQ) == 0 && tx.outN == 0 && tx.closeAcked {
			tx.mu.Unlock()
			tx.sess.deregister(tx.id)
			return
		}
		if tx.closed && now.Sub(tx.closedAt) > closeGrace {
			// 对端长时间不确认:放弃剩余数据,不再占着资源。
			tx.mu.Unlock()
			tx.sess.deregister(tx.id)
			return
		}
		var batch []Frame
		// 建流未确认且已到期:重发 Open。
		if tx.opened && !tx.openAcked && now.Sub(tx.openSentAt) >= tx.rto {
			tx.openSentAt = now
			tx.rto = minDur(tx.rto*2, rtoMax)
			batch = append(batch, Frame{Kind: FrameOpen, ID: tx.id})
		}
		// 数据清空后补发(或重发)Close,直到对端回 CloseAck。
		if tx.closed && tx.openAcked && len(tx.sendQ) == 0 && tx.outN == 0 &&
			(tx.finSentAt.IsZero() || now.Sub(tx.finSentAt) >= tx.rto) {
			tx.finSentAt = now
			batch = append(batch, Frame{Kind: FrameClose, ID: tx.id, Ack: tx.nextSeq})
		}
		// 窗口内有空位:把排队帧送出去。
		for len(tx.sendQ) > 0 && tx.outN < maxOutstanding {
			f := tx.sendQ[0]
			n := len(f.Payload)
			if tx.outN > 0 && tx.outN+n > maxOutstanding {
				break
			}
			tx.sendQ = tx.sendQ[1:]
			tx.qN -= n
			tx.out[f.Seq] = &outstanding{f: f, sentAt: now}
			tx.outN += n
			batch = append(batch, f)
		}
		// 重传超时帧。
		retrans := 0
		for _, o := range tx.out {
			if now.Sub(o.sentAt) >= tx.rto {
				o.sentAt = now
				o.retx = true
				batch = append(batch, o.f)
				retrans++
			}
		}
		if retrans > 0 {
			tx.rto = minDur(tx.rto*2, rtoMax)
		}
		wait := tx.nextWaitLocked(now)
		tx.mu.Unlock()

		for _, f := range batch {
			_ = tx.deliver(f)
		}
		if len(batch) > 0 {
			continue // 刚发完一批,立刻重算状态(可能还有得发,或转入等待)
		}
		if wait < 0 {
			<-tx.notify // 空闲且无到期时刻:等下一次事件
			continue
		}
		if wait == 0 {
			wait = time.Millisecond // 防到期时刻算出 0 时忙转
		}
		timer := time.NewTimer(wait)
		select {
		case <-tx.notify:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// nextWaitLocked 计算距最近到期时刻的时长(须已持 mu);无到期时刻返回 -1。
// 在途帧的到期时刻用最早未确认帧近似:帧按序发送,该帧的超时点通常即
// 整批超时的起点;其余帧在同一次扫描里一并判到期。
func (tx *transmitter) nextWaitLocked(now time.Time) time.Duration {
	wait := time.Duration(-1)
	consider := func(d time.Duration) {
		if d < 0 {
			d = 0
		}
		if wait < 0 || d < wait {
			wait = d
		}
	}
	if tx.opened && !tx.openAcked {
		consider(tx.openSentAt.Add(tx.rto).Sub(now))
	}
	if tx.closed {
		consider(tx.closedAt.Add(closeGrace).Sub(now))
		if tx.openAcked && len(tx.sendQ) == 0 && tx.outN == 0 && !tx.closeAcked && !tx.finSentAt.IsZero() {
			consider(tx.finSentAt.Add(tx.rto).Sub(now))
		}
	}
	if tx.outN > 0 {
		if o := tx.out[tx.ackedCum]; o != nil {
			consider(o.sentAt.Add(tx.rto).Sub(now))
		} else {
			consider(tx.rto)
		}
	}
	return wait
}

// deliver 把帧交给传输层(不持锁)。
func (tx *transmitter) deliver(f Frame) error {
	return tx.sess.t.Deliver(tx.peer, packFrame(f))
}
