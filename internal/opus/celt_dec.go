package opus

// The CELT decoder (RFC 6716 §4.3): a frame is the energy of each band,
// coarse then fine, a few decisions, and the shapes of the bands with the
// bits the allocation gives them; the spectrum goes through the inverse
// MDCT, a pitch filter and the de-emphasis.

const (
	shortMdctSize    = 120 // samples of the shortest block
	celtOverlap      = 120
	celtMaxLM        = 3    // a frame is 120<<LM samples
	decodeBufferSize = 2048 // what is kept of the output, for the pitch filter and the concealment
	lpcOrder         = 24
	maxPeriod        = 1024
	combMinPeriod    = 15
	plcPitchLagMax   = 720
	plcPitchLagMin   = 100
	maxFrameSamples  = shortMdctSize << celtMaxLM
	preemphasis      = float32(0.85000610)
)

var (
	trimICDF        = []uint8{126, 124, 119, 109, 87, 41, 19, 9, 4, 2, 0}
	spreadICDF      = []uint8{25, 23, 2, 0}
	tapsetICDF      = []uint8{2, 1, 0}
	smallEnergyICDF = []uint8{2, 1, 0}
	// The prediction of a band's energy from the frame before (predCoef)
	// and from the band below (betaCoef), for each frame size.
	predCoef  = [4]float32{29440 / 32768., 26112 / 32768., 21248 / 32768., 16384 / 32768.}
	betaCoef  = [4]float32{30147 / 32768., 22282 / 32768., 12124 / 32768., 6554 / 32768.}
	betaIntra = float32(4915 / 32768.)
	// The taps of the pitch filter's three shapes.
	combGains = [3][3]float32{
		{0.3066406250, 0.2170410156, 0.1296386719},
		{0.4638671875, 0.2680664062, 0},
		{0.7998046875, 0.1000976562, 0},
	}
)

// celtDecoder decodes the CELT frames of one stream of one or two channels.
// The signal inside it is on the scale of 16-bit samples.
type celtDecoder struct {
	channels       int // channels given out
	streamChannels int // channels of the frame being decoded
	start, end     int // the bands a frame codes: 17 to the bandwidth's last in a hybrid frame

	rng                 uint32 // the range coder's state at the end of the last frame
	err                 bool
	lastPitchIndex      int
	lossDuration        int
	skipPLC             bool
	postfilterPeriod    int
	postfilterPeriodOld int
	postfilterGain      float32
	postfilterGainOld   float32
	postfilterTapset    int
	postfilterTapsetOld int
	preemphMem          [2]float32
	mem                 [2][decodeBufferSize + celtOverlap]float32
	lpc                 [2][lpcOrder]float32
	// The energy of each band, as a logarithm to base 2 less the band's
	// mean: of the last frame, the two before it (for the anti-collapse),
	// and the background noise (for the concealment).
	oldBandE, oldLogE, oldLogE2, backgroundLogE [2 * nbEBands]float32

	x    [2 * maxFrameSamples]float32
	freq [maxFrameSamples]float32
	norm [2 * maxFrameSamples]float32
}

func newCeltDecoder(channels int) *celtDecoder {
	st := &celtDecoder{channels: channels, streamChannels: channels, end: nbEBands}
	st.reset()
	return st
}

// reset forgets everything of the stream so far.
func (st *celtDecoder) reset() {
	*st = celtDecoder{channels: st.channels, streamChannels: st.streamChannels, start: st.start, end: st.end}
	for i := range st.oldLogE {
		st.oldLogE[i], st.oldLogE2[i] = -28, -28
	}
	st.skipPLC = true
}

// combFilterConst is the pitch filter with one period and gain: y[i] =
// x[i] + g10 x[i-t] + g11 (x[i-t+1] + x[i-t-1]) + g12 (x[i-t+2] + x[i-t-2]),
// where x[i] is buf[off+i]. y may be buf[off:].
func combFilterConst(y, buf []float32, off, t, n int, g10, g11, g12 float32) {
	x4, x3, x2, x1 := buf[off-t-2], buf[off-t-1], buf[off-t], buf[off-t+1]
	for i := 0; i < n; i++ {
		x0 := buf[off+i-t+2]
		y[i] = buf[off+i] + g10*x2 + g11*(x1+x3) + g12*(x0+x4)
		x4, x3, x2, x1 = x3, x2, x1, x0
	}
}

