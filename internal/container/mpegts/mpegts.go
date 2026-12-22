// Package mpegts reads MPEG transport streams (.ts, and the .m2ts and .mts of
// Blu-ray and AVCHD): the streams of a program, how long they are, and the
// packets of its H.264 and AAC streams. It decodes nothing.
//
// It is written from Rec. ITU-T H.222.0 (ISO/IEC 13818-1), which the comments
// cite. A transport stream is a run of packets of 188 bytes, each belonging to
// one of 8192 PIDs; M2TS puts 4 bytes ahead of each. Two tables say which PIDs
// make up a program and what they hold. A stream's data is cut into PES
// packets, which carry its times, and those into the payloads of transport
// packets. There is no index, so Open reads the whole file once and notes
// where decoding can start.
//
// Times are 33-bit counts at 90 kHz, which start anywhere and wrap after 26.5
// hours. The wrap is undone; any other jump (a file joined from two
// recordings) is left as it is stated.
package mpegts

import (
	"context"
	"errors"
	"io"
	"math"
	"slices"
	"time"

	"github.com/gomcpgo/govideo/internal/codechdr"
)

// ErrNoProgram reports a file made of transport packets in which no program
// with a stream was found.
var ErrNoProgram = errors.New("mpegts: no program found in the transport stream")

// Rate is the clock of the times in a transport stream.
const Rate = 90000

// Kind is the kind of a stream.
type Kind int

const (
	Data Kind = iota
	Video
	Audio
	Subtitle
)

// Stream is one stream of the program.
type Stream struct {
	PID      int
	Type     byte // stream_type of the program map table
	Kind     Kind
	Codec    string // ffprobe's name, "" if unknown
	Language string // ISO 639-2, "" if not stated

	// Config is what a decoder is configured with, made from the headers in
	// the stream: an avcC record for H.264, an AudioSpecificConfig for AAC.
	Config []byte
	// Err says why the packets of an H.264 or AAC stream cannot be read.
	Err error

	Timed      bool  // the times below are known
	Start, End int64 // when it is first shown or heard, and when it ends, at Rate
	Frames     int64 // pictures (or fields, where they come one by one) or AAC frames; 0 if not counted
	Bytes      int64

	// Video: ticks from one picture to the next, as most are and on average,
	// and whether they vary.
	Period, Average float64
	Varies          bool
	// Audio: the first bytes of the stream, and the rate of AAC.
	Head       []byte
	SampleRate int

	points []point
	blind  bool // H.264: no picture says that decoding can start there
}

// point is a place in the file where reading a stream can start.
type point struct {
	pos    int64 // the transport packet where a PES packet of the stream starts
	pts    int64 // of the picture, or of the AAC frame
	skip   int   // AAC: bytes of the PES packet ahead of the frame
	frames int64 // AAC: frames of the stream before it
}

// File describes a program of a transport stream: the first with video, or
// else the first with audio, or else the first.
type File struct {
	Streams []*Stream
	// Start is the earliest time of a video or audio stream, and End the
	// latest; the readers' times count from Start.
	Start, End int64

	r      io.ReaderAt
	size   int64
	stride int
	lead   int
	first  int64 // the first time stated in the file, which the others are unwrapped by
}

// layout returns the distance of the packets and the bytes ahead of their
// sync byte, or 0, 0 if head and what follows it in r are not packets.
func layout(head []byte, r io.ReaderAt) (stride, lead int) {
	at := func(off int64) bool {
		var b [1]byte
		_, err := r.ReadAt(b[:], off)
		return err == nil && b[0] == syncByte
	}
	switch {
	case len(head) >= 1 && head[0] == syncByte && at(188) && at(376):
		return 188, 0
	case len(head) >= 5 && head[4] == syncByte && at(196) && at(388):
		return 192, 4
	}
	return 0, 0
}

// Sniff reports whether a file that starts with head is made of transport
// packets, by the sync bytes of the first three.
func Sniff(head []byte, r io.ReaderAt) bool {
	stride, _ := layout(head, r)
	return stride != 0
}

// Open reads the tables of the file and goes through its packets.
func Open(ctx context.Context, r io.ReaderAt, size int64) (*File, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	head := make([]byte, 5)
	n, _ := r.ReadAt(head, 0)
	f := &File{r: r, size: size}
	if f.stride, f.lead = layout(head[:n], r); f.stride == 0 {
		return nil, ErrNoProgram
	}
	w := f.walker(ctx, 0)
	programs, err := readPrograms(&w)
	if err != nil {
		return nil, err
	}
	for _, kind := range []Kind{Video, Audio, Data} {
		for _, p := range programs {
			if f.Streams == nil && slices.ContainsFunc(p.streams, func(s *Stream) bool { return s.Kind == kind }) {
				f.Streams = p.streams
			}
		}
	}
	if f.Streams == nil {
		return nil, ErrNoProgram
	}
	if err := f.scan(ctx); err != nil {
		return nil, err
	}
	first := true
	for _, s := range f.Streams {
		if !s.Timed || s.Kind != Video && s.Kind != Audio {
			continue
		}
		if first || s.Start < f.Start {
			f.Start = s.Start
		}
		if first || s.End > f.End {
			f.End = s.End
		}
		first = false
	}
	return f, nil
}

