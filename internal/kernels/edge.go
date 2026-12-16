package kernels

// The loop filter of VP9 smooths the samples on both sides of an edge
// between two blocks (sections 8.8.5 to 8.8.5.3 of its bitstream
// specification). On a line across the edge the samples before it are
// called p0, p1 ... p7, the nearest first, and those after it q0 ... q7.

// EdgeLimits say at which edges and how the filter acts.
type EdgeLimits struct {
	Limit  uint8 // the most two neighbours on one side may differ by
	Across uint8 // the same across the edge: 2*|p0-q0| + |p1-q1|/2
	Thresh uint8 // above it, a step next to the edge is a detail of the picture
}

// SmoothRows filters the edge between two rows of a plane, for n samples
// along it: o is the place in pix of the first sample after the edge.
// width says how wide a filter the edge may have: 0 changes up to two
// samples a side and reads four, 1 changes up to three and reads four, 2
// changes up to seven and reads eight. The wider ones are for lines that
// are flat near the edge.
//
// A vector version takes 16 samples along the edge at a time, so up to 12
// past the last of n are read too and written back with the value they had:
// pix must reach that far, and nothing else may write there meanwhile.
func SmoothRows(pix []byte, o, stride, n, width int, lim *EdgeLimits) {
	smoothRows(pix, o, stride, n, width, lim)
}

// SmoothColumns is SmoothRows for the edge between two columns: n is a
// number of rows. A vector version reads, but does not write, up to 16
// samples of a row from the edge on.
func SmoothColumns(pix []byte, o, stride, n, width int, lim *EdgeLimits) {
	smoothColumns(pix, o, stride, n, width, lim)
}

func smoothRowsScalar(pix []byte, o, stride, n, width int, lim *EdgeLimits) {
	for k := range n {
		smoothLine(pix, o+k, stride, width, int(lim.Limit), int(lim.Across), int(lim.Thresh))
	}
}

func smoothColumnsScalar(pix []byte, o, stride, n, width int, lim *EdgeLimits) {
	for k := range n {
		smoothLine(pix, o+k*stride, 1, width, int(lim.Limit), int(lim.Across), int(lim.Thresh))
	}
}

// smoothLine filters one line across an edge, and is the definition of the
// result, which a vector version must give exactly: o is the first sample
// after the edge and s the step along the line. The filter is the narrow
// one, which changes up to two samples a side, unless the samples near the
// edge are all within one of each other: then, where width allows, the
// eight or sixteen samples across the edge are smoothed together.
func smoothLine(pix []byte, o, s, width, limit, across, thresh int) {
	p3, p2, p1, p0 := int(pix[o-4*s]), int(pix[o-3*s]), int(pix[o-2*s]), int(pix[o-s])
	q0, q1, q2, q3 := int(pix[o]), int(pix[o+s]), int(pix[o+2*s]), int(pix[o+3*s])
	if abs(p3-p2) > limit || abs(p2-p1) > limit || abs(p1-p0) > limit ||
		abs(q1-q0) > limit || abs(q2-q1) > limit || abs(q3-q2) > limit ||
		abs(p0-q0)*2+abs(p1-q1)/2 > across {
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

func abs(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
