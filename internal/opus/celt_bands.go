package opus

import (
	"math"
	"math/bits"
)

// The shapes of the bands of a CELT frame (RFC 6716 §4.3.4): each band is a
// vector of unit length, split in two again and again while it has more
// bits than one pulse codebook can use, with an angle saying how the energy
// divides between the halves. A band that gets no pulses is filled from the
// bands below it, or with noise.

// celtExp2 is two to the power x, as the reference computes it.
func celtExp2(x float32) float32 {
	return float32(math.Exp(0.6931471805599453094 * float64(x)))
}

func celtLCGRand(seed uint32) uint32 { return 1664525*seed + 1013904223 }

func fracMul16(a, b int32) int32 {
	return (16384 + int32(int16(a))*int32(int16(b))) >> 15
}

// bitexactCos is the cosine of an angle of x/16384 quarter turns, scaled to
// 32768, in the integer arithmetic every decoder must share.
func bitexactCos(x int32) int32 {
	x2 := int32(int16((4096 + x*x) >> 13))
	x2 = int32(int16((32767 - x2) + fracMul16(x2, -7651+fracMul16(x2, 8277+fracMul16(-626, x2)))))
	return int32(int16(1 + x2))
}

func bitexactLog2tan(isin, icos int32) int32 {
	lc, ls := bits.Len32(uint32(icos)), bits.Len32(uint32(isin))
	icos <<= uint(15 - lc)
	isin <<= uint(15 - ls)
	return int32(ls-lc)*(1<<11) +
		fracMul16(isin, fracMul16(isin, -2597)+7932) -
		fracMul16(icos, fracMul16(icos, -2597)+7932)
}

func isqrt32(val uint32) uint32 {
	var g uint32
	bshift := (bits.Len32(val) - 1) >> 1
	b := uint32(1) << uint(bshift)
	for ; bshift >= 0; bshift-- {
		t := (g<<1 + b) << uint(bshift)
		if t <= val {
			g += b
			val -= t
		}
		b >>= 1
	}
	return g
}

// denormaliseBands gives the bands from start to end their energies: x holds
// the shapes, bandLogE the energies as logarithms to base 2, and freq
// receives the spectrum of the n samples of a frame.
func denormaliseBands(x, freq, bandLogE []float32, start, end, m, n int, silence bool) {
	bound := m * int(eBands[end])
	if silence {
		bound, start, end = 0, 0, 0
	}
	clear(freq[:m*int(eBands[start])])
	for i := start; i < end; i++ {
		g := celtExp2(min(32, bandLogE[i]+eMeans[i]))
		for j := m * int(eBands[i]); j < m*int(eBands[i+1]); j++ {
			freq[j] = x[j] * g
		}
	}
	clear(freq[bound:n])
}

// antiCollapse puts noise into the short blocks of a band that got no
// pulses though the band has energy (RFC 6716 §4.3.5), which a transient
// frame at a low rate would otherwise leave as a hole in time.
func antiCollapse(x []float32, collapseMasks []uint8, lm, c, size, start, end int, logE, prev1logE, prev2logE []float32, pulses []int, seed uint32) {
	for i := start; i < end; i++ {
		n0 := int(eBands[i+1] - eBands[i])
		depth := (1 + pulses[i]) / n0 >> uint(lm)
		thresh := 0.5 * celtExp2(-0.125*float32(depth))
		sqrt1 := 1 / float32(math.Sqrt(float64(n0<<uint(lm))))
		for ch := 0; ch < c; ch++ {
			prev1, prev2 := prev1logE[ch*nbEBands+i], prev2logE[ch*nbEBands+i]
			if c == 1 {
				prev1 = max(prev1, prev1logE[nbEBands+i])
				prev2 = max(prev2, prev2logE[nbEBands+i])
			}
			ediff := max(0, logE[ch*nbEBands+i]-min(prev1, prev2))
			r := 2 * celtExp2(-ediff)
			if lm == 3 {
				r *= 1.41421356
			}
			r = min(thresh, r) * sqrt1
			xb := x[ch*size+int(eBands[i])<<uint(lm):]
			renorm := false
			for k := 0; k < 1<<uint(lm); k++ {
				if collapseMasks[i*c+ch]&(1<<uint(k)) != 0 {
					continue
				}
				for j := 0; j < n0; j++ {
					seed = celtLCGRand(seed)
					if seed&0x8000 != 0 {
						xb[j<<uint(lm)+k] = r
					} else {
						xb[j<<uint(lm)+k] = -r
					}
				}
				renorm = true
			}
			if renorm {
				renormalise(xb, n0<<uint(lm), 1)
			}
		}
	}
}

