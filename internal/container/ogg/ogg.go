// Package ogg reads Opus streams in Ogg files (.opus, .ogg; RFC 3533,
// RFC 7845): the stream's header and tags, its length, and its packets. It
// decodes no audio.
//
// An Ogg file is a run of pages, each with a checksum, a position in its
// stream (the granule position: for Opus the count of samples at 48 kHz that
// end on the page) and a table that cuts its data into the pieces of
// packets. A file may hold several streams, their pages interleaved; the
// first Opus stream is the one read, and a file with none is refused with
// the name of what it holds.
package ogg

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/gomcpgo/govideo/internal/codechdr"
	"github.com/gomcpgo/govideo/internal/container/flac"
)

// ErrNotOgg reports a file that does not start with an Ogg page.
var ErrNotOgg = errors.New("ogg: not an Ogg file")

// UnsupportedError reports an Ogg file with no Opus stream; Codec names what
// its first stream holds ("vorbis", "flac", "theora", "speex"), or is empty
// if that is not recognised.
type UnsupportedError struct{ Codec string }

func (e *UnsupportedError) Error() string {
	if e.Codec == "" {
		return "ogg: no Opus stream in the file"
	}
	return "ogg: no Opus stream in the file, which holds " + e.Codec
}

const (
	pageHeaderSize = 27
	maxPageSize    = pageHeaderSize + 255 + 255*255
	maxHeadPages   = 64      // pages looked at for the streams' first packets
	maxTags        = 1 << 20 // bytes of the comment header that are read
	maxPacket      = 1 << 16 // an Opus packet is at most 255 streams of 1275 bytes and their lengths; more is not one
	rate           = 48000   // granule positions of Opus count samples at this rate
)

// File describes the Opus stream of an Ogg file.
type File struct {
	// Head is the identification header ("OpusHead"): what a decoder is
	// configured with.
	Head []byte
	// Header is Head parsed.
	Header *codechdr.OpusHeader
	// Tags are the fields of the comment header, their names in lower case.
	Tags map[string]string
	// Samples is the length of the sound in samples at 48 kHz: what is left
	// of the decode once the pre-skip is dropped from its start and the end
	// is cut where the last page says the stream ends.
	Samples int64
	// DataSize is the bytes of the pages that hold the audio.
	DataSize int64

	serial     uint32
	dataOffset int64 // the first page of audio
	end        int64 // past the last page of the stream
	start      int64 // the granule position before the first audio packet
	size       int64
}

// Sniff reports whether head starts with an Ogg page.
func Sniff(head []byte) bool { return len(head) >= 4 && string(head[:4]) == "OggS" }

