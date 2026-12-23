package codechdr

import (
	"bytes"

	"github.com/gomcpgo/govideo/internal/bits"
)

var startCode = []byte{0, 0, 1}

// SplitAnnexB calls each with every NAL unit of a byte stream (H.264 Annex
// B), without its start code or the zero bytes that may follow it.
func SplitAnnexB(stream []byte, each func(nal []byte)) {
	at := bytes.Index(stream, startCode)
	for at >= 0 {
		stream = stream[at+3:]
		at = bytes.Index(stream, startCode)
		nal := stream
		if at >= 0 {
			nal = stream[:at]
		}
		// A NAL unit ends in a byte that is not zero; zeros after it belong
		// to the next start code or are padding.
		for len(nal) > 0 && nal[len(nal)-1] == 0 {
			nal = nal[:len(nal)-1]
		}
		if len(nal) > 0 {
			each(nal)
		}
	}
}

// H264Sample turns a picture's byte stream into the sample an MP4 file would
// hold: each NAL unit behind its length in four bytes. Access unit delimiters
// and filler data, which are of use only in a byte stream, are left out.
func H264Sample(stream []byte) []byte {
	out := make([]byte, 0, len(stream)+16)
	SplitAnnexB(stream, func(nal []byte) {
		if t := nal[0] & 0x1f; t == 9 || t == 12 {
			return
		}
		n := len(nal)
		out = append(out, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
		out = append(out, nal...)
	})
	return out
}

// AVCRecord builds an AVCDecoderConfigurationRecord (ISO/IEC 14496-15
// §5.3.3) from a stream's parameter sets, for samples with NAL unit lengths
// of four bytes.
func AVCRecord(sps, pps [][]byte) ([]byte, error) {
	if len(sps) == 0 || len(pps) == 0 || len(sps) > 31 || len(pps) > 255 {
		return nil, invalid("%d sequence and %d picture parameter sets", len(sps), len(pps))
	}
	c := []byte{1, 0, 0, 0, 0xff, 0xe0 | byte(len(sps))}
	for _, s := range sps {
		if len(s) < 4 || len(s) > 0xffff {
			return nil, invalid("H.264 sequence parameter set of %d bytes", len(s))
		}
		c = append(c, byte(len(s)>>8), byte(len(s)))
		c = append(c, s...)
	}
	copy(c[1:4], sps[0][1:4]) // profile, constraints, level
	c = append(c, byte(len(pps)))
	for _, s := range pps {
		if len(s) < 1 || len(s) > 0xffff {
			return nil, invalid("H.264 picture parameter set of %d bytes", len(s))
		}
		c = append(c, byte(len(s)>>8), byte(len(s)))
		c = append(c, s...)
	}
	switch sps[0][1] {
	case 66, 77, 88:
		return c, nil
	}
	// The record of the other profiles goes on with the chroma format and the
	// bit depths, and a count of SPS extensions.
	r := bits.NewReader(bits.RemoveEmulationPrevention(sps[0][4:min(len(sps[0]), 32)]))
	r.UE() // seq_parameter_set_id
	chroma := r.UE()
	if chroma == 3 {
		r.Skip(1) // separate_colour_plane_flag
	}
	luma, chromaDepth := r.UE(), r.UE()
	if r.Err() != nil || chroma > 3 || luma > 6 || chromaDepth > 6 {
		return nil, invalid("H.264 sequence parameter set")
	}
	return append(c, 0xfc|byte(chroma), 0xf8|byte(luma), 0xf8|byte(chromaDepth), 0), nil
}

// H264Lead is what the NAL units of a picture say up to its first slice.
type H264Lead struct {
	IDR bool
	// Sync reports a picture a decoder can start at: an IDR picture, one
	// with a recovery point message that says the pictures are right from
	// there on (§D.2.8), or an intra picture that comes with a sequence
	// parameter set, as broadcast encoders write it.
	Sync bool
	Sets [][]byte // parameter sets, as they lie in the stream given
}

// ReadH264Lead reads the start of a picture's byte stream. The stream may be
// cut off anywhere after it: a parameter set is only taken if it is whole.
func ReadH264Lead(stream []byte) (l H264Lead) {
	var sps, intra bool
	at := bytes.Index(stream, startCode)
	for at >= 0 {
		stream = stream[at+3:]
		if len(stream) == 0 {
			break
		}
		typ := stream[0] & 0x1f
		if typ == 1 || typ == 5 {
			l.IDR = typ == 5
			break
		}
		if at = bytes.Index(stream, startCode); at < 0 {
			break
		}
		nal := bytes.TrimRight(stream[:at], "\x00")
		switch {
		case len(nal) < 2:
		case typ == 6:
			if m, ok := seiMessage(nal, 6); ok {
				r := bits.NewReader(m)
				l.Sync = l.Sync || r.UE() == 0 && r.Err() == nil // recovery_frame_cnt
			}
		case typ == 7, typ == 8:
			sps = sps || typ == 7
			l.Sets = append(l.Sets, nal)
		case typ == 9:
			intra = nal[1]>>5 == 0 // primary_pic_type: I slices alone
		}
	}
	l.Sync = l.Sync || l.IDR || sps && intra
	return l
}

// H264Delimiters counts the access unit delimiters of a byte stream.
func H264Delimiters(stream []byte) (n int) {
	SplitAnnexB(stream, func(nal []byte) {
		if nal[0]&0x1f == 9 {
			n++
		}
	})
	return n
}

// H264Sets collects the parameter sets of a stream that carries them among
// its pictures: the first of each id.
type H264Sets struct {
	sps, pps [][]byte
	seenS    [32]bool
	seenP    [256]bool
}

// Add takes a sequence or a picture parameter set and keeps a copy of it if
// it is the first with its id.
func (s *H264Sets) Add(nal []byte) {
	switch {
	case len(nal) > 4 && len(nal) <= 0xffff && nal[0]&0x1f == 7:
		r := bits.NewReader(nal[4:])
		if id := r.UE(); r.Err() == nil && id < 32 && !s.seenS[id] && len(s.sps) < 31 {
			s.seenS[id] = true
			s.sps = append(s.sps, bytes.Clone(nal))
		}
	case len(nal) > 1 && len(nal) <= 0xffff && nal[0]&0x1f == 8:
		r := bits.NewReader(nal[1:])
		if id := r.UE(); r.Err() == nil && id < 256 && !s.seenP[id] && len(s.pps) < 255 {
			s.seenP[id] = true
			s.pps = append(s.pps, bytes.Clone(nal))
		}
	}
}

// Record returns the avcC record of the sets collected.
func (s *H264Sets) Record() ([]byte, error) { return AVCRecord(s.sps, s.pps) }

// ADTSFrame is what the header of an ADTS frame (ISO/IEC 13818-7 §6.2,
// 14496-3 §1.A.2) says.
type ADTSFrame struct {
	Size       int // bytes in the frame, header included
	Header     int // bytes of the header, its checksum included
	Blocks     int // AAC frames in it
	SampleRate int
	Channels   int     // channel configuration: 0 leaves them to the stream
	Config     [2]byte // the AudioSpecificConfig that describes the stream
}

// ADTSHeader decodes the header of an ADTS frame; ok is false where b does
// not start with a valid one.
func ADTSHeader(b []byte) (h ADTSFrame, ok bool) {
	if len(b) < 7 || b[0] != 0xff || b[1]&0xf6 != 0xf0 {
		return h, false
	}
	object, rate := b[2]>>6+1, b[2]>>2&15
	h.Header = 7
	if b[1]&1 == 0 {
		h.Header = 9
	}
	h.Channels = int(b[2]&1)<<2 | int(b[3]>>6)
	h.Size = int(b[3]&3)<<11 | int(b[4])<<3 | int(b[5]>>5)
	h.Blocks = int(b[6]&3) + 1
	h.SampleRate = aacSampleRates[rate]
	if h.SampleRate == 0 || h.Size <= h.Header {
		return h, false
	}
	h.Config = [2]byte{object<<3 | rate>>1, rate<<7 | byte(h.Channels)<<3}
	return h, true
}