// stereoMerge turns the mid and side of a band, x and y, into its left and
// right.
func stereoMerge(x, y []float32, mid float32, n int) {
	var xp, side float32
	for j := 0; j < n; j++ {
		xp += y[j] * x[j]
		side += y[j] * y[j]
	}
	xp *= mid
	el := mid*mid + side - 2*xp
	er := mid*mid + side + 2*xp
	if er < 6e-4 || el < 6e-4 {
		copy(y[:n], x[:n])
		return
	}
	lgain := 1 / float32(math.Sqrt(float64(el)))
	rgain := 1 / float32(math.Sqrt(float64(er)))
	for j := 0; j < n; j++ {
		l, r := mid*x[j], y[j]
		x[j] = lgain * (l - r)
		y[j] = rgain * (l + r)
	}
}

// deinterleaveHadamard puts the samples of each of stride short blocks,
// which lie one after another in turn, together, and interleaveHadamard puts
// them back; with hadamard the blocks are in the order of the transform that
// made them.
func deinterleaveHadamard(x []float32, n0, stride int, hadamard bool) {
	var tmp [maxBandSamples]float32
	n := n0 * stride
	if hadamard {
		ordery := orderyTable[stride-2:]
		for i := 0; i < stride; i++ {
			for j := 0; j < n0; j++ {
				tmp[ordery[i]*n0+j] = x[j*stride+i]
			}
		}
	} else {
		for i := 0; i < stride; i++ {
			for j := 0; j < n0; j++ {
				tmp[i*n0+j] = x[j*stride+i]
			}
		}
	}
	copy(x[:n], tmp[:n])
}

func interleaveHadamard(x []float32, n0, stride int, hadamard bool) {
	var tmp [maxBandSamples]float32
	n := n0 * stride
	if hadamard {
		ordery := orderyTable[stride-2:]
		for i := 0; i < stride; i++ {
			for j := 0; j < n0; j++ {
				tmp[j*stride+i] = x[ordery[i]*n0+j]
			}
		}
	} else {
		for i := 0; i < stride; i++ {
			for j := 0; j < n0; j++ {
				tmp[j*stride+i] = x[i*n0+j]
			}
		}
	}
	copy(x[:n], tmp[:n])
}

// haar1 takes the sum and the difference of each pair of neighbouring
// blocks: one step of trading resolution in time for resolution in
// frequency, or back.
func haar1(x []float32, n0, stride int) {
	n0 >>= 1
	for i := 0; i < stride; i++ {
		for j := 0; j < n0; j++ {
			tmp1 := 0.70710678 * x[stride*2*j+i]
			tmp2 := 0.70710678 * x[stride*(2*j+1)+i]
			x[stride*2*j+i] = tmp1 + tmp2
			x[stride*(2*j+1)+i] = tmp1 - tmp2
		}
	}
}

// computeQn returns how many steps the angle of a split has, from the bits
// the band has.
func computeQn(n, b, offset, pulseCap int, stereo bool) int {
	exp2Table8 := [8]int{16384, 17866, 19483, 21247, 23170, 25267, 27554, 30048}
	n2 := 2*n - 1
	if stereo && n == 2 {
		n2--
	}
	qb := (b + n2*offset) / n2
	qb = min(b-pulseCap-4<<bitRes, qb)
	qb = min(8<<bitRes, qb)
	if qb < 1<<bitRes>>1 {
		return 1
	}
	qn := exp2Table8[qb&7] >> uint(14-qb>>bitRes)
	return (qn + 1) >> 1 << 1
}

