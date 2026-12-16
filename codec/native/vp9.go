package native

import (
	"errors"
	"time"

	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/internal/vp9"
)

// ErrVP9Profile reports a VP9 stream of a profile other than 0: more than 8
// bits a sample, or chroma that is not at half the size both ways.
var ErrVP9Profile = errors.New("native: VP9 profile not supported (profile 0 only: 8 bits, 4:2:0)")

// VP9Decoder decodes VP9 video of profile 0. A packet is one frame, or
// several with an index (a frame that is not shown travels with the shown
// frame after it); it gives one picture at most, the last its frames show.
// The frames of a stream that starts between key frames give none, up to
// the first frame that needs nothing before it. Pictures are of the size
// their frame states, which may change in the course of a stream. A frame
// is decoded on all the processors, as far as its tiles allow.
type VP9Decoder struct {
	dec    *vp9.Decoder
	matrix int
	out    [1]codec.TimedPicture
}

// NewVP9Decoder returns a decoder for one stream. matrix is the H.273 code
// of the colour matrix of the stream, or 0.
func NewVP9Decoder(matrix int) *VP9Decoder {
	return &VP9Decoder{dec: vp9.NewDecoder(), matrix: matrix}
}

// Decode decodes one packet.
func (d *VP9Decoder) Decode(packet []byte, pts time.Duration) ([]codec.TimedPicture, error) {
	var shown *vp9.Frame
	for _, data := range vp9.Frames(packet) {
		f, err := d.dec.Decode(data)
		var profile *vp9.ErrProfile
		switch {
		case errors.Is(err, vp9.ErrNoKeyFrame):
			continue
		case errors.As(err, &profile):
			err = ErrVP9Profile
		}
		if err != nil {
			if shown != nil {
				shown.Release()
			}
			return nil, err
		}
		if f != nil {
			if shown != nil {
				shown.Release()
			}
			shown = f
		}
	}
	if shown == nil {
		return nil, nil
	}
	d.out[0] = codec.TimedPicture{Picture: vp9Picture{shown, d.matrix}, PTS: pts}
	return d.out[:], nil
}

// Flush returns nothing: the decoder holds no picture back.
func (d *VP9Decoder) Flush() ([]codec.TimedPicture, error) { return nil, nil }

// Close ends the decoder.
func (d *VP9Decoder) Close() error { return nil }

type vp9Picture struct {
	f      *vp9.Frame
	matrix int
}

func (p vp9Picture) Frame(into *codec.VideoFrame) (*codec.VideoFrame, error) {
	out := into.Reuse(p.f.Width, p.f.Height)
	out.Matrix, out.FullRange = p.matrix, p.f.FullRange
	cw, ch := out.ChromaSize()
	for i, dst := range [][]byte{out.Y, out.Cb, out.Cr} {
		w, h := out.Width, out.Height
		if i > 0 {
			w, h = cw, ch
		}
		pix, stride := p.f.Plane(i)
		for y := 0; y < h; y++ {
			copy(dst[y*w:][:w], pix[y*stride:])
		}
	}
	return out, nil
}

func (p vp9Picture) Release() { p.f.Release() }
