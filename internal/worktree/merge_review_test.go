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

func TestReviewedSandboxMergeHTTP(t *testing.T) {
	t.Parallel()
	root := initTempGitRepo(t)
	mgr := NewManager(root)
	const id = "ses_merge_review"
	sandbox, err := mgr.Create(id)
	if err != nil {
		t.Fatal(err)
	}
	configGitUser(sandbox.Directory)
	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)
	query := "?directory=" + url.QueryEscape(sandbox.Directory)
	getReview := func() (*mergeReview, int) {
		t.Helper()
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, httptest.NewRequest(http.MethodGet, "/api/hoxi/worktree/status"+query+"&sessionID="+id+"&mergeReview=true", nil))
		var status struct {
			Review *mergeReview `json:"mergeReview"`
			Ahead  int          `json:"mergeAhead"`
		}
		if err := json.Unmarshal(out.Body.Bytes(), &status); err != nil || out.Code != http.StatusOK {
			t.Fatalf("status: %d %s (%v)", out.Code, out.Body, err)
		}
		return status.Review, status.Ahead
	}
	apply := func(review *mergeReview, mode string, code int, want string) {
		t.Helper()
		body, err := json.Marshal(map[string]any{"sessionID": id, "mode": mode, "mergeReview": review, "message": "Reviewed sandbox"})
		if err != nil {
			t.Fatal(err)
		}
		out := httptest.NewRecorder()
		mux.ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/api/hoxi/worktree/apply"+query, bytes.NewReader(body)))
		if out.Code != code || !strings.Contains(out.Body.String(), want) {
			t.Fatalf("apply: got %d %s, want %d %q", out.Code, out.Body, code, want)
		}
	}

	initial, ahead := getReview()
	if initial == nil || ahead != 0 {
		t.Fatalf("clean sandbox review = %+v, ahead = %d", initial, ahead)
	}
	sessionTestWrite(t, sandbox.Directory, "committed.txt", "sandbox commit\n")
	sessionTestGit(t, sandbox.Directory, "add", "committed.txt")
	sessionTestGit(t, sandbox.Directory, "commit", "-m", appendHoxiCoAuthor("sandbox commit"))
	review, ahead := getReview()
	if review == nil || review.Source.Commit == initial.Source.Commit || ahead != 1 {
		t.Fatalf("committed sandbox review = %+v, ahead = %d", review, ahead)
	}
	sessionTestWrite(t, sandbox.Directory, "dirty.txt", "sandbox changes\n")
	apply(initial, "merge", http.StatusConflict, "merge_review_changed")
	apply(review, "patch", http.StatusBadRequest, "invalid merge review")

	// A different checked-out branch at the same commit is not the reviewed target.
	sessionTestGit(t, root, "checkout", "-b", "other-target")
	apply(review, "merge", http.StatusConflict, "merge_review_changed")
	if got := readMergeHead(sandbox.Directory).Commit; got != review.Source.Commit {
		t.Fatalf("rejected merge committed the dirty sandbox: %s", got)
	}
	if _, err := os.Stat(filepath.Join(root, "committed.txt")); !os.IsNotExist(err) {
		t.Fatalf("rejected merge modified target: %v", err)
	}
	sessionTestGit(t, root, "checkout", review.Target.Branch)
	sessionTestGit(t, root, "commit", "--allow-empty", "-m", appendHoxiCoAuthor("target advances"))
	apply(review, "merge", http.StatusConflict, "merge_review_changed")
	review, _ = getReview()
	apply(review, "merge", http.StatusOK, `"ok":true`)
	if got := strings.TrimSpace(sessionTestGit(t, root, "log", "-1", "--format=%s")); got != "Reviewed sandbox" {
		t.Fatalf("target commit = %q", got)
	}
	for _, path := range []string{"committed.txt", "dirty.txt"} {
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
			t.Fatal(err)
		}
	}
	if review, ahead := getReview(); review == nil || ahead != 0 {
		t.Fatalf("merged sandbox review = %+v, ahead = %d", review, ahead)
	}
}
