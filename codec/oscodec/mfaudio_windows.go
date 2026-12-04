//go:build windows && (amd64 || arm64)

package oscodec

import (
	"errors"
	"fmt"
	"unsafe"

	"github.com/gomcpgo/govideo/codec"
)

const maxAudioPacket = 1 << 20

// aacUserData is what a media type of AAC carries as its user data: the
// part of a HEAACWAVEINFO that follows the WAVEFORMATEX (payload type,
// profile and level, structure type, and two reserved fields; twelve bytes),
// then the AudioSpecificConfig.
func aacUserData(asc []byte) []byte {
	const unknownProfile = 0xFE
	return append([]byte{0, 0, unknownProfile, 0, 0, 0, 0, 0, 0, 0, 0, 0}, asc...)
}

// --- decode ------------------------------------------------------------------

type mfAudioDecoder struct {
	t              *transform
	rate, channels int
	time           int64 // packets given so far
	// coded says that the decoder gives the channels in the order the
	// stream codes them, and order then maps them to the conventional one.
	coded bool
	order []int
}

// NewAudioDecoder returns a Media Foundation decoder for an AAC stream:
// AAC-LC and HE-AAC, of up to six channels.
func NewAudioDecoder(c AudioConfig) (codec.AudioDecoder, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	if c.Codec != "aac" {
		return nil, ErrUnsupported
	}
	if c.Channels < 1 || c.Channels > 8 || c.SampleRate < 1 || len(c.Config) < 2 || len(c.Config) > 4096 {
		return nil, fmt.Errorf("oscodec: unsupported AAC layout (%d channels, %d Hz, a configuration of %d bytes)",
			c.Channels, c.SampleRate, len(c.Config))
	}
	t, err := newTransform(&clsidAACDecoder)
	if err != nil {
		return nil, err
	}
	// The decoder gives the channels in the order of a WAVE file, which is
	// the conventional one, for a stream that names one of the layouts of the
	// standard, and for one that describes such a layout itself (a program
	// config element with a centre and a pair in front). Where the element
	// has more in front than that, a layout WAVE files have no order for, the
	// channels come as they are coded, centre first and LFE last, which is
	// what AudioToolbox always gives; and the decoder still calls it 5.1.
	// Measured on the corpus (SPEC §14.1).
	_, front := aacLayout(c.Config)
	d := &mfAudioDecoder{t: t, coded: front > 2}
	in, err := newMediaType(
		aGUID(&mtMajorType, &mediaTypeAudio), aGUID(&mtSubtype, &audioFormatAAC),
		a32(&mtAACPayloadType, 0), // raw access units, as a container holds them
		a32(&mtAudioRate, uint32(c.SampleRate)), a32(&mtAudioChannels, uint32(c.Channels)),
		a32(&mtAudioBits, 16),
		aBlob(&mtUserData, aacUserData(c.Config)))
	if err != nil {
		d.Close()
		return nil, err
	}
	if hr := t.setInput(in); failed(hr) {
		// The decoder has no AAC of eight channels, among others.
		d.Close()
		return nil, &unsupportedError{fmt.Sprintf("the AAC decoder of Windows does not take a stream of %d channels at %d Hz (HRESULT 0x%08X)",
			c.Channels, c.SampleRate, hr)}
	}
	if err := d.negotiate(c.Channels); err != nil {
		d.Close()
		return nil, err
	}
	t.message(msgBeginStream)
	t.message(msgStartOfStream)
	return d, nil
}

