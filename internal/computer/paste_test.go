package computer

import (
	"context"
	"image/color"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateActionPasteAndImagePath(t *testing.T) {
	obs := strings.Repeat("a", 32)
	validCases := []Action{
		{Action: "type", ObservationID: obs, WindowID: "w1", Text: "你好微信", Paste: true},
		{Action: "type", ObservationID: obs, WindowID: "w1", ImagePath: "diagram.png", Key: "Enter"},
		{Action: "type", ObservationID: obs, WindowID: "w1", ImagePath: "sub/photo.jpg", Paste: true},
	}
	for _, a := range validCases {
		if err := ValidateAction(a); err != nil {
			t.Fatalf("expected valid paste action %+v, got %v", a, err)
		}
	}

	invalidCases := []struct {
		name string
		act  Action
		want string
	}{
		{"paste on click", Action{Action: "click", ObservationID: obs, WindowID: "w1", Paste: true}, "paste_only_supported_on_type"},
		{"imagePath on click", Action{Action: "click", ObservationID: obs, WindowID: "w1", ImagePath: "a.png"}, "image_path_only_supported_on_type"},
		{"both text and image", Action{Action: "type", ObservationID: obs, WindowID: "w1", Text: "hi", ImagePath: "a.png"}, "paste_text_and_image_mutually_exclusive"},
		{"unsupported ext", Action{Action: "type", ObservationID: obs, WindowID: "w1", ImagePath: "secret.txt"}, "unsupported_image_format"},
		{"nul byte", Action{Action: "type", ObservationID: obs, WindowID: "w1", ImagePath: "a\x00.png"}, "invalid_image_path"},
		{"empty text without image", Action{Action: "type", ObservationID: obs, WindowID: "w1", Paste: true}, "text_required"},
	}
	for _, tc := range invalidCases {
		err := ValidateAction(tc.act)
		if err == nil || err.Error() != tc.want {
			t.Fatalf("%s: want %q, got %v", tc.name, tc.want, err)
		}
	}
}

func TestResolvePasteImagePathSecurity(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()

	// Real PNG inside workspace succeeds.
	validPNG := filepath.Join(ws, "assets", "reply.png")
	if err := os.MkdirAll(filepath.Dir(validPNG), 0o755); err != nil {
		t.Fatal(err)
	}
	pngHeader := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if err := os.WriteFile(validPNG, pngHeader, 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := ResolvePasteImagePath(ws, "assets/reply.png")
	if err != nil {
		t.Fatalf("valid relative workspace PNG rejected: %v", err)
	}
	wantResolved, _ := filepath.EvalSymlinks(validPNG)
	if got != wantResolved {
		t.Fatalf("resolved path = %q, want %q", got, wantResolved)
	}

	// Fake PNG (plain text renamed .png) rejected by magic header check.
	fakePNG := filepath.Join(ws, "fake.png")
	if err := os.WriteFile(fakePNG, []byte("not a real image"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePasteImagePath(ws, "fake.png"); err == nil || err.Error() != "unsupported_image_format" {
		t.Fatalf("expected unsupported_image_format for fake PNG, got %v", err)
	}

	// Outside workspace image rejected.
	outsidePNG := filepath.Join(outside, "leak.png")
	if err := os.WriteFile(outsidePNG, pngHeader, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePasteImagePath(ws, outsidePNG); err == nil || err.Error() != "image_path_outside_workspace" {
		t.Fatalf("expected image_path_outside_workspace for outside file, got %v", err)
	}

	// Symlink inside workspace escaping outside rejected.
	escapeLink := filepath.Join(ws, "escape.png")
	if err := os.Symlink(outsidePNG, escapeLink); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePasteImagePath(ws, "escape.png"); err == nil || err.Error() != "image_path_outside_workspace" {
		t.Fatalf("expected image_path_outside_workspace for symlink escape, got %v", err)
	}

	// Protected dot-directory (.git / .ssh) inside workspace rejected.
	gitPNG := filepath.Join(ws, ".git", "secret.png")
	if err := os.MkdirAll(filepath.Dir(gitPNG), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gitPNG, pngHeader, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePasteImagePath(ws, ".git/secret.png"); err == nil || err.Error() != "image_path_outside_workspace" {
		t.Fatalf("expected protected .git path rejection, got %v", err)
	}

	// .hoxi/attachments inside workspace is allowed (for generated/attached media).
	attPNG := filepath.Join(ws, ".hoxi", "attachments", "clip.png")
	if err := os.MkdirAll(filepath.Dir(attPNG), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(attPNG, pngHeader, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePasteImagePath(ws, ".hoxi/attachments/clip.png"); err != nil {
		t.Fatalf("expected .hoxi/attachments image to be allowed, got %v", err)
	}
}

type pasteTestBackend struct {
	app           App
	snapshot      Snapshot
	semanticCalls int
	received      Action
}

func (b *pasteTestBackend) Permissions(context.Context, string) (Permissions, error) {
	return Permissions{Supported: true, Accessibility: true, ScreenRecording: true, SemanticSupported: true}, nil
}

func (b *pasteTestBackend) Apps(context.Context) ([]App, error) { return []App{b.app}, nil }

func (b *pasteTestBackend) Inspect(context.Context, App, string, bool) (Snapshot, error) {
	return b.snapshot, nil
}

func (b *pasteTestBackend) Input(_ context.Context, _ App, _ Window, a Action) error {
	b.received = a
	return nil
}

func (b *pasteTestBackend) SemanticInput(context.Context, App, Window, Element, Action) error {
	b.semanticCalls++
	return nil
}

func TestPasteBypassesSemanticAndRefusesBackgroundOnly(t *testing.T) {
	ws := t.TempDir()
	imgFile := filepath.Join(ws, "send.png")
	// Write a valid PNG header + payload.
	if err := os.WriteFile(imgFile, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 13}, 0o600); err != nil {
		t.Fatal(err)
	}
	_ = makeTestJPEG(t, 20, 20, color.RGBA{R: 10, G: 20, B: 30, A: 255})

	app := App{ID: "100:1", PID: 100, Name: "WeChat", BundleID: "com.tencent.xinWeChat", Path: "/Applications/WeChat.app/Contents/MacOS/WeChat", Started: "1"}
	win := Window{ID: "w1", Title: "WeChat", Bounds: Rect{X: 0, Y: 0, Width: 800, Height: 600}}
	elem := Element{ID: 1, WindowID: "w1", Role: "AXTextArea", Name: "Input", Bounds: Rect{X: 10, Y: 500, Width: 400, Height: 60}}

	be := &pasteTestBackend{
		app: app,
		snapshot: Snapshot{
			App: app, Windows: []Window{win}, WindowID: "w1",
			Elements: []Element{elem}, ElementsComplete: true,
		},
	}
	svc := NewWithBackend(be)
	scope := Scope{SessionID: "ses_paste", Directory: ws}
	if _, err := svc.Authorize(context.Background(), scope, app.ID); err != nil {
		t.Fatal(err)
	}

	// Background-only mode must refuse paste without touching clipboard or semantic channel.
	if err := svc.SetExecutionMode(scope, ExecutionModeBackground); err != nil {
		t.Fatal(err)
	}
	snap, err := svc.Observe(context.Background(), scope, "w1", false)
	if err != nil {
		t.Fatal(err)
	}
	err = svc.Execute(context.Background(), scope, Action{
		Action: "type", ObservationID: snap.ObservationID, WindowID: "w1",
		ElementID: 1, Text: "长中文消息", Paste: true,
	})
	if err == nil || !strings.Contains(err.Error(), "background_mode_requires_foreground") {
		t.Fatalf("expected background mode refusal for paste, got %v", err)
	}
	if be.semanticCalls != 0 {
		t.Fatalf("paste must not invoke semantic backend, got %d calls", be.semanticCalls)
	}

	// Switch back to Auto -> paste image dispatches to foreground with resolved absolute path.
	if err := svc.SetExecutionMode(scope, ExecutionModeAuto); err != nil {
		t.Fatal(err)
	}
	snap2, err := svc.Observe(context.Background(), scope, "w1", false)
	if err != nil {
		t.Fatal(err)
	}
	err = svc.Execute(context.Background(), scope, Action{
		Action: "type", ObservationID: snap2.ObservationID, WindowID: "w1",
		X: 100, Y: 520, PointProvided: true, ImagePath: "send.png",
	})
	if err != nil {
		t.Fatalf("expected foreground image paste to succeed, got %v", err)
	}
	resolvedWant, _ := filepath.EvalSymlinks(imgFile)
	if !be.received.Paste || be.received.ImagePath != resolvedWant {
		t.Fatalf("dispatched action = %+v, want Paste=true ImagePath=%q", be.received, resolvedWant)
	}
}
