//go:build goexperiment.simd && !purego

package kernels

import (
	"encoding/binary"
	"simd/archsimd"
)

// The colour kernels with AVX2. The samples of a pixel are put two to a
// 32-bit lane, as 16-bit numbers, and multiplied by a pair of coefficients
// and added in one step (VPMADDWD); a constant that holds the offsets and
// the rounding (color.go) is added, and the sum is shifted and clipped to a
// byte. Without AVX2 the scalar code runs.

// pair is the coefficients a and b side by side in every 32-bit lane.
func pair(a, b int32) archsimd.Int16x16 {
	return archsimd.BroadcastInt32x8(int32(uint32(uint16(a)) | uint32(uint16(b))<<16)).AsInt16x16()
}

// load8 loads eight bytes.
func load8(p []byte) archsimd.Uint8x16 {
	return archsimd.BroadcastUint64x2(binary.LittleEndian.Uint64(p)).AsUint8x16()
}

// twice returns the eight lanes of x with each lane beside y's, sixteen in
// their order: x0, y0, x1, y1 and so on.
func twice(x, y archsimd.Uint16x8) archsimd.Int16x16 {
	var v archsimd.Uint16x16
	return v.SetLo(x.InterleaveLo(y)).SetHi(x.InterleaveHi(y)).AsInt16x16()
}

// clip16 shifts sixteen sums down and clips them to 0..255, as sixteen
// 16-bit lanes: the lanes of a, then of b, in each half of the vectors.
// top is 255 in every lane.
func clip16(a, b archsimd.Int32x8, shift uint64, top archsimd.Uint16x16) archsimd.Uint16x16 {
	return a.ShiftAllRight(shift).SaturateToUint16ConcatGrouped(b.ShiftAllRight(shift)).Min(top)
}

// narrowHalves is clip16 as sixteen bytes, for sums that are in a and b by
// halves: a has those of samples 0 to 3 and 8 to 11, and b the others,
// which is how the instructions that put lanes side by side leave them.
// even is the table evenBytes.
func narrowHalves(a, b archsimd.Int32x8, shift uint64, top archsimd.Uint16x16, even archsimd.Int8x32) archsimd.Uint8x16 {
	q := clip16(a, b, shift, top).AsUint8x32().PermuteOrZeroGrouped(even)
	return q.GetLo().AsUint64x2().InterleaveLo(q.GetHi().AsUint64x2()).AsUint8x16()
}

// narrowRuns is clip16 as sixteen bytes, for sums in their order: a has
// those of samples 0 to 7 and b of 8 to 15.
func narrowRuns(a, b archsimd.Int32x8, shift uint64, top archsimd.Uint16x16, even archsimd.Int8x32) archsimd.Uint8x16 {
	q := clip16(a, b, shift, top).AsUint8x32().PermuteOrZeroGrouped(even)
	return q.GetLo().AsUint32x4().InterleaveLo(q.GetHi().AsUint32x4()).AsUint8x16()
}

// rgbaToYRow is RGBAToYRow with AVX2, sixteen pixels at a time. A pixel is
// a 32-bit lane: its red and blue are taken as one pair of 16-bit numbers
// with a mask, its green as another with a shift.
func rgbaToYRow(dst []byte, rgba []byte, n int, c *RGBToYUV) {
	i := 0
	if hasAVX2 && n >= 16 && c.small() {
		dst, rgba = dst[:n], rgba[:4*n]
		crb, cg := pair(c.YR, c.YB), pair(c.YG, 0)
		k := archsimd.BroadcastInt32x8(colorRound + c.YOff<<ColorShift)
		low := archsimd.BroadcastUint16x16(0x00ff)
		even := archsimd.LoadInt8x32Array(&evenBytes)
		for ; i+16 <= n; i += 16 {
			p := (*[64]byte)(rgba[4*i:])
			v0 := archsimd.LoadUint8x32Array((*[32]byte)(p[0:])).AsUint16x16()
			v1 := archsimd.LoadUint8x32Array((*[32]byte)(p[32:])).AsUint16x16()
			a := v0.And(low).AsInt16x16().DotProductPairs(crb).Add(v0.ShiftAllRight(8).AsInt16x16().DotProductPairs(cg)).Add(k)
			b := v1.And(low).AsInt16x16().DotProductPairs(crb).Add(v1.ShiftAllRight(8).AsInt16x16().DotProductPairs(cg)).Add(k)
			narrowRuns(a, b, ColorShift, low, even).StoreArray((*[16]byte)(dst[i:]))
		}
		archsimd.ClearAVXUpperBits()
	}
	if i < n {
		rgbaToYRowScalar(dst[i:], rgba[4*i:], n-i, c)
	}
}