func (f *File) walker(ctx context.Context, pos int64) walker {
	return walker{ctx: ctx, r: f.r, size: f.size, pos: pos, stride: f.stride, lead: f.lead}
}

// Bytes of a PES packet that the scan looks at: of a picture the NAL units
// ahead of its first slice, and of other streams their first header.
const (
	pictureHead = 8 << 10
	otherHead   = 512
)

// pictureAt is a picture as the scan finds it.
type pictureAt struct {
	pos, pts  int64
	sync, idr bool
}

// scanned is what the scan gathers of a stream.
type scanned struct {
	s        *Stream
	a        *assembler
	ref      int64 // the last time, unwrapped
	pictures []pictureAt
	sets     codechdr.H264Sets
	adts     adts
	min, max int64
	last     int64 // the longest time between two PES packets that follow one another
	timed    bool
	seen     bool // a PES packet has come
}

func (f *File) scan(ctx context.Context) error {
	r := pesReader{walker: f.walker(ctx, 0)}
	byPID := map[int]*scanned{}
	for _, s := range f.Streams {
		limit := otherHead
		switch s.Codec {
		case "h264":
			limit = pictureHead
		case "aac":
			limit = maxPES
		case "":
			if s.Type == privateType {
				limit = maxPES // it may turn out to be AAC
			}
		}
		byPID[s.PID] = &scanned{s: s, a: r.add(s.PID, limit)}
	}
	stated := false
	for {
		p, err := r.next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		st := byPID[p.pid]
		if p.pts >= 0 {
			if !stated {
				stated, f.first = true, p.pts
			}
			if !st.timed {
				st.ref = f.first
			}
			t := unwrap(p.pts, st.ref)
			if !st.timed {
				st.timed, st.min, st.max = true, t, t
			} else if d := t - st.ref; d > 0 && d < Rate {
				st.last = d
			}
			st.ref = t
			st.min, st.max = min(st.min, t), max(st.max, t)
		}
		st.add(p)
	}
	for _, st := range byPID {
		st.s.Bytes = st.a.bytes
		switch st.s.Codec {
		case "h264":
			st.pictureTimes()
		case "aac":
			st.take(true)
			if s := st.s; s.Frames > 0 {
				s.End = s.Start + s.Frames*aacFrame*Rate/int64(s.SampleRate)
			}
		default:
			if st.timed {
				st.s.Timed, st.s.Start, st.s.End = true, st.min, st.max
				if st.s.Kind == Video {
					st.s.End += st.last // the last picture; how long the last sound is, its packets do not say
				}
			}
		}
		if s := st.s; (s.Codec == "h264" || s.Codec == "aac") && s.Err == nil && s.Config == nil {
			s.Err = errors.New("the stream holds no headers a decoder can be set up with")
			if st.a.scrambled {
				s.Err = errors.New("the stream is encrypted")
			}
		}
	}
	for _, s := range f.Streams {
		if s.Codec == "h264" && s.Err == nil {
			if err := f.checkPictures(ctx, s); err != nil {
				return err
			}
		}
	}
	return nil
}

// add takes a PES packet of the stream.
func (st *scanned) add(p pes) {
	s := st.s
	if first := !st.seen; first && s.Codec == "" && s.Type == privateType && isADTS(p.data) {
		// ffmpeg writes AAC into M2TS as private data with nothing that
		// names it.
		s.Kind, s.Codec = Audio, "aac"
	}
	st.seen = true
	switch s.Codec {
	case "h264":
		l := codechdr.ReadH264Lead(p.data)
		for _, nal := range l.Sets {
			st.sets.Add(nal)
		}
		if p.pts >= 0 {
			st.pictures = append(st.pictures, pictureAt{pos: p.pos, pts: st.ref, sync: l.Sync, idr: l.IDR})
		}
	case "aac":
		t := noTime
		if p.pts >= 0 {
			t = st.ref
		}
		st.adts.add(p.data, p.pos, t, 0)
		st.take(false)
	default:
		if s.Head == nil && s.Kind == Audio {
			s.Head = slices.Clone(p.data)
		}
	}
}

