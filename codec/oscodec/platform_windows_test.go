//go:build windows && (amd64 || arm64)

package oscodec

import (
	"math"
	"testing"

	"github.com/gomcpgo/govideo/codec"
)

// aacEncoderRates are the sample rates the system's AAC encoder is tested
// at: all the encoder of Windows 11 has.
var aacEncoderRates = []int{11025, 16000, 22050, 24000, 32000, 44100, 48000}

// liveHandles is how many objects the system's callbacks can reach: none,
// since Media Foundation is given no callback.
func liveHandles() int { return 0 }

// TestAACDecoderHoldsAPacket records what the AAC decoder of Windows does
// with its output, which the pipeline is built around: it gives the samples
// of a packet when it is given the next one, so nothing for the first packet
// and, until Flush, nothing for the last; and the encoder's own delay is the
// frame of silence it is given first, no more (see NewAACEncoder). If a
// version of Windows changes either, this says so before a file is wrong.
func TestAACDecoderHoldsAPacket(t *testing.T) {
	if err := Load(); err != nil {
		t.Skipf("system codecs unavailable: %v", err)
	}
	const rate, frames = 48000, 10 * 1024
	enc, err := NewAACEncoder(AudioEncodeConfig{SampleRate: rate, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer enc.Close()
	in := make([]float32, frames)
	for i := range in {
		in[i] = float32(0.5 * math.Sin(2*math.Pi*440*float64(i)/rate))
	}
	packets, err := enc.Encode(in)
	if err != nil {
		t.Fatal(err)
	}
	rest, err := enc.Flush()
	if err != nil {
		t.Fatal(err)
	}
	// The frame of priming and ten of sound.
	if packets = append(packets, rest...); len(packets) != 11 {
		t.Fatalf("%d packets for %d sample frames and a frame of priming, want 11", len(packets), frames)
	}
	dec, err := NewAudioDecoder(AudioConfig{Codec: "aac", SampleRate: rate, Channels: 1, Config: enc.Config()})
	if err != nil {
		t.Fatal(err)
	}
	defer dec.(interface{ Close() error }).Close()
	var pcm []float32
	for i, p := range packets {
		fr, err := dec.Decode(p)
		if err != nil {
			t.Fatal(err)
		}
		if want := min(i, 1) * 1024; fr.Frames() != want {
			t.Errorf("packet %d gave %d sample frames, want %d", i, fr.Frames(), want)
		}
		pcm = append(pcm, fr.Samples...)
	}
	last, err := dec.(codec.AudioFlusher).Flush()
	if err != nil || last.Frames() != 1024 || last.SampleRate != rate || last.Channels != 1 {
		t.Fatalf("Flush gave %d sample frames (%v), want the 1024 of the last packet", last.Frames(), err)
	}
	pcm = append(pcm, last.Samples...)
	// The sound is the input, a frame late, from its first sample to its
	// last (the encoder's start and end apart).
	var errSum, sigSum float64
	for i := 64; i < frames-64; i++ {
		d := float64(pcm[i+enc.Priming()] - in[i])
		errSum += d * d
		sigSum += float64(in[i]) * float64(in[i])
	}
	if snr := 10 * math.Log10(sigSum/(errSum+1e-12)); snr < 30 {
		t.Errorf("the decoded sound against the input, %d sample frames on: %.1f dB, want 30", enc.Priming(), snr)
	}
}