// negotiate chooses float samples for the decoder's output, of the stream's
// own channels where the decoder offers them (it offers a mix to stereo
// too), and reads the format that came of it.
func (d *mfAudioDecoder) negotiate(channels int) error {
	float := func(want int) func(mt *comObject) bool {
		return func(mt *comObject) bool {
			sub, _ := getGUID(mt, &mtSubtype)
			ch, _ := get32(mt, &mtAudioChannels)
			return sub == audioFormatFloat && (want == 0 || int(ch) == want)
		}
	}
	mt, err := d.t.chooseOutput(float(channels))
	if err != nil {
		if mt, err = d.t.chooseOutput(float(0)); err != nil {
			return err
		}
	}
	defer mt.release()
	rate, _ := get32(mt, &mtAudioRate)
	ch, _ := get32(mt, &mtAudioChannels)
	if rate < 1 || ch < 1 || ch > 8 {
		return fmt.Errorf("oscodec: the AAC decoder gives %d channels at %d Hz", ch, rate)
	}
	d.rate, d.channels = int(rate), int(ch)
	d.order = nil
	if d.coded {
		d.order = aacChannelOrder[d.channels]
	}
	// A packet of HE-AAC is 2048 sample frames.
	return d.t.prepare(2 * 2048 * d.channels * 4)
}

// Decode decodes one AAC access unit.
func (d *mfAudioDecoder) Decode(p []byte) (*codec.AudioFrame, error) {
	if d.t == nil {
		return nil, errors.New("oscodec: decoder is closed")
	}
	fr := &codec.AudioFrame{SampleRate: d.rate, Channels: d.channels}
	if len(p) == 0 {
		return fr, nil
	}
	if len(p) > maxAudioPacket {
		return nil, fmt.Errorf("oscodec: AAC packet of %d bytes is too large", len(p))
	}
	// The decoder may keep the sample it is given, so each packet has its own.
	in, err := newSample(len(p))
	if err != nil {
		return nil, err
	}
	defer in.release()
	if err := in.write(p); err != nil {
		return nil, err
	}
	in.setTime(d.time, 0)
	d.time++
	if hr := d.t.input(&in); failed(hr) {
		return nil, mfErr("decoding an AAC packet", hr)
	}
	if err := d.drain(fr); err != nil {
		return nil, err
	}
	return fr, nil
}

// Flush returns the samples of the last packet, which the decoder still
// holds: it gives the samples of each packet when it is given the next, so
// nothing for the first and, until it is told that the stream has ended,
// nothing for the last. (Measured: TestAACDecoderHoldsAPacket.) The samples
// are in their places all the same, since nothing is dropped; a caller that
// does not flush loses the last packet of the stream.
func (d *mfAudioDecoder) Flush() (*codec.AudioFrame, error) {
	fr := &codec.AudioFrame{SampleRate: d.rate, Channels: d.channels}
	if d.t == nil || d.time == 0 {
		return fr, nil
	}
	d.t.message(msgEndOfStream)
	if hr := d.t.message(msgDrain); failed(hr) {
		return nil, mfErr("ending the AAC stream", hr)
	}
	if err := d.drain(fr); err != nil {
		return nil, err
	}
	fr.SampleRate, fr.Channels = d.rate, d.channels
	return fr, nil
}

// drain appends what the decoder has ready to fr.
func (d *mfAudioDecoder) drain(fr *codec.AudioFrame) error {
	for {
		hr, err := d.t.output(func(s *comObject) error {
			return read(s, func(b []byte) {
				src := unsafe.Slice((*float32)(unsafe.Pointer(&b[0])), len(b)/4)
				if d.order == nil {
					fr.Samples = append(fr.Samples, src...)
					return
				}
				for i := 0; i+d.channels <= len(src); i += d.channels {
					for _, from := range d.order {
						fr.Samples = append(fr.Samples, src[i+from])
					}
				}
			})
		})
		switch {
		case err != nil:
			return err
		case hr == hrNeedMoreInput:
			return nil
		case hr == hrStreamChange:
			// The stream is not what its configuration said (HE-AAC that
			// is only signalled inside the packets): the format changes.
			if err := d.negotiate(d.channels); err != nil {
				return err
			}
			fr.SampleRate, fr.Channels = d.rate, d.channels
		case failed(hr):
			return mfErr("decoding an AAC packet", hr)
		}
	}
}

// Close releases the decoder.
func (d *mfAudioDecoder) Close() error {
	if d.t != nil {
		d.t.close()
		d.t = nil
	}
	return nil
}

