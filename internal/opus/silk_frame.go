package opus

// One channel of the SILK decoder (RFC 6716 §4.2): a frame of 10 or 20 ms
// is side information (gains, the short-term filter as line spectral
// frequencies, the pitch filter of a voiced frame) and an excitation of
// pulses, which goes through the pitch filter and the short-term filter.

const (
	silkMaxFrameLength    = 320 // 20 ms at 16 kHz
	silkMaxSubfrLength    = 80
	silkMaxLPCOrder       = 16
	silkMaxNbSubfr        = 4
	silkLTPOrder          = 5
	shellFrameLength      = 16
	silkMaxPulses         = 16
	nRateLevels           = 10
	nlsfQuantMaxAmplitude = 4

	typeNoVoiceActivity = 0
	typeUnvoiced        = 1
	typeVoiced          = 2

	// How a frame's parameters are coded: on their own, or against the
	// frame before.
	codeIndependently        = 0
	codeIndependentlyNoLTPSc = 1
	codeConditionally        = 2
)

// nlsfCodebook is the two-stage codebook of the line spectral frequencies
// for one filter order.
type nlsfCodebook struct {
	nVectors         int
	order            int
	quantStepSizeQ16 int32
	cb1NLSFQ8        []uint8
	cb1WghtQ9        []int16
	cb1ICDF          []uint8
	predQ8           []uint8
	ecSel            []uint8
	ecICDF           []uint8
	deltaMinQ15      []int16
}

var (
	nlsfCBNBMB = nlsfCodebook{32, 10, 11796, silkNLSFCB1NBMBQ8[:], silkNLSFCB1WghtQ9[:], silkNLSFCB1ICDFNBMB[:],
		silkNLSFPREDNBMBQ8[:], silkNLSFCB2SELECTNBMB[:], silkNLSFCB2ICDFNBMB[:], silkNLSFDELTAMINNBMBQ15[:]}
	nlsfCBWB = nlsfCodebook{32, 16, 9830, silkNLSFCB1WBQ8[:], silkNLSFCB1WBWghtQ9[:], silkNLSFCB1ICDFWB[:],
		silkNLSFPREDWBQ8[:], silkNLSFCB2SELECTWB[:], silkNLSFCB2ICDFWB[:], silkNLSFDELTAMINWBQ15[:]}

	silkLTPGainICDFs   = [3][]uint8{silkLTPGainICDF0[:], silkLTPGainICDF1[:], silkLTPGainICDF2[:]}
	silkLTPGainVqs     = [3][][5]int8{silkLTPGainVq0[:], silkLTPGainVq1[:], silkLTPGainVq2[:]}
	silkLBRRFlagsICDFs = [2][]uint8{silkLBRRFlags2ICDF[:], silkLBRRFlags3ICDF[:]}
)

// sideInfo is what a frame's side information decodes to before it is
// turned into filter coefficients.
type sideInfo struct {
	gainsIndices    [silkMaxNbSubfr]int8
	ltpIndex        [silkMaxNbSubfr]int8
	nlsfIndices     [silkMaxLPCOrder + 1]int8
	lagIndex        int16
	contourIndex    int8
	signalType      int8
	quantOffsetType int8
	nlsfInterpCoef  int8 // in quarters: where between the last frame's filter and this one's the first half of the frame lies
	perIndex        int8
	ltpScaleIndex   int8
	seed            int8
}

// silkControl is the parameters of one frame, ready for the synthesis.
type silkControl struct {
	pitchL      [silkMaxNbSubfr]int
	gainsQ16    [silkMaxNbSubfr]int32
	predCoefQ12 [2][silkMaxLPCOrder]int16
	ltpCoefQ14  [silkLTPOrder * silkMaxNbSubfr]int16
	ltpScaleQ14 int32
}

