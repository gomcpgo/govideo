//go:build goexperiment.simd && !purego

package kernels

import (
	"encoding/binary"
	"simd/archsimd"
)

// The steps of ToneMapRow with AVX2, eight pixels at a time: the operations
// of the scalar steps in their order, on eight lanes. Where the scalar code
// tests a pixel (a colour outside BT.709, a light above the curve) these
// work both answers out and take each lane's, and only when some lane of the
// eight needs the rarer one. The pixels left over at the end of a block, at
// most seven, go to the scalar step.
//
// The pieces of eight lanes are loaded one by one (AVX2 has an instruction
// that gathers them, and archsimd has not). The eight indices leave the
// vector as two words, and each piece is loaded straight into a vector
// register: four numbers, the piece and the one after it, which is not used
// (and is why a table has two pieces more than can be read). The halves of
// the eight pieces are then sorted into two vectors.

// lowWords gathers the low 16 bits of each 32-bit lane in each half of a
// 256-bit vector into the low eight bytes of that half.
var lowWords = [32]int8{
	0, 1, 4, 5, 8, 9, 12, 13, -1, -1, -1, -1, -1, -1, -1, -1,
	0, 1, 4, 5, 8, 9, 12, 13, -1, -1, -1, -1, -1, -1, -1, -1,
}

// curve8 gathers the pieces of a curve at eight indices: their values at the
// start, and their rises. words is lowWords.
func curve8(c *ToneCurve, k archsimd.Uint32x8, words archsimd.Int8x32) (a, d archsimd.Float32x8) {
	const mask = ToneCurveSize - 1
	w := k.AsUint8x32().PermuteOrZeroGrouped(words).AsUint64x4()
	w0, w1 := w.GetLo().GetElem(0), w.GetHi().GetElem(0)
	v0 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w0&mask):])).AsUint64x2()
	v1 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w0>>16&mask):])).AsUint64x2()
	v2 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w0>>32&mask):])).AsUint64x2()
	v3 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w0>>48&mask):])).AsUint64x2()
	v4 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w1&mask):])).AsUint64x2()
	v5 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w1>>16&mask):])).AsUint64x2()
	v6 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w1>>32&mask):])).AsUint64x2()
	v7 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w1>>48&mask):])).AsUint64x2()
	// Pieces 0, 1, 4 and 5 in one vector and 2, 3, 6 and 7 in another, so
	// that taking their halves in turn puts the lanes in order.
	x := archsimd.Uint64x4{}.SetLo(v0.InterleaveLo(v1)).SetHi(v4.InterleaveLo(v5)).AsFloat32x8()
	y := archsimd.Uint64x4{}.SetLo(v2.InterleaveLo(v3)).SetHi(v6.InterleaveLo(v7)).AsFloat32x8()
	return x.ConcatPermuteScalarsGrouped(0, 2, 4, 6, y), x.ConcatPermuteScalarsGrouped(1, 3, 5, 7, y)
}

// linear8 is curve8 for the other kind of table.
func linear8(c *ToneLinear, k archsimd.Int32x8, words archsimd.Int8x32) (a, d archsimd.Float32x8) {
	const mask = ToneLinearSize - 1
	w := k.AsUint8x32().PermuteOrZeroGrouped(words).AsUint64x4()
	w0, w1 := w.GetLo().GetElem(0), w.GetHi().GetElem(0)
	v0 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w0&mask):])).AsUint64x2()
	v1 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w0>>16&mask):])).AsUint64x2()
	v2 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w0>>32&mask):])).AsUint64x2()
	v3 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w0>>48&mask):])).AsUint64x2()
	v4 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w1&mask):])).AsUint64x2()
	v5 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w1>>16&mask):])).AsUint64x2()
	v6 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w1>>32&mask):])).AsUint64x2()
	v7 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w1>>48&mask):])).AsUint64x2()
	x := archsimd.Uint64x4{}.SetLo(v0.InterleaveLo(v1)).SetHi(v4.InterleaveLo(v5)).AsFloat32x8()
	y := archsimd.Uint64x4{}.SetLo(v2.InterleaveLo(v3)).SetHi(v6.InterleaveLo(v7)).AsFloat32x8()
	return x.ConcatPermuteScalarsGrouped(0, 2, 4, 6, y), x.ConcatPermuteScalarsGrouped(1, 3, 5, 7, y)
}

