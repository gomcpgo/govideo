//go:build !goexperiment.simd || purego || (!arm64 && !amd64)

package kernels

func blend(dst, a, b []byte, w int32) { blendScalar(dst, a, b, w) }

func blendTo(dst, a []byte, c byte, w int32) { blendToScalar(dst, a, c, w) }
