package opus

import "errors"

// The SILK decoder of a stream (RFC 6716 §4.2): one or two channels, the
// second coded as the side of a mid and side pair predicted from the mid,
// each decoded at 8, 12 or 16 kHz and brought to 48 kHz.

// silkOutRate is the rate the layer's output is resampled to.
const silkOutRate = 48000

// silkResampler brings one channel from 8, 12 or 16 kHz to 48 kHz as the
// reference does: twice the rate through all-pass filters, then a filter of
// eight taps at each output position. Its delay is part of the format in
// effect, since a hybrid frame adds its output to the CELT layer's.
type silkResampler struct {
	sIIR       [6]int32
	sFIR       [8]int16
	delayBuf   [16]int16
	batchSize  int
	invRatio   int32 // input samples at twice the rate for each output sample, over 65536
	fsInKHz    int
	inputDelay int
}

func (r *silkResampler) init(fsIn int) {
	*r = silkResampler{fsInKHz: fsIn / 1000}
	// What makes the layer's delay at 48 kHz the same for every rate.
	r.inputDelay = map[int]int{8: 0, 12: 4, 16: 7}[r.fsInKHz]
	r.batchSize = r.fsInKHz * 10
	r.invRatio = int32(fsIn) << 15 / silkOutRate << 2
	for smulww(r.invRatio, silkOutRate) < int32(fsIn)<<1 {
		r.invRatio++
	}
}

var (
	resamplerUp2HQ0 = [3]int32{1746, 14986, 39083 - 65536}
	resamplerUp2HQ1 = [3]int32{6854, 25769, 55542 - 65536}
)

// up2HQ doubles the rate of in: each sample goes through two chains of
// three all-pass sections, one for each output sample.
func (r *silkResampler) up2HQ(out, in []int16) {
	s := &r.sIIR
	for k, v := range in {
		in32 := int32(v) << 10
		y := in32 - s[0]
		x := smulwb(y, resamplerUp2HQ0[0])
		out1 := s[0] + x
		s[0] = in32 + x
		y = out1 - s[1]
		x = smulwb(y, resamplerUp2HQ0[1])
		out2 := s[1] + x
		s[1] = out1 + x
		y = out2 - s[2]
		x = smlawb(y, y, resamplerUp2HQ0[2])
		out1 = s[2] + x
		s[2] = out2 + x
		out[2*k] = int16(sat16(rshiftRound(out1, 10)))

		y = in32 - s[3]
		x = smulwb(y, resamplerUp2HQ1[0])
		out1 = s[3] + x
		s[3] = in32 + x
		y = out1 - s[4]
		x = smulwb(y, resamplerUp2HQ1[1])
		out2 = s[4] + x
		s[4] = out1 + x
		y = out2 - s[5]
		x = smlawb(y, y, resamplerUp2HQ1[2])
		out1 = s[5] + x
		s[5] = out2 + x
		out[2*k+1] = int16(sat16(rshiftRound(out1, 10)))
	}
}

// iirFIR resamples in and returns how many samples it wrote to out.
func (r *silkResampler) iirFIR(out, in []int16) int {
	var buf [2*160 + 8]int16
	copy(buf[:8], r.sFIR[:])
	n := 0
	for {
		nIn := min(len(in), r.batchSize)
		r.up2HQ(buf[8:], in[:nIn])
		maxIndex := int32(nIn) << 17
		for index := int32(0); index < maxIndex; index += r.invRatio {
			// One of twelve positions between two samples.
			t := smulwb(index&0xFFFF, 12)
			b := buf[index>>16:]
			f0, f1 := &silkResamplerFracFIR12[t], &silkResamplerFracFIR12[11-t]
			res := int32(b[0])*int32(f0[0]) + int32(b[1])*int32(f0[1]) + int32(b[2])*int32(f0[2]) + int32(b[3])*int32(f0[3]) +
				int32(b[4])*int32(f1[3]) + int32(b[5])*int32(f1[2]) + int32(b[6])*int32(f1[1]) + int32(b[7])*int32(f1[0])
			out[n] = int16(sat16(rshiftRound(res, 15)))
			n++
		}
		in = in[nIn:]
		copy(buf[:8], buf[nIn<<1:])
		if len(in) == 0 {
			break
		}
	}
	copy(r.sFIR[:], buf[:8])
	return n
}

