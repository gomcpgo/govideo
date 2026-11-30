//go:build goexperiment.simd && !purego

package kernels

import (
	"encoding/binary"
	"simd/archsimd"
)

// The colour kernels with NEON. Each sample is widened to 16 bits and
// multiplied by its coefficient to 32 (SMULL, SMULL2), the products of a
// pixel are added with a constant that holds the offsets and the rounding
// (color.go), and the sum is shifted and narrowed to a byte with
// saturation, which is the clip.

// widen takes the first and the last eight bytes of v as 16-bit lanes.
func widen(v archsimd.Uint8x16) (lo, hi archsimd.Int16x8) {
	var zero archsimd.Uint8x16
	return v.InterleaveLo(zero).ReshapeToUint16s().BitsToInt16(), v.InterleaveHi(zero).ReshapeToUint16s().BitsToInt16()
}

// mul2 is a*x + b*y for the first four lanes of x and y, and mul2hi for the
// last four.
func mul2(x, a, y, b archsimd.Int16x8) archsimd.Int32x4 {
	return x.MulWidenLo(a).Add(y.MulWidenLo(b))
}

func mul2hi(x, a, y, b archsimd.Int16x8) archsimd.Int32x4 {
	return x.HiToLo().MulWidenLo(a.HiToLo()).Add(y.HiToLo().MulWidenLo(b.HiToLo()))
}

// narrow16 shifts sixteen sums, in four vectors, by the places of down (a
// negative count, for a shift down) and clips them to sixteen bytes: 32 bits
// to 16 and 16 to 8, both saturating, the halves put side by side.
func narrow16(a0, a1, a2, a3, down archsimd.Int32x4) archsimd.Uint8x16 {
	p0 := a0.Shift(down).SaturateToUint16().ReshapeToUint64s()
	p1 := a1.Shift(down).SaturateToUint16().ReshapeToUint64s()
	p2 := a2.Shift(down).SaturateToUint16().ReshapeToUint64s()
	p3 := a3.Shift(down).SaturateToUint16().ReshapeToUint64s()
	b0 := p0.InterleaveLo(p1).ReshapeToUint16s().SaturateToUint8().ReshapeToUint64s()
	b1 := p2.InterleaveLo(p3).ReshapeToUint16s().SaturateToUint8().ReshapeToUint64s()
	return b0.InterleaveLo(b1).ReshapeToUint8s()
}

// rgbLanes takes eight RGBX pixels, in two vectors, apart into the red,
// green and blue samples as 16-bit lanes. low is 0x00ff in every lane and
// down8 is -8, a shift eight places down.
func rgbLanes(v0, v1 archsimd.Uint8x16, low archsimd.Uint16x8, down8 archsimd.Int16x8) (r, g, b archsimd.Int16x8) {
	rg := v0.ReshapeToUint16s().ConcatEven(v1.ReshapeToUint16s())
	bx := v0.ReshapeToUint16s().ConcatOdd(v1.ReshapeToUint16s())
	return rg.And(low).BitsToInt16(), rg.Shift(down8).BitsToInt16(), bx.And(low).BitsToInt16()
}

// mul3 is a*x + b*y + c*z + k for the first four lanes of x, y and z, and
// mul3hi for the last four.
func mul3(x, a, y, b, z, c archsimd.Int16x8, k archsimd.Int32x4) archsimd.Int32x4 {
	return x.MulWidenLo(a).Add(y.MulWidenLo(b)).Add(z.MulWidenLo(c).Add(k))
}

func mul3hi(x, a, y, b, z, c archsimd.Int16x8, k archsimd.Int32x4) archsimd.Int32x4 {
	return x.HiToLo().MulWidenLo(a.HiToLo()).Add(y.HiToLo().MulWidenLo(b.HiToLo())).Add(z.HiToLo().MulWidenLo(c.HiToLo()).Add(k))
}

// narrow8 shifts eight sums, in two vectors, by the places of down and
// clips them to eight bytes.
func narrow8(a0, a1, down archsimd.Int32x4) uint64 {
	p0 := a0.Shift(down).SaturateToUint16().ReshapeToUint64s()
	p1 := a1.Shift(down).SaturateToUint16().ReshapeToUint64s()
	return p0.InterleaveLo(p1).ReshapeToUint16s().SaturateToUint8().ReshapeToUint64s().GetElem(0)
}

