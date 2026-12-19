//go:build windows

package music

// Media Foundation AAC 编解码器封装(同步 MFT 直调,流程与视频编码器同构)。

import (
	"fmt"
	"sync"
	"unsafe"
)

type aacEncoder struct {
	transform uintptr
	inSample  uintptr
	inBuf     uintptr
	outBufSz  int
	inPCM     bool // 输入类型是 PCM16(Encode 时把 float 转 int16)
	channels  int
	frameIdx  int64
	closed    bool
	mu        sync.Mutex
}

func newAACEncoder(sampleRate, channels, bitrate int) (*aacEncoder, error) {
	if err := mfStartup(); err != nil {
		return nil, err
	}
	enc := &aacEncoder{channels: channels, outBufSz: 64 << 10}
	outInfo := regTypeInfoX{gAudioMajor, gAAC}
	attempts := []struct {
		flags uint32
		in    *regTypeInfoX
		out   *regTypeInfoX
	}{
		{0x11, nil, &outInfo},
		{0x3F, nil, &outInfo},
		{0x3F, nil, nil},
	}
	var lastErr error
	for _, at := range attempts {
		acts, count, err := enumMFTs(&gCatAudioEnc, at.flags, at.in, at.out)
		if err != nil || count == 0 {
			continue
		}
		for i := 0; i < int(count); i++ {
			act := activateAt(acts, i)
			if err := enc.configure(act, sampleRate, bitrate); err == nil {
				freeActivates(acts, count)
				return enc, nil
			} else {
				lastErr = err
			}
		}
		freeActivates(acts, count)
	}
	mfShutdown()
	if lastErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, lastErr)
	}
	return nil, ErrUnsupported
}

func (e *aacEncoder) configure(act uintptr, sampleRate, bitrate int) error {
	var transform uintptr
	if hr := mfCall(act, 33, uintptr(unsafe.Pointer(&gIIDTransform)), uintptr(unsafe.Pointer(&transform))); hr != 0 || transform == 0 {
		return fmt.Errorf("ActivateObject 0x%x", uint32(hr))
	}
	fail := func(err error) error {
		mfRelease(transform)
		if e.transform == transform {
			e.transform = 0
		}
		return err
	}
	e.transform = transform

	// 输出类型:取第一个可用类型,改码率/声道/采样率后定型。
	var availOut uintptr
	if hr := mfCall(transform, 14, 0, 0, uintptr(unsafe.Pointer(&availOut))); hr != 0 || availOut == 0 {
		return fail(fmt.Errorf("GetOutputAvailableType 0x%x", uint32(hr)))
	}
	outMT, err := mfNewMediaType()
	if err != nil {
		mfRelease(availOut)
		return fail(err)
	}
	mfCall(availOut, 32, outMT)
	mfRelease(availOut)
	mtSetU32(outMT, &attrChannels, uint32(e.channels))
	mtSetU32(outMT, &attrSampleRate, uint32(sampleRate))
	if bitrate > 0 {
		mtSetU32(outMT, &attrAvgBps, uint32(bitrate/8))
		mtSetU32(outMT, &attrBitrate, uint32(bitrate))
	}
	if hr := mfCall(transform, 16, 0, outMT, 0); hr != 0 {
		mfRelease(outMT)
		return fail(fmt.Errorf("SetOutputType 0x%x", uint32(hr)))
	}
	mfRelease(outMT)

	// 输入类型:优先 PCM16(微软 AAC 编码器实际吃 PCM16 的字节序;FLOAT 项存在但喂 float 会被当 PCM 解读),
	// 没有 PCM 再用 FLOAT 并在 Encode 里直传 float。
	var inMT uintptr
	found := false
	for _, want := range []mguid{gPCM, gFloat} {
		if found {
			break
		}
		for idx := 0; idx < 8 && !found; idx++ {
			var availIn uintptr
			if hr := mfCall(transform, 13, 0, uintptr(idx), uintptr(unsafe.Pointer(&availIn))); hr != 0 || availIn == 0 {
				continue
			}
			sub, serr := mtGetGUID(availIn, &attrSubtype)
			if serr == nil && sub == want {
				mt, merr := mfNewMediaType()
				if merr != nil {
					mfRelease(availIn)
					return fail(merr)
				}
				mfCall(availIn, 32, mt)
				mtSetU32(mt, &attrChannels, uint32(e.channels))
				mtSetU32(mt, &attrSampleRate, uint32(sampleRate))
				mtSetU32(mt, &attrBitsPer, 16)
				if hr := mfCall(transform, 15, 0, mt, 0); hr == 0 {
					inMT = mt
					found = true
					e.inPCM = want == gPCM
				} else {
					mfRelease(mt)
				}
			}
			mfRelease(availIn)
		}
	}
	if !found {
		return fail(fmt.Errorf("没有 PCM/FLOAT 输入类型"))
	}
	mfRelease(inMT)

	var info struct{ CBSize, CBMaxLen, CBAlign uint32 }
	mfCall(transform, 7, 0, uintptr(unsafe.Pointer(&info)))
	if info.CBMaxLen > 0 {
		e.outBufSz = int(info.CBMaxLen)
	}
	if e.outBufSz < 64<<10 {
		e.outBufSz = 64 << 10
	}

	need := FrameSamples * e.channels * 4
	var sample, buf uintptr
	if hr, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&sample))); hr != 0 {
		return fail(fmt.Errorf("MFCreateSample 0x%x", uint32(hr)))
	}
	if hr, _, _ := procMFCreateMemBuf.Call(uintptr(need), uintptr(unsafe.Pointer(&buf))); hr != 0 {
		mfRelease(sample)
		return fail(fmt.Errorf("MFCreateMemoryBuffer 0x%x", uint32(hr)))
	}
	if hr := mfCall(sample, 42, buf); hr != 0 {
		mfRelease(sample)
		mfRelease(buf)
		return fail(fmt.Errorf("AddBuffer 0x%x", uint32(hr)))
	}
	e.inSample, e.inBuf = sample, buf
	mfCall(transform, 23, 0x10000000, 0) // NOTIFY_BEGIN_STREAMING
	return nil
}