// curveAt reads a curve at eight places in 0..1, as ToneCurve.at does at
// one. floor, low, base and scale are toneFloor, the mask of the bits below
// those that choose a piece, toneBase and what makes those low bits a
// fraction, in every lane; words is lowWords.
func curveAt(c *ToneCurve, x, floor, scale archsimd.Float32x8, low, base archsimd.Uint32x8, words archsimd.Int8x32) archsimd.Float32x8 {
	b := x.Add(floor).AsUint32x8()
	a, d := curve8(c, b.ShiftAllRight(toneFracBits).Sub(base), words)
	return a.Add(d.Mul(b.And(low).AsInt32x8().ConvertToFloat32().Mul(scale)))
}

// chromaTwice returns four samples as eight lanes, each sample twice: the
// chroma of eight pixels of a 4:2:0 row.
func chromaTwice(c *[4]uint16) archsimd.Float32x8 {
	v := archsimd.BroadcastUint64x2(uint64(c[0]) | uint64(c[1])<<16 | uint64(c[2])<<32 | uint64(c[3])<<48).AsUint16x8()
	return v.InterleaveLo(v).ExtendToUint32().AsInt32x8().ConvertToFloat32()
}

func toneLight(rs, gs, bs []float32, y, cb, cr []uint16, t *ToneMap) {
	if !hasAVX2 {
		toneLightScalar(rs, gs, bs, y, cb, cr, t)
		return
	}
	gs, bs, y = gs[:len(rs)], bs[:len(rs)], y[:len(rs)]
	var (
		zero  archsimd.Float32x8
		one   = archsimd.BroadcastFloat32x8(1)
		mid   = archsimd.BroadcastFloat32x8(32768)
		yoff  = archsimd.BroadcastFloat32x8(t.YOff)
		ymul  = archsimd.BroadcastFloat32x8(t.YMul)
		rcr   = archsimd.BroadcastFloat32x8(t.RCr)
		gcb   = archsimd.BroadcastFloat32x8(t.GCb)
		gcr   = archsimd.BroadcastFloat32x8(t.GCr)
		bcb   = archsimd.BroadcastFloat32x8(t.BCb)
		size  = archsimd.BroadcastFloat32x8(ToneLinearSize)
		last  = archsimd.BroadcastInt32x8(ToneLinearSize - 1)
		m0    = archsimd.BroadcastFloat32x8(t.M[0])
		m1    = archsimd.BroadcastFloat32x8(t.M[1])
		m2    = archsimd.BroadcastFloat32x8(t.M[2])
		m3    = archsimd.BroadcastFloat32x8(t.M[3])
		m4    = archsimd.BroadcastFloat32x8(t.M[4])
		m5    = archsimd.BroadcastFloat32x8(t.M[5])
		m6    = archsimd.BroadcastFloat32x8(t.M[6])
		m7    = archsimd.BroadcastFloat32x8(t.M[7])
		m8    = archsimd.BroadcastFloat32x8(t.M[8])
		words = archsimd.LoadInt8x32Array(&lowWords)
	)
	for len(rs) >= 8 && len(gs) >= 8 && len(bs) >= 8 && len(y) >= 8 && len(cb) >= 4 && len(cr) >= 4 {
		u := chromaTwice((*[4]uint16)(cb)).Sub(mid)
		v := chromaTwice((*[4]uint16)(cr)).Sub(mid)
		l := archsimd.LoadUint16x8Array((*[8]uint16)(y)).ExtendToUint32().AsInt32x8().ConvertToFloat32().Sub(yoff).Mul(ymul)

		xr := l.Add(rcr.Mul(v)).Max(zero).Min(one).Mul(size)
		xg := l.Add(gcb.Mul(u).Add(gcr.Mul(v))).Max(zero).Min(one).Mul(size)
		xb := l.Add(bcb.Mul(u)).Max(zero).Min(one).Mul(size)
		kr, kg, kb := xr.ConvertToInt32().Min(last), xg.ConvertToInt32().Min(last), xb.ConvertToInt32().Min(last)
		a, d := linear8(&t.Linear, kr, words)
		sr := a.Add(d.Mul(xr.Sub(kr.ConvertToFloat32())))
		a, d = linear8(&t.Linear, kg, words)
		sg := a.Add(d.Mul(xg.Sub(kg.ConvertToFloat32())))
		a, d = linear8(&t.Linear, kb, words)
		sb := a.Add(d.Mul(xb.Sub(kb.ConvertToFloat32())))

		m0.Mul(sr).Add(m1.Mul(sg)).Add(m2.Mul(sb)).StoreArray((*[8]float32)(rs))
		m3.Mul(sr).Add(m4.Mul(sg)).Add(m5.Mul(sb)).StoreArray((*[8]float32)(gs))
		m6.Mul(sr).Add(m7.Mul(sg)).Add(m8.Mul(sb)).StoreArray((*[8]float32)(bs))
		rs, gs, bs, y, cb, cr = rs[8:], gs[8:], bs[8:], y[8:], cb[4:], cr[4:]
	}
	archsimd.ClearAVXUpperBits()
	if len(rs) > 0 {
		toneLightScalar(rs, gs, bs, y, cb, cr, t)
	}
}

