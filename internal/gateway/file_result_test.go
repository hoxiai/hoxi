package gateway

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFileResultPreview(t *testing.T) {
	root := t.TempDir()
	g := New(0, "test", root, nil, nil)
	defer g.CloseBrowser()
	const svg = `<svg xmlns="http://www.w3.org/2000/svg"/>`
	writeTestFile(t, filepath.Join(root, "brand/logo.svg"), svg)
	writeTestFile(t, filepath.Join(root, "brand/README.md"), "notes")
	writeTestFile(t, filepath.Join(root, ".hoxi/models.json"), "private")
	large := writeTestFile(t, filepath.Join(root, "large.png"), "")
	if err := os.Truncate(large, (4<<20)+1); err != nil {
		t.Fatal(err)
	}
	confirmations := 0
	g.SetFileAccessConfirmation(func(context.Context, FileAccessConfirmation) (bool, error) {
		confirmations++
		return false, nil
	})
	get := func(file, mode string, want int) *httptest.ResponseRecorder {
		t.Helper()
		q := url.Values{"directory": {root}, "sessionID": {"ses_results"}, "path": {file}, "preview": {mode}}
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, localRequest(http.MethodGet, "/api/hoxi/file/content?"+q.Encode(), nil))
		if rec.Code != want {
			t.Fatalf("%s %s: status %d, want %d", mode, file, rec.Code, want)
		}
		return rec
	}
	for _, tc := range []struct {
		file    string
		size    int
		content string
	}{
		{"brand/logo.svg", len(svg), svg},
		{"brand/README.md", 5, ""},
		{"large.png", 4<<20 + 1, ""},
	} {
		var got struct {
			Size    int
			Content []byte
		}
		res := get(tc.file, "summary", http.StatusOK)
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || got.Size != tc.size || string(got.Content) != tc.content {
			t.Fatalf("unexpected summary for %s: size=%d bytes=%d err=%v", tc.file, got.Size, len(got.Content), err)
		}
	}
	get("logo.svg", "summary", http.StatusNotFound)
	get("README.md", "exact", http.StatusNotFound)
	get(filepath.Join(root, ".hoxi/worktrees/retired/brand/logo.svg"), "exact", http.StatusNotFound)
	get("README.md", "", http.StatusOK) // existing fuzzy links still work
	if !strings.Contains(get("brand/README.md", "exact", http.StatusOK).Body.String(), "notes") {
		t.Fatal("exact preview should return the document")
	}
	get(".hoxi/models.json", "summary", http.StatusForbidden)
	get("../logo.svg", "summary", http.StatusForbidden)
	get(filepath.Join(root, "brand/logo.svg"), "summary", http.StatusForbidden)
	q := url.Values{"directory": {root}, "sessionID": {"ses_results"}, "path": {"brand/logo.svg"}, "preview": {"summary"}}
	rec := httptest.NewRecorder()
	g.serveTunnelRequest(rec, localRequest(http.MethodGet, "/api/hoxi/file/content?"+q.Encode(), nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("passive summary over tunnel = %d, want 403", rec.Code)
	}
	external := writeTestFile(t, filepath.Join(t.TempDir(), "outside.svg"), svg)
	if err := os.Symlink(external, filepath.Join(root, "link.svg")); err == nil {
		get("link.svg", "summary", http.StatusForbidden)
	}
	if confirmations != 0 {
		t.Fatal("passive summaries must not raise an access prompt")
	}
	get(".hoxi/models.json", "exact", http.StatusForbidden)
	if confirmations != 1 {
		t.Fatal("explicit file reads must retain their confirmation gate")
	}
}