func (e *aacEncoder) encode(pcm []float32) ([][]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed || e.transform == 0 {
		return nil, fmt.Errorf("music: 编码器已关闭")
	}
	want := FrameSamples * e.channels
	if len(pcm) != want {
		return nil, fmt.Errorf("music: AAC 输入样本数应为 %d,实际 %d", want, len(pcm))
	}
	var ptr unsafe.Pointer
	var maxLen, curLen uint32
	if hr := mfCall(e.inBuf, 3, uintptr(unsafe.Pointer(&ptr)), uintptr(unsafe.Pointer(&maxLen)), uintptr(unsafe.Pointer(&curLen))); hr != 0 {
		return nil, fmt.Errorf("music: 输入缓冲 Lock 0x%x", uint32(hr))
	}
	var nbytes int
	if e.inPCM {
		dst := unsafe.Slice((*int16)(ptr), len(pcm))
		for i, f := range pcm {
			if f > 1 {
				f = 1
			} else if f < -1 {
				f = -1
			}
			dst[i] = int16(f * 32767)
		}
		nbytes = len(pcm) * 2
	} else {
		dst := unsafe.Slice((*float32)(ptr), len(pcm))
		copy(dst, pcm)
		nbytes = len(pcm) * 4
	}
	mfCall(e.inBuf, 4)
	mfCall(e.inBuf, 6, uintptr(nbytes))
	dur := int64(FrameSamples) * 10_000_000 / int64(SampleRate)
	mfCall(e.inSample, 36, uintptr(e.frameIdx*dur))
	mfCall(e.inSample, 38, uintptr(dur))

	var aus [][]byte
	hr := mfCall(e.transform, 24, 0, e.inSample, 0)
	if hr == hrNotAccepting2 {
		drained, derr := e.drainLocked()
		aus = append(aus, drained...)
		if derr == nil {
			hr = mfCall(e.transform, 24, 0, e.inSample, 0)
		}
	}
	if hr != 0 {
		return aus, nil
	}
	e.frameIdx++
	drained, derr := e.drainLocked()
	aus = append(aus, drained...)
	if derr != nil {
		return aus, derr
	}
	return aus, nil
}