func toneDisplay(rs, gs, bs []float32, t *ToneMap) {
	if !hasAVX2 {
		toneDisplayScalar(rs, gs, bs, t)
		return
	}
	gs, bs = gs[:len(rs)], bs[:len(rs)]
	var (
		zero  archsimd.Float32x8
		one   = archsimd.BroadcastFloat32x8(1)
		wr    = archsimd.BroadcastFloat32x8(t.WR)
		wg    = archsimd.BroadcastFloat32x8(t.WG)
		wb    = archsimd.BroadcastFloat32x8(t.WB)
		floor = archsimd.BroadcastFloat32x8(toneFloor)
		scale = archsimd.BroadcastFloat32x8(1.0 / (1 << toneFracBits))
		low   = archsimd.BroadcastUint32x8(1<<toneFracBits - 1)
		base  = archsimd.BroadcastUint32x8(toneBase)
		words = archsimd.LoadInt8x32Array(&lowWords)
	)
	for len(rs) >= 8 && len(gs) >= 8 && len(bs) >= 8 {
		rp, gp, bp := (*[8]float32)(rs), (*[8]float32)(gs), (*[8]float32)(bs)
		rs, gs, bs = rs[8:], gs[8:], bs[8:]
		r, g, b := archsimd.LoadFloat32x8Array(rp), archsimd.LoadFloat32x8Array(gp), archsimd.LoadFloat32x8Array(bp)
		lum := wr.Mul(r).Add(wg.Mul(g)).Add(wb.Mul(b)).Max(zero)
		lo := r.Min(g).Min(b)
		out := lo.Less(zero)
		some := out.ToBits() != 0
		if some {
			k := lum.Div(lum.Sub(lo))
			r = lum.Add(k.Mul(r.Sub(lum))).IfElse(out, r)
			g = lum.Add(k.Mul(g.Sub(lum))).IfElse(out, g)
			b = lum.Add(k.Mul(b.Sub(lum))).IfElse(out, b)
		}
		if t.HLG {
			f := curveAt(&t.OOTF, lum.Min(one), floor, scale, low, base, words)
			r, g, b = r.Mul(f), g.Mul(f), b.Mul(f)
		} else if !some {
			continue
		}
		r.StoreArray(rp)
		g.StoreArray(gp)
		b.StoreArray(bp)
	}
	archsimd.ClearAVXUpperBits()
	if len(rs) > 0 {
		toneDisplayScalar(rs, gs, bs, t)
	}
}

