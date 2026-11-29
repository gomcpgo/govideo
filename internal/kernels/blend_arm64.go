//go:build goexperiment.simd && !purego

package kernels

import "simd/archsimd"

// The blend of two samples is a + ((b-a)*w + 2^13) >> 14, and the product
// takes 23 bits. It is made in 16 here, sixteen samples at a time, by
// taking the weight as two halves of seven bits, w = 128*wh + wl:
//
//	((b-a)*w + 2^13) >> 14 = ((b-a)*wh + 64 + ((b-a)*wl)>>7) >> 7
//
// with shifts that round down, as the scalar code's does. That is the same
// number because dropping the fraction of the inner quotient cannot move the
// outer one past a whole number. Nothing overflows: the difference is at
// most 255 either way, wl at most 127, and wh is 128 only for the weight
// 2^14, whose wl is 0.
//
// A shift by a number of places is written as a shift by a vector of them
// made before the loop: ShiftAllRight makes that vector at every use.

// blendLanes blends eight samples held in 16-bit lanes. half is 64 in every
// lane and down7 is -7, a shift seven places down.
func blendLanes(a, b, wl, wh, half, down7 archsimd.Int16x8) archsimd.Int16x8 {
	d := b.Sub(a)
	return a.Add(d.MulAdd(wh, half).Add(d.Mul(wl).Shift(down7)).Shift(down7))
}

// loLanes and hiLanes take the first and the last eight bytes of v as 16-bit
// lanes, and joinLanes puts two such sets of bytes back together.
func loLanes(v archsimd.Uint8x16) archsimd.Int16x8 {
	return v.InterleaveLo(archsimd.Uint8x16{}).ReshapeToUint16s().BitsToInt16()
}

func hiLanes(v archsimd.Uint8x16) archsimd.Int16x8 {
	return v.InterleaveHi(archsimd.Uint8x16{}).ReshapeToUint16s().BitsToInt16()
}

func joinLanes(lo, hi archsimd.Int16x8) archsimd.Uint8x16 {
	return lo.ToBits().ReshapeToUint8s().ConcatEven(hi.ToBits().ReshapeToUint8s())
}

// blend is Blend with NEON. A weight outside 0 to 1<<BlendShift, which no
// caller passes, is left to the scalar code, since the halves above are only
// known to fit for those.
func blend(dst, a, b []byte, w int32) {
	n := len(dst)
	a, b = a[:n], b[:n]
	i := 0
	if w >= 0 && w <= 1<<BlendShift {
		wl := archsimd.BroadcastInt16x8(int16(w & 127))
		wh := archsimd.BroadcastInt16x8(int16(w >> 7))
		half := archsimd.BroadcastInt16x8(64)
		down7 := archsimd.BroadcastInt16x8(-7)
		for ; i+16 <= n; i += 16 {
			va := archsimd.LoadUint8x16Array((*[16]byte)(a[i:]))
			vb := archsimd.LoadUint8x16Array((*[16]byte)(b[i:]))
			lo := blendLanes(loLanes(va), loLanes(vb), wl, wh, half, down7)
			hi := blendLanes(hiLanes(va), hiLanes(vb), wl, wh, half, down7)
			joinLanes(lo, hi).StoreArray((*[16]byte)(dst[i:]))
		}
	}
	blendScalar(dst[i:], a[i:], b[i:], w)
}

// blendTo is BlendTo with NEON.
func blendTo(dst, a []byte, c byte, w int32) {
	n := len(dst)
	a = a[:n]
	i := 0
	if w >= 0 && w <= 1<<BlendShift {
		wl := archsimd.BroadcastInt16x8(int16(w & 127))
		wh := archsimd.BroadcastInt16x8(int16(w >> 7))
		half := archsimd.BroadcastInt16x8(64)
		down7 := archsimd.BroadcastInt16x8(-7)
		vc := archsimd.BroadcastInt16x8(int16(c))
		for ; i+16 <= n; i += 16 {
			va := archsimd.LoadUint8x16Array((*[16]byte)(a[i:]))
			lo := blendLanes(loLanes(va), vc, wl, wh, half, down7)
			hi := blendLanes(hiLanes(va), vc, wl, wh, half, down7)
			joinLanes(lo, hi).StoreArray((*[16]byte)(dst[i:]))
		}
	}
	blendToScalar(dst[i:], a[i:], c, w)
}
