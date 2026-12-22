package mpegts

import (
	"context"
	"io"
)

const (
	packetSize = 188
	syncByte   = 0x47
	numPIDs    = 1 << 13
	maxPES     = 16 << 20 // bytes of a PES packet that are kept; a 2160p intra picture is a tenth of that
	readSize   = 1 << 20  // bytes read from the file at a time
)

// walker goes through a file's transport packets. Where the packets are lost
// (damage, a file joined from others), it looks for the next place where they
// go on.
type walker struct {
	ctx    context.Context
	r      io.ReaderAt
	size   int64
	pos    int64 // the next packet
	stride int   // bytes from one packet to the next: 188, or 192 in M2TS
	lead   int   // bytes ahead of the sync byte: 4 in M2TS

	buf []byte
	at  int64 // where buf starts in the file
}

// window returns n bytes of the file at pos, or nil at its end.
func (w *walker) window(pos int64, n int) ([]byte, error) {
	if pos+int64(n) > w.size {
		return nil, nil
	}
	if pos < w.at || pos+int64(n) > w.at+int64(len(w.buf)) {
		if err := w.ctx.Err(); err != nil {
			return nil, err
		}
		if w.buf == nil {
			w.buf = make([]byte, min(readSize, w.size))
		}
		w.buf = w.buf[:min(int64(cap(w.buf)), w.size-pos)]
		got, err := w.r.ReadAt(w.buf, pos)
		w.at, w.buf = pos, w.buf[:got]
		if got < n {
			if err == nil || err == io.EOF {
				return nil, nil // the file is shorter than was said
			}
			return nil, err
		}
	}
	i := int(pos - w.at)
	return w.buf[i : i+n], nil
}

// next returns the following packet, without the bytes M2TS puts ahead of
// it, and where in the file it starts (those bytes included); nil at the end.
// The packet is good until the next call.
func (w *walker) next() ([]byte, int64, error) {
	for {
		b, err := w.window(w.pos, w.lead+packetSize)
		if b == nil {
			return nil, 0, err
		}
		if b[w.lead] == syncByte {
			pos := w.pos
			w.pos += int64(w.stride)
			return b[w.lead:], pos, nil
		}
		// Out of step. A place where two packets follow one another, or one
		// ends the file, is taken for where they go on.
		for w.pos++; ; w.pos++ {
			b, err := w.window(w.pos, w.lead+packetSize)
			if b == nil {
				return nil, 0, err
			}
			if b[w.lead] != syncByte {
				continue
			}
			after, err := w.window(w.pos+int64(w.stride), w.lead+1)
			if err != nil {
				return nil, 0, err
			}
			if after == nil || after[w.lead] == syncByte {
				break
			}
		}
	}
}

// payload returns what a transport packet carries for its PID, nil if
// nothing that can be used.
func payload(pkt []byte) []byte {
	at := 4
	if pkt[3]&0x20 != 0 { // an adaptation field comes first
		at += 1 + int(pkt[4])
	}
	if pkt[1]&0x80 != 0 || pkt[3]&0x10 == 0 || at >= packetSize {
		return nil // damaged on the way, no payload, or no room for one
	}
	return pkt[at:packetSize]
}

func pidOf(pkt []byte) int { return int(pkt[1]&0x1f)<<8 | int(pkt[2]) }

// starts reports whether a PES packet or a section starts in the packet.
func starts(pkt []byte) bool { return pkt[1]&0x40 != 0 }

// pes is a PES packet: a piece of an elementary stream.
type pes struct {
	pid  int
	pos  int64  // the transport packet it starts in
	pts  int64  // as stated, modulo 2^33; -1 if it states none
	data []byte // good until the next PES packet of the PID
}

// assembler puts the PES packets of a PID together.
type assembler struct {
	limit     int // bytes that are kept of each
	open      bool
	last      int // the continuity counter of the last packet with a payload, or -1
	pos       int64
	data, old []byte
	bytes     int64 // of payload seen
	scrambled bool  // packets were passed over because they are encrypted
}

// pesReader reads the PES packets of some of a file's PIDs, in the order in
// which they end.
type pesReader struct {
	walker
	pids  []*assembler // by PID; nil for one that is not read
	ended bool
	flush int // at the end: the next PID to give up its last packet
}

func (r *pesReader) add(pid, limit int) *assembler {
	if r.pids == nil {
		r.pids = make([]*assembler, numPIDs)
	}
	a := &assembler{limit: limit, last: -1}
	r.pids[pid] = a
	return a
}

// next returns the following PES packet, or io.EOF.
func (r *pesReader) next() (pes, error) {
	for !r.ended {
		pkt, pos, err := r.walker.next()
		if err != nil {
			return pes{}, err
		}
		if pkt == nil {
			r.ended = true
			break
		}
		pid := pidOf(pkt)
		a := r.pids[pid]
		if a == nil {
			continue
		}
		b := payload(pkt)
		if b == nil {
			continue
		}
		if pkt[3]&0xc0 != 0 {
			a.scrambled = true
			continue
		}
		cc := int(pkt[3] & 15)
		if cc == a.last {
			continue // a packet may be sent twice (H.222.0 §2.4.3.3)
		}
		a.last = cc
		a.bytes += int64(len(b))
		if !starts(pkt) {
			if a.open {
				a.data = append(a.data, b[:min(len(b), a.limit-len(a.data))]...)
			}
			continue
		}
		p, ok := a.finish(pid)
		a.open, a.pos = true, pos
		a.data = append(a.data, b[:min(len(b), a.limit)]...)
		if ok {
			return p, nil
		}
	}
	for r.flush < len(r.pids) {
		pid := r.flush
		r.flush++
		if a := r.pids[pid]; a != nil {
			if p, ok := a.finish(pid); ok {
				return p, nil
			}
		}
	}
	return pes{}, io.EOF
}

// finish returns the PES packet put together so far and makes room for
// another.
func (a *assembler) finish(pid int) (pes, bool) {
	if !a.open {
		return pes{}, false
	}
	b := a.data
	a.open, a.data, a.old = false, a.old[:0], b
	// The header (H.222.0 §2.4.3.6): a start code, the kind of stream, the
	// length (0 for a picture of any length), flags, and the length of the
	// fields the flags announce, of which the presentation time is the first.
	if len(b) < 9 || b[0] != 0 || b[1] != 0 || b[2] != 1 || b[6]&0xc0 != 0x80 {
		return pes{}, false
	}
	head := 9 + int(b[8])
	if n := int(b[4])<<8 | int(b[5]); n > 0 && 6+n < len(b) {
		b = b[:6+n]
	}
	if head > len(b) {
		return pes{}, false
	}
	p := pes{pid: pid, pos: a.pos, pts: -1, data: b[head:]}
	if b[7]&0x80 != 0 && b[8] >= 5 {
		t := b[9:14]
		p.pts = int64(t[0]>>1&7)<<30 | int64(t[1])<<22 | int64(t[2]>>1)<<15 | int64(t[3])<<7 | int64(t[4]>>1)
	}
	return p, true
}

// unwrap returns the time that t, which is stated modulo 2^33, stands for:
// the one nearest to ref.
func unwrap(t, ref int64) int64 {
	const wrap = 1 << 33
	d := (t - ref) & (wrap - 1)
	if d >= wrap/2 {
		d -= wrap
	}
	return ref + d
}
