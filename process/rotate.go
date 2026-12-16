package process

import (
	"encoding/binary"
	"math/bits"
	"runtime"
	"sync"

	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/internal/crew"
)

// Rotate returns the frame rotated clockwise by 0, 90, 180 or 270 degrees
// (negative values and multiples of 360 are normalised). Other angles, and
// 0, return f unchanged.
func Rotate(f *codec.VideoFrame, degrees int) *codec.VideoFrame {
	return RotateInto(nil, f, degrees)
}

// RotateInto is Rotate writing the result to the planes of into when they
// are large enough (see codec.VideoFrame.Reuse), so that rotating picture
// after picture does not allocate; into may be nil but not f. When the
// angle is no quarter, half or three-quarter turn, f itself is returned and
// into is left alone.
//
// A large picture is turned on all the processors (GOMAXPROCS), and is the
// same bytes however many there are: a turn only moves samples.
func RotateInto(into, f *codec.VideoFrame, degrees int) *codec.VideoFrame {
	d := ((degrees % 360) + 360) % 360
	if f == nil || (d != 90 && d != 180 && d != 270) {
		return f
	}
	w, h := f.Width, f.Height
	if d != 180 {
		w, h = h, w
	}
	out := into.Reuse(w, h)
	out.Matrix, out.FullRange = f.Matrix, f.FullRange
	scw, sch := f.ChromaSize()
	r := rotators.Get().(*rotator)
	r.d = d
	r.add(out.Y, out.YStride, f.Y, f.YStride, f.Width, f.Height)
	r.add(out.Cb, out.CStride, f.Cb, f.CStride, scw, sch)
	r.add(out.Cr, out.CStride, f.Cr, f.CStride, scw, sch)
	r.run()
	rotators.Put(r)
	return out
}

// rotators holds the rotators not in use: RotateInto has nowhere of its own
// to keep one, and a rotator kept is what lets a picture be turned without
// allocating.
var rotators = sync.Pool{New: func() any { return new(rotator) }}

const (
	// turnStrip is the rows of a turned plane that a quarter turn writes
	// together. A row of the turned plane is a column of the source, so
	// these rows are made from a strip of the source this many samples
	// wide: a line of the cache is then fetched once for the samples in
	// it, where a turn made a row at a time fetches it once for each.
	// Measured on one Intel processor, strips of 32 to 512 rows took the
	// same time and strips of 16 longer.
	turnStrip = 64
	// turnPiece is the least a piece of a half turn holds, in samples.
	turnPiece = 1 << 16
	// minTurn is the samples there must be for each processor that takes
	// part: fewer, and waking it costs more than it saves.
	minTurn = 1 << 17
)

// rotator turns the planes of a picture by quarter turns, on all the
// processors.
//
// A plane is cut into pieces of whole rows of the turned plane, which the
// workers of a crew take one after another. A turn only moves samples, so
// the picture does not depend on the number of processors nor on where the
// pieces are cut.
type rotator struct {
	d      int // 90, 180 or 270, clockwise
	planes [3]turnPlane
	n      int // the planes taken on
	pieces []turnRows
	crew   crew.Crew
	piece  func(i, worker int) // r.doPiece, made once
}

// turnPlane is the turning of one plane: src is w by h.
type turnPlane struct {
	dst     []byte
	dstride int
	src     []byte
	sstride int
	w, h    int
}

// turnRows is the rows j0 to j1-1 of a turned plane.
type turnRows struct {
	plane, j0, j1 int
}

// add takes a plane on; run turns what has been taken on. A plane too small
// for its size stops it here, in the caller's goroutine, and not in a
// worker's.
func (r *rotator) add(dst []byte, dstride int, src []byte, sstride, w, h int) {
	if w <= 0 || h <= 0 {
		return
	}
	dw, dh := w, h
	if r.d != 180 {
		dw, dh = h, w
	}
	_ = src[(h-1)*sstride+w-1]
	_ = dst[(dh-1)*dstride+dw-1]
	r.planes[r.n] = turnPlane{dst, dstride, src, sstride, w, h}
	r.n++
}

