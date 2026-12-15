package ogg

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

// The files of these tests are written here, page by page, so they need no
// encoder: a reader of Ogg looks at the first two bytes of an Opus packet,
// which say how long its sound is, and at nothing else of it.

// pkt returns an Opus packet of one frame of 20 ms (960 samples) and n
// bytes, marked by tag so that a test can tell packets apart.
func pkt(tag byte, n int) []byte {
	p := bytes.Repeat([]byte{tag}, n)
	p[0] = 0xf8 // the music layer, full band, 20 ms, mono, one frame
	return p
}

// head returns an identification header: one channel, preSkip samples to
// drop.
func head(preSkip int) []byte {
	h := append([]byte("OpusHead"), 1, 1, byte(preSkip), byte(preSkip>>8), 0x80, 0xbb, 0, 0, 0, 0, 0)
	return h
}

// tags returns a comment header with the given fields.
func tags(fields ...string) []byte {
	b := append([]byte("OpusTags"), 4, 0, 0, 0, 't', 'e', 's', 't')
	b = binary.LittleEndian.AppendUint32(b, uint32(len(fields)))
	for _, f := range fields {
		b = binary.LittleEndian.AppendUint32(b, uint32(len(f)))
		b = append(b, f...)
	}
	return b
}

// writer writes the pages of one stream.
type writer struct {
	buf    bytes.Buffer
	serial uint32
	seq    uint32
}

// page writes a page holding the given pieces. Each piece is a packet,
// or the part of one that lies on this page: continued says that the first
// piece goes on from the page before, and open that the last goes on to the
// next. flags are the first-page (2) and last-page (4) marks.
func (w *writer) page(granule int64, flags byte, continued, open bool, pieces ...[]byte) {
	var lacing, data []byte
	for i, p := range pieces {
		n := len(p)
		for ; n >= 255; n -= 255 {
			lacing = append(lacing, 255)
		}
		if !(open && i == len(pieces)-1) {
			lacing = append(lacing, byte(n))
		} else if n != 0 {
			panic("a piece that goes on must be a multiple of 255 bytes")
		}
		data = append(data, p...)
	}
	if continued {
		flags |= 1
	}
	h := append([]byte("OggS"), 0, flags)
	h = binary.LittleEndian.AppendUint64(h, uint64(granule))
	h = binary.LittleEndian.AppendUint32(h, w.serial)
	h = binary.LittleEndian.AppendUint32(h, w.seq)
	h = append(h, 0, 0, 0, 0, byte(len(lacing)))
	h = append(append(h, lacing...), data...)
	var crc uint32
	for _, c := range h {
		crc = crc<<8 ^ crcTable[byte(crc>>24)^c]
	}
	binary.LittleEndian.PutUint32(h[22:], crc)
	w.buf.Write(h)
	w.seq++
}

// stream writes a whole stream: its two headers, then pages of perPage
// packets of 960 samples each, numbered from 1, the last page marked as the
// last and ending trim samples short of its packets.
func stream(preSkip, packets, perPage, trim int, fields ...string) []byte {
	w := &writer{serial: 0x1234}
	w.page(0, 2, false, false, head(preSkip))
	w.page(0, 0, false, false, tags(fields...))
	for n := 0; n < packets; {
		var pieces [][]byte
		for k := 0; k < perPage && n < packets; k++ {
			n++
			pieces = append(pieces, pkt(byte(n), 40+n%7))
		}
		granule, flags := int64(n)*960, byte(0)
		if n == packets {
			granule, flags = granule-int64(trim), 4
		}
		w.page(granule, flags, false, false, pieces...)
	}
	return w.buf.Bytes()
}

