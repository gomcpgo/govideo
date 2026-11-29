//go:build goexperiment.simd && !purego

package kernels

import (
	"encoding/binary"
	"simd/archsimd"
)

// Vector reports whether vector kernels run in this program: they are
// compiled in (GOEXPERIMENT=simd, no purego tag) and the processor has what
// they need. Every arm64 processor has NEON.
func Vector() bool { return true }

// bytes8 loads eight bytes as eight 16-bit lanes.
func bytes8(p []byte) archsimd.Int16x8 {
	return archsimd.BroadcastUint64x2(binary.LittleEndian.Uint64(p)).ReshapeToUint8s().ExtendLo8ToUint16().BitsToInt16()
}

// dot8 multiplies eight samples by eight weights and returns the products
// added in pairs four apart, in 32 bits.
func dot8(v, x archsimd.Int16x8) archsimd.Int32x4 {
	return v.MulWidenLo(x).Add(v.HiToLo().MulWidenLo(x.HiToLo()))
}

// narrow4 rounds four sums, clips them and returns them as four bytes.
// round is filterRound in every lane and down is -FilterShift, the shift as
// a vector: both are made before the loop, because ShiftAllRight makes its
// vector at every use.
func narrow4(r, round, down archsimd.Int32x4) uint32 {
	r = r.Add(round).Shift(down)
	return r.SaturateToUint16().SaturateToUint8().ReshapeToUint32s().GetElem(0)
}

// resampleH is ResampleH with NEON. Four output samples are made at a time:
// each is the sum of the products of eight source bytes and eight weights at
// a time, taken in four 32-bit lanes, and the four sets of lanes are added up
// side by side. The last group of eight of a filter is read whole, with the
// weights that are not its own cleared. A sample for which that would pass
// the end of the row or of the weights is left to the scalar code: the last
// few of a row.
//
// Filters of up to eight and up to sixteen taps, which are those of every
// change of size down to about a quarter, have loops of their own that read
// sixteen source bytes at once.
func resampleH(dst, src []byte, start []int32, w []int16, taps int) {
	n := len(dst)
	start = start[:n]
	span := (taps + 7) &^ 7 // the weights read for one sample: whole groups of eight
	if taps < 1 || n < 4 {
		resampleHScalar(dst, src, start, w, taps)
		return
	}
	mask := archsimd.LoadInt16x8(tapMask[taps&7][:])
	need := max(span, 16) // the source bytes read for one sample
	round := archsimd.BroadcastInt32x4(filterRound)
	down := archsimd.BroadcastInt32x4(-FilterShift)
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
			v0 := archsimd.LoadUint8x16Array((*[16]byte)(src[st0:])).ExtendLo8ToUint16().BitsToInt16()
			v1 := archsimd.LoadUint8x16Array((*[16]byte)(src[st1:])).ExtendLo8ToUint16().BitsToInt16()
			v2 := archsimd.LoadUint8x16Array((*[16]byte)(src[st2:])).ExtendLo8ToUint16().BitsToInt16()
			v3 := archsimd.LoadUint8x16Array((*[16]byte)(src[st3:])).ExtendLo8ToUint16().BitsToInt16()
			s0 = dot8(v0, archsimd.LoadInt16x8Array((*[8]int16)(w[wi:])).And(mask))
			s1 = dot8(v1, archsimd.LoadInt16x8Array((*[8]int16)(w[wi+taps:])).And(mask))
			s2 = dot8(v2, archsimd.LoadInt16x8Array((*[8]int16)(w[wi+2*taps:])).And(mask))
			s3 = dot8(v3, archsimd.LoadInt16x8Array((*[8]int16)(w[wi+3*taps:])).And(mask))
		case 16:
			v0 := archsimd.LoadUint8x16Array((*[16]byte)(src[st0:]))
			v1 := archsimd.LoadUint8x16Array((*[16]byte)(src[st1:]))
			v2 := archsimd.LoadUint8x16Array((*[16]byte)(src[st2:]))
			v3 := archsimd.LoadUint8x16Array((*[16]byte)(src[st3:]))
			w0, w1 := (*[16]int16)(w[wi:]), (*[16]int16)(w[wi+taps:])
			w2, w3 := (*[16]int16)(w[wi+2*taps:]), (*[16]int16)(w[wi+3*taps:])
			s0 = dot8(v0.ExtendLo8ToUint16().BitsToInt16(), archsimd.LoadInt16x8Array((*[8]int16)(w0[:8]))).Add(
				dot8(v0.HiToLo().ExtendLo8ToUint16().BitsToInt16(), archsimd.LoadInt16x8Array((*[8]int16)(w0[8:])).And(mask)))
			s1 = dot8(v1.ExtendLo8ToUint16().BitsToInt16(), archsimd.LoadInt16x8Array((*[8]int16)(w1[:8]))).Add(
				dot8(v1.HiToLo().ExtendLo8ToUint16().BitsToInt16(), archsimd.LoadInt16x8Array((*[8]int16)(w1[8:])).And(mask)))
			s2 = dot8(v2.ExtendLo8ToUint16().BitsToInt16(), archsimd.LoadInt16x8Array((*[8]int16)(w2[:8]))).Add(
				dot8(v2.HiToLo().ExtendLo8ToUint16().BitsToInt16(), archsimd.LoadInt16x8Array((*[8]int16)(w2[8:])).And(mask)))
			s3 = dot8(v3.ExtendLo8ToUint16().BitsToInt16(), archsimd.LoadInt16x8Array((*[8]int16)(w3[:8]))).Add(
				dot8(v3.HiToLo().ExtendLo8ToUint16().BitsToInt16(), archsimd.LoadInt16x8Array((*[8]int16)(w3[8:])).And(mask)))
		default:
			p0, p1, p2, p3 := src[st0:st0+span], src[st1:st1+span], src[st2:st2+span], src[st3:st3+span]
			w0, w1 := w[wi:wi+span], w[wi+taps:wi+taps+span]
			w2, w3 := w[wi+2*taps:wi+2*taps+span], w[wi+3*taps:wi+3*taps+span]
			g := 0
			for ; g < span-8; g += 8 {
				s0 = s0.Add(dot8(bytes8(p0[g:]), archsimd.LoadInt16x8(w0[g:])))
				s1 = s1.Add(dot8(bytes8(p1[g:]), archsimd.LoadInt16x8(w1[g:])))
				s2 = s2.Add(dot8(bytes8(p2[g:]), archsimd.LoadInt16x8(w2[g:])))
				s3 = s3.Add(dot8(bytes8(p3[g:]), archsimd.LoadInt16x8(w3[g:])))
			}
			s0 = s0.Add(dot8(bytes8(p0[g:]), archsimd.LoadInt16x8(w0[g:]).And(mask)))
			s1 = s1.Add(dot8(bytes8(p1[g:]), archsimd.LoadInt16x8(w1[g:]).And(mask)))
			s2 = s2.Add(dot8(bytes8(p2[g:]), archsimd.LoadInt16x8(w2[g:]).And(mask)))
			s3 = s3.Add(dot8(bytes8(p3[g:]), archsimd.LoadInt16x8(w3[g:]).And(mask)))
		}
		r := s0.ConcatAddPairs(s1).ConcatAddPairs(s2.ConcatAddPairs(s3))
		binary.LittleEndian.PutUint32(dst[i:], narrow4(r, round, down))
	}
	if i < n {
		resampleHScalar(dst[i:], src, start[i:], w[i*taps:], taps)
	}
}