func (e *aacEncoder) drainLocked() ([][]byte, error) {
	var out [][]byte
	for i := 0; i < 8; i++ {
		au, needInput, err := e.processOutputOnce()
		if needInput {
			break
		}
		if err != nil {
			return out, err
		}
		if len(au) > 0 {
			out = append(out, au)
		}
	}
	return out, nil
}

func (e *aacEncoder) processOutputOnce() ([]byte, bool, error) {
	var sample uintptr
	if hr, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&sample))); hr != 0 {
		return nil, false, fmt.Errorf("music: 输出样本失败 0x%x", uint32(hr))
	}
	defer mfRelease(sample)
	var buf uintptr
	if hr, _, _ := procMFCreateMemBuf.Call(uintptr(e.outBufSz), uintptr(unsafe.Pointer(&buf))); hr != 0 {
		return nil, false, fmt.Errorf("music: 输出缓冲失败 0x%x", uint32(hr))
	}
	mfCall(sample, 42, buf)
	mfRelease(buf)
	od := mfOutputData{Sample: sample}
	var status uint32
	hr := mfCall(e.transform, 25, 0, 1, uintptr(unsafe.Pointer(&od)), uintptr(unsafe.Pointer(&status)))
	if hr == hrNeedInput2 {
		return nil, true, nil
	}
	if hr != 0 {
		return nil, false, fmt.Errorf("music: ProcessOutput(编码) 0x%x", uint32(hr))
	}
	data, err := sampleToBytes(sample)
	if err != nil {
		return nil, false, err
	}
	return data, false, nil
}

func (e *aacEncoder) close() {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.closed {
		return
	}
	e.closed = true
	if e.transform != 0 {
		// 先 drain 余帧再收尾(尽力即可)。
		_, _ = e.drainLocked()
		mfCall(e.transform, 23, 0x10000002, 0)
		mfCall(e.transform, 23, 0x10000001, 0)
	}
	mfRelease(e.inSample)
	mfRelease(e.inBuf)
	e.inSample, e.inBuf = 0, 0
	mfRelease(e.transform)
	e.transform = 0
	mfShutdown()
}

// ---- 解码器 ----

type aacDecoder struct {
	transform uintptr
	inMT      uintptr
	outMT     uintptr
	outFloat  bool // 输出是 float32(优先)还是 PCM16
	frameIdx  int64
	closed    bool
	mu        sync.Mutex
}

func newAACDecoder() (*aacDecoder, error) {
	if err := mfStartup(); err != nil {
		return nil, err
	}
	dec := &aacDecoder{}
	inInfo := regTypeInfoX{gAudioMajor, gAAC}
	attempts := []struct {
		flags uint32
		in    *regTypeInfoX
	}{
		{0x11, &inInfo},
		{0x11, nil},
		{0x3F, nil},
	}
	var lastErr error
	for _, at := range attempts {
		acts, count, err := enumMFTs(&gCatAudioDec, at.flags, at.in, nil)
		if err != nil || count == 0 {
			continue
		}
		for i := 0; i < int(count); i++ {
			act := activateAt(acts, i)
			if err := dec.configure(act); err == nil {
				freeActivates(acts, count)
				return dec, nil
			} else {
				lastErr = err
			}
		}
		freeActivates(acts, count)
	}
	mfShutdown()
	if lastErr != nil {
		return nil, fmt.Errorf("%w: %v", ErrUnsupported, lastErr)
	}
	return nil, ErrUnsupported
}

