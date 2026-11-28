package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSessionSummarizeForwardsToOpenCodeAndRefreshesTurns(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	var mu sync.Mutex
	var summarizeBody map[string]string
	summarized := false

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, password, _ := r.BasicAuth()
		if user != "opencode" || password != "secret" {
			t.Error("missing daemon auth")
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/session/ses_upstream/summarize":
			_ = json.NewDecoder(r.Body).Decode(&summarizeBody)
			summarized = true
			writeJSON(w, http.StatusOK, true)
		case r.Method == http.MethodGet && r.URL.Path == "/session/ses_upstream/message":
			mu.Lock()
			done := summarized
			mu.Unlock()
			turnCount := 1
			if done {
				turnCount = 2
			}
			turns := make([]MessageTurn, 0, turnCount)
			turns = append(turns, MessageTurn{Info: MessageInfo{ID: "msg_old", SessionID: "ses_upstream", Role: "user"}, Parts: []MessagePart{{ID: "prt_old", SessionID: "ses_upstream", MessageID: "msg_old", Type: "text", Text: "old"}}})
			if done {
				turns = append(turns, MessageTurn{Info: MessageInfo{ID: "msg_summary", SessionID: "ses_upstream", Role: "assistant"}, Parts: []MessagePart{{ID: "prt_summary", SessionID: "ses_upstream", MessageID: "msg_summary", Type: "text", Text: "summary"}}})
			}
			writeJSON(w, http.StatusOK, turns)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.ConfigureOpenCode(server.URL, "secret")
	rec := SessionRecord{
		ID: "ses_hoxi_test", Runtime: "opencode", ExternalID: "ses_upstream",
		ProjectDir: root, WorktreePath: root, ProviderID: "old-provider", ModelID: "old-model",
		Turns: []MessageTurn{{Info: MessageInfo{ID: "msg_old", SessionID: "ses_hoxi_test", Role: "user", ContinueTask: true}}},
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	body := `{"providerID":"hoxi","modelID":"deepseek-flash"}`
	svc.handleSessionSummarize(w, httptest.NewRequest(http.MethodPost, "/summarize", strings.NewReader(body)), rec.ID)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "true" {
		t.Fatalf("summarize: %d %s", w.Code, w.Body.String())
	}
	if summarizeBody["providerID"] != "hoxi" || summarizeBody["modelID"] != "deepseek-flash" {
		t.Fatalf("summarize body = %+v", summarizeBody)
	}
	updated, _ := svc.store.Get(rec.ID)
	if len(updated.Turns) != 2 || updated.Turns[1].Info.ID != "msg_summary" || updated.Turns[1].Info.SessionID != rec.ID {
		t.Fatalf("turns not refreshed: %+v", updated.Turns)
	}
	if !updated.Turns[0].Info.ContinueTask {
		t.Fatal("summarize dropped the task continuation boundary")
	}
}

func TestSessionSummarizePreservesConcurrentUpdates(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/session/ses_upstream/summarize":
			once.Do(func() { close(started) })
			<-release
			writeJSON(w, http.StatusOK, true)
		case r.Method == http.MethodGet && r.URL.Path == "/session/ses_upstream/message":
			writeJSON(w, http.StatusOK, []MessageTurn{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.ConfigureOpenCode(server.URL, "secret")
	rec := SessionRecord{
		ID: "ses_hoxi_race", Runtime: "opencode", ExternalID: "ses_upstream", Title: "before",
		ProjectDir: root, WorktreePath: root, ProviderID: "p", ModelID: "m",
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}

	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		w := httptest.NewRecorder()
		svc.handleSessionSummarize(w, httptest.NewRequest(http.MethodPost, "/summarize", strings.NewReader(`{}`)), rec.ID)
		done <- w
	}()

	select {
	case <-started:
	case w := <-done:
		t.Fatalf("summarize finished before reaching upstream: %d %s", w.Code, w.Body.String())
	}
	if _, ok, err := svc.store.Update(rec.ID, func(r *SessionRecord) { r.Title = "renamed" }); err != nil || !ok {
		t.Fatalf("concurrent update failed: %v %v", ok, err)
	}
	close(release)
	if w := <-done; w.Code != http.StatusOK {
		t.Fatalf("summarize: %d %s", w.Code, w.Body.String())
	}

	updated, _ := svc.store.Get(rec.ID)
	if updated.Title != "renamed" {
		t.Fatalf("summarize clobbered a concurrent update: %q", updated.Title)
	}
}

func TestSessionSummarizeSkipsNativeRuntimes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		called = true
		http.NotFound(w, r)
	}))
	defer server.Close()

	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.ConfigureOpenCode(server.URL, "secret")
	rec := SessionRecord{ID: "ses_cld_test", Runtime: "claude-code", ProjectDir: root, WorktreePath: root}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}

	w := httptest.NewRecorder()
	svc.handleSessionSummarize(w, httptest.NewRequest(http.MethodPost, "/summarize", strings.NewReader("{}")), rec.ID)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "false" {
		t.Fatalf("native summarize: %d %s", w.Code, w.Body.String())
	}
	if called {
		t.Fatal("native runtime reached OpenCode")
	}
}