// silkPLC is what the concealment of lost frames keeps.
type silkPLC struct {
	pitchLQ8        int32
	ltpCoefQ14      [silkLTPOrder]int16
	prevLPCQ12      [silkMaxLPCOrder]int16
	lastFrameLost   bool
	randSeed        int32
	randScaleQ14    int16
	concEnergy      int32
	concEnergyShift int32
	prevLTPScaleQ14 int16
	prevGainQ16     [2]int32
	fsKHz           int
	nbSubfr         int
	subfrLength     int
}

// silkCNG is the comfort noise that fills lost frames: the spectrum and
// level of the silence between words, learnt while the stream runs.
type silkCNG struct {
	excBufQ14   [silkMaxFrameLength]int32
	smthNLSFQ15 [silkMaxLPCOrder]int16
	synthState  [silkMaxLPCOrder]int32
	smthGainQ16 int32
	randSeed    int32
	fsKHz       int
}

// silkChannel is the state of one channel.
type silkChannel struct {
	prevGainQ16          int32
	excQ14               [silkMaxFrameLength]int32
	sLPCQ14Buf           [silkMaxLPCOrder]int32
	outBuf               [silkMaxFrameLength + 2*silkMaxSubfrLength]int16
	lagPrev              int
	lastGainIndex        int8
	fsKHz                int
	nbSubfr              int
	frameLength          int
	subfrLength          int
	ltpMemLength         int
	lpcOrder             int
	prevNLSFQ15          [silkMaxLPCOrder]int16
	firstFrameAfterReset bool
	pitchLagLowBitsICDF  []uint8
	pitchContourICDF     []uint8
	nFramesDecoded       int
	nFramesPerPacket     int
	ecPrevSignalType     int
	ecPrevLagIndex       int16
	vadFlags             [3]bool
	lbrrFlag             bool
	lbrrFlags            [3]bool
	resampler            silkResampler
	nlsfCB               *nlsfCodebook
	indices              sideInfo
	cng                  silkCNG
	lossCnt              int
	prevSignalType       int
	plc                  silkPLC
}

// init puts the channel in the state of a decoder that has seen nothing.
func (d *silkChannel) init() {
	*d = silkChannel{firstFrameAfterReset: true, prevGainQ16: 65536}
	d.cngReset()
	d.plcReset()
}

// setFs prepares the channel for frames at the rate fsKHz (8, 12 or 16).
func (d *silkChannel) setFs(fsKHz int) {
	d.subfrLength = 5 * fsKHz
	frameLength := d.nbSubfr * d.subfrLength
	if d.fsKHz != fsKHz {
		d.resampler.init(fsKHz * 1000)
	}
	if d.fsKHz == fsKHz && frameLength == d.frameLength {
		return
	}
	switch {
	case fsKHz == 8 && d.nbSubfr == silkMaxNbSubfr:
		d.pitchContourICDF = silkPitchContourNBICDF[:]
	case fsKHz == 8:
		d.pitchContourICDF = silkPitchContour10MsNBICDF[:]
	case d.nbSubfr == silkMaxNbSubfr:
		d.pitchContourICDF = silkPitchContourICDF[:]
	default:
		d.pitchContourICDF = silkPitchContour10MsICDF[:]
	}
	if d.fsKHz != fsKHz {
		d.ltpMemLength = 20 * fsKHz
		if fsKHz == 16 {
			d.lpcOrder, d.nlsfCB = 16, &nlsfCBWB
		} else {
			d.lpcOrder, d.nlsfCB = 10, &nlsfCBNBMB
		}
		switch fsKHz {
		case 16:
			d.pitchLagLowBitsICDF = silkUniform8ICDF[:]
		case 12:
			d.pitchLagLowBitsICDF = silkUniform6ICDF[:]
		default:
			d.pitchLagLowBitsICDF = silkUniform4ICDF[:]
		}
		d.firstFrameAfterReset = true
		d.lagPrev = 100
		d.lastGainIndex = 10
		d.prevSignalType = typeNoVoiceActivity
		d.outBuf = [len(d.outBuf)]int16{}
		d.sLPCQ14Buf = [silkMaxLPCOrder]int32{}
	}
	d.fsKHz = fsKHz
	d.frameLength = frameLength
}