var crcTable = func() (t [256]uint32) {
	for i := range t {
		r := uint32(i) << 24
		for j := 0; j < 8; j++ {
			if r&0x80000000 != 0 {
				r = r<<1 ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		t[i] = r
	}
	return t
}()

// page is one page of the file.
type page struct {
	pos     int64 // where it starts in the file
	size    int   // header and data
	flags   byte  // 1: its first packet continues one of the page before; 2: first of its stream; 4: last
	granule int64
	serial  uint32
	lacing  []byte
	data    []byte
}

// readPage reads the page at pos into buf, which holds at least maxPageSize
// bytes, and checks its checksum. ok is false if no whole, sound page starts
// there. The header is read first, which says how long the page is, so that
// no more of the file is read than the page.
func readPage(r io.ReaderAt, pos, size int64, buf []byte) (p page, ok bool) {
	if pos < 0 || pos+pageHeaderSize > size {
		return p, false
	}
	n := int(min(int64(pageHeaderSize+255), size-pos))
	if got, _ := r.ReadAt(buf[:n], pos); got < n {
		return p, false
	}
	if string(buf[:4]) != "OggS" || buf[4] != 0 {
		return p, false
	}
	segs := int(buf[26])
	if n < pageHeaderSize+segs {
		return p, false
	}
	dataLen := 0
	for _, l := range buf[pageHeaderSize : pageHeaderSize+segs] {
		dataLen += int(l)
	}
	total := pageHeaderSize + segs + dataLen
	if int64(total) > size-pos {
		return p, false
	}
	if total > n {
		if got, _ := r.ReadAt(buf[n:total], pos+int64(n)); got < total-n {
			return p, false
		}
	}
	b := buf[:total]
	// The checksum is taken with its own field as zeros.
	var crc uint32
	for i, c := range b {
		if i >= 22 && i < 26 {
			c = 0
		}
		crc = crc<<8 ^ crcTable[byte(crc>>24)^c]
	}
	if crc != binary.LittleEndian.Uint32(b[22:]) {
		return p, false
	}
	return page{pos: pos, size: total, flags: b[5], granule: int64(binary.LittleEndian.Uint64(b[6:])),
		serial: binary.LittleEndian.Uint32(b[14:]), lacing: b[pageHeaderSize : pageHeaderSize+segs],
		data: b[pageHeaderSize+segs : total]}, true
}

// findPage returns the first sound page that starts at or after pos and
// before limit. A page that starts at pos itself, as the one after a page
// does, costs no search.
func findPage(r io.ReaderAt, pos, limit, size int64, buf []byte) (page, bool) {
	if p, ok := readPage(r, pos, size, buf); ok && pos < limit {
		return p, true
	}
	var win [4096]byte
	for pos < limit {
		n, _ := r.ReadAt(win[:min(int64(len(win)), size-pos)], pos)
		if n < 4 {
			break
		}
		for i := 0; i+4 <= n && pos+int64(i) < limit; i++ {
			if win[i] == 'O' && win[i+1] == 'g' && win[i+2] == 'g' && win[i+3] == 'S' {
				if p, ok := readPage(r, pos+int64(i), size, buf); ok {
					return p, true
				}
			}
		}
		pos += int64(n - 3)
	}
	return page{}, false
}

// identify names the codec of a stream by the start of its first packet.
func identify(b []byte) string {
	for magic, name := range map[string]string{"OpusHead": "opus", "\x01vorbis": "vorbis", "\x7fFLAC": "flac",
		"\x80theora": "theora", "Speex   ": "speex"} {
		if len(b) >= len(magic) && string(b[:len(magic)]) == magic {
			return name
		}
	}
	return ""
}

// Open reads the headers of the file's Opus stream and measures the stream.
func Open(ctx context.Context, r io.ReaderAt, size int64) (*File, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	buf := make([]byte, maxPageSize)
	f := &File{Tags: map[string]string{}, size: size}
	// The streams of a file all start before any goes on: the first pages
	// are looked at for an Opus stream.
	pos, found, other := int64(0), false, ""
	for i := 0; i < maxHeadPages && !found; i++ {
		p, ok := readPage(r, pos, size, buf)
		if !ok {
			if i == 0 {
				return nil, ErrNotOgg
			}
			break
		}
		if p.flags&2 == 0 {
			break
		}
		pos += int64(p.size)
		if len(p.lacing) == 0 {
			continue
		}
		first := p.data[:min(len(p.data), int(p.lacing[0]))]
		switch codec := identify(first); {
		case codec == "opus" && len(p.lacing) == 1:
			f.serial, f.Head, found = p.serial, append([]byte(nil), first...), true
		case i == 0:
			other = codec
		}
	}
	if !found {
		return nil, &UnsupportedError{Codec: other}
	}
	var err error
	if f.Header, err = codechdr.ParseOpusHeader(f.Head); err != nil {
		return nil, fmt.Errorf("ogg: %w", err)
	}
	// The comment header is the stream's second packet, and the audio starts
	// on the page after the one it ends on.
	rd := &Reader{f: f, r: r, buf: buf, pos: pos, end: size}
	tags, err := rd.packet(maxTags)
	if err != nil || len(tags) < 8 || string(tags[:8]) != "OpusTags" {
		return nil, errors.New("ogg: Opus stream without a comment header")
	}
	flac.ParseComments(tags[8:], f.Tags)
	if rd.seg < len(rd.page.lacing) {
		return nil, errors.New("ogg: audio on the page of the Opus comment header")
	}
	f.dataOffset, f.end = rd.pos, size
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return f, f.measure(ctx, r, buf)
}

// measure finds where the stream starts and ends: the position its first
// page implies for its first packet, and the position of its last page.
func (f *File) measure(ctx context.Context, r io.ReaderAt, buf []byte) error {
	// The first page of audio: its position, less the samples of the packets
	// that end on it, is where the stream starts. That is 0 in a stream
	// written whole, and more in one cut out of a longer stream.
	rd := f.NewReader(r)
	rd.buf = buf
	var onPage int64
	first, firstEnd := int64(-1), false
	for {
		data, err := rd.packet(maxPacket)
		if err != nil {
			break
		}
		n, _ := codechdr.OpusPacketSamples(data)
		onPage += int64(n)
		if rd.seg == len(rd.page.lacing) && rd.page.granule >= 0 {
			first, firstEnd = rd.page.granule, rd.page.flags&4 != 0
			break
		}
	}
	if first < 0 {
		return nil // no audio
	}
	if first >= onPage {
		f.start = first - onPage
	} else if !firstEnd {
		// Only the stream's last page may end before its packets do.
		return errors.New("ogg: the first page of the Opus stream ends before its samples do")
	}
	// The last page of the stream: looked for from the end of the file, a
	// page's length at a time.
	last := int64(-1)
	for back := int64(maxPageSize); last < 0; back *= 4 {
		if err := ctx.Err(); err != nil {
			return err
		}
		from := max(f.dataOffset, f.size-back)
		for pos := from; ; {
			p, ok := findPage(r, pos, f.size, f.size, buf)
			if !ok {
				break
			}
			if p.serial == f.serial && p.granule >= 0 {
				last, f.end = p.granule, p.pos+int64(p.size)
			}
			pos = p.pos + int64(p.size)
		}
		if from == f.dataOffset {
			break
		}
	}
	if last < 0 {
		return nil
	}
	f.DataSize = f.end - f.dataOffset
	f.Samples = max(last-f.start-int64(f.Header.PreSkip), 0)
	return nil
}

// Reader reads the audio packets of the stream one after another.
type Reader struct {
	f    *File
	r    io.ReaderAt
	buf  []byte
	pos  int64 // the page after the one being read
	end  int64
	page page
	seg  int // the next piece of the page
	off  int // where it starts in the page's data
	pkt  []byte
	// done counts the samples of the packets read or passed over.
	done int64
}

// NewReader returns a reader at the first audio packet.
func (f *File) NewReader(r io.ReaderAt) *Reader {
	return &Reader{f: f, r: r, buf: make([]byte, maxPageSize), pos: f.dataOffset, end: f.end}
}

// nextPage moves to the stream's next page. Pages of other streams, and
// bytes that are no page, are passed over.
func (rd *Reader) nextPage() bool {
	for rd.pos < rd.end {
		p, ok := findPage(rd.r, rd.pos, rd.end, rd.f.size, rd.buf)
		if !ok {
			break
		}
		rd.pos = p.pos + int64(p.size)
		if p.serial != rd.f.serial {
			continue
		}
		rd.page, rd.seg, rd.off = p, 0, 0
		return true
	}
	rd.pos = rd.end
	rd.page, rd.seg, rd.off = page{}, 0, 0
	return false
}

// packet returns the next packet of the stream, which is valid until the
// next call. One longer than limit is an error.
func (rd *Reader) packet(limit int) ([]byte, error) {
	rd.pkt = rd.pkt[:0]
	started := false
	for {
		if rd.seg == len(rd.page.lacing) {
			if !rd.nextPage() {
				return nil, io.EOF
			}
			// A page that goes on with a packet whose start was not read
			// (the reader began here, or a page is missing): that packet is
			// passed over.
			if rd.page.flags&1 != 0 && !started {
				for rd.seg < len(rd.page.lacing) {
					l := rd.page.lacing[rd.seg]
					rd.seg++
					rd.off += int(l)
					if l < 255 {
						break
					}
				}
				continue
			}
			if rd.page.flags&1 == 0 && started {
				// The rest of the packet is missing: it ends here.
				return rd.pkt, nil
			}
		}
		if rd.seg == len(rd.page.lacing) {
			continue
		}
		l := int(rd.page.lacing[rd.seg])
		if len(rd.pkt)+l > limit {
			return nil, errors.New("ogg: packet too long")
		}
		rd.pkt = append(rd.pkt, rd.page.data[rd.off:rd.off+l]...)
		rd.seg++
		rd.off += l
		started = true
		if l < 255 {
			return rd.pkt, nil
		}
	}
}

// Next returns the next audio packet, which is valid until the next call,
// and the count of samples at 48 kHz, of the decode, that come before it in
// the stream. It returns io.EOF after the last.
func (rd *Reader) Next() (data []byte, before int64, err error) {
	data, err = rd.packet(maxPacket)
	if err != nil {
		return nil, 0, err
	}
	before = rd.done
	n, _ := codechdr.OpusPacketSamples(data)
	rd.done += int64(n)
	return data, before, nil
}

// Skip moves a reader that is at the first packet to the start of a later
// page, as far on as it can with no more than n samples of the decode passed
// over, and returns how many that is. It reads a few places in the file, not
// the pages on the way: a page states the position it ends at, so the file
// is halved until the page is near.
//
// It passes none, and the reader stays where it is, when no page fits: in a
// short file, or one whose positions do not rise.
func (rd *Reader) Skip(n int64) (passed int64) {
	f := rd.f
	target := f.start + n
	// prev is a page of the stream that ends at or before the target; after
	// hi every page ends past it.
	var prev page
	have := false
	from, hi := f.dataOffset, f.end
	for hi-from > 2*maxPageSize {
		mid := from + (hi-from)/2
		p, ok := findPage(rd.r, mid, hi, f.size, rd.buf)
		for ok && (p.serial != f.serial || p.granule < 0) {
			p, ok = findPage(rd.r, p.pos+int64(p.size), hi, f.size, rd.buf)
		}
		if !ok || p.granule > target {
			hi = mid
			continue
		}
		if have && p.granule < prev.granule {
			return 0 // positions that fall: not to be gone by
		}
		prev, have, from = p, true, p.pos+int64(p.size)
	}
	// The pages from there on, one by one. Reading can start after a page
	// only if the next one starts with a packet of its own: of a packet that
	// goes on from the page before, the start, which says how long it is,
	// would be missing.
	var at page
	found := false
	for pos := from; pos < f.end; {
		p, ok := findPage(rd.r, pos, f.end, f.size, rd.buf)
		if !ok {
			break
		}
		pos = p.pos + int64(p.size)
		if p.serial != f.serial {
			continue
		}
		if have && p.flags&1 == 0 {
			at, found = prev, true
		}
		if p.granule > target {
			break
		}
		if p.granule >= 0 {
			if have && p.granule < prev.granule {
				return 0
			}
			prev, have = p, true
		}
	}
	if !found || at.granule <= f.start {
		return 0
	}
	rd.pos = at.pos + int64(at.size)
	rd.page, rd.seg, rd.off = page{}, 0, 0
	rd.done = at.granule - f.start
	return rd.done
}