// bandCtx is what the decoding of one band carries through its splits.
type bandCtx struct {
	i             int // the band
	intensity     int
	spread        int
	tfChange      int
	dec           *rangeDecoder
	remainingBits int
	seed          uint32
	disableInv    bool // the decoder gives out one channel: no channel is inverted
}

// split is how a band, or the two channels of one, divide.
type split struct {
	inv    bool // the second channel is the first, inverted
	imid   int32
	iside  int32
	delta  int
	itheta int
	qalloc int
}

// computeTheta reads the angle between the two halves of a band of 2n
// samples, or between the mid and side of a stereo band of n, and takes its
// cost off b.
func (ctx *bandCtx) computeTheta(n int, b *int, blocks, blocks0, lm int, stereo bool, fill *int) (s split) {
	i, dec := ctx.i, ctx.dec
	pulseCap := int(celtLogN[i]) + lm*(1<<bitRes)
	offset := pulseCap>>1 - qthetaOffset
	if stereo && n == 2 {
		offset = pulseCap>>1 - qthetaOffset2
	}
	qn := computeQn(n, *b, offset, pulseCap, stereo)
	if stereo && i >= ctx.intensity {
		qn = 1
	}
	tell := dec.tellFrac()
	itheta := 0
	switch {
	case qn != 1:
		switch {
		case stereo && n > 2:
			// A step in the middle is three times as likely as the others.
			const p0 = 3
			x0 := qn / 2
			ft := uint32(p0*(x0+1) + x0)
			fs := int(dec.decode(ft))
			x := x0 + 1 + (fs - (x0+1)*p0)
			if fs < (x0+1)*p0 {
				x = fs / p0
			}
			if x <= x0 {
				dec.update(uint32(p0*x), uint32(p0*(x+1)), ft)
			} else {
				dec.update(uint32((x-1-x0)+(x0+1)*p0), uint32((x-x0)+(x0+1)*p0), ft)
			}
			itheta = x
		case blocks0 > 1 || stereo:
			itheta = int(dec.uint(uint32(qn + 1)))
		default:
			// A triangle: the middle steps are the likeliest.
			ft := (qn>>1 + 1) * (qn>>1 + 1)
			fm := int(dec.decode(uint32(ft)))
			var fs, fl int
			if fm < (qn>>1)*(qn>>1+1)>>1 {
				itheta = int(isqrt32(8*uint32(fm)+1)-1) >> 1
				fs = itheta + 1
				fl = itheta * (itheta + 1) >> 1
			} else {
				itheta = (2*(qn+1) - int(isqrt32(8*uint32(ft-fm-1)+1))) >> 1
				fs = qn + 1 - itheta
				fl = ft - (qn+1-itheta)*(qn+2-itheta)>>1
			}
			dec.update(uint32(fl), uint32(fl+fs), uint32(ft))
		}
		itheta = itheta * 16384 / qn
	case stereo:
		if *b > 2<<bitRes && ctx.remainingBits > 2<<bitRes {
			s.inv = dec.bitLogp(2) != 0
		}
		if ctx.disableInv {
			s.inv = false
		}
	}
	s.qalloc = dec.tellFrac() - tell
	*b -= s.qalloc
	switch itheta {
	case 0:
		s.imid, s.iside = 32767, 0
		*fill &= 1<<uint(blocks) - 1
		s.delta = -16384
	case 16384:
		s.imid, s.iside = 0, 32767
		*fill &= (1<<uint(blocks) - 1) << uint(blocks)
		s.delta = 16384
	default:
		s.imid = bitexactCos(int32(itheta))
		s.iside = bitexactCos(int32(16384 - itheta))
		s.delta = int(fracMul16(int32(n-1)<<7, bitexactLog2tan(s.iside, s.imid)))
	}
	s.itheta = itheta
	return s
}