// combFilter is the pitch filter (RFC 6716 §4.3.7.1) over n samples, going
// from the period, gain and shape of the frame before (t0, g0, tapset0) to
// this frame's over the first overlap samples.
func combFilter(y, buf []float32, off, t0, t1, n int, g0, g1 float32, tapset0, tapset1, overlap int) {
	if g0 == 0 && g1 == 0 {
		copy(y[:n], buf[off:off+n])
		return
	}
	t0, t1 = max(t0, combMinPeriod), max(t1, combMinPeriod)
	g00, g01, g02 := g0*combGains[tapset0][0], g0*combGains[tapset0][1], g0*combGains[tapset0][2]
	g10, g11, g12 := g1*combGains[tapset1][0], g1*combGains[tapset1][1], g1*combGains[tapset1][2]
	x1, x2, x3, x4 := buf[off-t1+1], buf[off-t1], buf[off-t1-1], buf[off-t1-2]
	if g0 == g1 && t0 == t1 && tapset0 == tapset1 {
		overlap = 0
	}
	i := 0
	for ; i < overlap; i++ {
		x0 := buf[off+i-t1+2]
		f := celtWindow[i] * celtWindow[i]
		y[i] = buf[off+i] +
			((1-f)*g00)*buf[off+i-t0] +
			((1-f)*g01)*(buf[off+i-t0+1]+buf[off+i-t0-1]) +
			((1-f)*g02)*(buf[off+i-t0+2]+buf[off+i-t0-2]) +
			(f*g10)*x2 +
			(f*g11)*(x1+x3) +
			(f*g12)*(x0+x4)
		x4, x3, x2, x1 = x3, x2, x1, x0
	}
	if g1 == 0 {
		copy(y[overlap:n], buf[off+overlap:off+n])
		return
	}
	combFilterConst(y[i:], buf, off+i, t1, n-i, g10, g11, g12)
}

// initCaps gives the most bits each band can use.
func initCaps(caps []int, lm, c int) {
	for i := 0; i < nbEBands; i++ {
		n := int(eBands[i+1]-eBands[i]) << uint(lm)
		caps[i] = (int(cacheCaps[nbEBands*(2*lm+c-1)+i]) + 64) * c * n >> 2
	}
}

// unquantCoarseEnergy reads the energy of each band to 6 dB, predicted from
// the band below and, unless the frame is intra, from the frame before.
func unquantCoarseEnergy(start, end int, oldEBands []float32, intra bool, dec *rangeDecoder, c, lm int) {
	probModel := eProbModel[lm][b2i(intra)][:]
	var prev [2]float32
	coef, beta := predCoef[lm], betaCoef[lm]
	if intra {
		coef, beta = 0, betaIntra
	}
	budget := len(dec.buf) * 8
	for i := start; i < end; i++ {
		for ch := 0; ch < c; ch++ {
			var qi int
			switch tell := dec.tell(); {
			case budget-tell >= 15:
				pi := 2 * min(i, 20)
				qi = dec.laplace(uint32(probModel[pi])<<7, int(probModel[pi+1])<<6)
			case budget-tell >= 2:
				qi = dec.icdf(smallEnergyICDF, 2)
				qi = qi>>1 ^ -(qi & 1)
			case budget-tell >= 1:
				qi = -dec.bitLogp(1)
			default:
				qi = -1
			}
			q := float32(qi)
			e := &oldEBands[i+ch*nbEBands]
			*e = max(-9, *e)
			*e = coef**e + prev[ch] + q
			prev[ch] = prev[ch] + q - beta*q
		}
	}
}

// unquantFineEnergy reads the bits that refine each band's energy.
func unquantFineEnergy(start, end int, oldEBands []float32, fineQuant []int, dec *rangeDecoder, c int) {
	for i := start; i < end; i++ {
		if fineQuant[i] <= 0 {
			continue
		}
		for ch := 0; ch < c; ch++ {
			q2 := dec.bits(uint(fineQuant[i]))
			offset := (float32(q2)+0.5)*float32(int(1)<<uint(14-fineQuant[i]))*(1.0/16384) - 0.5
			oldEBands[i+ch*nbEBands] += offset
		}
	}
}