func open(t testing.TB, data []byte) *File {
	t.Helper()
	f, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// packetTags reads the stream to its end and returns the mark of each
// packet.
func packetTags(t testing.TB, rd *Reader) (got []byte, before []int64) {
	t.Helper()
	for {
		p, b, err := rd.Next()
		if err == io.EOF {
			return got, before
		}
		if err != nil {
			t.Fatal(err)
		}
		got, before = append(got, p[1]), append(before, b)
	}
}

func TestOpen(t *testing.T) {
	data := stream(312, 100, 7, 648, "TITLE=a title", "artist=one", "ARTIST=two")
	f := open(t, data)
	if f.Header.Channels != 1 || f.Header.PreSkip != 312 || !bytes.Equal(f.Head, head(312)) {
		t.Errorf("header %+v", f.Header)
	}
	// 100 packets of 960 samples, less the 648 the last page cuts and the
	// 312 dropped from the start.
	if want := int64(100*960 - 648 - 312); f.Samples != want {
		t.Errorf("%d samples, want %d", f.Samples, want)
	}
	if f.Tags["title"] != "a title" || f.Tags["artist"] != "one;two" {
		t.Errorf("tags %v", f.Tags)
	}
	got, before := packetTags(t, f.NewReader(bytes.NewReader(data)))
	if len(got) != 100 {
		t.Fatalf("%d packets, want 100", len(got))
	}
	for i := range got {
		if got[i] != byte(i+1) || before[i] != int64(i)*960 {
			t.Fatalf("packet %d is marked %d and has %d samples before it", i, got[i], before[i])
		}
	}
}

// TestPackets cuts packets across pages every way the format has: a packet
// that ends exactly where a page does, one that goes on over a whole page,
// one whose length is a multiple of 255 bytes.
func TestPackets(t *testing.T) {
	w := &writer{serial: 7}
	w.page(0, 2, false, false, head(0))
	// A comment header that goes over two pages.
	tg := tags("COMMENT=" + string(bytes.Repeat([]byte{'x'}, 700)))
	w.page(-1, 0, false, true, tg[:510])
	w.page(0, 0, true, false, tg[510:])
	a, b, c, d := pkt(1, 255), pkt(2, 1000), pkt(3, 510), pkt(4, 3)
	w.page(960, 0, false, true, a, b[:255])   // a whole, b starts
	w.page(-1, 0, true, true, b[255:765])     // b goes on: no packet ends here
	w.page(3*960, 0, true, false, b[765:], c) // b ends, c whole
	w.page(4*960, 4, false, false, d)
	data := w.buf.Bytes()
	f := open(t, data)
	if f.Samples != 4*960 {
		t.Errorf("%d samples, want %d", f.Samples, 4*960)
	}
	if len(f.Tags["comment"]) != 700 {
		t.Errorf("a comment of %d bytes, want 700", len(f.Tags["comment"]))
	}
	rd := f.NewReader(bytes.NewReader(data))
	for i, want := range [][]byte{a, b, c, d} {
		p, before, err := rd.Next()
		if err != nil || !bytes.Equal(p, want) || before != int64(i)*960 {
			t.Fatalf("packet %d: %d bytes (want %d), %d samples before, %v", i, len(p), len(want), before, err)
		}
	}
	if _, _, err := rd.Next(); err != io.EOF {
		t.Errorf("after the last packet: %v", err)
	}
}

// TestOtherStreams reads the Opus stream of a file that holds another
// stream too, their pages in turn, and one that follows the Opus stream.
func TestOtherStreams(t *testing.T) {
	opus, other := &writer{serial: 1}, &writer{serial: 2}
	var file bytes.Buffer
	flush := func(w *writer) { file.Write(w.buf.Bytes()); w.buf.Reset() }
	other.page(0, 2, false, false, []byte("\x80theora and more"))
	flush(other)
	opus.page(0, 2, false, false, head(0))
	flush(opus)
	opus.page(0, 0, false, false, tags())
	flush(opus)
	for n := 1; n <= 10; n++ {
		other.page(int64(n), 0, false, false, bytes.Repeat([]byte{0xee}, 300))
		flush(other)
		flags := byte(0)
		if n == 10 {
			flags = 4
		}
		opus.page(int64(n)*960, flags, false, false, pkt(byte(n), 50))
		flush(opus)
	}
	// What follows the stream's last page is not the stream's.
	other.page(99, 4, false, false, []byte("the end"))
	flush(other)
	next := &writer{serial: 3}
	next.page(0, 2, false, false, head(0))
	next.page(5000*960, 4, false, false, pkt(0x77, 50))
	flush(next)
	data := file.Bytes()
	f := open(t, data)
	if f.Samples != 10*960 {
		t.Errorf("%d samples, want %d", f.Samples, 10*960)
	}
	got, _ := packetTags(t, f.NewReader(bytes.NewReader(data)))
	if !bytes.Equal(got, []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}) {
		t.Errorf("packets %v", got)
	}
}

