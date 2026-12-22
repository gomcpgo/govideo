package kernels

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

// vp8Limits are the limits of a VP8 frame of filter level lvl and
// sharpness sharp (RFC 6386 section 15.2), for an edge of the given kind.
func vp8Limits(lvl, sharp int, key bool, kind VP8Edge) *EdgeLimits {
	interior := lvl
	if sharp > 0 {
		interior >>= 1
		if sharp > 4 {
			interior >>= 1
		}
		interior = min(interior, 9-sharp)
	}
	interior = max(interior, 1)
	hev := 0
	if lvl >= 15 {
		hev++
	}
	if lvl >= 40 {
		hev++
	}
	if lvl >= 20 && !key {
		hev++
	}
	across := lvl*2 + interior
	if kind == VP8Macro || kind == VP8Simple && lvl%2 == 0 {
		across += 4
	}
	return &EdgeLimits{uint8(interior), uint8(across), uint8(hev)}
}

// vp8Case filters an edge of src with the kernel and with the scalar code,
// as one plane and as two, and compares all of both planes, so that a
// sample written outside the edge shows.
func vp8Case(t *testing.T, round int, src, src2 []byte, columns bool, kind VP8Edge, lim *EdgeLimits) bool {
	t.Helper()
	o := 16*edgeStride + 5
	if columns {
		o = 5*edgeStride + 16
	}
	f, want := VP8Rows, vp8RowsScalar
	if columns {
		f, want = VP8Columns, vp8ColumnsScalar
	}
	changed := false
	for _, two := range []bool{false, true} {
		ga, wa := append([]byte(nil), src...), append([]byte(nil), src...)
		gb, wb := ga[8:], wa[8:]
		if columns {
			gb, wb = ga[8*edgeStride:], wa[8*edgeStride:]
		}
		if two {
			gb, wb = append([]byte(nil), src2...), append([]byte(nil), src2...)
		}
		f(ga, gb, o, edgeStride, kind, lim)
		want(wa, wb, o, edgeStride, kind, lim)
		for _, p := range [][3][]byte{{ga, wa, src}, {gb, wb, src2}} {
			if i := differ(p[0], p[1]); i >= 0 {
				t.Fatalf("round %d: kind %d, columns %v, two planes %v, %+v: (%d, %d) is %d, the scalar code gives %d", round, kind, columns, two, *lim,
					i%edgeStride, i/edgeStride, p[0][i], p[1][i])
			}
		}
		changed = changed || differ(src, wa) >= 0
	}
	return changed
}

// TestVP8EdgeMatchesScalar holds VP8Rows and VP8Columns to the scalar code,
// byte for byte: each kind of edge at every level and sharpness a stream can
// ask for, on noise and on pictures that are nearly flat.
func TestVP8EdgeMatchesScalar(t *testing.T) {
	t.Logf("vector kernels: %v", Vector())
	r := rand.New(rand.NewPCG(3, 4))
	changed := map[string]int{}
	for round := range 40000 {
		kind := VP8Edge(round % 3)
		lim := vp8Limits(r.IntN(63)+1, r.IntN(8), r.IntN(2) == 0, kind)
		for _, columns := range []bool{false, true} {
			k := r.IntN(5)
			if vp8Case(t, round, edgePlane(r, k, 48, columns), edgePlane(r, k, 48, columns), columns, kind, lim) {
				changed[fmt.Sprint(kind, " ", columns)]++
			}
		}
	}
	t.Logf("edges changed (kind, columns): %v", changed)
}

// FuzzVP8Edge does the same on samples and limits of any kind.
func FuzzVP8Edge(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9}, uint8(1), uint8(3), uint8(9), uint8(1))
	f.Fuzz(func(t *testing.T, data []byte, kind, limit, across, thresh uint8) {
		if len(data) == 0 {
			return
		}
		src, src2 := make([]byte, 48*edgeStride), make([]byte, 48*edgeStride)
		for i := range src {
			src[i], src2[i] = data[i%len(data)], data[(i*7+3)%len(data)]
		}
		lim := &EdgeLimits{limit, min(across, 254), thresh}
		vp8Case(t, 0, src, src2, false, VP8Edge(kind%3), lim)
		vp8Case(t, 0, src, src2, true, VP8Edge(kind%3), lim)
	})
}

// BenchmarkVP8Edge filters the sixteen samples of an edge of a nearly flat
// picture, which every kind changes, in one plane.
func BenchmarkVP8Edge(b *testing.B) {
	lim := &EdgeLimits{10, 60, 1}
	src := make([]byte, 48*edgeStride)
	for i := range src {
		src[i] = byte(100 + i/edgeStride%2 + i%edgeStride%2)
	}
	for _, f := range []struct {
		name string
		edge func(a, b []byte, o, stride int, kind VP8Edge, lim *EdgeLimits)
		o, b int
	}{{"Rows", VP8Rows, 16*edgeStride + 5, 8}, {"Columns", VP8Columns, 5*edgeStride + 16, 8 * edgeStride}} {
		for kind, name := range []string{"Inner", "Macro", "Simple"} {
			b.Run(f.name+"/"+name, func(b *testing.B) {
				pix := append([]byte(nil), src...)
				for b.Loop() {
					f.edge(pix, pix[f.b:], f.o, edgeStride, VP8Edge(kind), lim)
				}
			})
		}
	}
}
