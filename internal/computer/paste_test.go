package computer

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeRealPNG(t *testing.T, path string, w, h int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.RGBA{R: 10, G: 20, B: 30, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeFakeIHDRPNG(t *testing.T, path string, w, h uint32) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	// Minimal valid PNG header (signature + CRC-verified IHDR + IEND) with huge dimensions.
	var ihdr bytes.Buffer
	ihdr.WriteString("IHDR")
	_ = binary.Write(&ihdr, binary.BigEndian, w)
	_ = binary.Write(&ihdr, binary.BigEndian, h)
	ihdr.Write([]byte{8, 6, 0, 0, 0}) // bitDepth=8, RGBA, compression/filter/interlace=0

	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	_ = binary.Write(&buf, binary.BigEndian, uint32(13))
	buf.Write(ihdr.Bytes())
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE(ihdr.Bytes()))
	// Append valid IEND chunk so strict parsers accept the container metadata.
	_ = binary.Write(&buf, binary.BigEndian, uint32(0))
	buf.WriteString("IEND")
	_ = binary.Write(&buf, binary.BigEndian, crc32.ChecksumIEEE([]byte("IEND")))
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeFakeHeaderBMP(t *testing.T, path string, w, h int32) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 54)
	buf[0], buf[1] = 'B', 'M'
	binary.LittleEndian.PutUint32(buf[2:6], uint32(len(buf)))
	binary.LittleEndian.PutUint32(buf[10:14], 54)
	binary.LittleEndian.PutUint32(buf[14:18], 40) // BITMAPINFOHEADER
	binary.LittleEndian.PutUint32(buf[18:22], uint32(w))
	binary.LittleEndian.PutUint32(buf[22:26], uint32(h))
	binary.LittleEndian.PutUint16(buf[26:28], 1)
	binary.LittleEndian.PutUint16(buf[28:30], 24)
	if err := os.WriteFile(path, buf, 0o600); err != nil {
		t.Fatal(err)
	}
}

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
	writeRealPNG(t, validPNG, 8, 8)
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
	writeRealPNG(t, outsidePNG, 8, 8)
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
	writeRealPNG(t, gitPNG, 8, 8)
	if _, err := ResolvePasteImagePath(ws, ".git/secret.png"); err == nil || err.Error() != "image_path_outside_workspace" {
		t.Fatalf("expected protected .git path rejection, got %v", err)
	}

	// .hoxi/attachments inside workspace is allowed (for generated/attached media).
	attPNG := filepath.Join(ws, ".hoxi", "attachments", "clip.png")
	writeRealPNG(t, attPNG, 8, 8)
	if _, err := ResolvePasteImagePath(ws, ".hoxi/attachments/clip.png"); err != nil {
		t.Fatalf("expected .hoxi/attachments image to be allowed, got %v", err)
	}
}

