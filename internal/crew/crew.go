// Package crew shares a job out among the processors.
package crew

import (
	"sync"
	"sync/atomic"
)

// Crew shares the pieces of a job out among the processors. Its workers
// take the pieces one after another until none are left, so a slow
// processor holds the job up by no more than a piece: cut into one share
// for each processor, a job would wait for the slowest of them, and the
// processors of one machine are not all of one speed.
//
// A Crew is kept by what uses it and allocates nothing once it has run. It
// must not be copied after its first run, nor run by two goroutines at once.
type Crew struct {
	piece  func(i, worker int) // does piece i; worker says whose working memory to use
	pieces int32
	next   atomic.Int32
	ids    atomic.Int32
	wg     sync.WaitGroup
	spawn  func() // c.spawned, made once: a go statement on it allocates nothing
}

// Run does the pieces 0 to pieces-1 with at most workers workers, each of
// which has a number below workers, and returns when all are done. The
// calling goroutine is one of the workers.
func (c *Crew) Run(pieces, workers int, piece func(i, worker int)) {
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

func (c *Crew) spawned() {
	defer c.wg.Done()
	c.do()
}

// do is one worker.
func (c *Crew) do() {
	worker := int(c.ids.Add(1)) - 1
	for {
		i := c.next.Add(1) - 1
		if i >= c.pieces {
			return
		}
		c.piece(int(i), worker)
	}
}
