package opus

import (
	"errors"
	"fmt"

	"github.com/gomcpgo/govideo/internal/codechdr"
)

// The modes a frame can be in (RFC 6716 §3.1).
const (
	modeSilkOnly = iota + 1
	modeHybrid
	modeCeltOnly
)

// The audio bandwidths: to 4, 6, 8, 12 and 20 kHz.
const (
	bandNarrow = iota + 1
	bandMedium
	bandWide
	bandSuperWide
	bandFull
)

// Frame lengths at 48 kHz.
const (
	f2_5 = 120
	f5   = 240
	f10  = 480
	f20  = 960
	// maxPacketSamples is the longest a packet can be: 120 ms.
	maxPacketSamples = 5760
)

func tocMode(toc byte) int {
	switch {
	case toc&0x80 != 0:
		return modeCeltOnly
	case toc&0x60 == 0x60:
		return modeHybrid
	}
	return modeSilkOnly
}

func tocBandwidth(toc byte) int {
	switch {
	case toc&0x80 != 0:
		if b := bandMedium + int(toc>>5&3); b != bandMedium {
			return b
		}
		return bandNarrow
	case toc&0x60 == 0x60:
		if toc&0x10 != 0 {
			return bandFull
		}
		return bandSuperWide
	}
	return bandNarrow + int(toc>>5&3)
}

// streamDecoder decodes one Opus stream of one or two channels (RFC 6716
// §4): each frame goes to the SILK layer, the CELT layer or both, and a
// change from one to the other is smoothed over.
type streamDecoder struct {
	channels int
	celt     *celtDecoder
	silk     silkDecoder
	// What the SILK layer was last told of the stream: its channels and its
	// rate. Lost frames go by them.
	silkChannels int
	silkRate     int

	streamChannels int
	bandwidth      int
	mode           int
	prevMode       int
	frameSize      int
	prevRedundancy bool
	rangeFinal     uint32

	pcmSilk    [2 * 2880]int16
	transition [2 * f5]float32
	redundant  [2 * f5]float32
}

func newStreamDecoder(channels int) *streamDecoder {
	st := &streamDecoder{channels: channels, streamChannels: channels, celt: newCeltDecoder(channels), frameSize: f2_5}
	st.silk.init()
	return st
}

// smoothFade goes from in1 to in2 over 2.5 ms, along the square of the CELT
// window.
func smoothFade(in1, in2, out []float32, channels int) {
	for c := 0; c < channels; c++ {
		for i := 0; i < f2_5; i++ {
			w := celtWindow[i] * celtWindow[i]
			out[i*channels+c] = w*in2[i*channels+c] + (1-w)*in1[i*channels+c]
		}
	}
}