// nlsfUnpack gives, for the first-stage vector chosen, the tables the
// residual of each coefficient is read with (ecIx) and predicted with.
func nlsfUnpack(ecIx []int16, predQ8 []uint8, cb *nlsfCodebook, cb1Index int) {
	sel := cb.ecSel[cb1Index*cb.order/2:]
	for i := 0; i < cb.order; i += 2 {
		entry := int(sel[i/2])
		ecIx[i] = int16((entry >> 1 & 7) * (2*nlsfQuantMaxAmplitude + 1))
		predQ8[i] = cb.predQ8[i+(entry&1)*(cb.order-1)]
		ecIx[i+1] = int16((entry >> 5 & 7) * (2*nlsfQuantMaxAmplitude + 1))
		predQ8[i+1] = cb.predQ8[i+(entry>>4&1)*(cb.order-1)+1]
	}
}

// decodeIndices reads the side information of a frame (RFC 6716 §4.2.7.1
// to §4.2.7.7). An LBRR frame, a copy of an earlier frame at a lower rate
// that a stream may carry for a receiver that lost that frame, is read the
// same way.
func (d *silkChannel) decodeIndices(dec *rangeDecoder, frameIndex int, lbrr bool, condCoding int) {
	ind := &d.indices
	var ix int
	if lbrr || d.vadFlags[frameIndex] {
		ix = dec.icdf(silkTypeOffsetVADICDF[:], 8) + 2
	} else {
		ix = dec.icdf(silkTypeOffsetNoVADICDF[:], 8)
	}
	ind.signalType = int8(ix >> 1)
	ind.quantOffsetType = int8(ix & 1)
	// Gains: the first against the frame before, or on its own; the others
	// against the one before.
	if condCoding == codeConditionally {
		ind.gainsIndices[0] = int8(dec.icdf(silkDeltaGainICDF[:], 8))
	} else {
		ind.gainsIndices[0] = int8(dec.icdf(silkGainICDF[ind.signalType][:], 8) << 3)
		ind.gainsIndices[0] += int8(dec.icdf(silkUniform8ICDF[:], 8))
	}
	for i := 1; i < d.nbSubfr; i++ {
		ind.gainsIndices[i] = int8(dec.icdf(silkDeltaGainICDF[:], 8))
	}
	// Line spectral frequencies: a vector, then a residual for each.
	cb := d.nlsfCB
	ind.nlsfIndices[0] = int8(dec.icdf(cb.cb1ICDF[int(ind.signalType>>1)*cb.nVectors:], 8))
	var ecIx [silkMaxLPCOrder]int16
	var predQ8 [silkMaxLPCOrder]uint8
	nlsfUnpack(ecIx[:], predQ8[:], cb, int(ind.nlsfIndices[0]))
	for i := 0; i < cb.order; i++ {
		ix = dec.icdf(cb.ecICDF[ecIx[i]:], 8)
		if ix == 0 {
			ix -= dec.icdf(silkNLSFEXTICDF[:], 8)
		} else if ix == 2*nlsfQuantMaxAmplitude {
			ix += dec.icdf(silkNLSFEXTICDF[:], 8)
		}
		ind.nlsfIndices[i+1] = int8(ix - nlsfQuantMaxAmplitude)
	}
	ind.nlsfInterpCoef = 4
	if d.nbSubfr == silkMaxNbSubfr {
		ind.nlsfInterpCoef = int8(dec.icdf(silkNLSFInterpolationFactorICDF[:], 8))
	}
	if ind.signalType == typeVoiced {
		// The pitch lag, against the frame before where that is voiced, and
		// how it moves through the frame.
		absolute := true
		if condCoding == codeConditionally && d.ecPrevSignalType == typeVoiced {
			if delta := dec.icdf(silkPitchDeltaICDF[:], 8); delta > 0 {
				ind.lagIndex = d.ecPrevLagIndex + int16(delta-9)
				absolute = false
			}
		}
		if absolute {
			ind.lagIndex = int16(dec.icdf(silkPitchLagICDF[:], 8) * (d.fsKHz >> 1))
			ind.lagIndex += int16(dec.icdf(d.pitchLagLowBitsICDF, 8))
		}
		d.ecPrevLagIndex = ind.lagIndex
		ind.contourIndex = int8(dec.icdf(d.pitchContourICDF, 8))
		// The pitch filter's taps.
		ind.perIndex = int8(dec.icdf(silkLTPPerIndexICDF[:], 8))
		for k := 0; k < d.nbSubfr; k++ {
			ind.ltpIndex[k] = int8(dec.icdf(silkLTPGainICDFs[ind.perIndex], 8))
		}
		ind.ltpScaleIndex = 0
		if condCoding == codeIndependently {
			ind.ltpScaleIndex = int8(dec.icdf(silkLTPscaleICDF[:], 8))
		}
	}
	d.ecPrevSignalType = int(ind.signalType)
	ind.seed = int8(dec.icdf(silkUniform4ICDF[:], 8))
}

