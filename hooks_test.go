package govideo

import (
	"github.com/gomcpgo/govideo/codec"
	"github.com/gomcpgo/govideo/codec/oscodec"
)

// HookH264 installs the encoder test hooks (see tuneH264) and returns a
// function that removes them. Tests using it must not run in parallel.
func HookH264(tune func(*oscodec.EncodeConfig), tap func(*codec.VideoFrame)) (restore func()) {
	tuneH264, tapH264 = tune, tap
	return func() { tuneH264, tapH264 = nil, nil }
}

// RetryOnVM is retryOnVM, for the tests outside the package.
var RetryOnVM = retryOnVM

// HookSoftwareDecoding makes the clips opened from now on decode on the
// processor alone (see softwareDecoding) and returns a function that puts
// that back. Tests using it must not run in parallel.
func HookSoftwareDecoding() (restore func()) {
	softwareDecoding = true
	return func() { softwareDecoding = false }
}
