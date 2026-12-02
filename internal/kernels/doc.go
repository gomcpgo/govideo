// Package kernels holds the hot inner loops of the processing pipeline as
// plain functions over slices (SPEC §9.2). Each has a scalar implementation
// in plain Go: the default build, and what a vector version must match, bit
// for bit where the arithmetic is in integers, and for the one kernel in
// floating point that has a vector version (Dot), which lays down the order
// of its sum.
//
// Vector versions are compiled when the toolchain is given GOEXPERIMENT=simd
// and the purego tag is not set. They are written with simd/archsimd, once
// for arm64 (NEON) and once for amd64 (AVX2, looked for when the program
// starts; without it the scalar code runs). The portable simd package of Go
// 1.27 is not used: it can neither widen a lane nor narrow one, which every
// kernel on bytes needs. A kernel with vector versions keeps its exported
// name in the shared file and reaches them through an unexported function
// that each build defines once.
//
// With vector versions so far: the scaler's two filters (scale_*.go), the
// two blends (blend_*.go), the five colour conversions (color_*.go) and the
// dot product of the audio resampler (dot_*.go).
package kernels
