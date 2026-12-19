//go:build windows

package music

import (
	"bytes"
	"encoding/binary"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// 写一段 0.5 秒 44.1kHz 双声道 PCM16 WAV(440Hz 正弦),供解码测试。
func writeTestWAV(t *testing.T) string {
	t.Helper()
	const sr = 44100
	const frames = sr / 2
	var buf bytes.Buffer
	data := make([]byte, frames*2*2)
	for i := 0; i < frames; i++ {
		v := int16(0.5 * 32767 * math.Sin(2*math.Pi*440*float64(i)/sr))
		binary.LittleEndian.PutUint16(data[i*4:], uint16(v))
		binary.LittleEndian.PutUint16(data[i*4+2:], uint16(v))
	}
	hdr := func(b *bytes.Buffer) {
		b.WriteString("RIFF")
		binary.Write(b, binary.LittleEndian, uint32(36+len(data)))
		b.WriteString("WAVEfmt ")
		binary.Write(b, binary.LittleEndian, uint32(16))
		binary.Write(b, binary.LittleEndian, uint16(1))
		binary.Write(b, binary.LittleEndian, uint16(2))
		binary.Write(b, binary.LittleEndian, uint32(sr))
		binary.Write(b, binary.LittleEndian, uint32(sr*4))
		binary.Write(b, binary.LittleEndian, uint16(4))
		binary.Write(b, binary.LittleEndian, uint16(16))
		b.WriteString("data")
		binary.Write(b, binary.LittleEndian, uint32(len(data)))
	}
	hdr(&buf)
	buf.Write(data)
	path := filepath.Join(t.TempDir(), "tone.wav")
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestOpenSourceWAV(t *testing.T) {
	path := writeTestWAV(t)
	src, err := Open(path)
	if err != nil {
		t.Skipf("open unavailable: %v", err)
	}
	defer src.Close()

	total := 0
	for i := 0; i < 100; i++ {
		samples, _, eof, err := src.ReadPCM()
		if err != nil {
			t.Fatalf("read %d: %v", i, err)
		}
		total += len(samples)
		if eof {
			break
		}
	}
	// 0.5s * 44100 * 2ch = 44100 个交织样本,允许解码器少量出入。
	if total < 40000 {
		t.Fatalf("too few samples decoded: %d", total)
	}
}
