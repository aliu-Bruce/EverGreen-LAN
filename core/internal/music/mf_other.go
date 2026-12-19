//go:build !windows

package music

// 非 Windows 平台暂无音频管线实现。

type mfSource struct{}

func openSource(path string) (*mfSource, error) { return nil, ErrUnsupported }

func (s *mfSource) readPCM() ([]float32, int64, bool, error) {
	return nil, 0, false, ErrUnsupported
}

func (s *mfSource) close() {}

type aacEncoder struct{}

func newAACEncoder(sampleRate, channels, bitrate int) (*aacEncoder, error) {
	return nil, ErrUnsupported
}

func (e *aacEncoder) encode(pcm []float32) ([][]byte, error) { return nil, ErrUnsupported }
func (e *aacEncoder) close()                                 {}

type aacDecoder struct{}

func newAACDecoder() (*aacDecoder, error) { return nil, ErrUnsupported }

func (d *aacDecoder) decode(au []byte) ([]float32, error) { return nil, ErrUnsupported }
func (d *aacDecoder) close()                              {}

type mfPlayer struct{}

func newPlayer() (*mfPlayer, error)      { return nil, ErrUnsupported }
func (p *mfPlayer) enqueue(pcm16 []byte) {}
func (p *mfPlayer) close()               {}
