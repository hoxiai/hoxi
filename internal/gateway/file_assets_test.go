package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFileAssetsListingFilteringAndFolderBrowse(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	root := t.TempDir()
	g := New(0, "pass", root, nil, nil)

	mustWrite := func(rel, body string, mtime time.Time) {
		t.Helper()
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if !mtime.IsZero() {
			if err := os.Chtimes(full, mtime, mtime); err != nil {
				t.Fatal(err)
			}
		}
	}

	now := time.Now().Truncate(time.Second)
	mustWrite("inputs/old_clip.mp4", "video-old", now.Add(-2*time.Hour))
	mustWrite("inputs/new_clip.mov", "video-new", now.Add(-5*time.Minute))
	mustWrite("inputs/.stage-temp.tmp", "tmp", now)
	mustWrite("outputs/cut_v1.mp4", "exported", now.Add(-1*time.Minute))
	mustWrite("raw/day1/broll.mkv", "broll-bytes", now.Add(-30*time.Minute))
	mustWrite("bgm/theme.wav", "audio-bytes", now.Add(-10*time.Minute))
	mustWrite("docs/report.pdf", "%PDF-1.4", now.Add(-20*time.Minute))
	mustWrite("hoxi.json", `{"version":1}`, now)
	mustWrite(".env", "API_KEY=secret", now)
	mustWrite(".hoxi/cache.mp4", "hidden-cache", now)
	mustWrite(".git/config", "[core]", now)
	mustWrite("node_modules/pkg/demo.mp4", "ignored-pkg", now)

	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "leak.mp4")
	if err := os.WriteFile(outsideFile, []byte("secret-video"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outsideFile, filepath.Join(root, "inputs", "link.mp4"))
	_ = os.Symlink(outside, filepath.Join(root, "linked_dir"))

	// 1. Recursive query filtered to video+audio (CutArk preset) returns newest first,
	//    exact zone counts, folders, and excludes hidden/protected/symlink/non-media files.
	req := localRequest(
		http.MethodGet,
		"/api/hoxi/file/assets?directory="+url.QueryEscape(root)+"&kinds=video,audio",
		nil,
	)
	rec := httptest.NewRecorder()
	g.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp workspaceAssetsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.Counts.All != 5 || resp.Counts.Inputs != 2 || resp.Counts.Outputs != 1 || resp.Counts.Workspace != 2 {
		t.Fatalf("unexpected counts: %+v", resp.Counts)
	}
	wantOrder := []string{
		"outputs/cut_v1.mp4",
		"inputs/new_clip.mov",
		"bgm/theme.wav",
		"raw/day1/broll.mkv",
		"inputs/old_clip.mp4",
	}
	if len(resp.Assets) != len(wantOrder) {
		t.Fatalf("got %d assets (%+v), want %d", len(resp.Assets), resp.Assets, len(wantOrder))
	}
	for i, wantPath := range wantOrder {
		if resp.Assets[i].Path != wantPath {
			t.Fatalf("asset[%d].Path = %q, want %q", i, resp.Assets[i].Path, wantPath)
		}
		if resp.Assets[i].Size <= 0 || resp.Assets[i].ModTime <= 0 {
			t.Fatalf("asset[%d] missing size/modTime: %+v", i, resp.Assets[i])
		}
	}
	// Folders must include inputs/outputs/raw/bgm/docs but never .hoxi/.git/node_modules/linked_dir.
	folderNames := make(map[string]int)
	for _, f := range resp.Folders {
		folderNames[f.Name] = f.FileCount
	}
	if folderNames["inputs"] != 2 || folderNames["outputs"] != 1 || folderNames["raw"] != 1 || folderNames["bgm"] != 1 {
		t.Fatalf("unexpected folder counts: %+v", resp.Folders)
	}
	for _, forbidden := range []string{".hoxi", ".git", "node_modules", "linked_dir"} {
		if _, found := folderNames[forbidden]; found {
			t.Fatalf("forbidden directory %q leaked into folders", forbidden)
		}
	}

	// 2. Subpath + non-recursive folder browse drills into raw -> day1 cleanly.
	subReq := localRequest(
		http.MethodGet,
		"/api/hoxi/file/assets?directory="+url.QueryEscape(root)+"&subpath=raw&recursive=0&kinds=video,audio",
		nil,
	)
	subRec := httptest.NewRecorder()
	g.ServeHTTP(subRec, subReq)
	if subRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on subpath=raw, got %d: %s", subRec.Code, subRec.Body.String())
	}
	var subResp workspaceAssetsResponse
	if err := json.Unmarshal(subRec.Body.Bytes(), &subResp); err != nil {
		t.Fatalf("decode subpath response: %v", err)
	}
	if len(subResp.Folders) != 1 || subResp.Folders[0].Path != "raw/day1" || len(subResp.Assets) != 0 {
		t.Fatalf("unexpected non-recursive raw response: %+v", subResp)
	}

	// 3. Query filter `q` matches filename or relative path.
	qReq := localRequest(
		http.MethodGet,
		"/api/hoxi/file/assets?directory="+url.QueryEscape(root)+"&q=day1",
		nil,
	)
	qRec := httptest.NewRecorder()
	g.ServeHTTP(qRec, qReq)
	if qRec.Code != http.StatusOK {
		t.Fatalf("expected 200 on q=day1, got %d: %s", qRec.Code, qRec.Body.String())
	}
	var qResp workspaceAssetsResponse
	if err := json.Unmarshal(qRec.Body.Bytes(), &qResp); err != nil {
		t.Fatalf("decode q response: %v", err)
	}
	if len(qResp.Assets) != 1 || qResp.Assets[0].Path != "raw/day1/broll.mkv" {
		t.Fatalf("unexpected search results: %+v", qResp.Assets)
	}

	// 4. Non-existent subpath (e.g. fresh workspace without outputs/) returns empty 200.
	missingSub := localRequest(
		http.MethodGet,
		"/api/hoxi/file/assets?directory="+url.QueryEscape(root)+"&subpath=nonexistent",
		nil,
	)
	missingRec := httptest.NewRecorder()
	g.ServeHTTP(missingRec, missingSub)
	if missingRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for missing subpath, got %d: %s", missingRec.Code, missingRec.Body.String())
	}
}

