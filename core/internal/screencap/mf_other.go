//go:build !windows

package screencap

// 非 Windows 平台暂无硬件编码/解码实现:上层据此回退 JPEG 路径。
type H264Encoder struct{}

func NewH264Encoder(width, height, fps, bitrate int) (*H264Encoder, error) {
	return nil, ErrUnsupported
}

func (e *H264Encoder) Encode(y, u, v []byte) ([][]byte, error) { return nil, ErrUnsupported }
func (e *H264Encoder) ForceKeyFrame()                          {}
func (e *H264Encoder) Close()                                  {}

type H264Decoder struct{}

func NewH264Decoder() (*H264Decoder, error) { return nil, ErrUnsupported }

func (d *H264Decoder) Decode(au []byte) ([]DecodedFrame, error) { return nil, ErrUnsupported }
func (d *H264Decoder) Close()                                   {}
