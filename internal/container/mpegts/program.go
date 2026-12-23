package mpegts

import (
	"strings"
)

// maxProgramScan is how far into the file the tables are looked for. They
// are sent several times a second.
const maxProgramScan = 16 << 20

// program is what the tables say of one program of the file.
type program struct {
	number  int
	pid     int // of its map table
	streams []*Stream
	mapped  bool // the map table has been read
}

// sections puts the sections of a table's PID together (H.222.0 §2.4.4).
type sections struct {
	open bool
	data []byte
}

// maxSection is the longest section of a program table.
const maxSection = 1024

// add takes the payload of a packet and calls each with every section that
// is whole with it and whose checksum is right.
func (s *sections) add(b []byte, start bool, each func([]byte)) {
	if start {
		// The first byte says where a new section starts; what comes before
		// it ends the one before.
		n := int(b[0])
		b = b[1:]
		if n > len(b) {
			s.open = false
			return
		}
		if s.open {
			s.data = append(s.data, b[:n]...)
			s.take(each)
		}
		b = b[n:]
		s.open, s.data = true, s.data[:0]
	}
	if s.open {
		s.data = append(s.data, b...)
		s.take(each)
	}
}

func (s *sections) take(each func([]byte)) {
	for len(s.data) >= 3 {
		n := 3 + int(s.data[1]&0x0f)<<8 + int(s.data[2])
		if s.data[0] == 0xff || n > maxSection {
			s.open = false // the padding after the last section, or damage
			return
		}
		if len(s.data) < n {
			return
		}
		if b := s.data[:n]; n >= 12 && crc32(b) == 0 {
			each(b)
		}
		s.data = append(s.data[:0], s.data[n:]...)
	}
}

// crc32 is the checksum of H.222.0 annex A; over a section and the checksum
// at its end it is 0.
func crc32(b []byte) uint32 {
	c := uint32(0xffffffff)
	for _, v := range b {
		c ^= uint32(v) << 24
		for range 8 {
			if c&0x80000000 != 0 {
				c = c<<1 ^ 0x04c11db7
			} else {
				c <<= 1
			}
		}
	}
	return c
}

// readPrograms reads the program tables at the start of the file, and
// returns the programs in the order in which the first table lists them.
func readPrograms(w *walker) ([]*program, error) {
	var (
		programs []*program
		tables   = map[int]*sections{0: {}}
	)
	begin := w.pos
	for w.pos-begin < maxProgramScan {
		pkt, _, err := w.next()
		if err != nil {
			return nil, err
		}
		if pkt == nil {
			break
		}
		s := tables[pidOf(pkt)]
		if s == nil {
			continue
		}
		b := payload(pkt)
		if b == nil || pkt[3]&0xc0 != 0 {
			continue
		}
		pid := pidOf(pkt)
		s.add(b, starts(pkt), func(sec []byte) {
			// A table that is not in force yet has a 0 in its sixth byte.
			body := sec[8 : len(sec)-4]
			switch {
			case sec[5]&1 == 0:
			case pid == 0 && sec[0] == 0 && programs == nil:
				for ; len(body) >= 4; body = body[4:] {
					number, at := int(body[0])<<8|int(body[1]), int(body[2]&0x1f)<<8|int(body[3])
					if number == 0 || at == 0 {
						continue // where the network's own table is
					}
					programs = append(programs, &program{number: number, pid: at})
					if tables[at] == nil {
						tables[at] = &sections{}
					}
				}
			case sec[0] == 2:
				for _, p := range programs {
					if p.pid == pid && !p.mapped && p.number == int(sec[3])<<8|int(sec[4]) {
						p.mapped, p.streams = true, readMap(body)
					}
				}
			}
		})
		left := 0
		for _, p := range programs {
			if !p.mapped {
				left++
			}
		}
		if programs != nil && left == 0 {
			break
		}
	}
	return programs, nil
}