// quantBandN1 decodes a band of one sample: its sign, for each channel.
func (ctx *bandCtx) quantBandN1(x, y, lowbandOut []float32) uint32 {
	for _, v := range [2][]float32{x, y} {
		if v == nil {
			break
		}
		v[0] = 1
		if ctx.remainingBits >= 1<<bitRes {
			if ctx.dec.bits(1) != 0 {
				v[0] = -1
			}
			ctx.remainingBits -= 1 << bitRes
		}
	}
	if lowbandOut != nil {
		lowbandOut[0] = x[0]
	}
	return 1
}

// quantPartition decodes the n samples of x with b eighths of a bit,
// splitting them in two while that is worth it. lowband is what to fold
// into the part if it gets no pulses (nil: noise), fill the blocks of
// lowband that hold anything; the result is the blocks of x that do.
func (ctx *bandCtx) quantPartition(x []float32, n, b, blocks int, lowband []float32, lm int, gain float32, fill int) uint32 {
	i := ctx.i
	cache := pulseCache(i, lm)
	if lm != -1 && b > int(cache[cache[0]])+12 && n > 2 {
		n >>= 1
		y := x[n:]
		lm--
		blocks0 := blocks
		if blocks == 1 {
			fill = fill&1 | fill<<1
		}
		blocks = (blocks + 1) >> 1
		s := ctx.computeTheta(n, &b, blocks, blocks0, lm, false, &fill)
		mid, side := (1.0/32768)*float32(s.imid), (1.0/32768)*float32(s.iside)
		delta := s.delta
		// Give more bits to the half that holds the transient.
		if blocks0 > 1 && s.itheta&0x3fff != 0 {
			if s.itheta > 8192 {
				delta -= delta >> uint(4-lm)
			} else {
				delta = min(0, delta+n<<bitRes>>uint(5-lm))
			}
		}
		mbits := max(0, min(b, (b-delta)/2))
		sbits := b - mbits
		ctx.remainingBits -= s.qalloc
		var lowband2 []float32
		if lowband != nil {
			lowband2 = lowband[n:]
		}
		rebalance := ctx.remainingBits
		var cm uint32
		if mbits >= sbits {
			cm = ctx.quantPartition(x, n, mbits, blocks, lowband, lm, gain*mid, fill)
			rebalance = mbits - (rebalance - ctx.remainingBits)
			if rebalance > 3<<bitRes && s.itheta != 0 {
				sbits += rebalance - 3<<bitRes
			}
			cm |= ctx.quantPartition(y, n, sbits, blocks, lowband2, lm, gain*side, fill>>uint(blocks)) << uint(blocks0>>1)
		} else {
			cm = ctx.quantPartition(y, n, sbits, blocks, lowband2, lm, gain*side, fill>>uint(blocks)) << uint(blocks0>>1)
			rebalance = sbits - (rebalance - ctx.remainingBits)
			if rebalance > 3<<bitRes && s.itheta != 16384 {
				mbits += rebalance - 3<<bitRes
			}
			cm |= ctx.quantPartition(x, n, mbits, blocks, lowband, lm, gain*mid, fill)
		}
		return cm
	}
	q := bits2pulses(i, lm, b)
	currBits := pulses2bits(i, lm, q)
	ctx.remainingBits -= currBits
	// The allocation can promise more than the frame has left.
	for ctx.remainingBits < 0 && q > 0 {
		ctx.remainingBits += currBits
		q--
		currBits = pulses2bits(i, lm, q)
		ctx.remainingBits -= currBits
	}
	if q != 0 {
		return algUnquant(x, n, getPulses(q), ctx.spread, blocks, ctx.dec, gain)
	}
	// No pulses: fold the spectrum below into the band, or make noise.
	cmMask := uint32(1)<<uint(blocks) - 1
	fill &= int(cmMask)
	if fill == 0 {
		clear(x[:n])
		return 0
	}
	var cm uint32
	if lowband == nil {
		for j := 0; j < n; j++ {
			ctx.seed = celtLCGRand(ctx.seed)
			x[j] = float32(int32(ctx.seed) >> 20)
		}
		cm = cmMask
	} else {
		for j := 0; j < n; j++ {
			ctx.seed = celtLCGRand(ctx.seed)
			// A little noise, so that the fold of a fold does not die away.
			tmp := float32(1.0 / 256)
			if ctx.seed&0x8000 == 0 {
				tmp = -tmp
			}
			x[j] = lowband[j] + tmp
		}
		cm = uint32(fill)
	}
	renormalise(x, n, gain)
	return cm
}

