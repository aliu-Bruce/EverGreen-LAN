package stream

import "time"

// 可靠传输参数:所有涉及传输行为的代码以此为准。
const (
	// maxOutstanding 是未确认加排队字节的上限,即发送窗口(背压来源)。
	// 吞吐上限约等于 窗口/往返时延:256KB 窗口在 50ms 往返下只有约 40Mbps,
	// 南北异地(经房主或直连长路径)下更低;8MiB 覆盖 100Mbps~1Gbps、
	// 50~100ms 往返的在途带宽积,代价是每流至多约 8MiB 在途缓冲。
	maxOutstanding = 8 * 1024 * 1024

	// maxChunk 是单个数据帧载荷上限。
	// 取 1200B:整帧额外开销约 74B(流头 18B + 加密 nonce/标签 28B +
	// UDP/IP 头 28B),总长约 1274B,不超过 IPv6 最小 MTU 1280B,
	// 任何路径都不会 IP 分片;旧 32KB 一帧会被分成约 23 个分片,
	// 丢一片即整帧作废重传,丢包率被放大一个数量级。
	maxChunk = 1200

	// rtoStart 是首个样本到达前的初始重传超时;之后由实测往返时延
	// 自适应计算(rtoMin~rtoMax),超时重传时临时翻倍,新样本到达后复位。
	rtoStart = 200 * time.Millisecond
	rtoMin   = 20 * time.Millisecond
	rtoMax   = 3 * time.Second

	// closeGrace 关闭后等待对端确认的宽限期,超时放弃剩余数据。
	closeGrace = 15 * time.Second

	// acceptTimeout 等待对端建流的最长时间。
	acceptTimeout = 30 * time.Second
)

func minDur(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}
