package opus

import "math"

// The concealment of a CELT frame that is missing (RFC 6716 §4.4). It is
// not normative, and follows the reference: the first frames lost repeat the
// last pitch period of the output, through a filter that keeps the
// spectrum's shape, fading; a long loss, or one in a hybrid stream, is noise
// with the energies of the last frame, fading to the background.

func innerProd(x, y []float32, n int) float32 {
	var sum float32
	for i := 0; i < n; i++ {
		sum += x[i] * y[i]
	}
	return sum
}

// pitchXcorr gives the correlation of x with y at each of maxPitch lags.
func pitchXcorr(x, y, xcorr []float32, n, maxPitch int) {
	for i := 0; i < maxPitch; i++ {
		xcorr[i] = innerProd(x, y[i:], n)
	}
}

// celtAutocorr computes the autocorrelation of the n samples of x up to lag,
// through the mode's window at both ends if windowed.
func celtAutocorr(x, ac []float32, windowed bool, lag, n int, scratch []float32) {
	fastN := n - lag
	xptr := x
	if windowed {
		xx := scratch[:n]
		copy(xx, x[:n])
		for i := 0; i < celtOverlap; i++ {
			xx[i] = x[i] * celtWindow[i]
			xx[n-i-1] = x[n-i-1] * celtWindow[i]
		}
		xptr = xx
	}
	pitchXcorr(xptr, xptr, ac, fastN, lag+1)
	for k := 0; k <= lag; k++ {
		var d float32
		for i := k + fastN; i < n; i++ {
			d += xptr[i] * xptr[i-k]
		}
		ac[k] += d
	}
}

// celtLPC finds the p prediction coefficients of the autocorrelation ac
// (Levinson-Durbin).
func celtLPC(lpc, ac []float32, p int) {
	clear(lpc[:p])
	if ac[0] <= 1e-10 {
		return
	}
	e := ac[0]
	for i := 0; i < p; i++ {
		var rr float32
		for j := 0; j < i; j++ {
			rr += lpc[j] * ac[i-j]
		}
		rr += ac[i+1]
		r := -rr / e
		lpc[i] = r
		for j := 0; j < (i+1)>>1; j++ {
			tmp1, tmp2 := lpc[j], lpc[i-1-j]
			lpc[j] = tmp1 + r*tmp2
			lpc[i-1-j] = tmp2 + r*tmp1
		}
		e -= r * r * e
		if e <= 0.001*ac[0] {
			break
		}
	}
}

// pitchDownsample makes, of one or two channels of n samples, one signal at
// half the rate with its spectrum flattened, to look for a pitch in.
func pitchDownsample(x [2][]float32, xlp []float32, n, c int, scratch []float32) {
	half := n >> 1
	for i := 1; i < half; i++ {
		xlp[i] = 0.25*x[0][2*i-1] + 0.25*x[0][2*i+1] + 0.5*x[0][2*i]
	}
	xlp[0] = 0.25*x[0][1] + 0.5*x[0][0]
	if c == 2 {
		for i := 1; i < half; i++ {
			xlp[i] += 0.25*x[1][2*i-1] + 0.25*x[1][2*i+1] + 0.5*x[1][2*i]
		}
		xlp[0] += 0.25*x[1][1] + 0.5*x[1][0]
	}
	var ac [5]float32
	var lpc [4]float32
	celtAutocorr(xlp, ac[:], false, 4, half, scratch)
	ac[0] *= 1.0001
	for i := 1; i <= 4; i++ {
		ac[i] -= ac[i] * (0.008 * float32(i)) * (0.008 * float32(i))
	}
	celtLPC(lpc[:], ac[:], 4)
	tmp := float32(1)
	for i := 0; i < 4; i++ {
		tmp *= 0.9
		lpc[i] *= tmp
	}
	const c1 = 0.8
	num := [5]float32{lpc[0] + 0.8, lpc[1] + c1*lpc[0], lpc[2] + c1*lpc[1], lpc[3] + c1*lpc[2], c1 * lpc[3]}
	var mem [5]float32
	for i := 0; i < half; i++ {
		sum := xlp[i] + num[0]*mem[0] + num[1]*mem[1] + num[2]*mem[2] + num[3]*mem[3] + num[4]*mem[4]
		mem[4], mem[3], mem[2], mem[1], mem[0] = mem[3], mem[2], mem[1], mem[0], xlp[i]
		xlp[i] = sum
	}
}