func (d *aacDecoder) configure(act uintptr) error {
	var transform uintptr
	if hr := mfCall(act, 33, uintptr(unsafe.Pointer(&gIIDTransform)), uintptr(unsafe.Pointer(&transform))); hr != 0 || transform == 0 {
		return fmt.Errorf("ActivateObject 0x%x", uint32(hr))
	}
	d.transform = transform
	fail := func(err error) error {
		mfRelease(d.inMT)
		d.inMT = 0
		mfRelease(d.outMT)
		d.outMT = 0
		mfRelease(transform)
		if d.transform == transform {
			d.transform = 0
		}
		return err
	}

	// 先定输入:枚举它接受的输入类型,挑 AAC 家族的(AAC/ADTS)拷一份定型。
	inSet := false
	for idx := 0; idx < 16 && !inSet; idx++ {
		var avail uintptr
		if hr := mfCall(transform, 13, 0, uintptr(idx), uintptr(unsafe.Pointer(&avail))); hr != 0 || avail == 0 {
			continue
		}
		sub, serr := mtGetGUID(avail, &attrSubtype)
		if serr != nil || (sub.D1 != gAAC.D1 && sub.D1 != 0x1600) {
			mfRelease(avail)
			continue
		}
		mt, merr := mfNewMediaType()
		if merr != nil {
			mfRelease(avail)
			return fail(merr)
		}
		mfCall(avail, 32, mt)
		mfRelease(avail)
		mtSetU32(mt, &attrChannels, Channels)
		mtSetU32(mt, &attrSampleRate, SampleRate)
		if hr := mfCall(transform, 15, 0, mt, 0); hr == 0 {
			d.inMT = mt
			inSet = true
		} else {
			mfRelease(mt)
		}
	}
	if !inSet {
		return fail(fmt.Errorf("没有可用的 AAC 输入类型"))
	}

	var outMT uintptr
	foundFloat := false
	for idx := 0; idx < 16 && outMT == 0; idx++ {
		var avail uintptr
		if hr := mfCall(transform, 14, 0, uintptr(idx), uintptr(unsafe.Pointer(&avail))); hr != 0 || avail == 0 {
			continue
		}
		sub, serr := mtGetGUID(avail, &attrSubtype)
		isFloat := serr == nil && sub == gFloat
		isPCM := serr == nil && sub == gPCM
		if !isFloat && !isPCM {
			mfRelease(avail)
			continue
		}
		mt, merr := mfNewMediaType()
		if merr != nil {
			mfRelease(avail)
			return fail(merr)
		}
		mfCall(avail, 32, mt)
		mfRelease(avail)
		if hr := mfCall(transform, 16, 0, mt, 0); hr != 0 {
			mfRelease(mt)
			continue
		}
		outMT = mt
		foundFloat = isFloat
		if isFloat {
			break // FLOAT 优先,直接用
		}
		// 先记着 PCM 候选,继续找 FLOAT;找不到再用它(循环后 accommodated)。
		// 这里 outMT 已设为 PCM 时不能再覆盖:改为记住后继续找,找到 FLOAT 再替换。
		// 简化处理:PCM 也足够用(转 float 即可),直接定型。
		break
	}
	if outMT == 0 {
		return fail(fmt.Errorf("没有可用的解码输出类型"))
	}
	d.outMT = outMT
	d.outFloat = foundFloat
	mfCall(transform, 23, 0x10000000, 0)
	return nil
}

func (d *aacDecoder) decode(au []byte) ([]float32, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed || d.transform == 0 {
		return nil, fmt.Errorf("music: 解码器已关闭")
	}
	sample, buf, err := makeSampleFromBytes(au)
	if err != nil {
		return nil, err
	}
	dur := int64(FrameSamples) * 10_000_000 / int64(SampleRate)
	mfCall(sample, 36, uintptr(d.frameIdx*dur))
	mfCall(sample, 38, uintptr(dur))
	hr := mfCall(d.transform, 24, 0, sample, 0)
	mfRelease(sample)
	mfRelease(buf)
	if hr == hrNotAccepting2 {
		pcm, derr := d.drainLocked()
		if derr != nil {
			return pcm, derr
		}
		s2, b2, err2 := makeSampleFromBytes(au)
		if err2 != nil {
			return pcm, err2
		}
		mfCall(s2, 36, uintptr(d.frameIdx*dur))
		mfCall(s2, 38, uintptr(dur))
		hr = mfCall(d.transform, 24, 0, s2, 0)
		mfRelease(s2)
		mfRelease(b2)
		if hr != 0 {
			return pcm, nil
		}
	} else if hr != 0 {
		return nil, fmt.Errorf("music: ProcessInput(解码) 0x%x", uint32(hr))
	}
	d.frameIdx++
	return d.drainLocked()
}

