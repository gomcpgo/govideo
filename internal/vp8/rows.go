package vp8

import "runtime"

// rowDecoder is a worker that makes rows of macroblocks, with the memory it
// needs of its own.
type rowDecoder struct {
	*Decoder
	tmp [23 * 16]byte // the first pass of motion, n+5 rows, and the two more the second reads
}

// decodeRows decodes the macroblocks of frame f. The stream holds the modes
// of all of them one after another, so one worker reads, modes and
// coefficients, from the first row to the last, and the others follow: each
// takes a row, makes its samples and filters the row above.
//
// The coefficients of a row are kept from its reading until it is made. The
// reader is at most two rows for each processor ahead, which is as fast as
// having no limit and needs less memory. It waits for the others there, so
// it has a goroutine of its own even on one processor.
func (d *Decoder) decodeRows(f *Frame) {
	procs := min(runtime.GOMAXPROCS(0), d.mbh)
	if len(d.workers) < procs+1 {
		d.workers = make([]rowDecoder, procs+1)
		for i := range d.workers {
			d.workers[i].Decoder = d
		}
	}
	if ahead := min(2*procs, d.mbh); len(d.residues) != ahead {
		d.residues = make([][]residue, ahead)
		for i := range d.residues {
			d.residues[i] = make([]residue, d.mbw)
		}
		d.unmade = make(chan struct{}, ahead)
	}
	d.crew.Run(d.mbh+1, procs+1, func(i, worker int) {
		if i == 0 {
			d.readRows()
		} else {
			d.workers[worker].makeRow(f, i-1)
		}
	})
}

// readRows reads the modes of every macroblock, from the first partition,
// and its coefficients, from the partition its row has them in.
func (d *Decoder) readRows() {
	stride := d.mbw + 1
	for row := range d.mbh {
		d.unmade <- struct{}{}
		residues := d.residues[row%len(d.residues)]
		// The bool decoders are copied here and back: they change with
		// every boolean, and the other workers read what lies next to them.
		part := &d.parts[row&(d.nparts-1)]
		modes, tokens := d.first, *part
		var left [9]uint8
		for col := range d.mbw {
			i := (row+1)*stride + col + 1
			mb := &d.mbs[i]
			d.modes(&modes, mb, &d.mbs[i-1], &d.mbs[i-stride], &d.mbs[i-stride-1], row, col)
			d.tokens(&tokens, mb, &d.above[col], &left, &residues[col])
		}
		d.first, *part = modes, tokens
		d.read[row] <- struct{}{}
	}
}

// makeRow makes the samples of a row of macroblocks once it has been read,
// and filters the row above it.
//
// Prediction within a frame reads the samples as they were before the loop
// filter, so a macroblock is filtered only when the three below it that are
// predicted from its samples are made. The filter in turn takes the
// macroblocks in the order of the frame: it changes three samples beyond
// the left and the top edge of each. All of it holds when the row goes by
// steps, one more than there are columns, each of them behind the next step
// of the row above: step col makes the macroblock at col, for which the
// one above and to the right must be made, and filters the one above and to
// the left, for which the one above that and to its right must be filtered.
func (d *rowDecoder) makeRow(f *Frame, row int) {
	<-d.read[row]
	residues := d.residues[row%len(d.residues)]
	mbs := d.mbs[(row+1)*(d.mbw+1)+1:]
	last := row == d.mbh-1
	for col := 0; col <= d.mbw; col++ {
		if row > 0 {
			if col == 0 {
				<-d.steps[row-1]
			}
			if col < d.mbw {
				<-d.steps[row-1]
			}
		}
		if col < d.mbw {
			d.reconstruct(f, &mbs[col], &residues[col], row, col)
		}
		if col == d.mbw-1 {
			// The four samples past the end of the row's last line are
			// what the parts of the next row's last block take as above
			// and to the right of them.
			y := &f.planes[0]
			o := y.origin + (row*16+15)*y.stride + y.w
			for k := 0; k < 4; k++ {
				y.pix[o+k] = y.pix[o-1]
			}
			// The reader may have the memory of the coefficients. The row
			// below cannot come here before this one, so the rows give
			// theirs back in the order it fills them.
			<-d.unmade
		}
		if row > 0 && col > 0 {
			d.loopFilter(f, row-1, col-1)
		}
		if !last {
			d.steps[row] <- struct{}{}
		}
	}
	if last {
		for col := range d.mbw {
			d.loopFilter(f, row, col)
		}
	}
}
