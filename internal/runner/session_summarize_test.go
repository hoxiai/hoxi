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

func TestNativeSummaryPrecompactsNoisyCompletedToolsWhilePreservingEvidence(t *testing.T) {
	t.Parallel()
	writeBody := "WRITE_HEAD_MARKER\n" + strings.Repeat("generated code line\n", 400) + "WRITE_TAIL_MARKER"
	readOld := strings.Repeat("old source line\n", 120)
	readSlice1 := "SLICE_1_UNIQUE\n" + strings.Repeat("slice one line\n", 90)
	readSlice2 := "SLICE_2_UNIQUE\n" + strings.Repeat("slice two line\n", 90)
	readTail := "TAIL_SLICE_UNIQUE\n" + strings.Repeat("tail slice line\n", 90)
	readDefault := "DEFAULT_HEAD_UNIQUE\n" + strings.Repeat("head slice line\n", 90)
	passTest := strings.Repeat("ok  \tgithub.com/hoxiai/hoxi/pkg\t0.02s\n", 180)
	oldAX := `{"app":{"name":"Safari"},"windowID":"w1","elements":[` + strings.Repeat(`{"role":"button","name":"Item"},`, 200) + `{"role":"button","name":"Last"}]}`
	latestAX := `{"app":{"name":"Safari"},"windowID":"w2","elements":[{"role":"button","name":"LATEST_AX_MARKER"}]}`

	turns := []MessageTurn{
		{Info: MessageInfo{Role: "assistant"}, Parts: []MessagePart{
			{Type: "tool", Tool: "read", State: &ToolState{Status: "completed", Input: map[string]interface{}{"filePath": "a.go"}, Output: readOld}},
			{Type: "tool", Tool: "write", State: &ToolState{Status: "completed", Input: map[string]interface{}{"filePath": "a.go", "content": writeBody}, Output: "written"}},
			{Type: "tool", Tool: "read", State: &ToolState{Status: "completed", Input: map[string]interface{}{"filePath": "b.go", "offset": 1, "limit": 100}, Output: readSlice1}},
			{Type: "tool", Tool: "read", State: &ToolState{Status: "completed", Input: map[string]interface{}{"filePath": "b.go", "offset": 101, "limit": 100}, Output: readSlice2}},
			{Type: "tool", Tool: "read", State: &ToolState{Status: "completed", Input: map[string]interface{}{"filePath": "c.go", "offset": 500, "limit": 100}, Output: readTail}},
			{Type: "tool", Tool: "read", State: &ToolState{Status: "completed", Input: map[string]interface{}{"filePath": "c.go"}, Output: readDefault}},
			{Type: "tool", Tool: "bash", State: &ToolState{Status: "completed", Input: map[string]interface{}{"command": "go test ./..."}, Output: passTest}},
			{Type: "tool", Tool: "hoxi_computer", State: &ToolState{Status: "completed", Output: oldAX}},
			{Type: "tool", Tool: "hoxi_computer", State: &ToolState{Status: "completed", Output: latestAX}},
		}},
	}
	got := formatTurnsForNativeSummary(turns)
	for _, want := range []string{
		"[superseded read of a.go,",
		"WRITE_HEAD_MARKER",
		"WRITE_TAIL_MARKER",
		"bytes condensed; head and tail preserved",
		"SLICE_1_UNIQUE",
		"SLICE_2_UNIQUE",
		"TAIL_SLICE_UNIQUE",
		"DEFAULT_HEAD_UNIQUE",
		"lines of passing check output condensed",
		"earlier hoxi_computer observation condensed:",
		"LATEST_AX_MARKER",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in pre-compacted summary transcript", want)
		}
	}
	if strings.Contains(got, "old source line") {
		t.Fatal("superseded read body should have been folded")
	}
}

