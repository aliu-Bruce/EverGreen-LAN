// μ-law(G.711)编解码:语音帧统一用 8kHz μ-law 160 字节/20ms,
// 64kbps,实现为业界标准分段算法(与系统电话网互通的编码表一致)。
package voice

var muLawSegEnd = [8]int{0xFF, 0x1FF, 0x3FF, 0x7FF, 0xFFF, 0x1FFF, 0x3FFF, 0x7FFF}

// EncodeMuLaw 把一个 16 位采样编码为 μ-law 字节。
func EncodeMuLaw(sample int16) byte {
	const bias = 0x84
	const clip = 32635
	var sign uint8
	s := int(sample)
	if s < 0 {
		sign = 0x80
		s = -s
	}
	s += bias
	if s > clip {
		s = clip
	}
	seg := 0
	for seg < 8 && s > muLawSegEnd[seg] {
		seg++
	}
	var u uint8
	if seg >= 8 {
		u = 0x7F
	} else {
		u = uint8((s>>(seg+3))&0x0F) | uint8(seg<<4)
	}
	return ^(sign | u)
}

// DecodeMuLaw 把一个 μ-law 字节还原为 16 位采样。
func DecodeMuLaw(u uint8) int16 {
	u = ^u
	sign := u & 0x80
	seg := (u >> 4) & 0x07
	t := (int(u&0x0F)<<3 + 0x84) << seg
	t -= 0x84
	if sign != 0 {
		t = -t
	}
	return int16(t)
}

// EncodeFrame 把一帧 16 位 PCM 小端采样批量编码为 μ-law;长度不足补零。
func EncodeFrame(pcm []byte) []byte {
	n := len(pcm) / 2
	out := make([]byte, n)
	for i := 0; i < n; i++ {
		s := int16(uint16(pcm[2*i]) | uint16(pcm[2*i+1])<<8)
		out[i] = EncodeMuLaw(s)
	}
	return out
}

// DecodeFrame 把一帧 μ-law 解码为 16 位小端 PCM。
func DecodeFrame(mu []byte) []byte {
	out := make([]byte, len(mu)*2)
	for i, u := range mu {
		s := uint16(DecodeMuLaw(u))
		out[2*i] = byte(s)
		out[2*i+1] = byte(s >> 8)
	}
	return out
}
