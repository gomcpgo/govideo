package mpegts

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"testing"
	"time"
)

// muxer writes transport packets for the tests.
type muxer struct {
	out bytes.Buffer
	cc  [numPIDs]byte
	m2  bool
}

func (m *muxer) packet(pid int, start bool, data []byte) {
	if m.m2 {
		m.out.Write([]byte{0, 0, 0, 0})
	}
	b := []byte{syncByte, byte(pid >> 8), byte(pid), 0x10 | m.cc[pid]&15}
	m.cc[pid]++
	if start {
		b[1] |= 0x40
	}
	if n := packetSize - 4 - len(data); n > 0 { // an adaptation field fills the packet up
		b[3] |= 0x20
		b = append(b, byte(n-1))
		if n > 1 {
			b = append(append(b, 0), bytes.Repeat([]byte{0xff}, n-2)...)
		}
	}
	m.out.Write(append(b, data...))
}

func (m *muxer) split(pid int, data []byte) {
	for start := true; start || len(data) > 0; start = false {
		n := min(len(data), packetSize-4)
		m.packet(pid, start, data[:n])
		data = data[n:]
	}
}

func (m *muxer) section(pid int, id byte, number int, body []byte) {
	n := len(body) + 9
	sec := append([]byte{id, 0xb0 | byte(n>>8), byte(n), byte(number >> 8), byte(number), 0xc1, 0, 0}, body...)
	c := crc32(sec)
	sec = append(sec, byte(c>>24), byte(c>>16), byte(c>>8), byte(c))
	m.split(pid, append([]byte{0}, sec...))
}

// tables writes a program of the streams given, each a type and its PID.
func (m *muxer) tables(streams ...[2]int) {
	m.section(0, 0, 1, []byte{0, 1, 0xe1, 0})
	body := []byte{0xff, 0xff, 0xf0, 0}
	for _, s := range streams {
		body = append(body, byte(s[0]), 0xe0|byte(s[1]>>8), byte(s[1]), 0xf0, 6, 0x0a, 4, 'e', 'n', 'g', 0)
	}
	m.section(0x100, 2, 1, body)
}

// pes writes a PES packet; a time below zero is left out.
func (m *muxer) pes(pid int, pts int64, data []byte) {
	h := []byte{0, 0, 1, 0xe0, 0, 0, 0x80, 0, 0}
	if pts >= 0 {
		h[7], h[8] = 0x80, 5
		h = append(h, 0x21|byte(pts>>29)&0x0e, byte(pts>>22), byte(pts>>14)|1, byte(pts>>7), byte(pts<<1)|1)
	}
	m.split(pid, append(h, data...))
}

const (
	videoPID = 0x101
	audioPID = 0x102
)

// sps is that of a High profile stream of 320x240, pps one that goes with it.
var (
	sps = []byte{0x67, 0x64, 0x00, 0x0d, 0xac, 0xd9, 0x41, 0x41, 0xfb, 0x01, 0x10, 0x00, 0x00, 0x03, 0x00, 0x10, 0x00, 0x00, 0x03, 0x03, 0x20, 0xf1, 0x42, 0x99, 0x60}
	pps = []byte{0x68, 0xeb, 0xe3, 0xcb, 0x22, 0xc0}
)

func stream(units ...[]byte) (out []byte) {
	for _, u := range units {
		out = append(append(out, 0, 0, 0, 1), u...)
	}
	return out
}

// picture is a picture with a number in it: "i" an IDR picture, "r" an intra
// picture with a recovery point, "p" any other.
func picture(kind byte, n int) []byte {
	switch kind {
	case 'i':
		return stream([]byte{9, 0x10}, sps, pps, []byte{0x65, 0x88, byte(n), 0x80})
	case 'r':
		return stream([]byte{9, 0x10}, sps, pps, []byte{6, 6, 1, 0xc4, 0x80}, []byte{0x41, 0x88, byte(n), 0x80})
	}
	return stream([]byte{9, 0x30}, []byte{0x41, 0x9a, byte(n), 0x80})
}

// aac is an ADTS frame (LC, 48 kHz, stereo) of n bytes that hold a number.
func aac(n, number int) []byte {
	b := make([]byte, n)
	copy(b, []byte{0xff, 0xf1, 0x4c, 0x80 | byte(n>>11), byte(n >> 3), byte(n<<5) | 0x1f, 0xfc})
	b[7], b[8] = byte(number>>8), byte(number)
	return b
}

