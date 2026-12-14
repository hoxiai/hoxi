package runner

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuildSessionHistoryPagePaginationAndReplyPriority(t *testing.T) {
	t.Parallel()
	var turns []MessageTurn
	for i := 1; i <= 8; i++ {
		uID := fmt.Sprintf("msg_u_%d", i)
		aID := fmt.Sprintf("msg_a_%d", i)
		turns = append(turns,
			MessageTurn{
				Info:  MessageInfo{ID: uID, Role: "user", Time: MessageTime{Created: int64(i * 1000)}},
				Parts: []MessagePart{{ID: "prt_u_" + uID, Type: "text", Text: fmt.Sprintf("User goal for turn %d", i)}},
			},
			MessageTurn{
				Info: MessageInfo{ID: aID, Role: "assistant", ParentID: uID, Time: MessageTime{Created: int64(i*1000 + 500)}},
				Parts: []MessagePart{
					{
						ID:   "prt_tool_" + aID,
						Type: "tool",
						Tool: "bash",
						State: &ToolState{
							Status: "completed",
							Title:  "run build",
							Input:  map[string]interface{}{"command": "go test ./..."},
							Output: "HEAD_LOG " + strings.Repeat("verbose_line ", 400) + " TAIL_ERR_42",
						},
					},
					{
						ID:   "prt_reply_" + aID,
						Type: "text",
						Text: fmt.Sprintf("Final conclusion for turn %d: ALL_GOOD_%d", i, i),
					},
				},
			},
		)
	}
	rec := SessionRecord{ID: "ses_hist_1", Turns: turns}

	// Default latest page of 3 turns.
	page := BuildSessionHistoryPage(rec, SessionHistoryQuery{Limit: 3})
	if page.TotalTurns != 8 || page.FromTurn != 6 || page.ToTurn != 8 || !page.HasMore || len(page.Turns) != 3 {
		t.Fatalf("unexpected latest page: %+v", page)
	}
	if !strings.Contains(page.Turns[2].Reply, "ALL_GOOD_8") {
		t.Fatalf("expected final reply preserved, got %q", page.Turns[2].Reply)
	}

	// Paginate backwards before turn 6.
	older := BuildSessionHistoryPage(rec, SessionHistoryQuery{Before: 6, Limit: 3})
	if older.FromTurn != 3 || older.ToTurn != 5 || !older.HasMore || len(older.Turns) != 3 {
		t.Fatalf("unexpected older page: %+v", older)
	}

	// Single turn fetch with tight budget must keep final reply intact while folding huge tool output.
	single := BuildSessionHistoryPage(rec, SessionHistoryQuery{Turn: 2, MaxBytes: 1200})
	if len(single.Turns) != 1 || single.Turns[0].Turn != 2 {
		t.Fatalf("unexpected single turn response: %+v", single)
	}
	if !strings.Contains(single.Turns[0].Reply, "ALL_GOOD_2") {
		t.Fatalf("final reply lost under tight budget: %q", single.Turns[0].Reply)
	}
	if len(single.Turns[0].Tools) != 1 || !strings.Contains(single.Turns[0].Tools[0].Output, sessionHistoryOmittedMarker) {
		t.Fatalf("expected folded tool output with omission marker, got %+v", single.Turns[0].Tools)
	}
}

func TestHandleSessionHistoryRouteAndDirectoryGuard(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	info := createSandboxSession(t, svc, string(RuntimeNative), root, "local")
	_, _, _ = svc.store.Update(info.ID, func(r *SessionRecord) {
		r.Turns = []MessageTurn{
			{Info: MessageInfo{ID: "msg_1", Role: "user"}, Parts: []MessagePart{{ID: "p1", Type: "text", Text: "check token"}}},
			{Info: MessageInfo{ID: "msg_2", Role: "assistant"}, Parts: []MessagePart{{ID: "p2", Type: "text", Text: "Authorization: Bearer sk-secret-12345678901234567890 done"}}},
		}
	})

	// Valid directory returns redacted history page.
	w := httptest.NewRecorder()
	svc.handleSessionSubroutes(w, httptest.NewRequest(http.MethodGet, "/api/hoxi/runner/sessions/"+info.ID+"/history?directory="+root+"&turn=1", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var page SessionHistoryPage
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if page.TotalTurns != 1 || len(page.Turns) != 1 {
		t.Fatalf("unexpected page: %+v", page)
	}
	if strings.Contains(page.Turns[0].Reply, "sk-secret-12345678901234567890") {
		t.Fatalf("secret was not redacted from session history: %q", page.Turns[0].Reply)
	}

	// Wrong directory is rejected with 409.
	wBadDir := httptest.NewRecorder()
	svc.handleSessionSubroutes(wBadDir, httptest.NewRequest(http.MethodGet, "/api/hoxi/runner/sessions/"+info.ID+"/history?directory="+t.TempDir(), nil))
	if wBadDir.Code != http.StatusConflict {
		t.Fatalf("expected 409 for mismatched directory, got %d", wBadDir.Code)
	}

	// POST is rejected with 405.
	wPost := httptest.NewRecorder()
	svc.handleSessionSubroutes(wPost, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+info.ID+"/history", nil))
	if wPost.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST, got %d", wPost.Code)
	}
}

func TestRuntimeContextPreservesReplyTailAndAdvertisesHistoryCommand(t *testing.T) {
	t.Parallel()
	var turns []MessageTurn
	for i := 1; i <= 14; i++ {
		turns = append(turns,
			MessageTurn{
				Info:  MessageInfo{ID: fmt.Sprintf("u%d", i), Role: "user"},
				Parts: []MessagePart{{ID: fmt.Sprintf("pu%d", i), Type: "text", Text: fmt.Sprintf("step %d request", i)}},
			},
			MessageTurn{
				Info: MessageInfo{ID: fmt.Sprintf("a%d", i), Role: "assistant"},
				Parts: []MessagePart{{
					ID:   fmt.Sprintf("pa%d", i),
					Type: "text",
					Text: fmt.Sprintf("OPENING_NOTE_%d ", i) + strings.Repeat("filler detail ", 300) + fmt.Sprintf(" FINAL_VERDICT_%d", i),
				}},
			},
		)
	}
	rec := SessionRecord{
		ID:             "ses_handoff_tail",
		Runtime:        string(RuntimeClaudeCode),
		ContextPending: true,
		Turns:          turns,
	}
	ctxText := runtimeContext(rec)
	if !strings.Contains(ctxText, "FINAL_VERDICT_14") {
		t.Fatalf("expected latest assistant reply tail conclusion to survive handoff compression:\n%s", ctxText)
	}
	if !strings.Contains(ctxText, "hoxi sessions history ses_handoff_tail --turn <N>") {
		t.Fatalf("expected omitted-turn history lookup hint in handoff context:\n%s", ctxText)
	}
}