// rgbaToCbCrRow is RGBAToCbCrRow with AVX2: eight chroma samples at a time,
// from sixteen pixels of each row. The samples of the two rows are added,
// then those of each pair of pixels (VPHADDD, which leaves the pairs out of
// order: 0, 1, 4, 5 in one half and 2, 3, 6, 7 in the other), and the sums
// of a block are multiplied as RGBAToYRow multiplies a pixel. The last
// sample of a row of odd width, which has one pixel in each row, is left to
// the scalar code.
func rgbaToCbCrRow(dstCb, dstCr []byte, row0, row1 []byte, w int, c *RGBToYUV) {
	const sh = ColorShift + 2
	i := 0 // chroma samples done
	if hasAVX2 && w >= 16 && c.small() {
		row0, row1 = row0[:4*w], row1[:4*w]
		cw := (w + 1) / 2
		dstCb, dstCr = dstCb[:cw], dstCr[:cw]
		cbrb, cbg := pair(c.CbR, c.CbB), pair(c.CbG, 0)
		crrb, crg := pair(c.CrR, c.CrB), pair(c.CrG, 0)
		k := archsimd.BroadcastInt32x8(1<<(sh-1) + 128<<sh)
		low := archsimd.BroadcastUint16x16(0x00ff)
		even := archsimd.LoadInt8x32Array(&evenBytes)
		for ; 2*i+16 <= w; i += 8 {
			p, q := (*[64]byte)(row0[8*i:]), (*[64]byte)(row1[8*i:])
			v0 := archsimd.LoadUint8x32Array((*[32]byte)(p[0:])).AsUint16x16()
			v1 := archsimd.LoadUint8x32Array((*[32]byte)(p[32:])).AsUint16x16()
			w0 := archsimd.LoadUint8x32Array((*[32]byte)(q[0:])).AsUint16x16()
			w1 := archsimd.LoadUint8x32Array((*[32]byte)(q[32:])).AsUint16x16()
			rb0, rb1 := v0.And(low).Add(w0.And(low)), v1.And(low).Add(w1.And(low))
			g0, g1 := v0.ShiftAllRight(8).Add(w0.ShiftAllRight(8)), v1.ShiftAllRight(8).Add(w1.ShiftAllRight(8))
			rb := rb0.AsInt32x8().ConcatAddPairsGrouped(rb1.AsInt32x8()).AsInt16x16()
			g := g0.AsInt32x8().ConcatAddPairsGrouped(g1.AsInt32x8()).AsInt16x16()
			scb := rb.DotProductPairs(cbrb).Add(g.DotProductPairs(cbg)).Add(k)
			scr := rb.DotProductPairs(crrb).Add(g.DotProductPairs(crg)).Add(k)
			// Each half of a clipped vector has its four samples twice, as
			// bytes: two from one half, two from the other, and again.
			tcb := clip16(scb, scb, sh, low).AsUint8x32().PermuteOrZeroGrouped(even)
			tcr := clip16(scr, scr, sh, low).AsUint8x32().PermuteOrZeroGrouped(even)
			binary.LittleEndian.PutUint64(dstCb[i:], tcb.GetLo().AsUint16x8().InterleaveLo(tcb.GetHi().AsUint16x8()).AsUint64x2().GetElem(0))
			binary.LittleEndian.PutUint64(dstCr[i:], tcr.GetLo().AsUint16x8().InterleaveLo(tcr.GetHi().AsUint16x8()).AsUint64x2().GetElem(0))
		}
		archsimd.ClearAVXUpperBits()
	}
	if 2*i < w {
		rgbaToCbCrRowScalar(dstCb[i:], dstCr[i:], row0[8*i:], row1[8*i:], w-2*i, c)
	}
}

// yuvToRGBARow is YUVToRGBARow with AVX2, sixteen pixels at a time. The
// chroma term of each component is made once for the two pixels that share
// it. The blue coefficient is past 16 bits, and is used as two halves, each
// against the same sample. The bytes of a pixel are put together in 16-bit
// lanes: red with green above it, blue with the alpha.
func yuvToRGBARow(dst []byte, y, cb, cr []byte, n int, c *YUVToRGB) {
	i := 0
	if hasAVX2 && n >= 16 && c.small() {
		dst, y = dst[:4*n], y[:n]
		cb, cr = cb[:(n+1)/2], cr[:(n+1)/2]
		h1, h2 := c.blueHalves()
		cy, cr0, cg, cb0 := pair(c.YMul, 0), pair(0, c.RCr), pair(c.GCb, c.GCr), pair(h1, h2)
		kr := archsimd.BroadcastInt32x8(c.lumaConst() - 128*c.RCr)
		kg := archsimd.BroadcastInt32x8(c.lumaConst() - 128*(c.GCb+c.GCr))
		kb := archsimd.BroadcastInt32x8(c.lumaConst() - 128*c.BCb)
		low := archsimd.BroadcastUint16x16(0x00ff)
		opaque := archsimd.BroadcastUint16x16(0xff00)
		var zero archsimd.Uint16x16
		for ; i+16 <= n; i += 16 {
			u, v := load8(cb[i>>1:]).ExtendLo8ToUint16(), load8(cr[i>>1:]).ExtendLo8ToUint16()
			uv, uu := twice(u, v), twice(u, u)
			tr := uv.DotProductPairs(cr0).Add(kr)
			tg := uv.DotProductPairs(cg).Add(kg)
			tb := uu.DotProductPairs(cb0).Add(kb)
			y16 := archsimd.LoadUint8x16Array((*[16]byte)(y[i:])).ExtendToUint16()
			la := y16.InterleaveLoGrouped(zero).AsInt16x16().DotProductPairs(cy)
			lb := y16.InterleaveHiGrouped(zero).AsInt16x16().DotProductPairs(cy)
			r := clip16(la.Add(tr.InterleaveLoGrouped(tr)), lb.Add(tr.InterleaveHiGrouped(tr)), ColorShift, low)
			g := clip16(la.Add(tg.InterleaveLoGrouped(tg)), lb.Add(tg.InterleaveHiGrouped(tg)), ColorShift, low)
			b := clip16(la.Add(tb.InterleaveLoGrouped(tb)), lb.Add(tb.InterleaveHiGrouped(tb)), ColorShift, low)
			rg, ba := r.Or(g.ShiftAllLeft(8)), b.Or(opaque)
			pa, pb := rg.InterleaveLoGrouped(ba).AsUint8x32(), rg.InterleaveHiGrouped(ba).AsUint8x32()
			p := (*[64]byte)(dst[4*i:])
			pa.GetLo().StoreArray((*[16]byte)(p[0:]))
			pb.GetLo().StoreArray((*[16]byte)(p[16:]))
			pa.GetHi().StoreArray((*[16]byte)(p[32:]))
			pb.GetHi().StoreArray((*[16]byte)(p[48:]))
		}
		archsimd.ClearAVXUpperBits()
	}
	if i < n {
		yuvToRGBARowScalar(dst[4*i:], y[i:], cb[i>>1:], cr[i>>1:], n-i, c)
	}
}