// TestCutStream reads a stream that does not start at position 0, as one
// cut out of a longer stream does not: its sound starts at its first packet.
func TestCutStream(t *testing.T) {
	w := &writer{serial: 9}
	w.page(0, 2, false, false, head(100))
	w.page(0, 0, false, false, tags())
	const base = 48000 * 3600
	for n := 1; n <= 20; n++ {
		w.page(base+int64(n)*960, byte(n/20*4), false, false, pkt(byte(n), 30))
	}
	data := w.buf.Bytes()
	f := open(t, data)
	if want := int64(20*960 - 100); f.Samples != want {
		t.Errorf("%d samples, want %d", f.Samples, want)
	}
	rd := f.NewReader(bytes.NewReader(data))
	if passed := rd.Skip(5 * 960); passed != 5*960 {
		t.Errorf("passed %d samples, want %d", passed, 5*960)
	}
	if p, before, _ := rd.Next(); p[1] != 6 || before != 5*960 {
		t.Errorf("after the skip: packet %d with %d samples before it", p[1], before)
	}
}

// counter counts the bytes read through it.
type counter struct {
	r io.ReaderAt
	n int64
}

func (c *counter) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

// TestSkip goes to places through a long stream: the reader lands on the
// start of a page, with no more passed than asked and no more than a page
// short of it, and reads a small part of the file to get there.
func TestSkip(t *testing.T) {
	const packets, perPage = 20000, 50
	data := stream(312, packets, perPage, 0)
	f := open(t, data)
	var most int64
	for _, n := range []int64{0, 959, 47 * 960, 50 * 960, 50*960 + 1, 12345 * 960, 19999 * 960, 20000 * 960, 1 << 40} {
		c := &counter{r: bytes.NewReader(data)}
		rd := f.NewReader(c)
		passed := rd.Skip(n)
		want := min(n, int64(packets-1)*960) / (perPage * 960) * perPage * 960
		if n >= int64(packets)*960 {
			// Past the end: the last place a page starts.
			want = int64(packets-perPage) * 960
		}
		if passed != want {
			t.Errorf("skip %d: passed %d, want %d", n, passed, want)
			continue
		}
		p, before, err := rd.Next()
		if err != nil || before != passed || int(p[1]) != int(passed/960+1)&0xff {
			t.Errorf("skip %d: the next packet is marked %d and has %d samples before it (%v)", n, p[1], before, err)
		}
		if c.n > 200<<10 {
			t.Errorf("skip %d: read %d bytes of a file of %d", n, c.n, len(data))
		}
		most = max(most, c.n)
	}
	t.Logf("at most %d bytes read for a skip, of a file of %d", most, len(data))
}

// TestSkipContinued checks that a reader does not start on a page whose
// first packet goes on from the page before: the start of that packet, which
// says how long it is, would be missing.
func TestSkipContinued(t *testing.T) {
	w := &writer{serial: 5}
	w.page(0, 2, false, false, head(0))
	w.page(0, 0, false, false, tags())
	n := 0
	next := func(size int) []byte { n++; return pkt(byte(n), size) }
	// Pages of three packets; from the 10th page to the 19th the third
	// packet of each goes on to the next page.
	var carry []byte
	for pg := 0; pg < 40; pg++ {
		var pieces [][]byte
		continued := carry != nil
		if continued {
			pieces = append(pieces, carry)
			carry = nil
		}
		pieces = append(pieces, next(20), next(20))
		open := pg >= 10 && pg < 20
		if open {
			long := next(300)
			pieces, carry = append(pieces, long[:255]), long[255:]
		} else {
			pieces = append(pieces, next(20))
		}
		ended := n
		if open {
			ended--
		}
		w.page(int64(ended)*960, byte(pg/39*4), continued, open, pieces...)
	}
	data := w.buf.Bytes()
	f := open(t, data)
	for _, target := range []int64{20 * 960, 35 * 960, 48 * 960, 60 * 960, 100 * 960} {
		rd := f.NewReader(bytes.NewReader(data))
		passed := rd.Skip(target)
		if passed > target || passed%960 != 0 {
			t.Fatalf("skip %d: passed %d", target, passed)
		}
		p, before, err := rd.Next()
		if err != nil || before != passed || int(p[1]) != int(passed/960)+1 {
			t.Errorf("skip %d: passed %d, and the next packet is marked %d with %d before it (%v)", target, passed, p[1], before, err)
		}
		// A target among the pages that go on is reached from the last page
		// before them that ends with its packets.
		if target >= 32*960 && target < 62*960 && passed != 30*960 {
			t.Errorf("skip %d: passed %d, want %d", target, passed, 30*960)
		}
	}
}

