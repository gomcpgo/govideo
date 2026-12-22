// Package kernels holds the hot inner loops of the processing pipeline as
// plain functions over slices (SPEC §9.2). Each has a scalar implementation
// in plain Go: the default build, and what a vector version must match bit
// for bit. Where the arithmetic is in integers that is its nature; the two
// kernels in floating point that have vector versions (Dot and ToneMapRow)
// lay down the order of their arithmetic, so that it holds for them too.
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
// two blends (blend_*.go), the five colour conversions (color_*.go), tone
// mapping (tonemap_*.go), the dot product of the audio resampler
// (dot_*.go), the loop filter (edge_*.go) and the eight-tap filter
// (taps_*.go) of VP9, and the loop filter of VP8 (edge8_*.go), which also
// takes its filter between samples through EightTap.
package kernels