// --- encode ------------------------------------------------------------------

type mfAACEncoder struct {
	t              *transform
	rate, channels int
	bitrate        int
	config         []byte
	pcm            []byte
	frames         int64 // sample frames given so far
	flushed        bool
}

// aacLC reports whether a media type the encoder offers is AAC-LC in raw
// access units, and at what bit rate: the profile and level indication of
// AAC-LC is 0x28 to 0x2b (ISO/IEC 14496-3 Table 1.14; the ones above are
// HE-AAC), and payload type 0 is a stream without ADTS headers.
func aacLC(mt *comObject, rate, channels int) (bitrate int, ok bool) {
	sub, _ := getGUID(mt, &mtSubtype)
	r, _ := get32(mt, &mtAudioRate)
	ch, _ := get32(mt, &mtAudioChannels)
	level, _ := get32(mt, &mtAACProfileLevel)
	payload, _ := get32(mt, &mtAACPayloadType)
	bytes, _ := get32(mt, &mtAudioBytesPerS)
	if sub != audioFormatAAC || int(r) != rate || int(ch) != channels || level < 0x28 || level > 0x2b || payload != 0 || bytes == 0 {
		return 0, false
	}
	return int(bytes) * 8, true
}

// NewAACEncoder returns a Media Foundation AAC-LC encoder. What sample rates
// and bit rates it has depends on the version of Windows (Windows 11: 11.025
// to 48 kHz without 12 kHz; Windows 10 before that 44.1 and 48 kHz only),
// so they are read off the encoder; a layout it does not have is
// ErrUnsupported.
func NewAACEncoder(c AudioEncodeConfig) (codec.AudioStreamEncoder, error) {
	if err := Load(); err != nil {
		return nil, err
	}
	idx := -1
	for i, r := range aacRates {
		if r == c.SampleRate {
			idx = i
		}
	}
	if idx < 0 || c.Channels < 1 || c.Channels > 2 {
		return nil, fmt.Errorf("oscodec: unsupported AAC layout (%d channels, %d Hz)", c.Channels, c.SampleRate)
	}
	t, err := newTransform(&clsidAACEncoder)
	if err != nil {
		return nil, err
	}
	e := &mfAACEncoder{t: t, rate: c.SampleRate, channels: c.Channels}
	// The bit rates the encoder has for the layout, and of them the nearest
	// to the one asked for; left to itself, 64 kbit/s a channel or the most
	// it has below that.
	var rates [][2]float64
	if _, err := t.chooseOutput(func(mt *comObject) bool {
		if b, ok := aacLC(mt, e.rate, e.channels); ok {
			rates = append(rates, [2]float64{float64(b), float64(b)})
		}
		return false // only listing
	}); len(rates) == 0 {
		e.Close()
		if err != nil && !errors.Is(err, errNoOutput) {
			return nil, err
		}
		return nil, &unsupportedError{fmt.Sprintf("the AAC encoder of this version of Windows has no %d Hz in %d channels", e.rate, e.channels)}
	}
	want := c.Bitrate
	if want <= 0 {
		want = 64000 * e.channels
	}
	e.bitrate = nearestBitrate(want, rates)
	out, err := t.chooseOutput(func(mt *comObject) bool {
		b, ok := aacLC(mt, e.rate, e.channels)
		return ok && b == e.bitrate
	})
	if err != nil {
		e.Close()
		return nil, err
	}
	out.release()
	in, err := newMediaType(
		aGUID(&mtMajorType, &mediaTypeAudio), aGUID(&mtSubtype, &audioFormatPCM),
		a32(&mtAudioBits, 16), a32(&mtAudioRate, uint32(e.rate)), a32(&mtAudioChannels, uint32(e.channels)),
		a32(&mtAudioBlockAlign, uint32(2*e.channels)), a32(&mtAudioBytesPerS, uint32(2*e.channels*e.rate)))
	if err != nil {
		e.Close()
		return nil, err
	}
	if hr := t.setInput(in); failed(hr) {
		e.Close()
		return nil, mfErr("giving the AAC encoder its input format", hr)
	}
	if err := t.prepare(8192); err != nil {
		e.Close()
		return nil, err
	}
	// AudioSpecificConfig: AAC-LC (object type 2), rate index, channel count.
	e.config = []byte{2<<3 | byte(idx>>1), byte(idx&1)<<7 | byte(c.Channels)<<3}
	t.message(msgBeginStream)
	t.message(msgStartOfStream)
	// The encoder has no priming: its first packet is the first 1024 sample
	// frames it is given, and since a packet is only whole together with the
	// one before it, those come out of a decoder damaged (measured: SPEC
	// §14.1). A frame of silence first makes a priming of 1024 like any
	// other encoder's, which the file's edit list then cuts.
	if _, err := e.Encode(make([]float32, mfAACPriming*e.channels)); err != nil {
		e.Close()
		return nil, err
	}
	return e, nil
}

