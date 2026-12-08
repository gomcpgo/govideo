//go:build !darwin

package govideo

// virtualMachine reports false: only the macOS system decoder is retried on
// a virtual machine (see retryOnVM).
func virtualMachine() bool { return false }
