//go:build goexperiment.simd && !purego

package kernels

import "simd/archsimd"

// The blend of two samples is a + ((b-a)*w + 2^13) >> 14, and the product
// takes 23 bits. It is made in 16 here, 32 samples at a time, from the high
// half of a 16-bit product (VPMULHW), which is (b-a)*w >> 9 when the
// difference is given seven places up:
//
//	((b-a)*w + 2^13) >> 14 = ((((b-a)<<7) * w) >> 16 + 16) >> 5
//
// with shifts that round down, as the scalar code's does. That is the same
// number because dropping the fraction of the inner quotient cannot move the
// outer one past a whole number. Nothing overflows: the difference is at
// most 255 either way, and the weight at most 2^14.
//
// The samples are not widened to 16 bits and narrowed again. The even bytes
// of a vector are taken as sixteen lanes and the odd bytes as sixteen more,
// and the two results, each a byte, are put back side by side.

// blendLanes blends sixteen samples held in 16-bit lanes.
func blendLanes(a, b, w, half archsimd.Int16x16) archsimd.Int16x16 {
	return a.Add(b.Sub(a).ShiftAllLeft(7).MulHigh(w).Add(half).ShiftAllRight(5))
}

// evenLanes and oddLanes take the even and the odd bytes of v as 16-bit
// lanes, and joinLanes puts two such sets of bytes back together. low is
// 0x00ff in every lane, made before the loop: made here, it is made at
// every use.
func evenLanes(v archsimd.Uint8x32, low archsimd.Uint16x16) archsimd.Int16x16 {
	return v.AsUint16x16().And(low).AsInt16x16()
}

func oddLanes(v archsimd.Uint8x32) archsimd.Int16x16 {
	return v.AsUint16x16().ShiftAllRight(8).AsInt16x16()
}

func joinLanes(even, odd archsimd.Int16x16) archsimd.Uint8x32 {
	return even.AsUint16x16().Or(odd.AsUint16x16().ShiftAllLeft(8)).AsUint8x32()
}

// blend is Blend with AVX2. A weight outside 0 to 1<<BlendShift, which no
// caller passes, is left to the scalar code, since the product above is only
// known to fit for those.
func blend(dst, a, b []byte, w int32) {
	n := len(dst)
	a, b = a[:n], b[:n]
	i := 0
	if hasAVX2 && n >= 32 && w >= 0 && w <= 1<<BlendShift {
		wv := archsimd.BroadcastInt16x16(int16(w))
		half := archsimd.BroadcastInt16x16(16)
		low := archsimd.BroadcastUint16x16(0x00ff)
		for ; i+32 <= n; i += 32 {
			va := archsimd.LoadUint8x32Array((*[32]byte)(a[i:]))
			vb := archsimd.LoadUint8x32Array((*[32]byte)(b[i:]))
			even := blendLanes(evenLanes(va, low), evenLanes(vb, low), wv, half)
			odd := blendLanes(oddLanes(va), oddLanes(vb), wv, half)
			joinLanes(even, odd).StoreArray((*[32]byte)(dst[i:]))
		}
		archsimd.ClearAVXUpperBits()
	}
	blendScalar(dst[i:], a[i:], b[i:], w)
}

// blendTo is BlendTo with AVX2.
func blendTo(dst, a []byte, c byte, w int32) {
	n := len(dst)
	a = a[:n]
	i := 0
	if hasAVX2 && n >= 32 && w >= 0 && w <= 1<<BlendShift {
		wv := archsimd.BroadcastInt16x16(int16(w))
		half := archsimd.BroadcastInt16x16(16)
		low := archsimd.BroadcastUint16x16(0x00ff)
		vc := archsimd.BroadcastInt16x16(int16(c))
		for ; i+32 <= n; i += 32 {
			va := archsimd.LoadUint8x32Array((*[32]byte)(a[i:]))
			even := blendLanes(evenLanes(va, low), vc, wv, half)
			odd := blendLanes(oddLanes(va), vc, wv, half)
			joinLanes(even, odd).StoreArray((*[32]byte)(dst[i:]))
		}
		archsimd.ClearAVXUpperBits()
	}
	blendToScalar(dst[i:], a[i:], c, w)
}
