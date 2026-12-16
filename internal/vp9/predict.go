package vp9

import "errors"

// predictIntra predicts a transform block of the frame from the samples
// above it and to its left (section 8.5.1). Where there are none it reads
// fixed values; past the frame's last column or row, the last sample.
// Samples above and to the right are read for blocks of four only, and
// then only inside the block being decoded.
func (d *tileDecoder) predictIntra(plane, x, y int, haveLeft, haveAbove, notOnRight bool, txSize uint8, part int) {
	b := &d.block
	mode := b.uvMode
	ss := 1
	if plane == 0 {
		ss = 0
		mode = b.yMode
		if b.miSize < block8x8 {
			mode = b.subModes[part]
		}
	}
	size := 4 << txSize
	maxX, maxY := d.miCols*8>>ss-1, d.miRows*8>>ss-1
	p := &d.cur.planes[plane]
	pix, s := p.pix, p.stride
	o := p.origin + y*s + x

	// The edge: a[1+i] is the sample above column i, a[0] the corner; l
	// the samples to the left.
	var a [65]int
	var l [32]int
	if haveAbove {
		row := o - s - x
		for i := 0; i < size; i++ {
			a[1+i] = int(pix[row+min(maxX, x+i)])
		}
		for i := size; i < 2*size; i++ {
			a[1+i] = a[size]
			if notOnRight && txSize == 0 {
				a[1+i] = int(pix[row+min(maxX, x+i)])
			}
		}
		a[0] = 129
		if haveLeft {
			a[0] = int(pix[row+min(maxX, x-1)])
		}
	} else {
		for i := range a[:1+2*size] {
			a[i] = 127
		}
	}
	for i := 0; i < size; i++ {
		l[i] = 129
		if haveLeft {
			l[i] = int(pix[o+(min(maxY, y+i)-y)*s-1])
		}
	}
	above := a[1:]
	f3 := func(x, y, z int) byte { return byte((x + 2*y + z + 2) >> 2) }
	f2 := func(x, y int) byte { return byte((x + y + 1) >> 1) }
	at := func(i, j int) *byte { return &pix[o+i*s+j] }

	switch mode {
	case vPred:
		for i := 0; i < size; i++ {
			for j := 0; j < size; j++ {
				*at(i, j) = byte(above[j])
			}
		}
	case hPred:
		for i := 0; i < size; i++ {
			for j := 0; j < size; j++ {
				*at(i, j) = byte(l[i])
			}
		}
	case d207Pred:
		for j := 0; j < size; j++ {
			*at(size-1, j) = byte(l[size-1])
		}
		for i := 0; i < size-1; i++ {
			*at(i, 0) = f2(l[i], l[i+1])
		}
		for i := 0; i < size-2; i++ {
			*at(i, 1) = f3(l[i], l[i+1], l[i+2])
		}
		*at(size-2, 1) = f3(l[size-2], l[size-1], l[size-1])
		for i := size - 2; i >= 0; i-- {
			for j := 2; j < size; j++ {
				*at(i, j) = *at(i+1, j-2)
			}
		}
	case d45Pred:
		for i := 0; i < size; i++ {
			for j := 0; j < size; j++ {
				if i+j+2 < 2*size {
					*at(i, j) = f3(above[i+j], above[i+j+1], above[i+j+2])
				} else {
					*at(i, j) = byte(above[2*size-1])
				}
			}
		}
	case d63Pred:
		for i := 0; i < size; i++ {
			for j := 0; j < size; j++ {
				k := i/2 + j
				if i&1 == 1 {
					*at(i, j) = f3(above[k], above[k+1], above[k+2])
				} else {
					*at(i, j) = f2(above[k], above[k+1])
				}
			}
		}
	case d117Pred:
		for j := 0; j < size; j++ {
			*at(0, j) = f2(a[j], a[j+1])
		}
		*at(1, 0) = f3(l[0], a[0], a[1])
		for j := 1; j < size; j++ {
			*at(1, j) = f3(a[j-1], a[j], a[j+1])
		}
		*at(2, 0) = f3(a[0], l[0], l[1])
		for i := 3; i < size; i++ {
			*at(i, 0) = f3(l[i-3], l[i-2], l[i-1])
		}
		for i := 2; i < size; i++ {
			for j := 1; j < size; j++ {
				*at(i, j) = *at(i-2, j-1)
			}
		}
	case d135Pred:
		*at(0, 0) = f3(l[0], a[0], a[1])
		for j := 1; j < size; j++ {
			*at(0, j) = f3(a[j-1], a[j], a[j+1])
		}
		*at(1, 0) = f3(a[0], l[0], l[1])
		for i := 2; i < size; i++ {
			*at(i, 0) = f3(l[i-2], l[i-1], l[i])
		}
		for i := 1; i < size; i++ {
			for j := 1; j < size; j++ {
				*at(i, j) = *at(i-1, j-1)
			}
		}
	case d153Pred:
		*at(0, 0) = f2(l[0], a[0])
		for i := 1; i < size; i++ {
			*at(i, 0) = f2(l[i-1], l[i])
		}
		*at(0, 1) = f3(l[0], a[0], a[1])
		*at(1, 1) = f3(a[0], l[0], l[1])
		for i := 2; i < size; i++ {
			*at(i, 1) = f3(l[i-2], l[i-1], l[i])
		}
		for j := 2; j < size; j++ {
			*at(0, j) = f3(a[j-2], a[j-1], a[j])
		}
		for i := 1; i < size; i++ {
			for j := 2; j < size; j++ {
				*at(i, j) = *at(i-1, j-2)
			}
		}
	case tmPred:
		for i := 0; i < size; i++ {
			for j := 0; j < size; j++ {
				*at(i, j) = clip(int32(above[j] + l[i] - a[0]))
			}
		}
	default: // dcPred
		sum, n := 0, 0
		if haveAbove {
			for _, v := range above[:size] {
				sum += v
			}
			n += size
		}
		if haveLeft {
			for _, v := range l[:size] {
				sum += v
			}
			n += size
		}
		dc := byte(128)
		if n > 0 {
			dc = byte((sum + n/2) / n)
		}
		for i := 0; i < size; i++ {
			for j := 0; j < size; j++ {
				*at(i, j) = dc
			}
		}
	}
}

