package opus

import (
	"bytes"
	"testing"
)

// TestParsePacket cuts packets of every form into their frames (RFC 6716
// §3.2), and refuses what the rules of §3.4 refuse.
func TestParsePacket(t *testing.T) {
	const toc = 0xf8 // the music layer, 20 ms; the low two bits are the form
	frame := func(n int, fill byte) []byte { return bytes.Repeat([]byte{fill}, n) }
	cat := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	for _, c := range []struct {
		name   string
		packet []byte
		self   bool // in the self-delimiting form
		frames [][]byte
		used   int // where the packet ends, if not at the end of the data
	}{
		{name: "one frame", packet: cat([]byte{toc}, frame(10, 1)), frames: [][]byte{frame(10, 1)}},
		{name: "one frame of no bytes", packet: []byte{toc}, frames: [][]byte{{}}},
		{name: "two frames of one size", packet: cat([]byte{toc | 1}, frame(7, 1), frame(7, 2)), frames: [][]byte{frame(7, 1), frame(7, 2)}},
		{name: "two frames of two sizes", packet: cat([]byte{toc | 2, 3}, frame(3, 1), frame(9, 2)), frames: [][]byte{frame(3, 1), frame(9, 2)}},
		{name: "a first size of two bytes", packet: cat([]byte{toc | 2, 252, 1}, frame(256, 1), frame(2, 2)), frames: [][]byte{frame(256, 1), frame(2, 2)}},
		{name: "three frames of one size", packet: cat([]byte{toc | 3, 3}, frame(4, 1), frame(4, 2), frame(4, 3)),
			frames: [][]byte{frame(4, 1), frame(4, 2), frame(4, 3)}},
		{name: "three frames of their own sizes", packet: cat([]byte{toc | 3, 0x83, 1, 2}, frame(1, 1), frame(2, 2), frame(5, 3)),
			frames: [][]byte{frame(1, 1), frame(2, 2), frame(5, 3)}},
		{name: "padding", packet: cat([]byte{toc | 3, 0x42, 5}, frame(4, 1), frame(4, 2), frame(5, 0)), frames: [][]byte{frame(4, 1), frame(4, 2)}},
		{name: "long padding", packet: cat([]byte{toc | 3, 0x41, 255, 3}, frame(6, 1), frame(254+3, 0)), frames: [][]byte{frame(6, 1)}},
		{name: "sizes and padding", packet: cat([]byte{toc | 3, 0xc2, 2, 3}, frame(3, 1), frame(4, 2), frame(2, 0)), frames: [][]byte{frame(3, 1), frame(4, 2)}},
		{name: "self-delimiting, one frame", self: true, packet: cat([]byte{toc, 5}, frame(5, 1), frame(20, 9)), frames: [][]byte{frame(5, 1)}, used: 7},
		{name: "self-delimiting, two of one size", self: true, packet: cat([]byte{toc | 1, 4}, frame(4, 1), frame(4, 2), frame(20, 9)),
			frames: [][]byte{frame(4, 1), frame(4, 2)}, used: 10},
		{name: "self-delimiting, two sizes", self: true, packet: cat([]byte{toc | 2, 2, 3}, frame(2, 1), frame(3, 2), frame(20, 9)),
			frames: [][]byte{frame(2, 1), frame(3, 2)}, used: 8},
		{name: "self-delimiting, three with sizes and padding", self: true, packet: cat([]byte{toc | 3, 0xc3, 2, 1, 2, 3}, frame(1, 1), frame(2, 2), frame(3, 3), frame(2, 0), frame(20, 9)),
			frames: [][]byte{frame(1, 1), frame(2, 2), frame(3, 3)}, used: 14},
	} {
		var frames [maxFrames][]byte
		gotTOC, count, used, err := parsePacket(c.packet, c.self, &frames)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		want := c.used
		if want == 0 {
			want = len(c.packet)
		}
		if gotTOC != c.packet[0] || count != len(c.frames) || used != want {
			t.Errorf("%s: %d frames to byte %d, want %d to %d", c.name, count, used, len(c.frames), want)
			continue
		}
		for i := range c.frames {
			if !bytes.Equal(frames[i], c.frames[i]) {
				t.Errorf("%s: frame %d is %x, want %x", c.name, i, frames[i], c.frames[i])
			}
		}
	}
	for name, packet := range map[string][]byte{
		"nothing":                               {},
		"two frames in an odd count of bytes":   cat([]byte{toc | 1}, frame(7, 1)),
		"a first size past the end":             {toc | 2, 9, 1, 2},
		"a size cut off":                        {toc | 2, 252},
		"no count of frames":                    {toc | 3},
		"a count of no frames":                  {toc | 3, 0},
		"more than 120 ms":                      cat([]byte{toc | 3, 7}, frame(7, 1)),
		"frames of one size that do not divide": cat([]byte{toc | 3, 3}, frame(10, 1)),
		"padding past the end":                  {toc | 3, 0x41, 9, 1},
		"padding with no length":                {toc | 3, 0x41},
		"sizes past the end":                    {toc | 3, 0x82, 9, 1},
		"a frame of more than 1275 bytes":       cat([]byte{toc}, frame(1276, 1)),
	} {
		var frames [maxFrames][]byte
		if _, count, _, err := parsePacket(packet, false, &frames); err == nil {
			t.Errorf("%s: parsed as %d frames", name, count)
		}
	}
	for name, packet := range map[string][]byte{
		"no size":                  {toc},
		"a size past the end":      {toc, 9, 1},
		"two of a size, one there": cat([]byte{toc | 1, 4}, frame(6, 1)),
	} {
		var frames [maxFrames][]byte
		if _, count, _, err := parsePacket(packet, true, &frames); err == nil {
			t.Errorf("self-delimiting, %s: parsed as %d frames", name, count)
		}
	}
}