func TestFileAssetsSecurityRejections(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	root := t.TempDir()
	unregistered := t.TempDir()
	g := New(0, "pass", root, nil, nil)
	g.SetGatewayToken("secret-token")

	if err := os.MkdirAll(filepath.Join(root, "inputs"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(unregistered, filepath.Join(root, "sym_out"))

	// 1. Remote tunnel requests are always 403.
	tunnelRec := httptest.NewRecorder()
	g.serveTunnelRequest(tunnelRec, localRequest(http.MethodGet, "/api/hoxi/file/assets?directory="+url.QueryEscape(root), nil))
	if tunnelRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 over tunnel, got %d: %s", tunnelRec.Code, tunnelRec.Body.String())
	}

	// 2. Non-GET method is 405.
	postRec := httptest.NewRecorder()
	g.ServeHTTP(postRec, localRequest(http.MethodPost, "/api/hoxi/file/assets?directory="+url.QueryEscape(root), nil))
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST, got %d", postRec.Code)
	}

	// 3. Unregistered directory is 403.
	unregRec := httptest.NewRecorder()
	g.ServeHTTP(unregRec, localRequest(http.MethodGet, "/api/hoxi/file/assets?directory="+url.QueryEscape(unregistered), nil))
	if unregRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unregistered directory, got %d: %s", unregRec.Code, unregRec.Body.String())
	}

	// 4. Invalid kinds, traversal subpath (including after missing prefix), hidden subpath, symlink subpath, invalid limit are 400.
	badQueries := []string{
		"/api/hoxi/file/assets?directory=" + url.QueryEscape(root) + "&kinds=exe",
		"/api/hoxi/file/assets?directory=" + url.QueryEscape(root) + "&subpath=../outside",
		"/api/hoxi/file/assets?directory=" + url.QueryEscape(root) + "&subpath=missing/../../etc/passwd",
		"/api/hoxi/file/assets?directory=" + url.QueryEscape(root) + "&subpath=missing/.git",
		"/api/hoxi/file/assets?directory=" + url.QueryEscape(root) + "&subpath=missing//nested",
		"/api/hoxi/file/assets?directory=" + url.QueryEscape(root) + "&subpath=.hoxi",
		"/api/hoxi/file/assets?directory=" + url.QueryEscape(root) + "&subpath=sym_out",
		"/api/hoxi/file/assets?directory=" + url.QueryEscape(root) + "&limit=9999",
		"/api/hoxi/file/assets?directory=" + url.QueryEscape(root) + "&recursive=maybe",
	}
	for _, target := range badQueries {
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, localRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusBadRequest {
			t.Errorf("GET %s = %d, want 400 (%s)", target, rec.Code, rec.Body.String())
		}
	}
}