// shellDecode shares the pulses of a block of 16 samples out among them, by
// halves (RFC 6716 §4.2.7.8.3).
func shellDecode(pulses0 []int16, dec *rangeDecoder, pulses4 int) {
	split := func(child []int16, p int16, table []uint8) {
		if p > 0 {
			child[0] = int16(dec.icdf(table[silkShellCodeTableOffsets[p]:], 8))
			child[1] = p - child[0]
		} else {
			child[0], child[1] = 0, 0
		}
	}
	var pulses3 [2]int16
	var pulses2 [4]int16
	var pulses1 [8]int16
	t0, t1, t2, t3 := silkShellCodeTable0[:], silkShellCodeTable1[:], silkShellCodeTable2[:], silkShellCodeTable3[:]
	split(pulses3[0:], int16(pulses4), t3)
	split(pulses2[0:], pulses3[0], t2)
	split(pulses1[0:], pulses2[0], t1)
	split(pulses0[0:], pulses1[0], t0)
	split(pulses0[2:], pulses1[1], t0)
	split(pulses1[2:], pulses2[1], t1)
	split(pulses0[4:], pulses1[2], t0)
	split(pulses0[6:], pulses1[3], t0)
	split(pulses2[2:], pulses3[1], t2)
	split(pulses1[4:], pulses2[2], t1)
	split(pulses0[8:], pulses1[4], t0)
	split(pulses0[10:], pulses1[5], t0)
	split(pulses1[6:], pulses2[3], t1)
	split(pulses0[12:], pulses1[6], t0)
	split(pulses0[14:], pulses1[7], t0)
}

