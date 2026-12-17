//go:build goexperiment.simd && !purego

package kernels

import "simd/archsimd"

// The operations of edge_simd.go and taps_simd.go that each architecture has
// its own way of.
// AVX has no shifts of bytes, and archsimd no interleaving of them. The
// vectors are of 128 bits, as on arm64.

// The two halves of sixteen lines are the even and the odd ones here.
func widenA(v archsimd.Uint8x16) archsimd.Uint16x8 {
	return v.ReshapeToUint16s().And(archsimd.BroadcastUint16x8(0x00ff))
}

func widenB(v archsimd.Uint8x16) archsimd.Uint16x8 { return v.ReshapeToUint16s().ShiftAllRight(8) }

func joinAB(a, b archsimd.Uint16x8) archsimd.Uint8x16 {
	return a.Or(b.ShiftAllLeft(8)).ReshapeToUint8s()
}

func div8(v archsimd.Uint16x8) archsimd.Uint16x8  { return v.ShiftAllRight(3) }
func div16(v archsimd.Uint16x8) archsimd.Uint16x8 { return v.ShiftAllRight(4) }

// sdiv8 shifts the samples as numbers from 0 to 255, two in 16 bits, clears
// what came down from the upper of the two, and takes off the 128 that was
// added, which is 16 by then.
func sdiv8(v archsimd.Int8x16) archsimd.Int8x16 {
	u := v.ToBits().Xor(archsimd.BroadcastUint8x16(0x80)).ReshapeToUint16s().ShiftAllRight(3).ReshapeToUint8s()
	return u.And(archsimd.BroadcastUint8x16(31)).Sub(archsimd.BroadcastUint8x16(16)).BitsToInt8()
}

func anyZero(v archsimd.Uint8x16) bool { return v.Equal(archsimd.Uint8x16{}).ToBits() != 0 }
func allZero(v archsimd.Uint8x16) bool { return v.IsZero() }

// turn8 turns two squares of eight by eight bytes, the low and the high
// halves of eight vectors, so that their rows become their columns.
func turn8(r0, r1, r2, r3, r4, r5, r6, r7 archsimd.Uint8x16) (_, _, _, _, _, _, _, _ archsimd.Uint8x16) {
	zip := archsimd.LoadInt8x16Array(&zipBytes)
	a0, a1, a2, a3 := turn4(lows(r0, r1, zip), lows(r2, r3, zip), lows(r4, r5, zip), lows(r6, r7, zip))
	b0, b1, b2, b3 := turn4(highs(r0, r1, zip), highs(r2, r3, zip), highs(r4, r5, zip), highs(r6, r7, zip))
	return a0.InterleaveLo(b0).ReshapeToUint8s(), a0.InterleaveHi(b0).ReshapeToUint8s(),
		a1.InterleaveLo(b1).ReshapeToUint8s(), a1.InterleaveHi(b1).ReshapeToUint8s(),
		a2.InterleaveLo(b2).ReshapeToUint8s(), a2.InterleaveHi(b2).ReshapeToUint8s(),
		a3.InterleaveLo(b3).ReshapeToUint8s(), a3.InterleaveHi(b3).ReshapeToUint8s()
}

// zipBytes takes the bytes of the two halves of a vector in turn.
var zipBytes = [16]int8{0, 8, 1, 9, 2, 10, 3, 11, 4, 12, 5, 13, 6, 14, 7, 15}

// lows and highs take the bytes of the low or high halves of a and b in turn.
func lows(a, b archsimd.Uint8x16, zip archsimd.Int8x16) archsimd.Uint16x8 {
	return a.ReshapeToUint64s().InterleaveLo(b.ReshapeToUint64s()).ReshapeToUint8s().PermuteOrZero(zip).ReshapeToUint16s()
}

func highs(a, b archsimd.Uint8x16, zip archsimd.Int8x16) archsimd.Uint16x8 {
	return a.ReshapeToUint64s().InterleaveHi(b.ReshapeToUint64s()).ReshapeToUint8s().PermuteOrZero(zip).ReshapeToUint16s()
}

// turn4 ends the turning of one square, from its rows in pairs to its
// columns in pairs.
func turn4(p0, p1, p2, p3 archsimd.Uint16x8) (_, _, _, _ archsimd.Uint64x2) {
	q0, q1 := p0.InterleaveLo(p1).ReshapeToUint32s(), p0.InterleaveHi(p1).ReshapeToUint32s()
	q2, q3 := p2.InterleaveLo(p3).ReshapeToUint32s(), p2.InterleaveHi(p3).ReshapeToUint32s()
	return q0.InterleaveLo(q2).ReshapeToUint64s(), q0.InterleaveHi(q2).ReshapeToUint64s(),
		q1.InterleaveLo(q3).ReshapeToUint64s(), q1.InterleaveHi(q3).ReshapeToUint64s()
}