// readMap reads the streams of a program from its map table, from the PID of
// the program's clock on.
func readMap(b []byte) (streams []*Stream) {
	if len(b) < 4 {
		return nil
	}
	n := int(b[2]&0x0f)<<8 | int(b[3])
	if 4+n > len(b) {
		return nil
	}
	// The stream types from 0x80 on are private. Blu-ray and AVCHD have a
	// set of their own, which a descriptor of the program announces.
	hdmv := false
	descriptors(b[4:4+n], func(tag byte, d []byte) {
		hdmv = hdmv || tag == 5 && strings.HasPrefix(string(d), "HDMV")
	})
	seen := map[int]bool{}
	for b = b[4+n:]; len(b) >= 5; {
		n := int(b[3]&0x0f)<<8 | int(b[4])
		if 5+n > len(b) {
			break
		}
		s := &Stream{Type: b[0], PID: int(b[1]&0x1f)<<8 | int(b[2])}
		s.identify(b[5:5+n], hdmv)
		if !seen[s.PID] {
			seen[s.PID] = true
			streams = append(streams, s)
		}
		b = b[5+n:]
	}
	return streams
}

func descriptors(b []byte, each func(tag byte, d []byte)) {
	for len(b) >= 2 && 2+int(b[1]) <= len(b) {
		each(b[0], b[2:2+int(b[1])])
		b = b[2+int(b[1]):]
	}
}

type coded struct {
	kind  Kind
	codec string
}

// streamTypes are the stream types of H.222.0 table 2-34, and of ATSC for
// AC-3.
var streamTypes = map[byte]coded{
	0x01: {Video, "mpeg1video"}, 0x02: {Video, "mpeg2video"}, 0x10: {Video, "mpeg4"}, 0x1b: {Video, "h264"},
	0x24: {Video, "hevc"}, 0x33: {Video, "vvc"},
	0x03: {Audio, "mp2"}, 0x04: {Audio, "mp2"}, 0x0f: {Audio, "aac"}, 0x11: {Audio, "aac_latm"},
	0x81: {Audio, "ac3"}, 0x87: {Audio, "eac3"},
}

// hdmvTypes are those of Blu-ray discs and AVCHD.
var hdmvTypes = map[byte]coded{
	0x80: {Audio, "pcm_bluray"}, 0x82: {Audio, "dts"}, 0x83: {Audio, "truehd"}, 0x84: {Audio, "eac3"},
	0x85: {Audio, "dts"}, 0x86: {Audio, "dts"}, 0x90: {Subtitle, "hdmv_pgs_subtitle"}, 0xea: {Video, "vc1"},
}

// registered are formats that a registration descriptor names, and dvbTags
// the descriptors of DVB that name one, for private streams (type 6).
var (
	registered = map[string]coded{
		"AC-3": {Audio, "ac3"}, "EAC3": {Audio, "eac3"}, "HEVC": {Video, "hevc"}, "Opus": {Audio, "opus"},
		"DTS1": {Audio, "dts"}, "DTS2": {Audio, "dts"}, "DTS3": {Audio, "dts"}, "AV01": {Video, "av1"},
	}
	dvbTags = map[byte]coded{
		0x6a: {Audio, "ac3"}, 0x7a: {Audio, "eac3"}, 0x7b: {Audio, "dts"},
		0x56: {Subtitle, "dvb_teletext"}, 0x59: {Subtitle, "dvb_subtitle"},
	}
)

// privateType is the stream type of private data in PES packets, which
// descriptors tell apart.
const privateType = 6

// identify sets what the stream holds from its type and its descriptors.
func (s *Stream) identify(desc []byte, hdmv bool) {
	c := coded{kind: Data}
	if t, ok := streamTypes[s.Type]; ok {
		c = t
	} else if t, ok := hdmvTypes[s.Type]; ok && hdmv {
		c = t
	}
	descriptors(desc, func(tag byte, d []byte) {
		if tag == 0x0a && len(d) >= 3 {
			s.Language = strings.ToLower(strings.TrimRight(string(d[:3]), " \x00"))
		}
		if s.Type != privateType || c.codec != "" {
			return
		}
		if t, ok := dvbTags[tag]; ok {
			c = t
		} else if tag == 5 && len(d) >= 4 {
			if t, ok := registered[string(d[:4])]; ok {
				c = t
			}
		}
	})
	s.Kind, s.Codec = c.kind, c.codec
}
