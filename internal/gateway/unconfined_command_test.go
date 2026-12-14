package gateway

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestUnconfinedCommandNativeOnce(t *testing.T) {
	g := &Gateway{}
	dir := t.TempDir()
	argv := []string{filepath.Join(dir, "tool"), "a b", "c\nd"}
	ask := func(ctx context.Context) bool { return g.ConfirmUnconfinedCommand(ctx, "demo", dir, argv) }
	if ask(t.Context()) {
		t.Fatal("headless confirmation accepted")
	}
	count := 0
	g.SetUnconfinedCommandConfirmation(func(_ context.Context, details string) (bool, error) {
		count++
		if !strings.Contains(details, `"a b" "c\nd"`) {
			t.Errorf("ambiguous argv: %s", details)
		}
		if count == 2 {
			return true, errors.New("dialog failed")
		}
		return count == 1, nil
	})
	if !ask(t.Context()) || ask(t.Context()) || ask(t.Context()) || count != 3 {
		t.Fatal("confirmation must be explicit, successful and single-use")
	}
	if g.ConfirmUnconfinedCommand(t.Context(), "demo", dir, []string{"relative"}) ||
		g.ConfirmUnconfinedCommand(t.Context(), "demo", dir, []string{argv[0], strings.Repeat("x", 3000)}) || count != 3 {
		t.Fatal("incomplete command sent to dialog")
	}
}

func TestUnconfinedCommandCancellationDiscardsLateAnswer(t *testing.T) {
	g := &Gateway{}
	dir := t.TempDir()
	started, release := make(chan struct{}), make(chan struct{})
	g.SetUnconfinedCommandConfirmation(func(context.Context, string) (bool, error) {
		close(started)
		<-release
		return true, nil
	})
	defer close(release)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	result := make(chan bool, 1)
	go func() { result <- g.ConfirmUnconfinedCommand(ctx, "demo", dir, []string{dir}) }()
	<-started
	cancel()
	select {
	case ok := <-result:
		g.SetHostNetworkConfirmation(func(context.Context, string) (bool, error) { return true, nil })
		if ok || g.ConfirmUnconfinedCommand(t.Context(), "other", dir, []string{dir}) || g.ConfirmHostNetwork(t.Context(), "other", dir, []string{dir}) {
			t.Fatal("canceled or stacked request was accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("cancellation blocked on modal dialog")
	}
}

func TestHostNetworkConfirmationIsDistinct(t *testing.T) {
	g := &Gateway{}
	dir := t.TempDir()
	argv := []string{filepath.Join(dir, "service")}
	allow := func(context.Context, string) (bool, error) { return true, nil }
	g.SetUnconfinedCommandConfirmation(allow)
	if g.ConfirmHostNetwork(t.Context(), "network", dir, argv) {
		t.Fatal("reused unconfined approval")
	}
	g.SetUnconfinedCommandConfirmation(nil)
	g.SetHostNetworkConfirmation(allow)
	if !g.ConfirmHostNetwork(t.Context(), "network", dir, argv) || g.ConfirmUnconfinedCommand(t.Context(), "run", dir, argv) {
		t.Fatal("incorrect confirmation boundary")
	}
	remoteCtx := context.WithValue(t.Context(), remoteSourceKey{}, remoteSourceTunnel)
	if g.ConfirmHostNetwork(remoteCtx, "network", dir, argv) {
		t.Fatal("remote context must never trigger native host-network modal")
	}
	var nilGW *Gateway
	if nilGW.ConfirmUnconfinedCommand(t.Context(), "run", dir, argv) {
		t.Fatal("nil gateway must fail closed")
	}
}