// pointEvery is how many AAC frames there are at least between two places
// where reading can start (a second is 47 at 48 kHz).
const pointEvery = 32

// take counts the AAC frames that are whole.
func (st *scanned) take(final bool) {
	s := st.s
	for {
		fr, ok := st.adts.next(final)
		if !ok {
			return
		}
		if s.Frames == 0 {
			h, _ := codechdr.ADTSHeader(fr.data)
			s.SampleRate = h.SampleRate
			s.Timed, s.Start = true, fr.pts
			s.Config = slices.Clone(h.Config[:])
			switch {
			case h.Channels == 0:
				s.Err = errors.New("its frame headers do not say how many channels it has")
			case h.Blocks != 1:
				s.Err = errors.New("its ADTS frames hold several AAC frames each")
			}
		}
		if n := len(s.points); fr.skip >= 0 && (n == 0 || s.Frames-s.points[n-1].frames >= pointEvery) {
			s.points = append(s.points, point{pos: fr.pos, pts: fr.pts, skip: fr.skip, frames: s.Frames})
		}
		s.Frames++
	}
}

// pictureTimes works out an H.264 stream's times and the places where its
// decoding can start. A stream that is cut out of a longer one may start with
// pictures that cannot be decoded: those ahead of the first place where
// decoding can start, and those that follow it and are shown before it, unless
// that is an IDR picture. They are not part of the stream.
func (st *scanned) pictureTimes() {
	s := st.s
	s.Config, _ = st.sets.Record()
	var g gate
	if !slices.ContainsFunc(st.pictures, func(p pictureAt) bool { return p.sync }) {
		// Nothing says where to start (a stream refreshed bit by bit has no
		// such picture): it is read from its first picture.
		g.open, s.blind = true, true
		if len(st.pictures) > 0 {
			s.points = []point{{pos: st.pictures[0].pos, pts: st.pictures[0].pts}}
		}
	}
	var times []int64
	for _, p := range st.pictures {
		if !g.pass(p.sync, p.idr, p.pts) {
			continue
		}
		if p.sync {
			s.points = append(s.points, point{pos: p.pos, pts: p.pts})
		}
		times = append(times, p.pts)
	}
	n := len(times)
	if n == 0 {
		return
	}
	slices.Sort(times)
	s.Timed, s.Frames = true, int64(n)
	s.Start, s.End = times[0], times[n-1]
	if n < 2 || s.End == s.Start {
		return
	}
	gaps := make([]int64, n-1)
	for i := range gaps {
		gaps[i] = times[i+1] - times[i]
	}
	slices.Sort(gaps)
	mid := float64(gaps[len(gaps)/2])
	s.Average = float64(s.End-s.Start) / float64(n-1)
	s.Period = mid
	if math.Abs(s.Average-mid) <= 1 {
		s.Period = s.Average // 1501 or 1502 stand for 1501.5
	}
	tol := max(1.5, mid*0.02)
	s.Varies = mid-float64(gaps[0]) > tol || float64(gaps[len(gaps)-1])-mid > tol
	s.End += int64(math.Round(s.Period))
}

// gate lets the pictures through that can be decoded when reading starts
// ahead of the first of them.
type gate struct {
	open  bool
	leads bool  // pictures shown before first are kept back
	first int64 // when the first picture is shown
}

func (g *gate) pass(sync, idr bool, pts int64) bool {
	switch {
	case !g.open && !sync:
		return false
	case !g.open:
		g.open, g.leads, g.first = true, !idr, pts
	case g.leads && sync:
		g.leads = false
	case g.leads:
		return pts >= g.first
	}
	return true
}

// checkPictures looks at the first pictures of an H.264 stream. The packets
// read from it are PES packets, which is right as long as each holds a
// picture, or the two fields of one: with more in one, all but the first
// would have no time.
func (f *File) checkPictures(ctx context.Context, s *Stream) error {
	v, err := codechdr.ParseAVCC(s.Config)
	if err != nil {
		s.Err = err
		return nil
	}
	allowed := 1
	if v.Interlaced {
		allowed = 2
	}
	r := f.NewReader(ctx, s)
	seen, crowded := 0, 0
	for seen < 16 {
		_, stream, err := r.picture()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		seen++
		if codechdr.H264Delimiters(stream) > allowed {
			crowded++
		}
	}
	if 2*crowded > seen {
		s.Err = errors.New("several pictures share one time stamp")
	}
	return nil
}

// Time returns a time of the file as its readers give it: from the file's
// start.
func (f *File) Time(t int64) time.Duration {
	return time.Duration((t - f.Start) * (int64(time.Second) / 10000) / (Rate / 10000))
}