func TestResolvePasteImagePathDimensionsAndGlobalAttachmentScope(t *testing.T) {
	hoxiHome := filepath.Join(t.TempDir(), ".hoxi")
	t.Setenv("HOXI_HOME", hoxiHome)
	wsA := t.TempDir()
	wsB := t.TempDir()

	// 1. Decompression bomb / oversized dimension protection.
	hugeSidePNG := filepath.Join(wsA, "huge-side.png")
	writeFakeIHDRPNG(t, hugeSidePNG, 20000, 100)
	if _, err := ResolvePasteImagePath(wsA, "huge-side.png"); err == nil || err.Error() != "image_dimensions_exceed_limit" {
		t.Fatalf("expected image_dimensions_exceed_limit for 20000x100 PNG, got %v", err)
	}
	hugePixelsPNG := filepath.Join(wsA, "huge-pixels.png")
	writeFakeIHDRPNG(t, hugePixelsPNG, 9000, 9000) // 81MP > 64MP
	if _, err := ResolvePasteImagePath(wsA, "huge-pixels.png"); err == nil || err.Error() != "image_dimensions_exceed_limit" {
		t.Fatalf("expected image_dimensions_exceed_limit for 9000x9000 PNG, got %v", err)
	}
	hugeBMP := filepath.Join(wsA, "huge.bmp")
	writeFakeHeaderBMP(t, hugeBMP, 20000, 10)
	if _, err := ResolvePasteImagePath(wsA, "huge.bmp"); err == nil || err.Error() != "image_dimensions_exceed_limit" {
		t.Fatalf("expected image_dimensions_exceed_limit for 20000x10 BMP, got %v", err)
	}
	corruptPNG := filepath.Join(wsA, "corrupt.png")
	if err := os.WriteFile(corruptPNG, append([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}, bytes.Repeat([]byte{0xff}, 32)...), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ResolvePasteImagePath(wsA, "corrupt.png"); err == nil || err.Error() != "unsupported_image_format" {
		t.Fatalf("expected unsupported_image_format for corrupt PNG, got %v", err)
	}

	// 2. Global ~/.hoxi/attachments ownership enforcement (no cross-session leaks).
	attRoot := filepath.Join(hoxiHome, "attachments")
	writeAtt := func(id, filename, sessionID, dir string) string {
		t.Helper()
		attDir := filepath.Join(attRoot, id)
		blobPath := filepath.Join(attDir, "blob_"+filename)
		writeRealPNG(t, blobPath, 4, 4)
		metaBytes, _ := json.Marshal(map[string]any{
			"id":        id,
			"sessionID": sessionID,
			"directory": dir,
			"filename":  filename,
		})
		if err := os.WriteFile(filepath.Join(attDir, "meta.json"), metaBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		return blobPath
	}

	sessABlob := writeAtt("att_100_aabbcc", "photo.png", "ses_A", wsA)
	// Same session succeeds.
	if _, err := ResolvePasteImagePathForScope(Scope{SessionID: "ses_A", Directory: wsA}, sessABlob); err != nil {
		t.Fatalf("expected own session global attachment to succeed, got %v", err)
	}
	// Different session (even in the same directory) MUST be rejected.
	if _, err := ResolvePasteImagePathForScope(Scope{SessionID: "ses_B", Directory: wsA}, sessABlob); err == nil || err.Error() != "image_path_outside_workspace" {
		t.Fatalf("expected cross-session global attachment rejection, got %v", err)
	}
	// Missing sessionID MUST be rejected when attachment belongs to ses_A.
	if _, err := ResolvePasteImagePath(wsA, sessABlob); err == nil || err.Error() != "image_path_outside_workspace" {
		t.Fatalf("expected scopeless caller rejection for session-owned attachment, got %v", err)
	}

	// Directory-scoped attachment (empty sessionID) only matches its own directory.
	dirABlob := writeAtt("att_200_ddeeff", "draft.png", "", wsA)
	if _, err := ResolvePasteImagePathForScope(Scope{SessionID: "ses_A", Directory: wsA}, dirABlob); err != nil {
		t.Fatalf("expected directory-scoped global attachment in matching workspace to succeed, got %v", err)
	}
	if _, err := ResolvePasteImagePathForScope(Scope{SessionID: "ses_B", Directory: wsB}, dirABlob); err == nil || err.Error() != "image_path_outside_workspace" {
		t.Fatalf("expected directory-scoped global attachment in other workspace to fail, got %v", err)
	}

	// Unowned / stray file inside global attachments dir MUST be rejected.
	stray := filepath.Join(attRoot, "stray.png")
	writeRealPNG(t, stray, 4, 4)
	if _, err := ResolvePasteImagePathForScope(Scope{SessionID: "ses_A", Directory: wsA}, stray); err == nil || err.Error() != "image_path_outside_workspace" {
		t.Fatalf("expected stray global attachment rejection, got %v", err)
	}
	// Attachment with neither sessionID nor directory MUST be rejected.
	unowned := writeAtt("att_300_112233", "anon.png", "", "")
	if _, err := ResolvePasteImagePathForScope(Scope{SessionID: "ses_A", Directory: wsA}, unowned); err == nil || err.Error() != "image_path_outside_workspace" {
		t.Fatalf("expected unowned global attachment rejection, got %v", err)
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
	writeRealPNG(t, imgFile, 8, 8)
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