func toneGain(rs, gs, bs []float32, t *ToneMap) {
	if !hasAVX2 {
		toneGainScalar(rs, gs, bs, t)
		return
	}
	gs, bs = gs[:len(rs)], bs[:len(rs)]
	var (
		zero  archsimd.Float32x8
		one   = archsimd.BroadcastFloat32x8(1)
		floor = archsimd.BroadcastFloat32x8(toneFloor)
		scale = archsimd.BroadcastFloat32x8(1.0 / (1 << toneFracBits))
		low   = archsimd.BroadcastUint32x8(1<<toneFracBits - 1)
		base  = archsimd.BroadcastUint32x8(toneBase)
		words = archsimd.LoadInt8x32Array(&lowWords)
	)
	for len(rs) >= 8 && len(gs) >= 8 && len(bs) >= 8 {
		rp, gp, bp := (*[8]float32)(rs), (*[8]float32)(gs), (*[8]float32)(bs)
		rs, gs, bs = rs[8:], gs[8:], bs[8:]
		r, g, b := archsimd.LoadFloat32x8Array(rp), archsimd.LoadFloat32x8Array(gp), archsimd.LoadFloat32x8Array(bp)
		m := r.Max(g).Max(b).Max(zero)
		gain := curveAt(&t.Gain, m.Min(one), floor, scale, low, base, words)
		if over := m.GreaterEqual(one); over.ToBits() != 0 {
			gain = one.Div(m).IfElse(over, gain)
		}
		r.Mul(gain).StoreArray(rp)
		g.Mul(gain).StoreArray(gp)
		b.Mul(gain).StoreArray(bp)
	}
	archsimd.ClearAVXUpperBits()
	if len(rs) > 0 {
		toneGainScalar(rs, gs, bs, t)
	}
}

func toneEncode(dstY []byte, pb, pr []float32, rs, gs, bs []float32, t *ToneMap) {
	if !hasAVX2 {
		toneEncodeScalar(dstY, pb, pr, rs, gs, bs, t)
		return
	}
	n := len(dstY)
	pb, pr, rs, gs, bs = pb[:n], pr[:n], rs[:n], gs[:n], bs[:n]
	var (
		zero  archsimd.Float32x8
		one   = archsimd.BroadcastFloat32x8(1)
		yr    = archsimd.BroadcastFloat32x8(t.YR)
		yg    = archsimd.BroadcastFloat32x8(t.YG)
		yb    = archsimd.BroadcastFloat32x8(t.YB)
		black = archsimd.BroadcastFloat32x8(16.5)
		unit  = archsimd.BroadcastFloat32x8(1.0 / 219)
		pbmul = archsimd.BroadcastFloat32x8(t.PbMul)
		prmul = archsimd.BroadcastFloat32x8(t.PrMul)
		floor = archsimd.BroadcastFloat32x8(toneFloor)
		scale = archsimd.BroadcastFloat32x8(1.0 / (1 << toneFracBits))
		low   = archsimd.BroadcastUint32x8(1<<toneFracBits - 1)
		base  = archsimd.BroadcastUint32x8(toneBase)
		words = archsimd.LoadInt8x32Array(&lowWords)
		top   = archsimd.BroadcastUint16x16(255)
		even  = archsimd.LoadInt8x32Array(&evenBytes)
	)
	for len(dstY) >= 8 && len(pb) >= 8 && len(pr) >= 8 && len(rs) >= 8 && len(gs) >= 8 && len(bs) >= 8 {
		r := curveAt(&t.Gamma, archsimd.LoadFloat32x8Array((*[8]float32)(rs)).Max(zero).Min(one), floor, scale, low, base, words)
		g := curveAt(&t.Gamma, archsimd.LoadFloat32x8Array((*[8]float32)(gs)).Max(zero).Min(one), floor, scale, low, base, words)
		b := curveAt(&t.Gamma, archsimd.LoadFloat32x8Array((*[8]float32)(bs)).Max(zero).Min(one), floor, scale, low, base, words)
		luma := yr.Mul(r).Add(yg.Mul(g)).Add(yb.Mul(b))
		// To bytes, clipped: to 16 bits with saturation, the least of
		// that and 255, and the low byte of each; four to each half.
		v := black.Add(luma).ConvertToInt32()
		p := v.SaturateToUint16ConcatGrouped(v).Min(top).AsUint8x32().PermuteOrZeroGrouped(even)
		binary.LittleEndian.PutUint32(dstY, p.GetLo().AsUint32x4().GetElem(0))
		binary.LittleEndian.PutUint32(dstY[4:], p.GetHi().AsUint32x4().GetElem(0))
		luma = luma.Mul(unit)
		b.Sub(luma).Mul(pbmul).StoreArray((*[8]float32)(pb))
		r.Sub(luma).Mul(prmul).StoreArray((*[8]float32)(pr))
		dstY, pb, pr, rs, gs, bs = dstY[8:], pb[8:], pr[8:], rs[8:], gs[8:], bs[8:]
	}
	archsimd.ClearAVXUpperBits()
	if len(dstY) > 0 {
		toneEncodeScalar(dstY, pb, pr, rs, gs, bs, t)
	}
}

