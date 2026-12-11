package gateway

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/orchestration"
	"github.com/hoxiai/hoxi/internal/runner"
)

func TestConvoyJSONCConfigEnforcesDenyAndPreventsCrossProviderModelLeak(t *testing.T) {
	repo := t.TempDir()
	convoyTestGit(t, repo, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "app.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	convoyTestGit(t, repo, "add", ".")
	convoyTestGit(t, repo, "commit", "-q", "-m", "init")

	// Write a JSONC project .hoxi/models.json with comments + trailing comma denying @explore.
	if err := os.MkdirAll(filepath.Join(repo, ".hoxi"), 0o755); err != nil {
		t.Fatal(err)
	}
	jsonc := `{
		// Comment must be parsed via JSONC sanitizer (never fail-open!)
		"permission": {
			"task": {
				"explore": "deny",
			},
		},
	}`
	if err := os.WriteFile(filepath.Join(repo, ".hoxi", "models.json"), []byte(jsonc), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := runner.NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	backend := convoySessions{runner: svc}

	// 1. Delegating @explore must be denied even though models.json uses JSONC comments/trailing commas.
	_, err := backend.Create(context.Background(), orchestration.SessionRequest{
		Directory: repo,
		Title:     "Convoy · denied explore",
		Agent:     "explore",
		PlanMode:  "build",
	})
	if err == nil || !strings.Contains(err.Error(), "denied") {
		t.Fatalf("expected JSONC permission.task deny for @explore, got err=%v", err)
	}

	// 2. Explicit different provider with empty model must NOT inherit parent's unrelated modelID,
	//    nor route an API provider back into parent's external CLI runtime.
	parent, _, err := svc.CreateConversation(context.Background(), runner.CreateSessionRequest{
		Title:       "Parent Claude CLI",
		Directory:   repo,
		Runtime:     string(runner.RuntimeClaudeCode),
		Mode:        "build",
		ProviderID:  "claude-code",
		ModelID:     "claude-sonnet-4-6",
		SandboxMode: "local",
	}, repo)
	if err != nil {
		t.Fatal(err)
	}
	childID, err := backend.Create(context.Background(), orchestration.SessionRequest{
		Directory:       repo,
		ParentSessionID: parent.ID,
		Title:           "Convoy · openai override",
		Provider:        "openai",
		Model:           "",
		Isolated:        true,
	})
	if err != nil {
		t.Fatalf("Create with explicit API provider override failed: %v", err)
	}
	childRec, ok := svc.Store().Get(childID)
	if !ok {
		t.Fatal("missing child session record")
	}
	if childRec.ModelID == "claude-sonnet-4-6" {
		t.Fatalf("cross-provider model leak: child with provider=openai inherited parent's %q", childRec.ModelID)
	}
	if childRec.Runtime == string(runner.RuntimeClaudeCode) {
		t.Fatalf("API provider override was wrongly routed into parent CLI runtime %q", childRec.Runtime)
	}
}
