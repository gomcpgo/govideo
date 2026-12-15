package opus

// The concealment of SILK frames that are missing (RFC 6716 §4.4), which
// is not normative and follows the reference: the pitch filter and the
// short-term filter of the last frame run on, fed with pieces of its
// excitation, fading; comfort noise in the spectrum of the silences is
// added; and the first frame after a loss is brought in gently.

func (d *silkChannel) plcReset() {
	d.plc.pitchLQ8 = int32(d.frameLength) << 7
	d.plc.prevGainQ16 = [2]int32{1 << 16, 1 << 16}
	d.plc.subfrLength = 20
	d.plc.nbSubfr = 2
}

func (d *silkChannel) plcCheckFs() {
	if d.fsKHz != d.plc.fsKHz {
		d.plcReset()
		d.plc.fsKHz = d.fsKHz
	}
}

// plcUpdate notes, after a good frame, what a concealment would need.
func (d *silkChannel) plcUpdate(ctl *silkControl) {
	d.plcCheckFs()
	plc := &d.plc
	d.prevSignalType = int(d.indices.signalType)
	if d.indices.signalType == typeVoiced {
		// The pitch filter of the last subframes within one pitch period
		// that has the largest gain.
		var ltpGainQ14 int32
		for j := 0; j*d.subfrLength < ctl.pitchL[d.nbSubfr-1] && j != d.nbSubfr; j++ {
			var tmp int32
			for i := 0; i < silkLTPOrder; i++ {
				tmp += int32(ctl.ltpCoefQ14[(d.nbSubfr-1-j)*silkLTPOrder+i])
			}
			if tmp > ltpGainQ14 {
				ltpGainQ14 = tmp
				copy(plc.ltpCoefQ14[:], ctl.ltpCoefQ14[(d.nbSubfr-1-j)*silkLTPOrder:])
				plc.pitchLQ8 = int32(ctl.pitchL[d.nbSubfr-1-j]) << 8
			}
		}
		plc.ltpCoefQ14 = [silkLTPOrder]int16{}
		plc.ltpCoefQ14[silkLTPOrder/2] = int16(ltpGainQ14)
		// Keep the gain between 0.7 and 0.95.
		if ltpGainQ14 < 11469 {
			scaleQ10 := 11469 << 10 / max(ltpGainQ14, 1)
			for i := range plc.ltpCoefQ14 {
				plc.ltpCoefQ14[i] = int16(smulbb(int32(plc.ltpCoefQ14[i]), scaleQ10) >> 10)
			}
		} else if ltpGainQ14 > 15565 {
			scaleQ14 := 15565 << 14 / max(ltpGainQ14, 1)
			for i := range plc.ltpCoefQ14 {
				plc.ltpCoefQ14[i] = int16(smulbb(int32(plc.ltpCoefQ14[i]), scaleQ14) >> 14)
			}
		}
	} else {
		plc.pitchLQ8 = int32(d.fsKHz*18) << 8
		plc.ltpCoefQ14 = [silkLTPOrder]int16{}
	}
	copy(plc.prevLPCQ12[:d.lpcOrder], ctl.predCoefQ12[1][:])
	plc.prevLTPScaleQ14 = int16(ctl.ltpScaleQ14)
	copy(plc.prevGainQ16[:], ctl.gainsQ16[d.nbSubfr-2:])
	plc.subfrLength = d.subfrLength
	plc.nbSubfr = d.nbSubfr
}

