package kernels

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

// tapCase filters noise both ways with EightTap and with the scalar code
// and compares all of the destination, so that a sample written outside the
// block shows.
func tapCase(t *testing.T, src []byte, w, h, step int, f *[8]int16) {
	t.Helper()
	const stride = 96
	got, want := make([]byte, stride*(h+1)), make([]byte, stride*(h+1))
	for i := range got {
		got[i], want[i] = 77, 77
	}
	EightTap(got[5:], stride, src, stride, step, w, h, f)
	eightTapScalar(want[5:], stride, src, stride, step, w, h, f)
	if i := differ(got, want); i >= 0 {
		t.Fatalf("%dx%d, step %d, weights %v: (%d, %d) is %d, the scalar code gives %d", w, h, step, *f, i%stride-5, i/stride, got[i], want[i])
	}
}

// TestEightTapMatchesScalar holds EightTap to the scalar code for blocks of
// every width, with weights up to the largest sums allowed either way, on
// noise and on samples that are black or white, where those sums are met.
func TestEightTapMatchesScalar(t *testing.T) {
	t.Logf("vector kernels: %v", Vector())
	r := rand.New(rand.NewPCG(3, 4))
	src := make([]byte, 96*80)
	for round := range 40000 {
		for i := range src {
			src[i] = byte(r.UintN(256))
			if round&1 == 1 {
				src[i] = byte(-(src[i] & 1))
			}
		}
		var f [8]int16
		up, down := 192, 64
		for _, i := range r.Perm(8) {
			if r.IntN(2) == 0 {
				v := r.IntN(up + 1)
				f[i], up = int16(v), up-v
			} else {
				v := r.IntN(down + 1)
				f[i], down = int16(-v), down-v
			}
		}
		step := 1
		if r.IntN(2) == 0 {
			step = 96
		}
		tapCase(t, src, []int{4, 8, 16, 32, 64, 12, 7}[r.IntN(7)], 1+r.IntN(8), step, &f)
	}
	// The largest sums themselves.
	for i := range src {
		src[i] = byte(-(i & 1))
	}
	for _, f := range [][8]int16{{192, -64}, {-64, 192}, {48, -16, 48, -16, 48, -16, 48, -16}, {-16, 48, -16, 48, -16, 48, -16, 48}} {
		tapCase(t, src, 16, 2, 1, &f)
	}
}

// BenchmarkEightTap filters blocks of 8, 16 and 64 samples a side along the
// rows and down the columns.
func BenchmarkEightTap(b *testing.B) {
	src, dst := make([]byte, 96*80), make([]byte, 96*80)
	for i := range src {
		src[i] = byte(i * 7)
	}
	f := &[8]int16{-1, 6, -19, 78, 78, -19, 6, -1}
	for _, c := range []struct {
		name string
		step int
	}{{"Rows", 1}, {"Columns", 96}} {
		for _, n := range []int{8, 16, 64} {
			b.Run(fmt.Sprintf("%s/%d", c.name, n), func(b *testing.B) {
				for b.Loop() {
					EightTap(dst, 96, src, 96, c.step, n, n, f)
				}
			})
		}
	}
}
