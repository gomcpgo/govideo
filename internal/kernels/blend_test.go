package kernels

import (
	"bytes"
	"math/rand/v2"
	"runtime"
	"sync"
	"testing"
)

// eachWeight calls f for blend weights from 0 to 1<<BlendShift, on as many
// goroutines as there are processors: every weight when the vector kernels
// run, and a few hundred when Blend is the scalar code itself and the
// comparison can find nothing.
func eachWeight(f func(w int32)) {
	step := int32(1)
	if !Vector() {
		step = 61
	}
	var wg sync.WaitGroup
	next := make(chan int32)
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			for w := range next {
				f(w)
			}
		})
	}
	for w := int32(0); w < 1<<BlendShift; w += step {
		next <- w
	}
	next <- 1 << BlendShift
	close(next)
	wg.Wait()
}

// TestBlendMatchesScalar holds Blend and BlendTo to the scalar code, byte
// for byte, for every pair of samples at every weight. Each pair is blended
// twice, at two places a sample apart, so that it meets both halves of a
// vector's lanes, and the row is long enough to leave an end for the scalar
// code.
func TestBlendMatchesScalar(t *testing.T) {
	t.Logf("vector kernels: %v", Vector())
	const n = 1<<16 + 1<<16 + 37
	a, b := make([]byte, n), make([]byte, n)
	for i := range 1 << 16 {
		a[i], b[i] = byte(i>>8), byte(i)
		a[i+1<<16+1], b[i+1<<16+1] = byte(i>>8), byte(i)
	}
	for i := 1<<17 + 1; i < n; i++ {
		a[i], b[i] = byte(i*7), byte(i*13)
	}
	a[1<<16], b[1<<16] = 255, 0
	eachWeight(func(w int32) {
		got, want := make([]byte, n), make([]byte, n)
		Blend(got, a, b, w)
		blendScalar(want, a, b, w)
		if i := differ(got, want); i >= 0 {
			t.Errorf("weight %d: Blend(%d, %d) = %d at %d, the scalar code gives %d", w, a[i], b[i], got[i], i, want[i])
		}
	})

	// A constant against every sample, at both places in a lane.
	const m = 2*256 + 1 + 37
	row := make([]byte, m)
	for i := range row {
		row[i] = byte(i)
	}
	copy(row[256+1:], row[:256])
	eachWeight(func(w int32) {
		got, want := make([]byte, m), make([]byte, m)
		for c := range 256 {
			BlendTo(got, row, byte(c), w)
			blendToScalar(want, row, byte(c), w)
			if i := differ(got, want); i >= 0 {
				t.Errorf("weight %d: BlendTo(%d, constant %d) = %d at %d, the scalar code gives %d", w, row[i], c, got[i], i, want[i])
				return
			}
		}
	})
}

// differ returns the first place two slices of one length differ, or -1.
func differ(a, b []byte) int {
	if bytes.Equal(a, b) {
		return -1
	}
	for i := range a {
		if a[i] != b[i] {
			return i
		}
	}
	return len(a)
}

// TestBlendRows runs the blends over rows of every short length, onto a
// row of their own and onto each of their inputs, and with weights no
// caller passes: all as the scalar code does them, and without a byte
// written past the end.
func TestBlendRows(t *testing.T) {
	r := rand.New(rand.NewPCG(5, 6))
	weights := []int32{0, 1, 127, 128, 129, 8191, 8192, 8193, 1<<BlendShift - 1, 1 << BlendShift,
		-1, 1<<BlendShift + 1, -1 << BlendShift, 1 << 20, -1 << 31, 1<<31 - 1}
	for n := 0; n <= 150; n++ {
		a, b := make([]byte, n+8), make([]byte, n+8)
		for i := range a {
			a[i], b[i] = byte(r.Uint32()), byte(r.Uint32())
		}
		for _, w := range append(weights, int32(r.IntN(1<<BlendShift+1))) {
			c := byte(r.Uint32())
			want, wantTo := make([]byte, n), make([]byte, n)
			blendScalar(want, a[:n], b[:n], w)
			blendToScalar(wantTo, a[:n], c, w)

			// dst is one byte longer than is written, to see the end kept.
			for _, alias := range []string{"", "a", "b"} {
				x, y := bytes.Clone(a), bytes.Clone(b)
				dst := make([]byte, n+1)
				switch alias {
				case "a":
					dst = x[:n+1]
				case "b":
					dst = y[:n+1]
				}
				end := dst[n]
				if alias == "" {
					dst[n], end = 0xa5, 0xa5
				}
				Blend(dst[:n], x[:n], y[:n], w)
				if !bytes.Equal(dst[:n], want) || dst[n] != end {
					t.Fatalf("Blend of %d samples at weight %d onto %q: not what the scalar code gives", n, w, alias)
				}
				if alias == "b" {
					continue
				}
				x = bytes.Clone(a)
				dst = make([]byte, n+1)
				if alias == "a" {
					dst = x[:n+1]
				}
				end = dst[n]
				BlendTo(dst[:n], x[:n], c, w)
				if !bytes.Equal(dst[:n], wantTo) || dst[n] != end {
					t.Fatalf("BlendTo of %d samples at weight %d onto %q: not what the scalar code gives", n, w, alias)
				}
			}
		}
	}
}

// FuzzBlend holds the blends to the scalar code for any samples and weight.
func FuzzBlend(f *testing.F) {
	f.Add(bytes.Repeat([]byte{0, 255, 255, 0, 16, 235, 128}, 20), int32(8192), byte(16))
	f.Add(bytes.Repeat([]byte{255, 0}, 70), int32(1<<BlendShift), byte(255))
	f.Add([]byte{1, 2, 3}, int32(-5), byte(0))
	f.Fuzz(func(t *testing.T, data []byte, w int32, c byte) {
		n := len(data) / 2
		a, b := data[:n], data[n:2*n]
		got, want := make([]byte, n), make([]byte, n)
		Blend(got, a, b, w)
		blendScalar(want, a, b, w)
		if !bytes.Equal(got, want) {
			t.Fatalf("Blend at weight %d: %x, the scalar code gives %x", w, got, want)
		}
		BlendTo(got, a, c, w)
		blendToScalar(want, a, c, w)
		if !bytes.Equal(got, want) {
			t.Fatalf("BlendTo %d at weight %d: %x, the scalar code gives %x", c, w, got, want)
		}
	})
}

// BenchmarkBlendRow times the blends over a row of 1920 samples.
func BenchmarkBlendRow(b *testing.B) {
	r := rand.New(rand.NewPCG(1, 2))
	x, y, dst := make([]byte, 1920), make([]byte, 1920), make([]byte, 1920)
	for i := range x {
		x[i], y[i] = byte(r.Uint32()), byte(r.Uint32())
	}
	b.Run("two", func(b *testing.B) {
		b.SetBytes(1920)
		for b.Loop() {
			Blend(dst, x, y, 5000)
		}
	})
	b.Run("constant", func(b *testing.B) {
		b.SetBytes(1920)
		for b.Loop() {
			BlendTo(dst, x, 16, 5000)
		}
	})
}