// plcConceal makes a frame in place of one that is missing.
func (d *silkChannel) plcConceal(ctl *silkControl, frame []int16) {
	d.plcCheckFs()
	var (
		sLTP    [silkMaxFrameLength]int16
		sLTPQ14 [2 * silkMaxFrameLength]int32
		excBuf  [2 * silkMaxSubfrLength]int16
		aQ12    [silkMaxLPCOrder]int16
	)
	plc := &d.plc
	harmAtt := [2]int32{32440, 31130}
	randAttV := [2]int32{31130, 26214}
	randAttUV := [2]int32{32440, 29491}
	prevGainQ10 := [2]int32{plc.prevGainQ16[0] >> 6, plc.prevGainQ16[1] >> 6}
	if d.firstFrameAfterReset {
		plc.prevLPCQ12 = [silkMaxLPCOrder]int16{}
	}
	// The noise comes from the quieter of the last two subframes of the
	// excitation.
	for k := 0; k < 2; k++ {
		for i := 0; i < d.subfrLength; i++ {
			excBuf[k*d.subfrLength+i] = int16(sat16(smulww(d.excQ14[i+(k+d.nbSubfr-2)*d.subfrLength], prevGainQ10[k]) >> 8))
		}
	}
	energy1, shift1 := sumSqrShift(excBuf[:d.subfrLength])
	energy2, shift2 := sumSqrShift(excBuf[d.subfrLength : 2*d.subfrLength])
	const randBufSize = 128
	randAt := max(0, plc.nbSubfr*plc.subfrLength-randBufSize)
	if energy1>>uint(shift2) < energy2>>uint(shift1) {
		randAt = max(0, (plc.nbSubfr-1)*plc.subfrLength-randBufSize)
	}
	randPtr := d.excQ14[randAt:]
	bQ14 := plc.ltpCoefQ14[:]
	randScaleQ14 := plc.randScaleQ14
	att := min(1, d.lossCnt)
	harmGainQ15 := harmAtt[att]
	randGainQ15 := randAttUV[att]
	if d.prevSignalType == typeVoiced {
		randGainQ15 = randAttV[att]
	}
	// The filter is widened a little at each frame lost.
	bwexpander(plc.prevLPCQ12[:], d.lpcOrder, 64881)
	copy(aQ12[:d.lpcOrder], plc.prevLPCQ12[:])
	if d.lossCnt == 0 {
		randScaleQ14 = 1 << 14
		if d.prevSignalType == typeVoiced {
			// Less noise, the stronger the pitch.
			for i := 0; i < silkLTPOrder; i++ {
				randScaleQ14 -= bQ14[i]
			}
			randScaleQ14 = max(3277, randScaleQ14)
			randScaleQ14 = int16(smulbb(int32(randScaleQ14), int32(plc.prevLTPScaleQ14)) >> 14)
		} else {
			// Less noise, the sharper the filter.
			invGainQ30 := lpcInversePredGain(plc.prevLPCQ12[:], d.lpcOrder)
			downScaleQ30 := min(int32(1<<30)>>3, invGainQ30)
			downScaleQ30 = max(int32(1<<30)>>8, downScaleQ30)
			downScaleQ30 <<= 3
			randGainQ15 = smulwb(downScaleQ30, randGainQ15) >> 14
		}
	}
	randSeed := plc.randSeed
	lag := int(rshiftRound(plc.pitchLQ8, 8))
	sLTPBufIdx := d.ltpMemLength
	// The output so far with the short-term prediction taken out, for the
	// pitch filter to run on.
	idx := d.ltpMemLength - lag - d.lpcOrder - silkLTPOrder/2
	lpcAnalysisFilter(sLTP[idx:], d.outBuf[idx:], aQ12[:], d.ltpMemLength-idx, d.lpcOrder)
	invGainQ30 := min(inverse32varQ(plc.prevGainQ16[1], 46), maxInt32>>1)
	for i := idx + d.lpcOrder; i < d.ltpMemLength; i++ {
		sLTPQ14[i] = smulwb(invGainQ30, int32(sLTP[i]))
	}
	for k := 0; k < d.nbSubfr; k++ {
		p := sLTPBufIdx - lag + silkLTPOrder/2
		for i := 0; i < d.subfrLength; i++ {
			pred := int32(2)
			pred = smlawb(pred, sLTPQ14[p], int32(bQ14[0]))
			pred = smlawb(pred, sLTPQ14[p-1], int32(bQ14[1]))
			pred = smlawb(pred, sLTPQ14[p-2], int32(bQ14[2]))
			pred = smlawb(pred, sLTPQ14[p-3], int32(bQ14[3]))
			pred = smlawb(pred, sLTPQ14[p-4], int32(bQ14[4]))
			p++
			randSeed = silkRand(randSeed)
			at := randSeed >> 25 & (randBufSize - 1)
			sLTPQ14[sLTPBufIdx] = smlawb(pred, randPtr[at], int32(randScaleQ14)) << 2
			sLTPBufIdx++
		}
		// The pitch dies away, the noise too, and the lag drifts longer.
		for j := range bQ14 {
			bQ14[j] = int16(smulbb(harmGainQ15, int32(bQ14[j])) >> 15)
		}
		randScaleQ14 = int16(smulbb(int32(randScaleQ14), randGainQ15) >> 15)
		plc.pitchLQ8 = smlawb(plc.pitchLQ8, plc.pitchLQ8, 655)
		plc.pitchLQ8 = min(plc.pitchLQ8, int32(18*d.fsKHz)<<8)
		lag = int(rshiftRound(plc.pitchLQ8, 8))
	}
	// The short-term filter.
	s := sLTPQ14[d.ltpMemLength-silkMaxLPCOrder:]
	copy(s[:silkMaxLPCOrder], d.sLPCQ14Buf[:])
	for i := 0; i < d.frameLength; i++ {
		pred := lpcPredict(s, silkMaxLPCOrder+i, aQ12[:], d.lpcOrder)
		s[silkMaxLPCOrder+i] = addSat32(s[silkMaxLPCOrder+i], lshiftSat32(pred, 4))
		frame[i] = int16(sat16(rshiftRound(smulww(s[silkMaxLPCOrder+i], prevGainQ10[1]), 8)))
	}
	copy(d.sLPCQ14Buf[:], s[d.frameLength:d.frameLength+silkMaxLPCOrder])
	plc.randSeed = randSeed
	plc.randScaleQ14 = randScaleQ14
	for i := range ctl.pitchL {
		ctl.pitchL[i] = lag
	}
	d.lossCnt++
}