// silkDecodePulses reads the excitation of a frame (RFC 6716 §4.2.7.8): the
// count of pulses in each block of 16 samples, where they lie, the low bits
// of large ones, and the signs.
func silkDecodePulses(dec *rangeDecoder, pulses []int16, signalType, quantOffsetType, frameLength int) {
	var sumPulses, nLshifts [silkMaxFrameLength / shellFrameLength]int
	rateLevel := dec.icdf(silkRateLevelsICDF[signalType>>1][:], 8)
	iter := frameLength >> 4
	if iter*shellFrameLength < frameLength {
		iter++ // 10 ms at 12 kHz: a last block of which half is used
	}
	for i := 0; i < iter; i++ {
		sumPulses[i] = dec.icdf(silkPulsesPerBlockICDF[rateLevel][:], 8)
		// A count past the largest says the block's pulses have one more low
		// bit, read afterwards.
		for sumPulses[i] == silkMaxPulses+1 {
			nLshifts[i]++
			sumPulses[i] = dec.icdf(silkPulsesPerBlockICDF[nRateLevels-1][b2i(nLshifts[i] == 10):], 8)
		}
	}
	for i := 0; i < iter; i++ {
		block := pulses[i*shellFrameLength : (i+1)*shellFrameLength]
		if sumPulses[i] > 0 {
			shellDecode(block, dec, sumPulses[i])
		} else {
			clear(block)
		}
	}
	for i := 0; i < iter; i++ {
		if nLshifts[i] == 0 {
			continue
		}
		block := pulses[i*shellFrameLength : (i+1)*shellFrameLength]
		for k := range block {
			absQ := int(block[k])
			for j := 0; j < nLshifts[i]; j++ {
				absQ = absQ<<1 + dec.icdf(silkLsbICDF[:], 8)
			}
			block[k] = int16(absQ)
		}
		sumPulses[i] |= nLshifts[i] << 5
	}
	// Signs.
	icdf := [2]uint8{}
	icdfTable := silkSignICDF[7*(quantOffsetType+signalType<<1):]
	blocks := (frameLength + shellFrameLength/2) >> 4
	for i := 0; i < blocks; i++ {
		p := sumPulses[i]
		if p <= 0 {
			continue
		}
		icdf[0] = icdfTable[min(p&0x1F, 6)]
		block := pulses[i*shellFrameLength : (i+1)*shellFrameLength]
		for j := range block {
			if block[j] > 0 && dec.icdf(icdf[:], 8) == 0 {
				block[j] = -block[j]
			}
		}
	}
}

// gainsDequant turns the gain indices into gains.
func gainsDequant(gainQ16 []int32, ind []int8, prevInd *int8, conditional bool, nbSubfr int) {
	const (
		minQGainDB  = 2
		maxQGainDB  = 88
		nLevels     = 64
		maxDelta    = 36
		minDelta    = -4
		offset      = minQGainDB*128/6 + 16*128
		invScaleQ16 = 65536 * ((maxQGainDB - minQGainDB) * 128 / 6) / (nLevels - 1)
	)
	prev := int(*prevInd)
	for k := 0; k < nbSubfr; k++ {
		if k == 0 && !conditional {
			// A gain on its own cannot fall more than 16 steps at once.
			prev = max(int(ind[k]), prev-16)
		} else {
			indTmp := int(ind[k]) + minDelta
			// Large steps up count double.
			threshold := 2*maxDelta - nLevels + prev
			if indTmp > threshold {
				prev += indTmp<<1 - threshold
			} else {
				prev += indTmp
			}
		}
		prev = min(max(prev, 0), nLevels-1)
		gainQ16[k] = log2lin(min(smulwb(invScaleQ16, int32(prev))+offset, 3967))
	}
	*prevInd = int8(prev)
}

// decodePitch turns the lag and contour indices into a lag for each
// subframe.
func decodePitch(lagIndex int16, contourIndex int8, pitchLags []int, fsKHz, nbSubfr int) {
	minLag, maxLag := 2*fsKHz, 18*fsKHz
	lag := minLag + int(lagIndex)
	for k := 0; k < nbSubfr; k++ {
		var off int8
		switch {
		case fsKHz == 8 && nbSubfr == silkMaxNbSubfr:
			off = silkCBLagsStage2[k][contourIndex]
		case fsKHz == 8:
			off = silkCBLagsStage210Ms[k][contourIndex]
		case nbSubfr == silkMaxNbSubfr:
			off = silkCBLagsStage3[k][contourIndex]
		default:
			off = silkCBLagsStage310Ms[k][contourIndex]
		}
		pitchLags[k] = min(max(lag+int(off), minLag), maxLag)
	}
}