func (d *aacDecoder) drainLocked() ([]float32, error) {
	var all []float32
	for i := 0; i < 8; i++ {
		raw, needInput, err := d.processOutputOnce()
		if needInput {
			break
		}
		if err != nil {
			return all, err
		}
		if len(raw) > 0 {
			all = append(all, bytesToFloats(raw, d.outKind())...)
		}
	}
	return all, nil
}

func (d *aacDecoder) outKind() int {
	if d.outFloat {
		return 0
	}
	return 1
}

func (d *aacDecoder) processOutputOnce() ([]byte, bool, error) {
	var sample uintptr
	if hr, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&sample))); hr != 0 {
		return nil, false, fmt.Errorf("music: 输出样本失败 0x%x", uint32(hr))
	}
	defer mfRelease(sample)
	var buf uintptr
	if hr, _, _ := procMFCreateMemBuf.Call(uintptr(64<<10), uintptr(unsafe.Pointer(&buf))); hr != 0 {
		return nil, false, fmt.Errorf("music: 输出缓冲失败 0x%x", uint32(hr))
	}
	mfCall(sample, 42, buf)
	mfRelease(buf)
	od := mfOutputData{Sample: sample}
	var status uint32
	hr := mfCall(d.transform, 25, 0, 1, uintptr(unsafe.Pointer(&od)), uintptr(unsafe.Pointer(&status)))
	if hr == hrNeedInput2 {
		return nil, true, nil
	}
	if hr == streamChangeHR {
		// 输出格式变化(如首帧后):按当前类型重设并重试一次。
		var cur uintptr
		if hr2 := mfCall(d.transform, 18, 0, uintptr(unsafe.Pointer(&cur))); hr2 == 0 && cur != 0 {
			mfCall(d.transform, 16, 0, cur, 0)
			mfRelease(cur)
			var s2 uintptr
			if hr3, _, _ := procMFCreateSample.Call(uintptr(unsafe.Pointer(&s2))); hr3 == 0 {
				var b2 uintptr
				if hr4, _, _ := procMFCreateMemBuf.Call(uintptr(64<<10), uintptr(unsafe.Pointer(&b2))); hr4 == 0 {
					mfCall(s2, 42, b2)
					mfRelease(b2)
					od2 := mfOutputData{Sample: s2}
					hr = mfCall(d.transform, 25, 0, 1, uintptr(unsafe.Pointer(&od2)), uintptr(unsafe.Pointer(&status)))
					if hr == 0 {
						data, err := sampleToBytes(s2)
						mfRelease(s2)
						return data, false, err
					}
					mfRelease(s2)
				}
			}
		}
		return nil, false, fmt.Errorf("music: ProcessOutput(解码) STREAM_CHANGE 未恢复")
	}
	if hr != 0 {
		return nil, false, fmt.Errorf("music: ProcessOutput(解码) 0x%x", uint32(hr))
	}
	data, err := sampleToBytes(sample)
	if err != nil {
		return nil, false, err
	}
	return data, false, nil
}

func (d *aacDecoder) close() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return
	}
	d.closed = true
	if d.transform != 0 {
		mfCall(d.transform, 23, 0x10000002, 0)
		mfCall(d.transform, 23, 0x10000001, 0)
	}
	mfRelease(d.inMT)
	mfRelease(d.outMT)
	d.inMT, d.outMT = 0, 0
	mfRelease(d.transform)
	d.transform = 0
	mfShutdown()
}
