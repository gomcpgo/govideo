package kernels

// The loop filter of VP8 (RFC 6386 section 15). Its filter between the
// blocks of a macroblock is that of VP9 at width 0 (smoothLine), and the
// vector code shares its arithmetic with edge_simd.go; the filter between
// macroblocks and the simple filter are its own. EdgeLimits serve it as
// they do VP9: Limit is the interior limit, Across the edge limit and
// Thresh the threshold of high edge variance.

// VP8Edge says which of the filters of VP8 an edge takes.
type VP8Edge uint8

const (
	VP8Inner  VP8Edge = iota // an edge between blocks inside a macroblock
	VP8Macro                 // an edge between macroblocks
	VP8Simple                // either, in a frame that asks for the simple filter, which reads Across alone
)

// VP8Rows filters sixteen samples along the edge between two rows: eight
// of a from o on, and eight of b from o on, which are the same plane eight
// samples further for luma and the other plane for chroma. Nothing outside
// those lines is written; a vector version reads sixteen samples of a line
// of each from o on (VP8Columns: from four before the edge on). lim.Across
// must be below 255, which it is in every stream: the most it can be is
// (63+2)*2+9.
func VP8Rows(a, b []byte, o, stride int, kind VP8Edge, lim *EdgeLimits) {
	vp8Rows(a, b, o, stride, kind, lim)
}

// VP8Columns is VP8Rows for the edge between two columns: eight rows of a
// and eight of b, each from o on.
func VP8Columns(a, b []byte, o, stride int, kind VP8Edge, lim *EdgeLimits) {
	vp8Columns(a, b, o, stride, kind, lim)
}

func vp8RowsScalar(a, b []byte, o, stride int, kind VP8Edge, lim *EdgeLimits) {
	vp8Scalar(a, o, stride, 1, kind, lim)
	vp8Scalar(b, o, stride, 1, kind, lim)
}

func vp8ColumnsScalar(a, b []byte, o, stride int, kind VP8Edge, lim *EdgeLimits) {
	vp8Scalar(a, o, 1, stride, kind, lim)
	vp8Scalar(b, o, 1, stride, kind, lim)
}

// vp8Scalar filters eight lines across an edge, and is the definition of
// the result, which a vector version must give exactly: o is the first
// sample after the edge, s the step along a line, so that the samples
// before the edge are at o-s, o-2s and so on, and next the step to the same
// place on the following line. The arithmetic is that of RFC 6386 sections
// 15.2 and 15.3, on the samples as numbers from -128 to 127. Each kind has
// a function of its own, which is what the scalar build runs.
func vp8Scalar(pix []byte, o, s, next int, kind VP8Edge, lim *EdgeLimits) {
	limit, across, hev := int(lim.Limit), int(lim.Across), int(lim.Thresh)
	switch kind {
	case VP8Simple:
		vp8Simple(pix, o, s, next, across)
	case VP8Inner:
		vp8Inner(pix, o, s, next, limit, across, hev)
	case VP8Macro:
		vp8Macro(pix, o, s, next, limit, across, hev)
	}
}

// vp8Simple is the simple filter: the two samples at the edge change when
// the step there is within the limit.
func vp8Simple(pix []byte, o, s, next, across int) {
	for range 8 {
		p1, p0, q0, q1 := int(pix[o-2*s]), int(pix[o-s]), int(pix[o]), int(pix[o+s])
		if abs(p0-q0)*2+abs(p1-q1)>>1 <= across {
			a := signed8(signed8(p1-q1) + 3*(q0-p0))
			pix[o-s] = clip8(int32(p0 + min(a+3, 127)>>3))
			pix[o] = clip8(int32(q0 - min(a+4, 127)>>3))
		}
		o += next
	}
}

// vp8Inner filters an edge inside a macroblock when the step at it is
// within its limit and the steps on each side of it within the interior
// limit. Where one of those steps is larger than hev, the picture has an
// edge of its own there, and only the two samples at the edge change;
// otherwise the two beyond them change too, by half as much.
func vp8Inner(pix []byte, o, s, next, limit, across, hev int) {
	for range 8 {
		p3, p2, p1, p0 := int(pix[o-4*s]), int(pix[o-3*s]), int(pix[o-2*s]), int(pix[o-s])
		q0, q1, q2, q3 := int(pix[o]), int(pix[o+s]), int(pix[o+2*s]), int(pix[o+3*s])
		if abs(p0-q0)*2+abs(p1-q1)>>1 <= across &&
			abs(p3-p2) <= limit && abs(p2-p1) <= limit && abs(p1-p0) <= limit &&
			abs(q3-q2) <= limit && abs(q2-q1) <= limit && abs(q1-q0) <= limit {
			a := 3 * (q0 - p0)
			outer := abs(p1-p0) > hev || abs(q1-q0) > hev
			if outer {
				a += signed8(p1 - q1)
			}
			a = signed8(a)
			f := min(a+4, 127) >> 3
			pix[o-s] = clip8(int32(p0 + min(a+3, 127)>>3))
			pix[o] = clip8(int32(q0 - f))
			if !outer {
				f = (f + 1) >> 1
				pix[o-2*s] = clip8(int32(p1 + f))
				pix[o+s] = clip8(int32(q1 - f))
			}
		}
		o += next
	}
}

// vp8Macro filters an edge between macroblocks under the conditions of
// vp8Inner: three samples on each side change, unless the picture has an
// edge there, when the two at the edge do.
func vp8Macro(pix []byte, o, s, next, limit, across, hev int) {
	for range 8 {
		p3, p2, p1, p0 := int(pix[o-4*s]), int(pix[o-3*s]), int(pix[o-2*s]), int(pix[o-s])
		q0, q1, q2, q3 := int(pix[o]), int(pix[o+s]), int(pix[o+2*s]), int(pix[o+3*s])
		if abs(p0-q0)*2+abs(p1-q1)>>1 <= across &&
			abs(p3-p2) <= limit && abs(p2-p1) <= limit && abs(p1-p0) <= limit &&
			abs(q3-q2) <= limit && abs(q2-q1) <= limit && abs(q1-q0) <= limit {
			w := signed8(signed8(p1-q1) + 3*(q0-p0))
			if abs(p1-p0) > hev || abs(q1-q0) > hev {
				pix[o-s] = clip8(int32(p0 + min(w+3, 127)>>3))
				pix[o] = clip8(int32(q0 - min(w+4, 127)>>3))
			} else {
				a := (27*w + 63) >> 7
				pix[o-s], pix[o] = clip8(int32(p0+a)), clip8(int32(q0-a))
				a = (18*w + 63) >> 7
				pix[o-2*s], pix[o+s] = clip8(int32(p1+a)), clip8(int32(q1-a))
				a = (9*w + 63) >> 7
				pix[o-3*s], pix[o+2*s] = clip8(int32(p2+a)), clip8(int32(q2-a))
			}
		}
		o += next
	}
}