// bwexpander widens the peaks of a filter: its k-th coefficient is scaled
// by the k-th power of chirp.
func bwexpander(ar []int16, d int, chirpQ16 int32) {
	chirpMinusOne := chirpQ16 - 65536
	for i := 0; i < d-1; i++ {
		ar[i] = int16(rshiftRound(chirpQ16*int32(ar[i]), 16))
		chirpQ16 += rshiftRound(chirpQ16*chirpMinusOne, 16)
	}
	ar[d-1] = int16(rshiftRound(chirpQ16*int32(ar[d-1]), 16))
}

func bwexpander32(ar []int32, d int, chirpQ16 int32) {
	chirpMinusOne := chirpQ16 - 65536
	for i := 0; i < d-1; i++ {
		ar[i] = smulww(chirpQ16, ar[i])
		chirpQ16 += rshiftRound(chirpQ16*chirpMinusOne, 16)
	}
	ar[d-1] = smulww(chirpQ16, ar[d-1])
}

// decodeParameters turns the side information of a frame into gains and
// filter coefficients (RFC 6716 §4.2.7.4 to §4.2.7.6).
func (d *silkChannel) decodeParameters(ctl *silkControl, condCoding int) {
	ind := &d.indices
	gainsDequant(ctl.gainsQ16[:], ind.gainsIndices[:], &d.lastGainIndex, condCoding == codeConditionally, d.nbSubfr)
	var nlsfQ15, nlsf0Q15 [silkMaxLPCOrder]int16
	nlsfDecode(nlsfQ15[:], ind.nlsfIndices[:], d.nlsfCB)
	nlsf2a(ctl.predCoefQ12[1][:], nlsfQ15[:], d.lpcOrder)
	// After a reset there is no frame before to go from.
	if d.firstFrameAfterReset {
		ind.nlsfInterpCoef = 4
	}
	if ind.nlsfInterpCoef < 4 {
		// The first half of the frame has a filter between the last frame's
		// and this one's.
		for i := 0; i < d.lpcOrder; i++ {
			nlsf0Q15[i] = d.prevNLSFQ15[i] + int16(int32(ind.nlsfInterpCoef)*(int32(nlsfQ15[i])-int32(d.prevNLSFQ15[i]))>>2)
		}
		nlsf2a(ctl.predCoefQ12[0][:], nlsf0Q15[:], d.lpcOrder)
	} else {
		ctl.predCoefQ12[0] = ctl.predCoefQ12[1]
	}
	copy(d.prevNLSFQ15[:d.lpcOrder], nlsfQ15[:])
	if d.lossCnt != 0 {
		// After a loss the filters are widened a little.
		bwexpander(ctl.predCoefQ12[0][:], d.lpcOrder, 63570)
		bwexpander(ctl.predCoefQ12[1][:], d.lpcOrder, 63570)
	}
	if ind.signalType == typeVoiced {
		decodePitch(ind.lagIndex, ind.contourIndex, ctl.pitchL[:], d.fsKHz, d.nbSubfr)
		cbk := silkLTPGainVqs[ind.perIndex]
		for k := 0; k < d.nbSubfr; k++ {
			for i := 0; i < silkLTPOrder; i++ {
				ctl.ltpCoefQ14[k*silkLTPOrder+i] = int16(cbk[ind.ltpIndex[k]][i]) << 7
			}
		}
		ctl.ltpScaleQ14 = int32(silkLTPScalesTableQ14[ind.ltpScaleIndex])
	} else {
		clear(ctl.pitchL[:d.nbSubfr])
		clear(ctl.ltpCoefQ14[:silkLTPOrder*d.nbSubfr])
		ind.perIndex = 0
		ctl.ltpScaleQ14 = 0
	}
}

// lpcAnalysisFilter takes the short-term prediction out of in: out[i] is
// in[i] less what the d samples before it predict; the first d outputs are
// zero.
func lpcAnalysisFilter(out, in []int16, b []int16, n, d int) {
	for ix := d; ix < n; ix++ {
		var acc int32
		for j := 0; j < d; j++ {
			acc += int32(in[ix-1-j]) * int32(b[j])
		}
		acc = int32(in[ix])<<12 - acc
		out[ix] = int16(sat16(rshiftRound(acc, 12)))
	}
	clear(out[:d])
}

