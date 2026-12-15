package opus

// The bit allocation of a CELT frame (RFC 6716 §4.3.3). Nothing of it is
// in the stream but a few adjustments: the decoder works out from the
// frame's size what the encoder gave each band, in eighths of a bit, by the
// same integer arithmetic.

const (
	nbEBands      = 21 // bands of the mode
	maxFineBits   = 8
	fineOffset    = 21
	qthetaOffset  = 4
	qthetaOffset2 = 16 // for a band of two samples
	allocSteps    = 6
	logMaxPseudo  = 6
)

// getPulses turns the number a band's cache counts pulses by into pulses.
func getPulses(i int) int {
	if i < 8 {
		return i
	}
	return (8 + i&7) << (uint(i>>3) - 1)
}

// pulseCache returns the cost in bits of each count of pulses in a band, for
// frames of size lm (-1 for half of the shortest); the first entry is how
// many counts there are.
func pulseCache(band, lm int) []uint8 {
	return cacheBits[cacheIndex[(lm+1)*nbEBands+band]:]
}

// bits2pulses returns the count of pulses (in the cache's numbering) whose
// cost comes nearest to bits.
func bits2pulses(band, lm, bits int) int {
	cache := pulseCache(band, lm)
	lo, hi := 0, int(cache[0])
	bits--
	for i := 0; i < logMaxPseudo; i++ {
		mid := (lo + hi + 1) >> 1
		if int(cache[mid]) >= bits {
			hi = mid
		} else {
			lo = mid
		}
	}
	below := -1
	if lo != 0 {
		below = int(cache[lo])
	}
	if bits-below <= int(cache[hi])-bits {
		return lo
	}
	return hi
}

func pulses2bits(band, lm, pulses int) int {
	if pulses == 0 {
		return 0
	}
	return int(pulseCache(band, lm)[pulses]) + 1
}

// allocation is what computeAllocation decides besides the bits of each
// band.
type allocation struct {
	codedBands int // bands from here on have no shape
	intensity  int // bands from here on are intensity stereo
	dualStereo bool
	balance    int // bits left over, for the first band to use
}

