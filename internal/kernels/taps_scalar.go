//go:build !goexperiment.simd || purego || (!arm64 && !amd64)

package kernels

func eightTap(dst []byte, ds int, src []byte, ss, step, w, h int, f *[8]int16) {
	eightTapScalar(dst, ds, src, ss, step, w, h, f)
}