// plcGlueFrames keeps the first good frame after a loss from being louder
// than the concealment before it: it comes in over the frame.
func (d *silkChannel) plcGlueFrames(frame []int16, n int) {
	plc := &d.plc
	if d.lossCnt != 0 {
		plc.concEnergy, plc.concEnergyShift = sumSqrShift(frame[:n])
		plc.lastFrameLost = true
		return
	}
	if plc.lastFrameLost {
		energy, energyShift := sumSqrShift(frame[:n])
		if energyShift > plc.concEnergyShift {
			plc.concEnergy >>= uint(energyShift - plc.concEnergyShift)
		} else if energyShift < plc.concEnergyShift {
			energy >>= uint(plc.concEnergyShift - energyShift)
		}
		if energy > plc.concEnergy {
			lz := clz32(plc.concEnergy) - 1
			plc.concEnergy <<= uint(lz)
			energy >>= uint(max(24-lz, 0))
			fracQ24 := plc.concEnergy / max(energy, 1)
			gainQ16 := sqrtApprox(fracQ24) << 4
			slopeQ16 := (1<<16 - gainQ16) / int32(n)
			// Four times as fast: a quarter of the frame.
			slopeQ16 <<= 2
			for i := 0; i < n; i++ {
				frame[i] = int16(smulwb(gainQ16, int32(frame[i])))
				gainQ16 += slopeQ16
				if gainQ16 > 1<<16 {
					break
				}
			}
		}
	}
	plc.lastFrameLost = false
}

func (d *silkChannel) cngReset() {
	step := int32(32767 / (d.lpcOrder + 1))
	var acc int32
	for i := 0; i < d.lpcOrder; i++ {
		acc += step
		d.cng.smthNLSFQ15[i] = int16(acc)
	}
	d.cng.smthGainQ16 = 0
	d.cng.randSeed = 3176576
}

