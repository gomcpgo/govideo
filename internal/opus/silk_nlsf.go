package opus

// The short-term filter of a SILK frame is sent as normalised line spectral
// frequencies (RFC 6716 §4.2.7.5): a vector from a codebook, a residual for
// each coefficient, a step that keeps them apart, and the conversion to
// prediction coefficients.

// nlsfDecode turns the indices of a frame into its line spectral
// frequencies, 32768 standing for half the sample rate.
func nlsfDecode(nlsfQ15 []int16, indices []int8, cb *nlsfCodebook) {
	var predQ8 [silkMaxLPCOrder]uint8
	var ecIx [silkMaxLPCOrder]int16
	var resQ10 [silkMaxLPCOrder]int16
	nlsfUnpack(ecIx[:], predQ8[:], cb, int(indices[0]))
	// The residuals, each predicted from the one above it.
	var outQ10 int32
	for i := cb.order - 1; i >= 0; i-- {
		predQ10 := smulbb(outQ10, int32(predQ8[i])) >> 8
		outQ10 = int32(indices[i+1]) << 10
		if outQ10 > 0 {
			outQ10 -= 102
		} else if outQ10 < 0 {
			outQ10 += 102
		}
		outQ10 = smlawb(predQ10, outQ10, cb.quantStepSizeQ16)
		resQ10[i] = int16(outQ10)
	}
	element := cb.cb1NLSFQ8[int(indices[0])*cb.order:]
	wghtQ9 := cb.cb1WghtQ9[int(indices[0])*cb.order:]
	for i := 0; i < cb.order; i++ {
		tmp := int32(resQ10[i])<<14/int32(wghtQ9[i]) + int32(element[i])<<7
		nlsfQ15[i] = int16(min(max(tmp, 0), 32767))
	}
	nlsfStabilize(nlsfQ15, cb.deltaMinQ15, cb.order)
}

// nlsfStabilize moves the frequencies apart until each is at least its
// smallest distance from its neighbours and from the ends.
func nlsfStabilize(nlsfQ15 []int16, deltaMinQ15 []int16, l int) {
	for loops := 0; loops < 20; loops++ {
		// Find the smallest distance, less what it must be.
		minDiff := int32(nlsfQ15[0]) - int32(deltaMinQ15[0])
		at := 0
		for i := 1; i <= l-1; i++ {
			if diff := int32(nlsfQ15[i]) - (int32(nlsfQ15[i-1]) + int32(deltaMinQ15[i])); diff < minDiff {
				minDiff, at = diff, i
			}
		}
		if diff := 1<<15 - (int32(nlsfQ15[l-1]) + int32(deltaMinQ15[l])); diff < minDiff {
			minDiff, at = diff, l
		}
		if minDiff >= 0 {
			return
		}
		switch at {
		case 0:
			nlsfQ15[0] = deltaMinQ15[0]
		case l:
			nlsfQ15[l-1] = int16(1<<15 - int32(deltaMinQ15[l]))
		default:
			// Move the two apart around their middle, kept where the others
			// leave room.
			var minCenter int32
			for k := 0; k < at; k++ {
				minCenter += int32(deltaMinQ15[k])
			}
			minCenter += int32(deltaMinQ15[at]) >> 1
			maxCenter := int32(1 << 15)
			for k := l; k > at; k-- {
				maxCenter -= int32(deltaMinQ15[k])
			}
			maxCenter -= int32(deltaMinQ15[at]) >> 1
			center := int16(limit(rshiftRound(int32(nlsfQ15[at-1])+int32(nlsfQ15[at]), 1), minCenter, maxCenter))
			nlsfQ15[at-1] = center - deltaMinQ15[at]>>1
			nlsfQ15[at] = nlsfQ15[at-1] + deltaMinQ15[at]
		}
	}
	// That did not settle: sort them and push them into place from both
	// ends.
	for i := 1; i < l; i++ {
		value := nlsfQ15[i]
		j := i - 1
		for ; j >= 0 && value < nlsfQ15[j]; j-- {
			nlsfQ15[j+1] = nlsfQ15[j]
		}
		nlsfQ15[j+1] = value
	}
	nlsfQ15[0] = max(nlsfQ15[0], deltaMinQ15[0])
	for i := 1; i < l; i++ {
		nlsfQ15[i] = max(nlsfQ15[i], int16(sat16(int32(nlsfQ15[i-1])+int32(deltaMinQ15[i]))))
	}
	nlsfQ15[l-1] = int16(min(int32(nlsfQ15[l-1]), 1<<15-int32(deltaMinQ15[l])))
	for i := l - 2; i >= 0; i-- {
		nlsfQ15[i] = int16(min(int32(nlsfQ15[i]), int32(nlsfQ15[i+1])-int32(deltaMinQ15[i+1])))
	}
}

// nlsf2aFindPoly multiplies out the polynomial whose roots are the cosines
// cLSF[0], cLSF[2], ... .
func nlsf2aFindPoly(out []int32, cLSF []int32, dd int) {
	out[0] = 1 << 16
	out[1] = -cLSF[0]
	for k := 1; k < dd; k++ {
		ftmp := cLSF[2*k]
		out[k+1] = out[k-1]<<1 - int32(rshiftRound64(int64(ftmp)*int64(out[k]), 16))
		for n := k; n > 1; n-- {
			out[n] += out[n-2] - int32(rshiftRound64(int64(ftmp)*int64(out[n-1]), 16))
		}
		out[1] -= ftmp
	}
}

