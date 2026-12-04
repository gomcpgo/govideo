//go:build goexperiment.simd && !purego

package kernels

import (
	"os"
	"runtime"
	"testing"
)

// TestVectorKernelsRun says whether the vector kernels of this build are
// the ones under test. On amd64 they run only where the processor has AVX2;
// where it has not, every kernel falls back to the scalar code and the
// tests that hold a kernel to it compare the scalar code with itself and
// pass. Set GOVIDEO_REQUIRE_VECTOR (CI's simd variant does) and that is a
// failure, so that a runner cannot stop testing them unnoticed; without it
// the test skips, which the list of skipped tests shows.
func TestVectorKernelsRun(t *testing.T) {
	if Vector() {
		return
	}
	const why = "the vector kernels do not run on this machine (" + runtime.GOARCH + "): the scalar code was tested in their place"
	if os.Getenv("GOVIDEO_REQUIRE_VECTOR") != "" {
		t.Fatal(why)
	}
	t.Skip(why)
}
