package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/delegation"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/workspace"
)

func saveTestWorkspaceProfile(t *testing.T, store *workspace.Store, name, color, dir string) string {
	t.Helper()
	mux := http.NewServeMux()
	store.RegisterRoutes(mux)
	body, err := json.Marshal(map[string]any{
		"name":  name,
		"color": color,
		"folders": []map[string]any{
			{"path": dir, "isPrimary": true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/workspaces", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("save workspace %s failed: %d %s", name, rec.Code, rec.Body.String())
	}
	var saved struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &saved); err != nil || saved.ID == "" {
		t.Fatalf("decode saved workspace: %v (%s)", err, rec.Body.String())
	}
	return saved.ID
}

type noopPromptDelegationBackend struct {
	delegationBackend
	startedPrompts []string
}

func (b *noopPromptDelegationBackend) StartTargetPrompt(_ context.Context, _ string, prompt, _, _, _ string) error {
	b.startedPrompts = append(b.startedPrompts, prompt)
	return nil
}

func TestGatewayDelegationEndToEndAndIsolation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	repoA := initCommittedGitRepo(t, filepath.Join(base, "hoxi"), "main.go", "package main\n")
	repoB := initCommittedGitRepo(t, filepath.Join(base, "gopanel"), "panel.go", "package panel\n")
	repoC := initCommittedGitRepo(t, filepath.Join(base, "billing"), "billing.go", "package billing\n")

	wsStore := workspace.NewStore("")
	wsAID := saveTestWorkspaceProfile(t, wsStore, "Hoxi", "#5EA0F7", repoA)
	wsBID := saveTestWorkspaceProfile(t, wsStore, "GoPanel", "#34D399", repoB)
	wsCID := saveTestWorkspaceProfile(t, wsStore, "Billing", "#F59E0B", repoC)

	runnerSvc := runner.NewService(repoA, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	runnerSvc.SetProjectResolver(wsStore)

	backend := &noopPromptDelegationBackend{
		delegationBackend: delegationBackend{
			runner:     runnerSvc,
			workspaces: wsStore,
		},
	}
	delSvc := delegation.NewService(backend, delegation.WithStore(delegation.NewStore(filepath.Join(t.TempDir(), "delegations"))))
	runnerSvc.SetSessionLifecycleObserver(func(sessionID, _ string) {
		delSvc.OnSessionEvent(sessionID)
	})

	ctx := context.Background()
	srcInfo, _, err := runnerSvc.CreateConversation(ctx, runner.CreateSessionRequest{
		Title:       "Hoxi Tunnel Header",
		Directory:   repoA,
		Runtime:     string(runner.RuntimeNative),
		SandboxMode: "local",
	}, repoA)
	if err != nil {
		t.Fatalf("create source session: %v", err)
	}

	// 1. Happy path: create cross-workspace delegation from Hoxi -> GoPanel.
	created, err := delSvc.Create(ctx, delegation.CreateRequest{
		SourceSessionID: srcInfo.ID,
		TargetProjectID: wsBID,
		Title:           "Forward trace header in GoPanel",
		Prompt:          "Forward X-Hoxi-Trace in tunnel handler.",
		ContextNote:     "Header format is UUIDv4.",
	})
	if err != nil {
		t.Fatalf("delegation Create failed: %v", err)
	}
	if created.SourceProjectID != wsAID || created.TargetProjectID != wsBID {
		t.Fatalf("project IDs = %q -> %q, want %q -> %q", created.SourceProjectID, created.TargetProjectID, wsAID, wsBID)
	}
	if created.SandboxMode != "worktree" {
		t.Fatalf("SandboxMode = %q, want worktree", created.SandboxMode)
	}
	targetRec, ok := runnerSvc.Store().Get(created.TargetSessionID)
	if !ok {
		t.Fatalf("target session %q missing from runner store", created.TargetSessionID)
	}
	if targetRec.ProjectID != wsBID {
		t.Fatalf("target session ProjectID = %q, want %q", targetRec.ProjectID, wsBID)
	}
	if targetRec.ParentID != "" {
		t.Fatalf("target session must be an independent root session, got ParentID=%q", targetRec.ParentID)
	}
	if !strings.Contains(targetRec.WorktreePath, filepath.Join(".hoxi", "worktrees")) {
		t.Fatalf("expected target session to run in its own isolated worktree, got %q", targetRec.WorktreePath)
	}
	if len(backend.startedPrompts) != 1 || !strings.Contains(backend.startedPrompts[0], "Header format is UUIDv4.") {
		t.Fatalf("unexpected started prompt: %+v", backend.startedPrompts)
	}

	// 2. Depth-1 guard: target session in GoPanel cannot chain-delegate to Billing.
	if _, err := delSvc.Create(ctx, delegation.CreateRequest{
		SourceSessionID: created.TargetSessionID,
		TargetProjectID: wsCID,
		Prompt:          "Chain delegate to Billing",
	}); !errors.Is(err, delegation.ErrNestedDelegation) {
		t.Fatalf("nested delegation err = %v, want ErrNestedDelegation", err)
	}

	// 3. Restricted session (path-scoped) cannot delegate across workspaces.
	restrictedInfo, _, err := runnerSvc.CreateConversation(ctx, runner.CreateSessionRequest{
		Title:         "Scoped Session",
		Directory:     repoA,
		Runtime:       string(runner.RuntimeNative),
		SandboxMode:   "local",
		WritablePaths: []string{"main.go"},
	}, repoA)
	if err != nil {
		t.Fatalf("create restricted session: %v", err)
	}
	if _, err := delSvc.Create(ctx, delegation.CreateRequest{
		SourceSessionID: restrictedInfo.ID,
		TargetProjectID: wsBID,
		Prompt:          "Should be blocked",
	}); !errors.Is(err, delegation.ErrRestrictedSession) {
		t.Fatalf("restricted delegation err = %v, want ErrRestrictedSession", err)
	}

	// 4. Unattended mode blocks cross-workspace delegation.
	if _, err := runnerSvc.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: runner.ApprovalModeUnattended}); err != nil {
		t.Fatalf("UpdateApprovalPolicy failed: %v", err)
	}
	if _, err := delSvc.Create(ctx, delegation.CreateRequest{
		SourceSessionID: srcInfo.ID,
		TargetProjectID: wsCID,
		Prompt:          "Blocked in unattended mode",
	}); !errors.Is(err, delegation.ErrUnattendedForbidden) {
		t.Fatalf("unattended delegation err = %v, want ErrUnattendedForbidden", err)
	}
}