var (
	bitInterleaveTable   = [16]uint8{0, 1, 1, 1, 2, 3, 3, 3, 2, 3, 3, 3, 2, 3, 3, 3}
	bitDeinterleaveTable = [16]uint8{0x00, 0x03, 0x0C, 0x0F, 0x30, 0x33, 0x3C, 0x3F, 0xC0, 0xC3, 0xCC, 0xCF, 0xF0, 0xF3, 0xFC, 0xFF}
)

// quantBand decodes one channel of a band of n samples in blocks short
// blocks: it changes the band's resolution in time as the frame asks
// (tfChange), decodes it, and changes it back. lowbandOut, if not nil,
// receives the band for later bands to fold; lowbandScratch is room to
// change the resolution of lowband in.
func (ctx *bandCtx) quantBand(x []float32, n, b, blocks int, lowband []float32, lm int, lowbandOut []float32, gain float32, lowbandScratch []float32, fill int) uint32 {
	n0, nB, blocks0 := n, n/blocks, blocks
	timeDivide, recombine := 0, 0
	longBlocks := blocks0 == 1
	tfChange := ctx.tfChange
	if n == 1 {
		return ctx.quantBandN1(x, nil, lowbandOut)
	}
	if tfChange > 0 {
		recombine = tfChange
	}
	// The band below is changed in a copy: later bands fold it too.
	if lowbandScratch != nil && lowband != nil && (recombine != 0 || (nB&1 == 0 && tfChange < 0) || blocks0 > 1) {
		copy(lowbandScratch[:n], lowband[:n])
		lowband = lowbandScratch
	}
	for k := 0; k < recombine; k++ {
		if lowband != nil {
			haar1(lowband, n>>uint(k), 1<<uint(k))
		}
		fill = int(bitInterleaveTable[fill&0xF]) | int(bitInterleaveTable[fill>>4])<<2
	}
	blocks >>= uint(recombine)
	nB <<= uint(recombine)
	for nB&1 == 0 && tfChange < 0 {
		if lowband != nil {
			haar1(lowband, nB, blocks)
		}
		fill |= fill << uint(blocks)
		blocks <<= 1
		nB >>= 1
		timeDivide++
		tfChange++
	}
	blocks0 = blocks
	nB0 := nB
	if blocks0 > 1 && lowband != nil {
		deinterleaveHadamard(lowband, nB>>uint(recombine), blocks0<<uint(recombine), longBlocks)
	}
	cm := ctx.quantPartition(x, n, b, blocks, lowband, lm, gain, fill)
	if blocks0 > 1 {
		interleaveHadamard(x, nB>>uint(recombine), blocks0<<uint(recombine), longBlocks)
	}
	nB, blocks = nB0, blocks0
	for k := 0; k < timeDivide; k++ {
		blocks >>= 1
		nB <<= 1
		cm |= cm >> uint(blocks)
		haar1(x, nB, blocks)
	}
	for k := 0; k < recombine; k++ {
		cm = uint32(bitDeinterleaveTable[cm&0xF])
		haar1(x, n0>>uint(k), 1<<uint(k))
	}
	blocks <<= uint(recombine)
	if lowbandOut != nil {
		scale := float32(math.Sqrt(float64(n0)))
		for j := 0; j < n0; j++ {
			lowbandOut[j] = scale * x[j]
		}
	}
	return cm & (1<<uint(blocks) - 1)
}

