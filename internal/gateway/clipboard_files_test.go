package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/attachment"
	"github.com/hoxiai/hoxi/internal/runner"
)

func TestHandleClipboardFilesWrite(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))

	root := t.TempDir()
	inputsDir := filepath.Join(root, "inputs")
	if err := os.MkdirAll(inputsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	videoPath := filepath.Join(inputsDir, "demo.mp4")
	if err := os.WriteFile(videoPath, []byte("fake-mp4-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".env"), []byte("SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.mp4")
	if err := os.WriteFile(outsideFile, []byte("outside"), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkEscape := filepath.Join(inputsDir, "escape.mp4")
	if err := os.Symlink(outsideFile, symlinkEscape); err != nil {
		t.Fatal(err)
	}

	rnr := runner.NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions"))
	rawPNG, _ := tinyTestPNGDataURL(t)
	meta, err := rnr.Attachments().Save(attachment.SaveRequest{
		Filename: "photo.png",
		Mime:     "image/png",
		Data:     rawPNG,
	})
	if err != nil {
		t.Fatalf("save attachment: %v", err)
	}

	g := New(0, "test", root, nil, nil)
	g.runner = rnr
	defer g.CloseBrowser()

	origWriter := writeClipboardFilesFn
	t.Cleanup(func() {
		writeClipboardFilesFn = origWriter
		rotateClipboardBatchDir("")
	})

	var capturedPaths []string
	writeClipboardFilesFn = func(_ context.Context, paths []string) error {
		capturedPaths = append([]string(nil), paths...)
		return nil
	}

	stagedURL := "/api/hoxi/file/content?path=" + url.QueryEscape("inputs/demo.mp4") + "&directory=" + url.QueryEscape(root) + "&raw=1"
	validBody, _ := json.Marshal(map[string]any{
		"files": []map[string]string{
			{"url": meta.URL, "filename": "photo.png"},
			{"url": stagedURL, "filename": "demo.mp4"},
		},
	})

	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, localRequest(http.MethodPost, "/api/hoxi/clipboard/files", bytes.NewReader(validBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("valid clipboard files write = %d %s, want 200", rec.Code, rec.Body.String())
	}
	var resp struct {
		OK        bool     `json:"ok"`
		Filenames []string `json:"filenames"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if !resp.OK || len(resp.Filenames) != 2 || resp.Filenames[0] != "photo.png" || resp.Filenames[1] != "demo.mp4" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if len(capturedPaths) != 2 {
		t.Fatalf("captured paths = %v, want 2", capturedPaths)
	}
	if filepath.Base(capturedPaths[0]) != "photo.png" {
		t.Fatalf("attachment alias basename = %q, want clean photo.png (not blob_photo.png)", filepath.Base(capturedPaths[0]))
	}
	gotAliasBytes, err := os.ReadFile(capturedPaths[0])
	if err != nil || !bytes.Equal(gotAliasBytes, rawPNG) {
		t.Fatalf("attachment alias bytes mismatch: err=%v len=%d", err, len(gotAliasBytes))
	}
	firstBatchDir := filepath.Dir(capturedPaths[0])
	evalVideo, _ := filepath.EvalSymlinks(videoPath)
	if capturedPaths[1] != evalVideo {
		t.Fatalf("staged file path = %q, want %q", capturedPaths[1], evalVideo)
	}

	// Second write rotates and cleans up the previous temp alias directory.
	rec = httptest.NewRecorder()
	g.ServeHTTP(rec, localRequest(http.MethodPost, "/api/hoxi/clipboard/files", bytes.NewReader(validBody)))
	if rec.Code != http.StatusOK {
		t.Fatalf("second clipboard files write = %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(firstBatchDir); !os.IsNotExist(err) {
		t.Fatalf("expected previous temp batch dir %q to be cleaned up, stat err = %v", firstBatchDir, err)
	}

	// Reject GET (405).
	rec = httptest.NewRecorder()
	g.ServeHTTP(rec, localRequest(http.MethodGet, "/api/hoxi/clipboard/files", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET clipboard files = %d, want 405", rec.Code)
	}

	// Reject remote request at tunnel and handler layers (403).
	rec = httptest.NewRecorder()
	g.serveRemoteRequest(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/clipboard/files", bytes.NewReader(validBody)), remoteSourceRelay)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("remote tunnel clipboard files write = %d, want 403", rec.Code)
	}

	// Reject spoofed Wails headers when desktop token is active.
	g.SetGatewayToken("strict-files-token")
	rec = httptest.NewRecorder()
	spoofed := httptest.NewRequest(http.MethodPost, "/api/hoxi/clipboard/files", bytes.NewReader(validBody))
	spoofed.Host = "wails"
	spoofed.Header.Set("Origin", "wails://wails")
	g.ServeHTTP(rec, spoofed)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("spoofed clipboard files write = %d, want 403", rec.Code)
	}
	g.SetGatewayToken("")

	// Reject bad / unsafe inputs.
	tooMany := make([]map[string]string, maxClipboardFiles+1)
	for i := range tooMany {
		tooMany[i] = map[string]string{"url": stagedURL}
	}
	tooManyBody, _ := json.Marshal(map[string]any{"files": tooMany})

	badCases := []struct {
		name string
		body string
		want int
	}{
		{"empty list", `{"files":[]}`, http.StatusBadRequest},
		{"too many files", string(tooManyBody), http.StatusBadRequest},
		{"remote url rejected", `{"files":[{"url":"https://evil.example/a.mp4"}]}`, http.StatusBadRequest},
		{"sensitive env file rejected", `{"files":[{"url":"/api/hoxi/file/content?path=.env&directory=` + url.QueryEscape(root) + `"}]}`, http.StatusForbidden},
		{"unregistered workspace rejected", `{"files":[{"url":"/api/hoxi/file/content?path=outside.mp4&directory=` + url.QueryEscape(outsideDir) + `"}]}`, http.StatusForbidden},
		{"path traversal rejected", `{"files":[{"url":"/api/hoxi/file/content?path=..%2Foutside.mp4&directory=` + url.QueryEscape(root) + `"}]}`, http.StatusForbidden},
		{"symlink escape rejected", `{"files":[{"url":"/api/hoxi/file/content?path=inputs%2Fescape.mp4&directory=` + url.QueryEscape(root) + `"}]}`, http.StatusForbidden},
		{"unknown attachment rejected", `{"files":[{"url":"/api/hoxi/attachments/att_missing_999/content"}]}`, http.StatusNotFound},
	}
	for _, tc := range badCases {
		rec = httptest.NewRecorder()
		g.ServeHTTP(rec, localRequest(http.MethodPost, "/api/hoxi/clipboard/files", strings.NewReader(tc.body)))
		if rec.Code != tc.want {
			t.Fatalf("%s: got %d %s, want %d", tc.name, rec.Code, rec.Body.String(), tc.want)
		}
	}

	// Propagates writer failure as 500.
	writeClipboardFilesFn = func(_ context.Context, _ []string) error {
		return errors.New("pasteboard failed")
	}
	rec = httptest.NewRecorder()
	g.ServeHTTP(rec, localRequest(http.MethodPost, "/api/hoxi/clipboard/files", bytes.NewReader(validBody)))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("writer failure = %d, want 500", rec.Code)
	}
}

func TestHandleClipboardImagesStagesVideosAndSkipsSecrets(t *testing.T) {
	root := t.TempDir()
	extDir := t.TempDir()
	extVideo := filepath.Join(extDir, "clip.mp4")
	if err := os.WriteFile(extVideo, []byte("external-mp4-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	existingInputs := filepath.Join(root, "inputs")
	if err := os.MkdirAll(existingInputs, 0o755); err != nil {
		t.Fatal(err)
	}
	existingVideo := filepath.Join(existingInputs, "already.mp4")
	if err := os.WriteFile(existingVideo, []byte("existing-mp4-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	secretFile := filepath.Join(extDir, ".env")
	if err := os.WriteFile(secretFile, []byte("TOP_SECRET=1"), 0o600); err != nil {
		t.Fatal(err)
	}
	secretLink := filepath.Join(extDir, "fake.png")
	if err := os.Symlink(secretFile, secretLink); err != nil {
		t.Fatal(err)
	}
	rawPNG, _ := tinyTestPNGDataURL(t)
	pngFile := filepath.Join(extDir, "shot.png")
	if err := os.WriteFile(pngFile, rawPNG, 0o644); err != nil {
		t.Fatal(err)
	}

	g := New(0, "test", root, nil, nil)
	defer g.CloseBrowser()

	origReader := readClipboardPasteboard
	t.Cleanup(func() { readClipboardPasteboard = origReader })
	readClipboardPasteboard = func(_ context.Context) ([]byte, error) {
		return json.Marshal(map[string]any{
			"files": []string{extVideo, existingVideo, secretFile, secretLink, pngFile},
		})
	}

	rec := httptest.NewRecorder()
	reqURL := "/api/hoxi/clipboard/images?filesOnly=1&directory=" + url.QueryEscape(root)
	g.ServeHTTP(rec, localRequest(http.MethodGet, reqURL, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET clipboard images = %d %s, want 200", rec.Code, rec.Body.String())
	}

	var resp struct {
		Images []clipboardImageItem  `json:"images"`
		Staged []clipboardStagedItem `json:"staged"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if len(resp.Images) != 1 || resp.Images[0].Filename != "shot.png" {
		t.Fatalf("expected only shot.png in images (secrets skipped), got %+v", resp.Images)
	}
	if len(resp.Staged) != 2 {
		t.Fatalf("expected 2 staged videos, got %+v", resp.Staged)
	}
	if resp.Staged[0].Filename != "clip.mp4" || resp.Staged[0].Path != "inputs/clip.mp4" {
		t.Fatalf("unexpected staged external video: %+v", resp.Staged[0])
	}
	if resp.Staged[1].Filename != "already.mp4" || resp.Staged[1].Path != "inputs/already.mp4" {
		t.Fatalf("expected zero-copy reuse of already.mp4, got %+v", resp.Staged[1])
	}
	if _, err := os.Stat(filepath.Join(existingInputs, "already_2.mp4")); !os.IsNotExist(err) {
		t.Fatalf("already.mp4 should not have been duplicated")
	}
}
