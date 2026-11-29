//go:build goexperiment.simd && !purego && (arm64 || amd64)

package kernels

// tapMask[r] keeps the first r of eight weights, and all eight for r = 0:
// the last group of a filter whose length is not a multiple of eight is read
// whole, and what it holds of the next filter is cleared.
var tapMask = [8][8]int16{
	{-1, -1, -1, -1, -1, -1, -1, -1},
	{-1},
	{-1, -1},
	{-1, -1, -1},
	{-1, -1, -1, -1},
	{-1, -1, -1, -1, -1},
	{-1, -1, -1, -1, -1, -1},
	{-1, -1, -1, -1, -1, -1, -1},
}