// unquantEnergyFinalise spends the bits left at the end of the frame on one
// more bit of energy for the bands, those marked for it first.
func unquantEnergyFinalise(start, end int, oldEBands []float32, fineQuant, finePriority []int, bitsLeft int, dec *rangeDecoder, c int) {
	for prio := 0; prio < 2; prio++ {
		for i := start; i < end && bitsLeft >= c; i++ {
			if fineQuant[i] >= maxFineBits || finePriority[i] != prio {
				continue
			}
			for ch := 0; ch < c; ch++ {
				q2 := dec.bits(1)
				offset := (float32(q2) - 0.5) * float32(int(1)<<uint(14-fineQuant[i]-1)) * (1.0 / 16384)
				oldEBands[i+ch*nbEBands] += offset
				bitsLeft--
			}
		}
	}
}

// tfDecode reads, for each band, the change of its resolution in time
// against the frame's (RFC 6716 §4.3.4.5).
func tfDecode(start, end int, transient bool, tfRes []int, lm int, dec *rangeDecoder) {
	budget := len(dec.buf) * 8
	tell := dec.tell()
	logp := uint(4)
	if transient {
		logp = 2
	}
	tfSelectRsv := lm > 0 && tell+int(logp)+1 <= budget
	if tfSelectRsv {
		budget--
	}
	tfChanged, curr := 0, 0
	for i := start; i < end; i++ {
		if tell+int(logp) <= budget {
			curr ^= dec.bitLogp(logp)
			tell = dec.tell()
			tfChanged |= curr
		}
		tfRes[i] = curr
		logp = 5
		if transient {
			logp = 4
		}
	}
	t := 4 * b2i(transient)
	tfSelect := 0
	if tfSelectRsv && tfSelectTable[lm][t+tfChanged] != tfSelectTable[lm][t+2+tfChanged] {
		tfSelect = dec.bitLogp(1)
	}
	for i := start; i < end; i++ {
		tfRes[i] = int(tfSelectTable[lm][t+2*tfSelect+tfRes[i]])
	}
}

// outSyn returns where the n samples of the frame being made lie in the
// memory of channel ch, with the overlap after them.
func (st *celtDecoder) outSyn(ch, n int) []float32 { return st.mem[ch][decodeBufferSize-n:] }

// synthesis turns the shapes x and the energies into the frame's samples:
// c channels were coded and cc are given out.
func (st *celtDecoder) synthesis(x []float32, oldBandE []float32, start, effEnd, c, cc int, transient bool, lm int, silence bool) {
	m := 1 << uint(lm)
	n := shortMdctSize << uint(lm)
	blocks, nb, shift := 1, n, celtMaxLM-lm
	if transient {
		blocks, nb, shift = m, shortMdctSize, celtMaxLM
	}
	freq := st.freq[:n]
	switch {
	case cc == 2 && c == 1:
		// One channel coded, two given out: the same spectrum twice. The
		// second channel's memory serves to keep a copy in.
		denormaliseBands(x, freq, oldBandE, start, effEnd, m, n, silence)
		freq2 := st.outSyn(1, n)[celtOverlap/2:]
		copy(freq2[:n], freq)
		for b := 0; b < blocks; b++ {
			mdctBackward(freq2[b:], blocks, st.outSyn(0, n)[nb*b:], celtOverlap, shift)
		}
		for b := 0; b < blocks; b++ {
			mdctBackward(freq[b:], blocks, st.outSyn(1, n)[nb*b:], celtOverlap, shift)
		}
	case cc == 1 && c == 2:
		// Two channels coded, one given out: their mean.
		freq2 := st.outSyn(0, n)[celtOverlap/2:]
		denormaliseBands(x, freq, oldBandE, start, effEnd, m, n, silence)
		denormaliseBands(x[n:], freq2, oldBandE[nbEBands:], start, effEnd, m, n, silence)
		for i := range freq {
			freq[i] = 0.5*freq[i] + 0.5*freq2[i]
		}
		for b := 0; b < blocks; b++ {
			mdctBackward(freq[b:], blocks, st.outSyn(0, n)[nb*b:], celtOverlap, shift)
		}
	default:
		for ch := 0; ch < cc; ch++ {
			denormaliseBands(x[ch*n:], freq, oldBandE[ch*nbEBands:], start, effEnd, m, n, silence)
			for b := 0; b < blocks; b++ {
				mdctBackward(freq[b:], blocks, st.outSyn(ch, n)[nb*b:], celtOverlap, shift)
			}
		}
	}
}

