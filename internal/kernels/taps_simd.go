//go:build goexperiment.simd && !purego && (arm64 || amd64)

package kernels

import (
	"encoding/binary"
	"simd/archsimd"
)

// eightTap is EightTap sixteen samples at a time, in 16 bits. A sum lies
// between -64*255 and 192*255, which no 16-bit number has the range for with
// its sign; but with 2^14 added it is one from 0 to 65535, whatever its
// parts wrapped round to on the way. Over 128, the 2^14 is 128, and taking
// that off without going below zero is the lower half of the clipping.
func eightTap(dst []byte, ds int, src []byte, ss, step, w, h int, f *[8]int16) {
	if !Vector() || w&15 != 0 && w != 8 && w != 4 {
		eightTapScalar(dst, ds, src, ss, step, w, h, f)
		return
	}
	f0, f1 := archsimd.BroadcastUint16x8(uint16(f[0])), archsimd.BroadcastUint16x8(uint16(f[1]))
	f2, f3 := archsimd.BroadcastUint16x8(uint16(f[2])), archsimd.BroadcastUint16x8(uint16(f[3]))
	f4, f5 := archsimd.BroadcastUint16x8(uint16(f[4])), archsimd.BroadcastUint16x8(uint16(f[5]))
	f6, f7 := archsimd.BroadcastUint16x8(uint16(f[6])), archsimd.BroadcastUint16x8(uint16(f[7]))
	bias := archsimd.BroadcastUint16x8(1<<14 + 64)
	low, top := archsimd.BroadcastUint16x8(128), archsimd.BroadcastUint16x8(255)
	for y := range h {
		in, out := src[y*ss:], dst[y*ds:][:w]
		for x := 0; x < w; x += 16 {
			v0, v1 := edgeLoad(in, x), edgeLoad(in, x+step)
			v2, v3 := edgeLoad(in, x+2*step), edgeLoad(in, x+3*step)
			v4, v5 := edgeLoad(in, x+4*step), edgeLoad(in, x+5*step)
			v6, v7 := edgeLoad(in, x+6*step), edgeLoad(in, x+7*step)
			a := bias.Add(widenA(v0).Mul(f0)).Add(widenA(v1).Mul(f1)).Add(widenA(v2).Mul(f2)).Add(widenA(v3).Mul(f3)).
				Add(widenA(v4).Mul(f4)).Add(widenA(v5).Mul(f5)).Add(widenA(v6).Mul(f6)).Add(widenA(v7).Mul(f7))
			b := bias.Add(widenB(v0).Mul(f0)).Add(widenB(v1).Mul(f1)).Add(widenB(v2).Mul(f2)).Add(widenB(v3).Mul(f3)).
				Add(widenB(v4).Mul(f4)).Add(widenB(v5).Mul(f5)).Add(widenB(v6).Mul(f6)).Add(widenB(v7).Mul(f7))
			v := joinAB(a.ShiftAllRight(7).SubSaturated(low).Min(top), b.ShiftAllRight(7).SubSaturated(low).Min(top))
			switch w {
			case 4:
				binary.LittleEndian.PutUint32(out, v.ReshapeToUint32s().GetElem(0))
			case 8:
				binary.LittleEndian.PutUint64(out, v.ReshapeToUint64s().GetElem(0))
			default:
				edgeStore(out, x, v)
			}
		}
	}
}