// decodeFrame decodes one frame into pcm, which has room for frameSize
// samples of each channel, and returns how many it made. A frame of no data,
// or of one byte, is one the encoder left out (silence it did not send) or
// one that is lost: it is concealed, in the mode of the frame before.
func (st *streamDecoder) decodeFrame(data []byte, pcm []float32, frameSize int) (int, error) {
	ch := st.channels
	length := len(data)
	frameSize = min(frameSize, 3*f20)
	if length <= 1 {
		data = nil
		frameSize = min(frameSize, st.frameSize)
	}
	var dec rangeDecoder
	var audiosize, mode, bandwidth int
	if data != nil {
		audiosize, mode, bandwidth = st.frameSize, st.mode, st.bandwidth
		dec.init(data)
	} else {
		audiosize = frameSize
		mode = st.prevMode
		if st.prevRedundancy {
			mode = modeCeltOnly
		}
		if mode == 0 {
			// Nothing has been decoded yet.
			clear(pcm[:audiosize*ch])
			return audiosize, nil
		}
		// The concealment works on frames of at most 20 ms.
		if audiosize > f20 {
			for audiosize > 0 {
				n, err := st.decodeFrame(nil, pcm, min(audiosize, f20))
				if err != nil {
					return 0, err
				}
				pcm = pcm[n*ch:]
				audiosize -= n
			}
			return frameSize, nil
		}
		if audiosize < f20 {
			if audiosize > f10 {
				audiosize = f10
			} else if mode != modeSilkOnly && audiosize > f5 && audiosize < f10 {
				audiosize = f5
			}
		}
	}
	// Going between CELT and the modes with SILK in them without the
	// redundant frame that makes the change seamless, the old mode's
	// concealment gives 5 ms to fade from.
	transition := false
	var pcmTransition []float32
	if data != nil && st.prevMode > 0 &&
		(mode == modeCeltOnly && st.prevMode != modeCeltOnly && !st.prevRedundancy || mode != modeCeltOnly && st.prevMode == modeCeltOnly) {
		transition = true
		if mode == modeCeltOnly {
			pcmTransition = st.transition[:f5*ch]
			if _, err := st.decodeFrame(nil, pcmTransition, min(f5, audiosize)); err != nil {
				return 0, err
			}
		}
	}
	if audiosize > frameSize {
		return 0, ErrInvalidPacket
	}
	frameSize = audiosize

	// The SILK layer.
	pcmSilk := st.pcmSilk[:max(f10, frameSize)*ch]
	if mode != modeCeltOnly {
		if st.prevMode == modeCeltOnly {
			st.silk.init()
		}
		// The SILK layer's frames are 10 ms at the shortest.
		payloadMs := max(10, 1000*audiosize/48000)
		if data != nil {
			st.silkChannels = st.streamChannels
			st.silkRate = 16000
			if mode == modeSilkOnly {
				switch bandwidth {
				case bandNarrow:
					st.silkRate = 8000
				case bandMedium:
					st.silkRate = 12000
				}
			}
		}
		ptr := pcmSilk
		for decoded := 0; decoded < frameSize; {
			n, err := st.silk.decode(ch, st.silkChannels, st.silkRate, payloadMs, data == nil, decoded == 0, &dec, ptr)
			if err != nil {
				if data != nil {
					return 0, err
				}
				n = frameSize
				clear(ptr[:n*ch])
			}
			ptr = ptr[n*ch:]
			decoded += n
		}
	}

	// A frame with SILK in it may end with a short CELT frame of the same
	// sound, for a change of mode to go through (RFC 6716 §4.5.1).
	startBand := 0
	redundancy, celtToSilk := false, false
	redundancyBytes := 0
	if mode != modeCeltOnly && data != nil && dec.tell()+17+20*b2i(mode == modeHybrid) <= 8*length {
		if mode == modeHybrid {
			redundancy = dec.bitLogp(12) != 0
		} else {
			redundancy = true
		}
		if redundancy {
			celtToSilk = dec.bitLogp(1) != 0
			if mode == modeHybrid {
				redundancyBytes = int(dec.uint(256)) + 2
			} else {
				redundancyBytes = length - (dec.tell()+7)>>3
			}
			length -= redundancyBytes
			if length*8 < dec.tell() {
				length, redundancyBytes, redundancy = 0, 0, false
			}
			// The rest of the frame ends where the redundant frame starts.
			dec.buf = dec.buf[:len(dec.buf)-redundancyBytes]
		}
	}
	if mode != modeCeltOnly {
		startBand = 17
	}
	if redundancy {
		transition = false
	}
	if transition && mode != modeCeltOnly {
		pcmTransition = st.transition[:f5*ch]
		if _, err := st.decodeFrame(nil, pcmTransition, min(f5, audiosize)); err != nil {
			return 0, err
		}
	}
	if bandwidth != 0 {
		st.celt.end = [...]int{bandNarrow: 13, bandMedium: 17, bandWide: 17, bandSuperWide: 19, bandFull: 21}[bandwidth]
	}
	st.celt.streamChannels = st.streamChannels
	var redundantRng uint32
	redundantAudio := st.redundant[:f5*ch]
	// A redundant frame at the start, when the stream comes from CELT.
	if redundancy && celtToSilk {
		st.celt.start = 0
		st.celt.decode(data[length:length+redundancyBytes], redundantAudio, f5, nil)
		redundantRng = st.celt.rng
	}
	st.celt.start = startBand

	// The CELT layer.
	var celtErr error
	if mode != modeSilkOnly {
		if mode != st.prevMode && st.prevMode > 0 && !st.prevRedundancy {
			st.celt.reset()
		}
		celtErr = st.celt.decode(data[:min(length, len(data))], pcm, min(f20, frameSize), &dec)
	} else {
		clear(pcm[:frameSize*ch])
		// After a hybrid frame, CELT's overlap still holds the end of it:
		// a frame of silence lets it out.
		if st.prevMode == modeHybrid && !(redundancy && celtToSilk && st.prevRedundancy) {
			st.celt.start = 0
			st.celt.decode([]byte{0xFF, 0xFF}, pcm, f2_5, nil)
		}
	}
	if mode != modeCeltOnly {
		for i := 0; i < frameSize*ch; i++ {
			pcm[i] += (1.0 / 32768) * float32(pcmSilk[i])
		}
	}
	// A redundant frame at the end, when the stream goes to CELT: its
	// second half takes over the frame's last 2.5 ms.
	if redundancy && !celtToSilk {
		st.celt.reset()
		st.celt.start = 0
		st.celt.decode(data[length:length+redundancyBytes], redundantAudio, f5, nil)
		redundantRng = st.celt.rng
		end := pcm[ch*(frameSize-f2_5):]
		smoothFade(end, redundantAudio[ch*f2_5:], end, ch)
	}
	if redundancy && celtToSilk && (st.prevMode != modeSilkOnly || st.prevRedundancy) {
		copy(pcm[:f2_5*ch], redundantAudio)
		smoothFade(redundantAudio[ch*f2_5:], pcm[ch*f2_5:], pcm[ch*f2_5:], ch)
	}
	if transition {
		if audiosize >= f5 {
			copy(pcm[:ch*f2_5], pcmTransition)
			smoothFade(pcmTransition[ch*f2_5:], pcm[ch*f2_5:], pcm[ch*f2_5:], ch)
		} else {
			// A frame of 2.5 ms: fade over all of it.
			smoothFade(pcmTransition, pcm, pcm, ch)
		}
	}
	if length <= 1 {
		st.rangeFinal = 0
	} else {
		st.rangeFinal = dec.rng ^ redundantRng
	}
	st.prevMode = mode
	st.prevRedundancy = redundancy && !celtToSilk
	if celtErr != nil {
		return 0, celtErr
	}
	return audiosize, nil
}

