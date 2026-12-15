package opus

import "math/bits"

// The fixed-point arithmetic of the SILK layer. Every decoder must come to
// the same numbers, so each helper is one of the reference's macros, and
// arithmetic that the reference lets wrap round wraps round here: Go's
// int32 does.

const (
	maxInt32 = 0x7FFFFFFF
	minInt32 = -0x80000000
)

// smulwb is a times the low 16 bits of b, as a signed number, over 65536.
func smulwb(a, b int32) int32 { return int32(int64(a) * int64(int16(b)) >> 16) }

func smlawb(a, b, c int32) int32 { return a + smulwb(b, c) }

// smulww is a times b over 65536.
func smulww(a, b int32) int32 { return int32(int64(a) * int64(b) >> 16) }

func smlaww(a, b, c int32) int32 { return a + smulww(b, c) }

// smulbb multiplies the low 16 bits of a and b, as signed numbers.
func smulbb(a, b int32) int32 { return int32(int16(a)) * int32(int16(b)) }

func smlabb(a, b, c int32) int32 { return a + smulbb(b, c) }

// smmul is the high 32 bits of a times b.
func smmul(a, b int32) int32 { return int32(int64(a) * int64(b) >> 32) }

// rshiftRound shifts right, rounding to nearest; shift is at least 1.
func rshiftRound(a int32, shift uint) int32 {
	if shift == 1 {
		return a>>1 + a&1
	}
	return (a>>(shift-1) + 1) >> 1
}

func rshiftRound64(a int64, shift uint) int64 {
	if shift == 1 {
		return a>>1 + a&1
	}
	return (a>>(shift-1) + 1) >> 1
}

func addSat32(a, b int32) int32 {
	return int32(min(max(int64(a)+int64(b), minInt32), maxInt32))
}

func subSat32(a, b int32) int32 {
	return int32(min(max(int64(a)-int64(b), minInt32), maxInt32))
}

func lshiftSat32(a int32, shift uint) int32 {
	return min(max(a, minInt32>>shift), maxInt32>>shift) << shift
}

func sat16(a int32) int32 { return min(max(a, -32768), 32767) }

// limit keeps a between two limits given in either order.
func limit(a, limit1, limit2 int32) int32 {
	if limit1 > limit2 {
		limit1, limit2 = limit2, limit1
	}
	return min(max(a, limit1), limit2)
}

func abs32(a int32) int32 {
	if a > 0 {
		return a
	}
	return -a
}

// silkRand steps the generator of the excitation's signs and of the noise.
func silkRand(seed int32) int32 { return int32(907633515 + uint32(seed)*196314165) }

func clz32(x int32) int32 { return int32(bits.LeadingZeros32(uint32(x))) }

// clzFrac returns the leading zeros of in and the seven bits after its
// first set bit.
func clzFrac(in int32) (lz, fracQ7 int32) {
	lz = clz32(in)
	return lz, int32(bits.RotateLeft32(uint32(in), -int(24-lz))) & 0x7f
}

// sqrtApprox is a square root to within a few percent.
func sqrtApprox(x int32) int32 {
	if x <= 0 {
		return 0
	}
	lz, fracQ7 := clzFrac(x)
	y := int32(46214)
	if lz&1 != 0 {
		y = 32768
	}
	y >>= uint(lz >> 1)
	return smlawb(y, y, smulbb(213, fracQ7))
}

// div32varQ divides a by b with q fractional bits in the result.
func div32varQ(a, b int32, q int32) int32 {
	aHeadrm := clz32(abs32(a)) - 1
	aNrm := a << uint(aHeadrm)
	bHeadrm := clz32(abs32(b)) - 1
	bNrm := b << uint(bHeadrm)
	if bNrm>>16 == 0 {
		return 0 // b is zero, which no valid stream leads to
	}
	bInv := (maxInt32 >> 2) / (bNrm >> 16)
	result := smulwb(aNrm, bInv)
	aNrm -= int32(uint32(smmul(bNrm, result)) << 3)
	result = smlawb(result, aNrm, bInv)
	lshift := 29 + aHeadrm - bHeadrm - q
	switch {
	case lshift < 0:
		return lshiftSat32(result, uint(-lshift))
	case lshift < 32:
		return result >> uint(lshift)
	}
	return 0
}

// inverse32varQ is one over b with q fractional bits in the result.
func inverse32varQ(b int32, q int32) int32 {
	bHeadrm := clz32(abs32(b)) - 1
	bNrm := b << uint(bHeadrm)
	if bNrm>>16 == 0 {
		return maxInt32
	}
	bInv := (maxInt32 >> 2) / (bNrm >> 16)
	result := bInv << 16
	errQ32 := (1<<29 - smulwb(bNrm, bInv)) << 3
	result = smlaww(result, errQ32, bInv)
	lshift := 61 - bHeadrm - q
	switch {
	case lshift <= 0:
		return lshiftSat32(result, uint(-lshift))
	case lshift < 32:
		return result >> uint(lshift)
	}
	return 0
}

// lin2log is 128 times the logarithm to base 2 of a positive number.
func lin2log(in int32) int32 {
	lz, fracQ7 := clzFrac(in)
	return smlawb(fracQ7, fracQ7*(128-fracQ7), 179) + (31-lz)<<7
}

// log2lin is two to the power of a 128th of its argument.
func log2lin(inLogQ7 int32) int32 {
	if inLogQ7 < 0 {
		return 0
	}
	if inLogQ7 >= 3967 {
		return maxInt32
	}
	out := int32(1) << uint(inLogQ7>>7)
	fracQ7 := inLogQ7 & 0x7F
	if inLogQ7 < 2048 {
		return out + out*smlawb(fracQ7, smulbb(fracQ7, 128-fracQ7), -174)>>7
	}
	return out + (out>>7)*smlawb(fracQ7, smulbb(fracQ7, 128-fracQ7), -174)
}

// sumSqrShift returns the energy of x, shifted right by as many bits as
// keeps it inside 32 bits with some to spare, and that shift.
func sumSqrShift(x []int16) (energy int32, shift int32) {
	n := len(x)
	sum := func(shft uint, start int32) int32 {
		nrg := start
		i := 0
		for ; i < n-1; i += 2 {
			t := uint32(int32(x[i])*int32(x[i])) + uint32(int32(x[i+1])*int32(x[i+1]))
			nrg = int32(uint32(nrg) + t>>shft)
		}
		if i < n {
			nrg = int32(uint32(nrg) + uint32(int32(x[i])*int32(x[i]))>>shft)
		}
		return nrg
	}
	// A first pass with the largest shift there can be need of says how
	// large the sum is.
	shft := 31 - clz32(int32(n))
	nrg := sum(uint(shft), int32(n))
	shft = max(0, shft+3-clz32(nrg))
	return sum(uint(shft), 0), shft
}
