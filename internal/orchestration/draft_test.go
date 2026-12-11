package orchestration

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/hoxiai/hoxi/internal/llm"
)

type draftLLM struct {
	text       string
	noEndpoint bool
	calls      int
}

func (f *draftLLM) Resolve(providerID, modelID, baseURL, npm string) llm.Target {
	return llm.Target{ProviderID: providerID, ModelID: modelID, HasEndpoint: !f.noEndpoint}
}

func (f *draftLLM) Complete(_ context.Context, target llm.Target, _ llm.Request) (string, error) {
	f.calls++
	if !target.Ready() {
		return "", llm.ErrUnavailable
	}
	return f.text, nil
}

func postDraft(t *testing.T, svc *Service, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if err := json.NewEncoder(&buf).Encode(body); err != nil {
		t.Fatalf("encode draft request: %v", err)
	}
	rec := httptest.NewRecorder()
	svc.HandleDraft(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/orchestration/draft", &buf))
	return rec
}

func TestDraftNormalizesModelPlanWithoutStartingIt(t *testing.T) {
	client := &draftLLM{text: "```json\n" + `{
		"title": "Shipping flow",
		"tasks": [
			{"id": "API Work", "title": "  Shipping\nAPI endpoints ", "prompt": "Implement the shipping API", "dependsOn": []},
			{"id": "UI work", "prompt": "Build the shipping UI", "dependsOn": ["API Work", "ghost", "UI work"]}
		]
	}` + "\n```"}
	svc := NewService(nil, WithLLM(client))
	rec := postDraft(t, svc, draftRequest{
		Directory: "/tmp/project", Goal: "Ship shipping", ProviderID: "p", ModelID: "m",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("unexpected status %d: %s", rec.Code, rec.Body.String())
	}
	var draft PlanRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatalf("decode draft: %v", err)
	}
	if draft.Title != "Shipping flow" || draft.Provider != "p" || draft.Model != "m" || draft.Mode != "build" {
		t.Fatalf("unexpected draft metadata: %+v", draft)
	}
	if len(draft.Tasks) != 2 {
		t.Fatalf("expected 2 tasks, got %+v", draft.Tasks)
	}
	if draft.Tasks[0].ID != "api-work" || draft.Tasks[1].ID != "ui-work" {
		t.Fatalf("task ids were not sanitized: %+v", draft.Tasks)
	}
	if draft.Tasks[0].Title != "Shipping API endpoints" || draft.Tasks[1].Title != "" {
		t.Fatalf("task titles were not normalized: %+v", draft.Tasks)
	}
	deps := draft.Tasks[1].DependsOn
	if len(deps) != 1 || deps[0] != "api-work" {
		t.Fatalf("dependencies were not remapped: %+v", deps)
	}
	if plans := svc.List(""); len(plans) != 0 {
		t.Fatalf("drafting must not start a plan: %+v", plans)
	}
}

func TestDraftRejectsUnavailableModel(t *testing.T) {
	client := &draftLLM{text: "{}", noEndpoint: true}
	svc := NewService(nil, WithLLM(client))
	rec := postDraft(t, svc, draftRequest{Directory: "/tmp/project", Goal: "Do work", ProviderID: "p", ModelID: "m"})
	if rec.Code != http.StatusBadRequest || client.calls != 0 {
		t.Fatalf("unreachable model must be rejected before calling it: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDraftRejectsNonJSONAnswer(t *testing.T) {
	svc := NewService(nil, WithLLM(&draftLLM{text: "I would start by reading the files."}))
	rec := postDraft(t, svc, draftRequest{Directory: "/tmp/project", Goal: "Do work", ProviderID: "p", ModelID: "m"})
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("non-JSON answer should fail the draft: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDraftRequiresGoal(t *testing.T) {
	svc := NewService(nil, WithLLM(&draftLLM{text: "{}"}))
	rec := postDraft(t, svc, draftRequest{Directory: "/tmp/project", Goal: "   ", ProviderID: "p", ModelID: "m"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("empty goal should be rejected: %d", rec.Code)
	}
}

func TestCreatePreservesTaskTitleAndUsesItForSessionTitle(t *testing.T) {
	dir := t.TempDir()
	sessions := newFakeSessions(true)
	svc := NewService(sessions)
	created, err := svc.Create(PlanRequest{
		Directory:   dir,
		Title:       "GoPanel 收口",
		Concurrency: 2,
		Tasks: []TaskSpec{
			{ID: "task-1", Title: "  gp-agent\t跨平台收口  ", Prompt: "Fix cross-platform issues"},
			{ID: "task-2", Prompt: "Fallback to task id"},
		},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if created.Tasks[0].Title != "gp-agent 跨平台收口" || created.Tasks[1].Title != "" {
		t.Fatalf("unexpected task titles on plan: %+v", created.Tasks)
	}
	done := waitTerminal(t, svc, created.ID)
	if done.Status != StatusSucceeded {
		t.Fatalf("expected succeeded plan, got %+v", done)
	}
	sessions.mu.Lock()
	defer sessions.mu.Unlock()
	if len(sessions.created) != 2 {
		t.Fatalf("expected 2 created sessions, got %d", len(sessions.created))
	}
	titles := map[string]bool{}
	for _, req := range sessions.created {
		titles[req.Title] = true
	}
	wantTitled := "Convoy · " + created.ID + " · gp-agent 跨平台收口"
	wantFallback := "Convoy · " + created.ID + " · task-2"
	if !titles[wantTitled] || !titles[wantFallback] {
		t.Fatalf("unexpected child session titles: %+v", sessions.created)
	}
}

func TestDraftAndCreatePreserveTaskAgent(t *testing.T) {
	client := &draftLLM{text: `{
		"title": "Audit and fix",
		"tasks": [
			{"id": "audit", "title": "Audit", "agent": "@review", "prompt": "Audit auth"},
			{"id": "fix", "title": "Fix", "agent": "../invalid", "prompt": "Fix bug", "dependsOn": ["audit"]}
		]
	}`}
	dir := t.TempDir()
	sessions := newFakeSessions(true)
	svc := NewService(sessions, WithLLM(client))
	rec := postDraft(t, svc, draftRequest{
		Directory: dir, Goal: "Audit and fix", ProviderID: "p", ModelID: "m",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("draft status %d: %s", rec.Code, rec.Body.String())
	}
	var draft PlanRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatalf("decode draft: %v", err)
	}
	if draft.Tasks[0].Agent != "review" {
		t.Fatalf("expected audit task agent=review, got %q", draft.Tasks[0].Agent)
	}
	if draft.Tasks[1].Agent != "" {
		t.Fatalf("expected invalid agent to be dropped from draft, got %q", draft.Tasks[1].Agent)
	}

	created, err := svc.Create(draft)
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	done := waitTerminal(t, svc, created.ID)
	if done.Status != StatusSucceeded {
		t.Fatalf("expected succeeded plan, got %+v", done)
	}
	if done.Tasks[0].Agent != "review" {
		t.Fatalf("expected TaskState.Agent=review, got %q", done.Tasks[0].Agent)
	}
	sessions.mu.Lock()
	defer sessions.mu.Unlock()
	byAgent := map[string]SessionRequest{}
	for _, req := range sessions.created {
		byAgent[req.Agent] = req
	}
	if req, ok := byAgent["review"]; !ok || req.Mode != "review" {
		t.Fatalf("expected convoy session created with Agent=review and Mode=review, got %+v", sessions.created)
	}
}

func TestDraftPreservesValidTargetPathsAndDropsEscapingPaths(t *testing.T) {
	dir := t.TempDir()
	absDoc := filepath.Join(dir, "docs", "guide.md")
	absDocJSON, err := json.Marshal(absDoc)
	if err != nil {
		t.Fatal(err)
	}
	client := &draftLLM{text: `{
		"title": "Nested repo update",
		"tasks": [
			{
				"id": "editor",
				"title": "Update editor",
				"directory": "./modules/team/apps/editor",
				"targetPaths": ["modules/team/apps/editor/entry.txt", ` + string(absDocJSON) + `, "../escape.txt", "  "],
				"prompt": "Update entry.txt"
			}
		]
	}`}
	svc := NewService(newFakeSessions(true), WithLLM(client))
	rec := postDraft(t, svc, draftRequest{
		Directory: dir, Goal: "Update editor", ProviderID: "p", ModelID: "m",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("draft status %d: %s", rec.Code, rec.Body.String())
	}
	var draft PlanRequest
	if err := json.Unmarshal(rec.Body.Bytes(), &draft); err != nil {
		t.Fatalf("decode draft: %v", err)
	}
	if got := draft.Tasks[0].Directory; got != "modules/team/apps/editor" {
		t.Fatalf("task directory = %q, want modules/team/apps/editor", got)
	}
	if len(draft.Tasks[0].TargetPaths) != 2 ||
		draft.Tasks[0].TargetPaths[0] != "modules/team/apps/editor/entry.txt" ||
		draft.Tasks[0].TargetPaths[1] != "docs/guide.md" {
		t.Fatalf("task targetPaths = %v", draft.Tasks[0].TargetPaths)
	}
	prompt := draftPrompt("Update nested repo", "en-US", 4)
	for _, want := range []string{`"directory":""`, `"targetPaths":[]`, "nested repository"} {
		if !bytes.Contains([]byte(prompt), []byte(want)) {
			t.Fatalf("draftPrompt missing unified scope guidance %q", want)
		}
	}
}