// decode decodes a packet into pcm and returns the samples of each channel
// it holds, and where the packet ends in data, which matters for a packet
// in the self-delimiting form.
func (st *streamDecoder) decode(data []byte, pcm []float32, selfDelimited bool) (samples, used int, err error) {
	var frames [maxFrames][]byte
	toc, count, used, err := parsePacket(data, selfDelimited, &frames)
	if err != nil {
		return 0, 0, err
	}
	st.mode = tocMode(toc)
	st.bandwidth = tocBandwidth(toc)
	st.frameSize = codechdr.OpusFrameSamples(toc)
	st.streamChannels = 1 + int(toc>>2&1)
	if count*st.frameSize > len(pcm)/st.channels {
		return 0, 0, ErrInvalidPacket
	}
	for i := 0; i < count; i++ {
		n, err := st.decodeFrame(frames[i], pcm[samples*st.channels:], len(pcm)/st.channels-samples)
		if err != nil {
			return 0, 0, err
		}
		samples += n
	}
	return samples, used, nil
}

// Decoder decodes the packets of an Opus stream as a file holds it: one
// stream, or several side by side in each packet, that together make up to
// 255 channels (RFC 7845 §5.1.1). The sound is at 48 kHz whatever the rate
// of what was encoded.
type Decoder struct {
	channels int
	streams  []*streamDecoder
	coupled  int
	mapping  []byte
	gain     float32
	buf      []float32 // one stream's samples
	out      []float32
}

// NewDecoder returns a decoder for a stream of the given number of
// channels, made of streams Opus streams, of which the first coupled have
// two channels and the others one. mapping says, for each channel given
// out, which channel of those streams it is, counting the coupled streams'
// channels first; 255 is a channel of silence. gainQ8 is a gain to apply to
// the output, in 256ths of a decibel (the output gain of the stream's
// header).
func NewDecoder(channels, streams, coupled int, mapping []byte, gainQ8 int) (*Decoder, error) {
	if channels < 1 || channels > 255 || streams < 1 || coupled < 0 || coupled > streams || streams > 255-coupled || len(mapping) != channels {
		return nil, errors.New("opus: invalid channel layout")
	}
	for _, m := range mapping {
		if int(m) >= streams+coupled && m != 255 {
			return nil, fmt.Errorf("opus: channel mapped to stream channel %d of %d", m, streams+coupled)
		}
	}
	d := &Decoder{channels: channels, coupled: coupled, mapping: append([]byte(nil), mapping...), gain: 1,
		buf: make([]float32, 2*maxPacketSamples), out: make([]float32, 0, channels*f20)}
	if gainQ8 != 0 {
		d.gain = celtExp2(6.48814081e-4 * float32(gainQ8))
	}
	for i := 0; i < streams; i++ {
		c := 1
		if i < coupled {
			c = 2
		}
		d.streams = append(d.streams, newStreamDecoder(c))
	}
	return d, nil
}

// Decode decodes a packet and returns its samples, the channels in turn.
// The slice is valid until the next call.
func (d *Decoder) Decode(packet []byte) ([]float32, error) {
	total := -1
	for s, st := range d.streams {
		buf := d.buf[:st.channels*maxPacketSamples]
		// Every stream but the last says how long it is.
		n, used, err := st.decode(packet, buf, s != len(d.streams)-1)
		if err != nil {
			return nil, err
		}
		packet = packet[used:]
		if total < 0 {
			total = n
			if need := n * d.channels; cap(d.out) < need {
				d.out = make([]float32, need)
			}
			d.out = d.out[:n*d.channels]
			clear(d.out)
		} else if n != total {
			return nil, ErrInvalidPacket // streams of different lengths
		}
		for c, m := range d.mapping {
			src, stride := 0, st.channels
			switch {
			case s < d.coupled && int(m) == 2*s:
			case s < d.coupled && int(m) == 2*s+1:
				src = 1
			case s >= d.coupled && int(m) == s+d.coupled:
			default:
				continue
			}
			for i := 0; i < n; i++ {
				d.out[i*d.channels+c] = buf[i*stride+src] * d.gain
			}
		}
	}
	return d.out, nil
}

// FinalRange returns the state of the range coder at the end of the last
// packet, the streams' states combined: an encoder ends in the same state,
// so a test can hold the decoding of a stream's symbols to it.
func (d *Decoder) FinalRange() uint32 {
	var r uint32
	for _, st := range d.streams {
		r ^= st.rangeFinal
	}
	return r
}
