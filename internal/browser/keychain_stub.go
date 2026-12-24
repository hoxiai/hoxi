//go:build !darwin || !cgo

package browser

// No Security.framework on these builds. Preserve the browser's native
// credential store; never substitute a mock store for a real profile.
func probeDefaultKeychain() error { return nil }
