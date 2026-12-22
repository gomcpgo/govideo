//go:build darwin || (windows && (amd64 || arm64))

package oscodec

import (
	"math"
	"testing"

	"github.com/gomcpgo/govideo/codec"
)

// flushAudio returns the samples a decoder holds back until its stream ends,
// if it is one that holds any.
func flushAudio(t *testing.T, dec codec.AudioDecoder) []float32 {
	t.Helper()
	f, ok := dec.(codec.AudioFlusher)
	if !ok {
		return nil
	}
	fr, err := f.Flush()
	if err != nil {
		t.Fatal(err)
	}
	return fr.Samples
}

// TestAACRoundTrip encodes a sine with AudioToolbox and decodes it again.
func TestAACRoundTrip(t *testing.T) {
	if err := Load(); err != nil {
		t.Skipf("system codecs unavailable: %v", err)
	}
	const rate, seconds, freq = 48000, 2, 440.0
	enc, err := NewAACEncoder(AudioEncodeConfig{SampleRate: rate, Channels: 2, Bitrate: 128000})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	in := make([]float32, 2*rate*seconds)
	for i := 0; i < rate*seconds; i++ {
		v := float32(0.5 * math.Sin(2*math.Pi*freq*float64(i)/rate))
		in[2*i], in[2*i+1] = v, -v
	}
	var packets [][]byte
	for off := 0; off < len(in); off += 2 * 1600 { // uneven blocks, as the exporter sends
		out, err := enc.Encode(in[off:min(off+2*1600, len(in))])
		if err != nil {
			t.Fatal(err)
		}
		packets = append(packets, out...)
	}
	out, err := enc.Flush()
	if err != nil {
		t.Fatal(err)
	}
	packets = append(packets, out...)
	prime := enc.Priming()
	if want := (rate*seconds + prime + 1023) / 1024; len(packets) < want || len(packets) > want+1 {
		t.Errorf("%d packets, want %d (priming %d)", len(packets), want, prime)
	}
	if enc.FrameSize() != 1024 || prime < 1024 || prime > 4096 {
		t.Errorf("frame size %d, priming %d", enc.FrameSize(), prime)
	}
	if cfg := enc.Config(); len(cfg) != 2 || cfg[0] != 0x11 || cfg[1] != 0x90 {
		t.Errorf("AudioSpecificConfig % x, want 11 90 (AAC-LC, 48 kHz, stereo)", cfg)
	}

	dec, err := NewAudioDecoder(AudioConfig{Codec: "aac", SampleRate: rate, Channels: 2, Config: enc.Config()})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.(interface{ Close() error }).Close()
	var pcm []float32
	for i, p := range packets {
		fr, err := dec.Decode(p)
		if err != nil {
			t.Fatalf("decode packet %d: %v", i, err)
		}
		if fr.SampleRate != rate || fr.Channels != 2 {
			t.Fatalf("decoded format %d Hz, %d channels", fr.SampleRate, fr.Channels)
		}
		pcm = append(pcm, fr.Samples...)
	}
	pcm = append(pcm, flushAudio(t, dec)...)
	// After the priming samples the output is the input, sample for sample.
	if len(pcm) < 2*(prime+rate*seconds) {
		t.Fatalf("decoded %d frames, want at least %d", len(pcm)/2, prime+rate*seconds)
	}
	pcm = pcm[2*prime:]
	var errSum, sigSum float64
	for i := 2 * 2048; i < 2*rate*seconds-2*2048; i++ {
		d := float64(pcm[i] - in[i])
		errSum += d * d
		sigSum += float64(in[i]) * float64(in[i])
	}
	if snr := 10 * math.Log10(sigSum/(errSum+1e-12)); snr < 30 {
		t.Errorf("round trip SNR %.1f dB: the decoded audio is not aligned with the input", snr)
	}

	if _, err := NewAACEncoder(AudioEncodeConfig{SampleRate: 12345, Channels: 2}); err == nil {
		t.Error("encoder accepted an unsupported sample rate")
	}
	if _, err := NewAudioDecoder(AudioConfig{Codec: "opus", SampleRate: rate, Channels: 2}); err != ErrUnsupported {
		t.Errorf("opus: %v, want ErrUnsupported", err)
	}
}

// TestNearestBitrate checks the choice among the bit rates an encoder has.
func TestNearestBitrate(t *testing.T) {
	list := [][2]float64{{12000, 12000}, {16000, 16000}, {24000, 24000}, {48000, 48000}}
	for _, c := range []struct {
		want int
		in   [][2]float64
		ask  int
	}{
		{24000, list, 24000},
		{12000, list, 1},
		{48000, list, 1_000_000},
		{16000, list, 17000},
		{24000, list, 20000}, // midway: the higher
		{24000, list, 30000},
		{64000, [][2]float64{{8000, 32000}, {64000, 320000}}, 50000}, // ranges, not single rates
		{30000, [][2]float64{{8000, 32000}, {64000, 320000}}, 30000},
		{32000, [][2]float64{{8000, 32000}, {64000, 320000}}, 40000},
		{70000, nil, 70000},                          // nothing known: as asked
		{70000, [][2]float64{{0, 0}, {5, 1}}, 70000}, // nothing usable
	} {
		if got := nearestBitrate(c.ask, c.in); got != c.want {
			t.Errorf("%d among %v: %d, want %d", c.ask, c.in, got, c.want)
		}
	}
}