// rgbaToYRow is RGBAToYRow with NEON, sixteen pixels at a time.
func rgbaToYRow(dst []byte, rgba []byte, n int, c *RGBToYUV) {
	i := 0
	if n >= 16 && c.small() {
		dst, rgba = dst[:n], rgba[:4*n]
		yr := archsimd.BroadcastInt16x8(int16(c.YR))
		yg := archsimd.BroadcastInt16x8(int16(c.YG))
		yb := archsimd.BroadcastInt16x8(int16(c.YB))
		k := archsimd.BroadcastInt32x4(colorRound + c.YOff<<ColorShift)
		down := archsimd.BroadcastInt32x4(-ColorShift)
		low := archsimd.BroadcastUint16x8(0x00ff)
		down8 := archsimd.BroadcastInt16x8(-8)
		for ; i+16 <= n; i += 16 {
			p := (*[64]byte)(rgba[4*i:])
			r0, g0, b0 := rgbLanes(archsimd.LoadUint8x16Array((*[16]byte)(p[0:])), archsimd.LoadUint8x16Array((*[16]byte)(p[16:])), low, down8)
			r1, g1, b1 := rgbLanes(archsimd.LoadUint8x16Array((*[16]byte)(p[32:])), archsimd.LoadUint8x16Array((*[16]byte)(p[48:])), low, down8)
			narrow16(
				mul3(r0, yr, g0, yg, b0, yb, k), mul3hi(r0, yr, g0, yg, b0, yb, k),
				mul3(r1, yr, g1, yg, b1, yb, k), mul3hi(r1, yr, g1, yg, b1, yb, k),
				down).StoreArray((*[16]byte)(dst[i:]))
		}
	}
	if i < n {
		rgbaToYRowScalar(dst[i:], rgba[4*i:], n-i, c)
	}
}

// rgbaToCbCrRow is RGBAToCbCrRow with NEON: eight chroma samples at a time,
// from sixteen pixels of each row. The samples of the two rows are added,
// then those of each pair of pixels (ADDP), and the three sums of a block
// are multiplied as RGBAToYRow multiplies a pixel. The last sample of a row
// of odd width, which has one pixel in each row, is left to the scalar code.
func rgbaToCbCrRow(dstCb, dstCr []byte, row0, row1 []byte, w int, c *RGBToYUV) {
	const sh = ColorShift + 2
	i := 0 // chroma samples done
	if w >= 16 && c.small() {
		row0, row1 = row0[:4*w], row1[:4*w]
		cw := (w + 1) / 2
		dstCb, dstCr = dstCb[:cw], dstCr[:cw]
		cbr, cbg, cbb := archsimd.BroadcastInt16x8(int16(c.CbR)), archsimd.BroadcastInt16x8(int16(c.CbG)), archsimd.BroadcastInt16x8(int16(c.CbB))
		crr, crg, crb := archsimd.BroadcastInt16x8(int16(c.CrR)), archsimd.BroadcastInt16x8(int16(c.CrG)), archsimd.BroadcastInt16x8(int16(c.CrB))
		k := archsimd.BroadcastInt32x4(1<<(sh-1) + 128<<sh)
		down := archsimd.BroadcastInt32x4(-sh)
		low := archsimd.BroadcastUint16x8(0x00ff)
		down8 := archsimd.BroadcastInt16x8(-8)
		for ; 2*i+16 <= w; i += 8 {
			p, q := (*[64]byte)(row0[8*i:]), (*[64]byte)(row1[8*i:])
			r0, g0, b0 := rgbLanes(archsimd.LoadUint8x16Array((*[16]byte)(p[0:])), archsimd.LoadUint8x16Array((*[16]byte)(p[16:])), low, down8)
			r1, g1, b1 := rgbLanes(archsimd.LoadUint8x16Array((*[16]byte)(p[32:])), archsimd.LoadUint8x16Array((*[16]byte)(p[48:])), low, down8)
			r2, g2, b2 := rgbLanes(archsimd.LoadUint8x16Array((*[16]byte)(q[0:])), archsimd.LoadUint8x16Array((*[16]byte)(q[16:])), low, down8)
			r3, g3, b3 := rgbLanes(archsimd.LoadUint8x16Array((*[16]byte)(q[32:])), archsimd.LoadUint8x16Array((*[16]byte)(q[48:])), low, down8)
			r := r0.Add(r2).ConcatAddPairs(r1.Add(r3))
			g := g0.Add(g2).ConcatAddPairs(g1.Add(g3))
			b := b0.Add(b2).ConcatAddPairs(b1.Add(b3))
			binary.LittleEndian.PutUint64(dstCb[i:], narrow8(mul3(r, cbr, g, cbg, b, cbb, k), mul3hi(r, cbr, g, cbg, b, cbb, k), down))
			binary.LittleEndian.PutUint64(dstCr[i:], narrow8(mul3(r, crr, g, crg, b, crb, k), mul3hi(r, crr, g, crg, b, crb, k), down))
		}
	}
	if 2*i < w {
		rgbaToCbCrRowScalar(dstCb[i:], dstCr[i:], row0[8*i:], row1[8*i:], w-2*i, c)
	}
}