func TestFreshRetryFallbackSkipsAlreadyDeliveredCallerBlocks(t *testing.T) {
	t.Parallel()
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()

	staticBlk := "<rules>Static rules</rules>"
	newBlk := "<target>Updated target</target>"
	svc.recordCLISystemDelivered("ses_fresh", string(RuntimeAntigravity), staticBlk+"\n\n"+newBlk)

	// Retry prompt already contains newBlk from nativeCLISystemForTurn, but lacks commandExecutionGuidance and staticBlk.
	existing := newBlk + "\n\nFix the bug"
	got := svc.fallbackCLISystemForFreshRetryMissing("ses_fresh", string(RuntimeAntigravity), existing)
	if !strings.Contains(got, commandExecutionGuidance) || !strings.Contains(got, staticBlk) {
		t.Fatalf("expected missing command guidance and static block, got:\n%s", got)
	}
	if strings.Contains(got, newBlk) {
		t.Fatalf("must not duplicate callerSystem block already in retryPrompt:\n%s", got)
	}
}

func TestNativeSummaryPrecompactsMultieditEditAndApplyPatchDiffMoveTo(t *testing.T) {
	t.Parallel()
	oldReadMulti := strings.Repeat("old multi line\n", 100)
	oldReadDest := strings.Repeat("old move destination line\n", 100)
	bigOld := "EDIT_OLD_HEAD\n" + strings.Repeat("old body line\n", 220) + "EDIT_OLD_TAIL"
	bigNew := "EDIT_NEW_HEAD\n" + strings.Repeat("new body line\n", 220) + "EDIT_NEW_TAIL"
	bigFailed := "FAILED_EDIT_FULL_MARKER\n" + strings.Repeat("failed body line\n", 220)
	bigDiff := "*** Begin Patch\n*** Update File: src.go\n*** Move to: dest.go\n@@\n" + strings.Repeat("+added diff line\n", 280) + "+DIFF_TAIL_MARKER\n*** End Patch"

	turns := []MessageTurn{
		{Info: MessageInfo{Role: "assistant"}, Parts: []MessagePart{
			{Type: "tool", Tool: "read", State: &ToolState{Status: "completed", Input: map[string]interface{}{"filePath": "m.go"}, Output: oldReadMulti}},
			{Type: "tool", Tool: "multiedit", State: &ToolState{
				Status: "completed",
				Input: map[string]interface{}{
					"filePath": "m.go",
					"edits": []interface{}{
						map[string]interface{}{"oldString": bigOld, "newString": bigNew},
					},
				},
				Output: "applied 1 edits",
			}},
			{Type: "tool", Tool: "edit", State: &ToolState{
				Status: "completed",
				Input:  map[string]interface{}{"filePath": "e.go", "oldString": bigOld, "newString": bigNew},
				Output: "edited",
			}},
			{Type: "tool", Tool: "edit", State: &ToolState{
				Status: "error",
				Input:  map[string]interface{}{"filePath": "fail.go", "oldString": bigFailed, "newString": bigFailed},
				Error:  "oldString not found",
			}},
			{Type: "tool", Tool: "read", State: &ToolState{Status: "completed", Input: map[string]interface{}{"filePath": "dest.go"}, Output: oldReadDest}},
			{Type: "tool", Tool: "apply_patch", State: &ToolState{
				Status: "completed",
				Input:  map[string]interface{}{"diff": bigDiff},
				Output: "patched",
			}},
		}},
	}

	got := formatTurnsForNativeSummary(turns)
	for _, want := range []string{
		"[superseded read of m.go,",
		"[superseded read of dest.go,",
		"EDIT_OLD_HEAD",
		"EDIT_OLD_TAIL",
		"EDIT_NEW_HEAD",
		"EDIT_NEW_TAIL",
		"DIFF_TAIL_MARKER",
		"FAILED_EDIT_FULL_MARKER",
		"bytes condensed; head and tail preserved",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in pre-compacted summary transcript", want)
		}
	}
	for _, unwanted := range []string{"old multi line", "old move destination line"} {
		if strings.Contains(got, unwanted) {
			t.Fatalf("superseded read body %q should have been folded", unwanted)
		}
	}
	// Failed edit input must stay verbatim (not condensed).
	if strings.Count(got, "failed body line") < 440 {
		t.Fatalf("failed edit input must remain verbatim without condensation")
	}
}