// comfortNoise learns the background noise from the frames without voice,
// and adds it to a concealed frame.
func (d *silkChannel) comfortNoise(ctl *silkControl, frame []int16, n int) {
	cng := &d.cng
	if d.fsKHz != cng.fsKHz {
		d.cngReset()
		cng.fsKHz = d.fsKHz
	}
	if d.lossCnt == 0 && d.prevSignalType == typeNoVoiceActivity {
		// Smooth the spectrum and the level, and keep the excitation of the
		// loudest subframe.
		for i := 0; i < d.lpcOrder; i++ {
			cng.smthNLSFQ15[i] += int16(smulwb(int32(d.prevNLSFQ15[i])-int32(cng.smthNLSFQ15[i]), 16348))
		}
		var maxGainQ16 int32
		subfr := 0
		for i := 0; i < d.nbSubfr; i++ {
			if ctl.gainsQ16[i] > maxGainQ16 {
				maxGainQ16, subfr = ctl.gainsQ16[i], i
			}
		}
		copy(cng.excBufQ14[d.subfrLength:d.nbSubfr*d.subfrLength], cng.excBufQ14[:])
		copy(cng.excBufQ14[:d.subfrLength], d.excQ14[subfr*d.subfrLength:])
		for i := 0; i < d.nbSubfr; i++ {
			cng.smthGainQ16 += smulwb(ctl.gainsQ16[i]-cng.smthGainQ16, 4634)
			// A level more than 3 dB above the frame's falls to it at once.
			if smulww(cng.smthGainQ16, 46396) > ctl.gainsQ16[i] {
				cng.smthGainQ16 = ctl.gainsQ16[i]
			}
		}
	}
	if d.lossCnt == 0 {
		clear(cng.synthState[:d.lpcOrder])
		return
	}
	// The noise makes up what the concealment's own noise lacks of the
	// background's level.
	var sig [silkMaxFrameLength + silkMaxLPCOrder]int32
	var aQ12 [silkMaxLPCOrder]int16
	gainQ16 := smulww(int32(d.plc.randScaleQ14), d.plc.prevGainQ16[1])
	if gainQ16 >= 1<<21 || cng.smthGainQ16 > 1<<23 {
		gainQ16 = (gainQ16 >> 16) * (gainQ16 >> 16)
		gainQ16 = (cng.smthGainQ16>>16)*(cng.smthGainQ16>>16) - gainQ16<<5
		gainQ16 = sqrtApprox(gainQ16) << 16
	} else {
		gainQ16 = smulww(gainQ16, gainQ16)
		gainQ16 = smulww(cng.smthGainQ16, cng.smthGainQ16) - gainQ16<<5
		gainQ16 = sqrtApprox(gainQ16) << 8
	}
	gainQ10 := gainQ16 >> 6
	// Excitation picked at random from what was kept.
	excMask := int32(255)
	for excMask > int32(n) {
		excMask >>= 1
	}
	seed := cng.randSeed
	for i := 0; i < n; i++ {
		seed = silkRand(seed)
		sig[silkMaxLPCOrder+i] = cng.excBufQ14[seed>>24&excMask]
	}
	cng.randSeed = seed
	nlsf2a(aQ12[:], cng.smthNLSFQ15[:], d.lpcOrder)
	copy(sig[:silkMaxLPCOrder], cng.synthState[:])
	for i := 0; i < n; i++ {
		pred := lpcPredict(sig[:], silkMaxLPCOrder+i, aQ12[:], d.lpcOrder)
		sig[silkMaxLPCOrder+i] = addSat32(sig[silkMaxLPCOrder+i], lshiftSat32(pred, 4))
		frame[i] = int16(sat16(int32(frame[i]) + sat16(rshiftRound(smulww(sig[silkMaxLPCOrder+i], gainQ10), 8))))
	}
	copy(cng.synthState[:], sig[n:n+silkMaxLPCOrder])
}
