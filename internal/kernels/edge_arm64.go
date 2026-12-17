//go:build goexperiment.simd && !purego

package kernels

import "simd/archsimd"

// The operations of edge_simd.go and taps_simd.go that each architecture has
// its own way of.

func widenA(v archsimd.Uint8x16) archsimd.Uint16x8 {
	return v.InterleaveLo(archsimd.Uint8x16{}).ReshapeToUint16s()
}

func widenB(v archsimd.Uint8x16) archsimd.Uint16x8 {
	return v.InterleaveHi(archsimd.Uint8x16{}).ReshapeToUint16s()
}

func joinAB(a, b archsimd.Uint16x8) archsimd.Uint8x16 {
	return a.ReshapeToUint8s().ConcatEven(b.ReshapeToUint8s())
}

func div8(v archsimd.Uint16x8) archsimd.Uint16x8  { return v.ShiftAllRight(3) }
func div16(v archsimd.Uint16x8) archsimd.Uint16x8 { return v.ShiftAllRight(4) }
func sdiv8(v archsimd.Int8x16) archsimd.Int8x16   { return v.ShiftAllRight(3) }

func anyZero(v archsimd.Uint8x16) bool { return v.ReduceMin() == 0 }
func allZero(v archsimd.Uint8x16) bool { return v.ReduceMax() == 0 }

// turn8 turns two squares of eight by eight bytes, the low and the high
// halves of eight vectors, so that their rows become their columns.
func turn8(r0, r1, r2, r3, r4, r5, r6, r7 archsimd.Uint8x16) (_, _, _, _, _, _, _, _ archsimd.Uint8x16) {
	a0, a1 := r0.InterleaveEven(r1).ReshapeToUint16s(), r0.InterleaveOdd(r1).ReshapeToUint16s()
	a2, a3 := r2.InterleaveEven(r3).ReshapeToUint16s(), r2.InterleaveOdd(r3).ReshapeToUint16s()
	a4, a5 := r4.InterleaveEven(r5).ReshapeToUint16s(), r4.InterleaveOdd(r5).ReshapeToUint16s()
	a6, a7 := r6.InterleaveEven(r7).ReshapeToUint16s(), r6.InterleaveOdd(r7).ReshapeToUint16s()
	b0, b2 := a0.InterleaveEven(a2).ReshapeToUint32s(), a0.InterleaveOdd(a2).ReshapeToUint32s()
	b1, b3 := a1.InterleaveEven(a3).ReshapeToUint32s(), a1.InterleaveOdd(a3).ReshapeToUint32s()
	b4, b6 := a4.InterleaveEven(a6).ReshapeToUint32s(), a4.InterleaveOdd(a6).ReshapeToUint32s()
	b5, b7 := a5.InterleaveEven(a7).ReshapeToUint32s(), a5.InterleaveOdd(a7).ReshapeToUint32s()
	return b0.InterleaveEven(b4).ReshapeToUint8s(), b1.InterleaveEven(b5).ReshapeToUint8s(),
		b2.InterleaveEven(b6).ReshapeToUint8s(), b3.InterleaveEven(b7).ReshapeToUint8s(),
		b0.InterleaveOdd(b4).ReshapeToUint8s(), b1.InterleaveOdd(b5).ReshapeToUint8s(),
		b2.InterleaveOdd(b6).ReshapeToUint8s(), b3.InterleaveOdd(b7).ReshapeToUint8s()
}
