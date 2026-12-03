package process

import (
	"runtime"
	"sync"
	"sync/atomic"

	"github.com/gomcpgo/govideo/internal/kernels"
)

// crew shares the pieces of a job out among the processors. Its workers
// take the pieces one after another until none are left, so a slow
// processor holds the job up by no more than a piece: cut into one share
// for each processor, a job would wait for the slowest of them, and the
// processors of one machine are not all of one speed.
//
// A crew is kept by what uses it and allocates nothing once it has run. It
// must not be copied after its first run, nor run by two goroutines at once.
type crew struct {
	piece  func(i, worker int) // does piece i; worker says whose working memory to use
	pieces int32
	next   atomic.Int32
	ids    atomic.Int32
	wg     sync.WaitGroup
	spawn  func() // c.spawned, made once: a go statement on it allocates nothing
}

// run does the pieces 0 to pieces-1 with at most workers workers, each of
// which has a number below workers, and returns when all are done. The
// calling goroutine is one of the workers.
func (c *crew) run(pieces, workers int, piece func(i, worker int)) {
	workers = min(workers, pieces)
	if workers <= 0 {
		return
	}
	c.piece, c.pieces = piece, int32(pieces)
	c.next.Store(0)
	c.ids.Store(0)
	if workers > 1 {
		if c.spawn == nil {
			c.spawn = c.spawned
		}
		c.wg.Add(workers - 1)
		for range workers - 1 {
			go c.spawn()
		}
	}
	c.do()
	c.wg.Wait()
	c.piece = nil
}

func (c *crew) spawned() {
	defer c.wg.Done()
	c.do()
}

// do is one worker.
func (c *crew) do() {
	worker := int(c.ids.Add(1)) - 1
	for {
		i := c.next.Add(1) - 1
		if i >= c.pieces {
			return
		}
		c.piece(int(i), worker)
	}
}

// minBand is the least a band of a scaling holds, in output samples, unless
// it is a whole plane: below it the source rows that two bands both need
// are too much of the work.
const minBand = 1 << 14

// scaler does the two passes of a scaling, the horizontal one and then the
// vertical one, for the planes of a picture, on all the processors. Fitter
// and Placer each keep one.
//
// A plane is cut into bands of output rows, and a band is one piece of work:
// the horizontal pass over the source rows its output rows are made from,
// into memory of the worker's own, and the vertical pass over those. A
// source row that two bands need is filtered twice, which is why the bands
// are not smaller: there are about four for each processor, and one for
// each plane when there is one processor.
//
// An output row is made from the same samples by the same kernels whichever
// band it falls in, so the picture does not depend on the number of
// processors nor on where the bands are cut.
type scaler struct {
	jobs  []scaleJob
	bands []scaleBand
	work  []scaleWork // one for each worker
	crew  crew
	band  func(i, worker int) // s.doBand, made once
}

// scaleJob is the scaling of one plane.
type scaleJob struct {
	dst     []byte // from the first sample to be written
	dstride int
	w, h    int // the samples to write
	src     []byte
	sstride int
	sw      int            // the width of a source row
	sx, sy  int            // the first column where there is no horizontal pass, the first row where no vertical one
	fh, fv  resampleFilter // a filter of no taps: no such pass
}

// scaleBand is the output rows j0 to j1-1 of a job.
type scaleBand struct {
	job, j0, j1 int
}

// scaleWork is the working memory of one worker; run makes it.
type scaleWork struct {
	mid []byte
	acc []int32
}

// add takes a job on; run does what has been taken on. A plane too small
// for what the job would read or write stops it here, in the caller's
// goroutine, and not in a worker's.
func (s *scaler) add(jb scaleJob) {
	if jb.w <= 0 || jb.h <= 0 {
		return
	}
	row, col := jb.sy+jb.h-1, jb.sx+jb.w-1
	if jb.fv.taps != 0 {
		row = int(jb.fv.start[jb.h-1]) + jb.fv.taps - 1
	}
	if jb.fh.taps != 0 {
		col = jb.sw - 1
	}
	_ = jb.src[row*jb.sstride+col]
	_ = jb.dst[(jb.h-1)*jb.dstride+jb.w-1]
	s.jobs = append(s.jobs, jb)
}

