//go:build darwin

package oscodec

// aacEncoderRates are the sample rates the system's AAC encoder is tested at.
var aacEncoderRates = []int{8000, 11025, 12000, 16000, 22050, 24000, 32000, 44100, 48000}

// liveHandles is how many objects the callbacks of the frameworks can reach.
func liveHandles() int { return len(handles) }
