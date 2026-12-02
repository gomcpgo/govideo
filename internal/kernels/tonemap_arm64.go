//go:build goexperiment.simd && !purego

package kernels

import (
	"encoding/binary"
	"simd/archsimd"
)

// The steps of ToneMapRow with NEON, four pixels at a time: the operations
// of the scalar steps in their order, on four lanes. Where the scalar code
// tests a pixel (a colour outside BT.709, a light above the curve) these
// work both answers out and take each lane's, and only when some lane of the
// four needs the rarer one. The pixels left over at the end of a block, at
// most three, go to the scalar step.
//
// NEON has no instruction that reads a table of this size, so the pieces of
// four lanes are loaded one by one. What costs on the way is a value passing
// between the vector registers and the general ones, so the four indices
// leave as one word, and each piece is loaded straight into a vector
// register: four numbers, the piece and the one after it, which is not used
// (and is why a table has two pieces more than can be read). The halves of
// the four pieces are then sorted into two vectors.

// curve4 gathers the pieces of a curve at four indices: their values at the
// start, and their rises.
func curve4(c *ToneCurve, k archsimd.Uint32x4) (a, d archsimd.Float32x4) {
	const mask = ToneCurveSize - 1
	w := k.TruncToUint16().ReshapeToUint64s().GetElem(0)
	v0 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w&mask):])).ToBits().ReshapeToUint64s()
	v1 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w>>16&mask):])).ToBits().ReshapeToUint64s()
	v2 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w>>32&mask):])).ToBits().ReshapeToUint64s()
	v3 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w>>48&mask):])).ToBits().ReshapeToUint64s()
	p, q := v0.InterleaveLo(v1).ReshapeToUint32s(), v2.InterleaveLo(v3).ReshapeToUint32s()
	return p.ConcatEven(q).BitsToFloat32(), p.ConcatOdd(q).BitsToFloat32()
}

// linear4 is curve4 for the other kind of table.
func linear4(c *ToneLinear, k archsimd.Int32x4) (a, d archsimd.Float32x4) {
	const mask = ToneLinearSize - 1
	w := k.ToBits().TruncToUint16().ReshapeToUint64s().GetElem(0)
	v0 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w&mask):])).ToBits().ReshapeToUint64s()
	v1 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w>>16&mask):])).ToBits().ReshapeToUint64s()
	v2 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w>>32&mask):])).ToBits().ReshapeToUint64s()
	v3 := archsimd.LoadFloat32x4Array((*[4]float32)(c[2*(w>>48&mask):])).ToBits().ReshapeToUint64s()
	p, q := v0.InterleaveLo(v1).ReshapeToUint32s(), v2.InterleaveLo(v3).ReshapeToUint32s()
	return p.ConcatEven(q).BitsToFloat32(), p.ConcatOdd(q).BitsToFloat32()
}

// curveAt reads a curve at four places in 0..1, as ToneCurve.at does at
// one. floor, low, base and scale are toneFloor, the mask of the bits below
// those that choose a piece, toneBase and what makes those low bits a
// fraction, in every lane; down is the shift that drops them.
func curveAt(c *ToneCurve, x, floor, scale archsimd.Float32x4, low, base archsimd.Uint32x4, down archsimd.Int32x4) archsimd.Float32x4 {
	b := x.Add(floor).ToBits()
	a, d := curve4(c, b.Shift(down).Sub(base))
	return a.Add(d.Mul(b.And(low).BitsToInt32().ConvertToFloat32().Mul(scale)))
}

// chromaTwice returns two samples as four lanes, each sample twice: the
// chroma of four pixels of a 4:2:0 row.
func chromaTwice(c *[2]uint16) archsimd.Float32x4 {
	v := archsimd.BroadcastUint32x4(uint32(c[0]) | uint32(c[1])<<16).ReshapeToUint16s()
	return v.InterleaveLo(v).ExtendLo4ToUint32().ConvertToFloat32()
}

// clipBytes4 returns four numbers as four bytes, each clipped to 0..255.
func clipBytes4(v archsimd.Int32x4) uint32 {
	return v.SaturateToUint16().SaturateToUint8().ReshapeToUint32s().GetElem(0)
}

