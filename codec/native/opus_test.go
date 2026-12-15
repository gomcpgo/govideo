package native

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/gomcpgo/govideo/internal/container/ogg"
	"github.com/gomcpgo/govideo/internal/oracle"
)

// speechAndMusic is a second and a half of something like speech (a buzz
// with a moving pitch, hiss, and pauses of a quarter of a second, which a
// speech coder's voiced and unvoiced frames are for and which are long
// enough for an encoder to stop sending) and then notes with sharp starts;
// the channels differ.
func speechAndMusic(rate int) func(i, ch int) float64 {
	music := musicLike(rate, 5)
	hiss := musicLike(rate, 9)
	return func(i, ch int) float64 {
		t := float64(i) / float64(rate)
		if t >= 1.5 {
			return music(i, ch)
		}
		word := math.Mod(t, 0.5)
		switch {
		case word < 0.2:
			// A voiced sound: harmonics of a pitch that glides, louder in
			// the middle.
			f0 := 110 + 40*math.Sin(2*math.Pi*1.3*t) + 15*float64(ch)
			var v float64
			for h := 1.0; h*f0 < 3400; h++ {
				v += math.Sin(2*math.Pi*h*f0*t) / (h + 2*math.Abs(h*f0-700)/700)
			}
			return 0.25 * v * math.Sin(math.Pi*word/0.2)
		case word < 0.26:
			return 20 * (hiss(i, ch) - hiss(i-1, ch)) // an unvoiced one
		}
		return 0 // a pause
	}
}

// opusFixture has ffmpeg's libopus encode the test sound and returns the
// file, an Ogg file.
func opusFixture(t testing.TB, dir, name string, rate, channels int, layout string, seconds float64, args ...string) string {
	t.Helper()
	oracle.Require(t)
	pcm := render(int(seconds*float64(rate)), channels, speechAndMusic(rate))
	raw := make([]byte, 0, 2*len(pcm))
	for _, v := range pcm {
		raw = binary.LittleEndian.AppendUint16(raw, uint16(v))
	}
	in := filepath.Join(dir, name+".s16")
	if err := os.WriteFile(in, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(dir, name+".opus")
	cmd := []string{"-f", "s16le", "-ar", strconv.Itoa(rate)}
	if layout != "" {
		cmd = append(cmd, "-ch_layout", layout)
	} else {
		cmd = append(cmd, "-ac", strconv.Itoa(channels))
	}
	cmd = append(append(cmd, "-i", in, "-c:a", "libopus"), args...)
	if err := oracle.TryFFmpeg(append(cmd, out)...); err != nil {
		oracle.Missing(t, "ffmpeg cannot make %s: %v", name, err)
	}
	return out
}

// decodeOpusFile decodes the Opus stream of an Ogg file: its sound, without
// the samples the header says to drop and cut to the length the file
// states, the channels in turn. empty is how many of its packets hold no
// more than their first byte: frames the encoder did not send.
func decodeOpusFile(t testing.TB, path string) (pcm []float32, f *ogg.File, empty int) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	st, _ := file.Stat()
	if f, err = ogg.Open(context.Background(), file, st.Size()); err != nil {
		t.Fatal(err)
	}
	dec, err := NewOpusDecoder(f.Head)
	if err != nil {
		t.Fatal(err)
	}
	rd := f.NewReader(file)
	for {
		data, _, err := rd.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		fr, err := dec.Decode(data)
		if err != nil {
			t.Fatal(err)
		}
		pcm = append(pcm, fr.Samples...)
		if len(data) == 1 {
			empty++
		}
	}
	c := f.Header.Channels
	if len(pcm) < (f.Header.PreSkip+int(f.Samples))*c {
		t.Fatalf("%s: decoded %d samples a channel, the file states %d after %d to drop", path, len(pcm)/c, f.Samples, f.Header.PreSkip)
	}
	return pcm[f.Header.PreSkip*c : (f.Header.PreSkip+int(f.Samples))*c], f, empty
}

// libopusDecode is the decode of a file by the reference decoder, which
// ffmpeg has as "libopus": the samples of every channel in turn, at 48 kHz.
// (ffmpeg's own Opus decoder, the one it uses unless told, is another
// implementation, and is not what this one is held to.)
func libopusDecode(t testing.TB, path string) []float32 {
	t.Helper()
	if out, _, err := oracle.Run("ffmpeg", "-hide_banner", "-decoders"); err != nil || !bytes.Contains(out, []byte(" libopus ")) {
		oracle.Missing(t, "ffmpeg has no libopus decoder")
	}
	// It is asked for its samples as it computes them: for 16 bits, which
	// ffmpeg takes from it otherwise, it rounds them, and bends the peaks
	// that pass full scale.
	raw := oracle.FFmpegOutput(t, "-c:a", "libopus", "-request_sample_fmt", "flt", "-i", path, "-f", "f32le", "-")
	out := make([]float32, len(raw)/4)
	for i := range out {
		out[i] = math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:]))
	}
	return out
}

