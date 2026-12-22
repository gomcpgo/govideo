package mpegts

import (
	"context"
	"io"
	"math"
	"slices"
	"time"

	"github.com/gomcpgo/govideo/internal/codechdr"
)

// aacFrame is the samples of an AAC frame in ADTS.
const aacFrame = 1024

// noTime stands for a time that is not stated.
const noTime = int64(math.MinInt64)

// Packet is a picture (or a field that comes on its own) of an H.264 stream,
// each NAL unit behind its length in four bytes, or an AAC frame without its
// header.
type Packet struct {
	Time time.Duration // from the file's start
	Sync bool          // a decoder can start here
	Data []byte
}

// Reader reads the packets of one H.264 or AAC stream.
type Reader struct {
	f   *File
	s   *Stream
	pes pesReader
	ref int64 // the last time, unwrapped

	gate gate // H.264
	next *raw // the picture being put together

	adts adts // AAC
	skip int  // bytes of the first PES packet ahead of the first frame
	on   bool // the first PES packet has been read
	end  bool
}

// raw is a picture as it lies in the stream.
type raw struct {
	pts  int64
	data []byte
}

// NewReader returns a reader that starts at the first packet of s that can be
// decoded. The stream must be one without an Err.
func (f *File) NewReader(ctx context.Context, s *Stream) *Reader {
	r := &Reader{f: f, s: s}
	p := point{pts: f.first}
	if len(s.points) > 0 {
		p = s.points[0]
	}
	r.start(ctx, p)
	return r
}

func (r *Reader) start(ctx context.Context, p point) {
	r.pes = pesReader{walker: r.f.walker(ctx, p.pos)}
	r.pes.add(r.s.PID, maxPES)
	r.ref, r.skip = p.pts, p.skip
	r.gate = gate{open: r.s.blind}
	r.adts.time = p.pts
}

// SeekTime moves the reader to the last picture shown at or before t where a
// decoder can start. It must be called before the first Next.
func (r *Reader) SeekTime(t time.Duration) {
	for i := len(r.s.points) - 1; i > 0; i-- {
		if p := r.s.points[i]; r.f.Time(p.pts) <= t {
			r.start(r.pes.ctx, p)
			return
		}
	}
}

// SeekFrame moves the reader of an AAC stream forward, past n frames or
// somewhat fewer, and returns how many. It must be called before the first
// Next.
func (r *Reader) SeekFrame(n int64) int64 {
	i, _ := slices.BinarySearchFunc(r.s.points, n+1, func(p point, n int64) int { return int(min(max(p.frames-n, -1), 1)) })
	if i < 2 {
		return 0
	}
	p := r.s.points[i-1]
	r.start(r.pes.ctx, p)
	return p.frames
}

// Next returns the following packet, or io.EOF.
func (r *Reader) Next() (Packet, error) {
	if r.s.Codec == "aac" {
		return r.nextAAC()
	}
	for {
		pts, stream, err := r.picture()
		if err != nil {
			return Packet{}, err
		}
		l := codechdr.ReadH264Lead(stream)
		if !r.gate.pass(l.Sync, l.IDR, pts) {
			continue
		}
		return Packet{Time: r.f.Time(pts), Sync: l.Sync, Data: codechdr.H264Sample(stream)}, nil
	}
}

// picture returns the byte stream of the following picture: a PES packet
// with a time, and those without one that come after it.
func (r *Reader) picture() (pts int64, stream []byte, err error) {
	for !r.end {
		p, err := r.pes.next()
		if err == io.EOF {
			r.end = true
			break
		}
		if err != nil {
			return 0, nil, err
		}
		if p.pts < 0 {
			if r.next != nil && len(r.next.data)+len(p.data) <= maxPES {
				r.next.data = append(r.next.data, p.data...)
			}
			continue
		}
		done := r.next
		r.ref = unwrap(p.pts, r.ref)
		r.next = &raw{pts: r.ref, data: slices.Clone(p.data)}
		if done != nil {
			return done.pts, done.data, nil
		}
	}
	if done := r.next; done != nil {
		r.next = nil
		return done.pts, done.data, nil
	}
	return 0, nil, io.EOF
}

