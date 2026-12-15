package opus

import (
	"errors"

	"github.com/gomcpgo/govideo/internal/codechdr"
)

// ErrInvalidPacket is the error for bytes that are not an Opus packet.
var ErrInvalidPacket = errors.New("opus: invalid packet")

// maxFrames is the most frames a packet can hold: 120 ms of the shortest.
const maxFrames = 48

// parseSize reads a frame length of one or two bytes; n is 0 when the data
// ends inside it.
func parseSize(data []byte) (size, n int) {
	switch {
	case len(data) < 1:
		return -1, 0
	case data[0] < 252:
		return int(data[0]), 1
	case len(data) < 2:
		return -1, 0
	}
	return 4*int(data[1]) + int(data[0]), 2
}

// parsePacket splits a packet into its frames (RFC 6716 §3.2). A packet in
// the self-delimiting form (appendix B), which a stream of several streams
// uses for all but the last, states the length of its last frame too, and
// used says where the packet ends in data.
func parsePacket(data []byte, selfDelimited bool, frames *[maxFrames][]byte) (toc byte, count, used int, err error) {
	if len(data) == 0 {
		return 0, 0, 0, ErrInvalidPacket
	}
	var size [maxFrames]int
	frameSize := codechdr.OpusFrameSamples(data[0])
	toc = data[0]
	pos, n := 1, len(data)-1 // n: the bytes left for frames and lengths
	lastSize, pad, cbr := n, 0, false
	switch toc & 3 {
	case 0:
		count = 1
	case 1:
		count, cbr = 2, true
		if !selfDelimited {
			if n&1 != 0 {
				return 0, 0, 0, ErrInvalidPacket
			}
			lastSize = n / 2
			size[0] = lastSize
		}
	case 2:
		count = 2
		sz, b := parseSize(data[pos:])
		n -= b
		if sz < 0 || sz > n {
			return 0, 0, 0, ErrInvalidPacket
		}
		size[0] = sz
		pos += b
		lastSize = n - sz
	default:
		if n < 1 {
			return 0, 0, 0, ErrInvalidPacket
		}
		ch := data[pos]
		pos++
		n--
		count = int(ch & 0x3f)
		if count <= 0 || frameSize*count > 5760 {
			return 0, 0, 0, ErrInvalidPacket
		}
		if ch&0x40 != 0 { // padding
			for {
				if n <= 0 {
					return 0, 0, 0, ErrInvalidPacket
				}
				p := int(data[pos])
				pos++
				n--
				tmp := p
				if p == 255 {
					tmp = 254
				}
				n -= tmp
				pad += tmp
				if p != 255 {
					break
				}
			}
		}
		if n < 0 {
			return 0, 0, 0, ErrInvalidPacket
		}
		cbr = ch&0x80 == 0
		if !cbr {
			lastSize = n
			for i := 0; i < count-1; i++ {
				sz, b := parseSize(data[pos : pos+max(min(n, 2), 0)])
				n -= b
				if sz < 0 || sz > n {
					return 0, 0, 0, ErrInvalidPacket
				}
				size[i] = sz
				pos += b
				lastSize -= b + sz
			}
			if lastSize < 0 {
				return 0, 0, 0, ErrInvalidPacket
			}
		} else if !selfDelimited {
			lastSize = n / count
			if lastSize*count != n {
				return 0, 0, 0, ErrInvalidPacket
			}
			for i := 0; i < count-1; i++ {
				size[i] = lastSize
			}
		}
	}
	if selfDelimited {
		sz, b := parseSize(data[pos : pos+max(min(n, 2), 0)])
		n -= b
		if sz < 0 || sz > n {
			return 0, 0, 0, ErrInvalidPacket
		}
		size[count-1] = sz
		pos += b
		if cbr {
			if sz*count > n {
				return 0, 0, 0, ErrInvalidPacket
			}
			for i := 0; i < count-1; i++ {
				size[i] = sz
			}
		} else if b+sz > lastSize {
			return 0, 0, 0, ErrInvalidPacket
		}
	} else {
		if lastSize > 1275 {
			return 0, 0, 0, ErrInvalidPacket
		}
		size[count-1] = lastSize
	}
	for i := 0; i < count; i++ {
		if size[i] < 0 || pos+size[i] > len(data) {
			return 0, 0, 0, ErrInvalidPacket
		}
		frames[i] = data[pos : pos+size[i]]
		pos += size[i]
	}
	return toc, count, pos + pad, nil
}
