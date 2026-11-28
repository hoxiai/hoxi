package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/hoxiai/hoxi/internal/runner"
)

func TestClientReplyAndRejectQuestion(t *testing.T) {
	var (
		gotReplyDir   string
		gotReplyToken string
		gotAnswers    [][]string
		gotRejectDir  string
		rejected      bool
	)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/hoxi/question/que_rnr_1/reply", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		gotReplyDir = r.URL.Query().Get("directory")
		gotReplyToken = r.Header.Get("X-Hoxi-Token")
		var body struct {
			Answers [][]string `json:"answers"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Answers == nil {
			http.Error(w, "answers array is required", http.StatusBadRequest)
			return
		}
		gotAnswers = body.Answers
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/hoxi/question/que_rnr_1/reject", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "POST required", http.StatusMethodNotAllowed)
			return
		}
		gotRejectDir = r.URL.Query().Get("directory")
		rejected = true
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := NewClient(srv.URL, true)
	client.token = "tok_test_123"

	want := [][]string{{"PostgreSQL"}, {"Auth", "Metrics"}}
	if err := client.ReplyQuestion(context.Background(), "que_rnr_1", "/tmp/ws", want); err != nil {
		t.Fatalf("ReplyQuestion failed: %v", err)
	}
	if gotReplyDir != "/tmp/ws" || gotReplyToken != "tok_test_123" || !reflect.DeepEqual(gotAnswers, want) {
		t.Fatalf("unexpected reply request: dir=%q token=%q answers=%#v", gotReplyDir, gotReplyToken, gotAnswers)
	}

	// Nil answers must still encode as an empty JSON array, never null.
	if err := client.ReplyQuestion(context.Background(), "que_rnr_1", "/tmp/ws", nil); err != nil {
		t.Fatalf("ReplyQuestion(nil) failed: %v", err)
	}
	if gotAnswers == nil || len(gotAnswers) != 0 {
		t.Fatalf("expected non-nil empty answers, got %#v", gotAnswers)
	}

	if err := client.RejectQuestion(context.Background(), "que_rnr_1", "/tmp/ws"); err != nil {
		t.Fatalf("RejectQuestion failed: %v", err)
	}
	if !rejected || gotRejectDir != "/tmp/ws" {
		t.Fatalf("unexpected reject request: rejected=%v dir=%q", rejected, gotRejectDir)
	}
}

func TestCLIQuestionAndPlanConsentInteractiveAndNonInteractive(t *testing.T) {
	var (
		mu             sync.Mutex
		repliedByID    = make(map[string][][]string)
		rejectedByID   = make(map[string]bool)
		sseEventScript []runner.SSEEvent
	)

	resetRecorder := func(events []runner.SSEEvent) {
		mu.Lock()
		repliedByID = make(map[string][][]string)
		rejectedByID = make(map[string]bool)
		sseEventScript = events
		mu.Unlock()
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/hoxi/sessions", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(runner.SessionInfo{
			ID: "ses_q_1", Runtime: "native", SandboxMode: "local", Directory: "/tmp/qproj", Title: "Question Test",
		})
	})
	mux.HandleFunc("/api/hoxi/sessions/ses_q_1/prompt", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/hoxi/question/", func(w http.ResponseWriter, r *http.Request) {
		sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/hoxi/question/"), "/")
		qid, action, _ := strings.Cut(sub, "/")
		mu.Lock()
		defer mu.Unlock()
		switch action {
		case "reply":
			var body struct {
				Answers [][]string `json:"answers"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "bad body", http.StatusBadRequest)
				return
			}
			repliedByID[qid] = body.Answers
		case "reject":
			rejectedByID[qid] = true
		default:
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/hoxi/event", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		mu.Lock()
		script := append([]runner.SSEEvent(nil), sseEventScript...)
		mu.Unlock()
		for _, evt := range script {
			raw, _ := json.Marshal(evt)
			fmt.Fprintf(w, "data: %s\n\n", string(raw))
			if flusher != nil {
				flusher.Flush()
			}
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	addr := strings.TrimPrefix(srv.URL, "http://")

	multiQuestionEvent := runner.SSEEvent{
		Type: "question.asked",
		Properties: map[string]any{
			"id":        "que_rnr_multi",
			"sessionID": "ses_q_1",
			"directory": "/tmp/qproj",
			"questions": []map[string]any{
				{
					"header":   "Database",
					"question": "Which database engine should we use?",
					"multiple": false,
					"options": []map[string]any{
						{"label": "SQLite", "description": "Embedded file database"},
						{"label": "PostgreSQL", "description": "Client-server relational DB"},
					},
				},
				{
					"header":   "Modules",
					"question": "Which modules should be scaffolded?",
					"multiple": true,
					"options": []map[string]any{
						{"label": "Auth"},
						{"label": "Billing"},
						{"label": "Metrics"},
					},
				},
			},
		},
	}

	planConsentEvent := runner.SSEEvent{
		Type: "question.asked",
		Properties: map[string]any{
			"id":        "que_rnr_plan",
			"sessionID": "ses_q_1",
			"directory": "/tmp/qproj",
			"kind":      "plan_consent",
			"plan": map[string]any{
				"title":   "Add CLI Question Prompt",
				"summary": "Wire interactive question and plan_consent handling in CLI",
				"steps":   []string{"Add ReplyQuestion", "Handle question.asked"},
				"files":   []string{"internal/cli/client.go", "internal/cli/render.go"},
				"risks":   []string{"Must fail closed on non-interactive stdin"},
			},
			"questions": []map[string]any{
				{
					"header":   "Plan Consent",
					"question": "Add CLI Question Prompt — Wire interactive question and plan_consent handling in CLI",
					"multiple": false,
					"custom":   true,
					"options": []map[string]any{
						{"label": "Approve & Build", "description": "Promote session to Build mode"},
						{"label": "Keep in Plan Mode", "description": "Stay in read-only Plan mode"},
					},
				},
			},
		},
	}

	// 1. Multi-question interactive reply (single choice + multi choice)
	resetRecorder([]runner.SSEEvent{
		{Type: "session.status", Properties: map[string]any{"sessionID": "ses_q_1", "status": map[string]any{"type": "busy"}}},
		multiQuestionEvent,
		// Duplicate question.asked with same ID must be ignored.
		multiQuestionEvent,
		{Type: "message.part.delta", Properties: map[string]any{"sessionID": "ses_q_1", "messageID": "msg_a_1", "partID": "prt_txt_1", "field": "text", "delta": "Configured PostgreSQL with Auth and Metrics."}},
		{Type: "session.idle", Properties: map[string]any{"sessionID": "ses_q_1"}},
	})
	var outBuf, errBuf bytes.Buffer
	code := Run(context.Background(), []string{"hoxi", "run", "--address", addr, "scaffold backend"}, strings.NewReader("2\n1,3\n"), &outBuf, &errBuf, addr, nil)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr: %s)", code, errBuf.String())
	}
	mu.Lock()
	gotMulti := repliedByID["que_rnr_multi"]
	mu.Unlock()
	wantMulti := [][]string{{"PostgreSQL"}, {"Auth", "Metrics"}}
	if !reflect.DeepEqual(gotMulti, wantMulti) {
		t.Fatalf("multi-question answers = %#v, want %#v", gotMulti, wantMulti)
	}
	if !strings.Contains(outBuf.String(), "Which database engine") || !strings.Contains(outBuf.String(), "Configured PostgreSQL") {
		t.Fatalf("unexpected CLI output:\n%s", outBuf.String())
	}

	// 2. plan_consent approval via "y" and plan preview rendering
	resetRecorder([]runner.SSEEvent{
		{Type: "session.status", Properties: map[string]any{"sessionID": "ses_q_1", "status": map[string]any{"type": "busy"}}},
		planConsentEvent,
		{Type: "message.part.delta", Properties: map[string]any{"sessionID": "ses_q_1", "messageID": "msg_a_2", "partID": "prt_txt_2", "field": "text", "delta": "Plan approved, building now."}},
		{Type: "session.idle", Properties: map[string]any{"sessionID": "ses_q_1"}},
	})
	outBuf.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{"hoxi", "run", "--address", addr, "--mode", "plan", "plan CLI question fix"}, strings.NewReader("y\n"), &outBuf, &errBuf, addr, nil)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr: %s)", code, errBuf.String())
	}
	mu.Lock()
	gotPlan := repliedByID["que_rnr_plan"]
	mu.Unlock()
	if !reflect.DeepEqual(gotPlan, [][]string{{"Approve & Build"}}) {
		t.Fatalf("plan_consent answers = %#v, want Approve & Build", gotPlan)
	}
	for _, want := range []string{"Plan Approval Required", "Add CLI Question Prompt", "1. Add ReplyQuestion", "internal/cli/client.go", "Must fail closed"} {
		if !strings.Contains(outBuf.String(), want) {
			t.Fatalf("expected plan output to contain %q, got:\n%s", want, outBuf.String())
		}
	}

	// 3. plan_consent revision feedback (custom text)
	resetRecorder([]runner.SSEEvent{
		planConsentEvent,
		{Type: "session.idle", Properties: map[string]any{"sessionID": "ses_q_1"}},
	})
	outBuf.Reset()
	errBuf.Reset()
	code = Run(context.Background(), []string{"hoxi", "run", "--address", addr, "plan revision"}, strings.NewReader("Add unit tests for EOF\n"), &outBuf, &errBuf, addr, nil)
	if code != 0 {
		t.Fatalf("expected exit 0, got %d (stderr: %s)", code, errBuf.String())
	}
	mu.Lock()
	gotRev := repliedByID["que_rnr_plan"]
	mu.Unlock()
	if !reflect.DeepEqual(gotRev, [][]string{{"Add unit tests for EOF"}}) {
		t.Fatalf("plan revision answers = %#v, want custom feedback", gotRev)
	}

	// 4. Non-interactive stdin (nil, EOF, empty line) must cleanly decline via /reject
	for _, tc := range []struct {
		name string
		in   func() *bytes.Buffer
		nilR bool
	}{
		{"nil stdin", nil, true},
		{"eof stdin", func() *bytes.Buffer { return bytes.NewBufferString("") }, false},
		{"empty newline", func() *bytes.Buffer { return bytes.NewBufferString("\n") }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resetRecorder([]runner.SSEEvent{
				planConsentEvent,
				{Type: "session.idle", Properties: map[string]any{"sessionID": "ses_q_1"}},
			})
			outBuf.Reset()
			errBuf.Reset()
			var rdr *bytes.Buffer
			if !tc.nilR {
				rdr = tc.in()
			}
			var code int
			if tc.nilR {
				code = Run(context.Background(), []string{"hoxi", "run", "--address", addr, "non-interactive"}, nil, &outBuf, &errBuf, addr, nil)
			} else {
				code = Run(context.Background(), []string{"hoxi", "run", "--address", addr, "non-interactive"}, rdr, &outBuf, &errBuf, addr, nil)
			}
			if code != 0 {
				t.Fatalf("expected exit 0, got %d (stderr: %s)", code, errBuf.String())
			}
			mu.Lock()
			wasRejected := rejectedByID["que_rnr_plan"]
			_, wasReplied := repliedByID["que_rnr_plan"]
			mu.Unlock()
			if !wasRejected || wasReplied {
				t.Fatalf("expected /reject (rejected=%v replied=%v)", wasRejected, wasReplied)
			}
		})
	}

	// 5. REPL flow: question answered inline and REPL continues reading /exit cleanly
	resetRecorder([]runner.SSEEvent{
		{Type: "session.status", Properties: map[string]any{"sessionID": "ses_q_1", "status": map[string]any{"type": "busy"}}},
		planConsentEvent,
		{Type: "message.part.delta", Properties: map[string]any{"sessionID": "ses_q_1", "messageID": "msg_a_3", "partID": "prt_txt_3", "field": "text", "delta": "Kept in Plan mode."}},
		{Type: "session.idle", Properties: map[string]any{"sessionID": "ses_q_1"}},
	})
	outBuf.Reset()
	errBuf.Reset()
	replIn := strings.NewReader("draft a plan\n2\n/exit\n")
	code = Run(context.Background(), []string{"hoxi", "--address", addr}, replIn, &outBuf, &errBuf, addr, nil)
	if code != 0 {
		t.Fatalf("expected REPL exit 0, got %d (stderr: %s)", code, errBuf.String())
	}
	mu.Lock()
	gotRepl := repliedByID["que_rnr_plan"]
	mu.Unlock()
	if !reflect.DeepEqual(gotRepl, [][]string{{"Keep in Plan Mode"}}) {
		t.Fatalf("REPL plan_consent answers = %#v, want Keep in Plan Mode", gotRepl)
	}
}