// run turns the planes taken on and forgets them.
func (r *rotator) run() {
	total := 0
	r.pieces = r.pieces[:0]
	for k := range r.planes[:r.n] {
		p := &r.planes[k]
		total += p.w * p.h
		rows, step := p.w, turnStrip // a quarter turn: a row for each column of the source
		if r.d == 180 {
			rows, step = p.h, max(1, turnPiece/p.w)
		}
		for j := 0; j < rows; j += step {
			r.pieces = append(r.pieces, turnRows{k, j, min(j+step, rows)})
		}
	}
	if r.piece == nil {
		r.piece = r.doPiece
	}
	r.crew.Run(len(r.pieces), max(1, min(runtime.GOMAXPROCS(0), total/minTurn)), r.piece)
	clear(r.planes[:])
	r.n = 0
}

// doPiece turns piece i.
func (r *rotator) doPiece(i, _ int) {
	t := r.pieces[i]
	p := &r.planes[t.plane]
	switch r.d {
	case 90:
		turnRight(p.dst, p.dstride, p.src, p.sstride, p.w, p.h, t.j0, t.j1)
	case 180:
		turnOver(p.dst, p.dstride, p.src, p.sstride, p.w, p.h, t.j0, t.j1)
	case 270:
		turnLeft(p.dst, p.dstride, p.src, p.sstride, p.w, p.h, t.j0, t.j1)
	}
}

// transpose8 takes eight rows of eight samples, the first sample of a row
// in the low byte of its word, and returns them with rows and columns
// exchanged: sample j of row i becomes sample i of row j. It does so in
// three steps, exchanging the two off-diagonal quarters of every square of
// two samples a side, then of four, then of eight.
func transpose8(a0, a1, a2, a3, a4, a5, a6, a7 uint64) (b0, b1, b2, b3, b4, b5, b6, b7 uint64) {
	const m1, m2, m4 = 0x00FF00FF00FF00FF, 0x0000FFFF0000FFFF, 0x00000000FFFFFFFF
	t := (a0>>8 ^ a1) & m1
	a0, a1 = a0^t<<8, a1^t
	t = (a2>>8 ^ a3) & m1
	a2, a3 = a2^t<<8, a3^t
	t = (a4>>8 ^ a5) & m1
	a4, a5 = a4^t<<8, a5^t
	t = (a6>>8 ^ a7) & m1
	a6, a7 = a6^t<<8, a7^t

	t = (a0>>16 ^ a2) & m2
	a0, a2 = a0^t<<16, a2^t
	t = (a1>>16 ^ a3) & m2
	a1, a3 = a1^t<<16, a3^t
	t = (a4>>16 ^ a6) & m2
	a4, a6 = a4^t<<16, a6^t
	t = (a5>>16 ^ a7) & m2
	a5, a7 = a5^t<<16, a7^t

	t = (a0>>32 ^ a4) & m4
	a0, a4 = a0^t<<32, a4^t
	t = (a1>>32 ^ a5) & m4
	a1, a5 = a1^t<<32, a5^t
	t = (a2>>32 ^ a6) & m4
	a2, a6 = a2^t<<32, a6^t
	t = (a3>>32 ^ a7) & m4
	a3, a7 = a3^t<<32, a7^t
	return a0, a1, a2, a3, a4, a5, a6, a7
}

