package orchestration

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

type scopeTestInspector struct {
	*multiRootFakeSessions
	access ScopeAccessStatus
}

func (s *scopeTestInspector) ScopeAccess(_, _ string) ScopeAccessStatus {
	return s.access
}

func (s *scopeTestInspector) InspectExternalPath(rawPath, planDir string, isTargetPath bool) ExternalPathEvaluation {
	return DefaultInspectExternalPath(rawPath, planDir, isTargetPath)
}

func TestStructuredScopeErrorClassificationsAndRejections(t *testing.T) {
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	planDir := filepath.Join(base, "hoxi")
	peerRoot := filepath.Join(base, "billing")
	peerSub := filepath.Join(peerRoot, "internal", "auth")
	secondRoot := filepath.Join(base, "storefront")
	plainExt := filepath.Join(base, "plain-notes")
	missingDir := filepath.Join(base, "does-not-exist")
	for _, d := range []string{
		planDir,
		filepath.Join(peerRoot, ".git"),
		peerSub,
		filepath.Join(secondRoot, ".git"),
		plainExt,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	// Internal symlink escaping planDir to peerRoot must be forbidden_path, never outside_workspace.
	escapeLink := filepath.Join(planDir, "link-billing")
	if err := os.Symlink(peerRoot, escapeLink); err != nil {
		t.Fatal(err)
	}

	sessions := &scopeTestInspector{
		multiRootFakeSessions: &multiRootFakeSessions{
			fakeSessions:  newFakeSessions(true),
			foldersByPlan: map[string][]string{planDir: {planDir}},
		},
	}
	svc := NewService(sessions)
	defer svc.Close(0)

	// 1. Subdirectory inside an external Git repo classifies as outside_workspace and suggests the Git repo root.
	_, err := svc.Create(PlanRequest{
		Directory: planDir,
		Tasks: []TaskSpec{
			{ID: "billing-auth", Directory: peerSub, Prompt: "Audit auth"},
		},
	})
	var scopeErr *ScopeError
	if !errors.As(err, &scopeErr) {
		t.Fatalf("expected *ScopeError, got %T: %v", err, err)
	}
	if scopeErr.Code != ScopeErrorOutsideWorkspace {
		t.Fatalf("Code = %q, want %q", scopeErr.Code, ScopeErrorOutsideWorkspace)
	}
	if scopeErr.SuggestedRoot != peerRoot {
		t.Fatalf("SuggestedRoot = %q, want enclosing git root %q", scopeErr.SuggestedRoot, peerRoot)
	}

	// 2. Multiple tasks targeting distinct external folders collect ALL issues in one response.
	_, err = svc.Create(PlanRequest{
		Directory: planDir,
		Tasks: []TaskSpec{
			{ID: "t1", Directory: peerRoot, Prompt: "Fix billing"},
			{ID: "t2", Directory: secondRoot, Prompt: "Fix storefront"},
		},
	})
	scopeErr = nil
	if !errors.As(err, &scopeErr) || len(scopeErr.Issues) != 2 {
		t.Fatalf("expected 2 scope issues, got err=%v", err)
	}
	if scopeErr.Issues[0].SuggestedRoot != peerRoot || scopeErr.Issues[1].SuggestedRoot != secondRoot {
		t.Fatalf("unexpected multi-issue roots: %+v", scopeErr.Issues)
	}

	// 3. Plain non-git external directory suggests itself (and never suggests an enclosing
	//    parent Git repo that is an ancestor of planDir itself).
	_, err = svc.Create(PlanRequest{
		Directory: planDir,
		Tasks:     []TaskSpec{{ID: "notes", Directory: plainExt, Prompt: "Edit notes"}},
	})
	scopeErr = nil
	if !errors.As(err, &scopeErr) || scopeErr.Code != ScopeErrorOutsideWorkspace || scopeErr.SuggestedRoot != plainExt {
		t.Fatalf("plain external dir got %+v (err=%v)", scopeErr, err)
	}
	if err := os.MkdirAll(filepath.Join(base, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Create(PlanRequest{
		Directory: planDir,
		Tasks:     []TaskSpec{{ID: "notes-mono", Directory: plainExt, Prompt: "Edit notes"}},
	})
	_ = os.RemoveAll(filepath.Join(base, ".git"))
	scopeErr = nil
	if !errors.As(err, &scopeErr) || scopeErr.Code != ScopeErrorOutsideWorkspace || scopeErr.SuggestedRoot != plainExt {
		t.Fatalf("ancestor git root of planDir must not be suggested: got %+v (err=%v)", scopeErr, err)
	}

	// 4. Target-only external file inside a single repo suggests the enclosing Git root.
	peerFile := filepath.Join(peerSub, "login.go")
	if err := os.WriteFile(peerFile, []byte("package auth\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = svc.Create(PlanRequest{
		Directory: planDir,
		Tasks:     []TaskSpec{{ID: "file-only", TargetPaths: []string{peerFile}, Prompt: "Edit login"}},
	})
	scopeErr = nil
	if !errors.As(err, &scopeErr) || scopeErr.Code != ScopeErrorOutsideWorkspace || scopeErr.SuggestedRoot != peerRoot {
		t.Fatalf("target-only external file got %+v (err=%v)", scopeErr, err)
	}

	// 5. Security & non-addable rejections MUST NOT return outside_workspace or a SuggestedRoot.
	homeDir, _ := os.UserHomeDir()
	rejectCases := []struct {
		name     string
		task     TaskSpec
		wantCode string
	}{
		{"missing directory", TaskSpec{ID: "t", Directory: missingDir, Prompt: "x"}, ScopeErrorPathNotFound},
		{"relative escape", TaskSpec{ID: "t", Directory: "../billing", Prompt: "x"}, ScopeErrorForbiddenPath},
		{"relative internal symlink escape", TaskSpec{ID: "t", Directory: "link-billing", Prompt: "x"}, ScopeErrorForbiddenPath},
		{"absolute internal symlink escape", TaskSpec{ID: "t", Directory: escapeLink, Prompt: "x"}, ScopeErrorForbiddenPath},
		{"dot-git protected dir", TaskSpec{ID: "t", Directory: filepath.Join(peerRoot, ".git"), Prompt: "x"}, ScopeErrorForbiddenPath},
		{"filesystem root", TaskSpec{ID: "t", Directory: string(filepath.Separator), Prompt: "x"}, ScopeErrorForbiddenPath},
		{"external dir with escaping targetPath", TaskSpec{ID: "t", Directory: peerRoot, TargetPaths: []string{"../secret.txt"}, Prompt: "x"}, ScopeErrorForbiddenPath},
		{"mixed target roots", TaskSpec{ID: "t", TargetPaths: []string{filepath.Join(planDir, "a.go"), peerFile}, Prompt: "x"}, ScopeErrorInvalidPath},
	}
	if homeDir != "" {
		rejectCases = append(rejectCases, struct {
			name     string
			task     TaskSpec
			wantCode string
		}{"user home directory", TaskSpec{ID: "t", Directory: homeDir, Prompt: "x"}, ScopeErrorForbiddenPath})
	}
	for _, tc := range rejectCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := svc.Create(PlanRequest{Directory: planDir, Tasks: []TaskSpec{tc.task}})
			var se *ScopeError
			if !errors.As(err, &se) {
				t.Fatalf("expected *ScopeError, got %T: %v", err, err)
			}
			if se.Code != tc.wantCode {
				t.Fatalf("Code = %q, want %q (err=%v)", se.Code, tc.wantCode, err)
			}
			if se.SuggestedRoot != "" {
				t.Fatalf("rejected case %s must never set SuggestedRoot, got %q", tc.name, se.SuggestedRoot)
			}
		})
	}

	// 6. Unattended & restricted session access blocks override outside_workspace and clear SuggestedRoot.
	for _, blocked := range []string{ScopeErrorUnattendedCrossRoot, ScopeErrorRestrictedSession} {
		sessions.access = ScopeAccessStatus{BlockedCode: blocked}
		_, err := svc.Create(PlanRequest{
			Directory: planDir,
			Tasks:     []TaskSpec{{ID: "t", Directory: peerRoot, Prompt: "x"}},
		})
		var se *ScopeError
		if !errors.As(err, &se) || se.Code != blocked || se.SuggestedRoot != "" {
			t.Fatalf("blocked=%s: got %+v (err=%v)", blocked, se, err)
		}
	}
	sessions.access = ScopeAccessStatus{}

	// 7. HTTP routes surface structured JSON for both POST /plans (400) and POST /normalize-scope (200).
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	planBody, _ := json.Marshal(PlanRequest{
		Directory: planDir,
		Tasks:     []TaskSpec{{ID: "billing-task", Directory: peerSub, Prompt: "Audit billing"}},
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/orchestration/plans", bytes.NewReader(planBody)))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("POST /plans status = %d, want 400; body=%s", rec.Code, rec.Body.String())
	}
	var errResp struct {
		Error         string       `json:"error"`
		Code          string       `json:"code"`
		SuggestedRoot string       `json:"suggestedRoot"`
		Issues        []ScopeIssue `json:"issues"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &errResp); err != nil {
		t.Fatal(err)
	}
	if errResp.Code != ScopeErrorOutsideWorkspace || errResp.SuggestedRoot != peerRoot || len(errResp.Issues) != 1 {
		t.Fatalf("unexpected structured 400 body: %+v", errResp)
	}

	normBody, _ := json.Marshal(scopeNormalizeRequest{
		Directory: planDir,
		Tasks: []scopeNormalizeTaskInput{
			{ID: "billing-task", Directory: peerSub},
			{ID: "missing-task", Directory: missingDir},
		},
	})
	normRec := httptest.NewRecorder()
	mux.ServeHTTP(normRec, httptest.NewRequest(http.MethodPost, "/api/hoxi/orchestration/normalize-scope", bytes.NewReader(normBody)))
	if normRec.Code != http.StatusOK {
		t.Fatalf("POST /normalize-scope status = %d; body=%s", normRec.Code, normRec.Body.String())
	}
	var normResp scopeNormalizeResponse
	if err := json.Unmarshal(normRec.Body.Bytes(), &normResp); err != nil {
		t.Fatal(err)
	}
	if len(normResp.Tasks) != 2 ||
		normResp.Tasks[0].Valid || normResp.Tasks[0].ErrorCode != ScopeErrorOutsideWorkspace || normResp.Tasks[0].SuggestedRoot != peerRoot ||
		normResp.Tasks[1].Valid || normResp.Tasks[1].ErrorCode != ScopeErrorPathNotFound || normResp.Tasks[1].SuggestedRoot != "" {
		t.Fatalf("unexpected normalize-scope response: %+v", normResp)
	}
}
