package kernels

// EightTap writes w by h samples to dst, each the sum of eight samples of
// src weighted by f, over 128, rounded and clipped to a byte. The eight
// start at the sample's own place in src and are step apart: 1 filters
// along the rows, ss down the columns. ds and ss are the distances between
// rows. It is the filter VP9 reads a picture between its samples with
// (section 8.5.2.4 of its bitstream specification).
//
// The weights above zero must add up to no more than 192, and those below
// to no less than -64, which holds for every filter of the format.
//
// A vector version takes 16 samples of a row at a time and reads as many
// from each place, also where w is less; it writes w and no more.
func EightTap(dst []byte, ds int, src []byte, ss, step, w, h int, f *[8]int16) {
	eightTap(dst, ds, src, ss, step, w, h, f)
}

// eightTapScalar is EightTap one sample at a time: the definition of the
// result, which a vector version must give exactly.
func eightTapScalar(dst []byte, ds int, src []byte, ss, step, w, h int, f *[8]int16) {
	f0, f1, f2, f3, f4, f5, f6, f7 := int32(f[0]), int32(f[1]), int32(f[2]), int32(f[3]), int32(f[4]), int32(f[5]), int32(f[6]), int32(f[7])
	for y := range h {
		out := dst[y*ds:][:w]
		in := src[y*ss:]
		r0, r1, r2, r3 := in[:w], in[step:][:w], in[2*step:][:w], in[3*step:][:w]
		r4, r5, r6, r7 := in[4*step:][:w], in[5*step:][:w], in[6*step:][:w], in[7*step:][:w]
		for x := range out {
			v := (int32(r0[x])*f0 + int32(r1[x])*f1 + int32(r2[x])*f2 + int32(r3[x])*f3 +
				int32(r4[x])*f4 + int32(r5[x])*f5 + int32(r6[x])*f6 + int32(r7[x])*f7 + 64) >> 7
			if uint32(v) > 255 {
				v = ^v >> 31 & 255
			}
			out[x] = byte(v)
		}
	}
}
