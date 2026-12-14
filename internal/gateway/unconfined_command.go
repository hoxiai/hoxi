package gateway

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// SetUnconfinedCommandConfirmation connects a native dialog, not a network
// endpoint. It is deliberately independent of session and remembered grants.
func (g *Gateway) SetUnconfinedCommandConfirmation(fn func(context.Context, string) (bool, error)) {
	g.originMu.Lock()
	g.confirmUnconfined = fn
	g.originMu.Unlock()
}

// ConfirmUnconfinedCommand asks once for one direct invocation when an
// extension cannot use an OS sandbox. Never use it to bypass a failed launch.
func (g *Gateway) ConfirmUnconfinedCommand(ctx context.Context, label, dir string, argv []string) bool {
	return g.confirmDirectCommand(ctx, label, dir, argv, false)
}

// SetHostNetworkConfirmation uses a distinct native warning: filesystem
// isolation stays enabled, but the backend cannot enforce destination scope.
func (g *Gateway) SetHostNetworkConfirmation(fn func(context.Context, string) (bool, error)) {
	g.originMu.Lock()
	g.confirmHostNetwork = fn
	g.originMu.Unlock()
}

func (g *Gateway) ConfirmHostNetwork(ctx context.Context, label, dir string, argv []string) bool {
	return g.confirmDirectCommand(ctx, label, dir, argv, true)
}

func (g *Gateway) confirmDirectCommand(ctx context.Context, label, dir string, argv []string, networkOnly bool) bool {
	if g == nil || ctx == nil || ctx.Err() != nil {
		return false
	}
	if src, _ := ctx.Value(remoteSourceKey{}).(string); src != "" {
		return false
	}
	if strings.TrimSpace(label) == "" || !filepath.IsAbs(dir) || len(argv) == 0 || !filepath.IsAbs(argv[0]) {
		return false
	}
	// Quote each argument separately, including control and bidi characters.
	// Never truncate away a potentially significant part of the command.
	details := fmt.Sprintf("%q\n\n%q\n%q", label, dir, argv)
	if len(details) > 2048 {
		return false
	}
	g.originMu.RLock()
	confirm := g.confirmUnconfined
	if networkOnly {
		confirm = g.confirmHostNetwork
	}
	g.originMu.RUnlock()
	if confirm == nil || !g.unconfinedConfirming.CompareAndSwap(false, true) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	result := make(chan bool, 1)
	go func() {
		// A native modal can outlive its caller. Keep the slot occupied until
		// it actually closes; a late answer cannot approve the next command.
		accepted, err := confirm(ctx, details)
		g.unconfinedConfirming.Store(false)
		result <- err == nil && accepted
	}()
	select {
	case accepted := <-result:
		return accepted && ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}
