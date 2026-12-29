package worktree

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func initNestedGitRepo(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(dir, "init", "-b", "main"); err != nil {
		if _, err2 := runGit(dir, "init"); err2 != nil {
			t.Fatal(err2)
		}
		_, _ = runGit(dir, "checkout", "-b", "main")
	}
	_, _ = runGit(dir, "config", "user.name", "Hoxi Test")
	_, _ = runGit(dir, "config", "user.email", "test@hoxi.ai")
}

func TestHTTPDiffFileNestedRepoWithBoundLocalSession(t *testing.T) {
	t.Parallel()
	root := initTempGitRepo(t)
	adminDir := filepath.Join(root, "admin")
	initNestedGitRepo(t, adminDir)

	drawerPath := filepath.Join(adminDir, "src", "views", "InquiryDetailDrawer.vue")
	if err := os.MkdirAll(filepath.Dir(drawerPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(drawerPath, []byte("<template>old</template>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(adminDir, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(adminDir, "commit", "-m", "init admin"); err != nil {
		t.Fatal(err)
	}

	// Modify tracked file inside nested admin repository.
	if err := os.WriteFile(drawerPath, []byte("<template>updated drawer</template>\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create an outside Git repo linked via symlink inside root to test symlink rejection.
	outsideRepo := initTempGitRepo(t)
	if err := os.WriteFile(filepath.Join(outsideRepo, "README.md"), []byte("OUTSIDE_SECRET_DIFF\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideRepo, filepath.Join(root, "escape-repo")); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(root)
	if err := mgr.UseLocalDirectory("ses_nested_local"); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	// 1. Bound local session querying nested repo file via parent directory must succeed.
	q := url.Values{
		"sessionID": {"ses_nested_local"},
		"directory": {root},
		"file":      {"admin/src/views/InquiryDetailDrawer.vue"},
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/hoxi/worktree/diff?"+q.Encode(), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("nested repo DiffFile returned HTTP %d: %s", w.Code, w.Body.String())
	}
	var got worktreeFileDiff
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode response failed: %v", err)
	}
	if got.File != "admin/src/views/InquiryDetailDrawer.vue" {
		t.Fatalf("File = %q, want admin/src/views/InquiryDetailDrawer.vue", got.File)
	}
	if got.Repo != "admin" || got.Branch != "main" {
		t.Fatalf("unexpected repo metadata: repo=%q branch=%q", got.Repo, got.Branch)
	}
	if normalizedPath(got.RepoDir) != normalizedPath(adminDir) {
		t.Fatalf("RepoDir = %q, want %q", got.RepoDir, adminDir)
	}
	if !strings.Contains(got.Patch, "+++ b/admin/src/views/InquiryDetailDrawer.vue") || !strings.Contains(got.Patch, "+<template>updated drawer</template>") {
		t.Fatalf("unexpected patch:\n%s", got.Patch)
	}

	// 2. Rejection path: querying child repo directory directly with bound session still fails with 403.
	deniedQ := url.Values{
		"sessionID": {"ses_nested_local"},
		"directory": {adminDir},
		"file":      {"src/views/InquiryDetailDrawer.vue"},
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/hoxi/worktree/diff?"+deniedQ.Encode(), nil))
	if w.Code != http.StatusForbidden {
		t.Fatalf("child directory override should be rejected with 403, got HTTP %d: %s", w.Code, w.Body.String())
	}

	// 3. Rejection path: symlinked directory escaping to an outside Git repo must be rejected.
	escapeQ := url.Values{
		"sessionID": {"ses_nested_local"},
		"directory": {root},
		"file":      {"escape-repo/README.md"},
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/hoxi/worktree/diff?"+escapeQ.Encode(), nil))
	if w.Code == http.StatusOK || strings.Contains(w.Body.String(), "OUTSIDE_SECRET_DIFF") {
		t.Fatalf("symlinked external repo should be blocked, got HTTP %d: %s", w.Code, w.Body.String())
	}

	// 4. Revert via bound parent directory reverts the nested repo file, while symlink escape is blocked.
	revertEscapeBody, _ := json.Marshal(map[string]string{
		"sessionID": "ses_nested_local",
		"directory": root,
		"file":      "escape-repo/README.md",
	})
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/hoxi/worktree/revert-file", bytes.NewReader(revertEscapeBody)))
	if w.Code == http.StatusOK {
		t.Fatalf("revert via escaping symlinked repo should fail, got 200")
	}

	revertBody, _ := json.Marshal(map[string]string{
		"sessionID": "ses_nested_local",
		"directory": root,
		"file":      "admin/src/views/InquiryDetailDrawer.vue",
	})
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/hoxi/worktree/revert-file", bytes.NewReader(revertBody)))
	if w.Code != http.StatusOK {
		t.Fatalf("nested repo revert-file failed: HTTP %d %s", w.Code, w.Body.String())
	}
	revertedBytes, err := os.ReadFile(drawerPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(revertedBytes) != "<template>old</template>\n" {
		t.Fatalf("file was not reverted, content = %q", string(revertedBytes))
	}
}

func TestHTTPDiffFileExtraWorkspaceRepoWithBoundSession(t *testing.T) {
	t.Parallel()
	primary := initTempGitRepo(t)
	extra := initTempGitRepo(t)
	extraName := filepath.Base(extra)

	// Modify a tracked file in the secondary workspace repository.
	if err := os.WriteFile(filepath.Join(extra, "README.md"), []byte("updated in extra workspace\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Also add a nested repo inside the secondary workspace folder.
	extraSub := filepath.Join(extra, "subpkg")
	initNestedGitRepo(t, extraSub)
	if err := os.WriteFile(filepath.Join(extraSub, "mod.go"), []byte("package subpkg\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(extraSub, "add", "."); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(extraSub, "commit", "-m", "init subpkg"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extraSub, "mod.go"), []byte("package subpkg\n// changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Add an escaping symlink repo inside extra to ensure it is rejected.
	outsideRepo := initTempGitRepo(t)
	if err := os.WriteFile(filepath.Join(outsideRepo, "README.md"), []byte("EXTRA_ESCAPE_SECRET\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideRepo, filepath.Join(extra, "escape-sub")); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(primary)
	if err := mgr.UseLocalDirectory("ses_multi_ws"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	// 1. Secondary workspace file diff succeeds while staying bound to primary directory.
	q := url.Values{
		"sessionID": {"ses_multi_ws"},
		"directory": {primary},
		"extraDir":  {extra},
		"file":      {extraName + "/README.md"},
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/hoxi/worktree/diff?"+q.Encode(), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("extra workspace DiffFile returned HTTP %d: %s", w.Code, w.Body.String())
	}
	var got worktreeFileDiff
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Repo != extraName || normalizedPath(got.RepoDir) != normalizedPath(extra) || !strings.Contains(got.Patch, "+updated in extra workspace") {
		t.Fatalf("unexpected extra workspace diff: %+v", got)
	}

	// 2. Nested sub-repo inside secondary workspace folder also resolves cleanly.
	qSub := url.Values{
		"sessionID": {"ses_multi_ws"},
		"directory": {primary},
		"extraDir":  {extra},
		"file":      {extraName + "/subpkg/mod.go"},
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/hoxi/worktree/diff?"+qSub.Encode(), nil))
	if w.Code != http.StatusOK {
		t.Fatalf("extra nested sub-repo DiffFile returned HTTP %d: %s", w.Code, w.Body.String())
	}
	var gotSub worktreeFileDiff
	if err := json.Unmarshal(w.Body.Bytes(), &gotSub); err != nil {
		t.Fatal(err)
	}
	if gotSub.Repo != extraName+"/subpkg" || normalizedPath(gotSub.RepoDir) != normalizedPath(extraSub) || !strings.Contains(gotSub.Patch, "+// changed") {
		t.Fatalf("unexpected extra nested sub-repo diff: %+v", gotSub)
	}

	// 3. Rejection path: escaping symlink inside extraDir is blocked.
	qEscape := url.Values{
		"sessionID": {"ses_multi_ws"},
		"directory": {primary},
		"extraDir":  {extra},
		"file":      {extraName + "/escape-sub/README.md"},
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/hoxi/worktree/diff?"+qEscape.Encode(), nil))
	if w.Code == http.StatusOK || strings.Contains(w.Body.String(), "EXTRA_ESCAPE_SECRET") {
		t.Fatalf("escaping symlink inside extraDir should be blocked: HTTP %d %s", w.Code, w.Body.String())
	}

	// 4. Rejection path: isolated worktree session must not read external extraDir files.
	isoMeta, err := mgr.Create("ses_iso_ws")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = mgr.Remove("ses_iso_ws", true) }()
	qIso := url.Values{
		"sessionID": {"ses_iso_ws"},
		"directory": {isoMeta.Directory},
		"extraDir":  {extra},
		"file":      {extraName + "/README.md"},
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/hoxi/worktree/diff?"+qIso.Encode(), nil))
	if w.Code == http.StatusOK {
		t.Fatalf("isolated worktree session must not serve extraDir diff, got 200: %s", w.Body.String())
	}
}

func TestDiffFileLargeUntrackedTextAndUnbornRepo(t *testing.T) {
	t.Parallel()
	// 1. Large untracked text file (> maxSingleFilePatchBytes) returns bounded patch instead of empty patch.
	repo := initTempGitRepo(t)
	line := strings.Repeat("a", 100) + "\n"
	bigContent := strings.Repeat(line, (maxSingleFilePatchBytes/len(line))+50)
	if err := os.WriteFile(filepath.Join(repo, "big-untracked.txt"), []byte(bigContent), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(repo)
	diff, err := mgr.DiffFile("__root__", "big-untracked.txt")
	if err != nil {
		t.Fatalf("DiffFile(big-untracked.txt) failed: %v", err)
	}
	if !diff.Large || diff.Patch == "" || len(diff.Patch) > maxSingleFilePatchBytes {
		t.Fatalf("expected bounded non-empty patch for large untracked text file, got large=%v len=%d", diff.Large, len(diff.Patch))
	}

	// 2. Unborn repo (git init without commits) with staged file returns full patch.
	unborn := t.TempDir()
	initNestedGitRepo(t, unborn)
	if err := os.WriteFile(filepath.Join(unborn, "staged.go"), []byte("package unborn\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(unborn, "add", "staged.go"); err != nil {
		t.Fatal(err)
	}
	unbornDiff, err := NewManager(unborn).DiffFile("__root__", "staged.go")
	if err != nil {
		t.Fatalf("DiffFile on unborn staged file failed: %v", err)
	}
	if unbornDiff.Status != "added" || !strings.Contains(unbornDiff.Patch, "+package unborn") {
		t.Fatalf("unexpected unborn diff: %+v", unbornDiff)
	}
}
