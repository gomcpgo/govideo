//go:build !goexperiment.simd || purego || (!arm64 && !amd64)

package kernels

func dot(x, w []float32) float32 { return dotScalar(x, w) }

func dot2(x0, x1, w []float32) (float32, float32) { return dot2Scalar(x0, x1, w) }