// yuvToRGBARow is YUVToRGBARow with NEON, sixteen pixels at a time. The
// chroma term of each component is made once for the two pixels that share
// it. The blue coefficient is past 16 bits, and is used as two halves.
func yuvToRGBARow(dst []byte, y, cb, cr []byte, n int, c *YUVToRGB) {
	i := 0
	if n >= 16 && c.small() {
		dst, y = dst[:4*n], y[:n]
		cb, cr = cb[:(n+1)/2], cr[:(n+1)/2]
		h1, h2 := c.blueHalves()
		ymul := archsimd.BroadcastInt16x8(int16(c.YMul))
		rcr := archsimd.BroadcastInt16x8(int16(c.RCr))
		gcb := archsimd.BroadcastInt16x8(int16(c.GCb))
		gcr := archsimd.BroadcastInt16x8(int16(c.GCr))
		bcb1 := archsimd.BroadcastInt16x8(int16(h1))
		bcb2 := archsimd.BroadcastInt16x8(int16(h2))
		kr := archsimd.BroadcastInt32x4(c.lumaConst() - 128*c.RCr)
		kg := archsimd.BroadcastInt32x4(c.lumaConst() - 128*(c.GCb+c.GCr))
		kb := archsimd.BroadcastInt32x4(c.lumaConst() - 128*c.BCb)
		down := archsimd.BroadcastInt32x4(-ColorShift)
		opaque := archsimd.BroadcastUint8x16(255)
		for ; i+16 <= n; i += 16 {
			u, v := bytes8(cb[i>>1:]), bytes8(cr[i>>1:])
			tr0, tr1 := v.MulWidenLo(rcr).Add(kr), v.HiToLo().MulWidenLo(rcr.HiToLo()).Add(kr)
			tg0, tg1 := mul2(u, gcb, v, gcr).Add(kg), mul2hi(u, gcb, v, gcr).Add(kg)
			tb0, tb1 := mul2(u, bcb1, u, bcb2).Add(kb), mul2hi(u, bcb1, u, bcb2).Add(kb)
			lo, hi := widen(archsimd.LoadUint8x16Array((*[16]byte)(y[i:])))
			l0, l1 := lo.MulWidenLo(ymul), lo.HiToLo().MulWidenLo(ymul.HiToLo())
			l2, l3 := hi.MulWidenLo(ymul), hi.HiToLo().MulWidenLo(ymul.HiToLo())
			r := narrow16(l0.Add(tr0.InterleaveLo(tr0)), l1.Add(tr0.InterleaveHi(tr0)), l2.Add(tr1.InterleaveLo(tr1)), l3.Add(tr1.InterleaveHi(tr1)), down)
			g := narrow16(l0.Add(tg0.InterleaveLo(tg0)), l1.Add(tg0.InterleaveHi(tg0)), l2.Add(tg1.InterleaveLo(tg1)), l3.Add(tg1.InterleaveHi(tg1)), down)
			b := narrow16(l0.Add(tb0.InterleaveLo(tb0)), l1.Add(tb0.InterleaveHi(tb0)), l2.Add(tb1.InterleaveLo(tb1)), l3.Add(tb1.InterleaveHi(tb1)), down)
			// Side by side: red with green and blue with the alpha, a byte
			// each, then the pairs.
			rg0, rg1 := r.InterleaveLo(g).ReshapeToUint16s(), r.InterleaveHi(g).ReshapeToUint16s()
			ba0, ba1 := b.InterleaveLo(opaque).ReshapeToUint16s(), b.InterleaveHi(opaque).ReshapeToUint16s()
			p := (*[64]byte)(dst[4*i:])
			rg0.InterleaveLo(ba0).ReshapeToUint8s().StoreArray((*[16]byte)(p[0:]))
			rg0.InterleaveHi(ba0).ReshapeToUint8s().StoreArray((*[16]byte)(p[16:]))
			rg1.InterleaveLo(ba1).ReshapeToUint8s().StoreArray((*[16]byte)(p[32:]))
			rg1.InterleaveHi(ba1).ReshapeToUint8s().StoreArray((*[16]byte)(p[48:]))
		}
	}
	if i < n {
		yuvToRGBARowScalar(dst[4*i:], y[i:], cb[i>>1:], cr[i>>1:], n-i, c)
	}
}