// TestDamage reads a stream with a page whose checksum fails, bytes between
// pages that are no page, and an end that is cut off.
func TestDamage(t *testing.T) {
	clean := stream(0, 30, 3, 0)
	// The pages: two of headers, then ten of audio.
	var starts []int
	for i := 0; i+4 <= len(clean); i++ {
		if string(clean[i:i+4]) == "OggS" {
			starts = append(starts, i)
		}
	}
	if len(starts) != 12 {
		t.Fatalf("%d pages", len(starts))
	}
	t.Run("checksum", func(t *testing.T) {
		data := append([]byte(nil), clean...)
		data[starts[5]+40] ^= 0x10 // the fourth page of audio: packets 10 to 12
		f := open(t, data)
		got, _ := packetTags(t, f.NewReader(bytes.NewReader(data)))
		if len(got) != 27 || got[8] != 9 || got[9] != 13 {
			t.Errorf("packets %v", got)
		}
	})
	t.Run("junk", func(t *testing.T) {
		data := append(append(append([]byte(nil), clean[:starts[7]]...), "not a page: OggS and more"...), clean[starts[7]:]...)
		f := open(t, data)
		if got, _ := packetTags(t, f.NewReader(bytes.NewReader(data))); len(got) != 30 {
			t.Errorf("%d packets, want 30", len(got))
		}
		if f.Samples != 30*960 {
			t.Errorf("%d samples", f.Samples)
		}
	})
	t.Run("cut short", func(t *testing.T) {
		data := clean[:starts[9]+20] // inside the eighth page of audio
		f := open(t, data)
		if f.Samples != 21*960 {
			t.Errorf("%d samples, want %d: the pages that are whole", f.Samples, 21*960)
		}
		if got, _ := packetTags(t, f.NewReader(bytes.NewReader(data))); len(got) != 21 {
			t.Errorf("%d packets, want 21", len(got))
		}
	})
}

func TestNotOpus(t *testing.T) {
	ctx := context.Background()
	openErr := func(data []byte) error {
		_, err := Open(ctx, bytes.NewReader(data), int64(len(data)))
		return err
	}
	if err := openErr([]byte("RIFF....WAVEfmt ")); err != ErrNotOgg {
		t.Errorf("a file that is not Ogg: %v", err)
	}
	if err := openErr(nil); err != ErrNotOgg {
		t.Errorf("an empty file: %v", err)
	}
	w := &writer{serial: 1}
	w.page(0, 2, false, false, []byte("\x01vorbis and the rest of its header"))
	w.page(100, 4, false, false, []byte("audio"))
	var other *UnsupportedError
	if err := openErr(w.buf.Bytes()); !errors.As(err, &other) || other.Codec != "vorbis" {
		t.Errorf("a Vorbis file: %v", err)
	}
	// No comment header.
	w = &writer{serial: 1}
	w.page(0, 2, false, false, head(0))
	w.page(960, 4, false, false, pkt(1, 20))
	if err := openErr(w.buf.Bytes()); err == nil {
		t.Error("a stream with no comment header was opened")
	}
	// Audio on the page of the comment header.
	w = &writer{serial: 1}
	w.page(0, 2, false, false, head(0))
	w.page(960, 4, false, false, tags(), pkt(1, 20))
	if err := openErr(w.buf.Bytes()); err == nil {
		t.Error("a stream with audio on its comment header's page was opened")
	}
	// Headers and no audio: a stream of no length.
	w = &writer{serial: 1}
	w.page(0, 2, false, false, head(0))
	w.page(0, 4, false, false, tags())
	if f, err := Open(ctx, bytes.NewReader(w.buf.Bytes()), int64(w.buf.Len())); err != nil || f.Samples != 0 {
		t.Errorf("a stream with no audio: %v", err)
	}
	// A header that is not valid.
	w = &writer{serial: 1}
	w.page(0, 2, false, false, append([]byte("OpusHead"), 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)) // no channels
	w.page(0, 4, false, false, tags())
	if err := openErr(w.buf.Bytes()); err == nil {
		t.Error("a stream of no channels was opened")
	}
}

// FuzzOpen opens and reads what is not an Ogg file, or not quite.
func FuzzOpen(f *testing.F) {
	f.Add(stream(312, 12, 3, 100, "title=x"))
	f.Add(stream(0, 3, 1, 0))
	f.Add([]byte("OggS"))
	f.Fuzz(func(t *testing.T, data []byte) {
		file, err := Open(context.Background(), bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return
		}
		if file.Samples < 0 {
			t.Fatalf("%d samples", file.Samples)
		}
		rd := file.NewReader(bytes.NewReader(data))
		rd.Skip(int64(len(data)) * 7)
		for i := 0; i < 1<<16; i++ {
			if _, _, err := rd.Next(); err != nil {
				break
			}
		}
	})
}
