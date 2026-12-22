package oscodec

import (
	"bytes"
	"testing"

	"github.com/gomcpgo/govideo/internal/codechdr"
)

// avcC and hvcC build configuration records around parameter sets.
func avcC(sps, pps [][]byte) []byte {
	c := []byte{1, 100, 0, 31, 0xff, 0xe0 | byte(len(sps))}
	for _, s := range sps {
		c = append(append(c, byte(len(s)>>8), byte(len(s))), s...)
	}
	c = append(c, byte(len(pps)))
	for _, s := range pps {
		c = append(append(c, byte(len(s)>>8), byte(len(s))), s...)
	}
	return c
}

func hvcC(arrays ...[][]byte) []byte {
	c := make([]byte, 22)
	c[0], c[21] = 1, 0xff
	c = append(c, byte(len(arrays)))
	for i, a := range arrays {
		c = append(c, byte(32+i), byte(len(a)>>8), byte(len(a)))
		for _, s := range a {
			c = append(append(c, byte(len(s)>>8), byte(len(s))), s...)
		}
	}
	return c
}

func TestParameterSets(t *testing.T) {
	sps, sps2, pps := []byte{0x67, 100, 0, 31, 0xac}, []byte{0x67, 66, 0, 30}, []byte{0x68, 0xee, 0x3c, 0x80}
	start := []byte{0, 0, 0, 1}
	join := func(units ...[]byte) (out []byte) {
		for _, u := range units {
			out = append(append(out, start...), u...)
		}
		return out
	}
	got, err := parameterSets("h264", avcC([][]byte{sps, sps2}, [][]byte{pps}))
	if err != nil || !bytes.Equal(got, join(sps, sps2, pps)) {
		t.Errorf("H.264: % x, %v", got, err)
	}
	// The record of a High profile stream goes on after the parameter sets.
	got, err = parameterSets("h264", append(avcC([][]byte{sps}, [][]byte{pps}), 0xfd, 0xf8, 0xf8, 0))
	if err != nil || !bytes.Equal(got, join(sps, pps)) {
		t.Errorf("H.264 with the High profile fields: % x, %v", got, err)
	}
	vps, hsps, hpps := []byte{0x40, 1, 0x0c}, []byte{0x42, 1, 1}, []byte{0x44, 1, 0xc1}
	got, err = parameterSets("hevc", hvcC([][]byte{vps}, [][]byte{hsps}, [][]byte{hpps, hpps}))
	if err != nil || !bytes.Equal(got, join(vps, hsps, hpps, hpps)) {
		t.Errorf("HEVC: % x, %v", got, err)
	}
	if _, err := parameterSets("vp9", avcC([][]byte{sps}, [][]byte{pps})); err != ErrUnsupported {
		t.Errorf("another codec: %v, want ErrUnsupported", err)
	}
	// Damage: every cut of a good record is an error or a shorter answer,
	// never a panic, and so is a count or a length that says too much.
	for _, c := range []struct {
		codec  string
		record []byte
	}{{"h264", avcC([][]byte{sps}, [][]byte{pps})}, {"hevc", hvcC([][]byte{vps}, [][]byte{hsps}, [][]byte{hpps})}} {
		for n := range c.record {
			if out, err := parameterSets(c.codec, c.record[:n]); err == nil && len(out) >= len(c.record)+8 {
				t.Errorf("%s cut to %d bytes: %d bytes of parameter sets", c.codec, n, len(out))
			}
		}
		if _, err := parameterSets(c.codec, c.record[:len(c.record)-1]); err == nil {
			t.Errorf("%s: a record that ends inside a parameter set was read", c.codec)
		}
	}
	bad := avcC([][]byte{sps}, [][]byte{pps})
	bad[5] = 0xff // 31 sequence parameter sets
	if _, err := parameterSets("h264", bad); err == nil {
		t.Error("a record that counts more parameter sets than it has was read")
	}
	for _, record := range [][]byte{nil, {1}, {0, 100, 0, 31, 0xff, 0xe0, 0}, {1, 100, 0, 31, 0xff, 0xe0, 0}} {
		if _, err := parameterSets("h264", record); err == nil {
			t.Errorf("record % x was read", record)
		}
	}
}

func TestAnnexB(t *testing.T) {
	a, b := []byte{0x65, 0x88, 0x84}, []byte{0x06, 5}
	for lenSize := 1; lenSize <= 4; lenSize++ {
		var sample []byte
		for _, u := range [][]byte{a, nil, b} { // an empty NAL unit is left out
			for i := lenSize - 1; i >= 0; i-- {
				sample = append(sample, byte(len(u)>>(8*i)))
			}
			sample = append(sample, u...)
		}
		got, err := annexB([]byte{9}, sample, lenSize)
		want := append(append([]byte{9, 0, 0, 0, 1}, a...), append([]byte{0, 0, 0, 1}, b...)...)
		if err != nil || !bytes.Equal(got, want) {
			t.Errorf("lengths of %d bytes: % x, %v", lenSize, got, err)
		}
		// And back.
		var units [][]byte
		codechdr.SplitAnnexB(got[1:], func(nal []byte) { units = append(units, nal) })
		if len(units) != 2 || !bytes.Equal(units[0], a) || !bytes.Equal(units[1], b) {
			t.Errorf("lengths of %d bytes: split into % x", lenSize, units)
		}
		for n := 1; n < len(sample); n++ {
			if _, err := annexB(nil, sample[:n], lenSize); err == nil && n != lenSize+len(a) && n != 2*lenSize+len(a) {
				t.Errorf("lengths of %d bytes: a sample cut to %d bytes was read", lenSize, n)
			}
		}
	}
	for _, lenSize := range []int{0, 5, -1} {
		if _, err := annexB(nil, []byte{0, 0, 0, 1, 0x65}, lenSize); err == nil {
			t.Errorf("a length of %d bytes was accepted", lenSize)
		}
	}
}

