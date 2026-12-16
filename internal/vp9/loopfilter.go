package vp9

import (
	"runtime"

	"github.com/gomcpgo/govideo/internal/kernels"
)

// loopFilterInit works out the filter level for each segment, reference
// frame and kind of mode (section 8.8.1), and what follows from a level.
func (d *Decoder) loopFilterInit() {
	shift := uint(d.lf.level >> 5)
	for seg := range d.lf.lvl {
		lvl := d.lf.level
		if d.seg.enabled && d.seg.on[seg][segFilter] {
			lvl = d.seg.data[seg][segFilter]
			if !d.seg.abs {
				lvl += d.lf.level
			}
			lvl = min(max(lvl, 0), 63)
		}
		for ref := range d.lf.lvl[seg] {
			for mode := range d.lf.lvl[seg][ref] {
				v := lvl
				if d.lf.deltaEnabled {
					v += d.lf.refDeltas[ref] << shift
					if ref != intraFrame {
						v += d.lf.modeDeltas[mode] << shift
					}
					v = min(max(v, 0), 63)
				}
				d.lf.lvl[seg][ref][mode] = uint8(v)
			}
		}
	}
	// The limits of the filter at each level (section 8.8.4).
	for lvl := range d.lf.limits {
		shift := 0
		if d.lf.sharpness > 4 {
			shift = 2
		} else if d.lf.sharpness > 0 {
			shift = 1
		}
		limit := max(lvl>>shift, 1)
		if d.lf.sharpness > 0 {
			limit = min(limit, 9-d.lf.sharpness)
		}
		d.lf.limits[lvl] = kernels.EdgeLimits{Limit: uint8(limit), Across: uint8(2*(lvl+2) + limit), Thresh: uint8(lvl >> 4)}
	}
}

// loopFilter smooths the edges between the blocks of the decoded frame
// (section 8.8): a superblock at a time, in each the three planes, and in
// each plane first the edges between columns and then those between rows.
//
// The rows of superblocks are filtered at the same time, each behind the
// one above it. A superblock reads and changes samples of the one above,
// near the edge between them, and the one to the right of that changes the
// last of those columns: so it waits until both are done. That also leaves
// alone the first columns of the superblock to the right, here and above,
// which kernels.SmoothRows may write back as they were.
func (d *Decoder) loopFilter() {
	rows, cols := (d.miRows+7)>>3, (d.miCols+7)>>3
	done := make([]chan struct{}, rows) // for each row, something for every superblock done
	for i := range done {
		done[i] = make(chan struct{}, cols)
	}
	d.crew.Run(rows, runtime.GOMAXPROCS(0), func(row, _ int) {
		for col := range cols {
			if row > 0 {
				if col == 0 {
					<-done[row-1]
				}
				if col+1 < cols {
					<-done[row-1]
				}
			}
			for plane := 0; plane < 3; plane++ {
				d.filterEdges(plane, 0, row*8, col*8)
				d.filterEdges(plane, 1, row*8, col*8)
			}
			done[row] <- struct{}{}
		}
	})
}

// filterEdges filters the edges of one direction in one plane of the
// superblock at (row, col), which are 4 samples apart (section 8.8.2):
// those between columns when pass is 0, between rows when it is 1. What is
// done at an edge is the same along 8 samples of it: one block of the
// frame's grid in luma, two in chroma, which go by the first of them. So it
// is decided once for them, and neighbours with the same filter are
// filtered together.
func (d *Decoder) filterEdges(plane, pass, row, col int) {
	ss := 0
	if plane > 0 {
		ss = 1
	}
	p := &d.cur.planes[plane]
	smooth, size8 := kernels.SmoothColumns, &num8x8BlocksWideLookup
	across, along := col, row // in units of 8 luma samples
	endAcross, endAlong := d.miCols, d.miRows
	stepAcross, stepAlong := 1, p.stride // in samples of the plane
	miAcross, miAlong := 1, d.miCols     // in d.mi
	if pass == 1 {
		smooth, size8 = kernels.SmoothRows, &num8x8BlocksHighLookup
		across, along = along, across
		endAcross, endAlong = endAlong, endAcross
		stepAcross, stepAlong = stepAlong, stepAcross
		miAcross, miAlong = miAlong, miAcross
	}
	endAlong = min(endAlong, along+8)

	for edge := 0; edge < 16>>ss; edge++ {
		at := across*8 + edge*(4<<ss) // in luma samples of the frame
		if at == 0 {
			continue
		}
		if at >= 8*endAcross {
			break
		}
		first := d.mi[(at>>3>>ss<<ss)*miAcross+along*miAlong:]
		origin := p.origin + (at>>ss)*stepAcross + (along*8>>ss)*stepAlong
		start, runWidth, runLevel := 0, 0, uint8(0) // the run not yet filtered, and from which block on
		for m := 0; along+m < endAlong; m += 1 << ss {
			width, level := 0, uint8(0)
			mi := &first[m*miAlong]
			txSize, size := mi.txSize, mi.size
			if plane > 0 {
				txSize = mi.uvTxSize
				size = max(size, block16x16)
			}
			// An edge is filtered between two blocks, and between two
			// transform blocks that have coefficients or are predicted
			// within the frame. But not along the last column of an odd
			// count, between rows of chroma: the edge would lie outside
			// the frame.
			if at&(8*int(size8[size])-1) == 0 ||
				edge&(1<<txSize-1) == 0 && (mi.ref[0] == intraFrame || !mi.skip) &&
					!(pass == 1 && ss == 1 && edge&1 == 1 && along+m == d.miCols-1) {
				// How wide a filter the edge may have (section 8.8.3).
				level = mi.level
				width = int(min(txSize, 2))
				if txSize == 0 && edge&7 == 0 || ss == 1 && width == 2 && at>>3 == endAcross-1 {
					width = 1
				}
			}
			if level != runLevel || width != runWidth {
				if runLevel != 0 {
					smooth(p.pix, origin+(start*8>>ss)*stepAlong, p.stride, (m-start)*8>>ss, runWidth, &d.lf.limits[runLevel])
				}
				start, runWidth, runLevel = m, width, level
			}
		}
		if runLevel != 0 {
			smooth(p.pix, origin+(start*8>>ss)*stepAlong, p.stride, (endAlong-along-start)*8>>ss, runWidth, &d.lf.limits[runLevel])
		}
	}
}