// resampleV is ResampleV with NEON: sixteen samples of a row at a time, their
// sums kept in four vectors of 32-bit lanes and never stored.
func resampleV(dst, src []byte, stride, width, start int, w []int16, acc []int32) {
	dst = dst[:width]
	round := archsimd.BroadcastInt32x4(filterRound)
	down := archsimd.BroadcastInt32x4(-FilterShift)
	x := 0
	for ; x+16 <= width; x += 16 {
		a0, a1, a2, a3 := round, round, round, round
		for k, wk := range w {
			if wk == 0 {
				continue
			}
			v := archsimd.LoadUint8x16(src[(start+k)*stride+x:])
			c := archsimd.BroadcastInt16x8(wk)
			lo := v.ExtendLo8ToUint16().BitsToInt16()
			hi := v.HiToLo().ExtendLo8ToUint16().BitsToInt16()
			a0 = a0.Add(lo.MulWidenLo(c))
			a1 = a1.Add(lo.HiToLo().MulWidenLo(c.HiToLo()))
			a2 = a2.Add(hi.MulWidenLo(c))
			a3 = a3.Add(hi.HiToLo().MulWidenLo(c.HiToLo()))
		}
		// Each sum to a byte, clipped: 32 bits to 16 and 16 to 8, both
		// saturating, the halves put side by side.
		p0 := a0.Shift(down).SaturateToUint16().ReshapeToUint64s()
		p1 := a1.Shift(down).SaturateToUint16().ReshapeToUint64s()
		p2 := a2.Shift(down).SaturateToUint16().ReshapeToUint64s()
		p3 := a3.Shift(down).SaturateToUint16().ReshapeToUint64s()
		b0 := p0.InterleaveLo(p1).ReshapeToUint16s().SaturateToUint8().ReshapeToUint64s()
		b1 := p2.InterleaveLo(p3).ReshapeToUint16s().SaturateToUint8().ReshapeToUint64s()
		b0.InterleaveLo(b1).ReshapeToUint8s().Store(dst[x:])
	}
	if x < width {
		resampleVScalar(dst[x:], src[x:], stride, width-x, start, w, acc)
	}
}