func TestSplitAnnexB(t *testing.T) {
	for _, c := range []struct {
		name   string
		stream []byte
		want   [][]byte
	}{
		{"start codes of three and four bytes", []byte{0, 0, 1, 0x67, 1, 0, 0, 0, 1, 0x68, 2, 0, 0, 1, 0x65, 3}, [][]byte{{0x67, 1}, {0x68, 2}, {0x65, 3}}},
		{"zeros after the last unit", []byte{0, 0, 0, 1, 0x65, 3, 0, 0, 0}, [][]byte{{0x65, 3}}},
		{"bytes before the first start code", []byte{7, 7, 0, 0, 1, 0x41, 9}, [][]byte{{0x41, 9}}},
		{"an emulation prevention byte is not a start code", []byte{0, 0, 1, 0x65, 0, 0, 3, 1, 5}, [][]byte{{0x65, 0, 0, 3, 1, 5}}},
		{"no start code", []byte{0x65, 1, 2}, nil},
		{"nothing after a start code", []byte{0, 0, 1}, nil},
		{"two start codes together", []byte{0, 0, 1, 0, 0, 1, 0x41}, [][]byte{{0x41}}},
		{"empty", nil, nil},
	} {
		var got [][]byte
		codechdr.SplitAnnexB(c.stream, func(nal []byte) { got = append(got, nal) })
		if len(got) != len(c.want) {
			t.Errorf("%s: % x, want % x", c.name, got, c.want)
			continue
		}
		for i := range got {
			if !bytes.Equal(got[i], c.want[i]) {
				t.Errorf("%s: unit %d is % x, want % x", c.name, i, got[i], c.want[i])
			}
		}
	}
}

func TestAVCRecord(t *testing.T) {
	sps, pps := []byte{0x67, 100, 0, 31, 0xac}, []byte{0x68, 0xee}
	rec, err := codechdr.AVCRecord([][]byte{sps}, [][]byte{pps})
	if err != nil {
		t.Fatal(err)
	}
	if rec[0] != 1 || rec[1] != 100 || rec[3] != 31 || rec[4]&3 != 3 {
		t.Errorf("record % x: not High profile at level 3.1 with lengths of four bytes", rec)
	}
	// It reads back as the parameter sets it was made from.
	got, err := parameterSets("h264", rec)
	if want := append(append([]byte{0, 0, 0, 1}, sps...), append([]byte{0, 0, 0, 1}, pps...)...); err != nil || !bytes.Equal(got, want) {
		t.Errorf("read back: % x, %v", got, err)
	}
	if nalLengthSize(VideoConfig{Codec: "h264", Record: rec}) != 4 {
		t.Error("the record does not state lengths of four bytes")
	}
	for _, c := range [][2][][]byte{{nil, {pps}}, {{sps}, nil}, {{{0x67}}, {pps}}, {{sps}, {{}}}} {
		if _, err := codechdr.AVCRecord(c[0], c[1]); err == nil {
			t.Errorf("a record was made from % x and % x", c[0], c[1])
		}
	}
}

// FuzzNAL gives the readers of records and samples anything at all: they
// must come back, with an error or without, and what they return must be
// bounded by what they were given.
func FuzzNAL(f *testing.F) {
	sps, pps := []byte{0x67, 100, 0, 31, 0xac}, []byte{0x68, 0xee, 0x3c, 0x80}
	f.Add(avcC([][]byte{sps}, [][]byte{pps}), uint8(4))
	f.Add(hvcC([][]byte{{0x40, 1}}, [][]byte{{0x42, 1}}, [][]byte{{0x44, 1}}), uint8(4))
	f.Add([]byte{0, 0, 0, 2, 0x65, 0x88, 0, 0, 1, 0x41}, uint8(4))
	f.Add([]byte{0, 0, 1, 0x67, 0, 0, 0, 1, 0x68}, uint8(1))
	f.Fuzz(func(t *testing.T, data []byte, lenSize uint8) {
		for _, name := range []string{"h264", "hevc"} {
			// Each parameter set costs two bytes of the record and gains
			// four of start code.
			if out, err := parameterSets(name, data); err == nil && len(out) > 2*len(data) {
				t.Fatalf("%s: %d bytes of parameter sets from a record of %d", name, len(out), len(data))
			}
			cleanStart(name, int(lenSize%6), data)
			nalLengthSize(VideoConfig{Codec: name, Record: data})
		}
		if n := int(lenSize % 6); n >= 1 {
			// A NAL unit of one byte behind a length of one becomes five.
			if out, err := annexB(nil, data, n); err == nil && len(out) > 5*len(data) {
				t.Fatalf("%d bytes of byte stream from a sample of %d", len(out), len(data))
			}
		}
		total := 0
		codechdr.SplitAnnexB(data, func(nal []byte) {
			if len(nal) == 0 || nal[len(nal)-1] == 0 {
				t.Fatalf("a NAL unit that is empty or ends in zero: % x", nal)
			}
			total += len(nal)
		})
		if total > len(data) {
			t.Fatalf("%d bytes of NAL units in a stream of %d", total, len(data))
		}
	})
}