// findBestPitch picks the two lags whose correlation is largest against the
// energy of y there.
func findBestPitch(xcorr, y []float32, n, maxPitch int) (best [2]int) {
	syy := float32(1)
	bestNum := [2]float32{-1, -1}
	var bestDen [2]float32
	best[1] = 1
	for j := 0; j < n; j++ {
		syy += y[j] * y[j]
	}
	for i := 0; i < maxPitch; i++ {
		if xcorr[i] > 0 {
			xcorr16 := xcorr[i] * 1e-12
			num := xcorr16 * xcorr16
			if num*bestDen[1] > bestNum[1]*syy {
				if num*bestDen[0] > bestNum[0]*syy {
					bestNum[1], bestDen[1], best[1] = bestNum[0], bestDen[0], best[0]
					bestNum[0], bestDen[0], best[0] = num, syy, i
				} else {
					bestNum[1], bestDen[1], best[1] = num, syy, i
				}
			}
		}
		syy += y[i+n]*y[i+n] - y[i]*y[i]
		syy = max(1, syy)
	}
	return best
}

// pitchSearch returns the lag, of maxPitch, at which the n samples of xlp
// are most like y: at a quarter of the rate first, then around the two best
// there.
func pitchSearch(xlp, y []float32, n, maxPitch int, scratch []float32) int {
	lag := n + maxPitch
	xlp4 := scratch[:n>>2]
	ylp4 := scratch[n>>2 : n>>2+lag>>2]
	xcorr := scratch[n>>2+lag>>2:][:maxPitch>>1]
	for j := range xlp4 {
		xlp4[j] = xlp[2*j]
	}
	for j := range ylp4 {
		ylp4[j] = y[2*j]
	}
	pitchXcorr(xlp4, ylp4, xcorr, n>>2, maxPitch>>2)
	best := findBestPitch(xcorr, ylp4, n>>2, maxPitch>>2)
	for i := 0; i < maxPitch>>1; i++ {
		xcorr[i] = 0
		if abs(i-2*best[0]) > 2 && abs(i-2*best[1]) > 2 {
			continue
		}
		xcorr[i] = max(-1, innerProd(xlp, y[i:], n>>1))
	}
	best = findBestPitch(xcorr, y, n>>1, maxPitch>>1)
	offset := 0
	if best[0] > 0 && best[0] < maxPitch>>1-1 {
		a, b, c := xcorr[best[0]-1], xcorr[best[0]], xcorr[best[0]+1]
		if c-a > 0.7*(b-a) {
			offset = 1
		} else if a-c > 0.7*(b-c) {
			offset = -1
		}
	}
	return 2*best[0] - offset
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// plcPitchSearch finds the pitch period of the output so far.
func (st *celtDecoder) plcPitchSearch(scratch []float32) int {
	lp := scratch[:decodeBufferSize>>1]
	rest := scratch[decodeBufferSize>>1:]
	pitchDownsample([2][]float32{st.mem[0][:], st.mem[1][:]}, lp, decodeBufferSize, st.channels, rest)
	index := pitchSearch(lp[plcPitchLagMax>>1:], lp, decodeBufferSize-plcPitchLagMax, plcPitchLagMax-plcPitchLagMin, rest)
	return plcPitchLagMax - index
}

// decodeLost makes the n samples of a frame that is missing.
func (st *celtDecoder) decodeLost(n, lm int) {
	c := st.channels
	lossDuration := st.lossDuration
	start := st.start
	if lossDuration >= 40 || start != 0 || st.skipPLC {
		// Noise in the shape of the last spectrum.
		end := st.end
		effEnd := max(start, min(end, nbEBands))
		x := st.x[:c*n]
		for ch := 0; ch < c; ch++ {
			copy(st.mem[ch][:], st.mem[ch][n:decodeBufferSize+celtOverlap/2])
		}
		decay := float32(0.5)
		if lossDuration == 0 {
			decay = 1.5
		}
		for ch := 0; ch < c; ch++ {
			for i := start; i < end; i++ {
				st.oldBandE[ch*nbEBands+i] = max(st.backgroundLogE[ch*nbEBands+i], st.oldBandE[ch*nbEBands+i]-decay)
			}
		}
		seed := st.rng
		for ch := 0; ch < c; ch++ {
			for i := start; i < effEnd; i++ {
				boffs := n*ch + int(eBands[i])<<uint(lm)
				blen := int(eBands[i+1]-eBands[i]) << uint(lm)
				for j := 0; j < blen; j++ {
					seed = celtLCGRand(seed)
					x[boffs+j] = float32(int32(seed) >> 20)
				}
				renormalise(x[boffs:], blen, 1)
			}
		}
		st.rng = seed
		st.synthesis(x, st.oldBandE[:], start, effEnd, c, c, false, lm, false)
		st.lossDuration = min(10000, lossDuration+1<<uint(lm))
		return
	}
	// The last pitch period again.
	var scratch [decodeBufferSize + maxPeriod]float32
	fade := float32(1)
	pitchIndex := st.lastPitchIndex
	if lossDuration == 0 {
		pitchIndex = st.plcPitchSearch(scratch[:])
		st.lastPitchIndex = pitchIndex
	} else {
		fade = 0.8
	}
	// A period beyond what the memory holds, which a search over silence
	// can give, is cut to it.
	pitchIndex = max(min(pitchIndex, maxPeriod), 1)
	excLength := min(2*pitchIndex, maxPeriod)
	for ch := 0; ch < c; ch++ {
		var excBuf [maxPeriod + lpcOrder]float32
		var firTmp [maxPeriod]float32
		exc := excBuf[lpcOrder:]
		buf := st.mem[ch][:]
		lpc := st.lpc[ch][:]
		copy(excBuf[:], buf[decodeBufferSize-maxPeriod-lpcOrder:decodeBufferSize])
		if lossDuration == 0 {
			var ac [lpcOrder + 1]float32
			celtAutocorr(exc, ac[:], true, lpcOrder, maxPeriod, scratch[:])
			// A little noise and a lag window keep the filter stable.
			ac[0] *= 1.0001
			for i := 1; i <= lpcOrder; i++ {
				ac[i] -= ac[i] * (0.008 * 0.008) * float32(i) * float32(i)
			}
			celtLPC(lpc, ac[:], lpcOrder)
		}
		// The excitation: the last two periods with the spectrum's shape
		// taken out.
		base := lpcOrder + maxPeriod - excLength
		for i := 0; i < excLength; i++ {
			sum := excBuf[base+i]
			for k := lpcOrder; k >= 1; k-- {
				sum += lpc[k-1] * excBuf[base+i-k]
			}
			firTmp[i] = sum
		}
		copy(excBuf[base:], firTmp[:excLength])
		// How fast the signal was dying away.
		e1, e2 := float32(1), float32(1)
		decayLength := excLength >> 1
		for i := 0; i < decayLength; i++ {
			e := exc[maxPeriod-decayLength+i]
			e1 += e * e
			e = exc[maxPeriod-2*decayLength+i]
			e2 += e * e
		}
		e1 = min(e1, e2)
		decay := float32(math.Sqrt(float64(e1 / e2)))
		copy(buf, buf[n:decodeBufferSize])
		extrapolationOffset := maxPeriod - pitchIndex
		extrapolationLen := n + celtOverlap
		attenuation := fade * decay
		var s1 float32
		out := buf[decodeBufferSize-n:]
		for i, j := 0, 0; i < extrapolationLen; i, j = i+1, j+1 {
			if j >= pitchIndex {
				j -= pitchIndex
				attenuation *= decay
			}
			out[i] = attenuation * exc[extrapolationOffset+j]
			tmp := buf[decodeBufferSize-maxPeriod-n+extrapolationOffset+j]
			s1 += tmp * tmp
		}
		// Put the spectrum's shape back, going on from the output before.
		for i := 0; i < extrapolationLen; i++ {
			sum := out[i]
			for k := lpcOrder; k >= 1; k-- {
				sum -= lpc[k-1] * buf[decodeBufferSize-n+i-k]
			}
			out[i] = sum
		}
		// The concealed frame must not be louder than what it repeats.
		var s2 float32
		for i := 0; i < extrapolationLen; i++ {
			s2 += out[i] * out[i]
		}
		if !(s1 > 0.2*s2) {
			clear(out[:extrapolationLen])
		} else if s1 < s2 {
			ratio := float32(math.Sqrt(float64((s1 + 1) / (s2 + 1))))
			for i := 0; i < celtOverlap; i++ {
				out[i] *= 1 - celtWindow[i]*(1-ratio)
			}
			for i := celtOverlap; i < extrapolationLen; i++ {
				out[i] *= ratio
			}
		}
		// The next frame's pitch filter will run over the overlap: undo it
		// there beforehand, and fold the overlap as the transform leaves it.
		var etmp [celtOverlap]float32
		combFilter(etmp[:], buf, decodeBufferSize, st.postfilterPeriod, st.postfilterPeriod, celtOverlap,
			-st.postfilterGain, -st.postfilterGain, st.postfilterTapset, st.postfilterTapset, 0)
		for i := 0; i < celtOverlap/2; i++ {
			buf[decodeBufferSize+i] = celtWindow[i]*etmp[celtOverlap-1-i] + celtWindow[celtOverlap-i-1]*etmp[i]
		}
	}
	st.lossDuration = min(10000, lossDuration+1<<uint(lm))
}