// predictInter predicts w by h samples of a plane at (x, y) from the
// block's reference frame, or from the mean of its two (section 8.5.2).
// part says which quarter of a block smaller than 8 by 8 this is.
func (d *tileDecoder) predictInter(plane, x, y, w, h, part int) {
	b := &d.block
	ss := 0
	if plane > 0 {
		ss = 1
	}
	dst := &d.cur.planes[plane]
	out := dst.pix[dst.origin+y*dst.stride+x:]
	for list := 0; list < 2 && (list == 0 || b.ref[1] > intraFrame); list++ {
		// The vector (section 8.5.2.1): a chroma block of a luma block
		// in four parts moves by the mean of their vectors.
		mv := b.mvs[list][part]
		if plane > 0 && b.miSize < block8x8 {
			var row, col int
			for _, v := range b.mvs[list] {
				row, col = row+int(v.row), col+int(v.col)
			}
			q4 := func(v int) int16 {
				if v < 0 {
					return int16((v - 2) / 4)
				}
				return int16((v + 2) / 4)
			}
			mv = motion{q4(row), q4(col)}
		}

		// In sixteenths of a sample of this plane, and held to where the
		// block with the filter's reach still touches the frame (section
		// 8.5.2.2).
		bh, bw := int(num8x8BlocksHighLookup[b.miSize]), int(num8x8BlocksWideLookup[b.miSize])
		top, bottom := (-b.miRow*8*16)>>ss, ((d.miRows-bh-b.miRow)*8*16)>>ss
		left, right := (-b.miCol*8*16)>>ss, ((d.miCols-bw-b.miCol)*8*16)>>ss
		spelX, spelY := (4+bw*8>>ss)<<4, (4+bh*8>>ss)<<4
		mvRow := min(max(2*int(mv.row)>>ss, top-spelY), bottom+spelY-16)
		mvCol := min(max(2*int(mv.col)>>ss, left-spelX), right+spelX-16)

		ref := d.store[d.refIdx[b.ref[list]-lastFrame]]
		to := out
		stride := dst.stride
		if list == 1 {
			to, stride = b.second[:], 64
		}
		filters := &subpelFilters[b.interp]
		if ref.Width == d.width && ref.Height == d.height {
			d.predictBlock(to, stride, &ref.planes[plane], x*16+mvCol, y*16+mvRow, w, h, filters)
		} else if !d.predictScaled(to, stride, ref, plane, x, y, mvCol, mvRow, w, h, filters) {
			return
		}
	}
	if b.ref[1] > intraFrame {
		for i := 0; i < h; i++ {
			row, add := out[i*dst.stride:][:w], b.second[i*64:][:w]
			for j := range row {
				row[j] = byte((int(row[j]) + int(add[j]) + 1) >> 1)
			}
		}
	}
}

// predictBlock is the block prediction of section 8.5.2.4 from a frame of
// the size of the one being decoded: w by h samples from ref at (x, y),
// which is in sixteenths of a sample. The filter runs along the rows first
// and then down the columns, each pass rounded to 8 bits; a pass at a whole
// sample changes nothing and is left out. Outside the reference picture the
// plane holds the nearest sample of it, as far as a vector can reach.
func (d *tileDecoder) predictBlock(dst []byte, ds int, ref *plane, x, y, w, h int, filters *[16][8]int16) {
	fx, fy := x&15, y&15
	s := ref.stride
	o := ref.origin + (y>>4)*s + x>>4
	switch {
	case fx == 0 && fy == 0:
		for i := 0; i < h; i++ {
			copy(dst[i*ds:][:w], ref.pix[o+i*s:])
		}
	case fy == 0:
		filterRows(dst, ds, ref.pix[o-3:], s, w, h, &filters[fx])
	case fx == 0:
		filterColumns(dst, ds, ref.pix[o-3*s:], s, w, h, &filters[fy])
	default:
		tmp := d.block.intermediate[:]
		filterRows(tmp, 64, ref.pix[o-3*s-3:], s, w, h+7, &filters[fx])
		filterColumns(dst, ds, tmp, 64, w, h, &filters[fy])
	}
}