// toneMapChromaRow is ToneMapChromaRow with 128-bit vectors, four samples at
// a time.
func toneMapChromaRow(dstCb, dstCr []byte, pb0, pr0, pb1, pr1 []float32, w int) {
	if !hasAVX2 {
		toneMapChromaRowScalar(dstCb, dstCr, pb0, pr0, pb1, pr1, w)
		return
	}
	quarter := archsimd.BroadcastFloat32x4(0.25)
	grey := archsimd.BroadcastFloat32x4(128.5)
	top := archsimd.BroadcastInt32x4(255)
	low := archsimd.LoadInt8x16Array(&lowBytes4)
	// The slices are shortened as they are read: with an index, a check of
	// each of the six was left in the loop, and they cost more than the
	// arithmetic (SPEC §14.1).
	b0, r0, b1, r1 := pb0[:w], pr0[:w], pb1[:w], pr1[:w]
	cb, cr := dstCb, dstCr
	for len(b0) >= 8 && len(r0) >= 8 && len(b1) >= 8 && len(r1) >= 8 && len(cb) >= 4 && len(cr) >= 4 {
		binary.LittleEndian.PutUint32(cb, block4((*[8]float32)(b0), (*[8]float32)(b1), quarter, grey, top, low))
		binary.LittleEndian.PutUint32(cr, block4((*[8]float32)(r0), (*[8]float32)(r1), quarter, grey, top, low))
		b0, r0, b1, r1, cb, cr = b0[8:], r0[8:], b1[8:], r1[8:], cb[4:], cr[4:]
	}
	if len(b0) > 0 {
		toneMapChromaRowScalar(cb, cr, b0, r0, b1, r1, len(b0))
	}
}

// block4 averages four 2x2 blocks of two rows of eight colour differences
// and returns the chroma samples as four bytes.
func block4(p0, p1 *[8]float32, quarter, grey archsimd.Float32x4, top archsimd.Int32x4, low archsimd.Int8x16) uint32 {
	s0 := archsimd.LoadFloat32x4Array((*[4]float32)(p0[:4])).ConcatAddPairs(archsimd.LoadFloat32x4Array((*[4]float32)(p0[4:])))
	s1 := archsimd.LoadFloat32x4Array((*[4]float32)(p1[:4])).ConcatAddPairs(archsimd.LoadFloat32x4Array((*[4]float32)(p1[4:])))
	v := grey.Add(quarter.Mul(s0.Add(s1))).ConvertToInt32().Max(archsimd.Int32x4{}).Min(top)
	return v.AsUint8x16().PermuteOrZero(low).AsUint32x4().GetElem(0)
}
