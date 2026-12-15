package vp8

// loopFilter smooths the edges between the blocks of a decoded frame (RFC
// 6386 section 15). It runs when the whole frame is made, since prediction
// within a frame reads the samples as they were before it; the macroblocks
// are filtered in order, each reading what the ones before it left: its
// left edge, the edges between its columns of blocks, its top edge, the
// edges between its rows.
func (d *Decoder) loopFilter(f *Frame) {
	y, u, v := &f.planes[0], &f.planes[1], &f.planes[2]
	for row := 0; row < d.mbh; row++ {
		for col := 0; col < d.mbw; col++ {
			mb := &d.mbs[(row+1)*(d.mbw+1)+col+1]
			level := d.filterLevel(mb)
			if level == 0 {
				continue
			}
			// The limit on the steps beside an edge, lower for a sharper
			// picture, and the step that marks a real edge in the picture,
			// which is then filtered less.
			interior := level
			if d.lf.sharpness > 0 {
				interior >>= 1
				if d.lf.sharpness > 4 {
					interior >>= 1
				}
				interior = min(interior, 9-d.lf.sharpness)
			}
			interior = max(interior, 1)
			hev := 0
			if level >= 15 {
				hev++
			}
			if level >= 40 {
				hev++
			}
			if level >= 20 && !d.key {
				hev++
			}
			// The edges inside a macroblock are left alone when it has no
			// coefficients and is predicted whole.
			inner := mb.coded || mb.yMode == predB || mb.yMode == mvSplit
			mbLimit, subLimit := (level+2)*2+interior, level*2+interior

			yo := y.origin + row*16*y.stride + col*16
			if d.lf.simple {
				// The simple filter looks at the luma plane only.
				if col > 0 {
					simpleEdge(y.pix, yo, 1, y.stride, mbLimit)
				}
				if inner {
					for k := 4; k < 16; k += 4 {
						simpleEdge(y.pix, yo+k, 1, y.stride, subLimit)
					}
				}
				if row > 0 {
					simpleEdge(y.pix, yo, y.stride, 1, mbLimit)
				}
				if inner {
					for k := 4; k < 16; k += 4 {
						simpleEdge(y.pix, yo+k*y.stride, y.stride, 1, subLimit)
					}
				}
				continue
			}
			uo := u.origin + row*8*u.stride + col*8
			vo := v.origin + row*8*v.stride + col*8
			if col > 0 {
				mbEdge(y.pix, yo, 1, y.stride, 16, mbLimit, interior, hev)
				mbEdge(u.pix, uo, 1, u.stride, 8, mbLimit, interior, hev)
				mbEdge(v.pix, vo, 1, v.stride, 8, mbLimit, interior, hev)
			}
			if inner {
				for k := 4; k < 16; k += 4 {
					subEdge(y.pix, yo+k, 1, y.stride, 16, subLimit, interior, hev)
				}
				subEdge(u.pix, uo+4, 1, u.stride, 8, subLimit, interior, hev)
				subEdge(v.pix, vo+4, 1, v.stride, 8, subLimit, interior, hev)
			}
			if row > 0 {
				mbEdge(y.pix, yo, y.stride, 1, 16, mbLimit, interior, hev)
				mbEdge(u.pix, uo, u.stride, 1, 8, mbLimit, interior, hev)
				mbEdge(v.pix, vo, v.stride, 1, 8, mbLimit, interior, hev)
			}
			if inner {
				for k := 4; k < 16; k += 4 {
					subEdge(y.pix, yo+k*y.stride, y.stride, 1, 16, subLimit, interior, hev)
				}
				subEdge(u.pix, uo+4*u.stride, u.stride, 1, 8, subLimit, interior, hev)
				subEdge(v.pix, vo+4*v.stride, v.stride, 1, 8, subLimit, interior, hev)
			}
		}
	}
}

// filterLevel returns the strength of the filter for a macroblock: the
// frame's, or its segment's, changed by what the frame states for the
// macroblock's reference frame and kind of prediction (RFC 6386 sections
// 9.4 and 15.4).
func (d *Decoder) filterLevel(mb *mbInfo) int {
	level := d.lf.level
	if d.seg.enabled {
		if d.seg.abs {
			level = d.seg.level[mb.segment]
		} else {
			level += d.seg.level[mb.segment]
		}
	}
	level = min(max(level, 0), 63)
	if d.lf.deltas {
		level += d.lf.refDelta[mb.ref]
		switch {
		case mb.ref == refIntra:
			if mb.yMode == predB {
				level += d.lf.modeDelta[0]
			}
		case mb.yMode == mvZero:
			level += d.lf.modeDelta[1]
		case mb.yMode == mvSplit:
			level += d.lf.modeDelta[3]
		default:
			level += d.lf.modeDelta[2]
		}
		level = min(max(level, 0), 63)
	}
	return level
}

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func signed8(v int) int { return min(max(v, -128), 127) }

