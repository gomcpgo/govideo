//go:build goexperiment.simd && !purego

package kernels

import (
	"encoding/binary"
	"simd/archsimd"
)

// hasAVX2 is whether the vector kernels can run: they are written for AVX2,
// which every Intel Mac that runs a supported system has, and nearly every
// other machine made since 2015. Without it the scalar code runs.
var hasAVX2 = archsimd.X86.AVX2()

// Vector reports whether vector kernels run in this program: they are
// compiled in (GOEXPERIMENT=simd, no purego tag) and the processor has what
// they need.
func Vector() bool { return hasAVX2 }

// lowBytes4 gathers the low byte of each of four 32-bit lanes, and
// evenBytes the low byte of each 16-bit lane in each half of a 256-bit
// vector, into the low bytes; the rest is zero.
var (
	lowBytes4 = [16]int8{0, 4, 8, 12, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1}
	evenBytes = [32]int8{
		0, 2, 4, 6, 8, 10, 12, 14, -1, -1, -1, -1, -1, -1, -1, -1,
		0, 2, 4, 6, 8, 10, 12, 14, -1, -1, -1, -1, -1, -1, -1, -1,
	}
)

// narrow4 rounds four sums, clips them and returns them as four bytes.
func narrow4(r archsimd.Int32x4) uint32 {
	r = r.Add(archsimd.BroadcastInt32x4(filterRound)).ShiftAllRight(FilterShift)
	r = r.Max(archsimd.Int32x4{}).Min(archsimd.BroadcastInt32x4(255))
	return r.AsUint8x16().PermuteOrZero(archsimd.LoadInt8x16Array(&lowBytes4)).AsUint32x4().GetElem(0)
}

// resampleH is ResampleH with AVX2. Four output samples are made at a time:
// each is the sum of the products of source bytes and weights, eight or
// sixteen at a time, added in pairs to 32-bit lanes (VPMADDWD), and the four
// sets of lanes are added up side by side. The last group of eight of a
// filter is read whole, with the weights that are not its own cleared. A
// sample for which that would pass the end of the row or of the weights is
// left to the scalar code: the last few of a row.
func resampleH(dst, src []byte, start []int32, w []int16, taps int) {
	n := len(dst)
	start = start[:n]
	span := (taps + 7) &^ 7 // the weights read for one sample: whole groups of eight
	if !hasAVX2 || taps < 1 || n < 4 {
		resampleHScalar(dst, src, start, w, taps)
		return
	}
	mask := archsimd.LoadInt16x8Array(&tapMask[taps&7])
	mask16 := archsimd.BroadcastInt16x16(-1).SetHi(mask)
	need := 16 // the source bytes read for one sample
	if span > 16 {
		need = span + 8
	}
	i := 0
	for ; i+4 <= n; i += 4 {
		st0, st1, st2, st3 := int(start[i]), int(start[i+1]), int(start[i+2]), int(start[i+3])
		wi := i * taps
		if min(st0, st1, st2, st3) < 0 || max(st0, st1, st2, st3)+need > len(src) || wi+3*taps+span > len(w) {
			resampleHScalar(dst[i:i+4], src, start[i:i+4], w[wi:], taps)
			continue
		}
		var s0, s1, s2, s3 archsimd.Int32x4
		switch span {
		case 8:
			v0 := archsimd.LoadUint8x16Array((*[16]byte)(src[st0:])).ExtendLo8ToUint16().AsInt16x8()
			v1 := archsimd.LoadUint8x16Array((*[16]byte)(src[st1:])).ExtendLo8ToUint16().AsInt16x8()
			v2 := archsimd.LoadUint8x16Array((*[16]byte)(src[st2:])).ExtendLo8ToUint16().AsInt16x8()
			v3 := archsimd.LoadUint8x16Array((*[16]byte)(src[st3:])).ExtendLo8ToUint16().AsInt16x8()
			s0 = v0.DotProductPairs(archsimd.LoadInt16x8Array((*[8]int16)(w[wi:])).And(mask))
			s1 = v1.DotProductPairs(archsimd.LoadInt16x8Array((*[8]int16)(w[wi+taps:])).And(mask))
			s2 = v2.DotProductPairs(archsimd.LoadInt16x8Array((*[8]int16)(w[wi+2*taps:])).And(mask))
			s3 = v3.DotProductPairs(archsimd.LoadInt16x8Array((*[8]int16)(w[wi+3*taps:])).And(mask))
		case 16:
			v0 := archsimd.LoadUint8x16Array((*[16]byte)(src[st0:])).ExtendToUint16().AsInt16x16()
			v1 := archsimd.LoadUint8x16Array((*[16]byte)(src[st1:])).ExtendToUint16().AsInt16x16()
			v2 := archsimd.LoadUint8x16Array((*[16]byte)(src[st2:])).ExtendToUint16().AsInt16x16()
			v3 := archsimd.LoadUint8x16Array((*[16]byte)(src[st3:])).ExtendToUint16().AsInt16x16()
			d0 := v0.DotProductPairs(archsimd.LoadInt16x16Array((*[16]int16)(w[wi:])).And(mask16))
			d1 := v1.DotProductPairs(archsimd.LoadInt16x16Array((*[16]int16)(w[wi+taps:])).And(mask16))
			d2 := v2.DotProductPairs(archsimd.LoadInt16x16Array((*[16]int16)(w[wi+2*taps:])).And(mask16))
			d3 := v3.DotProductPairs(archsimd.LoadInt16x16Array((*[16]int16)(w[wi+3*taps:])).And(mask16))
			s0, s1 = d0.GetLo().Add(d0.GetHi()), d1.GetLo().Add(d1.GetHi())
			s2, s3 = d2.GetLo().Add(d2.GetHi()), d3.GetLo().Add(d3.GetHi())
		default:
			p0, p1, p2, p3 := src[st0:st0+need], src[st1:st1+need], src[st2:st2+need], src[st3:st3+need]
			w0, w1 := w[wi:wi+span], w[wi+taps:wi+taps+span]
			w2, w3 := w[wi+2*taps:wi+2*taps+span], w[wi+3*taps:wi+3*taps+span]
			g := 0
			for ; g < span-8; g += 8 {
				s0 = s0.Add(bytes8(p0[g:]).DotProductPairs(archsimd.LoadInt16x8(w0[g:])))
				s1 = s1.Add(bytes8(p1[g:]).DotProductPairs(archsimd.LoadInt16x8(w1[g:])))
				s2 = s2.Add(bytes8(p2[g:]).DotProductPairs(archsimd.LoadInt16x8(w2[g:])))
				s3 = s3.Add(bytes8(p3[g:]).DotProductPairs(archsimd.LoadInt16x8(w3[g:])))
			}
			s0 = s0.Add(bytes8(p0[g:]).DotProductPairs(archsimd.LoadInt16x8(w0[g:]).And(mask)))
			s1 = s1.Add(bytes8(p1[g:]).DotProductPairs(archsimd.LoadInt16x8(w1[g:]).And(mask)))
			s2 = s2.Add(bytes8(p2[g:]).DotProductPairs(archsimd.LoadInt16x8(w2[g:]).And(mask)))
			s3 = s3.Add(bytes8(p3[g:]).DotProductPairs(archsimd.LoadInt16x8(w3[g:]).And(mask)))
		}
		r := s0.ConcatAddPairs(s1).ConcatAddPairs(s2.ConcatAddPairs(s3))
		binary.LittleEndian.PutUint32(dst[i:], narrow4(r))
	}
	archsimd.ClearAVXUpperBits()
	if i < n {
		resampleHScalar(dst[i:], src, start[i:], w[i*taps:], taps)
	}
}

