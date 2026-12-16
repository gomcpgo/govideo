package kernels

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

const edgeStride = 48

// edgePlane makes samples around an edge: kind 0 anything, otherwise a
// level on each side of the edge and differences from it of less than kind,
// so that lines of every filter meet in one vector.
func edgePlane(r *rand.Rand, kind, rows int, between bool) []byte {
	pix := make([]byte, rows*edgeStride)
	a, b := r.IntN(256), 0
	b = a + r.IntN(13) - 6
	for i := range pix {
		across := i / edgeStride
		if between {
			across = i % edgeStride
		}
		v := a
		if across >= 16 {
			v = b
		}
		switch {
		case kind == 0:
			v = r.IntN(256)
		case r.IntN(40) == 0:
			v += r.IntN(21) - 10
		default:
			v += r.IntN(kind)
		}
		pix[i] = byte(min(max(v, 0), 255))
	}
	return pix
}

// TestSmoothMatchesScalar holds SmoothRows and SmoothColumns to the scalar
// code, byte for byte: every width of filter at every level and sharpness a
// stream can ask for, along runs of every length that is used, on noise and
// on pictures that are nearly flat.
func TestSmoothMatchesScalar(t *testing.T) {
	t.Logf("vector kernels: %v", Vector())
	r := rand.New(rand.NewPCG(1, 2))
	changed := map[string]int{}
	for round := range 60000 {
		lvl := r.IntN(63) + 1
		limit := max(lvl>>r.IntN(3), 1)
		if sharp := r.IntN(8); sharp > 0 {
			limit = min(limit, 9-sharp)
		}
		lim := &EdgeLimits{uint8(limit), uint8(2*(lvl+2) + limit), uint8(lvl >> 4)}
		width, kind := round%3, r.IntN(5)
		n := []int{4, 8, 12, 16, 24, 32}[r.IntN(6)]
		for _, f := range []struct {
			name    string
			got     func([]byte, int, int, int, int, *EdgeLimits)
			want    func([]byte, int, int, int, int, *EdgeLimits)
			columns bool
		}{{"SmoothRows", SmoothRows, smoothRowsScalar, false}, {"SmoothColumns", SmoothColumns, smoothColumnsScalar, true}} {
			src := edgePlane(r, kind, 48, f.columns)
			o := 16*edgeStride + 5
			if f.columns {
				o = 5*edgeStride + 16
			}
			got, want := append([]byte(nil), src...), append([]byte(nil), src...)
			f.got(got, o, edgeStride, n, width, lim)
			f.want(want, o, edgeStride, n, width, lim)
			if i := differ(got, want); i >= 0 {
				t.Fatalf("round %d: %s of %d, width %d, %+v: (%d, %d) is %d, the scalar code gives %d", round, f.name, n, width, *lim,
					i%edgeStride, i/edgeStride, got[i], want[i])
			}
			if differ(src, want) >= 0 {
				changed[fmt.Sprint(f.name, " ", width)]++
			}
		}
	}
	t.Logf("edges changed: %v", changed)
}

// FuzzSmooth does the same on samples and limits of any kind.
func FuzzSmooth(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9}, uint8(2), uint8(3), uint8(9), uint8(1), uint8(1))
	f.Fuzz(func(t *testing.T, data []byte, width, limit, across, thresh, n uint8) {
		if len(data) == 0 {
			return
		}
		src := make([]byte, 48*edgeStride)
		for i := range src {
			src[i] = data[i%len(data)]
		}
		lim, w, count := &EdgeLimits{limit, across, thresh}, int(width%3), 4*int(n%8+1)
		got, want := append([]byte(nil), src...), append([]byte(nil), src...)
		SmoothRows(got, 16*edgeStride, edgeStride, count, w, lim)
		smoothRowsScalar(want, 16*edgeStride, edgeStride, count, w, lim)
		SmoothColumns(got, 5*edgeStride+16, edgeStride, count, w, lim)
		smoothColumnsScalar(want, 5*edgeStride+16, edgeStride, count, w, lim)
		if i := differ(got, want); i >= 0 {
			t.Fatalf("width %d, %+v, %d lines: byte %d is %d, the scalar code gives %d", w, *lim, count, i, got[i], want[i])
		}
	})
}

// BenchmarkSmooth filters 64 samples of an edge of a nearly flat picture,
// which every width changes.
func BenchmarkSmooth(b *testing.B) {
	lim := &EdgeLimits{10, 60, 1}
	src := make([]byte, 80*96)
	for i := range src {
		src[i] = byte(100 + i/96%2 + i%96%2)
	}
	for _, f := range []struct {
		name   string
		smooth func([]byte, int, int, int, int, *EdgeLimits)
	}{{"Rows", SmoothRows}, {"Columns", SmoothColumns}} {
		for width := range 3 {
			b.Run(fmt.Sprintf("%s/%d", f.name, width), func(b *testing.B) {
				pix := append([]byte(nil), src...)
				for b.Loop() {
					f.smooth(pix, 8*96+8, 96, 64, width, lim)
				}
			})
		}
	}
}
