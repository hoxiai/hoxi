package browser

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"
)

// Only these fixed messages may reach the inspector or an agent. Do not
// report keychain paths, account names, native diagnostics or item contents.
var (
	errKeychainLocked      = errors.New("macOS browser keychain locked: ask the user to unlock it in Keychain Access or choose Temporary mode")
	errKeychainUnavailable = errors.New("macOS browser keychain unavailable: ask the user to check it in Keychain Access or choose Temporary mode")
)

type browserKeychain struct {
	testOnly bool
	probe    func() error
	mu       sync.Mutex
	pending  *keychainRead
}

type keychainRead struct {
	done chan struct{}
	err  error
}

func newBrowserKeychain() *browserKeychain {
	if runtime.GOOS != "darwin" {
		return nil
	}
	// This is a Go test-binary property, not an environment variable, request
	// flag or saved preference that could change real profiles' encryption.
	if testing.Testing() {
		return &browserKeychain{testOnly: true}
	}
	return &browserKeychain{probe: probeDefaultKeychain}
}

// Security.framework can block on securityd. Share at most one outstanding
// read per service, never hold service.mu, and don't cache a failure or an
// unlocked result. A retry after the user fixes the keychain checks again.
func (k *browserKeychain) check(ctx, lifetime context.Context) error {
	if k == nil || k.testOnly {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := lifetime.Err(); err != nil {
		return err
	}
	k.mu.Lock()
	read := k.pending
	if read == nil {
		read = &keychainRead{done: make(chan struct{})}
		k.pending = read
		go func() {
			read.err = k.probe()
			k.mu.Lock()
			k.pending = nil
			close(read.done)
			k.mu.Unlock()
		}()
	}
	k.mu.Unlock()
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-lifetime.Done():
		return lifetime.Err()
	case <-timer.C:
		return errKeychainUnavailable
	case <-read.done:
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := lifetime.Err(); err != nil {
			return err
		}
		return read.err
	}
}
