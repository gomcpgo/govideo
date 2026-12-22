package codechdr

import (
	"bytes"
	"testing"
)

func byteStream(units ...[]byte) (out []byte) {
	for _, u := range units {
		out = append(append(out, 0, 0, 1), u...)
	}
	return out
}

func TestH264Sample(t *testing.T) {
	got := H264Sample(byteStream([]byte{9, 0x10}, []byte{0x67, 1}, []byte{12, 0xff, 0x80}, []byte{0x65, 2, 3}))
	if want := []byte{0, 0, 0, 2, 0x67, 1, 0, 0, 0, 3, 0x65, 2, 3}; !bytes.Equal(got, want) {
		t.Errorf("% x, want % x", got, want)
	}
}

func TestReadH264Lead(t *testing.T) {
	sps, pps, slice, idr := []byte{0x67, 66, 0, 30, 0x80}, []byte{0x68, 0xee}, []byte{0x41, 0x9a, 1}, []byte{0x65, 0x88, 1}
	intra, any := []byte{9, 0x10}, []byte{9, 0xf0}
	// A message of another type (5) ahead of the recovery point (6).
	recovery := []byte{6, 5, 2, 0xaa, 0xbb, 6, 1, 0xc4, 0x80}
	later := []byte{6, 6, 1, 0x44, 0x80} // right only after some pictures
	for _, c := range []struct {
		name      string
		stream    []byte
		sync, idr bool
		sets      int
	}{
		{"IDR", byteStream(any, sps, pps, idr), true, true, 2},
		{"recovery point", byteStream(any, pps, recovery, slice), true, false, 1},
		{"recovery later", byteStream(any, later, slice), false, false, 0},
		{"intra with parameter sets", byteStream(intra, sps, pps, slice), true, false, 2},
		{"intra alone", byteStream(intra, slice), false, false, 0},
		{"parameter sets alone", byteStream(any, sps, pps, slice), false, false, 2},
		{"behind the slice", byteStream(any, slice, sps, recovery, slice), false, false, 0},
		{"cut inside a parameter set", byteStream(any, sps, pps)[:12], false, false, 0},
		{"no start code", slice, false, false, 0},
	} {
		if l := ReadH264Lead(c.stream); l.Sync != c.sync || l.IDR != c.idr || len(l.Sets) != c.sets {
			t.Errorf("%s: %+v, want sync %v, IDR %v, %d parameter sets", c.name, l, c.sync, c.idr, c.sets)
		}
	}
}

// TestH264Record checks that the record made of a stream's own parameter
// sets has the first of each id and, for the High profiles, the chroma
// format and bit depths.
func TestH264Record(t *testing.T) {
	var s H264Sets
	high := []byte{0x67, 110, 0, 31, 0xa6, 0x9b, 0x80} // id 0, 4:2:0, 10 bits of luma and 9 of chroma
	for _, nal := range [][]byte{{0x68, 0xee}, high, {0x67, 110, 0, 40, 0xa6, 0x9b, 0x80}, {0x68, 0x5e}, {0x68, 0xef}, {0x67}, {}} {
		s.Add(nal)
	}
	got, err := s.Record()
	want := append(append([]byte{1, 110, 0, 31, 0xff, 0xe1, 0, 7}, high...), 2, 0, 2, 0x68, 0xee, 0, 2, 0x68, 0x5e, 0xfd, 0xfa, 0xf9, 0)
	if err != nil || !bytes.Equal(got, want) {
		t.Errorf("% x, %v; want % x", got, err, want)
	}
	if got, err := AVCRecord([][]byte{{0x67, 66, 0, 30, 0x80}}, [][]byte{{0x68, 0xee}}); err != nil || len(got) != 6+2+5+1+2+2 {
		t.Errorf("Baseline: % x, %v; want nothing after the parameter sets", got, err)
	}
	if _, err := AVCRecord([][]byte{{0x67, 100, 0, 30}}, [][]byte{{0x68, 0xee}}); err == nil {
		t.Error("a High profile parameter set that is cut off was taken")
	}
	if _, err := new(H264Sets).Record(); err == nil {
		t.Error("a record was made of nothing")
	}
}

func TestADTSHeader(t *testing.T) {
	b := []byte{0xff, 0xf1, 0x4c, 0x80, 0x20, 0x1f, 0xfc} // LC, 48 kHz, stereo, 256 bytes
	h, ok := ADTSHeader(b)
	if want := (ADTSFrame{Size: 256, Header: 7, Blocks: 1, SampleRate: 48000, Channels: 2, Config: [2]byte{0x11, 0x90}}); !ok || h != want {
		t.Errorf("%+v, %v; want %+v", h, ok, want)
	}
	if a, err := ParseAudioSpecificConfig(h.Config[:]); err != nil || a.Profile != "LC" || a.SampleRate != 48000 || a.Channels != 2 {
		t.Errorf("its configuration: %+v, %v", a, err)
	}
	b[1] = 0xf0 // with a checksum
	if h, ok := ADTSHeader(b); !ok || h.Header != 9 {
		t.Errorf("with a checksum: %+v, %v", h, ok)
	}
	for name, b := range map[string][]byte{
		"short": b[:6], "layer": {0xff, 0xf3, 0x4c, 0x80, 0x20, 0x1f, 0xfc}, "rate": {0xff, 0xf1, 0x7c, 0x80, 0x20, 0x1f, 0xfc},
		"size": {0xff, 0xf1, 0x4c, 0x80, 0, 0xff, 0xfc},
	} {
		if h, ok := ADTSHeader(b); ok {
			t.Errorf("%s: taken for a header: %+v", name, h)
		}
	}
}