// TestAACPriming measures the encoder's delay and compares it with the
// priming it reports, at the lowest bit rate of each layout, at the
// encoder's own choice and at the highest. A file is cut by the reported
// figure, so where the two differ the sound is out of place: in its default
// delay mode the system encoder reports 2112 at its lowest rates while the
// sound is 1088 frames late (see NewAACEncoder).
func TestAACPriming(t *testing.T) {
	if err := Load(); err != nil {
		t.Skipf("system codecs unavailable: %v", err)
	}
	// A burst of noise, which lines up with itself at one place only.
	const frames, on, off = 12000, 3000, 7000
	noise := make([]float32, frames)
	seed, low := uint32(1), 0.0
	for i := on; i < off; i++ {
		seed = seed*1664525 + 1013904223
		low += 0.3 * (float64(int32(seed))/(1<<31) - low)
		noise[i] = float32(0.5 * low)
	}
	for _, rate := range aacEncoderRates {
		for channels := 1; channels <= 2; channels++ {
			for _, ask := range []int{1, 0, 1 << 30} {
				enc, err := NewAACEncoder(AudioEncodeConfig{SampleRate: rate, Channels: channels, Bitrate: ask})
				if err != nil {
					t.Errorf("%d Hz, %d channels, bit rate %d: %v", rate, channels, ask, err)
					continue
				}
				in := make([]float32, frames*channels)
				for i, v := range noise {
					for c := 0; c < channels; c++ {
						in[i*channels+c] = v
					}
				}
				packets, err := enc.Encode(in)
				if err != nil {
					t.Fatal(err)
				}
				rest, err := enc.Flush()
				if err != nil {
					t.Fatal(err)
				}
				dec, err := NewAudioDecoder(AudioConfig{Codec: "aac", SampleRate: rate, Channels: channels, Config: enc.Config()})
				if err != nil {
					t.Fatal(err)
				}
				var pcm []float32
				for _, p := range append(packets, rest...) {
					fr, err := dec.Decode(p)
					if err != nil {
						t.Fatal(err)
					}
					pcm = append(pcm, fr.Samples...)
				}
				pcm = append(pcm, flushAudio(t, dec)...)
				dec.(interface{ Close() error }).Close()
				delay, best := 0, math.Inf(-1)
				for lag := 0; lag <= 4500; lag++ {
					var sum float64
					for i := on - 100; i < off+100 && (i+lag)*channels < len(pcm); i++ {
						sum += float64(noise[i]) * float64(pcm[(i+lag)*channels])
					}
					if sum > best {
						delay, best = lag, sum
					}
				}
				if p, b := enc.Priming(), enc.Bitrate(); delay != p || b < 8000 || b > 320000 {
					t.Errorf("%d Hz, %d channels, bit rate %d (asked %d): the sound is %d frames late and the encoder reports %d of priming",
						rate, channels, b, ask, delay, p)
				}
				enc.Close()
			}
		}
	}
}

// TestAACLayout reads the channel layout of configurations: made up ones,
// and those of four files of the corpus, which leave their channels to a
// program config element.
func TestAACLayout(t *testing.T) {
	for _, c := range []struct {
		name          string
		asc           []byte
		config, front int
	}{
		{"AAC-LC, 48 kHz, stereo", []byte{0x11, 0x90}, 2, -1},
		{"AAC-LC, 48 kHz, 5.1", []byte{0x11, 0xb0}, 6, -1},
		{"HE-AAC signalled outright", []byte{0x2b, 0x92, 0x08, 0x00}, 2, -1},
		{"a stated frequency", []byte{0x17, 0x80, 0x5d, 0xc0, 0x10}, 2, -1},
		{"three channels in a program config element", []byte{0x12, 0x00, 0x05, 0x08, 0x00, 0x20, 0x01, 0x0f, 0x00}, 0, 2},
		{"5.1 in a program config element", []byte{0x10, 0x00, 0x04, 0x08, 0x05, 0x02, 0x01, 0x08, 0x80, 0x00, 0x00}, 0, 2},
		{"quad in a program config element", []byte{0x11, 0x80, 0x04, 0xc4, 0x04, 0x00, 0x21, 0x10}, 0, 1},
		{"five front channels and LFE", []byte{0x13, 0x00, 0x05, 0x8c, 0x01, 0x00, 0x01, 0x08, 0x80, 0x00, 0x56, 0xe5, 0x98}, 0, 3},
		{"the same with a coupling channel", []byte{0x12, 0x00, 0x05, 0x0c, 0x01, 0x02, 0x01, 0x08, 0x84, 0x00}, 0, 3},
		{"configuration 0 and nothing after", []byte{0x12, 0x00}, 0, -1},
		{"one byte", []byte{0x12}, -1, -1},
		{"empty", nil, -1, -1},
	} {
		if config, front := aacLayout(c.asc); config != c.config || front != c.front {
			t.Errorf("%s: channel configuration %d with %d front elements, want %d and %d", c.name, config, front, c.config, c.front)
		}
	}
}

// FuzzAACLayout: any bytes at all are read without a panic.
func FuzzAACLayout(f *testing.F) {
	f.Add([]byte{0x11, 0x90})
	f.Add([]byte{0x13, 0x00, 0x05, 0x8c, 0x01, 0x00, 0x01, 0x08, 0x80, 0x00, 0x56, 0xe5, 0x98})
	f.Fuzz(func(t *testing.T, asc []byte) {
		if config, front := aacLayout(asc); config < -1 || config > 15 || front < -1 || front > 15 {
			t.Fatalf("% x: channel configuration %d, %d front elements", asc, config, front)
		}
	})
}
