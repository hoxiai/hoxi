//go:build darwin && !cgo

package app

func newInstanceProbe(string) instanceProbe { return nil }

func markInstanceReady(string) {}
