package native

import (
	"errors"
	"time"

	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/internal/vp8"
)

// VP8Decoder decodes VP8 video (RFC 6386): a packet is one frame. A frame
// that is not for showing, which later frames are predicted from, gives no
// picture, and neither do the frames of a stream that starts between key
// frames, up to its first key frame. Pictures are of the size their key
// frame states, which may change in the course of a stream.
type VP8Decoder struct {
	dec    *vp8.Decoder
	matrix int
	out    [1]codec.TimedPicture
}

// NewVP8Decoder returns a decoder for one stream. matrix is the H.273 code
// of the colour matrix the container states for the stream, or 0: a VP8
// stream does not say itself.
func NewVP8Decoder(matrix int) *VP8Decoder {
	return &VP8Decoder{dec: vp8.NewDecoder(), matrix: matrix}
}

// Decode decodes one frame.
func (d *VP8Decoder) Decode(packet []byte, pts time.Duration) ([]codec.TimedPicture, error) {
	f, err := d.dec.Decode(packet)
	if errors.Is(err, vp8.ErrNoKeyFrame) {
		return nil, nil
	}
	if err != nil || f == nil {
		return nil, err
	}
	d.out[0] = codec.TimedPicture{Picture: vp8Picture{f, d.matrix}, PTS: pts}
	return d.out[:], nil
}

// Flush returns nothing: the decoder holds no picture back.
func (d *VP8Decoder) Flush() ([]codec.TimedPicture, error) { return nil, nil }

// Close ends the decoder.
func (d *VP8Decoder) Close() error { return nil }

type vp8Picture struct {
	f      *vp8.Frame
	matrix int
}

func (p vp8Picture) Frame(into *codec.VideoFrame) (*codec.VideoFrame, error) {
	out := into.Reuse(p.f.Width, p.f.Height)
	out.Matrix = p.matrix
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

func (p vp8Picture) Release() { p.f.Release() }
