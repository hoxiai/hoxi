package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFileInspectDroppedSecurityAndClassification(t *testing.T) {
	fakeHome := t.TempDir()
	hoxiHome := filepath.Join(fakeHome, ".hoxi")
	if err := os.MkdirAll(hoxiHome, 0o755); err != nil {
		t.Fatalf("mkdir hoxiHome: %v", err)
	}
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("HOXI_HOME", hoxiHome)

	primary := filepath.Join(fakeHome, "code", "primary")
	secondary := filepath.Join(fakeHome, "code", "secondary")
	outside := filepath.Join(fakeHome, "Desktop", "design specs")
	sshDir := filepath.Join(fakeHome, ".ssh")

	mustMkdir := func(p string) {
		t.Helper()
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
	}
	mustWrite := func(p, content string) {
		t.Helper()
		mustMkdir(filepath.Dir(p))
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	mustWrite(filepath.Join(primary, "src", "app.ts"), "export const x = 1;")
	mustWrite(filepath.Join(primary, "src", "util.ts"), "export const y = 2;")
	mustWrite(filepath.Join(primary, ".env"), "API_KEY=secret\n")
	mustWrite(filepath.Join(primary, ".env.production"), "API_KEY=prod-secret\n")
	mustWrite(filepath.Join(primary, ".env.example"), "API_KEY=\n")
	mustWrite(filepath.Join(primary, "src", "node_modules", "pkg", "index.js"), "ignored")
	mustWrite(filepath.Join(primary, "src", ".hidden", "secret.txt"), "ignored")
	mustWrite(filepath.Join(primary, ".git", "HEAD"), "ref: refs/heads/main\n")
	mustWrite(filepath.Join(primary, ".git", "hooks", "pre-commit"), "#!/bin/sh\n")
	mustWrite(filepath.Join(primary, ".hoxi", "models.json"), "{}")
	mustWrite(filepath.Join(secondary, "pkg", "lib.go"), "package pkg")
	mustWrite(filepath.Join(outside, "brief.md"), "# spec")
	mustWrite(filepath.Join(outside, "mock.png"), "png")
	mustWrite(filepath.Join(sshDir, "id_ed25519"), "SECRET")

	// Symlink inside workspace pointing at ~/.ssh must be blocked.
	badLink := filepath.Join(primary, "link-to-ssh")
	if err := os.Symlink(sshDir, badLink); err != nil && runtime.GOOS != "windows" {
		t.Fatalf("symlink: %v", err)
	}

	g := New(0, "pass", primary, nil, nil)
	g.SetGatewayToken("tok_desktop_test")

	postInspect := func(payload map[string]any, withToken, remote bool) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		req := httptest.NewRequest(http.MethodPost, "/api/hoxi/file/inspect-dropped", bytes.NewReader(raw))
		req.Host = "127.0.0.1:5420"
		if withToken {
			req.Header.Set("X-Hoxi-Token", "tok_desktop_test")
		}
		if remote {
			req = req.WithContext(context.WithValue(req.Context(), remoteSourceKey{}, remoteSourceRelay))
		}
		rec := httptest.NewRecorder()
		g.ServeHTTP(rec, req)
		return rec
	}

	// 1a. Tunnel allow-list layer rejects remote inspect-dropped (403).
	tunnelRec := httptest.NewRecorder()
	g.serveTunnelRequest(tunnelRec, localRequest(http.MethodPost, "/api/hoxi/file/inspect-dropped", bytes.NewReader([]byte(`{"paths":["/tmp"]}`))))
	if tunnelRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 at tunnel allow-list for inspect-dropped, got %d: %s", tunnelRec.Code, tunnelRec.Body.String())
	}

	// 1b. Handler-level defense-in-depth rejects remote context even with desktop token (403).
	if rec := postInspect(map[string]any{"paths": []string{outside}}, true, true); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote inspect-dropped, got %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Missing desktop token must be denied (403).
	if rec := postInspect(map[string]any{"paths": []string{outside}}, false, false); rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without desktop token, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. GET method rejected (405).
	getReq := httptest.NewRequest(http.MethodGet, "/api/hoxi/file/inspect-dropped", nil)
	getReq.Host = "127.0.0.1:5420"
	getReq.Header.Set("X-Hoxi-Token", "tok_desktop_test")
	getRec := httptest.NewRecorder()
	g.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for GET, got %d", getRec.Code)
	}

	// 4. Inspect mixed valid, external, file, missing, and blocked paths.
	// A Windows drive letter belongs in the URL path (file:///C:/...), not the host.
	outsideFileURL := (&url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(outside), "/")}).String()
	reqPaths := []string{
		filepath.Join(primary, "src"),
		filepath.Join(secondary, "pkg"),
		outsideFileURL,
		filepath.Join(primary, "src", "app.ts"),
		filepath.Join(primary, ".env"),
		filepath.Join(primary, ".env.production"),
		filepath.Join(primary, ".env.example"),
		filepath.Join(primary, ".git"),
		filepath.Join(primary, ".git", "hooks"),
		filepath.Join(primary, ".hoxi"),
		hoxiHome,
		sshDir,
		filepath.VolumeName(primary) + string(filepath.Separator),
		filepath.Join(fakeHome, "does-not-exist"),
	}
	if runtime.GOOS != "windows" {
		reqPaths = append(reqPaths, badLink)
	}
	rec := postInspect(map[string]any{
		"directory":        primary,
		"workspaceFolders": []string{primary, secondary},
		"paths":            reqPaths,
	}, true, false)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		Items []droppedPathInspection `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}

	byName := make(map[string]droppedPathInspection)
	for _, it := range resp.Items {
		byName[it.Path] = it
	}

	// Inside workspace subfolder: skips node_modules and .hidden -> 2 files.
	srcItem := byName[filepath.Join(primary, "src")]
	if srcItem.Blocked || srcItem.Kind != "directory" || srcItem.Scope != "inside" || srcItem.RelativePath != "src" || srcItem.FileCount != 2 {
		t.Fatalf("unexpected primary/src inspection: %+v", srcItem)
	}

	// Secondary workspace folder.
	secItem := byName[filepath.Join(secondary, "pkg")]
	if secItem.Blocked || secItem.Kind != "directory" || secItem.Scope != "workspace" || secItem.FileCount != 1 {
		t.Fatalf("unexpected secondary/pkg inspection: %+v", secItem)
	}

	// External folder decoded from file:// URL with space.
	outItem := byName[outside]
	if outItem.Blocked || outItem.Kind != "directory" || outItem.Scope != "outside" || outItem.FileCount != 2 {
		t.Fatalf("unexpected outside inspection: %+v", outItem)
	}

	// Regular file inside workspace and safe .env.example template are allowed.
	fileItem := byName[filepath.Join(primary, "src", "app.ts")]
	if fileItem.Blocked || fileItem.Kind != "file" || fileItem.Scope != "inside" || fileItem.RelativePath != "src/app.ts" {
		t.Fatalf("unexpected file inspection: %+v", fileItem)
	}
	envExampleItem := byName[filepath.Join(primary, ".env.example")]
	if envExampleItem.Blocked || envExampleItem.Kind != "file" || envExampleItem.Scope != "inside" {
		t.Fatalf("expected .env.example to be allowed, got %+v", envExampleItem)
	}

	// Secret .env files are blocked as sensitive.
	for _, secretEnv := range []string{filepath.Join(primary, ".env"), filepath.Join(primary, ".env.production")} {
		it, ok := byName[secretEnv]
		if !ok || !it.Blocked || it.BlockReason != "sensitive" {
			t.Fatalf("expected %s to be blocked as sensitive, got found=%v item=%+v", secretEnv, ok, it)
		}
	}

	// Blocked paths.
	for _, blockedPath := range []string{
		filepath.Join(primary, ".git"),
		filepath.Join(primary, ".git", "hooks"),
		filepath.Join(primary, ".hoxi"),
		hoxiHome,
		sshDir,
	} {
		it, ok := byName[blockedPath]
		if !ok {
			// Symlink resolution may canonicalize path (e.g., /var -> /private/var on macOS).
			it, ok = byName[canonicalPath(blockedPath)]
		}
		if !ok || !it.Blocked {
			t.Fatalf("expected %s to be blocked, got found=%v item=%+v", blockedPath, ok, it)
		}
	}

	// Missing path marked blocked not_found.
	missItem := byName[filepath.Join(fakeHome, "does-not-exist")]
	if !missItem.Blocked || missItem.Kind != "missing" || missItem.BlockReason != "not_found" {
		t.Fatalf("unexpected missing item: %+v", missItem)
	}

	// Symlink to ~/.ssh must be blocked and preserve inputName for frontend correlation.
	if runtime.GOOS != "windows" {
		sshBlockedCount := 0
		sawLinkInputName := false
		for _, it := range resp.Items {
			if samePath(canonicalPath(it.Path), canonicalPath(sshDir)) && it.Blocked {
				sshBlockedCount++
				if it.InputName == "link-to-ssh" {
					sawLinkInputName = true
				}
			}
		}
		if sshBlockedCount < 2 || !sawLinkInputName {
			t.Fatalf("expected both ~/.ssh and symlink-to-ssh (with inputName) blocked, count=%d sawInput=%v items=%+v", sshBlockedCount, sawLinkInputName, resp.Items)
		}
	}

	// 5. Without directory or sessionID, paths are classified as outside rather than falling back to g.rootDir.
	noCtxRec := postInspect(map[string]any{
		"paths": []string{filepath.Join(primary, "src")},
	}, true, false)
	if noCtxRec.Code != http.StatusOK {
		t.Fatalf("expected 200 without directory/sessionID, got %d: %s", noCtxRec.Code, noCtxRec.Body.String())
	}
	var noCtxResp struct {
		Items []droppedPathInspection `json:"items"`
	}
	if err := json.Unmarshal(noCtxRec.Body.Bytes(), &noCtxResp); err != nil {
		t.Fatalf("decode no-ctx response: %v", err)
	}
	if len(noCtxResp.Items) != 1 || noCtxResp.Items[0].Scope != "outside" {
		t.Fatalf("expected scope=outside when directory/sessionID omitted, got %+v", noCtxResp.Items)
	}
}

func TestFileInspectDroppedAllowsWorktreeSubfolderWhileBlockingWorktreeGit(t *testing.T) {
	fakeHome := t.TempDir()
	t.Setenv("HOME", fakeHome)
	t.Setenv("USERPROFILE", fakeHome)
	t.Setenv("HOXI_HOME", filepath.Join(fakeHome, ".hoxi"))

	wt := filepath.Join(fakeHome, "repo", ".hoxi", "worktrees", "wt_1")
	sub := filepath.Join(wt, "packages", "ui")
	wtGit := filepath.Join(wt, ".git")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatalf("mkdir sub: %v", err)
	}
	if err := os.MkdirAll(wtGit, 0o755); err != nil {
		t.Fatalf("mkdir wtGit: %v", err)
	}
	if err := os.WriteFile(filepath.Join(sub, "Button.tsx"), []byte("export {}"), 0o644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	okItem := inspectOneDroppedPath(sub, wt, nil)
	if okItem.Blocked || okItem.Kind != "directory" || okItem.Scope != "inside" || okItem.RelativePath != "packages/ui" || okItem.FileCount != 1 {
		t.Fatalf("expected worktree subfolder to be allowed, got %+v", okItem)
	}

	gitItem := inspectOneDroppedPath(wtGit, wt, nil)
	if !gitItem.Blocked || gitItem.BlockReason != "protected" {
		t.Fatalf("expected worktree .git to stay blocked, got %+v", gitItem)
	}
}

func TestCountVisibleDirectoryFilesTruncation(t *testing.T) {
	dir := t.TempDir()
	for i := 0; i < 12; i++ {
		p := filepath.Join(dir, "f"+string(rune('a'+i))+".txt")
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatalf("write: %v", err)
		}
	}
	count, truncated := countVisibleDirectoryFiles(dir, 5, 100, 4, droppedInspectBudget)
	if count != 5 || !truncated {
		t.Fatalf("expected count=5 truncated=true, got count=%d truncated=%v", count, truncated)
	}
}
