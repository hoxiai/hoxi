package delegation

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type stubBackend struct {
	mu          sync.Mutex
	unattended  bool
	canIsolate  map[string]bool
	workspaces  map[string]WorkspaceInfo
	sessions    map[string]SessionSnapshot
	created     []TargetSessionSpec
	started     []struct{ sessionID, prompt, mode, providerID, modelID string }
	updatedEvts []Delegation
	deletedEvts []string
	startErr    error
	nextID      int
}

func newStubBackend() *stubBackend {
	return &stubBackend{
		canIsolate: map[string]bool{"/ws/a": true, "/ws/b": true, "/ws/c": true},
		workspaces: map[string]WorkspaceInfo{
			"ws_a": {ID: "ws_a", Name: "Hoxi", Color: "#5EA0F7", PrimaryDir: "/ws/a", Surface: "code"},
			"ws_b": {ID: "ws_b", Name: "GoPanel", Color: "#34D399", PrimaryDir: "/ws/b", Surface: "code"},
			"ws_c": {ID: "ws_c", Name: "Billing", Color: "#F59E0B", PrimaryDir: "/ws/c", Surface: "code"},
			"ws_h": {ID: "ws_h", Name: "Hidden", PrimaryDir: "/ws/hidden", Hidden: true},
			"ws_z": {ID: "ws_z", Name: "Archived", PrimaryDir: "/ws/archived", Archived: true},
			"ws_w": {ID: "ws_w", Name: "Work", PrimaryDir: "/ws/work", Surface: "work"},
		},
		sessions: map[string]SessionSnapshot{
			"ses_a1": {
				Exists:     true,
				ID:         "ses_a1",
				ProjectID:  "ws_a",
				Directory:  "/ws/a",
				Title:      "Design tunnel header",
				Runtime:    "native",
				ProviderID: "openai",
				ModelID:    "gpt-5",
			},
		},
	}
}

func (b *stubBackend) ResolveWorkspace(projectID, directory string) (WorkspaceInfo, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if id := strings.TrimSpace(projectID); id != "" {
		if ws, ok := b.workspaces[id]; ok {
			return ws, true
		}
	}
	for _, ws := range b.workspaces {
		if sameDirPath(ws.PrimaryDir, directory) {
			return ws, true
		}
	}
	return WorkspaceInfo{}, false
}

func (b *stubBackend) InspectSession(sessionID string) SessionSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.sessions[sessionID]
}

func (b *stubBackend) IsUnattendedMode() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.unattended
}

func (b *stubBackend) CanIsolate(directory string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.canIsolate[directory]
}

func (b *stubBackend) CreateTargetSession(_ context.Context, spec TargetSessionSpec) (SessionSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.nextID++
	id := "ses_target_" + string(rune('0'+b.nextID))
	b.created = append(b.created, spec)
	wsID := ""
	for _, ws := range b.workspaces {
		if sameDirPath(ws.PrimaryDir, spec.Directory) {
			wsID = ws.ID
			break
		}
	}
	snap := SessionSnapshot{
		Exists:     true,
		ID:         id,
		ProjectID:  wsID,
		Directory:  spec.Directory,
		Title:      spec.Title,
		Runtime:    spec.Runtime,
		ProviderID: spec.ProviderID,
		ModelID:    spec.ModelID,
		Busy:       true,
	}
	b.sessions[id] = snap
	return snap, nil
}

func (b *stubBackend) StartTargetPrompt(_ context.Context, sessionID, prompt, mode, providerID, modelID string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.started = append(b.started, struct{ sessionID, prompt, mode, providerID, modelID string }{
		sessionID: sessionID, prompt: prompt, mode: mode, providerID: providerID, modelID: modelID,
	})
	return b.startErr
}

func (b *stubBackend) NotifyDelegationUpdated(d Delegation) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.updatedEvts = append(b.updatedEvts, d)
}

func (b *stubBackend) NotifyDelegationDeleted(id, _, _ string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.deletedEvts = append(b.deletedEvts, id)
}