func TestNativeSummaryRetainsMiddleTurnsAndToolDetails(t *testing.T) {
	turns := []MessageTurn{
		{Info: MessageInfo{Role: "user"}, Parts: []MessagePart{{Type: "text", Text: strings.Repeat("a", 70000)}}},
		{Info: MessageInfo{Role: "user"}, Parts: []MessagePart{{Type: "text", Text: "MIDDLE_USER_CONSTRAINT"}}},
		{Info: MessageInfo{Role: "assistant"}, Parts: []MessagePart{{Type: "tool", Tool: "edit", State: &ToolState{
			Status: "error", Input: map[string]interface{}{"oldString": "TOOL_INPUT_CONSTRAINT"},
			Error: strings.Repeat("b", 2000) + "TOOL_ERROR_CONSTRAINT",
		}}}},
		{Info: MessageInfo{Role: "assistant"}, Parts: []MessagePart{{Type: "text", Text: strings.Repeat("c", 100000)}}},
	}
	got := formatTurnsForNativeSummary(turns)
	for _, marker := range []string{"MIDDLE_USER_CONSTRAINT", "TOOL_INPUT_CONSTRAINT", "TOOL_ERROR_CONSTRAINT"} {
		if !strings.Contains(got, marker) {
			t.Errorf("summary input lost %s", marker)
		}
	}
	if strings.Contains(got, "[truncated]") || strings.Contains(got, "turns omitted") {
		t.Fatal("summary formatter must leave chunking to the native engine")
	}
}

type meteredTestEngine struct {
	captureNativeEngine
	fail bool
}

func (e *meteredTestEngine) SummarizeWithUsage(_ context.Context, _, _, _ string, record func(NativeTokenUsage)) (string, error) {
	record(NativeTokenUsage{Input: 11, Output: 4, CostUSD: 0.25})
	if e.fail {
		return "", errors.New("later segment failed")
	}
	record(NativeTokenUsage{Input: 7, Output: 1, CostUSD: 0.25})
	return "final checkpoint", nil
}

func TestManualSummaryAccountsForSuccessfulAndFailedAttempts(t *testing.T) {
	for _, fail := range []bool{false, true} {
		root := t.TempDir()
		svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
		t.Cleanup(svc.CloseAll)
		svc.SetNativeEngine(&meteredTestEngine{fail: fail})
		rec := SessionRecord{ID: "ses_meter", Runtime: "native", ProviderID: "provider", ModelID: "model", WorktreePath: root, ProjectDir: root,
			Turns: []MessageTurn{{Info: MessageInfo{ID: "user", Role: "user"}, Parts: []MessagePart{{Type: "text", Text: "long engineering task"}}}}}
		if err := svc.store.Put(rec); err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		svc.handleSessionSummarize(w, httptest.NewRequest("POST", "/summarize", strings.NewReader("{}")), rec.ID)
		got, ok := svc.store.Get(rec.ID)
		if !ok || len(got.Turns) != 2 {
			t.Fatalf("missing accounting turn: %+v", got)
		}
		turn := got.Turns[1]
		u := turn.Info.Tokens
		if u == nil || u.Summary == nil || u.Input != u.Summary.Input {
			t.Fatalf("summary accounting: %+v", u)
		}
		if fail {
			if w.Code != 502 || turn.Parts == nil || len(turn.Parts) != 0 || turn.Info.Cost != 0.25 || u.Input != 11 || u.Context != 0 {
				t.Fatalf("failed summary: %+v", turn)
			}
		} else if w.Code != 200 || len(turn.Parts) != 2 || turn.Info.Cost != 0.5 || u.Input != 18 || u.Output != 5 {
			t.Fatalf("complete summary: %+v", turn)
		}
		u.Summary.Input = -1
		stored, _ := svc.store.Get(rec.ID)
		if stored.Turns[1].Info.Tokens.Summary.Input != u.Input {
			t.Fatal("returned receipt aliases stored summary")
		}
	}
}

func TestSessionSummarizeRejectsDaemonlessOpenCodeWithout502(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		externalID string
		configure  bool
	}{
		{name: "nil-client-with-external-id", externalID: "ses_oc_cli_1", configure: false},
		{name: "empty-url-with-external-id", externalID: "ses_oc_cli_2", configure: true},
		{name: "nil-client-no-external-id", externalID: "", configure: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
			defer svc.CloseAll()
			if tc.configure {
				svc.ConfigureOpenCode("", "")
			}
			rec := SessionRecord{
				ID:           "ses_oc_daemonless",
				Runtime:      string(RuntimeOpenCode),
				ExternalID:   tc.externalID,
				ProjectDir:   root,
				WorktreePath: root,
				ProviderID:   "openai",
				ModelID:      "gpt-5",
			}
			if err := svc.store.Put(rec); err != nil {
				t.Fatal(err)
			}

			w := httptest.NewRecorder()
			svc.handleSessionSummarize(w, httptest.NewRequest(http.MethodPost, "/summarize", strings.NewReader(`{}`)), rec.ID)
			if w.Code == http.StatusBadGateway {
				t.Fatalf("daemonless OpenCode summarize must not return 502: %s", w.Body.String())
			}
			if w.Code != http.StatusServiceUnavailable {
				t.Fatalf("expected 503 for daemonless OpenCode summarize, got %d: %s", w.Code, w.Body.String())
			}
			if !strings.Contains(strings.ToLower(w.Body.String()), "opencode daemon") {
				t.Fatalf("expected clear error mentioning OpenCode daemon, got %q", w.Body.String())
			}
		})
	}
}