// convertLumaRow is ConvertLumaRow with AVX2, sixteen samples at a time.
// The part of a sum that comes from the chroma is made once for the two
// samples that share it.
func convertLumaRow(dst, y, cb, cr []byte, n int, c *YUVConv) {
	i := 0
	if hasAVX2 && n >= 16 && c.small() {
		dst, y = dst[:n], y[:n]
		cb, cr = cb[:(n+1)/2], cr[:(n+1)/2]
		cy, cuv := pair(c.A00, 0), pair(c.A01, c.A02)
		k := archsimd.BroadcastInt32x8(c.lumaConst())
		top := archsimd.BroadcastUint16x16(255)
		even := archsimd.LoadInt8x32Array(&evenBytes)
		var zero archsimd.Uint16x16
		for ; i+16 <= n; i += 16 {
			u, v := load8(cb[i>>1:]).ExtendLo8ToUint16(), load8(cr[i>>1:]).ExtendLo8ToUint16()
			t := twice(u, v).DotProductPairs(cuv).Add(k)
			y16 := archsimd.LoadUint8x16Array((*[16]byte)(y[i:])).ExtendToUint16()
			a := y16.InterleaveLoGrouped(zero).AsInt16x16().DotProductPairs(cy).Add(t.InterleaveLoGrouped(t))
			b := y16.InterleaveHiGrouped(zero).AsInt16x16().DotProductPairs(cy).Add(t.InterleaveHiGrouped(t))
			narrowHalves(a, b, ColorShift, top, even).StoreArray((*[16]byte)(dst[i:]))
		}
		archsimd.ClearAVXUpperBits()
	}
	if i < n {
		convertLumaRowScalar(dst[i:], y[i:], cb[i>>1:], cr[i>>1:], n-i, c)
	}
}

// convertChromaRow is ConvertChromaRow with AVX2, sixteen pairs at a time.
func convertChromaRow(dstCb, dstCr, cb, cr []byte, n int, c *YUVConv) {
	i := 0
	if hasAVX2 && n >= 16 && c.small() {
		dstCb, dstCr, cb, cr = dstCb[:n], dstCr[:n], cb[:n], cr[:n]
		c1, c2 := pair(c.A11, c.A12), pair(c.A21, c.A22)
		k1 := archsimd.BroadcastInt32x8(chromaConst(c.A11, c.A12))
		k2 := archsimd.BroadcastInt32x8(chromaConst(c.A21, c.A22))
		top := archsimd.BroadcastUint16x16(255)
		even := archsimd.LoadInt8x32Array(&evenBytes)
		for ; i+16 <= n; i += 16 {
			u := archsimd.LoadUint8x16Array((*[16]byte)(cb[i:])).ExtendToUint16()
			v := archsimd.LoadUint8x16Array((*[16]byte)(cr[i:])).ExtendToUint16()
			lo, hi := u.InterleaveLoGrouped(v).AsInt16x16(), u.InterleaveHiGrouped(v).AsInt16x16()
			narrowHalves(lo.DotProductPairs(c1).Add(k1), hi.DotProductPairs(c1).Add(k1), ColorShift, top, even).StoreArray((*[16]byte)(dstCb[i:]))
			narrowHalves(lo.DotProductPairs(c2).Add(k2), hi.DotProductPairs(c2).Add(k2), ColorShift, top, even).StoreArray((*[16]byte)(dstCr[i:]))
		}
		archsimd.ClearAVXUpperBits()
	}
	if i < n {
		convertChromaRowScalar(dstCb[i:], dstCr[i:], cb[i:], cr[i:], n-i, c)
	}
}