var (
	// The order the cosines are taken in, which keeps the polynomials'
	// numbers small.
	nlsfOrdering16 = [16]uint8{0, 15, 8, 7, 4, 11, 12, 3, 2, 13, 10, 5, 6, 9, 14, 1}
	nlsfOrdering10 = [10]uint8{0, 9, 6, 3, 4, 5, 8, 1, 2, 7}
)

// nlsf2a turns d line spectral frequencies into the coefficients of the
// prediction filter, with 12 fractional bits, widening the filter until it
// is stable.
func nlsf2a(aQ12 []int16, nlsf []int16, d int) {
	const maxOrder = 24
	var cosLSF, a32 [maxOrder]int32
	var p, q [maxOrder/2 + 1]int32
	ordering := nlsfOrdering10[:]
	if d == 16 {
		ordering = nlsfOrdering16[:]
	}
	for k := 0; k < d; k++ {
		// The cosine, between two entries of the table.
		fInt := int32(nlsf[k]) >> 8
		fFrac := int32(nlsf[k]) - fInt<<8
		cosVal := int32(silkLSFCosTabFIXQ12[fInt])
		delta := int32(silkLSFCosTabFIXQ12[fInt+1]) - cosVal
		cosLSF[ordering[k]] = rshiftRound(cosVal<<8+delta*fFrac, 4)
	}
	dd := d >> 1
	nlsf2aFindPoly(p[:], cosLSF[:], dd)
	nlsf2aFindPoly(q[:], cosLSF[1:], dd)
	for k := 0; k < dd; k++ {
		ptmp := p[k+1] + p[k]
		qtmp := q[k+1] - q[k]
		a32[k] = -qtmp - ptmp
		a32[d-k-1] = qtmp - ptmp
	}
	lpcFit(aQ12, a32[:], 12, 17, d)
	for i := uint(0); lpcInversePredGain(aQ12, d) == 0 && i < 16; i++ {
		// Too sharp a filter: widen it, a little more each time.
		bwexpander32(a32[:], d, 65536-2<<i)
		for k := 0; k < d; k++ {
			aQ12[k] = int16(rshiftRound(a32[k], 17-12))
		}
	}
}

// lpcFit brings coefficients of qin fractional bits down to qout, in 16
// bits, widening the filter if one does not fit.
func lpcFit(aQOut []int16, aQIn []int32, qout, qin uint, d int) {
	i := 0
	for ; i < 10; i++ {
		var maxabs int32
		idx := 0
		for k := 0; k < d; k++ {
			if absval := abs32(aQIn[k]); absval > maxabs {
				maxabs, idx = absval, k
			}
		}
		maxabs = rshiftRound(maxabs, qin-qout)
		if maxabs <= 32767 {
			break
		}
		maxabs = min(maxabs, 163838)
		chirpQ16 := 65470 - (maxabs-32767)<<14/(maxabs*int32(idx+1)>>2)
		bwexpander32(aQIn, d, chirpQ16)
	}
	if i == 10 {
		for k := 0; k < d; k++ {
			aQOut[k] = int16(sat16(rshiftRound(aQIn[k], qin-qout)))
			aQIn[k] = int32(aQOut[k]) << (qin - qout)
		}
		return
	}
	for k := 0; k < d; k++ {
		aQOut[k] = int16(rshiftRound(aQIn[k], qin-qout))
	}
}

// lpcInversePredGain returns one over the gain of the prediction filter a,
// with 30 fractional bits, or 0 if the filter is not stable or its gain is
// above 10000.
func lpcInversePredGain(aQ12 []int16, order int) int32 {
	const (
		qa     = 24
		aLimit = 16773022 // 0.99975 with 24 fractional bits
		minInv = 107374   // 1/10000 with 30 fractional bits
	)
	var a [silkMaxLPCOrder]int32
	var dcResp int32
	for k := 0; k < order; k++ {
		dcResp += int32(aQ12[k])
		a[k] = int32(aQ12[k]) << (qa - 12)
	}
	if dcResp >= 4096 {
		return 0
	}
	invGainQ30 := int32(1 << 30)
	for k := order - 1; k > 0; k-- {
		if a[k] > aLimit || a[k] < -aLimit {
			return 0
		}
		// The reflection coefficient, and what it leaves of the gain.
		rcQ31 := -(a[k] << (31 - qa))
		rcMult1Q30 := 1<<30 - smmul(rcQ31, rcQ31)
		invGainQ30 = smmul(invGainQ30, rcMult1Q30) << 2
		if invGainQ30 < minInv {
			return 0
		}
		// Step the filter down an order.
		mult2Q := 32 - clz32(abs32(rcMult1Q30))
		rcMult2 := inverse32varQ(rcMult1Q30, mult2Q+30)
		for n := 0; n < (k+1)>>1; n++ {
			tmp1, tmp2 := a[n], a[k-n-1]
			t := rshiftRound64(int64(subSat32(tmp1, int32(rshiftRound64(int64(tmp2)*int64(rcQ31), 31))))*int64(rcMult2), uint(mult2Q))
			if t > maxInt32 || t < minInt32 {
				return 0
			}
			a[n] = int32(t)
			t = rshiftRound64(int64(subSat32(tmp2, int32(rshiftRound64(int64(tmp1)*int64(rcQ31), 31))))*int64(rcMult2), uint(mult2Q))
			if t > maxInt32 || t < minInt32 {
				return 0
			}
			a[k-n-1] = int32(t)
		}
	}
	if a[0] > aLimit || a[0] < -aLimit {
		return 0
	}
	rcQ31 := -(a[0] << (31 - qa))
	rcMult1Q30 := 1<<30 - smmul(rcQ31, rcQ31)
	invGainQ30 = smmul(invGainQ30, rcMult1Q30) << 2
	if invGainQ30 < minInv {
		return 0
	}
	return invGainQ30
}
