package native

import (
	"errors"
	"fmt"

	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/internal/codechdr"
	"github.com/gomcpgo/govideo/internal/opus"
)

// OpusRate is the sample rate of everything an OpusDecoder gives: Opus is
// decoded at 48 kHz whatever was encoded.
const OpusRate = 48000

// ErrOpusLayout reports an Opus stream whose channels are not mono, stereo
// or one of the surround layouts (channel mapping families 0 and 1 of
// RFC 7845): ambisonics, and channels with no stated meaning.
var ErrOpusLayout = errors.New("native: Opus channel mapping family not supported")

// opusOrder gives, for each count of channels, which channel of the Vorbis
// order (RFC 7845 §5.1.1.2) each channel of the WAVE order is.
var opusOrder = [8][8]byte{
	{0},
	{0, 1},
	{0, 2, 1},                // L C R
	{0, 1, 2, 3},             // FL FR RL RR
	{0, 2, 1, 3, 4},          // FL FC FR RL RR
	{0, 2, 1, 5, 3, 4},       // FL FC FR RL RR LFE
	{0, 2, 1, 6, 5, 3, 4},    // FL FC FR SL SR RC LFE
	{0, 2, 1, 7, 5, 6, 3, 4}, // FL FC FR SL SR RL RR LFE
}

// OpusDecoder decodes Opus (RFC 6716): speech and music, of one to eight
// channels, in packets of 2.5 to 120 ms. The sound is at 48 kHz, and of
// several channels in the order of a WAVE file. The decoder is the one in
// internal/opus, adapted from the reference decoder; see NOTICE.
type OpusDecoder struct {
	dec      *opus.Decoder
	channels int
}

// NewOpusDecoder returns a decoder for the stream that head describes: its
// identification header, as "OpusHead" (an Ogg stream's first packet, a
// Matroska CodecPrivate) or as the payload of an MP4 dOps box. The output
// gain the header states is applied. The samples the header says to drop
// from the start (the pre-skip) are not dropped here: a container places
// them before the stream's start.
func NewOpusDecoder(head []byte) (*OpusDecoder, error) {
	h, err := codechdr.ParseOpusHeader(head)
	if err != nil {
		return nil, fmt.Errorf("native: Opus header: %w", err)
	}
	if h.Family > 1 || h.Channels > 8 {
		return nil, fmt.Errorf("%w (family %d, %d channels)", ErrOpusLayout, h.Family, h.Channels)
	}
	mapping := h.Mapping
	if h.Family == 1 {
		// The stream has its channels in the Vorbis order (L C R ...); they
		// are given out in the order of a WAVE file (L R C LFE ...), which
		// is what the rest of the module takes several channels to be in.
		mapping = make([]byte, h.Channels)
		for i, from := range opusOrder[h.Channels-1][:h.Channels] {
			mapping[i] = h.Mapping[from]
		}
	}
	dec, err := opus.NewDecoder(h.Channels, h.Streams, h.Coupled, mapping, h.GainQ8)
	if err != nil {
		return nil, fmt.Errorf("native: Opus header: %w", err)
	}
	return &OpusDecoder{dec: dec, channels: h.Channels}, nil
}

// Decode decodes a packet. A packet gives as many samples as its first
// bytes state, as silence if the rest of it is not valid; the error is a
// packet whose start is not one.
func (d *OpusDecoder) Decode(packet []byte) (*codec.AudioFrame, error) {
	n, ok := codechdr.OpusPacketSamples(packet)
	if !ok {
		return nil, opus.ErrInvalidPacket
	}
	out := &codec.AudioFrame{SampleRate: OpusRate, Channels: d.channels, Samples: make([]float32, n*d.channels)}
	if pcm, err := d.dec.Decode(packet); err == nil && len(pcm) == len(out.Samples) {
		copy(out.Samples, pcm)
	}
	return out, nil
}
