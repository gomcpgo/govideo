package vp9

import "errors"

// tile is the state of the tile being decoded: where it lies, in units of
// 8 samples, and what is remembered of the blocks above and to the left
// for choosing probabilities (section 7.4).
type tile struct {
	bd                        boolDecoder
	miRowStart, miRowEnd      int
	miColStart, miColEnd      int
	aboveNonzero, leftNonzero [3][]uint8 // by 4 samples: whether the transform block there had coefficients
	abovePartition, leftPart  []uint8
	aboveSegPred, leftSegPred []uint8
	err                       error // the first thing found wrong in the frame
}

// decodeTiles decodes the tiles of a frame, which are the data after the
// two headers: each but the last after its size in four bytes (section
// 6.4).
func (d *Decoder) decodeTiles(data []byte) error {
	cols, rows := (d.miCols+7)>>3<<3, (d.miRows+7)>>3<<3
	if len(d.abovePartition) != cols || len(d.leftPart) != rows {
		for i := range d.aboveNonzero {
			d.aboveNonzero[i] = make([]uint8, 2*cols)
			d.leftNonzero[i] = make([]uint8, 2*rows)
		}
		d.abovePartition, d.leftPart = make([]uint8, cols), make([]uint8, rows)
		d.aboveSegPred, d.leftSegPred = make([]uint8, cols), make([]uint8, rows)
	}
	for i := range d.aboveNonzero {
		clear(d.aboveNonzero[i])
	}
	clear(d.abovePartition)
	clear(d.aboveSegPred)
	d.err = nil
	d.loopFilterInit()

	offset := func(n, mis, log2 int) int {
		return min(n*((mis+7)>>3)>>log2<<3, mis)
	}
	tileCols, tileRows := 1<<d.tileColsLog2, 1<<d.tileRowsLog2
	for tr := 0; tr < tileRows; tr++ {
		for tc := 0; tc < tileCols; tc++ {
			size := len(data)
			if tr < tileRows-1 || tc < tileCols-1 {
				if len(data) < 4 {
					return errShort
				}
				size = int(data[0])<<24 | int(data[1])<<16 | int(data[2])<<8 | int(data[3])
				data = data[4:]
				if size > len(data) {
					return errShort
				}
			}
			d.miRowStart, d.miRowEnd = offset(tr, d.miRows, d.tileRowsLog2), offset(tr+1, d.miRows, d.tileRowsLog2)
			d.miColStart, d.miColEnd = offset(tc, d.miCols, d.tileColsLog2), offset(tc+1, d.miCols, d.tileColsLog2)
			if err := d.bd.init(data[:size]); err != nil {
				return err
			}
			data = data[size:]
			for r := d.miRowStart; r < d.miRowEnd; r += 8 {
				for i := range d.leftNonzero {
					clear(d.leftNonzero[i])
				}
				clear(d.leftPart)
				clear(d.leftSegPred)
				for c := d.miColStart; c < d.miColEnd; c += 8 {
					d.decodePartition(r, c, block64x64)
				}
			}
			if d.err != nil {
				return d.err
			}
		}
	}
	return nil
}

// decodePartition reads how the square block of the given size at (r, c)
// is divided, and decodes its parts (section 6.4.3).
func (d *Decoder) decodePartition(r, c int, size uint8) {
	if r >= d.miRows || c >= d.miCols {
		return
	}
	num8 := int(num8x8BlocksWideLookup[size])
	half := num8 >> 1
	hasRows, hasCols := r+half < d.miRows, c+half < d.miCols

	// The context: whether the blocks above and to the left are divided
	// as far down as this size.
	bsl := int(miWidthLog2Lookup[size])
	above, left := uint8(0), uint8(0)
	for i := 0; i < num8; i++ {
		above |= d.abovePartition[c+i]
		left |= d.leftPart[r+i]
	}
	ctx := bsl * 4
	if left&(1<<(3-bsl)) != 0 {
		ctx += 2
	}
	if above&(1<<(3-bsl)) != 0 {
		ctx++
	}
	probs := &d.probs.partition[ctx]
	if d.intra {
		probs = &kfPartitionProbs[ctx]
	}
	partition := 3 // divided in four
	switch {
	case hasRows && hasCols:
		partition = d.bd.tree(partitionTree[:], probs[:])
	case hasCols:
		partition = 1 + 2*d.bd.bool(probs[1])
	case hasRows:
		partition = 2 + d.bd.bool(probs[2])
	}
	if !d.errorRes && !d.parallel {
		d.counts.partition[ctx][partition]++
	}

	sub := subsizeLookup[partition][size]
	switch {
	case sub > block64x64:
		d.fail(errors.New("vp9: a block divided in a way its size does not allow"))
		return
	case sub < block8x8 || partition == 0:
		d.decodeBlock(r, c, sub)
	case partition == 1:
		d.decodeBlock(r, c, sub)
		if hasRows {
			d.decodeBlock(r+half, c, sub)
		}
	case partition == 2:
		d.decodeBlock(r, c, sub)
		if hasCols {
			d.decodeBlock(r, c+half, sub)
		}
	default:
		d.decodePartition(r, c, sub)
		d.decodePartition(r, c+half, sub)
		d.decodePartition(r+half, c, sub)
		d.decodePartition(r+half, c+half, sub)
	}
	if size == block8x8 || partition != 3 {
		a, l := uint8(15>>bWidthLog2Lookup[sub]), uint8(15>>bHeightLog2Lookup[sub])
		for i := 0; i < num8; i++ {
			d.abovePartition[c+i] = a
			d.leftPart[r+i] = l
		}
	}
}

// fail records the first thing found wrong in a frame. Decoding goes on to
// the end of the tile, reading what it reads, and the frame is then
// refused.
func (d *Decoder) fail(err error) {
	if d.err == nil {
		d.err = err
	}
}

// decodeBlock decodes the block of the given size at (r, c): how it is
// predicted, then its samples (section 6.4.4).
func (d *Decoder) decodeBlock(r, c int, size uint8) {
	b := &d.block
	b.miRow, b.miCol, b.miSize = r, c, size
	b.availU, b.availL = r > 0, c > d.miColStart
	d.modeInfo()
	b.eobTotal = 0
	d.residual()
	if b.isInter && size >= block8x8 && b.eobTotal == 0 {
		b.skip = true
	}
	info := miInfo{skip: b.skip, txSize: b.txSize, size: size, yMode: b.yMode, segment: b.segment, ref: b.ref}
	if b.isInter {
		info.interp = b.interp
		info.mv = [2]motion{b.mvs[0][3], b.mvs[1][3]}
		info.subMvs = b.mvs
	} else {
		info.subModes = b.subModes
	}
	h := min(int(num8x8BlocksHighLookup[size]), d.miRows-r)
	w := min(int(num8x8BlocksWideLookup[size]), d.miCols-c)
	for y := 0; y < h; y++ {
		row := d.mi[(r+y)*d.miCols+c:][:w]
		for x := range row {
			row[x] = info
		}
	}
}