func (r *Reader) nextAAC() (Packet, error) {
	for {
		if fr, ok := r.adts.next(r.end); ok {
			h, _ := codechdr.ADTSHeader(fr.data)
			return Packet{Time: r.f.Time(fr.pts), Sync: true, Data: slices.Clone(fr.data[h.Header:])}, nil
		}
		if r.end {
			return Packet{}, io.EOF
		}
		p, err := r.pes.next()
		if err == io.EOF {
			r.end = true
			continue
		}
		if err != nil {
			return Packet{}, err
		}
		t := noTime
		if p.pts >= 0 {
			r.ref = unwrap(p.pts, r.ref)
			if r.on { // the time of the frame started at is known, and need not be this
				t = r.ref
			}
		}
		r.on = true
		skip := min(r.skip, len(p.data))
		r.skip = 0
		r.adts.add(p.data[skip:], p.pos, t, skip)
	}
}

// isADTS reports whether a PES packet is made of ADTS frames, by the first
// and what follows it.
func isADTS(b []byte) bool {
	h, ok := codechdr.ADTSHeader(b)
	if !ok || h.Size > len(b) {
		return false
	}
	_, ok = codechdr.ADTSHeader(b[h.Size:])
	return ok || h.Size == len(b)
}

// adts finds the ADTS frames in the PES packets of a stream. A frame may
// start in one and end in another. One is taken where a header is followed,
// at the distance it states, by another header or by the end of the stream,
// so what is found from a frame on does not depend on what came before it.
type adts struct {
	buf   []byte
	marks []mark // the PES packets that buf holds bytes of
	time  int64  // when the next frame is heard, going by the one before
}

type mark struct {
	at   int // where in buf the packet starts
	pos  int64
	pts  int64 // noTime once it has been given to a frame, or if there is none
	skip int   // bytes of the packet that were left out
}

type adtsFrame struct {
	data []byte // header included; good until the next call of add
	pts  int64
	pos  int64 // the PES packet it starts in, and where in that
	skip int
}

func (a *adts) add(b []byte, pos, pts int64, skip int) {
	a.marks = append(a.marks, mark{at: len(a.buf), pos: pos, pts: pts, skip: skip})
	a.buf = append(a.buf, b...)
}

// next returns the following frame, if it is whole. final says that no more
// PES packets will come.
func (a *adts) next(final bool) (adtsFrame, bool) {
	for i := 0; i+7 <= len(a.buf); i++ {
		h, ok := codechdr.ADTSHeader(a.buf[i:])
		if !ok {
			continue
		}
		end := i + h.Size
		if end+7 > len(a.buf) {
			if !final {
				a.drop(i)
				return adtsFrame{}, false
			}
			if end > len(a.buf) {
				continue
			}
		} else if _, ok := codechdr.ADTSHeader(a.buf[end:]); !ok {
			continue
		}
		a.drop(i)
		m := &a.marks[0]
		fr := adtsFrame{data: a.buf[:h.Size:h.Size], pos: m.pos, skip: m.skip - m.at}
		// The time of a PES packet is that of the first frame that starts in
		// it (H.222.0 §2.4.3.7).
		if m.pts != noTime {
			a.time, m.pts = m.pts, noTime
		}
		fr.pts = a.time
		a.time += int64(aacFrame * Rate / h.SampleRate)
		a.buf = a.buf[h.Size:]
		a.shift(h.Size)
		return fr, true
	}
	if n := len(a.buf) - 6; n > 0 {
		a.drop(n)
	}
	return adtsFrame{}, false
}

// drop forgets the first n bytes.
func (a *adts) drop(n int) {
	a.buf = a.buf[n:]
	a.shift(n)
}

// shift moves the marks after n bytes have gone from the front, and forgets
// the packets that have nothing left.
func (a *adts) shift(n int) {
	for i := range a.marks {
		a.marks[i].at -= n
	}
	for len(a.marks) > 1 && a.marks[1].at <= 0 {
		a.marks = a.marks[1:]
	}
}