// interpBits2Pulses goes between the two allocation rows bits1 and
// bits1+bits2, to the point that uses the bits there are, reads which of
// the highest bands are skipped and the stereo parameters, and splits each
// band's bits between its shape (bits) and the fine part of its energy
// (ebits).
func interpBits2Pulses(start, end, skipStart int, bits1, bits2, thresh, capacity []int, total, skipRsv, intensityRsv, dualStereoRsv int,
	bits, ebits, finePriority []int, c, lm int, dec *rangeDecoder) (a allocation) {
	allocFloor := c << bitRes
	stereo := uint(0)
	if c > 1 {
		stereo = 1
	}
	logM := lm << bitRes
	lo, hi := 0, 1<<allocSteps
	for i := 0; i < allocSteps; i++ {
		mid := (lo + hi) >> 1
		psum, done := 0, false
		for j := end - 1; j >= start; j-- {
			tmp := bits1[j] + mid*bits2[j]>>allocSteps
			if tmp >= thresh[j] || done {
				done = true
				psum += min(tmp, capacity[j])
			} else if tmp >= allocFloor {
				psum += allocFloor
			}
		}
		if psum > total {
			hi = mid
		} else {
			lo = mid
		}
	}
	psum, done := 0, false
	for j := end - 1; j >= start; j-- {
		tmp := bits1[j] + lo*bits2[j]>>allocSteps
		if tmp < thresh[j] && !done {
			if tmp >= allocFloor {
				tmp = allocFloor
			} else {
				tmp = 0
			}
		} else {
			done = true
		}
		tmp = min(tmp, capacity[j])
		bits[j] = tmp
		psum += tmp
	}
	// Bands are skipped from the top: one that would get its share of what
	// is left has a bit saying whether it is kept.
	codedBands := end
	for ; ; codedBands-- {
		j := codedBands - 1
		if j <= skipStart {
			total += skipRsv
			break
		}
		left := total - psum
		width := int(eBands[codedBands] - eBands[start])
		percoeff := left / width
		left -= width * percoeff
		rem := max(left-int(eBands[j]-eBands[start]), 0)
		bandWidth := int(eBands[codedBands] - eBands[j])
		bandBits := bits[j] + percoeff*bandWidth + rem
		if bandBits >= max(thresh[j], allocFloor+1<<bitRes) {
			if dec.bitLogp(1) != 0 {
				break
			}
			psum += 1 << bitRes
			bandBits -= 1 << bitRes
		}
		psum -= bits[j] + intensityRsv
		if intensityRsv > 0 {
			intensityRsv = int(log2FracTable[j-start])
		}
		psum += intensityRsv
		if bandBits >= allocFloor {
			psum += allocFloor
			bits[j] = allocFloor
		} else {
			bits[j] = 0
		}
	}
	a.codedBands = codedBands
	if intensityRsv > 0 {
		a.intensity = start + int(dec.uint(uint32(codedBands+1-start)))
	}
	if a.intensity <= start {
		total += dualStereoRsv
		dualStereoRsv = 0
	}
	if dualStereoRsv > 0 {
		a.dualStereo = dec.bitLogp(1) != 0
	}
	// What is left goes to the bands by their width.
	left := total - psum
	width := int(eBands[codedBands] - eBands[start])
	percoeff := left / width
	left -= width * percoeff
	for j := start; j < codedBands; j++ {
		bits[j] += percoeff * int(eBands[j+1]-eBands[j])
	}
	for j := start; j < codedBands; j++ {
		tmp := min(left, int(eBands[j+1]-eBands[j]))
		bits[j] += tmp
		left -= tmp
	}
	balance := 0
	j := start
	for ; j < codedBands; j++ {
		n0 := int(eBands[j+1] - eBands[j])
		n := n0 << uint(lm)
		bit := bits[j] + balance
		var excess int
		if n > 1 {
			excess = max(bit-capacity[j], 0)
			bits[j] = bit - excess
			den := c * n
			if c == 2 && n > 2 && !a.dualStereo && j < a.intensity {
				den++
			}
			nClogN := den * (int(celtLogN[j]) + logM)
			offset := nClogN>>1 - den*fineOffset
			if n == 2 {
				offset += den << bitRes >> 2
			}
			if bits[j]+offset < den*2<<bitRes {
				offset += nClogN >> 2
			} else if bits[j]+offset < den*3<<bitRes {
				offset += nClogN >> 3
			}
			ebits[j] = max(0, bits[j]+offset+den<<(bitRes-1))
			ebits[j] = ebits[j] / den >> bitRes
			if c*ebits[j] > bits[j]>>bitRes {
				ebits[j] = bits[j] >> stereo >> bitRes
			}
			ebits[j] = min(ebits[j], maxFineBits)
			finePriority[j] = b2i(ebits[j]*(den<<bitRes) >= bits[j]+offset)
			bits[j] -= c * ebits[j] << bitRes
		} else {
			excess = max(0, bit-c<<bitRes)
			bits[j] = bit - excess
			ebits[j] = 0
			finePriority[j] = 1
		}
		if excess > 0 {
			extraFine := min(excess>>(stereo+bitRes), maxFineBits-ebits[j])
			ebits[j] += extraFine
			extraBits := extraFine * c << bitRes
			finePriority[j] = b2i(extraBits >= excess-balance)
			excess -= extraBits
		}
		balance = excess
	}
	a.balance = balance
	for ; j < end; j++ {
		ebits[j] = bits[j] >> stereo >> bitRes
		bits[j] = 0
		finePriority[j] = b2i(ebits[j] < 1)
	}
	return a
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// computeAllocation gives each band from start to end its bits: pulses for
// the shape in eighths of a bit, ebits whole bits for each channel's fine
// energy, and whether the bits left at the end go to its energy first.
// offsets are the boosts the frame gave some bands, capacity the most a band
// can use, allocTrim the tilt of the allocation and total the bits there
// are, in eighths.
func computeAllocation(start, end int, offsets, capacity []int, allocTrim, total int, pulses, ebits, finePriority []int, c, lm int, dec *rangeDecoder) allocation {
	total = max(total, 0)
	skipStart := start
	skipRsv := 0
	if total >= 1<<bitRes {
		skipRsv = 1 << bitRes
	}
	total -= skipRsv
	intensityRsv, dualStereoRsv := 0, 0
	if c == 2 {
		intensityRsv = int(log2FracTable[end-start])
		if intensityRsv > total {
			intensityRsv = 0
		} else {
			total -= intensityRsv
			if total >= 1<<bitRes {
				dualStereoRsv = 1 << bitRes
			}
			total -= dualStereoRsv
		}
	}
	var bits1, bits2, thresh, trimOffset [nbEBands]int
	for j := start; j < end; j++ {
		w := int(eBands[j+1] - eBands[j])
		thresh[j] = max(c<<bitRes, 3*w<<uint(lm)<<bitRes>>4)
		trimOffset[j] = c * w * (allocTrim - 5 - lm) * (end - j - 1) * (1 << uint(lm+bitRes)) >> 6
		if w<<uint(lm) == 1 {
			trimOffset[j] -= c << bitRes
		}
	}
	const nbAllocVectors = len(bandAllocation) / nbEBands
	lo, hi := 1, nbAllocVectors-1
	for lo <= hi {
		done, psum := false, 0
		mid := (lo + hi) >> 1
		for j := end - 1; j >= start; j-- {
			n := int(eBands[j+1] - eBands[j])
			bitsj := c * n * int(bandAllocation[mid*nbEBands+j]) << uint(lm) >> 2
			if bitsj > 0 {
				bitsj = max(0, bitsj+trimOffset[j])
			}
			bitsj += offsets[j]
			if bitsj >= thresh[j] || done {
				done = true
				psum += min(bitsj, capacity[j])
			} else if bitsj >= c<<bitRes {
				psum += c << bitRes
			}
		}
		if psum > total {
			hi = mid - 1
		} else {
			lo = mid + 1
		}
	}
	hi = lo
	lo--
	for j := start; j < end; j++ {
		n := int(eBands[j+1] - eBands[j])
		bits1j := c * n * int(bandAllocation[lo*nbEBands+j]) << uint(lm) >> 2
		bits2j := capacity[j]
		if hi < nbAllocVectors {
			bits2j = c * n * int(bandAllocation[hi*nbEBands+j]) << uint(lm) >> 2
		}
		if bits1j > 0 {
			bits1j = max(0, bits1j+trimOffset[j])
		}
		if bits2j > 0 {
			bits2j = max(0, bits2j+trimOffset[j])
		}
		if lo > 0 {
			bits1j += offsets[j]
		}
		bits2j += offsets[j]
		if offsets[j] > 0 {
			skipStart = j
		}
		bits1[j] = bits1j
		bits2[j] = max(0, bits2j-bits1j)
	}
	return interpBits2Pulses(start, end, skipStart, bits1[:], bits2[:], thresh[:], capacity, total, skipRsv, intensityRsv, dualStereoRsv,
		pulses, ebits, finePriority, c, lm, dec)
}
