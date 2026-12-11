//go:build windows && (amd64 || arm64)

package oscodec

import (
	"bytes"
	"math"
	"testing"
	"time"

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

// TestGraphicsDecoding holds the decoder on the graphics processor to the
// one in software: a stream decodes to the same pictures on both, sample for
// sample, however the pictures are taken from the decoder. Both paths end in
// the same copy out of two planes, and decoding H.264 has one right answer,
// so a difference is a picture read from the wrong place or a driver at
// fault. The ways of taking pictures are the ones a video stream has: each
// read as it comes (which is when a picture is copied as soon as it is
// decoded), one in four read and the rest dropped (when one is copied only
// if read), and all of them kept out before any is read, which is more than
// the decoder has textures for.
//
// It skips on a machine whose graphics adapter decodes no video, as a
// virtual machine's does not: there every decoder is the one in software,
// which the other tests cover.
func TestGraphicsDecoding(t *testing.T) {
	if err := Load(); err != nil {
		t.Skipf("system codecs unavailable: %v", err)
	}
	for _, size := range []struct{ w, h int }{{1280, 720}, {642, 362}} {
		const count = 40
		w, h := size.w, size.h
		packets, record := encodeGradient(t, w, h, 0, count, 20)
		cfg := VideoConfig{Codec: "h264", Width: w, Height: h, Record: record, Matrix: 1}
		// decode returns the frames that read picks, by picture number. A
		// picture is read when it comes if now is true, and else after the
		// last has come, the last first.
		decode := func(c VideoConfig, now bool, read func(i int) bool) map[int]*codec.VideoFrame {
			t.Helper()
			dec, err := NewVideoDecoder(c)
			if err != nil {
				t.Fatal(err)
			}
			defer dec.Close()
			out := map[int]*codec.VideoFrame{}
			var kept []codec.TimedPicture
			take := func(p codec.TimedPicture) {
				if i := int(p.PTS); read(i) {
					f, err := p.Picture.Frame(nil)
					if err != nil {
						t.Fatalf("picture %d: %v", i, err)
					}
					out[i] = f
				}
				p.Picture.Release()
			}
			done := make(chan error, 1)
			go func() {
				for i := 0; i <= len(packets); i++ {
					var got []codec.TimedPicture
					var err error
					if i < len(packets) {
						got, err = dec.Decode(packets[i].Data, time.Duration(i))
					} else {
						got, err = dec.Flush()
					}
					if err != nil {
						done <- err
						return
					}
					for _, p := range got {
						if now {
							take(p)
						} else {
							kept = append(kept, p)
						}
					}
				}
				done <- nil
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Minute):
				t.Fatal("the decoder has stopped: it waits for a picture to come back")
			}
			for i := len(kept) - 1; i >= 0; i-- {
				take(kept[i])
			}
			return out
		}
		all := func(int) bool { return true }
		soft := cfg
		soft.Software = true
		before := VideoDecoderStats()
		want := decode(soft, true, all)
		if n := VideoDecoderStats().Graphics - before.Graphics; n != 0 {
			t.Errorf("%dx%d: %d pictures of a decoder asked to run in software came from the graphics processor", w, h, n)
		}
		if len(want) != count {
			t.Fatalf("%dx%d: %d pictures in software, want %d", w, h, len(want), count)
		}
		for _, way := range []struct {
			name string
			now  bool
			read func(i int) bool
		}{
			{"each as it comes", true, all},
			{"one in four", true, func(i int) bool { return i%4 == 3 }},
			{"all kept out", false, all},
		} {
			before := VideoDecoderStats()
			got := decode(cfg, way.now, way.read)
			after := VideoDecoderStats()
			if after.Graphics == before.Graphics {
				t.Skip("no decoder ran on the graphics processor (no adapter of this machine decodes video, or GOVIDEO_MF_GPU=0): all run in software")
			}
			if n := after.Graphics - before.Graphics; n != count {
				t.Errorf("%dx%d, %s: %d of %d pictures came from the graphics processor", w, h, way.name, n, count)
			}
			if after.Pictures != before.Pictures {
				t.Errorf("%dx%d, %s: %d pictures still out", w, h, way.name, after.Pictures-before.Pictures)
			}
			for i := range count {
				f, ok := got[i]
				if ok != way.read(i) {
					t.Errorf("%dx%d, %s: picture %d read: %t", w, h, way.name, i, ok)
				}
				if !ok {
					continue
				}
				if f.Width != w || f.Height != h || !bytes.Equal(f.Y, want[i].Y) || !bytes.Equal(f.Cb, want[i].Cb) || !bytes.Equal(f.Cr, want[i].Cr) {
					t.Errorf("%dx%d, %s: picture %d is not the picture the software decoder gives (luma %.1f dB against it)",
						w, h, way.name, i, lumaPSNR(f, want[i]))
				}
			}
		}
		// A decoder goes on to another stream on the path it was opened
		// for, and not on the other.
		dec, err := NewVideoDecoder(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if r := dec.(Restarter); r.Restart(soft) || !r.Restart(cfg) {
			t.Errorf("%dx%d: a decoder on the graphics processor restarted in software, or did not restart as it was", w, h)
		}
		dec.Close()
	}
}
