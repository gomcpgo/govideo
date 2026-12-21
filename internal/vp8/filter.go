package vp8

import "github.com/gomcpgo/govideo/internal/kernels"

// loopFilter smooths the edges of the blocks of the macroblock at (col, row)
// of a frame (RFC 6386 section 15): its left edge, the edges between its
// columns of blocks, its top edge, the edges between its rows. Prediction
// within a frame reads the samples as they were before the filter, and each
// macroblock is filtered from what the ones before it left: see
// rowDecoder.makeRow for when it runs.
func (d *Decoder) loopFilter(f *Frame, row, col int) {
	if d.lf.level == 0 {
		return
	}
	y, u, v := &f.planes[0], &f.planes[1], &f.planes[2]
	mb := &d.mbs[(row+1)*(d.mbw+1)+col+1]
	level := d.filterLevel(mb)
	if level == 0 {
		return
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
	edge := kernels.EdgeLimits{Limit: uint8(interior), Across: uint8((level+2)*2 + interior), Thresh: uint8(hev)}
	sub := kernels.EdgeLimits{Limit: uint8(interior), Across: uint8(level*2 + interior), Thresh: uint8(hev)}

	// The kernels take sixteen lines at a time: those of the luma plane,
	// eight and eight, and the eight of each chroma plane together.
	yo := y.origin + row*16*y.stride + col*16
	macro, within := kernels.VP8Macro, kernels.VP8Inner
	if d.lf.simple {
		// The simple filter looks at the luma plane only.
		macro, within = kernels.VP8Simple, kernels.VP8Simple
	}
	if col > 0 {
		kernels.VP8Columns(y.pix, y.pix[8*y.stride:], yo, y.stride, macro, &edge)
	}
	if inner {
		for k := 4; k < 16; k += 4 {
			kernels.VP8Columns(y.pix, y.pix[8*y.stride:], yo+k, y.stride, within, &sub)
		}
	}
	if row > 0 {
		kernels.VP8Rows(y.pix, y.pix[8:], yo, y.stride, macro, &edge)
	}
	if inner {
		for k := 4; k < 16; k += 4 {
			kernels.VP8Rows(y.pix, y.pix[8:], yo+k*y.stride, y.stride, within, &sub)
		}
	}
	if d.lf.simple {
		return
	}
	// The two chroma planes are alike, so a place in one is the same place
	// in the other.
	co := u.origin + row*8*u.stride + col*8
	if col > 0 {
		kernels.VP8Columns(u.pix, v.pix, co, u.stride, macro, &edge)
	}
	if inner {
		kernels.VP8Columns(u.pix, v.pix, co+4, u.stride, within, &sub)
	}
	if row > 0 {
		kernels.VP8Rows(u.pix, v.pix, co, u.stride, macro, &edge)
	}
	if inner {
		kernels.VP8Rows(u.pix, v.pix, co+4*u.stride, u.stride, within, &sub)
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
