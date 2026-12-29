package worktree

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCommitAndPushWorktreeFilesPreservesUnselectedAndPreStagedFiles(t *testing.T) {
	t.Parallel()
	repoDir := initTempGitRepo(t)

	// Seed baseline tracked files so we can test modified, deleted, untracked,
	// and pre-staged unselected files in one realistic scenario.
	if err := os.WriteFile(filepath.Join(repoDir, "keep_staged.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "keep_unstaged.txt"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "remove_me.txt"), []byte("bye\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(repoDir, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(repoDir, "commit", "-m", "seed files"); err != nil {
		t.Fatal(err)
	}

	// Pre-stage an unrelated file that must stay staged after selective commit.
	if err := os.WriteFile(filepath.Join(repoDir, "keep_staged.txt"), []byte("v2 staged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(repoDir, "add", "keep_staged.txt"); err != nil {
		t.Fatal(err)
	}
	// Modify an unrelated unstaged file that must stay unstaged.
	if err := os.WriteFile(filepath.Join(repoDir, "keep_unstaged.txt"), []byte("v2 unstaged\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Prepare the selected batch: modified README.md, untracked added.txt, deleted remove_me.txt.
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("updated readme\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "added.txt"), []byte("brand new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repoDir, "remove_me.txt")); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(repoDir)
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	payload, _ := json.Marshal(map[string]any{
		"sessionID": "__root__",
		"directory": repoDir,
		"message":   "feat(selective): commit only selected files",
		"files":     []string{"README.md", "added.txt", "remove_me.txt"},
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/worktree/commit", bytes.NewReader(payload)))
	if rec.Code != http.StatusOK {
		t.Fatalf("selective commit returned %d: %s", rec.Code, rec.Body.String())
	}

	// Verify HEAD commit contains ONLY the three selected paths.
	committedFiles, err := runGit(repoDir, "show", "--name-status", "--pretty=format:", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(committedFiles, "README.md") ||
		!strings.Contains(committedFiles, "added.txt") ||
		!strings.Contains(committedFiles, "remove_me.txt") {
		t.Fatalf("expected all selected files in HEAD commit, got:\n%s", committedFiles)
	}
	if strings.Contains(committedFiles, "keep_staged.txt") || strings.Contains(committedFiles, "keep_unstaged.txt") {
		t.Fatalf("unselected files leaked into selective commit:\n%s", committedFiles)
	}

	// Verify real index & working tree still preserve unselected staged & unstaged files,
	// while committed paths are clean.
	statusOut, err := runGitRaw(repoDir, "status", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(statusOut, "M  keep_staged.txt") {
		t.Fatalf("expected keep_staged.txt to remain staged in real index, got:\n%s", statusOut)
	}
	if !strings.Contains(statusOut, " M keep_unstaged.txt") {
		t.Fatalf("expected keep_unstaged.txt to remain unstaged, got:\n%s", statusOut)
	}
	if strings.Contains(statusOut, "README.md") || strings.Contains(statusOut, "added.txt") || strings.Contains(statusOut, "remove_me.txt") {
		t.Fatalf("expected committed selected paths to be clean in git status, got:\n%s", statusOut)
	}
}

func TestSelectiveCommitProtectsSelectedIndexVersion(t *testing.T) {
	for _, file := range []string{"README.md", "new file.txt"} {
		t.Run(file, func(t *testing.T) {
			dir := initTempGitRepo(t)
			mgr := NewManager(dir)
			write := func(text string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, file), []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			head := HeadCommit(dir)
			write("staged only")
			if _, err := runGit(dir, "add", "--", file); err != nil {
				t.Fatal(err)
			}
			write("newer edit")
			if _, err := mgr.CommitAndPushWorktreeFiles("__root__", "partial", false, []string{file}); err == nil || !strings.Contains(err.Error(), "staged") {
				t.Fatalf("expected staged version refusal, got %v", err)
			}
			if staged, err := runGit(dir, "show", ":"+file); err != nil || staged != "staged only" || HeadCommit(dir) != head {
				t.Fatalf("index or HEAD changed: %q %v", staged, err)
			}
			if contents, err := os.ReadFile(filepath.Join(dir, file)); err != nil || string(contents) != "newer edit" {
				t.Fatalf("worktree changed: %q %v", contents, err)
			}
			write("staged only")
			if _, err := mgr.CommitAndPushWorktreeFiles("__root__", "fully staged", false, []string{file}); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSelectiveCommitFirstCommitAndStagedDeletion(t *testing.T) {
	dir := t.TempDir()
	if _, err := runGit(dir, "init", "-q"); err != nil {
		t.Fatal(err)
	}
	configGitUser(dir)
	file := filepath.Join(dir, "a.txt")
	if err := os.WriteFile(file, []byte("original"), 0o644); err != nil {
		t.Fatal(err)
	}
	mgr := NewManager(dir)
	if _, err := mgr.CommitAndPushWorktreeFiles("__root__", "first", false, []string{"a.txt"}); err != nil {
		t.Fatal(err)
	}
	if staged, err := runGit(dir, "show", ":a.txt"); err != nil || staged != "original" {
		t.Fatalf("first commit index = %q, %v", staged, err)
	}
	head := HeadCommit(dir)
	if _, err := runGit(dir, "rm", "--cached", "--", "a.txt"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("replacement"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.CommitAndPushWorktreeFiles("__root__", "replace", false, []string{"a.txt"}); err == nil || !strings.Contains(err.Error(), "staged") {
		t.Fatalf("expected refusal for staged deletion, got %v", err)
	}
	if staged, err := runGit(dir, "ls-files", "--", "a.txt"); err != nil || staged != "" || HeadCommit(dir) != head {
		t.Fatalf("staged deletion lost: %q, %v", staged, err)
	}
}

func TestSelectiveCommitHonorsRealIndexLock(t *testing.T) {
	dir := initTempGitRepo(t)
	before := HeadCommit(dir)
	lock := filepath.Join(dir, ".git", "index.lock")
	if err := os.WriteFile(lock, []byte("other git writer"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("changed"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := NewManager(dir).CommitAndPushWorktreeFiles("__root__", "locked", false, []string{"README.md"})
	if err == nil || !strings.Contains(err.Error(), "index.lock") || res.Commit != "" || HeadCommit(dir) != before {
		t.Fatalf("should refuse before publishing a commit: %+v, %v", res, err)
	}
	if data, err := os.ReadFile(lock); err != nil || string(data) != "other git writer" {
		t.Fatalf("foreign lock changed: %q, %v", data, err)
	}
}

func TestSelectiveCommitBlocksConcurrentStageDuringHook(t *testing.T) {
	dir := initTempGitRepo(t)
	hooks := t.TempDir()
	if _, err := runGit(dir, "config", "core.hooksPath", hooks); err != nil {
		t.Fatal(err)
	}
	// Match an IDE staging a newer edit through the real index during commit.
	script := `#!/bin/sh
echo newer > README.md
unset GIT_INDEX_FILE
if git add -- README.md; then exit 1; fi
test -f .git/index.lock
`
	if err := os.WriteFile(filepath.Join(hooks, "pre-commit"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("selected\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewManager(dir).CommitAndPushWorktreeFiles("__root__", "selected", false, []string{"README.md"}); err != nil {
		t.Fatal(err)
	}
	if got, err := runGit(dir, "show", ":README.md"); err != nil || got != "selected" {
		t.Fatalf("unexpected staged version: %q, %v", got, err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, "README.md")); err != nil || strings.TrimSpace(string(data)) != "newer" {
		t.Fatalf("working copy edit not preserved: %q, %v", data, err)
	}
	if _, err := runGit(dir, "add", "--", "README.md"); err != nil {
		t.Fatalf("lock leaked: %v", err)
	}
}

func TestSelectiveCommitRejectsInvalidEmptyOrUnchangedPaths(t *testing.T) {
	t.Parallel()
	repoDir := initTempGitRepo(t)
	mgr := NewManager(repoDir)

	if _, err := mgr.CommitAndPushWorktreeFiles("__root__", "empty", false, nil); err == nil {
		t.Fatal("expected empty file list to fail")
	}
	if _, err := mgr.CommitAndPushWorktreeFiles("__root__", "traversal", false, []string{"../outside.txt"}); err == nil {
		t.Fatal("expected path traversal to be rejected")
	}
	if _, err := mgr.CommitAndPushWorktreeFiles("__root__", "git-meta", false, []string{".git/config"}); err == nil {
		t.Fatal("expected .git path to be rejected")
	}
	if _, err := mgr.CommitAndPushWorktreeFiles("__root__", "unchanged", false, []string{"README.md"}); err == nil {
		t.Fatal("expected unchanged selected file to fail instead of creating an empty commit")
	}

	d1 := CommitRequestDigest("ses_1", "msg", false, nil, "a.go")
	d2 := CommitRequestDigest("ses_1", "msg", false, nil, "b.go")
	if d1 == d2 {
		t.Fatal("expected CommitRequestDigest to differentiate selected file lists")
	}
	dOmitted := CommitRequestDigestWithFiles("ses_1", "msg", false, nil, nil, false)
	dEmpty := CommitRequestDigestWithFiles("ses_1", "msg", false, nil, []string{}, true)
	if dOmitted == dEmpty {
		t.Fatal("expected CommitRequestDigestWithFiles to distinguish omitted vs explicit empty files")
	}
	dOrder1 := CommitRequestDigestWithFiles("ses_1", "msg", false, nil, []string{"b.go", "a.go", "a.go"}, true)
	dOrder2 := CommitRequestDigestWithFiles("ses_1", "msg", false, nil, []string{"a.go", " b.go "}, true)
	if dOrder1 != dOrder2 {
		t.Fatal("expected CommitRequestDigestWithFiles to canonicalize order, duplicates, and whitespace")
	}

	// Refuse selective commit while a Git merge is in progress.
	if err := os.WriteFile(filepath.Join(repoDir, "README.md"), []byte("during merge\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitDir, err := runGit(repoDir, "rev-parse", "--git-dir")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(gitDir) {
		gitDir = filepath.Join(repoDir, gitDir)
	}
	mergeHead := filepath.Join(gitDir, "MERGE_HEAD")
	if err := os.WriteFile(mergeHead, []byte("deadbeef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(mergeHead)
	if _, err := mgr.CommitAndPushWorktreeFiles("__root__", "mid-merge", false, []string{"README.md"}); err == nil || !strings.Contains(err.Error(), "in-progress git operation") {
		t.Fatalf("expected selective commit during MERGE_HEAD to be refused, got %v", err)
	}
}

func TestSelectiveCommitSupportsUmbrellaNestedRepo(t *testing.T) {
	t.Parallel()
	umbrella := t.TempDir()
	nested := filepath.Join(umbrella, "sub-a")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(nested, "init"); err != nil {
		t.Fatal(err)
	}
	_, _ = runGit(nested, "config", "user.email", "test@hoxi.ai")
	_, _ = runGit(nested, "config", "user.name", "Hoxi Test")
	if err := os.WriteFile(filepath.Join(nested, "README.md"), []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(nested, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(nested, "commit", "-m", "init"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(nested, "README.md"), []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(umbrella)
	res, err := mgr.CommitAndPushWorktreeFiles("__root__", "update nested repo", false, []string{"sub-a/README.md"})
	if err != nil || !res.OK || res.Commit == "" {
		t.Fatalf("expected umbrella selective commit to succeed, res=%+v err=%v", res, err)
	}
}

func TestSelectiveCommitNestedRepoInsideParentGitRepoWithBoundSession(t *testing.T) {
	t.Parallel()
	root := initTempGitRepo(t)
	parentHeadBefore := HeadCommit(root)

	// Modify a tracked file in the parent repository; it must stay untouched.
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("parent dirty change\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Create a nested Git repository inside the parent Git repository.
	adminDir := filepath.Join(root, "admin")
	initNestedGitRepo(t, adminDir)
	fileA := filepath.Join(adminDir, "src", "a.vue")
	fileB := filepath.Join(adminDir, "src", "b.vue")
	if err := os.MkdirAll(filepath.Dir(fileA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileA, []byte("a v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("b v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(adminDir, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(adminDir, "commit", "-m", "init admin"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileA, []byte("a v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("b v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Add an outside repo linked via symlink inside root to test escape rejection.
	outsideRepo := initTempGitRepo(t)
	outsideHeadBefore := HeadCommit(outsideRepo)
	if err := os.WriteFile(filepath.Join(outsideRepo, "README.md"), []byte("outside change\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideRepo, filepath.Join(root, "escape-repo")); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(root)
	if err := mgr.UseLocalDirectory("ses_nested_commit"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	postCommit := func(payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/worktree/commit", bytes.NewReader(raw)))
		return rec
	}

	// 1. Session-scoped selective commit of a nested repo file via the parent bound directory succeeds.
	rec := postCommit(map[string]any{
		"sessionID": "ses_nested_commit",
		"directory": root,
		"message":   "feat(admin): update drawer a",
		"files":     []string{"admin/src/a.vue"},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("nested repo selective commit returned HTTP %d: %s", rec.Code, rec.Body.String())
	}
	committedInAdmin, err := runGit(adminDir, "show", "--name-only", "--pretty=format:", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(committedInAdmin, "src/a.vue") || strings.Contains(committedInAdmin, "src/b.vue") {
		t.Fatalf("unexpected files committed in nested admin repo:\n%s", committedInAdmin)
	}
	if HeadCommit(root) != parentHeadBefore {
		t.Fatalf("parent repository HEAD changed unexpectedly")
	}

	// 2. Rejection path: files spanning both parent and nested repos must be refused.
	rec = postCommit(map[string]any{
		"sessionID": "ses_nested_commit",
		"directory": root,
		"message":   "mixed repos",
		"files":     []string{"README.md", "admin/src/b.vue"},
	})
	if rec.Code == http.StatusOK || !strings.Contains(rec.Body.String(), "multiple git repositories") {
		t.Fatalf("mixed-repo selective commit should fail, got HTTP %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Rejection path: symlink escaping to an outside repo must be refused.
	rec = postCommit(map[string]any{
		"sessionID": "ses_nested_commit",
		"directory": root,
		"message":   "escape symlink",
		"files":     []string{"escape-repo/README.md"},
	})
	if rec.Code == http.StatusOK || HeadCommit(outsideRepo) != outsideHeadBefore {
		t.Fatalf("escaping symlink commit should fail, got HTTP %d: %s", rec.Code, rec.Body.String())
	}

	// 4. Worktree-scoped repo card commit (__root__ on nested repo directory) commits remaining change.
	rec = postCommit(map[string]any{
		"sessionID": "__root__",
		"directory": adminDir,
		"message":   "feat(admin): commit remaining",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("worktree-scoped nested repo commit returned HTTP %d: %s", rec.Code, rec.Body.String())
	}
	committedInAdmin2, err := runGit(adminDir, "show", "--name-only", "--pretty=format:", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(committedInAdmin2, "src/b.vue") {
		t.Fatalf("expected src/b.vue in second admin commit, got:\n%s", committedInAdmin2)
	}
}

func TestSelectiveCommitPreservesRacyIndexDetectionForUnselectedSameSizeEdit(t *testing.T) {
	t.Parallel()
	root := initTempGitRepo(t)
	fileA := filepath.Join(root, "a.txt")
	fileB := filepath.Join(root, "b.txt")
	t0 := time.Now().Add(-3 * time.Second).Truncate(time.Second)

	if err := os.WriteFile(fileA, []byte("a v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("b v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(fileB, t0, t0); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(root, "commit", "-m", "init pair"); err != nil {
		t.Fatal(err)
	}
	indexPath := filepath.Join(root, ".git", "index")
	if err := os.Chtimes(indexPath, t0, t0); err != nil {
		t.Fatal(err)
	}

	// Overwrite fileB in place with the exact same byte length and same-second mtime as the index.
	if err := os.WriteFile(fileB, []byte("b v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(fileB, t0, t0); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileA, []byte("a v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(root)
	if err := mgr.UseLocalDirectory("ses_racy"); err != nil {
		t.Fatal(err)
	}
	res, err := mgr.CommitAndPushWorktreeFiles("ses_racy", "feat: commit a only", false, []string{"a.txt"})
	if err != nil || !res.OK {
		t.Fatalf("selective commit failed: res=%+v err=%v", res, err)
	}

	status, err := runGit(root, "status", "--porcelain")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, "b.txt") {
		t.Fatalf("expected unselected same-size racy edit b.txt to remain dirty in git status, got %q", status)
	}
}

type recordedLedgerCall struct {
	scope           string
	sessionID       string
	clientRequestID string
	digest          string
	meta            map[string]string
}

type stubCommitLedger struct {
	admitted  []recordedLedgerCall
	completed []string
	aborted   []string
	unknown   []string
}

func (l *stubCommitLedger) AdmitCommit(scope, sessionID, clientRequestID, digest string, meta map[string]string) CommitAdmissionDecision {
	cloned := make(map[string]string, len(meta))
	for k, v := range meta {
		cloned[k] = v
	}
	l.admitted = append(l.admitted, recordedLedgerCall{
		scope:           scope,
		sessionID:       sessionID,
		clientRequestID: clientRequestID,
		digest:          digest,
		meta:            cloned,
	})
	return CommitAdmissionDecision{State: CommitAdmissionNew}
}

func (l *stubCommitLedger) CompleteCommit(scope, clientRequestID string, _ int, _ []byte) {
	l.completed = append(l.completed, scope+":"+clientRequestID)
}

func (l *stubCommitLedger) AbortUncommittedCommit(scope, clientRequestID string) {
	l.aborted = append(l.aborted, scope+":"+clientRequestID)
}

func (l *stubCommitLedger) MarkCommitUnknown(scope, clientRequestID, _ string) {
	l.unknown = append(l.unknown, scope+":"+clientRequestID)
}

func TestSelectiveCommitNestedRepoRecordsNestedWorkDirAndPreHeadInLedger(t *testing.T) {
	t.Parallel()
	// Case 1: Nested Git repo inside a parent Git repo.
	root := initTempGitRepo(t)
	parentHead := ObserveGitHead(root)

	adminDir := filepath.Join(root, "admin")
	initNestedGitRepo(t, adminDir)
	fileA := filepath.Join(adminDir, "src", "a.vue")
	fileB := filepath.Join(adminDir, "src", "b.vue")
	if err := os.MkdirAll(filepath.Dir(fileA), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileA, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileB, []byte("v1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(adminDir, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(adminDir, "commit", "-m", "init admin"); err != nil {
		t.Fatal(err)
	}
	adminHeadBefore := ObserveGitHead(adminDir)
	if adminHeadBefore == "" || adminHeadBefore == parentHead {
		t.Fatalf("expected distinct parent (%q) and admin (%q) HEAD SHAs", parentHead, adminHeadBefore)
	}
	canonicalAdmin, err := resolveCanonicalGitRoot(adminDir)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(fileA, []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Also add an escaping symlink repo to ensure ledger pre-resolution does not poison activeSubReposByRoot.
	outsideRepo := initTempGitRepo(t)
	if err := os.WriteFile(filepath.Join(outsideRepo, "README.md"), []byte("outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideRepo, filepath.Join(root, "escape-repo")); err != nil {
		t.Fatal(err)
	}

	ledger := &stubCommitLedger{}
	mgr := NewManager(root)
	mgr.SetCommitLedger(ledger)
	if err := mgr.UseLocalDirectory("ses_nested_ledger"); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	postCommit := func(payload map[string]any) *httptest.ResponseRecorder {
		raw, _ := json.Marshal(payload)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/worktree/commit", bytes.NewReader(raw)))
		return rec
	}

	rec := postCommit(map[string]any{
		"sessionID":       "ses_nested_ledger",
		"directory":       root,
		"message":         "feat(admin): commit a",
		"files":           []string{"admin/src/a.vue"},
		"clientRequestId": "req-nested-1",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("nested selective commit returned HTTP %d: %s", rec.Code, rec.Body.String())
	}
	if len(ledger.admitted) != 1 {
		t.Fatalf("expected 1 ledger admission, got %d", len(ledger.admitted))
	}
	adm := ledger.admitted[0]
	if normalizedPath(adm.meta["workDir"]) != normalizedPath(canonicalAdmin) {
		t.Fatalf("ledger meta workDir = %q, want nested repo %q (not parent %q)", adm.meta["workDir"], canonicalAdmin, root)
	}
	if adm.meta["preHead"] != adminHeadBefore {
		t.Fatalf("ledger meta preHead = %q, want nested repo HEAD %q (not parent %q)", adm.meta["preHead"], adminHeadBefore, parentHead)
	}
	ev := ObserveCommitEvidence(adm.meta["workDir"], adm.meta["preHead"])
	if advanced, _ := ev["headAdvanced"].(bool); !advanced {
		t.Fatalf("ObserveCommitEvidence should detect nested repo HEAD advance, got %+v", ev)
	}

	// Case 2: Commit succeeds in nested repo, then push fails (no remote) -> ledger must mark unknown, not abort.
	adminHeadBeforePush := ObserveGitHead(adminDir)
	if err := os.WriteFile(fileB, []byte("v2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	recPush := postCommit(map[string]any{
		"sessionID":       "ses_nested_ledger",
		"directory":       root,
		"message":         "feat(admin): commit b with failing push",
		"push":            true,
		"files":           []string{"admin/src/b.vue"},
		"clientRequestId": "req-nested-push-fail",
	})
	if recPush.Code == http.StatusOK {
		t.Fatalf("expected push without remote to fail, got 200: %s", recPush.Body.String())
	}
	if len(ledger.unknown) != 1 || len(ledger.aborted) != 0 {
		t.Fatalf("expected MarkCommitUnknown after nested commit + push failure, unknown=%v aborted=%v", ledger.unknown, ledger.aborted)
	}
	admPush := ledger.admitted[1]
	if admPush.meta["preHead"] != adminHeadBeforePush || normalizedPath(admPush.meta["workDir"]) != normalizedPath(canonicalAdmin) {
		t.Fatalf("unexpected push-fail admission meta: %+v", admPush.meta)
	}

	// Case 3: Rejection path — escaping symlink file must abort cleanly and never poison activeSubReposByRoot.
	recEscape := postCommit(map[string]any{
		"sessionID":       "ses_nested_ledger",
		"directory":       root,
		"message":         "escape attempt",
		"files":           []string{"escape-repo/README.md"},
		"clientRequestId": "req-nested-escape",
	})
	if recEscape.Code == http.StatusOK {
		t.Fatalf("escaping symlink selective commit should fail, got 200")
	}
	if len(ledger.aborted) != 1 {
		t.Fatalf("expected rejected escaping commit to abort ledger record, aborted=%v", ledger.aborted)
	}
	for _, r := range activeSubReposForRoot(root) {
		if r.RelPrefix == "escape-repo" || normalizedPath(r.Dir) == normalizedPath(outsideRepo) {
			t.Fatalf("escaping symlink poisoned activeSubReposByRoot: %+v", r)
		}
	}

	// Case 4: Non-git umbrella directory containing nested repo sub-a.
	umbrella := t.TempDir()
	subA := filepath.Join(umbrella, "sub-a")
	initNestedGitRepo(t, subA)
	if err := os.WriteFile(filepath.Join(subA, "file.txt"), []byte("u1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(subA, "add", "-A"); err != nil {
		t.Fatal(err)
	}
	if _, err := runGit(subA, "commit", "-m", "init sub-a"); err != nil {
		t.Fatal(err)
	}
	subAHeadBefore := ObserveGitHead(subA)
	canonicalSubA, err := resolveCanonicalGitRoot(subA)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subA, "file.txt"), []byte("u2\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	uLedger := &stubCommitLedger{}
	uMgr := NewManager(umbrella)
	uMgr.SetCommitLedger(uLedger)
	uMux := http.NewServeMux()
	uMgr.RegisterRoutes(uMux)
	rawU, _ := json.Marshal(map[string]any{
		"sessionID":       "__root__",
		"directory":       umbrella,
		"message":         "feat(sub-a): update",
		"files":           []string{"sub-a/file.txt"},
		"clientRequestId": "req-umbrella-1",
	})
	uRec := httptest.NewRecorder()
	uMux.ServeHTTP(uRec, httptest.NewRequest(http.MethodPost, "/api/hoxi/worktree/commit", bytes.NewReader(rawU)))
	if uRec.Code != http.StatusOK {
		t.Fatalf("umbrella nested selective commit failed: HTTP %d %s", uRec.Code, uRec.Body.String())
	}
	if len(uLedger.admitted) != 1 {
		t.Fatalf("expected 1 umbrella ledger admission, got %d", len(uLedger.admitted))
	}
	uAdm := uLedger.admitted[0]
	if normalizedPath(uAdm.meta["workDir"]) != normalizedPath(canonicalSubA) || uAdm.meta["preHead"] != subAHeadBefore {
		t.Fatalf("umbrella ledger meta = %+v, want workDir=%q preHead=%q", uAdm.meta, canonicalSubA, subAHeadBefore)
	}
}