// bytes8 loads the first eight of sixteen bytes as eight 16-bit lanes.
func bytes8(p []byte) archsimd.Int16x8 {
	return archsimd.LoadUint8x16(p).ExtendLo8ToUint16().AsInt16x8()
}

// resampleV is ResampleV with AVX2: sixteen samples of a row at a time. The
// rows are taken two at a time, their samples side by side in 16-bit lanes,
// so that one VPMADDWD multiplies both by their weights and adds them. The
// sums are kept in two vectors of 32-bit lanes and never stored.
func resampleV(dst, src []byte, stride, width, start int, w []int16, acc []int32) {
	// Rows of no weight at either end are not read, as the scalar code
	// reads none of them.
	for len(w) > 0 && w[0] == 0 {
		w, start = w[1:], start+1
	}
	for len(w) > 0 && w[len(w)-1] == 0 {
		w = w[:len(w)-1]
	}
	if !hasAVX2 || width < 16 {
		resampleVScalar(dst, src, stride, width, start, w, acc)
		return
	}
	dst = dst[:width]
	round := archsimd.BroadcastInt32x8(filterRound)
	top := archsimd.BroadcastUint16x16(255)
	even := archsimd.LoadInt8x32Array(&evenBytes)
	x := 0
	for ; x+16 <= width; x += 16 {
		// a holds the sums of samples 0 to 3 and 8 to 11, b the others:
		// the order the instructions that put lanes side by side work in.
		a, b := round, round
		k := 0
		for ; k+2 <= len(w); k += 2 {
			c := archsimd.BroadcastInt32x8(int32(uint32(uint16(w[k])) | uint32(uint16(w[k+1]))<<16)).AsInt16x16()
			r0 := archsimd.LoadUint8x16(src[(start+k)*stride+x:]).ExtendToUint16()
			r1 := archsimd.LoadUint8x16(src[(start+k+1)*stride+x:]).ExtendToUint16()
			a = a.Add(r0.InterleaveLoGrouped(r1).AsInt16x16().DotProductPairs(c))
			b = b.Add(r0.InterleaveHiGrouped(r1).AsInt16x16().DotProductPairs(c))
		}
		if k < len(w) {
			c := archsimd.BroadcastInt32x8(int32(uint32(uint16(w[k])))).AsInt16x16()
			r0 := archsimd.LoadUint8x16(src[(start+k)*stride+x:]).ExtendToUint16()
			var none archsimd.Uint16x16
			a = a.Add(r0.InterleaveLoGrouped(none).AsInt16x16().DotProductPairs(c))
			b = b.Add(r0.InterleaveHiGrouped(none).AsInt16x16().DotProductPairs(c))
		}
		// Each sum to a byte, clipped: to 16 bits with saturation, which puts
		// the samples in order again, then the least of that and 255.
		p := a.ShiftAllRight(FilterShift).SaturateToUint16ConcatGrouped(b.ShiftAllRight(FilterShift)).Min(top)
		q := p.AsUint8x32().PermuteOrZeroGrouped(even)
		q.GetLo().AsUint64x2().InterleaveLo(q.GetHi().AsUint64x2()).AsUint8x16().Store(dst[x:])
	}
	archsimd.ClearAVXUpperBits()
	if x < width {
		resampleVScalar(dst[x:], src[x:], stride, width-x, start, w, acc)
	}
}