func toneLight(rs, gs, bs []float32, y, cb, cr []uint16, t *ToneMap) {
	gs, bs, y = gs[:len(rs)], bs[:len(rs)], y[:len(rs)]
	var (
		zero archsimd.Float32x4
		one  = archsimd.BroadcastFloat32x4(1)
		mid  = archsimd.BroadcastFloat32x4(32768)
		yoff = archsimd.BroadcastFloat32x4(t.YOff)
		ymul = archsimd.BroadcastFloat32x4(t.YMul)
		rcr  = archsimd.BroadcastFloat32x4(t.RCr)
		gcb  = archsimd.BroadcastFloat32x4(t.GCb)
		gcr  = archsimd.BroadcastFloat32x4(t.GCr)
		bcb  = archsimd.BroadcastFloat32x4(t.BCb)
		size = archsimd.BroadcastFloat32x4(ToneLinearSize)
		last = archsimd.BroadcastInt32x4(ToneLinearSize - 1)
		m0   = archsimd.BroadcastFloat32x4(t.M[0])
		m1   = archsimd.BroadcastFloat32x4(t.M[1])
		m2   = archsimd.BroadcastFloat32x4(t.M[2])
		m3   = archsimd.BroadcastFloat32x4(t.M[3])
		m4   = archsimd.BroadcastFloat32x4(t.M[4])
		m5   = archsimd.BroadcastFloat32x4(t.M[5])
		m6   = archsimd.BroadcastFloat32x4(t.M[6])
		m7   = archsimd.BroadcastFloat32x4(t.M[7])
		m8   = archsimd.BroadcastFloat32x4(t.M[8])
	)
	for len(rs) >= 4 && len(gs) >= 4 && len(bs) >= 4 && len(y) >= 4 && len(cb) >= 2 && len(cr) >= 2 {
		ys := (*[4]uint16)(y)
		u := chromaTwice((*[2]uint16)(cb)).Sub(mid)
		v := chromaTwice((*[2]uint16)(cr)).Sub(mid)
		l := archsimd.BroadcastUint64x2(uint64(ys[0]) | uint64(ys[1])<<16 | uint64(ys[2])<<32 | uint64(ys[3])<<48).
			ReshapeToUint16s().ExtendLo4ToUint32().ConvertToFloat32().Sub(yoff).Mul(ymul)

		xr := l.Add(rcr.Mul(v)).Max(zero).Min(one).Mul(size)
		xg := l.Add(gcb.Mul(u).Add(gcr.Mul(v))).Max(zero).Min(one).Mul(size)
		xb := l.Add(bcb.Mul(u)).Max(zero).Min(one).Mul(size)
		kr, kg, kb := xr.ConvertToInt32().Min(last), xg.ConvertToInt32().Min(last), xb.ConvertToInt32().Min(last)
		a, d := linear4(&t.Linear, kr)
		sr := a.Add(d.Mul(xr.Sub(kr.ConvertToFloat32())))
		a, d = linear4(&t.Linear, kg)
		sg := a.Add(d.Mul(xg.Sub(kg.ConvertToFloat32())))
		a, d = linear4(&t.Linear, kb)
		sb := a.Add(d.Mul(xb.Sub(kb.ConvertToFloat32())))

		m0.Mul(sr).Add(m1.Mul(sg)).Add(m2.Mul(sb)).StoreArray((*[4]float32)(rs))
		m3.Mul(sr).Add(m4.Mul(sg)).Add(m5.Mul(sb)).StoreArray((*[4]float32)(gs))
		m6.Mul(sr).Add(m7.Mul(sg)).Add(m8.Mul(sb)).StoreArray((*[4]float32)(bs))
		rs, gs, bs, y, cb, cr = rs[4:], gs[4:], bs[4:], y[4:], cb[2:], cr[2:]
	}
	if len(rs) > 0 {
		toneLightScalar(rs, gs, bs, y, cb, cr, t)
	}
}

