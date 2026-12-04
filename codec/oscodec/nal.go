package oscodec

// What the backends need to know of the samples of an H.264 or HEVC stream
// without decoding anything: how its NAL units are framed, where its
// parameter sets are, and whether a sample clears the decoder's references.
// Everything here reads input that is not trusted.

import "errors"

// nalLengthSize returns the size of the length prefix of the NAL units in a
// stream's samples, from its configuration record (ISO/IEC 14496-15 §5.3.3
// and §8.3.3), or 0 when the record is too short to say.
func nalLengthSize(c VideoConfig) int {
	at := map[string]int{"h264": 4, "hevc": 21}[c.Codec]
	if at == 0 || len(c.Record) <= at {
		return 0
	}
	return int(c.Record[at]&3) + 1
}

// cleanStart reports whether a sample holds a picture at which a decoder
// drops every reference picture it has: an IDR picture in H.264 (NAL unit
// type 5, H.264 §7.4.1.2.4), an IDR or BLA picture in HEVC (types 16 to 20,
// H.265 §8.1.3). From there on a session that has decoded something else
// behaves like a new one. A stream entered at any other sync sample (a
// recovery point, a CRA picture) leaves the old references in place, which
// a new session would not have had.
func cleanStart(codecName string, lenSize int, sample []byte) bool {
	if lenSize == 0 {
		return false
	}
	// A sample has a handful of NAL units; the bound is against bad input.
	for range 256 {
		if len(sample) < lenSize+2 {
			return false
		}
		n := 0
		for _, b := range sample[:lenSize] {
			n = n<<8 | int(b)
		}
		sample = sample[lenSize:]
		if n < 1 || n > len(sample) {
			return false
		}
		switch codecName {
		case "h264":
			if sample[0]&0x1f == 5 {
				return true
			}
		case "hevc":
			if t := sample[0] >> 1 & 0x3f; t >= 16 && t <= 20 {
				return true
			}
		}
		sample = sample[n:]
	}
	return false
}

var errBadRecord = errors.New("oscodec: the decoder configuration record is damaged")

// parameterSets returns the parameter sets of a decoder configuration
// record as a byte stream: each NAL unit behind a start code (H.264 Annex
// B), in the order of the record. The record is an
// AVCDecoderConfigurationRecord (ISO/IEC 14496-15 §5.3.3) for "h264" and an
// HEVCDecoderConfigurationRecord (§8.3.3) for "hevc".
func parameterSets(codecName string, record []byte) ([]byte, error) {
	var out []byte
	// sets appends count NAL units, each behind its length of 16 bits.
	sets := func(count int) error {
		for range count {
			if len(record) < 2 {
				return errBadRecord
			}
			n := int(record[0])<<8 | int(record[1])
			record = record[2:]
			if n == 0 || n > len(record) {
				return errBadRecord
			}
			out = append(append(out, 0, 0, 0, 1), record[:n]...)
			record = record[n:]
		}
		return nil
	}
	switch codecName {
	case "h264":
		if len(record) < 7 || record[0] != 1 {
			return nil, errBadRecord
		}
		count := int(record[5] & 0x1f)
		record = record[6:]
		if err := sets(count); err != nil { // sequence parameter sets
			return nil, err
		}
		if len(record) < 1 {
			return nil, errBadRecord
		}
		count = int(record[0])
		record = record[1:]
		if err := sets(count); err != nil { // picture parameter sets
			return nil, err
		}
	case "hevc":
		if len(record) < 23 || record[0] != 1 {
			return nil, errBadRecord
		}
		arrays := int(record[22])
		record = record[23:]
		for range arrays {
			if len(record) < 3 {
				return nil, errBadRecord
			}
			count := int(record[1])<<8 | int(record[2])
			record = record[3:]
			if err := sets(count); err != nil {
				return nil, err
			}
		}
	default:
		return nil, ErrUnsupported
	}
	if len(out) == 0 {
		return nil, errBadRecord
	}
	return out, nil
}

var errBadSample = errors.New("oscodec: a sample's NAL units do not fill it")

// annexB appends the NAL units of a sample to dst as a byte stream: a
// container holds each behind its length, of lenSize bytes, and a byte
// stream behind a start code.
func annexB(dst, sample []byte, lenSize int) ([]byte, error) {
	if lenSize < 1 || lenSize > 4 {
		return dst, errBadSample
	}
	for len(sample) > 0 {
		if len(sample) < lenSize {
			return dst, errBadSample
		}
		n := 0
		for _, b := range sample[:lenSize] {
			n = n<<8 | int(b)
		}
		sample = sample[lenSize:]
		if n < 0 || n > len(sample) {
			return dst, errBadSample
		}
		if n > 0 {
			dst = append(append(dst, 0, 0, 0, 1), sample[:n]...)
		}
		sample = sample[n:]
	}
	return dst, nil
}

// splitAnnexB calls each with every NAL unit of a byte stream, without its
// start code or the zero bytes that may follow it.
func splitAnnexB(stream []byte, each func(nal []byte)) {
	// start returns where the next start code (00 00 01) begins and ends.
	start := func(b []byte) (int, int) {
		for i := 0; i+3 <= len(b); i++ {
			if b[i] == 0 && b[i+1] == 0 && b[i+2] == 1 {
				return i, i + 3
			}
		}
		return len(b), len(b)
	}
	_, at := start(stream)
	for at < len(stream) {
		stream = stream[at:]
		end, next := start(stream)
		nal := stream[:end]
		// A NAL unit ends in a byte that is not zero; zeros after it belong
		// to the next start code or are padding.
		for len(nal) > 0 && nal[len(nal)-1] == 0 {
			nal = nal[:len(nal)-1]
		}
		if len(nal) > 0 {
			each(nal)
		}
		at = next
	}
}

// avcRecord builds an AVCDecoderConfigurationRecord (ISO/IEC 14496-15
// §5.3.3) for a High profile 4:2:0 stream of 8 bits from its parameter
// sets, with NAL unit lengths of four bytes.
func avcRecord(sps, pps [][]byte) ([]byte, error) {
	if len(sps) == 0 || len(pps) == 0 || len(sps) > 31 || len(pps) > 255 {
		return nil, errors.New("oscodec: the H.264 encoder produced no parameter sets")
	}
	c := []byte{1, 0, 0, 0, 0xff, 0xe0 | byte(len(sps))}
	for _, s := range sps {
		if len(s) < 4 || len(s) > 0xffff {
			return nil, errors.New("oscodec: unexpected H.264 parameter set")
		}
		c = append(c, byte(len(s)>>8), byte(len(s)))
		c = append(c, s...)
	}
	copy(c[1:4], sps[0][1:4]) // profile, constraints, level
	c = append(c, byte(len(pps)))
	for _, s := range pps {
		if len(s) < 1 || len(s) > 0xffff {
			return nil, errors.New("oscodec: unexpected H.264 parameter set")
		}
		c = append(c, byte(len(s)>>8), byte(len(s)))
		c = append(c, s...)
	}
	// High profile extension: 4:2:0, 8-bit luma and chroma, no SPS extensions.
	return append(c, 0xfd, 0xf8, 0xf8, 0), nil
}
