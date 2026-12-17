package vp8

import (
	"bytes"
	"math/rand"
	"runtime"
	"testing"
)

// randomFrame returns a frame whose tag, and size when it is a key frame,
// are valid and whose partitions are random bytes: with random numbers for
// all it states, its macroblocks are of every kind the format has.
func randomFrame(r *rand.Rand, key bool, w, h int) []byte {
	const first, rest = 3000, 20000
	tag := first<<5 | 1<<4 | r.Intn(4)<<1
	if !key {
		tag |= 1
	}
	data := []byte{byte(tag), byte(tag >> 8), byte(tag >> 16)}
	if key {
		data = append(data, 0x9d, 0x01, 0x2a, byte(w), byte(w>>8), byte(h), byte(h>>8))
	}
	n := len(data)
	data = append(data, make([]byte, first+rest)...)
	r.Read(data[n:])
	// The sizes of seven partitions, should the frame have eight.
	for i := range 7 {
		copy(data[n+first+3*i:], []byte{0, 4, 0})
	}
	return data
}

// TestProcessors: a picture does not depend on how many processors make it.
func TestProcessors(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(0))
	for _, size := range [][2]int{{200, 130}, {16, 200}, {17, 33}, {200, 16}, {5, 3}} {
		for seed := range int64(12) {
			var want [][]byte
			for _, procs := range []int{1, 2, 3, 8} {
				runtime.GOMAXPROCS(procs)
				r := rand.New(rand.NewSource(seed))
				d := NewDecoder()
				for i := range 6 {
					f, err := d.Decode(randomFrame(r, i == 0, size[0], size[1]))
					if err != nil {
						t.Fatalf("%dx%d, stream %d, frame %d: %v", size[0], size[1], seed, i, err)
					}
					got := picture(f)
					f.Release()
					if procs == 1 {
						want = append(want, got)
					} else if !bytes.Equal(got, want[i]) {
						t.Fatalf("%dx%d, stream %d, frame %d: another picture with %d processors than with one", size[0], size[1], seed, i, procs)
					}
				}
			}
		}
	}
}