// turnRight writes the rows j0 to j1-1 of a w×h plane turned a quarter turn
// clockwise: the turned plane is h wide and w high, and its sample (x, y) is
// the source's (y, h-1-x).
//
// The samples move eight rows of eight at a time, a square that is read
// along the rows of the source and written along the rows of the turned
// plane. The squares are taken across the turned rows first, so that the
// eight source rows of a step are read from end to end of the strip before
// the next eight are touched.
func turnRight(dst []byte, dstride int, src []byte, sstride, w, h, j0, j1 int) {
	le := binary.LittleEndian
	xe, ye := h&^7, j0+(j1-j0)&^7
	for x := 0; x < xe; x += 8 {
		// Row i of the square is the source row h-1-x-i.
		s := (h - 1 - x) * sstride
		for y := j0; y < ye; y += 8 {
			a0, a1, a2, a3, a4, a5, a6, a7 := transpose8(
				le.Uint64(src[s+y:]), le.Uint64(src[s-sstride+y:]),
				le.Uint64(src[s-2*sstride+y:]), le.Uint64(src[s-3*sstride+y:]),
				le.Uint64(src[s-4*sstride+y:]), le.Uint64(src[s-5*sstride+y:]),
				le.Uint64(src[s-6*sstride+y:]), le.Uint64(src[s-7*sstride+y:]))
			o := y*dstride + x
			le.PutUint64(dst[o:], a0)
			le.PutUint64(dst[o+dstride:], a1)
			le.PutUint64(dst[o+2*dstride:], a2)
			le.PutUint64(dst[o+3*dstride:], a3)
			le.PutUint64(dst[o+4*dstride:], a4)
			le.PutUint64(dst[o+5*dstride:], a5)
			le.PutUint64(dst[o+6*dstride:], a6)
			le.PutUint64(dst[o+7*dstride:], a7)
		}
	}
	// What no square of eight covers: the right of the rows done, and the
	// rows left over.
	for y := j0; y < j1; y++ {
		x0 := xe
		if y >= ye {
			x0 = 0
		}
		row := dst[y*dstride : y*dstride+h]
		for x := x0; x < h; x++ {
			row[x] = src[(h-1-x)*sstride+y]
		}
	}
}

// turnLeft writes the rows j0 to j1-1 of a w×h plane turned a quarter turn
// against the clock (three clockwise): the turned plane is h wide and w
// high, and its sample (x, y) is the source's (w-1-y, x). It works as
// turnRight does.
func turnLeft(dst []byte, dstride int, src []byte, sstride, w, h, j0, j1 int) {
	le := binary.LittleEndian
	xe, ye := h&^7, j0+(j1-j0)&^7
	for x := 0; x < xe; x += 8 {
		// Row i of the square is the source row x+i; its column j is the
		// turned row y+7-j.
		s := x * sstride
		for y := j0; y < ye; y += 8 {
			c := s + w - 8 - y
			a0, a1, a2, a3, a4, a5, a6, a7 := transpose8(
				le.Uint64(src[c:]), le.Uint64(src[c+sstride:]),
				le.Uint64(src[c+2*sstride:]), le.Uint64(src[c+3*sstride:]),
				le.Uint64(src[c+4*sstride:]), le.Uint64(src[c+5*sstride:]),
				le.Uint64(src[c+6*sstride:]), le.Uint64(src[c+7*sstride:]))
			o := y*dstride + x
			le.PutUint64(dst[o:], a7)
			le.PutUint64(dst[o+dstride:], a6)
			le.PutUint64(dst[o+2*dstride:], a5)
			le.PutUint64(dst[o+3*dstride:], a4)
			le.PutUint64(dst[o+4*dstride:], a3)
			le.PutUint64(dst[o+5*dstride:], a2)
			le.PutUint64(dst[o+6*dstride:], a1)
			le.PutUint64(dst[o+7*dstride:], a0)
		}
	}
	for y := j0; y < j1; y++ {
		x0 := xe
		if y >= ye {
			x0 = 0
		}
		row := dst[y*dstride : y*dstride+h]
		for x := x0; x < h; x++ {
			row[x] = src[x*sstride+(w-1-y)]
		}
	}
}

// turnOver writes the rows j0 to j1-1 of a w×h plane turned half a turn:
// its sample (x, y) is the source's (w-1-x, h-1-y). A row is a row of the
// source backwards, eight samples at a time.
func turnOver(dst []byte, dstride int, src []byte, sstride, w, h, j0, j1 int) {
	le := binary.LittleEndian
	for y := j0; y < j1; y++ {
		row := dst[y*dstride : y*dstride+w]
		s := src[(h-1-y)*sstride : (h-1-y)*sstride+w]
		for len(row) >= 8 && len(s) >= 8 {
			le.PutUint64(row, bits.ReverseBytes64(le.Uint64(s[len(s)-8:])))
			row, s = row[8:], s[:len(s)-8]
		}
		for x := range row {
			row[x] = s[len(s)-1-x]
		}
	}
}
