// Package music 实现房间全局音乐的音频面:本地文件解码 → AAC 编码分发 → 解码播放。
// 平台差异收在本包(Windows 走 Media Foundation),上层只看到 PCM/AU 字节。
package music

import (
	"errors"
	"fmt"
)

// ErrUnsupported 表示当前平台还没有音频管线实现。
var ErrUnsupported = errors.New("music: 当前平台暂不支持音乐播放")

// SampleRate 全房统一的音乐采样率;源文件在解码时重采样到此值。
const SampleRate = 44100

// Channels 声道数(立体声)。
const Channels = 2

// FrameSamples AAC 一帧的样本数(每声道)。
const FrameSamples = 1024

// Source 是一个已打开的本地音频文件,逐块吐出统一格式的浮点 PCM。
type Source struct {
	impl *mfSource
	path string
}

// Open 打开本地音频文件(MP3/AAC/WAV/FLAC 等系统能解的格式),输出统一 44.1kHz 双声道 float32。
func Open(path string) (*Source, error) {
	s, err := openSource(path)
	if err != nil {
		return nil, err
	}
	return &Source{impl: s, path: path}, nil
}

// Path 返回源文件路径(仅展示)。
func (s *Source) Path() string { return s.path }

// ReadPCM 读一块交织 float32 PCM(立体声),pts 为 100ns 时间戳;读尽时 eof 为 true。
func (s *Source) ReadPCM() (samples []float32, pts int64, eof bool, err error) {
	return s.impl.readPCM()
}

// Close 释放解码资源。
func (s *Source) Close() {
	if s.impl != nil {
		s.impl.close()
		s.impl = nil
	}
}

// Encoder 把交织 float32 PCM 编成 AAC 访问单元。
type Encoder struct{ impl *aacEncoder }

// NewAACEncoder 创建编码器(sampleRate/channels 与源一致,bitrate 为目标码率bps)。
func NewAACEncoder(sampleRate, channels, bitrate int) (*Encoder, error) {
	e, err := newAACEncoder(sampleRate, channels, bitrate)
	if err != nil {
		return nil, err
	}
	return &Encoder{impl: e}, nil
}

// Encode 喂入恰好 FrameSamples*channels 个样本,返回本次吐出的访问单元(可能为空)。
func (e *Encoder) Encode(pcm []float32) ([][]byte, error) {
	return e.impl.encode(pcm)
}

// Close 释放编码器。
func (e *Encoder) Close() {
	if e.impl != nil {
		e.impl.close()
		e.impl = nil
	}
}

// Decoder 把 AAC 访问单元解回交织 float32 PCM。
type Decoder struct{ impl *aacDecoder }

// NewAACDecoder 创建解码器。
func NewAACDecoder() (*Decoder, error) {
	d, err := newAACDecoder()
	if err != nil {
		return nil, err
	}
	return &Decoder{impl: d}, nil
}

// Decode 解一个访问单元,返回解出的 PCM 片段(可能为空:解码器延迟中)。
func (d *Decoder) Decode(au []byte) ([]float32, error) {
	return d.impl.decode(au)
}

// Close 释放解码器。
func (d *Decoder) Close() {
	if d.impl != nil {
		d.impl.close()
		d.impl = nil
	}
}

// Player 是默认输出设备的立体声播放器(16-bit PCM 入队,内部缓冲播放)。
type Player struct{ impl *mfPlayer }

// NewPlayer 打开默认输出设备;无设备时返回错误。
func NewPlayer() (*Player, error) {
	p, err := newPlayer()
	if err != nil {
		return nil, fmt.Errorf("music: 打开播放设备失败: %w", err)
	}
	return &Player{impl: p}, nil
}

// Enqueue 入队一段 16-bit 小端交织 PCM(拷一份);队列太长时丢最旧。
func (p *Player) Enqueue(pcm16 []byte) {
	if p.impl != nil {
		p.impl.enqueue(pcm16)
	}
}

// Close 停止播放并释放设备。
func (p *Player) Close() {
	if p.impl != nil {
		p.impl.close()
		p.impl = nil
	}
}

// FloatToPCM16 把 float32 削顶转 16-bit 小端字节(供播放器与测试共用)。
func FloatToPCM16(samples []float32) []byte {
	out := make([]byte, len(samples)*2)
	for i, f := range samples {
		var v int
		if f > 1 {
			f = 1
		} else if f < -1 {
			f = -1
		}
		v = int(f * 32767)
		if f < 0 {
			v = int(f * 32768)
		}
		u := uint16(int16(v))
		out[i*2] = byte(u)
		out[i*2+1] = byte(u >> 8)
	}
	return out
}