// lpcPredict returns the short-term prediction of the next sample from the
// order samples that end at s[at-1], with 10 fractional bits.
func lpcPredict(s []int32, at int, a []int16, order int) int32 {
	// The rounding offset comes first, as in the reference.
	pred := int32(order >> 1)
	for j := 0; j < order; j++ {
		pred = smlawb(pred, s[at-1-j], int32(a[j]))
	}
	return pred
}

// decodeCore makes the samples of a frame from its excitation and its
// parameters (RFC 6716 §4.2.7.9).
func (d *silkChannel) decodeCore(ctl *silkControl, xq []int16, pulses []int16) {
	var (
		sLTP    [silkMaxFrameLength]int16
		sLTPQ15 [2 * silkMaxFrameLength]int32
		resQ14  [silkMaxSubfrLength]int32
		sLPCQ14 [silkMaxSubfrLength + silkMaxLPCOrder]int32
	)
	ind := &d.indices
	offsetQ10 := int32(silkQuantizationOffsetsQ10[ind.signalType>>1][ind.quantOffsetType])
	interpolated := ind.nlsfInterpCoef < 4
	// The excitation: the pulses, pulled a little toward zero and offset,
	// with pseudo-random signs.
	randSeed := int32(ind.seed)
	for i := 0; i < d.frameLength; i++ {
		randSeed = silkRand(randSeed)
		e := int32(pulses[i]) << 14
		if e > 0 {
			e -= 80 << 4
		} else if e < 0 {
			e += 80 << 4
		}
		e += offsetQ10 << 4
		if randSeed < 0 {
			e = -e
		}
		d.excQ14[i] = e
		randSeed += int32(pulses[i])
	}
	copy(sLPCQ14[:silkMaxLPCOrder], d.sLPCQ14Buf[:])
	sLTPBufIdx := d.ltpMemLength
	lag := 0
	for k := 0; k < d.nbSubfr; k++ {
		excQ14 := d.excQ14[k*d.subfrLength:]
		pxq := xq[k*d.subfrLength:]
		presQ14 := resQ14[:]
		aQ12 := ctl.predCoefQ12[k>>1][:]
		bQ14 := ctl.ltpCoefQ14[k*silkLTPOrder : (k+1)*silkLTPOrder]
		signalType := int(ind.signalType)
		gainQ10 := ctl.gainsQ16[k] >> 6
		invGainQ31 := inverse32varQ(ctl.gainsQ16[k], 47)
		// The filters' memories are on the scale of the gain before.
		gainAdjQ16 := int32(1 << 16)
		if ctl.gainsQ16[k] != d.prevGainQ16 {
			gainAdjQ16 = div32varQ(d.prevGainQ16, ctl.gainsQ16[k], 16)
			for i := 0; i < silkMaxLPCOrder; i++ {
				sLPCQ14[i] = smulww(gainAdjQ16, sLPCQ14[i])
			}
		}
		d.prevGainQ16 = ctl.gainsQ16[k]
		// After a loss in voiced speech, an unvoiced frame keeps a little of
		// the pitch for its first half.
		if d.lossCnt != 0 && d.prevSignalType == typeVoiced && ind.signalType != typeVoiced && k < silkMaxNbSubfr/2 {
			clear(bQ14)
			bQ14[silkLTPOrder/2] = 4096
			signalType = typeVoiced
			ctl.pitchL[k] = d.lagPrev
		}
		if signalType == typeVoiced {
			lag = ctl.pitchL[k]
			if k == 0 || (k == 2 && interpolated) {
				// The pitch filter works on the output with the short-term
				// prediction taken out, by this half's filter.
				startIdx := d.ltpMemLength - lag - d.lpcOrder - silkLTPOrder/2
				if k == 2 {
					copy(d.outBuf[d.ltpMemLength:], xq[:2*d.subfrLength])
				}
				lpcAnalysisFilter(sLTP[startIdx:], d.outBuf[startIdx+k*d.subfrLength:], aQ12, d.ltpMemLength-startIdx, d.lpcOrder)
				if k == 0 {
					invGainQ31 = smulwb(invGainQ31, ctl.ltpScaleQ14) << 2
				}
				for i := 0; i < lag+silkLTPOrder/2; i++ {
					sLTPQ15[sLTPBufIdx-i-1] = smulwb(invGainQ31, int32(sLTP[d.ltpMemLength-i-1]))
				}
			} else if gainAdjQ16 != 1<<16 {
				for i := 0; i < lag+silkLTPOrder/2; i++ {
					sLTPQ15[sLTPBufIdx-i-1] = smulww(gainAdjQ16, sLTPQ15[sLTPBufIdx-i-1])
				}
			}
			// The long-term prediction: five taps around a lag back.
			p := sLTPBufIdx - lag + silkLTPOrder/2
			for i := 0; i < d.subfrLength; i++ {
				pred := int32(2)
				pred = smlawb(pred, sLTPQ15[p], int32(bQ14[0]))
				pred = smlawb(pred, sLTPQ15[p-1], int32(bQ14[1]))
				pred = smlawb(pred, sLTPQ15[p-2], int32(bQ14[2]))
				pred = smlawb(pred, sLTPQ15[p-3], int32(bQ14[3]))
				pred = smlawb(pred, sLTPQ15[p-4], int32(bQ14[4]))
				p++
				presQ14[i] = excQ14[i] + pred<<1
				sLTPQ15[sLTPBufIdx] = presQ14[i] << 1
				sLTPBufIdx++
			}
		} else {
			presQ14 = excQ14
		}
		// The short-term prediction.
		for i := 0; i < d.subfrLength; i++ {
			pred := lpcPredict(sLPCQ14[:], silkMaxLPCOrder+i, aQ12, d.lpcOrder)
			sLPCQ14[silkMaxLPCOrder+i] = addSat32(presQ14[i], lshiftSat32(pred, 4))
			pxq[i] = int16(sat16(rshiftRound(smulww(sLPCQ14[silkMaxLPCOrder+i], gainQ10), 8)))
		}
		copy(sLPCQ14[:silkMaxLPCOrder], sLPCQ14[d.subfrLength:])
	}
	copy(d.sLPCQ14Buf[:], sLPCQ14[:silkMaxLPCOrder])
}

// decodeFrame decodes one frame of the channel into out, or conceals it if
// it is lost, and returns its length.
func (d *silkChannel) decodeFrame(dec *rangeDecoder, out []int16, lost bool, condCoding int) int {
	var ctl silkControl
	n := d.frameLength
	if !lost {
		var pulses [silkMaxFrameLength]int16
		d.decodeIndices(dec, d.nFramesDecoded, false, condCoding)
		silkDecodePulses(dec, pulses[:], int(d.indices.signalType), int(d.indices.quantOffsetType), n)
		d.decodeParameters(&ctl, condCoding)
		d.decodeCore(&ctl, out, pulses[:])
		d.plcUpdate(&ctl)
		d.lossCnt = 0
		d.prevSignalType = int(d.indices.signalType)
		d.firstFrameAfterReset = false
	} else {
		d.plcConceal(&ctl, out)
	}
	// The output is kept for the pitch filter of the frames to come.
	mv := d.ltpMemLength - n
	copy(d.outBuf[:mv], d.outBuf[n:n+mv])
	copy(d.outBuf[mv:], out[:n])
	d.comfortNoise(&ctl, out, n)
	d.plcGlueFrames(out, n)
	d.lagPrev = ctl.pitchL[d.nbSubfr-1]
	return n
}