func toneDisplay(rs, gs, bs []float32, t *ToneMap) {
	gs, bs = gs[:len(rs)], bs[:len(rs)]
	var (
		zero  archsimd.Float32x4
		one   = archsimd.BroadcastFloat32x4(1)
		wr    = archsimd.BroadcastFloat32x4(t.WR)
		wg    = archsimd.BroadcastFloat32x4(t.WG)
		wb    = archsimd.BroadcastFloat32x4(t.WB)
		floor = archsimd.BroadcastFloat32x4(toneFloor)
		scale = archsimd.BroadcastFloat32x4(1.0 / (1 << toneFracBits))
		low   = archsimd.BroadcastUint32x4(1<<toneFracBits - 1)
		base  = archsimd.BroadcastUint32x4(toneBase)
		down  = archsimd.BroadcastInt32x4(-toneFracBits)
	)
	for len(rs) >= 4 && len(gs) >= 4 && len(bs) >= 4 {
		rp, gp, bp := (*[4]float32)(rs), (*[4]float32)(gs), (*[4]float32)(bs)
		rs, gs, bs = rs[4:], gs[4:], bs[4:]
		r, g, b := archsimd.LoadFloat32x4Array(rp), archsimd.LoadFloat32x4Array(gp), archsimd.LoadFloat32x4Array(bp)
		lum := wr.Mul(r).Add(wg.Mul(g)).Add(wb.Mul(b)).Max(zero)
		lo := r.Min(g).Min(b)
		out := lo.ReduceMin() < 0
		if out {
			in := lo.GreaterEqual(zero)
			k := lum.Div(lum.Sub(lo))
			r = r.IfElse(in, lum.Add(k.Mul(r.Sub(lum))))
			g = g.IfElse(in, lum.Add(k.Mul(g.Sub(lum))))
			b = b.IfElse(in, lum.Add(k.Mul(b.Sub(lum))))
		}
		if t.HLG {
			f := curveAt(&t.OOTF, lum.Min(one), floor, scale, low, base, down)
			r, g, b = r.Mul(f), g.Mul(f), b.Mul(f)
		} else if !out {
			continue
		}
		r.StoreArray(rp)
		g.StoreArray(gp)
		b.StoreArray(bp)
	}
	if len(rs) > 0 {
		toneDisplayScalar(rs, gs, bs, t)
	}
}

func toneGain(rs, gs, bs []float32, t *ToneMap) {
	gs, bs = gs[:len(rs)], bs[:len(rs)]
	var (
		zero  archsimd.Float32x4
		one   = archsimd.BroadcastFloat32x4(1)
		floor = archsimd.BroadcastFloat32x4(toneFloor)
		scale = archsimd.BroadcastFloat32x4(1.0 / (1 << toneFracBits))
		low   = archsimd.BroadcastUint32x4(1<<toneFracBits - 1)
		base  = archsimd.BroadcastUint32x4(toneBase)
		down  = archsimd.BroadcastInt32x4(-toneFracBits)
	)
	for len(rs) >= 4 && len(gs) >= 4 && len(bs) >= 4 {
		rp, gp, bp := (*[4]float32)(rs), (*[4]float32)(gs), (*[4]float32)(bs)
		rs, gs, bs = rs[4:], gs[4:], bs[4:]
		r, g, b := archsimd.LoadFloat32x4Array(rp), archsimd.LoadFloat32x4Array(gp), archsimd.LoadFloat32x4Array(bp)
		m := r.Max(g).Max(b).Max(zero)
		gain := curveAt(&t.Gain, m.Min(one), floor, scale, low, base, down)
		if m.ReduceMax() >= 1 {
			gain = gain.IfElse(m.Less(one), one.Div(m))
		}
		r.Mul(gain).StoreArray(rp)
		g.Mul(gain).StoreArray(gp)
		b.Mul(gain).StoreArray(bp)
	}
	if len(rs) > 0 {
		toneGainScalar(rs, gs, bs, t)
	}
}