// convertLumaRow is ConvertLumaRow with NEON, sixteen samples at a time.
// The part of a sum that comes from the chroma is made once for the two
// samples that share it.
func convertLumaRow(dst, y, cb, cr []byte, n int, c *YUVConv) {
	i := 0
	if n >= 16 && c.small() {
		dst, y = dst[:n], y[:n]
		cb, cr = cb[:(n+1)/2], cr[:(n+1)/2]
		a00 := archsimd.BroadcastInt16x8(int16(c.A00))
		a01 := archsimd.BroadcastInt16x8(int16(c.A01))
		a02 := archsimd.BroadcastInt16x8(int16(c.A02))
		k := archsimd.BroadcastInt32x4(c.lumaConst())
		down := archsimd.BroadcastInt32x4(-ColorShift)
		for ; i+16 <= n; i += 16 {
			u, v := bytes8(cb[i>>1:]), bytes8(cr[i>>1:])
			t0 := mul2(u, a01, v, a02).Add(k)
			t1 := mul2hi(u, a01, v, a02).Add(k)
			lo, hi := widen(archsimd.LoadUint8x16Array((*[16]byte)(y[i:])))
			s0 := lo.MulWidenLo(a00).Add(t0.InterleaveLo(t0))
			s1 := lo.HiToLo().MulWidenLo(a00.HiToLo()).Add(t0.InterleaveHi(t0))
			s2 := hi.MulWidenLo(a00).Add(t1.InterleaveLo(t1))
			s3 := hi.HiToLo().MulWidenLo(a00.HiToLo()).Add(t1.InterleaveHi(t1))
			narrow16(s0, s1, s2, s3, down).StoreArray((*[16]byte)(dst[i:]))
		}
	}
	if i < n {
		convertLumaRowScalar(dst[i:], y[i:], cb[i>>1:], cr[i>>1:], n-i, c)
	}
}

// convertChromaRow is ConvertChromaRow with NEON, sixteen pairs at a time.
func convertChromaRow(dstCb, dstCr, cb, cr []byte, n int, c *YUVConv) {
	i := 0
	if n >= 16 && c.small() {
		dstCb, dstCr, cb, cr = dstCb[:n], dstCr[:n], cb[:n], cr[:n]
		a11 := archsimd.BroadcastInt16x8(int16(c.A11))
		a12 := archsimd.BroadcastInt16x8(int16(c.A12))
		a21 := archsimd.BroadcastInt16x8(int16(c.A21))
		a22 := archsimd.BroadcastInt16x8(int16(c.A22))
		k1 := archsimd.BroadcastInt32x4(chromaConst(c.A11, c.A12))
		k2 := archsimd.BroadcastInt32x4(chromaConst(c.A21, c.A22))
		down := archsimd.BroadcastInt32x4(-ColorShift)
		for ; i+16 <= n; i += 16 {
			u0, u1 := widen(archsimd.LoadUint8x16Array((*[16]byte)(cb[i:])))
			v0, v1 := widen(archsimd.LoadUint8x16Array((*[16]byte)(cr[i:])))
			narrow16(
				mul2(u0, a11, v0, a12).Add(k1), mul2hi(u0, a11, v0, a12).Add(k1),
				mul2(u1, a11, v1, a12).Add(k1), mul2hi(u1, a11, v1, a12).Add(k1),
				down).StoreArray((*[16]byte)(dstCb[i:]))
			narrow16(
				mul2(u0, a21, v0, a22).Add(k2), mul2hi(u0, a21, v0, a22).Add(k2),
				mul2(u1, a21, v1, a22).Add(k2), mul2hi(u1, a21, v1, a22).Add(k2),
				down).StoreArray((*[16]byte)(dstCr[i:]))
		}
	}
	if i < n {
		convertChromaRowScalar(dstCb[i:], dstCr[i:], cb[i:], cr[i:], n-i, c)
	}
}