// packets takes what the encoder has ready.
func (e *mfAACEncoder) packets() (out [][]byte, err error) {
	for {
		hr, err := e.t.output(func(s *comObject) error {
			return read(s, func(b []byte) { out = append(out, append([]byte(nil), b...)) })
		})
		switch {
		case err != nil:
			return out, err
		case hr == hrNeedMoreInput:
			return out, nil
		case failed(hr):
			return out, mfErr("encoding AAC", hr)
		}
	}
}

func (e *mfAACEncoder) Encode(samples []float32) ([][]byte, error) {
	if e.t == nil || e.flushed {
		return nil, errors.New("oscodec: encoder is closed")
	}
	if len(samples) == 0 {
		return nil, nil
	}
	// To 16 bits, rounded to nearest and clipped.
	e.pcm = e.pcm[:0]
	for _, v := range samples {
		x := float64(v) * 32768
		switch {
		case x >= 32767:
			x = 32767
		case x <= -32768:
			x = -32768
		case x >= 0:
			x += 0.5
		default:
			x -= 0.5
		}
		s := int16(x)
		e.pcm = append(e.pcm, byte(s), byte(s>>8))
	}
	in, err := newSample(len(e.pcm))
	if err != nil {
		return nil, err
	}
	defer in.release()
	if err := in.write(e.pcm); err != nil {
		return nil, err
	}
	n := int64(len(samples) / e.channels)
	in.setTime(e.frames*second/int64(e.rate), n*second/int64(e.rate))
	e.frames += n
	var out [][]byte
	hr := e.t.input(&in)
	if hr == hrNotAccepting {
		if out, err = e.packets(); err != nil {
			return out, err
		}
		hr = e.t.input(&in)
	}
	if failed(hr) {
		return out, mfErr("encoding AAC", hr)
	}
	more, err := e.packets()
	return append(out, more...), err
}

func (e *mfAACEncoder) Flush() ([][]byte, error) {
	if e.t == nil || e.flushed {
		return nil, nil
	}
	// The encoder is a frame behind its input and ends where its input ends,
	// so without more input the last 1024 sample frames given would not be
	// in the stream at all. A frame of silence brings them out.
	var out [][]byte
	var err error
	e.flushed = true
	e.t.message(msgEndOfStream)
	if hr := e.t.message(msgDrain); failed(hr) {
		return nil, mfErr("ending the AAC stream", hr)
	}
	more, err := e.packets()
	return append(out, more...), err
}

func (e *mfAACEncoder) Config() []byte { return e.config }
func (e *mfAACEncoder) FrameSize() int { return 1024 }
func (e *mfAACEncoder) Bitrate() int   { return e.bitrate }

// Priming is the frame of silence the encoder is given first (see
// NewAACEncoder; TestAACPriming checks that the sound is that late).
func (e *mfAACEncoder) Priming() int { return mfAACPriming }

const mfAACPriming = 1024

func (e *mfAACEncoder) Close() error {
	if e.t != nil {
		e.t.close()
		e.t = nil
	}
	return nil
}