func open(t *testing.T, b []byte) *File {
	t.Helper()
	f, err := Open(context.Background(), bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func packets(t *testing.T, r *Reader) (out []Packet) {
	t.Helper()
	for {
		p, err := r.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, p)
	}
}

// numbers returns the numbers of the pictures read.
func numbers(ps []Packet) (out []int) {
	for _, p := range ps {
		out = append(out, int(p.Data[len(p.Data)-2]))
	}
	return out
}

const frame = 3600 // a picture at 25 a second

// clip is a file with a program of a second of video, in groups of ten
// pictures, and sound. Its times start at from.
func clip(m2 bool, from int64) []byte {
	m := &muxer{m2: m2}
	m.tables([2]int{0x1b, videoPID}, [2]int{0x0f, audioPID})
	at := func(n int64) int64 { return (from + n) & (1<<33 - 1) }
	for i := range 25 {
		kind := byte('p')
		if i%10 == 0 {
			kind = 'i'
		}
		m.pes(videoPID, at(int64(i)*frame), picture(kind, i))
		if i%5 == 0 {
			var b []byte
			for k := range 10 {
				b = append(b, aac(200+i+k, i*2+k)...)
			}
			m.pes(audioPID, at(int64(i*2)*aacFrame*Rate/48000), b)
		}
	}
	return m.out.Bytes()
}

func TestOpen(t *testing.T) {
	for _, c := range []struct {
		name string
		m2   bool
		from int64
	}{{"188", false, 126000}, {"192", true, 126000}, {"wrap", false, 1<<33 - 40000}} {
		t.Run(c.name, func(t *testing.T) {
			f := open(t, clip(c.m2, c.from))
			if len(f.Streams) != 2 || f.Start != c.from {
				t.Fatalf("%d streams from %d, want 2 from %d", len(f.Streams), f.Start, c.from)
			}
			v, a := f.Streams[0], f.Streams[1]
			if v.Kind != Video || v.Codec != "h264" || v.Err != nil || v.Frames != 25 || v.Period != frame || v.Varies || v.End-v.Start != 25*frame || v.Language != "eng" {
				t.Errorf("video: %+v", v)
			}
			if a.Kind != Audio || a.Codec != "aac" || a.Err != nil || a.Frames != 50 || a.SampleRate != 48000 || a.End-a.Start != 50*1920 || !bytes.Equal(a.Config, []byte{0x11, 0x90}) {
				t.Errorf("audio: %+v", a)
			}
			ps := packets(t, f.NewReader(context.Background(), v))
			for i, p := range ps {
				if p.Time != time.Duration(i)*40*time.Millisecond || p.Sync != (i%10 == 0) {
					t.Errorf("picture %d at %v, sync %v", i, p.Time, p.Sync)
				}
			}
			if n := numbers(ps); len(n) != 25 || n[24] != 24 {
				t.Errorf("pictures %v", n)
			}
			// Without the delimiter, each unit behind its length.
			if want := []byte{0, 0, 0, 4, 0x41, 0x9a, 1, 0x80}; !bytes.Equal(ps[1].Data, want) {
				t.Errorf("sample % x, want % x", ps[1].Data, want)
			}
			sound := packets(t, f.NewReader(context.Background(), a))
			for i, p := range sound {
				if d := p.Time - time.Duration(i)*1024*time.Second/48000; d < -time.Millisecond || d > time.Millisecond || int(p.Data[0])<<8|int(p.Data[1]) != i {
					t.Errorf("AAC frame %d: number %d at %v", i, p.Data[1], p.Time)
				}
			}
			if len(sound) != 50 {
				t.Errorf("%d AAC frames, want 50", len(sound))
			}
			// Places to start.
			r := f.NewReader(context.Background(), v)
			r.SeekTime(700 * time.Millisecond)
			if n := numbers(packets(t, r)); len(n) != 15 || n[0] != 10 {
				t.Errorf("from 0.7 s: pictures %v, want them from 10 on", n)
			}
			r = f.NewReader(context.Background(), v)
			r.SeekTime(800 * time.Millisecond)
			if n := numbers(packets(t, r)); len(n) != 5 || n[0] != 20 {
				t.Errorf("from 0.8 s: pictures %v, want them from 20 on", n)
			}
			r = f.NewReader(context.Background(), a)
			if n := r.SeekFrame(45); n != 32 {
				t.Errorf("sought 45 frames, at %d; want 32", n)
			}
			rest := packets(t, r)
			if len(rest) != 18 || rest[0].Data[1] != 32 || rest[0].Time != sound[32].Time {
				t.Errorf("after the seek: %d frames, the first is %d at %v; want 18 from 32 at %v", len(rest), rest[0].Data[1], rest[0].Time, sound[32].Time)
			}
		})
	}
}

// TestFramesAcrossPackets cuts AAC frames without regard to the PES packets
// they are in: what a seek finds must be what a read from the start does.
func TestFramesAcrossPackets(t *testing.T) {
	var data []byte
	for i := range 200 {
		data = append(data, aac(150+i, i)...)
	}
	m := &muxer{}
	m.tables([2]int{0x0f, audioPID})
	for n := 0; len(data) > 0; n++ {
		k := min(777, len(data))
		m.pes(audioPID, int64(n)*7000, data[:k])
		data = data[k:]
	}
	f := open(t, m.out.Bytes())
	a := f.Streams[0]
	if a.Frames != 200 {
		t.Fatalf("%d frames, want 200", a.Frames)
	}
	all := packets(t, f.NewReader(context.Background(), a))
	for n := range int64(200) {
		r := f.NewReader(context.Background(), a)
		at := r.SeekFrame(n)
		if at > n || n-at > 2*pointEvery {
			t.Fatalf("sought %d, at %d", n, at)
		}
		if rest := packets(t, r); !slices.EqualFunc(rest, all[at:], func(a, b Packet) bool { return a.Time == b.Time && bytes.Equal(a.Data, b.Data) }) {
			t.Fatalf("from frame %d: not the frames of a read from the start", at)
		}
	}
}

// TestStartInsideGroup covers a stream cut out of a broadcast: it starts with
// pictures that refer to ones that are gone.
func TestStartInsideGroup(t *testing.T) {
	m := &muxer{}
	m.tables([2]int{0x1b, videoPID})
	// In the order they are stored: a kind and when it is shown.
	for _, p := range []struct {
		kind byte
		at   int64
	}{{'p', 10}, {'p', 11}, {'r', 15}, {'p', 13}, {'p', 14}, {'p', 17}, {'r', 20}, {'p', 19}, {'p', 21}} {
		m.pes(videoPID, p.at*frame, picture(p.kind, int(p.at)))
	}
	f := open(t, m.out.Bytes())
	v := f.Streams[0]
	if got := numbers(packets(t, f.NewReader(context.Background(), v))); !slices.Equal(got, []int{15, 17, 20, 19, 21}) {
		t.Errorf("pictures %v", got)
	}
	if v.Frames != 5 || v.Start != 15*frame {
		t.Errorf("%d pictures from %d, want 5 from %d", v.Frames, v.Start, 15*frame)
	}
	// A stream with no such picture at all is read as it is.
	m = &muxer{}
	m.tables([2]int{0x1b, videoPID})
	for i := range 6 {
		m.pes(videoPID, int64(i)*frame, append(stream(sps, pps), picture('p', i)...))
	}
	f = open(t, m.out.Bytes())
	if got := numbers(packets(t, f.NewReader(context.Background(), f.Streams[0]))); len(got) != 6 {
		t.Errorf("no place to start: pictures %v, want all six", got)
	}
}

// TestDamage takes bytes out of a file, puts packets in twice and loses one:
// what is left is read.
func TestDamage(t *testing.T) {
	whole := clip(false, 0)
	count := func(b []byte) (int64, int64) {
		f := open(t, b)
		return f.Streams[0].Frames, f.Streams[1].Frames
	}
	at := 3 * packetSize * (len(whole) / packetSize / 6)
	cut := append(slices.Clone(whole[:at+50]), whole[at+90:]...)
	if v, a := count(cut); v < 23 || a < 38 {
		t.Errorf("40 bytes gone: %d pictures and %d AAC frames", v, a)
	}
	junk := append(append(slices.Clone(whole[:at]), bytes.Repeat([]byte{syncByte, 1, 2}, 1000)...), whole[at:]...)
	if v, a := count(junk); v < 23 || a < 38 {
		t.Errorf("3000 bytes of something else: %d pictures and %d AAC frames", v, a)
	}
	var twice []byte
	for i := 0; i < len(whole); i += packetSize {
		twice = append(append(twice, whole[i:i+packetSize]...), whole[i:i+packetSize]...)
	}
	if v, a := count(twice); v != 25 || a != 50 {
		t.Errorf("every packet twice: %d pictures and %d AAC frames, want 25 and 50", v, a)
	}
	if v, _ := count(whole[:len(whole)*2/3]); v < 12 || v > 20 {
		t.Errorf("the file cut to two thirds: %d pictures", v)
	}
}

// TestShortPES covers a PES packet that states a length shorter than its own
// header, which the fuzz test found: it is passed over.
func TestShortPES(t *testing.T) {
	b := clip(false, 0)
	for i := 0; i < len(b); i += packetSize {
		if p := b[i : i+packetSize]; pidOf(p) == videoPID && starts(p) {
			payload(p)[5] = 1
			break
		}
	}
	// The first picture is the only place to start before the tenth.
	if v := open(t, b).Streams[0]; v.Frames != 15 {
		t.Errorf("%d pictures, want 15", v.Frames)
	}
}

func TestRefused(t *testing.T) {
	m := &muxer{}
	m.section(0, 0, 1, []byte{0, 1, 0xe1, 0})
	m.pes(videoPID, 0, picture('i', 0))
	m.pes(videoPID, 1, picture('i', 0))
	if _, err := Open(context.Background(), bytes.NewReader(m.out.Bytes()), int64(m.out.Len())); !errors.Is(err, ErrNoProgram) {
		t.Errorf("no map table: %v, want ErrNoProgram", err)
	}
	// Several pictures behind one time.
	m = &muxer{}
	m.tables([2]int{0x1b, videoPID})
	for i := range 8 {
		m.pes(videoPID, int64(i)*2*frame, append(picture('i', i), picture('p', i)...))
	}
	if f := open(t, m.out.Bytes()); f.Streams[0].Err == nil {
		t.Error("two pictures in each PES packet: no error")
	}
	// Encrypted.
	b := clip(false, 0)
	for i := 0; i < len(b); i += packetSize {
		if pidOf(b[i:]) == videoPID {
			b[i+3] |= 0x80
		}
	}
	if f := open(t, b); f.Streams[0].Err == nil || f.Streams[1].Err != nil {
		t.Errorf("encrypted video: %v; the sound beside it: %v", f.Streams[0].Err, f.Streams[1].Err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b = clip(false, 0)
	if _, err := Open(ctx, bytes.NewReader(b), int64(len(b))); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

// TestPrograms takes the program with a picture, wherever it is listed.
func TestPrograms(t *testing.T) {
	m := &muxer{}
	m.section(0, 0, 1, []byte{0, 0, 0xe0, 0x10, 0, 1, 0xe1, 0, 0, 2, 0xe1, 1})
	m.section(0x100, 2, 1, []byte{0xff, 0xff, 0xf0, 0, 0x0f, 0xe1, 2, 0xf0, 0})
	m.section(0x101, 2, 2, []byte{0xff, 0xff, 0xf0, 6, 5, 4, 'H', 'D', 'M', 'V', 0x1b, 0xe2, 0, 0xf0, 0, 0x81, 0xe2, 1, 0xf0, 0, 0x90, 0xe2, 2, 0xf0, 0, 6, 0xe2, 3, 0xf0, 3, 0x6a, 1, 0})
	f := open(t, m.out.Bytes())
	var got []string
	for _, s := range f.Streams {
		got = append(got, s.Codec)
	}
	if !slices.Equal(got, []string{"h264", "ac3", "hdmv_pgs_subtitle", "ac3"}) {
		t.Errorf("streams %q", got)
	}
}

// FuzzOpen opens anything at all and reads what is found, from the start and
// after a seek. The packets read must not hold more than the file does.
func FuzzOpen(f *testing.F) {
	f.Add(clip(false, 126000))
	f.Add(clip(true, 1<<33-40000))
	m := &muxer{}
	m.tables([2]int{0x1b, videoPID}, [2]int{0x24, 0x200}, [2]int{0x03, 0x201}, [2]int{6, audioPID})
	for i := range 4 {
		m.pes(videoPID, int64(i)*frame, picture('r', i))
		m.pes(videoPID, -1, []byte{1, 2, 3})
		m.pes(audioPID, int64(i)*frame, append(aac(100, i), aac(120, i)...))
	}
	f.Add(m.out.Bytes())
	f.Fuzz(func(t *testing.T, b []byte) {
		file, err := Open(context.Background(), bytes.NewReader(b), int64(len(b)))
		if err != nil {
			return
		}
		for _, s := range file.Streams {
			if s.Err != nil || s.Codec != "h264" && s.Codec != "aac" {
				continue
			}
			for _, seek := range []bool{false, true} {
				r := file.NewReader(context.Background(), s)
				var from int64
				if seek {
					r.SeekTime(time.Second)
					from = r.SeekFrame(40)
				}
				n, total := int64(0), 0
				for {
					p, err := r.Next()
					if err == io.EOF {
						break
					}
					if err != nil {
						t.Fatal(err)
					}
					n++
					total += len(p.Data)
				}
				if total > 2*len(b) {
					t.Fatalf("%s: %d bytes read from a file of %d", s.Codec, total, len(b))
				}
				if s.Codec == "aac" && n != s.Frames-from {
					t.Fatalf("%d AAC frames read after %d, of %d", n, from, s.Frames)
				}
				if s.Codec == "h264" && !seek && n != s.Frames {
					t.Fatalf("%d pictures read, %d counted", n, s.Frames)
				}
			}
		}
	})
}
