//go:build darwin && cgo

package computer

import (
	"context"
	"image/color"
	"path/filepath"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

func TestWindowStreamCacheLifecycle(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "stream-cache-test")
	build := subproc.CommandContext(ctx, "clang", "-fobjc-arc", "-fblocks", "-I.",
		"-framework", "Cocoa", "-framework", "ScreenCaptureKit", "-framework", "CoreImage",
		"-framework", "CoreMedia", "-framework", "CoreVideo", "-framework", "ImageIO",
		"testdata/stream_cache_darwin_test.m", "-o", bin)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile stream fixture: %v: %s", err, out)
	}
	if out, err := subproc.CommandContext(ctx, bin).CombinedOutput(); err != nil {
		t.Fatalf("cache regression: %v: %s", err, out)
	}
}

func TestSheetsPanelAllowlist(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "sheets-allowlist-test")
	build := subproc.CommandContext(ctx, "clang", "-fobjc-arc", "-I.",
		"-framework", "Cocoa", "-framework", "ApplicationServices",
		"testdata/sheets_allowlist_darwin_test.m", "-o", bin)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile sheets allowlist fixture: %v: %s", err, out)
	}
	if out, err := subproc.CommandContext(ctx, bin).CombinedOutput(); err != nil {
		t.Fatalf("sheets allowlist regression: %v: %s", err, out)
	}
}

func TestDockBadgeLookupAndSanitization(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "dock-badge-test")
	build := subproc.CommandContext(ctx, "clang", "-fobjc-arc", "-I.",
		"-framework", "Cocoa", "-framework", "ApplicationServices",
		"testdata/dock_badge_darwin_test.m", "-o", bin)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile dock badge fixture: %v: %s", err, out)
	}
	if out, err := subproc.CommandContext(ctx, bin).CombinedOutput(); err != nil {
		t.Fatalf("dock badge regression: %v: %s", err, out)
	}
}

func TestAtomicPasteboardRoundTrip(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	bin := filepath.Join(t.TempDir(), "paste-darwin-test")
	build := subproc.CommandContext(ctx, "clang", "-fobjc-arc", "-fblocks", "-I.",
		"-framework", "Cocoa", "-framework", "ApplicationServices", "-framework", "ImageIO",
		"testdata/paste_darwin_test.m", "-o", bin)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("compile paste fixture: %v: %s", err, out)
	}
	if out, err := subproc.CommandContext(ctx, bin).CombinedOutput(); err != nil {
		t.Fatalf("paste regression: %v: %s", err, out)
	}
}

// Probe the actual native bridge without requesting system permissions or
// reading any window contents. GUI input tests need an explicitly granted app.
func TestNativeComputerBridgeProbe(t *testing.T) {
	backend := nativeBackend{}
	permission, err := backend.Permissions(context.Background(), "")
	if err != nil || !permission.Supported || permission.Platform != "darwin" || permission.ForegroundOnly || !permission.SemanticSupported || !permission.BackgroundInput {
		t.Fatalf("native permission probe failed: %+v %v", permission, err)
	}
	idle, err := backend.UserIdleDuration(context.Background())
	if err != nil || idle < 0 {
		t.Fatalf("native user idle probe failed: idle=%v err=%v", idle, err)
	}
	t.Logf("native permissions: accessibility=%v screenRecording=%v idle=%v", permission.Accessibility, permission.ScreenRecording, idle)
	apps, err := backend.Apps(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, app := range apps {
		if app.PID < 1 || app.ID == "" || app.Started == "" || app.Path == "" {
			t.Fatal("native app identity is incomplete")
		}
		if app.Badge != "" {
			t.Logf("detected Dock badge: %s (%s) badge=%q", app.Name, app.BundleID, app.Badge)
		}
	}
}

func TestNativeDarwinVisionOCRBridge(t *testing.T) {
	backend := nativeBackend{}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	// Verify Vision.framework OCR runs cleanly over an encoded JPEG without
	// crashing or requiring screen recording permissions.
	rawJPEG := makeTestJPEG(t, 320, 120, color.RGBA{R: 255, G: 255, B: 255, A: 255})
	boxes, err := backend.RecognizeWindowText(ctx, App{}, Window{ID: "1", Bounds: Rect{Width: 320, Height: 120}}, rawJPEG)
	if err != nil {
		t.Fatalf("Vision OCR bridge failed: %v", err)
	}
	if len(boxes) != 0 {
		t.Fatalf("expected 0 OCR boxes on blank white image, got %+v", boxes)
	}
}