// filterRows writes w by h samples, each the eight samples of src from its
// place on, in the row, weighted by f.
func filterRows(dst []byte, ds int, src []byte, ss, w, h int, f *[8]int16) {
	f0, f1, f2, f3, f4, f5, f6, f7 := int32(f[0]), int32(f[1]), int32(f[2]), int32(f[3]), int32(f[4]), int32(f[5]), int32(f[6]), int32(f[7])
	for y := 0; y < h; y++ {
		in := src[y*ss:][:w+7]
		out := dst[y*ds:][:w]
		for x := range out {
			t := in[x : x+8 : x+8]
			v := (int32(t[0])*f0 + int32(t[1])*f1 + int32(t[2])*f2 + int32(t[3])*f3 +
				int32(t[4])*f4 + int32(t[5])*f5 + int32(t[6])*f6 + int32(t[7])*f7 + 64) >> 7
			if uint32(v) > 255 {
				v = ^v >> 31 & 255
			}
			out[x] = byte(v)
		}
	}
}

// filterColumns is filterRows down the columns: each sample is made of the
// eight of src from its place on, one row apart.
func filterColumns(dst []byte, ds int, src []byte, ss, w, h int, f *[8]int16) {
	f0, f1, f2, f3, f4, f5, f6, f7 := int32(f[0]), int32(f[1]), int32(f[2]), int32(f[3]), int32(f[4]), int32(f[5]), int32(f[6]), int32(f[7])
	for y := 0; y < h; y++ {
		out := dst[y*ds:][:w]
		r0, r1, r2, r3 := src[y*ss:][:w], src[(y+1)*ss:][:w], src[(y+2)*ss:][:w], src[(y+3)*ss:][:w]
		r4, r5, r6, r7 := src[(y+4)*ss:][:w], src[(y+5)*ss:][:w], src[(y+6)*ss:][:w], src[(y+7)*ss:][:w]
		for x := range out {
			v := (int32(r0[x])*f0 + int32(r1[x])*f1 + int32(r2[x])*f2 + int32(r3[x])*f3 +
				int32(r4[x])*f4 + int32(r5[x])*f5 + int32(r6[x])*f6 + int32(r7[x])*f7 + 64) >> 7
			if uint32(v) > 255 {
				v = ^v >> 31 & 255
			}
			out[x] = byte(v)
		}
	}
}

// predictScaled is the prediction from a reference frame of another size
// (sections 8.5.2.3 and 8.5.2.4): the place in the reference frame and the
// step between samples are scaled, and every sample has its own place
// between the reference's samples. It reports false, and fails the frame,
// when the reference frame is of a size the format does not allow here.
func (d *tileDecoder) predictScaled(dst []byte, ds int, ref *Frame, plane, x, y, mvCol, mvRow, w, h int, filters *[16][8]int16) bool {
	if 2*d.width < ref.Width || 2*d.height < ref.Height || d.width > 16*ref.Width || d.height > 16*ref.Height {
		d.fail(errors.New("vp9: a block refers to a frame of a size it cannot use"))
		return false
	}
	ss := 0
	if plane > 0 {
		ss = 1
	}
	xScale, yScale := ref.Width<<14/d.width, ref.Height<<14/d.height
	fracX := 16 * (x << ss) * xScale >> 14 & 15
	fracY := 16 * (y << ss) * yScale >> 14 & 15
	startX := (x*xScale>>14)<<4 + mvCol*xScale>>14 + fracX
	startY := (y*yScale>>14)<<4 + mvRow*yScale>>14 + fracY
	stepX, stepY := 16*xScale>>14, 16*yScale>>14
	lastX, lastY := (ref.Width+ss)>>ss-1, (ref.Height+ss)>>ss-1
	p := &ref.planes[plane]

	rows := ((h-1)*stepY+15)>>4 + 8
	tmp := make([]byte, rows*w)
	for r := 0; r < rows; r++ {
		line := p.pix[p.origin+min(max(startY>>4+r-3, 0), lastY)*p.stride:]
		for c := 0; c < w; c++ {
			at := startX + stepX*c
			f := &filters[at&15]
			sum := int32(64)
			for t := 0; t < 8; t++ {
				sum += int32(f[t]) * int32(line[min(max(at>>4+t-3, 0), lastX)])
			}
			tmp[r*w+c] = clip(sum >> 7)
		}
	}
	for r := 0; r < h; r++ {
		at := startY&15 + stepY*r
		f := &filters[at&15]
		for c := 0; c < w; c++ {
			sum := int32(64)
			for t := 0; t < 8; t++ {
				sum += int32(f[t]) * int32(tmp[(at>>4+t)*w+c])
			}
			dst[r*ds+c] = clip(sum >> 7)
		}
	}
	return true
}
