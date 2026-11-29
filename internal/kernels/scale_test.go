package kernels

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// filterCase is one call of ResampleH and one of ResampleV made from a
// seed: a row and a plane of random bytes, and filters of the given length
// whose weights are of the given kind.
type filterCase struct {
	src, plane   []byte
	start        []int32
	w, wv        []int16
	taps, n      int
	stride, rows int
	vstart       int
}

func newFilterCase(seed uint64, n, srcN, taps, kind int) filterCase {
	r := rand.New(rand.NewPCG(seed, 99))
	c := filterCase{n: n, taps: taps}
	c.src = make([]byte, srcN)
	for i := range c.src {
		c.src[i] = byte(r.Uint32())
	}
	weight := func() int16 {
		switch kind {
		case 0: // any weight at all: the sums wrap and clip
			return int16(r.Uint32())
		case 1: // the weights of a real filter, roughly
			return int16(r.IntN(1<<FilterShift+4000) - 2000)
		case 2: // extremes, with zeros among them
			return [...]int16{0, 32767, -32768, 1, -1}[r.IntN(5)]
		}
		return int16(r.IntN(2 << FilterShift / max(taps, 1)))
	}
	c.start = make([]int32, n)
	c.w = make([]int16, n*taps)
	for i := range c.start {
		c.start[i] = int32(r.IntN(srcN - taps + 1))
		if r.IntN(8) == 0 {
			c.start[i] = int32(srcN - taps) // the end of the row
		}
	}
	for i := range c.w {
		c.w[i] = weight()
	}
	// The vertical filter: n is the width, and the rows are srcN bytes or
	// fewer apart.
	c.stride = n + r.IntN(5)
	c.vstart = r.IntN(3)
	c.rows = c.vstart + taps
	c.plane = make([]byte, c.stride*(c.rows-1)+n)
	for i := range c.plane {
		c.plane[i] = byte(r.Uint32())
	}
	c.wv = make([]int16, taps)
	for i := range c.wv {
		c.wv[i] = weight()
	}
	return c
}

// check runs the kernels of this build and the scalar ones on the case.
func (c *filterCase) check(t *testing.T) {
	t.Helper()
	got, want := make([]byte, c.n+1), make([]byte, c.n+1)
	got[c.n], want[c.n] = 0xa5, 0xa5 // not to be written
	ResampleH(got[:c.n], c.src, c.start, c.w, c.taps)
	resampleHScalar(want[:c.n], c.src, c.start, c.w, c.taps)
	if !bytes.Equal(got, want) {
		t.Fatalf("ResampleH, %d samples of %d taps from %d: differs from the scalar code at %d",
			c.n, c.taps, len(c.src), firstDiff(got, want))
	}
	got, want = make([]byte, c.n+1), make([]byte, c.n+1)
	got[c.n], want[c.n] = 0xa5, 0xa5
	ResampleV(got[:c.n], c.plane, c.stride, c.n, c.vstart, c.wv, make([]int32, c.n))
	resampleVScalar(want[:c.n], c.plane, c.stride, c.n, c.vstart, c.wv, make([]int32, c.n))
	if !bytes.Equal(got, want) {
		t.Fatalf("ResampleV, %d samples of %d taps: differs from the scalar code at %d",
			c.n, c.taps, firstDiff(got, want))
	}
}

func firstDiff(a, b []byte) int {
	for i := range a {
		if a[i] != b[i] {
			return i
		}
	}
	return -1
}

// TestResampleMatchesScalar holds the scaler kernels of this build to the
// scalar ones, bit for bit (SPEC §9.2): every filter length to 40, rows from
// one sample to a few hundred, starts at the very end of the row, and
// weights of every kind, those that overflow the sum among them. In a build
// without vector kernels it compares the scalar code with itself.
func TestResampleMatchesScalar(t *testing.T) {
	t.Logf("vector kernels run: %t", Vector())
	seed := uint64(1)
	for taps := 1; taps <= 40; taps++ {
		for _, n := range []int{1, 2, 3, 4, 5, 7, 8, 15, 16, 17, 31, 33, 64, 100, 257} {
			for kind := range 4 {
				for _, extra := range []int{0, 1, 7, 8, 9, 40, 300} {
					seed++
					c := newFilterCase(seed, n, taps+extra, taps, kind)
					c.check(t)
				}
			}
		}
	}
}

// TestResampleFlat: weights that sum to one leave a flat row as it is,
// whatever the build.
func TestResampleFlat(t *testing.T) {
	for taps := 1; taps <= 20; taps++ {
		for _, v := range []byte{0, 1, 16, 128, 235, 255} {
			c := newFilterCase(uint64(taps), 50, 80, taps, 3)
			for i := range c.src {
				c.src[i] = v
			}
			for i := range c.plane {
				c.plane[i] = v
			}
			one := func(w []int16) {
				sum := 0
				for _, x := range w[1:] {
					sum += int(x)
				}
				w[0] = int16(1<<FilterShift - sum)
			}
			for i := 0; i < c.n; i++ {
				one(c.w[i*taps : (i+1)*taps])
			}
			one(c.wv)
			dst := make([]byte, c.n)
			ResampleH(dst, c.src, c.start, c.w, taps)
			for i, d := range dst {
				if d != v {
					t.Fatalf("ResampleH, %d taps: %d became %d at %d", taps, v, d, i)
				}
			}
			ResampleV(dst, c.plane, c.stride, c.n, c.vstart, c.wv, make([]int32, c.n))
			for i, d := range dst {
				if d != v {
					t.Fatalf("ResampleV, %d taps: %d became %d at %d", taps, v, d, i)
				}
			}
		}
	}
}

// FuzzResample is TestResampleMatchesScalar on cases of the fuzzer's making.
func FuzzResample(f *testing.F) {
	f.Add(uint64(1), uint16(100), uint16(120), uint8(5), uint8(1))
	f.Add(uint64(2), uint16(17), uint16(9), uint8(9), uint8(0))
	f.Add(uint64(3), uint16(3), uint16(64), uint8(33), uint8(2))
	f.Fuzz(func(t *testing.T, seed uint64, n, srcN uint16, taps, kind uint8) {
		tp := int(taps)%48 + 1
		c := newFilterCase(seed, int(n)%600+1, tp+int(srcN)%700, tp, int(kind)%4)
		c.check(t)
	})
}

// BenchmarkResample times the two kernels on a 1920-sample row: filters of
// the lengths the scaler makes for an enlargement (5), a reduction to two
// thirds (7), to a half (9) and to a third (13).
func BenchmarkResample(b *testing.B) {
	for _, taps := range []int{5, 7, 9, 13} {
		c := newFilterCase(uint64(taps), 1920, 1920*taps/4, taps, 1)
		for i := range c.start {
			c.start[i] = int32(i * (len(c.src) - taps) / len(c.start))
		}
		dst := make([]byte, c.n)
		acc := make([]int32, c.n)
		b.Run("H/"+string(rune('0'+taps/10))+string(rune('0'+taps%10)), func(b *testing.B) {
			b.SetBytes(int64(c.n))
			for b.Loop() {
				ResampleH(dst, c.src, c.start, c.w, taps)
			}
		})
		b.Run("V/"+string(rune('0'+taps/10))+string(rune('0'+taps%10)), func(b *testing.B) {
			b.SetBytes(int64(c.n))
			for b.Loop() {
				ResampleV(dst, c.plane, c.stride, c.n, c.vstart, c.wv, acc)
			}
		})
	}
}