// run does the jobs taken on and forgets them.
func (s *scaler) run() {
	total := 0
	for k := range s.jobs {
		total += s.jobs[k].w * s.jobs[k].h
	}
	workers := max(1, min(runtime.GOMAXPROCS(0), total/minBand))
	size := total // one worker: a plane is one band
	if workers > 1 {
		size = max(minBand, total/(4*workers))
	}
	// Every worker has the memory of the band that needs most, made here:
	// which bands a worker takes is chance, and what is allocated must not be.
	mid, acc := 0, 0
	s.bands = s.bands[:0]
	for k := range s.jobs {
		jb := &s.jobs[k]
		n := min((jb.w*jb.h+size-1)/size, jb.h)
		for i := range n {
			b := scaleBand{k, jb.h * i / n, jb.h * (i + 1) / n}
			s.bands = append(s.bands, b)
			if fv := &jb.fv; fv.taps != 0 {
				acc = max(acc, jb.w)
				if jb.fh.taps != 0 {
					mid = max(mid, jb.w*(int(fv.start[b.j1-1])+fv.taps-int(fv.start[b.j0])))
				}
			}
		}
	}
	workers = min(workers, len(s.bands))
	for len(s.work) < workers {
		s.work = append(s.work, scaleWork{})
	}
	for i := range s.work[:workers] {
		wk := &s.work[i]
		if cap(wk.mid) < mid {
			wk.mid = make([]byte, mid)
		}
		if cap(wk.acc) < acc {
			wk.acc = make([]int32, acc)
		}
	}
	if s.band == nil {
		s.band = s.doBand
	}
	s.crew.run(len(s.bands), workers, s.band)
	clear(s.jobs)
	s.jobs = s.jobs[:0]
}

// doBand scales band i with the working memory of the worker.
func (s *scaler) doBand(i, worker int) {
	b, wk := s.bands[i], &s.work[worker]
	jb := &s.jobs[b.job]
	w, fh, fv := jb.w, &jb.fh, &jb.fv
	if fv.taps == 0 {
		// The rows keep their height: each is filtered, or copied, straight
		// to its place.
		for j := b.j0; j < b.j1; j++ {
			d, r := jb.dst[j*jb.dstride:j*jb.dstride+w], (jb.sy+j)*jb.sstride
			if fh.taps != 0 {
				kernels.ResampleH(d, jb.src[r:r+jb.sw], fh.start, fh.w, fh.taps)
			} else {
				copy(d, jb.src[r+jb.sx:r+jb.sx+w])
			}
		}
		return
	}
	// The source rows the band is made from: filtered into a plane w wide,
	// or, where the width stays, the rows themselves from column sx.
	r0, r1 := int(fv.start[b.j0]), int(fv.start[b.j1-1])+fv.taps
	var mid []byte
	var mstride int
	if fh.taps != 0 {
		mid, mstride = wk.mid[:w*(r1-r0)], w
		for r := r0; r < r1; r++ {
			kernels.ResampleH(mid[(r-r0)*w:(r-r0+1)*w], jb.src[r*jb.sstride:r*jb.sstride+jb.sw], fh.start, fh.w, fh.taps)
		}
	} else {
		mid, mstride = jb.src[r0*jb.sstride+jb.sx:], jb.sstride
	}
	for j := b.j0; j < b.j1; j++ {
		kernels.ResampleV(jb.dst[j*jb.dstride:j*jb.dstride+w], mid, mstride, w, int(fv.start[j])-r0,
			fv.w[j*fv.taps:(j+1)*fv.taps], wk.acc)
	}
}