// quantBandStereo decodes the two channels of a band together: an angle
// says how the energy divides between their mid and their side.
func (ctx *bandCtx) quantBandStereo(x, y []float32, n, b, blocks int, lowband []float32, lm int, lowbandOut, lowbandScratch []float32, fill int) uint32 {
	if n == 1 {
		return ctx.quantBandN1(x, y, lowbandOut)
	}
	origFill := fill
	s := ctx.computeTheta(n, &b, blocks, blocks, lm, true, &fill)
	mid, side := (1.0/32768)*float32(s.imid), (1.0/32768)*float32(s.iside)
	var cm uint32
	if n == 2 {
		// Two samples: the side is the mid turned a quarter, and only its
		// sign is in the stream.
		mbits, sbits := b, 0
		if s.itheta != 0 && s.itheta != 16384 {
			sbits = 1 << bitRes
		}
		mbits -= sbits
		ctx.remainingBits -= s.qalloc + sbits
		x2, y2 := x, y
		if s.itheta > 8192 {
			x2, y2 = y, x
		}
		sign := float32(1)
		if sbits != 0 && ctx.dec.bits(1) != 0 {
			sign = -1
		}
		cm = ctx.quantBand(x2, n, mbits, blocks, lowband, lm, lowbandOut, 1, lowbandScratch, origFill)
		y2[0] = -sign * x2[1]
		y2[1] = sign * x2[0]
		x[0], x[1] = mid*x[0], mid*x[1]
		y[0], y[1] = side*y[0], side*y[1]
		x[0], y[0] = x[0]-y[0], x[0]+y[0]
		x[1], y[1] = x[1]-y[1], x[1]+y[1]
	} else {
		mbits := max(0, min(b, (b-s.delta)/2))
		sbits := b - mbits
		ctx.remainingBits -= s.qalloc
		rebalance := ctx.remainingBits
		if mbits >= sbits {
			cm = ctx.quantBand(x, n, mbits, blocks, lowband, lm, lowbandOut, 1, lowbandScratch, fill)
			rebalance = mbits - (rebalance - ctx.remainingBits)
			if rebalance > 3<<bitRes && s.itheta != 0 {
				sbits += rebalance - 3<<bitRes
			}
			cm |= ctx.quantBand(y, n, sbits, blocks, nil, lm, nil, side, nil, fill>>uint(blocks))
		} else {
			cm = ctx.quantBand(y, n, sbits, blocks, nil, lm, nil, side, nil, fill>>uint(blocks))
			rebalance = sbits - (rebalance - ctx.remainingBits)
			if rebalance > 3<<bitRes && s.itheta != 16384 {
				mbits += rebalance - 3<<bitRes
			}
			cm |= ctx.quantBand(x, n, mbits, blocks, lowband, lm, lowbandOut, 1, lowbandScratch, fill)
		}
		stereoMerge(x, y, mid, n)
	}
	if s.inv {
		for j := 0; j < n; j++ {
			y[j] = -y[j]
		}
	}
	return cm
}

