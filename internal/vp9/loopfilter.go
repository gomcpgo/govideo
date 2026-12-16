package vp9

import "runtime"

// loopFilterInit works out the filter level for each segment, reference
// frame and kind of mode (section 8.8.1).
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
				d.lf.lvl[seg][ref][mode] = v
			}
		}
	}
}

// loopFilter smooths the edges between the blocks of the decoded frame
// (section 8.8): a superblock at a time, in each the three planes, and in
// each plane first the edges between columns and then those between rows.
//
// The rows of superblocks are filtered at the same time, each behind the
// one above it. A superblock reads and changes samples of the one above,
// near the edge between them, and the one to the right of that changes the
// last of those columns: so it waits until both are done.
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
// done at an edge is the same along the 8 luma samples of one block of the
// frame's grid, so it is decided once for them.
func (d *Decoder) filterEdges(plane, pass, row, col int) {
	ss := 0
	if plane > 0 {
		ss = 1
	}
	p := &d.cur.planes[plane]
	step, next := 1, p.stride // across the edge, and along it
	if pass == 1 {
		step, next = p.stride, 1
	}
	for edge := 0; edge < 16>>ss; edge++ {
		for m := 0; m < 8; m++ {
			// The first of the samples, in luma samples of the frame.
			x, y := col*8+edge*(4<<ss), (row+m)*8
			if pass == 1 {
				x, y = (col+m)*8, row*8+edge*(4<<ss)
			}
			if x >= 8*d.miCols || y >= 8*d.miRows || pass == 0 && x == 0 || pass == 1 && y == 0 {
				continue
			}
			mi := &d.mi[(y>>3>>ss<<ss)*d.miCols+x>>3>>ss<<ss]
			txSize := mi.txSize
			size := mi.size
			if plane > 0 {
				txSize = 0
				if mi.size >= block8x8 {
					txSize = min(mi.txSize, maxTxSizeLookup[ssSizeLookup[mi.size][1][1]])
				}
				size = max(size, block16x16)
			}
			// An edge is filtered between two blocks, and between two
			// transform blocks that have coefficients or are predicted
			// within the frame.
			apply := false
			if pass == 0 {
				apply = x%(8*int(num8x8BlocksWideLookup[size])) == 0
			} else {
				apply = y%(8*int(num8x8BlocksHighLookup[size])) == 0
			}
			if !apply && edge&(1<<txSize-1) == 0 && (mi.ref[0] == intraFrame || !mi.skip) {
				// But not along the last column of an odd count, between
				// rows of chroma: the edge would lie outside the frame.
				apply = !(pass == 1 && ss == 1 && d.miCols&1 == 1 && edge&1 == 1 && x+8 >= d.miCols*8)
			}
			kind := 0
			if mi.yMode == nearestMV || mi.yMode == nearMV || mi.yMode == newMV {
				kind = 1
			}
			lvl := d.lf.lvl[mi.segment][mi.ref[0]][kind]
			if !apply || lvl == 0 {
				continue
			}

			// How wide a filter the edge may have (section 8.8.3), and
			// its limits (section 8.8.4).
			width := min(txSize, 2)
			if txSize == 0 && edge&7 == 0 {
				width = 1
			}
			if ss == 1 && width == 2 && (pass == 0 && x>>3 == d.miCols-1 || pass == 1 && y>>3 == d.miRows-1) {
				width = 1
			}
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
			blimit := 2*(lvl+2) + limit
			thresh := lvl >> 4

			o := p.origin + (y>>ss)*p.stride + x>>ss
			for k := 0; k < 8>>ss; k++ {
				filterSample(p.pix, o+k*next, step, int(width), limit, blimit, thresh)
			}
		}
	}
}

// filterSample filters the samples on a line across an edge (section
// 8.8.5): o is the first sample after the edge and s the step along the
// line. The filter is the narrow one, which changes up to two samples a
// side, unless the samples near the edge are all within one of each other:
// then, where width allows, the eight or sixteen samples across the edge
// are smoothed together.
func filterSample(pix []byte, o, s, width, limit, blimit, thresh int) {
	p3, p2, p1, p0 := int(pix[o-4*s]), int(pix[o-3*s]), int(pix[o-2*s]), int(pix[o-s])
	q0, q1, q2, q3 := int(pix[o]), int(pix[o+s]), int(pix[o+2*s]), int(pix[o+3*s])
	if abs(p3-p2) > limit || abs(p2-p1) > limit || abs(p1-p0) > limit ||
		abs(q1-q0) > limit || abs(q2-q1) > limit || abs(q3-q2) > limit ||
		abs(p0-q0)*2+abs(p1-q1)/2 > blimit {
		return
	}
	if width == 0 || abs(p1-p0) > 1 || abs(q1-q0) > 1 || abs(p2-p0) > 1 ||
		abs(q2-q0) > 1 || abs(p3-p0) > 1 || abs(q3-q0) > 1 {
		// The narrow filter (section 8.8.5.2), on the samples as numbers
		// from -128 to 127.
		hev := abs(p1-p0) > thresh || abs(q1-q0) > thresh
		f := 0
		if hev {
			f = signed8(p1 - q1)
		}
		f = signed8(f + 3*(q0-p0))
		f1, f2 := signed8(f+4)>>3, signed8(f+3)>>3
		pix[o] = byte(signed8(q0-128-f1) + 128)
		pix[o-s] = byte(signed8(p0-128+f2) + 128)
		if !hev {
			f = (f1 + 1) >> 1
			pix[o+s] = byte(signed8(q1-128-f) + 128)
			pix[o-2*s] = byte(signed8(p1-128+f) + 128)
		}
		return
	}
	// The wide filters (section 8.8.5.3): each sample becomes the mean of
	// those within n of it, itself counted twice, with the last sample of
	// each side standing for all beyond it. v holds the samples from the
	// farthest before the edge to the farthest after it.
	if width == 2 {
		var v [16]int
		wide := true
		for k := 0; k < 4; k++ {
			v[k], v[15-k] = int(pix[o-(8-k)*s]), int(pix[o+(7-k)*s])
			wide = wide && abs(v[k]-p0) <= 1 && abs(v[15-k]-q0) <= 1
		}
		if wide {
			v[4], v[5], v[6], v[7], v[8], v[9], v[10], v[11] = p3, p2, p1, p0, q0, q1, q2, q3
			// The sum of the fifteen around the first sample that
			// changes, which then moves a sample at a time.
			sum := 8*v[0] + v[1] + v[2] + v[3] + v[4] + v[5] + v[6] + v[7]
			for i := 1; i < 15; i++ {
				sum += v[min(i+7, 15)] - v[max(i-8, 0)]
				pix[o+(i-8)*s] = byte((sum + v[i] + 8) >> 4)
			}
			return
		}
	}
	v := [8]int{p3, p2, p1, p0, q0, q1, q2, q3}
	sum := 4*p3 + p2 + p1 + p0
	for i := 1; i < 7; i++ {
		sum += v[min(i+3, 7)] - v[max(i-4, 0)]
		pix[o+(i-4)*s] = byte((sum + v[i] + 4) >> 3)
	}
}

func signed8(v int) int { return min(max(v, -128), 127) }