func TestStreamTurnResyncRecoversPendingQuestionAndPostAnswerOutput(t *testing.T) {
	var (
		replied      atomic.Bool
		gotAnswersMu sync.Mutex
		gotAnswers   [][]string
	)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/hoxi/sessions/ses_resync/prompt", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/hoxi/sessions/ses_resync/message", func(w http.ResponseWriter, _ *http.Request) {
		parts := []runner.MessagePart{
			{ID: "prt_1", SessionID: "ses_resync", MessageID: "msg_a", Type: "text", Text: "Checking requirements..."},
		}
		if replied.Load() {
			parts = append(parts, runner.MessagePart{
				ID: "prt_2", SessionID: "ses_resync", MessageID: "msg_a", Type: "text", Text: "Done with Go 1.24!",
			})
		}
		_ = json.NewEncoder(w).Encode([]runner.MessageTurn{
			{Info: runner.MessageInfo{ID: "msg_u", SessionID: "ses_resync", Role: "user"}},
			{Info: runner.MessageInfo{ID: "msg_a", SessionID: "ses_resync", Role: "assistant"}, Parts: parts},
		})
	})
	mux.HandleFunc("/api/hoxi/permission", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{})
	})
	mux.HandleFunc("/api/hoxi/question", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"id":        "que_other_sess",
				"sessionID": "ses_other",
				"questions": []map[string]any{{"question": "Ignore me", "options": []map[string]any{{"label": "No"}}}},
			},
			{
				"id":        "que_resync_1",
				"sessionID": "ses_resync",
				"directory": "/tmp/wt",
				"questions": []map[string]any{
					{
						"header":   "Go Version",
						"question": "Which Go version?",
						"custom":   false,
						"options":  []map[string]any{{"label": "Go 1.24"}, {"label": "Go 1.25"}},
					},
				},
			},
		})
	})
	mux.HandleFunc("/api/hoxi/question/que_resync_1/reply", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Answers [][]string `json:"answers"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotAnswersMu.Lock()
		gotAnswers = body.Answers
		gotAnswersMu.Unlock()
		replied.Store(true)
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})
	mux.HandleFunc("/api/hoxi/sessions/status", func(w http.ResponseWriter, _ *http.Request) {
		// Once replied, turn has already settled to idle.
		if replied.Load() {
			_ = json.NewEncoder(w).Encode(map[string]runner.SessionStatus{})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]runner.SessionStatus{
			"ses_resync": {Type: "busy"},
		})
	})
	mux.HandleFunc("/api/hoxi/event", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		raw, _ := json.Marshal(runner.SSEEvent{Type: "hoxi.stream.resync", Properties: map[string]any{}})
		fmt.Fprintf(w, "data: %s\n\n", string(raw))
		if flusher != nil {
			flusher.Flush()
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()

	client := NewClient(srv.URL, true)
	session := &runner.SessionInfo{ID: "ses_resync", Runtime: "native", Directory: "/tmp/wt"}
	var outBuf, errBuf bytes.Buffer
	// First input "99" is invalid for custom=false, so TurnRenderer re-prompts and accepts "1".
	renderer := NewTurnRenderer(strings.NewReader("99\n1\n"), &outBuf, &errBuf, client, session.Directory)
	err := client.StreamTurn(context.Background(), session, "go setup", "build", "m1", "p1", func(evt runner.SSEEvent) {
		renderer.HandleEvent(context.Background(), evt)
	})
	renderer.Finish()
	if err != nil {
		t.Fatalf("StreamTurn failed: %v", err)
	}
	gotAnswersMu.Lock()
	ans := gotAnswers
	gotAnswersMu.Unlock()
	if !reflect.DeepEqual(ans, [][]string{{"Go 1.24"}}) {
		t.Fatalf("resync question answers = %#v, want [[Go 1.24]]", ans)
	}
	if !strings.Contains(errBuf.String(), `Invalid selection "99"`) {
		t.Fatalf("expected invalid selection hint in stderr, got: %s", errBuf.String())
	}
	if !strings.Contains(outBuf.String(), "Done with Go 1.24!") {
		t.Fatalf("expected post-answer message to be replayed after resync, got:\n%s", outBuf.String())
	}
}