// quantAllBands decodes the shapes of the bands from start to end into x,
// and into y for the second channel of a stereo frame (nil otherwise).
// collapseMasks receives, for each band and channel, the short blocks that
// hold something; norm is working memory for the folding.
func quantAllBands(start, end int, x, y []float32, collapseMasks []uint8, pulses []int, shortBlocks bool, spread int,
	dualStereo bool, intensity int, tfRes []int, totalBits, balance int, dec *rangeDecoder, lm, codedBands int, seed *uint32, norm []float32, disableInv bool) {
	m := 1 << uint(lm)
	blocks := 1
	if shortBlocks {
		blocks = m
	}
	c := 1
	if y != nil {
		c = 2
	}
	band := func(i int) int { return m * int(eBands[i]) }
	normOffset := band(start)
	normLen := band(nbEBands-1) - normOffset
	norm, norm2 := norm[:normLen], norm[normLen:2*normLen]
	// The room of the last band serves to work in until that band is
	// decoded.
	lowbandScratch := x[band(nbEBands-1):]
	lowbandOffset := 0
	updateLowband := true
	ctx := bandCtx{intensity: intensity, spread: spread, dec: dec, seed: *seed, disableInv: disableInv}
	for i := start; i < end; i++ {
		ctx.i = i
		last := i == end-1
		xb := x[band(i):]
		var yb []float32
		if y != nil {
			yb = y[band(i):]
		}
		n := band(i+1) - band(i)
		tell := dec.tellFrac()
		if i != start {
			balance -= tell
		}
		remainingBits := totalBits - tell - 1
		ctx.remainingBits = remainingBits
		b := 0
		if i <= codedBands-1 {
			currBalance := balance / min(3, codedBands-i)
			b = max(0, min(16383, min(remainingBits+1, pulses[i]+currBalance)))
		}
		if (band(i)-n >= band(start) || i == start+1) && (updateLowband || lowbandOffset == 0) {
			lowbandOffset = i
		}
		if i == start+1 {
			// In a hybrid frame the first band is narrower than the second:
			// its end is repeated to make enough to fold.
			n1, n2 := band(start+1)-band(start), band(start+2)-band(start+1)
			if n2 > n1 && 2*n1 >= n2 {
				copy(norm[n1:n2], norm[2*n1-n2:n1])
				if dualStereo {
					copy(norm2[n1:n2], norm2[2*n1-n2:n1])
				}
			}
		}
		tfChange := tfRes[i]
		ctx.tfChange = tfChange
		if last {
			lowbandScratch = nil
		}
		// What to fold comes from the band a band's width below, and the
		// masks of the bands it covers say which of its blocks hold anything.
		effectiveLowband := -1
		var xcm, ycm uint32
		if lowbandOffset != 0 && (spread != spreadAggressive || blocks > 1 || tfChange < 0) {
			effectiveLowband = max(0, band(lowbandOffset)-normOffset-n)
			foldStart := lowbandOffset
			for {
				foldStart--
				if band(foldStart) <= effectiveLowband+normOffset {
					break
				}
			}
			foldEnd := lowbandOffset - 1
			for {
				foldEnd++
				if !(foldEnd < i && band(foldEnd) < effectiveLowband+normOffset+n) {
					break
				}
			}
			for foldI := foldStart; ; {
				xcm |= uint32(collapseMasks[foldI*c])
				ycm |= uint32(collapseMasks[foldI*c+c-1])
				foldI++
				if foldI >= foldEnd {
					break
				}
			}
		} else {
			xcm = 1<<uint(blocks) - 1
			ycm = xcm
		}
		if dualStereo && i == intensity {
			// From here the channels are coded together: fold their mean.
			dualStereo = false
			for j := 0; j < band(i)-normOffset; j++ {
				norm[j] = 0.5 * (norm[j] + norm2[j])
			}
		}
		var lowband, lowband2, lowbandOut, lowbandOut2 []float32
		if effectiveLowband != -1 {
			lowband, lowband2 = norm[effectiveLowband:], norm2[effectiveLowband:]
		}
		if !last {
			lowbandOut, lowbandOut2 = norm[band(i)-normOffset:], norm2[band(i)-normOffset:]
		}
		switch {
		case dualStereo:
			xcm = ctx.quantBand(xb, n, b/2, blocks, lowband, lm, lowbandOut, 1, lowbandScratch, int(xcm))
			ycm = ctx.quantBand(yb, n, b/2, blocks, lowband2, lm, lowbandOut2, 1, lowbandScratch, int(ycm))
		case yb != nil:
			xcm = ctx.quantBandStereo(xb, yb, n, b, blocks, lowband, lm, lowbandOut, lowbandScratch, int(xcm|ycm))
			ycm = xcm
		default:
			xcm = ctx.quantBand(xb, n, b, blocks, lowband, lm, lowbandOut, 1, lowbandScratch, int(xcm|ycm))
			ycm = xcm
		}
		collapseMasks[i*c] = uint8(xcm)
		collapseMasks[i*c+c-1] = uint8(ycm)
		balance += pulses[i] + tell
		updateLowband = b > n<<bitRes
	}
	*seed = ctx.seed
}
