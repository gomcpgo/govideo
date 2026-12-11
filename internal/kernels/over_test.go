package kernels

import (
	"math"
	"testing"
)

func TestDiv255(t *testing.T) {
	for x := uint32(0); x <= 255*255; x++ {
		if got, want := div255(x), (2*x+255)/510; got != want {
			t.Fatalf("div255(%d) = %d, want %d", x, got, want)
		}
	}
}

// TestOver tries every sample under every premultiplied sample of every
// transparency, at several weights, against the formula in real numbers.
func TestOver(t *testing.T) {
	// Every pair of a premultiplied sample and its transparency: p ≤ a.
	var ps, as []byte
	for a := 0; a < 256; a++ {
		for p := 0; p <= a; p++ {
			ps, as = append(ps, byte(p)), append(as, byte(a))
		}
	}
	n := len(ps)
	dst, was := make([]byte, n), make([]byte, n)
	for _, w := range []int32{0, 1, 2, 77, 128, 200, 255, 256} {
		// At the whole weight the one rounding is the last; under it the
		// two products are rounded first.
		tol := 0.5
		if w < 1<<OverShift {
			tol = 1.5
		}
		for d := 0; d < 256; d++ {
			for i := range was {
				was[i] = byte(d)
			}
			copy(dst, was)
			Over(dst, ps, as, w)
			for i, got := range dst {
				k := float64(w) / (1 << OverShift)
				want := float64(ps[i])*k + float64(d)*(1-float64(as[i])*k/255)
				if math.Abs(float64(got)-want) > tol+1e-9 {
					t.Fatalf("weight %d: %d (of %d) over %d = %d, want %.3f", w, ps[i], as[i], d, got, want)
				}
				switch {
				case as[i] == 0 && got != byte(d), w == 0 && got != byte(d):
					t.Fatalf("weight %d: a sample of nothing changed %d to %d", w, d, got)
				case as[i] == 255 && w == 1<<OverShift && got != ps[i]:
					t.Fatalf("an opaque %d over %d = %d", ps[i], d, got)
				}
			}
		}
	}
}

// TestOverFlat lays a flat colour over the same colour: whatever the
// transparency and the weight, nothing may change by more than a step.
func TestOverFlat(t *testing.T) {
	for c := 0; c < 256; c += 5 {
		for a := 0; a < 256; a++ {
			p := byte((c*a + 127) / 255)
			for w := int32(0); w <= 1<<OverShift; w += 8 {
				dst := []byte{byte(c)}
				Over(dst, []byte{p}, []byte{byte(a)}, w)
				if d := int(dst[0]) - c; d < -1 || d > 1 {
					t.Fatalf("colour %d, alpha %d, weight %d: became %d", c, a, w, dst[0])
				}
			}
		}
	}
}

func BenchmarkOverRow(b *testing.B) {
	const n = 1920
	dst, p, a := make([]byte, n), make([]byte, n), make([]byte, n)
	for i := range a {
		a[i] = byte(i * 7)
		p[i] = byte(int(a[i]) * (i % 251) / 255)
	}
	for _, w := range []int32{1 << OverShift, 100} {
		name := "whole"
		if w < 1<<OverShift {
			name = "faded"
		}
		b.Run(name, func(b *testing.B) {
			b.SetBytes(n)
			for b.Loop() {
				Over(dst, p, a, w)
			}
		})
	}
}