func toneEncode(dstY []byte, pb, pr []float32, rs, gs, bs []float32, t *ToneMap) {
	n := len(dstY)
	pb, pr, rs, gs, bs = pb[:n], pr[:n], rs[:n], gs[:n], bs[:n]
	var (
		zero  archsimd.Float32x4
		one   = archsimd.BroadcastFloat32x4(1)
		yr    = archsimd.BroadcastFloat32x4(t.YR)
		yg    = archsimd.BroadcastFloat32x4(t.YG)
		yb    = archsimd.BroadcastFloat32x4(t.YB)
		black = archsimd.BroadcastFloat32x4(16.5)
		unit  = archsimd.BroadcastFloat32x4(1.0 / 219)
		pbmul = archsimd.BroadcastFloat32x4(t.PbMul)
		prmul = archsimd.BroadcastFloat32x4(t.PrMul)
		floor = archsimd.BroadcastFloat32x4(toneFloor)
		scale = archsimd.BroadcastFloat32x4(1.0 / (1 << toneFracBits))
		low   = archsimd.BroadcastUint32x4(1<<toneFracBits - 1)
		base  = archsimd.BroadcastUint32x4(toneBase)
		down  = archsimd.BroadcastInt32x4(-toneFracBits)
	)
	for len(dstY) >= 4 && len(pb) >= 4 && len(pr) >= 4 && len(rs) >= 4 && len(gs) >= 4 && len(bs) >= 4 {
		r := curveAt(&t.Gamma, archsimd.LoadFloat32x4Array((*[4]float32)(rs)).Max(zero).Min(one), floor, scale, low, base, down)
		g := curveAt(&t.Gamma, archsimd.LoadFloat32x4Array((*[4]float32)(gs)).Max(zero).Min(one), floor, scale, low, base, down)
		b := curveAt(&t.Gamma, archsimd.LoadFloat32x4Array((*[4]float32)(bs)).Max(zero).Min(one), floor, scale, low, base, down)
		luma := yr.Mul(r).Add(yg.Mul(g)).Add(yb.Mul(b))
		binary.LittleEndian.PutUint32(dstY, clipBytes4(black.Add(luma).ConvertToInt32()))
		luma = luma.Mul(unit)
		b.Sub(luma).Mul(pbmul).StoreArray((*[4]float32)(pb))
		r.Sub(luma).Mul(prmul).StoreArray((*[4]float32)(pr))
		dstY, pb, pr, rs, gs, bs = dstY[4:], pb[4:], pr[4:], rs[4:], gs[4:], bs[4:]
	}
	if len(dstY) > 0 {
		toneEncodeScalar(dstY, pb, pr, rs, gs, bs, t)
	}
}

// toneMapChromaRow is ToneMapChromaRow with NEON, four samples at a time.
func toneMapChromaRow(dstCb, dstCr []byte, pb0, pr0, pb1, pr1 []float32, w int) {
	quarter := archsimd.BroadcastFloat32x4(0.25)
	grey := archsimd.BroadcastFloat32x4(128.5)
	i := 0
	for ; 2*i+8 <= w; i += 4 {
		binary.LittleEndian.PutUint32(dstCb[i:], clipBytes4(block4((*[8]float32)(pb0[2*i:]), (*[8]float32)(pb1[2*i:]), quarter, grey)))
		binary.LittleEndian.PutUint32(dstCr[i:], clipBytes4(block4((*[8]float32)(pr0[2*i:]), (*[8]float32)(pr1[2*i:]), quarter, grey)))
	}
	if 2*i < w {
		toneMapChromaRowScalar(dstCb[i:], dstCr[i:], pb0[2*i:], pr0[2*i:], pb1[2*i:], pr1[2*i:], w-2*i)
	}
}

// block4 averages four 2x2 blocks of two rows of eight colour differences
// and returns the chroma samples, unclipped.
func block4(p0, p1 *[8]float32, quarter, grey archsimd.Float32x4) archsimd.Int32x4 {
	s0 := archsimd.LoadFloat32x4Array((*[4]float32)(p0[:4])).ConcatAddPairs(archsimd.LoadFloat32x4Array((*[4]float32)(p0[4:])))
	s1 := archsimd.LoadFloat32x4Array((*[4]float32)(p1[:4])).ConcatAddPairs(archsimd.LoadFloat32x4Array((*[4]float32)(p1[4:])))
	return grey.Add(quarter.Mul(s0.Add(s1))).ConvertToInt32()
}
