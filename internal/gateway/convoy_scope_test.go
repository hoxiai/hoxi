package gateway

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/hoxiai/hoxi/internal/orchestration"
	"github.com/hoxiai/hoxi/internal/runner"
)

func TestGatewayConvoyScopeClassificationAndRecovery(t *testing.T) {
	base := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(base); err == nil {
		base = resolved
	}
	repoHoxi := initCommittedGitRepo(t, filepath.Join(base, "hoxi"), "main.go", "package main\n")
	repoPeer := initCommittedGitRepo(t, filepath.Join(base, "billing"), "app.go", "package billing\n")
	peerSub := filepath.Join(repoPeer, "internal", "auth")
	if err := os.MkdirAll(peerSub, 0o755); err != nil {
		t.Fatal(err)
	}
	fakeSSH := filepath.Join(base, ".ssh")
	if err := os.MkdirAll(fakeSSH, 0o755); err != nil {
		t.Fatal(err)
	}

	resolver := &stubConvoyWorkspaceResolver{
		byDir: map[string]string{
			canonPathKey(repoHoxi): "ws_hoxi",
		},
		rootsBy: map[string][]string{
			"ws_hoxi": {repoHoxi},
		},
	}
	svc := runner.NewService(repoHoxi, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.SetProjectResolver(resolver)
	backend := convoySessions{runner: svc, workspaces: resolver}
	orch := orchestration.NewService(backend)
	defer orch.Close(0)

	ctx := context.Background()
	parentInfo, _, err := svc.CreateConversation(ctx, runner.CreateSessionRequest{
		Title:       "Main",
		Directory:   repoHoxi,
		Runtime:     string(runner.RuntimeNative),
		SandboxMode: "local",
	}, repoHoxi)
	if err != nil {
		t.Fatalf("create parent: %v", err)
	}

	// 1. Unconfigured external repo subdirectory -> outside_workspace with SuggestedRoot = repoPeer.
	_, err = orch.Create(orchestration.PlanRequest{
		Directory:       repoHoxi,
		ParentSessionID: parentInfo.ID,
		Tasks: []orchestration.TaskSpec{
			{ID: "billing-audit", Directory: peerSub, Prompt: "Audit billing"},
		},
	})
	var scopeErr *orchestration.ScopeError
	if !errors.As(err, &scopeErr) {
		t.Fatalf("expected *orchestration.ScopeError, got %T: %v", err, err)
	}
	if scopeErr.Code != orchestration.ScopeErrorOutsideWorkspace || scopeErr.SuggestedRoot != repoPeer {
		t.Fatalf("got code=%q suggestedRoot=%q, want outside_workspace / %q", scopeErr.Code, scopeErr.SuggestedRoot, repoPeer)
	}

	// 2. Sensitive path (.ssh) is always forbidden_path with no SuggestedRoot.
	_, err = orch.Create(orchestration.PlanRequest{
		Directory:       repoHoxi,
		ParentSessionID: parentInfo.ID,
		Tasks:           []orchestration.TaskSpec{{ID: "ssh-bad", Directory: fakeSSH, Prompt: "Read ssh"}},
	})
	scopeErr = nil
	if !errors.As(err, &scopeErr) || scopeErr.Code != orchestration.ScopeErrorForbiddenPath || scopeErr.SuggestedRoot != "" {
		t.Fatalf("sensitive path got %+v (err=%v)", scopeErr, err)
	}

	// 3. Restricted parent session (CommandSandbox) returns restricted_session even when folder is added.
	restrictedParent, _, err := svc.CreateConversation(ctx, runner.CreateSessionRequest{
		Title:          "Restricted",
		Directory:      repoHoxi,
		Runtime:        string(runner.RuntimeNative),
		SandboxMode:    "local",
		CommandSandbox: true,
	}, repoHoxi)
	if err != nil {
		t.Fatalf("create restricted parent: %v", err)
	}
	_, err = orch.Create(orchestration.PlanRequest{
		Directory:       repoHoxi,
		ParentSessionID: restrictedParent.ID,
		Tasks:           []orchestration.TaskSpec{{ID: "billing-r", Directory: repoPeer, Prompt: "Audit"}},
	})
	scopeErr = nil
	if !errors.As(err, &scopeErr) || scopeErr.Code != orchestration.ScopeErrorRestrictedSession || scopeErr.SuggestedRoot != "" {
		t.Fatalf("restricted session got %+v (err=%v)", scopeErr, err)
	}

	// 4. Unattended mode returns unattended_cross_root even after adding repoPeer to the workspace.
	resolver.rootsBy["ws_hoxi"] = []string{repoHoxi, repoPeer}
	if _, err := svc.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: runner.ApprovalModeUnattended}); err != nil {
		t.Fatalf("enable unattended: %v", err)
	}
	_, err = orch.Create(orchestration.PlanRequest{
		Directory:       repoHoxi,
		ParentSessionID: parentInfo.ID,
		Tasks:           []orchestration.TaskSpec{{ID: "billing-u", Directory: repoPeer, Prompt: "Audit"}},
	})
	scopeErr = nil
	if !errors.As(err, &scopeErr) || scopeErr.Code != orchestration.ScopeErrorUnattendedCrossRoot || scopeErr.SuggestedRoot != "" {
		t.Fatalf("unattended mode got %+v (err=%v)", scopeErr, err)
	}
}