// deemphasis undoes the encoder's pre-emphasis and writes the n samples of
// the frame to pcm, the channels in turn, on the scale of 1.
func (st *celtDecoder) deemphasis(pcm []float32, n int) {
	cc := st.channels
	for ch := 0; ch < cc; ch++ {
		x := st.outSyn(ch, n)
		m := st.preemphMem[ch]
		for j := 0; j < n; j++ {
			tmp := x[j] + 1e-30 + m
			m = preemphasis * tmp
			pcm[j*cc+ch] = tmp * (1.0 / 32768)
		}
		st.preemphMem[ch] = m
	}
}

// decode decodes a frame of frameSize samples (120, 240, 480 or 960) into
// pcm, the channels in turn. data is the frame; dec, if not nil, is a range
// decoder already at work on it (a hybrid frame, whose first part is the
// SILK layer's). A frame of no data, or of one byte, is taken for lost and
// concealed.
func (st *celtDecoder) decode(data []byte, pcm []float32, frameSize int, dec *rangeDecoder) error {
	cc, c := st.channels, st.streamChannels
	start, end := st.start, st.end
	lm := 0
	for ; lm <= celtMaxLM; lm++ {
		if shortMdctSize<<uint(lm) == frameSize {
			break
		}
	}
	if lm > celtMaxLM || len(data) > 1275 {
		return ErrInvalidPacket
	}
	m := 1 << uint(lm)
	n := m * shortMdctSize
	effEnd := min(end, nbEBands)
	if len(data) <= 1 {
		st.decodeLost(n, lm)
		st.deemphasis(pcm, n)
		return nil
	}
	// A frame that follows lost ones does not start the pitch concealment
	// again from what the concealment itself made.
	st.skipPLC = st.lossDuration != 0
	if dec == nil {
		dec = new(rangeDecoder)
		dec.init(data)
	}
	oldBandE := st.oldBandE[:]
	if c == 1 {
		for i := 0; i < nbEBands; i++ {
			oldBandE[i] = max(oldBandE[i], oldBandE[nbEBands+i])
		}
	}
	length := len(data)
	totalBits := length * 8
	tell := dec.tell()
	silence := false
	switch {
	case tell >= totalBits:
		silence = true
	case tell == 1:
		silence = dec.bitLogp(15) != 0
	}
	if silence {
		// Nothing more is read: the frame's bits count as used.
		tell = length * 8
		dec.nbits += tell - dec.tell()
	}
	var postfilterGain float32
	postfilterPitch, postfilterTapset := 0, 0
	if start == 0 && tell+16 <= totalBits {
		if dec.bitLogp(1) != 0 {
			octave := dec.uint(6)
			postfilterPitch = 16<<octave + int(dec.bits(4+uint(octave))) - 1
			qg := dec.bits(3)
			if dec.tell()+2 <= totalBits {
				postfilterTapset = dec.icdf(tapsetICDF, 2)
			}
			postfilterGain = 0.09375 * float32(qg+1)
		}
		tell = dec.tell()
	}
	transient := false
	if lm > 0 && tell+3 <= totalBits {
		transient = dec.bitLogp(3) != 0
		tell = dec.tell()
	}
	intra := tell+3 <= totalBits && dec.bitLogp(3) != 0
	unquantCoarseEnergy(start, end, oldBandE, intra, dec, c, lm)
	var tfRes, caps, offsets, fineQuant, pulses, finePriority [nbEBands]int
	tfDecode(start, end, transient, tfRes[:], lm, dec)
	tell = dec.tell()
	spread := spreadNormal
	if tell+4 <= totalBits {
		spread = dec.icdf(spreadICDF, 5)
	}
	initCaps(caps[:], lm, c)
	// The boosts some bands get over the allocation (dynalloc).
	dynallocLogp := 6
	totalBits <<= bitRes
	tell = dec.tellFrac()
	for i := start; i < end; i++ {
		width := c * int(eBands[i+1]-eBands[i]) << uint(lm)
		quanta := min(width<<bitRes, max(6<<bitRes, width))
		loopLogp := dynallocLogp
		boost := 0
		for tell+loopLogp<<bitRes < totalBits && boost < caps[i] {
			flag := dec.bitLogp(uint(loopLogp))
			tell = dec.tellFrac()
			if flag == 0 {
				break
			}
			boost += quanta
			totalBits -= quanta
			loopLogp = 1
		}
		offsets[i] = boost
		if boost > 0 {
			dynallocLogp = max(2, dynallocLogp-1)
		}
	}
	allocTrim := 5
	if tell+6<<bitRes <= totalBits {
		allocTrim = dec.icdf(trimICDF, 7)
	}
	bits := length*8<<bitRes - dec.tellFrac() - 1
	antiCollapseRsv := 0
	if transient && lm >= 2 && bits >= (lm+2)<<bitRes {
		antiCollapseRsv = 1 << bitRes
	}
	bits -= antiCollapseRsv
	alloc := computeAllocation(start, end, offsets[:], caps[:], allocTrim, bits, pulses[:], fineQuant[:], finePriority[:], c, lm, dec)
	unquantFineEnergy(start, end, oldBandE, fineQuant[:], dec, c)
	for ch := 0; ch < cc; ch++ {
		copy(st.mem[ch][:], st.mem[ch][n:decodeBufferSize+celtOverlap/2])
	}
	var collapseMasks [2 * nbEBands]uint8
	x := st.x[:c*n]
	var y []float32
	if c == 2 {
		y = x[n:]
	}
	quantAllBands(start, end, x[:n], y, collapseMasks[:], pulses[:], transient, spread, alloc.dualStereo, alloc.intensity, tfRes[:],
		length*(8<<bitRes)-antiCollapseRsv, alloc.balance, dec, lm, alloc.codedBands, &st.rng, st.norm[:], cc == 1)
	antiCollapseOn := false
	if antiCollapseRsv > 0 {
		antiCollapseOn = dec.bits(1) != 0
	}
	unquantEnergyFinalise(start, end, oldBandE, fineQuant[:], finePriority[:], length*8-dec.tell(), dec, c)
	if antiCollapseOn {
		antiCollapse(x, collapseMasks[:], lm, c, n, start, end, oldBandE, st.oldLogE[:], st.oldLogE2[:], pulses[:], st.rng)
	}
	if silence {
		for i := 0; i < c*nbEBands; i++ {
			oldBandE[i] = -28
		}
	}
	st.synthesis(x, oldBandE, start, effEnd, c, cc, transient, lm, silence)
	for ch := 0; ch < cc; ch++ {
		st.postfilterPeriod = max(st.postfilterPeriod, combMinPeriod)
		st.postfilterPeriodOld = max(st.postfilterPeriodOld, combMinPeriod)
		buf := st.mem[ch][:]
		off := decodeBufferSize - n
		combFilter(buf[off:], buf, off, st.postfilterPeriodOld, st.postfilterPeriod, shortMdctSize,
			st.postfilterGainOld, st.postfilterGain, st.postfilterTapsetOld, st.postfilterTapset, celtOverlap)
		if lm != 0 {
			off += shortMdctSize
			combFilter(buf[off:], buf, off, st.postfilterPeriod, postfilterPitch, n-shortMdctSize,
				st.postfilterGain, postfilterGain, st.postfilterTapset, postfilterTapset, celtOverlap)
		}
	}
	st.postfilterPeriodOld, st.postfilterGainOld, st.postfilterTapsetOld = st.postfilterPeriod, st.postfilterGain, st.postfilterTapset
	st.postfilterPeriod, st.postfilterGain, st.postfilterTapset = postfilterPitch, postfilterGain, postfilterTapset
	if lm != 0 {
		st.postfilterPeriodOld, st.postfilterGainOld, st.postfilterTapsetOld = st.postfilterPeriod, st.postfilterGain, st.postfilterTapset
	}
	if c == 1 {
		copy(oldBandE[nbEBands:], oldBandE[:nbEBands])
	}
	if !transient {
		st.oldLogE2 = st.oldLogE
		st.oldLogE = st.oldBandE
	} else {
		for i := range st.oldLogE {
			st.oldLogE[i] = min(st.oldLogE[i], oldBandE[i])
		}
	}
	// The background noise rises slowly and falls at once.
	maxBackgroundIncrease := float32(min(160, st.lossDuration+m)) * 0.001
	for i := range st.backgroundLogE {
		st.backgroundLogE[i] = min(st.backgroundLogE[i]+maxBackgroundIncrease, oldBandE[i])
	}
	for ch := 0; ch < 2; ch++ {
		for i := 0; i < nbEBands; i++ {
			if i < start || i >= end {
				oldBandE[ch*nbEBands+i] = 0
				st.oldLogE[ch*nbEBands+i], st.oldLogE2[ch*nbEBands+i] = -28, -28
			}
		}
	}
	st.rng = dec.rng
	st.deemphasis(pcm, n)
	st.lossDuration = 0
	if dec.tell() > 8*length {
		return ErrInvalidPacket
	}
	if dec.err {
		st.err = true
	}
	return nil
}