// TestDecoderWithoutASound checks what needs no encoder: a decoder that has
// decoded nothing gives silence for frames that were not sent; a frame of
// the music layer whose bytes are all ones is silence; the layouts that are
// refused; and a channel mapped to no stream.
func TestDecoderWithoutASound(t *testing.T) {
	// The music layer's output is never quite zero: its last filter adds
	// 1e-30 to every sample, to keep its memory from running down into
	// numbers too small to be computed fast.
	silent := func(pcm []float32) bool {
		for _, v := range pcm {
			if v < -1e-20 || v > 1e-20 {
				return false
			}
		}
		return true
	}
	for _, channels := range []int{1, 2} {
		dec, err := NewDecoder(channels, 1, channels-1, []byte{0, 1}[:channels], 0)
		if err != nil {
			t.Fatal(err)
		}
		// A frame not sent, in each mode, before anything was decoded.
		for _, toc := range []byte{0x08, 0x48, 0x68, 0xf8} {
			pcm, err := dec.Decode([]byte{toc})
			if err != nil || len(pcm) != 960*channels || !silent(pcm) {
				t.Errorf("%d channels, an empty frame behind %#02x: %d samples, silent %v, %v", channels, toc, len(pcm), silent(pcm), err)
			}
		}
		// Frames of the music layer of each length, one and two channels in
		// the frame: bytes of ones are a frame that says "silence".
		for config := 28; config < 32; config++ {
			for stereo := 0; stereo < 2; stereo++ {
				toc := byte(config<<3 | stereo<<2)
				pcm, err := dec.Decode([]byte{toc, 0xff, 0xff, 0xff})
				if want := 120 << uint(config-28) * channels; err != nil || len(pcm) != want || !silent(pcm) {
					t.Errorf("%d channels, silence behind %#02x: %d samples (want %d), silent %v, %v", channels, toc, len(pcm), want, silent(pcm), err)
				}
			}
		}
		if dec.FinalRange() == 0 {
			t.Error("no range coder state after a frame")
		}
	}
	for name, c := range map[string]struct {
		channels, streams, coupled int
		mapping                    []byte
	}{
		"no channels":                 {0, 1, 0, nil},
		"no streams":                  {1, 0, 0, []byte{0}},
		"more coupled than streams":   {2, 1, 2, []byte{0, 1}},
		"a mapping of another length": {2, 1, 1, []byte{0}},
		"a channel of no stream":      {2, 1, 0, []byte{0, 1}},
		"too many streams":            {1, 200, 100, []byte{0}},
	} {
		if _, err := NewDecoder(c.channels, c.streams, c.coupled, c.mapping, 0); err == nil {
			t.Errorf("%s: a decoder was made", name)
		}
	}
	// Three channels from two streams, the middle one mapped to none.
	dec, err := NewDecoder(3, 2, 1, []byte{0, 255, 2}, 0)
	if err != nil {
		t.Fatal(err)
	}
	// The first stream's packet says how long it is; the second's does not.
	pcm, err := dec.Decode([]byte{0xfc, 2, 0xff, 0xff, 0xf8, 0xff, 0xff})
	if err != nil || len(pcm) != 3*960 || !silent(pcm) {
		t.Errorf("two streams: %d samples, %v", len(pcm), err)
	}
	// Streams of different lengths are not a packet.
	if _, err := dec.Decode([]byte{0xfc, 2, 0xff, 0xff, 0xf0, 0xff, 0xff}); err == nil {
		t.Error("streams of 20 and 10 ms in one packet were decoded")
	}
}