// TestOpusAgainstFFmpeg decodes streams from the reference encoder in every
// mode, at every bandwidth and frame length, of one to eight channels, and
// holds each to the reference decoder's samples. The streams named dtx leave
// the frames of a pause out (a packet of one byte stands for each), which
// the decoder fills by its concealment.
//
// Measured against libopus 1.6.1 (2026-12-15, arm64): no difference at all
// in the streams of the speech layer alone, and up to 5e-7 of full scale in
// the others, which is the rounding of float32 arithmetic done in another
// order.
func TestOpusAgainstFFmpeg(t *testing.T) {
	dir := t.TempDir()
	for _, c := range []struct {
		name     string
		rate     int
		channels int
		layout   string
		args     []string
	}{
		{"celt_stereo", 48000, 2, "", []string{"-application", "audio", "-b:a", "128k"}},
		{"celt_mono", 48000, 1, "", []string{"-application", "audio", "-b:a", "48k"}},
		{"celt_2.5ms", 48000, 2, "", []string{"-application", "lowdelay", "-frame_duration", "2.5", "-b:a", "128k"}},
		{"celt_5ms", 48000, 2, "", []string{"-application", "lowdelay", "-frame_duration", "5", "-b:a", "96k"}},
		{"celt_10ms", 48000, 1, "", []string{"-application", "lowdelay", "-frame_duration", "10", "-b:a", "64k"}},
		{"celt_low_rate", 48000, 2, "", []string{"-application", "lowdelay", "-b:a", "24k"}},
		{"celt_constant_rate", 48000, 2, "", []string{"-application", "audio", "-b:a", "64k", "-vbr", "off"}},
		{"silk_8k", 8000, 1, "", []string{"-application", "voip", "-b:a", "10k"}},
		{"silk_12k", 12000, 1, "", []string{"-application", "voip", "-b:a", "14k"}},
		{"silk_16k", 16000, 1, "", []string{"-application", "voip", "-b:a", "20k"}},
		{"silk_stereo", 16000, 2, "", []string{"-application", "voip", "-b:a", "32k"}},
		{"silk_10ms", 16000, 1, "", []string{"-application", "voip", "-b:a", "24k", "-frame_duration", "10"}},
		{"silk_40ms", 16000, 2, "", []string{"-application", "voip", "-b:a", "28k", "-frame_duration", "40"}},
		{"silk_60ms", 8000, 1, "", []string{"-application", "voip", "-b:a", "8k", "-frame_duration", "60"}},
		{"silk_fec", 16000, 1, "", []string{"-application", "voip", "-b:a", "24k", "-fec", "1", "-packet_loss", "25"}},
		{"silk_dtx", 16000, 1, "", []string{"-application", "voip", "-b:a", "20k", "-dtx", "1"}},
		{"silk_dtx_stereo", 16000, 2, "", []string{"-application", "voip", "-b:a", "32k", "-dtx", "1"}},
		{"hybrid_dtx", 48000, 1, "", []string{"-application", "voip", "-b:a", "32k", "-dtx", "1"}},
		{"celt_dtx", 48000, 2, "", []string{"-application", "audio", "-b:a", "96k", "-dtx", "1"}},
		{"hybrid_24k", 24000, 1, "", []string{"-application", "voip", "-b:a", "24k"}},
		{"hybrid_48k_stereo", 48000, 2, "", []string{"-application", "voip", "-b:a", "48k"}},
		{"hybrid_10ms", 48000, 1, "", []string{"-application", "voip", "-b:a", "32k", "-frame_duration", "10"}},
		{"mixed_modes", 48000, 1, "", []string{"-application", "audio", "-b:a", "20k"}},
		{"mixed_modes_stereo", 48000, 2, "", []string{"-application", "audio", "-b:a", "32k"}},
		{"3.0", 48000, 3, "3.0", []string{"-mapping_family", "1", "-b:a", "128k"}},
		{"quad", 48000, 4, "quad", []string{"-mapping_family", "1", "-b:a", "160k"}},
		{"5.0", 48000, 5, "5.0", []string{"-mapping_family", "1", "-b:a", "192k"}},
		{"5.1", 48000, 6, "5.1", []string{"-mapping_family", "1", "-b:a", "256k"}},
		{"6.1", 48000, 7, "6.1", []string{"-mapping_family", "1", "-b:a", "256k"}},
		{"7.1", 48000, 8, "7.1", []string{"-mapping_family", "1", "-b:a", "320k"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			path := opusFixture(t, dir, c.name, c.rate, c.channels, c.layout, 3, c.args...)
			want := libopusDecode(t, path)
			got, f, empty := decodeOpusFile(t, path)
			if dtx := strings.Contains(c.name, "dtx"); dtx && empty == 0 {
				t.Error("no frame of the stream was left out by the encoder: the concealment is not tried")
			}
			if f.Header.Channels != c.channels {
				t.Fatalf("the file has %d channels, want %d", f.Header.Channels, c.channels)
			}
			if len(got) != len(want) {
				t.Fatalf("decoded %d samples a channel, the reference %d", len(got)/c.channels, len(want)/c.channels)
			}
			var worst float64
			at := 0
			for i := range got {
				if d := math.Abs(float64(got[i] - want[i])); d > worst {
					worst, at = d, i
				}
			}
			t.Logf("%d samples a channel; largest difference from the reference %.2g (sample %d)", len(got)/c.channels, worst, at/c.channels)
			tol := 1e-5
			if c.name == "celt_dtx" {
				// What a decoder does with a frame that is missing is not
				// laid down, and the reference changed it for the music
				// layer in release 1.5: the frames after a gap, which are
				// predicted from what the concealment left, then differ for
				// some 40 ms (0.004 of full scale against 1.6.1).
				tol = 1e-2
			}
			if worst > tol {
				t.Errorf("differs from the reference decoder by up to %.3g of full scale", worst)
			}
		})
	}
}
