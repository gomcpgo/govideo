package kernels

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/rand"
	"testing"
)

// dotPlain is Dot as its comment states it, written the slow way.
func dotPlain(x, w []float32) float32 {
	var s [8]float32
	for k := range w {
		p := x[k] * w[k]
		s[k%8] += float32(p)
	}
	a, b, c, d := s[0]+s[4], s[1]+s[5], s[2]+s[6], s[3]+s[7]
	return float32(a+b) + float32(c+d)
}

func BenchmarkDot(b *testing.B) {
	rng := rand.New(rand.NewSource(1))
	x := make([]float32, 4096)
	y := make([]float32, 4096)
	w := make([]float32, 4096)
	for i := range x {
		x[i] = rng.Float32() - 0.5
		y[i] = rng.Float32() - 0.5
		w[i] = rng.Float32() - 0.5
	}
	// The filters of the resampler: 68 weights to 48 kHz from any lower
	// rate, 74 from 48 to 44.1 kHz, 204 from 48 to 16 kHz.
	for _, taps := range []int{68, 74, 204} {
		b.Run(fmt.Sprintf("one%d", taps), func(b *testing.B) {
			var s float32
			for i := 0; i < b.N; i++ {
				at := i & 1023
				s += Dot(x[at:at+taps], w[at:at+taps])
			}
			if math.IsNaN(float64(s)) {
				b.Fatal("not a number")
			}
		})
		b.Run(fmt.Sprintf("two%d", taps), func(b *testing.B) {
			var s float32
			for i := 0; i < b.N; i++ {
				at := i & 1023
				l, r := Dot2(x[at:at+taps], y[at:at+taps], w[at:at+taps])
				s += l + r
			}
			if math.IsNaN(float64(s)) {
				b.Fatal("not a number")
			}
		})
	}
}

// TestDotMatchesScalar holds every build's Dot and Dot2 to the arithmetic
// the comment of Dot states, bit for bit, for every length up to 300.
func TestDotMatchesScalar(t *testing.T) {
	rng := rand.New(rand.NewSource(7))
	x0 := make([]float32, 320)
	x1 := make([]float32, 320)
	w := make([]float32, 320)
	for round := 0; round < 40; round++ {
		for i := range w {
			// Samples and weights of mixed size, so that the order of the
			// additions shows in the last bits.
			x0[i] = float32(rng.NormFloat64() * math.Pow(10, float64(rng.Intn(7)-3)))
			x1[i] = float32(rng.NormFloat64() * math.Pow(10, float64(rng.Intn(7)-3)))
			w[i] = float32(rng.NormFloat64() * math.Pow(10, float64(rng.Intn(5)-2)))
		}
		for n := 0; n <= 300; n++ {
			at := rng.Intn(len(w) - n + 1)
			a, b, ws := x0[at:], x1[at:], w[at:at+n]
			want0, want1 := dotPlain(a, ws), dotPlain(b, ws)
			if got := dotScalar(a, ws); math.Float32bits(got) != math.Float32bits(want0) {
				t.Fatalf("scalar, %d samples: %g, want %g", n, got, want0)
			}
			if got := Dot(a, ws); math.Float32bits(got) != math.Float32bits(want0) {
				t.Fatalf("%d samples: %g, want %g", n, got, want0)
			}
			got0, got1 := Dot2(a, b, ws)
			if math.Float32bits(got0) != math.Float32bits(want0) || math.Float32bits(got1) != math.Float32bits(want1) {
				t.Fatalf("two rows, %d samples: %g %g, want %g %g", n, got0, got1, want0, want1)
			}
		}
	}
}

// same reports whether two results of a dot product are the same: the same
// bits, or both not a number (which of two such a sum keeps is not laid
// down).
func same(a, b float32) bool {
	return math.Float32bits(a) == math.Float32bits(b) || a != a && b != b
}

// FuzzDot holds Dot and Dot2 to the stated arithmetic for samples and
// weights of any bits: infinities, numbers too small to be normal, zeros of
// either sign.
func FuzzDot(f *testing.F) {
	seed := make([]byte, 12*70)
	for i := range seed {
		seed[i] = byte(i * 37)
	}
	f.Add(seed)
	f.Add(binary.LittleEndian.AppendUint32(nil, 0x7f800000))
	f.Add(make([]byte, 12*9))
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(len(data)/12, 600)
		x0, x1, w := make([]float32, n), make([]float32, n), make([]float32, n)
		for i := 0; i < n; i++ {
			x0[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[12*i:]))
			x1[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[12*i+4:]))
			w[i] = math.Float32frombits(binary.LittleEndian.Uint32(data[12*i+8:]))
		}
		want0, want1 := dotPlain(x0, w), dotPlain(x1, w)
		if got := dotScalar(x0, w); !same(got, want0) {
			t.Fatalf("scalar, %d samples: %g, want %g", n, got, want0)
		}
		if got := Dot(x0, w); !same(got, want0) {
			t.Fatalf("%d samples: %g, want %g", n, got, want0)
		}
		if got0, got1 := Dot2(x0, x1, w); !same(got0, want0) || !same(got1, want1) {
			t.Fatalf("two rows, %d samples: %g %g, want %g %g", n, got0, got1, want0, want1)
		}
	})
}