// The filters work on the samples on a line across an edge: o is the first
// sample after the edge, s the step along the line, so that the samples
// before the edge are at o-s, o-2s and so on. next is the step to the same
// place on the following line. The arithmetic is that of RFC 6386 sections
// 15.2 and 15.3, on the samples as numbers from -128 to 127.

// simpleEdge filters 16 samples of an edge by the samples next to it alone:
// the two at the edge change when the step there is within the limit.
func simpleEdge(pix []byte, o, s, next, limit int) {
	for i := 0; i < 16; i++ {
		p1, p0, q0, q1 := int(pix[o-2*s]), int(pix[o-s]), int(pix[o]), int(pix[o+s])
		if abs(p0-q0)*2+abs(p1-q1)>>1 <= limit {
			a := signed8(signed8(p1-q1) + 3*(q0-p0))
			pix[o-s] = clamp(p0 + min(a+3, 127)>>3)
			pix[o] = clamp(q0 - min(a+4, 127)>>3)
		}
		o += next
	}
}

// subEdge filters an edge between two blocks of one macroblock, n samples
// long. An edge is filtered when the step at it is within its limit and
// the steps on each side of it within the interior limit. Where one of
// those steps is larger than hev, the picture has an edge of its own there,
// and only the two samples at the edge change; otherwise the two beyond
// them change too, by half as much.
func subEdge(pix []byte, o, s, next, n, limit, interior, hev int) {
	for i := 0; i < n; i++ {
		p3, p2, p1, p0 := int(pix[o-4*s]), int(pix[o-3*s]), int(pix[o-2*s]), int(pix[o-s])
		q0, q1, q2, q3 := int(pix[o]), int(pix[o+s]), int(pix[o+2*s]), int(pix[o+3*s])
		if abs(p0-q0)*2+abs(p1-q1)>>1 <= limit &&
			abs(p3-p2) <= interior && abs(p2-p1) <= interior && abs(p1-p0) <= interior &&
			abs(q3-q2) <= interior && abs(q2-q1) <= interior && abs(q1-q0) <= interior {
			a := 3 * (q0 - p0)
			outer := abs(p1-p0) > hev || abs(q1-q0) > hev
			if outer {
				a += signed8(p1 - q1)
			}
			a = signed8(a)
			f := min(a+4, 127) >> 3
			pix[o-s] = clamp(p0 + min(a+3, 127)>>3)
			pix[o] = clamp(q0 - f)
			if !outer {
				f = (f + 1) >> 1
				pix[o-2*s] = clamp(p1 + f)
				pix[o+s] = clamp(q1 - f)
			}
		}
		o += next
	}
}

// mbEdge filters an edge between two macroblocks, n samples long, under the
// same conditions as subEdge: three samples on each side change, unless the
// picture has an edge there, when the two at the edge do.
func mbEdge(pix []byte, o, s, next, n, limit, interior, hev int) {
	for i := 0; i < n; i++ {
		p3, p2, p1, p0 := int(pix[o-4*s]), int(pix[o-3*s]), int(pix[o-2*s]), int(pix[o-s])
		q0, q1, q2, q3 := int(pix[o]), int(pix[o+s]), int(pix[o+2*s]), int(pix[o+3*s])
		if abs(p0-q0)*2+abs(p1-q1)>>1 <= limit &&
			abs(p3-p2) <= interior && abs(p2-p1) <= interior && abs(p1-p0) <= interior &&
			abs(q3-q2) <= interior && abs(q2-q1) <= interior && abs(q1-q0) <= interior {
			w := signed8(signed8(p1-q1) + 3*(q0-p0))
			if abs(p1-p0) > hev || abs(q1-q0) > hev {
				pix[o-s] = clamp(p0 + min(w+3, 127)>>3)
				pix[o] = clamp(q0 - min(w+4, 127)>>3)
			} else {
				a := (27*w + 63) >> 7
				pix[o-s], pix[o] = clamp(p0+a), clamp(q0-a)
				a = (18*w + 63) >> 7
				pix[o-2*s], pix[o+s] = clamp(p1+a), clamp(q1-a)
				a = (9*w + 63) >> 7
				pix[o-3*s], pix[o+2*s] = clamp(p2+a), clamp(q2-a)
			}
		}
		o += next
	}
}