// process resamples the samples of in, at least a millisecond of them, into
// out. The first millisecond goes through a delay line.
func (r *silkResampler) process(out, in []int16) {
	nSamples := r.fsInKHz - r.inputDelay
	copy(r.delayBuf[r.inputDelay:], in[:nSamples])
	n := r.iirFIR(out, r.delayBuf[:r.fsInKHz])
	r.iirFIR(out[n:], in[nSamples:len(in)-r.inputDelay])
	copy(r.delayBuf[:r.inputDelay], in[len(in)-r.inputDelay:])
}

// silkStereo is what the stereo stage keeps between frames.
type silkStereo struct {
	predPrevQ13 [2]int32
	sMid        [2]int16
	sSide       [2]int16
}

// stereoDecodePred reads the two weights that predict the side channel from
// the mid (RFC 6716 §4.2.7.1).
func stereoDecodePred(dec *rangeDecoder, predQ13 *[2]int32) {
	var ix [2][3]int
	n := dec.icdf(silkStereoPredJointICDF[:], 8)
	ix[0][2] = n / 5
	ix[1][2] = n - 5*ix[0][2]
	for n := 0; n < 2; n++ {
		ix[n][0] = dec.icdf(silkUniform3ICDF[:], 8)
		ix[n][1] = dec.icdf(silkUniform5ICDF[:], 8)
	}
	for n := 0; n < 2; n++ {
		ix[n][0] += 3 * ix[n][2]
		lowQ13 := int32(silkStereoPredQuantQ13[ix[n][0]])
		stepQ13 := smulwb(int32(silkStereoPredQuantQ13[ix[n][0]+1])-lowQ13, 6554)
		predQ13[n] = smlabb(lowQ13, stepQ13, int32(2*ix[n][1]+1))
	}
	predQ13[0] -= predQ13[1]
}

// msToLR turns the mid in x1 and the side in x2 into left and right. Each
// slice holds n samples from its third element on; the two before are the
// end of the frame before, which the prediction's filter reaches back to,
// so the output is a sample late.
func (st *silkStereo) msToLR(x1, x2 []int16, predQ13 *[2]int32, fsKHz, n int) {
	copy(x1[:2], st.sMid[:])
	copy(x2[:2], st.sSide[:])
	copy(st.sMid[:], x1[n:n+2])
	copy(st.sSide[:], x2[n:n+2])
	// The weights go from the last frame's to this one's over 8 ms.
	pred0, pred1 := st.predPrevQ13[0], st.predPrevQ13[1]
	interp := 8 * fsKHz
	denomQ16 := int32(1<<16) / int32(interp)
	delta0 := rshiftRound(smulbb(predQ13[0]-st.predPrevQ13[0], denomQ16), 16)
	delta1 := rshiftRound(smulbb(predQ13[1]-st.predPrevQ13[1], denomQ16), 16)
	for i := 0; i < n; i++ {
		if i < interp {
			pred0 += delta0
			pred1 += delta1
		} else {
			pred0, pred1 = predQ13[0], predQ13[1]
		}
		sum := (int32(x1[i]) + int32(x1[i+2]) + int32(x1[i+1])<<1) << 9
		sum = smlawb(int32(x2[i+1])<<8, sum, pred0)
		sum = smlawb(sum, int32(x1[i+1])<<11, pred1)
		x2[i+1] = int16(sat16(rshiftRound(sum, 8)))
	}
	st.predPrevQ13 = *predQ13
	for i := 0; i < n; i++ {
		sum := int32(x1[i+1]) + int32(x2[i+1])
		diff := int32(x1[i+1]) - int32(x2[i+1])
		x1[i+1] = int16(sat16(sum))
		x2[i+1] = int16(sat16(diff))
	}
}

