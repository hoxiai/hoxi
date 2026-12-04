package runner

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveDelegatedSubagentValidationAndPolicy(t *testing.T) {
	dir := t.TempDir()
	hoxiAgentsDir := filepath.Join(dir, ".hoxi", "agents")
	if err := os.MkdirAll(hoxiAgentsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	customMD := `---
description: Security auditor subagent
mode: subagent
model: openai/gpt-5.4-mini
permission:
  edit: deny
---
Audit changes for security bugs.
`
	if err := os.WriteFile(filepath.Join(hoxiAgentsDir, "sec-audit.md"), []byte(customMD), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Built-in subagent resolves with leading @ stripped.
	got, status, err := resolveDelegatedSubagent(dir, "build", "@review", string(RuntimeNative))
	if err != nil || status != 0 || got.ID == "" {
		t.Fatalf("expected @review to resolve, got=%+v status=%d err=%v", got, status, err)
	}
	if got.ID != "review" || !got.ReadOnly {
		t.Fatalf("unexpected review subagent: %+v", got)
	}

	// 2. Plan mode enforces effective read-only even for write-capable subagents.
	gotPlan, status, err := resolveDelegatedSubagent(dir, "plan", "general", string(RuntimeNative))
	if err != nil || status != 0 || gotPlan.ID == "" {
		t.Fatalf("expected general in plan mode to resolve, got=%+v status=%d err=%v", gotPlan, status, err)
	}
	if !gotPlan.ReadOnly {
		t.Fatalf("expected general delegated from plan mode to be read-only: %+v", gotPlan)
	}

	// 3. Project .hoxi/agents/*.md subagent resolves with dedicated model & readOnly.
	gotCustom, status, err := resolveDelegatedSubagent(dir, "build", "sec-audit", string(RuntimeNative))
	if err != nil || status != 0 || gotCustom.ID == "" {
		t.Fatalf("expected project sec-audit to resolve, got=%+v status=%d err=%v", gotCustom, status, err)
	}
	if gotCustom.ID != "sec-audit" || !gotCustom.ReadOnly || gotCustom.Model != "openai/gpt-5.4-mini" {
		t.Fatalf("unexpected project subagent: %+v", gotCustom)
	}

	// 4. External CLI runtime rejected fail-closed with 400.
	if _, status, err := resolveDelegatedSubagent(dir, "build", "review", string(RuntimeClaudeCode)); err == nil || status != http.StatusBadRequest {
		t.Fatalf("expected 400 for external CLI runtime, got status=%d err=%v", status, err)
	}

	// 5. Unknown subagent rejected with 400.
	if _, status, err := resolveDelegatedSubagent(dir, "build", "nonexistent-agent", string(RuntimeNative)); err == nil || status != http.StatusBadRequest {
		t.Fatalf("expected 400 for unknown subagent, got status=%d err=%v", status, err)
	}

	// 6. Primary-only agent rejected with 400.
	if _, status, err := resolveDelegatedSubagent(dir, "build", "build", string(RuntimeNative)); err == nil || status != http.StatusBadRequest {
		t.Fatalf("expected 400 for primary-only agent, got status=%d err=%v", status, err)
	}

	// 7. Disabled subagent & permission.task deny policy rejected fail-closed.
	hoxiModelsPath := filepath.Join(dir, ".hoxi", "models.json")
	cfgJSON := `{
		"agent": {
			"scout": { "disable": true },
			"build": { "permission": { "task": { "*": "deny", "review": "allow" } } }
		}
	}`
	if err := os.WriteFile(hoxiModelsPath, []byte(cfgJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, status, err := resolveDelegatedSubagent(dir, "build", "scout", string(RuntimeNative)); err == nil || status != http.StatusBadRequest {
		t.Fatalf("expected 400 for disabled subagent, got status=%d err=%v", status, err)
	}
	if _, status, err := resolveDelegatedSubagent(dir, "build", "explore", string(RuntimeNative)); err == nil || status != http.StatusForbidden {
		t.Fatalf("expected 403 when permission.task denies target subagent, got status=%d err=%v", status, err)
	}
	if gotAllowed, status, err := resolveDelegatedSubagent(dir, "build", "review", string(RuntimeNative)); err != nil || status != 0 || gotAllowed.ID != "review" {
		t.Fatalf("expected allowlisted review to pass, got=%+v status=%d err=%v", gotAllowed, status, err)
	}
}

func TestDelegatedSubagentMetadataAndDirective(t *testing.T) {
	sub := &ResolvedDelegatedSubagent{
		ID:       "review",
		ReadOnly: true,
		Model:    "openai/gpt-5.4-mini",
	}

	storedIn := []MessagePart{{ID: "prt_1", SessionID: "ses_1", MessageID: "msg_1", Type: "text", Text: "Audit the auth middleware"}}
	deliveryIn := []MessagePart{{ID: "prt_1", SessionID: "ses_1", MessageID: "msg_1", Type: "text", Text: "Audit the auth middleware"}}
	storedOut, deliveryOut := applyDelegatedSubagentToTurnParts("ses_1", "msg_1", 1000, 1, "Audit the auth middleware", sub, true, storedIn, deliveryIn)
	if len(storedOut) != 1 || storedOut[0].Text != "Audit the auth middleware" {
		t.Fatalf("visible user text must remain clean without XML injection: %+v", storedOut)
	}
	meta, ok := storedOut[0].Metadata["hoxiSubagent"].(map[string]interface{})
	if !ok || meta["id"] != "review" || meta["readOnly"] != true || meta["model"] != "openai/gpt-5.4-mini" {
		t.Fatalf("unexpected hoxiSubagent metadata: %+v", storedOut[0].Metadata)
	}
	if len(deliveryOut) != 1 || !strings.Contains(deliveryOut[0].Text, "<hoxi_delegated_subagent") || !strings.Contains(deliveryOut[0].Text, "Audit the auth middleware") {
		t.Fatalf("expected delivery part to include directive + user text: %+v", deliveryOut)
	}

	// File-only prompt receives a carrier text part with metadata.
	fileStored, _ := applyDelegatedSubagentToTurnParts(
		"ses_1", "msg_2", 1000, 2, "", sub, false,
		[]MessagePart{{ID: "prt_f", Type: "file", Filename: "diff.patch"}},
		[]MessagePart{{ID: "prt_f", Type: "file", Filename: "diff.patch"}},
	)
	if len(fileStored) != 2 || fileStored[0].Type != "text" || fileStored[0].Metadata["hoxiSubagent"] == nil {
		t.Fatalf("expected file-only turn to include metadata carrier part: %+v", fileStored)
	}

	directive := formatDelegatedSubagentDirective(*sub)
	if !strings.Contains(directive, `<hoxi_delegated_subagent name="review"`) ||
		!strings.Contains(directive, `subagent_type="review"`) {
		t.Fatalf("unexpected directive: %q", directive)
	}
}

func TestPromptRequestDigestIncludesSubagent(t *testing.T) {
	base := PromptRequest{
		Agent: "build",
		Parts: []MessagePart{{Type: "text", Text: "Check auth"}},
	}
	withReview := base
	withReview.Subagent = "review"
	withExplore := base
	withExplore.Subagent = "explore"

	dBase := PromptRequestDigest("/repo", base)
	dReview := PromptRequestDigest("/repo", withReview)
	dExplore := PromptRequestDigest("/repo", withExplore)
	if dBase == dReview || dReview == dExplore || dBase == dExplore {
		t.Fatalf("expected distinct digests for different subagent targets: base=%s review=%s explore=%s", dBase, dReview, dExplore)
	}
}

func TestSessionAgentPersistedInConversationAndSessionInfo(t *testing.T) {
	dir := t.TempDir()
	svc := NewService(dir, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))

	info, _, err := svc.CreateConversation(context.Background(), CreateSessionRequest{
		Title:     "Review auth changes",
		Directory: dir,
		Runtime:   string(RuntimeNative),
		Mode:      "review",
		Agent:     "review",
	}, dir)
	if err != nil {
		t.Fatalf("CreateConversation: %v", err)
	}
	if info.Agent != "review" {
		t.Fatalf("SessionInfo.Agent = %q, want review", info.Agent)
	}
	rec, ok := svc.Store().Get(info.ID)
	if !ok || rec.Agent != "review" {
		t.Fatalf("persisted SessionRecord.Agent = %q (ok=%v), want review", rec.Agent, ok)
	}
}

func TestResolveDelegatedSubagentMalformedHoxiJSONFailsClosed(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "hoxi.json"), []byte("{not valid json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, status, err := resolveDelegatedSubagent(dir, "build", "review", string(RuntimeNative)); err == nil || status != http.StatusBadRequest {
		t.Fatalf("expected 400 fail-closed on malformed hoxi.json, got status=%d err=%v", status, err)
	}
}

func TestApplyUserSubagentOverrideStripsDirectiveAndPreservesSkillMetadata(t *testing.T) {
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	sub := ResolvedDelegatedSubagent{
		ID:       "review",
		ReadOnly: true,
		Model:    "openai/gpt-5.4-mini",
	}
	injected := formatDelegatedSubagentDirective(sub) + "\n\nAudit auth handler"

	// 1. Cached override restores clean text and merges hoxiSubagent alongside hoxiSkill.
	svc.recordUserSubagentOverride("msg_cached", "Audit auth handler", &sub)
	partCached := MessagePart{
		ID:        "prt_1",
		MessageID: "msg_cached",
		Type:      "text",
		Text:      injected,
		Metadata:  map[string]interface{}{"hoxiSkill": map[string]interface{}{"name": "sec"}},
	}
	svc.applyUserSubagentOverride("ses_1", &partCached)
	if partCached.Text != "Audit auth handler" {
		t.Fatalf("expected clean user text after cached override, got %q", partCached.Text)
	}
	if _, ok := partCached.Metadata["hoxiSkill"]; !ok {
		t.Fatalf("expected existing hoxiSkill metadata preserved, got %+v", partCached.Metadata)
	}
	meta, ok := partCached.Metadata["hoxiSubagent"].(map[string]interface{})
	if !ok || meta["id"] != "review" || meta["readOnly"] != true {
		t.Fatalf("unexpected hoxiSubagent metadata: %+v", partCached.Metadata)
	}

	// 2. Evicted/restarted cache defensively strips XML directive without leaking XML.
	partFallback := MessagePart{
		ID:        "prt_2",
		MessageID: "msg_uncached",
		Type:      "text",
		Text:      injected,
	}
	svc.applyUserSubagentOverride("ses_1", &partFallback)
	if partFallback.Text != "Audit auth handler" {
		t.Fatalf("expected defensive directive strip on uncached message, got %q", partFallback.Text)
	}
	if strings.Contains(partFallback.Text, "<hoxi_delegated_subagent") {
		t.Fatalf("directive leaked into visible message text: %q", partFallback.Text)
	}
}
