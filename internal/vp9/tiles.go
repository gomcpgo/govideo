package vp9

import (
	"errors"
	"runtime"
)

// tileDecoder decodes the tiles of one column of them, from the top of the
// frame down. The columns of a frame are decoded at the same time, each by
// a tileDecoder of its own: of the frame's state, which the Decoder holds,
// it only reads what the headers and the frames before have set, and
// writes only the part of the picture, of the blocks' records and of the
// above contexts that lies in its column. Nothing it reads lies in another
// column of this frame.
type tileDecoder struct {
	*Decoder
	bd                    boolDecoder
	miColStart, miColEnd  int        // the column, in units of 8 samples
	leftNonzero           [3][]uint8 // as aboveNonzero, for the blocks to the left
	leftPart, leftSegPred []uint8
	counts                counts
	err                   error // the first thing found wrong in the column
	block
}

// tileOffset returns where tile n starts in a frame of mis units of 8
// samples across, or down, which is divided into 1<<log2 tiles that way.
func tileOffset(n, mis, log2 int) int {
	return min(n*((mis+7)>>3)>>log2<<3, mis)
}

// decodeTiles decodes the tiles of a frame, which are the data after the
// two headers: each but the last after its size in four bytes (section
// 6.4).
func (d *Decoder) decodeTiles(data []byte) error {
	tileCols, tileRows := 1<<d.tileColsLog2, 1<<d.tileRowsLog2
	d.tileData = d.tileData[:0]
	for i := range tileCols * tileRows {
		size := len(data)
		if i < tileCols*tileRows-1 {
			if len(data) < 4 {
				return errShort
			}
			size = int(data[0])<<24 | int(data[1])<<16 | int(data[2])<<8 | int(data[3])
			data = data[4:]
			if size > len(data) {
				return errShort
			}
		}
		d.tileData = append(d.tileData, data[:size])
		data = data[size:]
	}

	cols, rows := (d.miCols+7)>>3<<3, (d.miRows+7)>>3<<3
	if len(d.tiles) != tileCols || len(d.abovePartition) != cols || len(d.tiles[0].leftPart) != rows {
		d.abovePartition, d.aboveSegPred = make([]uint8, cols), make([]uint8, cols)
		for i := range d.aboveNonzero {
			d.aboveNonzero[i] = make([]uint8, 2*cols)
		}
		d.tiles = make([]tileDecoder, tileCols)
		for i := range d.tiles {
			t := &d.tiles[i]
			t.Decoder = d
			t.leftPart, t.leftSegPred = make([]uint8, rows), make([]uint8, rows)
			for k := range t.leftNonzero {
				t.leftNonzero[k] = make([]uint8, 2*rows)
			}
		}
	}
	for i := range d.aboveNonzero {
		clear(d.aboveNonzero[i])
	}
	clear(d.abovePartition)
	clear(d.aboveSegPred)
	d.loopFilterInit()

	d.crew.Run(tileCols, runtime.GOMAXPROCS(0), func(i, _ int) { d.tiles[i].decodeColumn(i) })
	for i := range d.tiles {
		if err := d.tiles[i].err; err != nil {
			return err
		}
	}
	return nil
}

// decodeColumn decodes column tc of the frame's tiles.
func (d *tileDecoder) decodeColumn(tc int) {
	d.miColStart, d.miColEnd = tileOffset(tc, d.miCols, d.tileColsLog2), tileOffset(tc+1, d.miCols, d.tileColsLog2)
	d.counts, d.err = counts{}, nil
	for tr := 0; tr < 1<<d.tileRowsLog2 && d.err == nil; tr++ {
		if d.err = d.bd.init(d.tileData[tr<<d.tileColsLog2+tc]); d.err != nil {
			return
		}
		for r := tileOffset(tr, d.miRows, d.tileRowsLog2); r < tileOffset(tr+1, d.miRows, d.tileRowsLog2); r += 8 {
			for i := range d.leftNonzero {
				clear(d.leftNonzero[i])
			}
			clear(d.leftPart)
			clear(d.leftSegPred)
			for c := d.miColStart; c < d.miColEnd; c += 8 {
				d.decodePartition(r, c, block64x64)
			}
		}
	}
}

// decodePartition reads how the square block of the given size at (r, c)
// is divided, and decodes its parts (section 6.4.3).
func (d *tileDecoder) decodePartition(r, c int, size uint8) {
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

// fail records the first thing found wrong in a column of tiles. Decoding
// goes on to the end of the tile, reading what it reads, and the frame is
// then refused.
func (d *tileDecoder) fail(err error) {
	if d.err == nil {
		d.err = err
	}
}

// decodeBlock decodes the block of the given size at (r, c): how it is
// predicted, then its samples (section 6.4.4).
func (d *tileDecoder) decodeBlock(r, c int, size uint8) {
	b := &d.block
	b.miRow, b.miCol, b.miSize = r, c, size
	b.availU, b.availL = r > 0, c > d.miColStart
	d.modeInfo()
	b.eobTotal = 0
	d.residual()
	if b.isInter && size >= block8x8 && b.eobTotal == 0 {
		b.skip = true
	}
	info := miInfo{skip: b.skip, txSize: b.txSize, uvTxSize: b.uvTxSize, level: d.lf.lvl[b.segment][b.ref[0]][0], size: size, yMode: b.yMode, segment: b.segment, ref: b.ref}
	if b.isInter {
		info.interp = b.interp
		info.mv = [2]motion{b.mvs[0][3], b.mvs[1][3]}
		info.subMvs = b.mvs
		if b.yMode != zeroMV {
			info.level = d.lf.lvl[b.segment][b.ref[0]][1]
		}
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