func TestDelegationCreateLifecyclePersistenceAndHydration(t *testing.T) {
	storeDir := filepath.Join(t.TempDir(), "delegations")
	backend := newStubBackend()
	svc := NewService(backend, WithStore(NewStore(storeDir)))

	created, err := svc.Create(context.Background(), CreateRequest{
		SourceSessionID: "ses_a1",
		SourceMessageID: "msg_1",
		TargetProjectID: "ws_b",
		Title:           "Add X-Hoxi-Trace header",
		Prompt:          "Forward X-Hoxi-Trace through the tunnel proxy and add a unit test.",
		ContextNote:     "Hoxi now attaches X-Hoxi-Trace on loopback requests.",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if !strings.HasPrefix(created.ID, "del_") {
		t.Fatalf("unexpected ID %q", created.ID)
	}
	if created.SandboxMode != "worktree" {
		t.Fatalf("SandboxMode = %q, want worktree", created.SandboxMode)
	}
	if created.SourceWorkspaceName != "Hoxi" || created.TargetWorkspaceName != "GoPanel" {
		t.Fatalf("workspace names = %q -> %q", created.SourceWorkspaceName, created.TargetWorkspaceName)
	}
	if len(backend.started) != 1 || !strings.Contains(backend.started[0].prompt, "Delegated from workspace \"Hoxi\"") ||
		!strings.Contains(backend.started[0].prompt, "X-Hoxi-Trace") {
		t.Fatalf("unexpected started prompt: %+v", backend.started)
	}

	// Reload from disk into a fresh Service to verify atomic persistence.
	reloaded := NewService(backend, WithStore(NewStore(storeDir)))
	srcView := reloaded.ListForSession("ses_a1")
	if srcView.Incoming != nil || len(srcView.Outgoing) != 1 || srcView.Outgoing[0].ID != created.ID {
		t.Fatalf("unexpected source view after reload: %+v", srcView)
	}
	tgtView := reloaded.ListForSession(created.TargetSessionID)
	if tgtView.Incoming == nil || tgtView.Incoming.ID != created.ID || len(tgtView.Outgoing) != 0 {
		t.Fatalf("unexpected target view after reload: %+v", tgtView)
	}

	// Simulate target session asking a question (awaiting), then completing with a summary.
	backend.mu.Lock()
	snap := backend.sessions[created.TargetSessionID]
	snap.Busy = false
	snap.AwaitingReply = true
	snap.LastReply = "Should X-Hoxi-Trace also be logged?"
	backend.sessions[created.TargetSessionID] = snap
	backend.mu.Unlock()
	reloaded.OnSessionEvent(created.TargetSessionID)

	got, ok := reloaded.Get(created.ID)
	if !ok || got.Status != StatusAwaiting {
		t.Fatalf("expected awaiting status, got %+v", got)
	}

	backend.mu.Lock()
	snap = backend.sessions[created.TargetSessionID]
	snap.AwaitingReply = false
	snap.LastReply = "Added X-Hoxi-Trace forwarding in proxy.go and verified tests pass."
	snap.Title = "Forward X-Hoxi-Trace in proxy"
	backend.sessions[created.TargetSessionID] = snap
	backend.mu.Unlock()
	reloaded.OnSessionEvent(created.TargetSessionID)

	got, _ = reloaded.Get(created.ID)
	if got.Status != StatusCompleted || !strings.Contains(got.ResultSummary, "proxy.go") || got.TargetSessionTitle != "Forward X-Hoxi-Trace in proxy" {
		t.Fatalf("expected completed hydration, got %+v", got)
	}

	// Mark sent back, then verify a newer follow-up reply clears SentBackAt.
	marked, err := reloaded.MarkSentBack(created.ID)
	if err != nil || marked.SentBackAt == 0 {
		t.Fatalf("MarkSentBack failed: %+v, err=%v", marked, err)
	}
	backend.mu.Lock()
	snap = backend.sessions[created.TargetSessionID]
	snap.LastReply = "Follow-up: also added X-Hoxi-Trace to error responses."
	backend.sessions[created.TargetSessionID] = snap
	backend.mu.Unlock()
	reloaded.OnSessionEvent(created.TargetSessionID)
	got, _ = reloaded.Get(created.ID)
	if got.SentBackAt != 0 || !strings.Contains(got.ResultSummary, "error responses") {
		t.Fatalf("expected newer reply to clear SentBackAt and update summary, got %+v", got)
	}

	// Unlink delegation without deleting sessions.
	if err := reloaded.Delete(created.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, ok := reloaded.Get(created.ID); ok {
		t.Fatal("expected delegation to be removed")
	}
}

func TestDelegationSecurityAndBoundaryGuards(t *testing.T) {
	ctx := context.Background()

	t.Run("rejects unattended mode", func(t *testing.T) {
		b := newStubBackend()
		b.unattended = true
		svc := NewService(b)
		if _, err := svc.Create(ctx, CreateRequest{SourceSessionID: "ses_a1", TargetProjectID: "ws_b", Prompt: "do work"}); !errors.Is(err, ErrUnattendedForbidden) {
			t.Fatalf("err = %v, want ErrUnattendedForbidden", err)
		}
	})

	t.Run("rejects restricted and subagent source sessions", func(t *testing.T) {
		b := newStubBackend()
		b.sessions["ses_restricted"] = SessionSnapshot{Exists: true, ID: "ses_restricted", ProjectID: "ws_a", Directory: "/ws/a", Restricted: true}
		b.sessions["ses_sub"] = SessionSnapshot{Exists: true, ID: "ses_sub", ProjectID: "ws_a", Directory: "/ws/a", ParentID: "ses_a1"}
		svc := NewService(b)
		if _, err := svc.Create(ctx, CreateRequest{SourceSessionID: "ses_restricted", TargetProjectID: "ws_b", Prompt: "do work"}); !errors.Is(err, ErrRestrictedSession) {
			t.Fatalf("restricted err = %v, want ErrRestrictedSession", err)
		}
		if _, err := svc.Create(ctx, CreateRequest{SourceSessionID: "ses_sub", TargetProjectID: "ws_b", Prompt: "do work"}); !errors.Is(err, ErrRestrictedSession) {
			t.Fatalf("subagent err = %v, want ErrRestrictedSession", err)
		}
	})

	t.Run("rejects depth-2 nested delegation", func(t *testing.T) {
		b := newStubBackend()
		svc := NewService(b)
		first, err := svc.Create(ctx, CreateRequest{SourceSessionID: "ses_a1", TargetProjectID: "ws_b", Prompt: "step 1"})
		if err != nil {
			t.Fatalf("first Create failed: %v", err)
		}
		if _, err := svc.Create(ctx, CreateRequest{SourceSessionID: first.TargetSessionID, TargetProjectID: "ws_c", Prompt: "step 2"}); !errors.Is(err, ErrNestedDelegation) {
			t.Fatalf("nested err = %v, want ErrNestedDelegation", err)
		}
	})

	t.Run("rejects unregistered hidden archived work and same workspace targets", func(t *testing.T) {
		b := newStubBackend()
		svc := NewService(b)
		for _, tc := range []struct {
			name    string
			req     CreateRequest
			wantErr error
		}{
			{"unregistered", CreateRequest{SourceSessionID: "ses_a1", TargetDirectory: "/etc", Prompt: "x"}, ErrTargetWorkspaceNotFound},
			{"unknown projectID with valid dir", CreateRequest{SourceSessionID: "ses_a1", TargetProjectID: "ws_missing", TargetDirectory: "/ws/b", Prompt: "x"}, ErrTargetWorkspaceNotFound},
			{"hidden", CreateRequest{SourceSessionID: "ses_a1", TargetProjectID: "ws_h", Prompt: "x"}, ErrTargetWorkspaceNotFound},
			{"archived", CreateRequest{SourceSessionID: "ses_a1", TargetProjectID: "ws_z", Prompt: "x"}, ErrTargetWorkspaceNotFound},
			{"work surface", CreateRequest{SourceSessionID: "ses_a1", TargetProjectID: "ws_w", Prompt: "x"}, ErrTargetWorkspaceNotFound},
			{"same workspace", CreateRequest{SourceSessionID: "ses_a1", TargetProjectID: "ws_a", Prompt: "x"}, ErrSameWorkspace},
			{"invalid sandbox", CreateRequest{SourceSessionID: "ses_a1", TargetProjectID: "ws_b", SandboxMode: "docker", Prompt: "x"}, ErrInvalidSandboxMode},
		} {
			if _, err := svc.Create(ctx, tc.req); !errors.Is(err, tc.wantErr) {
				t.Errorf("%s: err = %v, want %v", tc.name, err, tc.wantErr)
			}
		}
	})
}

func TestDelegationHTTPRoutesAndCorruptBackup(t *testing.T) {
	storeDir := filepath.Join(t.TempDir(), "delegations")
	if err := os.MkdirAll(storeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	corruptPath := filepath.Join(storeDir, "del_corrupt.json")
	if err := os.WriteFile(corruptPath, []byte("{bad json"), 0o600); err != nil {
		t.Fatal(err)
	}

	b := newStubBackend()
	svc := NewService(b, WithStore(NewStore(storeDir)))
	if _, err := os.Stat(corruptPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected corrupt file to be backed up aside, stat err = %v", err)
	}

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	body, _ := json.Marshal(CreateRequest{
		SourceSessionID: "ses_a1",
		TargetProjectID: "ws_b",
		Prompt:          "Update panel route",
	})
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/delegations", bytes.NewReader(body)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /api/hoxi/delegations = %d (%s)", rec.Code, rec.Body.String())
	}
	var created Delegation
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/hoxi/delegations?session=ses_a1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET session delegations = %d", rec.Code)
	}
	var sessionView SessionDelegations
	if err := json.Unmarshal(rec.Body.Bytes(), &sessionView); err != nil {
		t.Fatal(err)
	}
	if len(sessionView.Outgoing) != 1 || sessionView.Outgoing[0].ID != created.ID {
		t.Fatalf("unexpected GET response: %+v", sessionView)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/hoxi/delegations/"+created.ID+"/mark-sent-back", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST mark-sent-back = %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/hoxi/delegations/"+created.ID, nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE delegation = %d", rec.Code)
	}
}

func TestDelegationRejectsWorkSourceAndAvoidsPersistenceRaces(t *testing.T) {
	ctx := context.Background()
	storeDir := filepath.Join(t.TempDir(), "delegations")
	b := newStubBackend()
	b.sessions["ses_work"] = SessionSnapshot{
		Exists:    true,
		ID:        "ses_work",
		ProjectID: "ws_w",
		Directory: "/ws/work",
		Surface:   "work",
	}
	svc := NewService(b, WithStore(NewStore(storeDir)))
	if _, err := svc.Create(ctx, CreateRequest{
		SourceSessionID: "ses_work",
		TargetProjectID: "ws_b",
		Prompt:          "escape work surface",
	}); !errors.Is(err, ErrRestrictedSession) {
		t.Fatalf("expected work surface source to fail with ErrRestrictedSession, got %v", err)
	}

	d, err := svc.Create(ctx, CreateRequest{
		SourceSessionID: "ses_a1",
		TargetProjectID: "ws_b",
		Prompt:          "check persistence",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	// Transition to completed with summary, mark sent back, then verify a
	// re-hydration with the same summary preserves SentBackAt.
	b.mu.Lock()
	snap := b.sessions[d.TargetSessionID]
	snap.Busy = false
	snap.LastReply = "Final summary"
	b.sessions[d.TargetSessionID] = snap
	b.mu.Unlock()

	marked, err := svc.MarkSentBack(d.ID)
	if err != nil || marked.SentBackAt == 0 {
		t.Fatalf("MarkSentBack failed: d=%+v err=%v", marked, err)
	}
	// Simulate concurrent hydration based on an older copy without SentBackAt.
	stale := marked
	stale.SentBackAt = 0
	b.mu.Lock()
	snap = b.sessions[d.TargetSessionID]
	snap.Title = "Renamed title"
	b.sessions[d.TargetSessionID] = snap
	b.mu.Unlock()
	got := svc.hydrateAndPersist(stale, false)
	if got.SentBackAt != marked.SentBackAt || got.TargetSessionTitle != "Renamed title" {
		t.Fatalf("expected hydrateAndPersist to preserve SentBackAt=%d and update title, got %+v", marked.SentBackAt, got)
	}

	// Delete must remove disk file and not be resurrected by stale saveAndNotify.
	if err := svc.Delete(d.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	svc.saveAndNotify(marked)
	if _, err := os.Stat(filepath.Join(storeDir, d.ID+".json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected deleted delegation file to stay absent, stat err=%v", err)
	}
}

func TestDelegationAbortedTargetMarksErrorInsteadOfCompleted(t *testing.T) {
	b := newStubBackend()
	svc := NewService(b)
	d, err := svc.Create(context.Background(), CreateRequest{
		SourceSessionID: "ses_a1",
		TargetProjectID: "ws_b",
		Prompt:          "run verification",
	})
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	b.mu.Lock()
	snap := b.sessions[d.TargetSessionID]
	snap.Busy = false
	snap.LastReply = "partial progress before stop"
	snap.LastError = "target session was stopped before completion"
	b.sessions[d.TargetSessionID] = snap
	b.mu.Unlock()

	svc.OnSessionEvent(d.TargetSessionID)
	got, ok := svc.Get(d.ID)
	if !ok || got.Status != StatusError || got.CompletedAt != 0 || !strings.Contains(got.Error, "stopped") {
		t.Fatalf("aborted target session must mark delegation error with CompletedAt=0, got %+v", got)
	}
}