// silkDecoder is the SILK layer of one stream.
type silkDecoder struct {
	ch                   [2]silkChannel
	stereo               silkStereo
	nChannelsAPI         int
	nChannelsInternal    int
	prevDecodeOnlyMiddle bool
}

func (s *silkDecoder) init() {
	s.ch[0].init()
	s.ch[1].init()
	s.stereo = silkStereo{}
	s.prevDecodeOnlyMiddle = false
}

var errSilk = errors.New("opus: invalid SILK frame")

// decode decodes the next SILK frame of 10 or 20 ms of a packet, or
// conceals it if lost, and returns how many samples at 48 kHz it wrote to
// out for each channel. channelsAPI is how many channels are given out
// (interleaved) and channelsInternal how many the stream codes;
// internalRate is the rate the frames are coded at, payloadMs the length of
// the packet's SILK frames together (10, 20, 40 or 60), and newPacket says
// that this is the first of them.
func (s *silkDecoder) decode(channelsAPI, channelsInternal, internalRate, payloadMs int, lost, newPacket bool, dec *rangeDecoder, out []int16) (int, error) {
	ch := &s.ch
	if newPacket {
		for n := 0; n < channelsInternal; n++ {
			ch[n].nFramesDecoded = 0
		}
	}
	// A second channel that appears starts from nothing.
	if channelsInternal > s.nChannelsInternal {
		ch[1].init()
	}
	stereoToMono := channelsInternal == 1 && s.nChannelsInternal == 2 && internalRate == 1000*ch[0].fsKHz
	if ch[0].nFramesDecoded == 0 {
		for n := 0; n < channelsInternal; n++ {
			switch payloadMs {
			case 0, 10:
				ch[n].nFramesPerPacket, ch[n].nbSubfr = 1, 2
			case 20:
				ch[n].nFramesPerPacket, ch[n].nbSubfr = 1, 4
			case 40:
				ch[n].nFramesPerPacket, ch[n].nbSubfr = 2, 4
			case 60:
				ch[n].nFramesPerPacket, ch[n].nbSubfr = 3, 4
			default:
				return 0, errSilk
			}
			fsKHz := internalRate>>10 + 1
			if fsKHz != 8 && fsKHz != 12 && fsKHz != 16 {
				return 0, errSilk
			}
			ch[n].setFs(fsKHz)
		}
	}
	if channelsAPI == 2 && channelsInternal == 2 && (s.nChannelsAPI == 1 || s.nChannelsInternal == 1) {
		s.stereo.predPrevQ13 = [2]int32{}
		s.stereo.sSide = [2]int16{}
		ch[1].resampler = ch[0].resampler
	}
	s.nChannelsAPI, s.nChannelsInternal = channelsAPI, channelsInternal

	decodeOnlyMiddle := false
	var msPredQ13 [2]int32
	if !lost && ch[0].nFramesDecoded == 0 {
		// The packet starts with a flag for each frame saying whether it has
		// voice, and whether copies of earlier frames (LBRR) follow.
		for n := 0; n < channelsInternal; n++ {
			for i := 0; i < ch[n].nFramesPerPacket; i++ {
				ch[n].vadFlags[i] = dec.bitLogp(1) != 0
			}
			ch[n].lbrrFlag = dec.bitLogp(1) != 0
		}
		for n := 0; n < channelsInternal; n++ {
			ch[n].lbrrFlags = [3]bool{}
			if !ch[n].lbrrFlag {
				continue
			}
			if ch[n].nFramesPerPacket == 1 {
				ch[n].lbrrFlags[0] = true
				continue
			}
			symbol := dec.icdf(silkLBRRFlagsICDFs[ch[n].nFramesPerPacket-2], 8) + 1
			for i := 0; i < ch[n].nFramesPerPacket; i++ {
				ch[n].lbrrFlags[i] = symbol>>uint(i)&1 != 0
			}
		}
		// The copies are for a receiver that lost the packet before; a file
		// has that packet, so they are read past.
		for i := 0; i < ch[0].nFramesPerPacket; i++ {
			for n := 0; n < channelsInternal; n++ {
				if !ch[n].lbrrFlags[i] {
					continue
				}
				var pulses [silkMaxFrameLength]int16
				if channelsInternal == 2 && n == 0 {
					stereoDecodePred(dec, &msPredQ13)
					if !ch[1].lbrrFlags[i] {
						dec.icdf(silkStereoOnlyCodeMidICDF[:], 8)
					}
				}
				condCoding := codeIndependently
				if i > 0 && ch[n].lbrrFlags[i-1] {
					condCoding = codeConditionally
				}
				ch[n].decodeIndices(dec, i, true, condCoding)
				silkDecodePulses(dec, pulses[:], int(ch[n].indices.signalType), int(ch[n].indices.quantOffsetType), ch[n].frameLength)
			}
		}
	}
	if channelsInternal == 2 {
		if !lost {
			stereoDecodePred(dec, &msPredQ13)
			// A side channel without voice may be left out altogether.
			if !ch[1].vadFlags[ch[0].nFramesDecoded] {
				decodeOnlyMiddle = dec.icdf(silkStereoOnlyCodeMidICDF[:], 8) != 0
			}
		} else {
			msPredQ13 = s.stereo.predPrevQ13
		}
	}
	// A side channel that comes back starts afresh.
	if channelsInternal == 2 && !decodeOnlyMiddle && s.prevDecodeOnlyMiddle {
		ch[1].outBuf = [len(ch[1].outBuf)]int16{}
		ch[1].sLPCQ14Buf = [silkMaxLPCOrder]int32{}
		ch[1].lagPrev = 100
		ch[1].lastGainIndex = 10
		ch[1].prevSignalType = typeNoVoiceActivity
		ch[1].firstFrameAfterReset = true
	}
	hasSide := !decodeOnlyMiddle
	if lost {
		hasSide = !s.prevDecodeOnlyMiddle
	}
	// Each channel's frame, with room in front for the two samples the
	// stereo stage keeps from the frame before.
	var tmp [2][silkMaxFrameLength + 2]int16
	nDec := ch[0].frameLength
	for n := 0; n < channelsInternal; n++ {
		if n == 0 || hasSide {
			condCoding := codeConditionally
			if ch[0].nFramesDecoded-n <= 0 {
				condCoding = codeIndependently
			} else if n > 0 && s.prevDecodeOnlyMiddle {
				condCoding = codeIndependentlyNoLTPSc
			}
			nDec = ch[n].decodeFrame(dec, tmp[n][2:], lost, condCoding)
		}
		ch[n].nFramesDecoded++
	}
	if channelsAPI == 2 && channelsInternal == 2 {
		s.stereo.msToLR(tmp[0][:], tmp[1][:], &msPredQ13, ch[0].fsKHz, nDec)
	} else {
		// One channel: the same delay of one sample as the stereo stage has.
		copy(tmp[0][:2], s.stereo.sMid[:])
		copy(s.stereo.sMid[:], tmp[0][nDec:nDec+2])
	}
	nOut := nDec * silkOutRate / (ch[0].fsKHz * 1000)
	if channelsAPI == 1 {
		ch[0].resampler.process(out, tmp[0][1:1+nDec])
	} else {
		var res [silkOutRate / 50]int16
		for n := 0; n < 2; n++ {
			switch {
			case n < channelsInternal:
				ch[n].resampler.process(res[:], tmp[n][1:1+nDec])
			case stereoToMono:
				// The stream has just gone from two channels to one: the
				// second channel's resampler runs on, on the same samples.
				ch[1].resampler.process(res[:], tmp[0][1:1+nDec])
			}
			for i := 0; i < nOut; i++ {
				out[n+2*i] = res[i]
			}
		}
	}
	if lost {
		for i := 0; i < s.nChannelsInternal; i++ {
			ch[i].lastGainIndex = 10
		}
	} else {
		s.prevDecodeOnlyMiddle = decodeOnlyMiddle
	}
	return nOut, nil
}
