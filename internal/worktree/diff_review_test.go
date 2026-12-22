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
)

func TestIsSensitiveReviewFile(t *testing.T) {
	t.Parallel()
	cases := []struct {
		path string
		want bool
	}{
		{".env", true},
		{".env.local", true},
		{"deploy/.env.production", true},
		{".env.example", false},
		{".env.sample", false},
		{".env.template", false},
		{"certs/server.pem", true},
		{"tls/private.key", true},
		{"apple/AuthKey.p8", true},
		{"keys/id_rsa", true},
		{"keys/id_ed25519_deploy", true},
		{"keys/id_ed25519.pub", false},
		{".ssh/config", true},
		{"config/secrets.yaml", true},
		{".hoxi/models.json", true},
		{"internal/worktree/diff_review.go", false},
		{"web/src/store/diff-review.ts", false},
	}
	for _, tc := range cases {
		if got := isSensitiveReviewFile(tc.path); got != tc.want {
			t.Errorf("isSensitiveReviewFile(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestParseDiffReviewOutput(t *testing.T) {
	t.Parallel()
	raw := "<think>Checking edge cases...</think>\n```json\n" + `{
  "verdict": "approve",
  "summary": "Found a nil dereference and a missing guard.",
  "findings": [
    {
      "severity": "suggestion",
      "file": "foo.go",
      "line": 12,
      "title": "Clarify error message",
      "detail": "Error string omits file name",
      "suggestion": "Include path in fmt.Errorf"
    },
    {
      "severity": "critical",
      "file": "bar.go",
      "line": 44,
      "title": "Nil pointer dereference",
      "detail": "client can be nil when called before SetLLM",
      "suggestion": "Check client == nil before calling Resolve"
    },
    {
      "severity": "critical",
      "file": "bar.go",
      "line": 44,
      "title": "Nil pointer dereference",
      "detail": "duplicate entry should be removed",
      "suggestion": "dedupe"
    }
  ]
}` + "\n```\nHope this helps!"

	reviewed := []string{"pkg/a/foo.go", "pkg/b/bar.go"}
	verdict, summary, findings, err := parseDiffReviewOutput(raw, reviewed)
	if err != nil {
		t.Fatalf("parseDiffReviewOutput returned error: %v", err)
	}
	if verdict != "request_changes" {
		t.Fatalf("expected critical finding to elevate verdict to request_changes, got %q", verdict)
	}
	if !strings.Contains(summary, "nil dereference") {
		t.Fatalf("unexpected summary: %q", summary)
	}
	if len(findings) != 2 {
		t.Fatalf("expected 2 deduplicated findings, got %d: %+v", len(findings), findings)
	}
	if findings[0].Severity != "critical" || findings[0].File != "pkg/b/bar.go" || findings[0].Line != 44 {
		t.Fatalf("expected critical finding first with resolved path, got %+v", findings[0])
	}
	if findings[1].Severity != "suggestion" || findings[1].File != "pkg/a/foo.go" {
		t.Fatalf("expected suggestion finding second with resolved path, got %+v", findings[1])
	}

	if _, _, _, err := parseDiffReviewOutput("Looks good to me, no issues!", reviewed); err == nil {
		t.Fatal("expected unreadable prose without JSON to fail instead of returning fake approve")
	}

	okVerdict, okSummary, okFindings, err := parseDiffReviewOutput(`Note: {"note":1} is fine. {"verdict":"approve","summary":"","findings":[]}`, reviewed)
	if err != nil {
		t.Fatalf("clean approve parse failed: %v", err)
	}
	if okVerdict != "approve" || len(okFindings) != 0 || okSummary == "" {
		t.Fatalf("unexpected clean approve result: verdict=%q summary=%q findings=%+v", okVerdict, okSummary, okFindings)
	}
}

func TestHandleReviewDiffEndToEnd(t *testing.T) {
	t.Parallel()
	repoDir := initTempGitRepo(t)
	if err := os.WriteFile(filepath.Join(repoDir, "app.go"), []byte("package main\n\nfunc main() { println(\"v2\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, ".env.local"), []byte("API_SECRET=super-secret-token-123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoDir, "logo.bin"), []byte{0x00, 0x01, 0x02, 0x03}, 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(repoDir)
	client := &fakeLLM{
		text: `{"verdict":"request_changes","summary":"One critical issue found.","findings":[{"severity":"critical","file":"app.go","line":3,"title":"Debug println left in main","detail":"stdout debug call should be removed","suggestion":"Remove println"}]}`,
	}
	mgr.SetLLM(client)

	mux := http.NewServeMux()
	mgr.RegisterRoutes(mux)

	send := func(body any) *httptest.ResponseRecorder {
		var buf bytes.Buffer
		_ = json.NewEncoder(&buf).Encode(body)
		req := httptest.NewRequest(http.MethodPost, "/api/hoxi/worktree/review", &buf)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec
	}

	// 1. Happy path: reviews app.go while excluding .env.local (sensitive) and logo.bin (binary).
	rec := send(diffReviewRequest{
		Directory:  repoDir,
		Scope:      "worktree",
		ProviderID: "openai",
		ModelID:    "gpt-5.4",
		Locale:     "en-US",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	var resp DiffReviewResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode review response: %v", err)
	}
	if !resp.OK || resp.Verdict != "request_changes" || len(resp.Findings) != 1 {
		t.Fatalf("unexpected review response: %+v", resp)
	}
	if len(resp.ReviewedFiles) != 1 || resp.ReviewedFiles[0] != "app.go" {
		t.Fatalf("expected only app.go reviewed, got %+v", resp.ReviewedFiles)
	}
	if len(resp.SkippedSensitiveFiles) != 1 || resp.SkippedSensitiveFiles[0] != ".env.local" {
		t.Fatalf("expected .env.local in skippedSensitiveFiles, got %+v", resp.SkippedSensitiveFiles)
	}
	if len(resp.SkippedFiles) != 1 || resp.SkippedFiles[0] != "logo.bin" {
		t.Fatalf("expected logo.bin in skippedFiles, got %+v", resp.SkippedFiles)
	}
	if strings.Contains(client.lastRequest.Prompt, "super-secret-token-123") {
		t.Fatal("sensitive .env.local contents must never appear in the LLM review prompt")
	}
	if !strings.Contains(client.lastRequest.Prompt, "=== FILE: app.go") {
		t.Fatalf("expected app.go diff header in review prompt, got:\n%s", client.lastRequest.Prompt)
	}

	// 2. Missing explicit model must fail closed with 400 (no silent fallback).
	missingModelRec := send(diffReviewRequest{Directory: repoDir, Scope: "worktree"})
	if missingModelRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when providerID/modelID missing, got %d: %s", missingModelRec.Code, missingModelRec.Body.String())
	}

	// 3. Unconfigured/unreachable selected model must fail closed with 400.
	client.noEndpoint = true
	unreachRec := send(diffReviewRequest{Directory: repoDir, ProviderID: "openai", ModelID: "gpt-5.4"})
	if unreachRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when selected reviewer model is unreachable, got %d: %s", unreachRec.Code, unreachRec.Body.String())
	}
	client.noEndpoint = false

	// 4. Session bound to isolated sandbox rejects mismatched directory with 403.
	if _, err := mgr.Create("ses_review_scope"); err != nil {
		t.Fatalf("Create sandbox failed: %v", err)
	}
	defer func() { _ = mgr.Remove("ses_review_scope", true) }()
	otherDir := t.TempDir()
	mismatchRec := send(diffReviewRequest{
		SessionID:  "ses_review_scope",
		Directory:  otherDir,
		ProviderID: "openai",
		ModelID:    "gpt-5.4",
	})
	if mismatchRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for mismatched session directory, got %d: %s", mismatchRec.Code, mismatchRec.Body.String())
	}
}

func TestDiffReviewRequestedFilesAndExtendedSensitiveRules(t *testing.T) {
	t.Parallel()
	diffs := []worktreeFileDiff{
		{File: "a.go"},
		{File: "nested/a.go"},
		{File: "a/foo.go"},
		{File: "b/bar.go"},
	}
	// Exact match must not pull in nested/a.go when requesting a.go.
	got := filterDiffsByRequestedFiles(diffs, []string{"a.go"})
	if len(got) != 1 || got[0].File != "a.go" {
		t.Fatalf("expected exact match [a.go], got %+v", got)
	}
	// Real directories named a/ or b/ must not be stripped.
	gotA := filterDiffsByRequestedFiles(diffs, []string{"a/foo.go"})
	if len(gotA) != 1 || gotA[0].File != "a/foo.go" {
		t.Fatalf("expected a/foo.go preserved, got %+v", gotA)
	}
	// Non-empty requested slice normalizing to empty must return nil, not all diffs.
	if gotEmpty := filterDiffsByRequestedFiles(diffs, []string{"  ", "."}); len(gotEmpty) != 0 {
		t.Fatalf("expected empty result for invalid requested list, got %+v", gotEmpty)
	}

	for _, sensitive := range []string{
		".envrc", "prod.env", "infra/prod.tfvars", "infra/terraform.tfstate",
		".hoxi/tunnel.json", ".credentials.json", "oauth_creds.json",
		".docker/config.json", ".cargo/credentials.toml", ".azure/accessTokens.json",
		".config/gh/hosts.yml", "keys/id_dsa_prod",
	} {
		if !isSensitiveReviewFile(sensitive) {
			t.Errorf("expected %q to be classified sensitive", sensitive)
		}
	}
	for _, safe := range []string{"prod.example.env", "sample.template.env", "a/foo.go"} {
		if isSensitiveReviewFile(safe) {
			t.Errorf("expected %q not to be classified sensitive", safe)
		}
	}
}
