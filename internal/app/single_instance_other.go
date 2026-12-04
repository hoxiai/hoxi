//go:build !windows && !darwin

package app

// newInstanceProbe returns nil on platforms without a custom pre-Wails probe;
// Wails' own single-instance lock handles repeat launches there.
func newInstanceProbe(string) instanceProbe { return nil }

func markInstanceReady(string) {}
