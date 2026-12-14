package runner

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSurgicalTurnUndoPreservesLaterUnrelatedEdits(t *testing.T) {
	workDir := t.TempDir()
	target := filepath.Join(workDir, "main.go")

	orig := strings.Join([]string{
		"package demo",
		"",
		"func alpha() int {",
		"\treturn 1",
		"}",
		"",
		"func beta() int {",
		"\treturn 2",
		"}",
		"",
		"func gamma() int {",
		"\treturn 3",
		"}",
		"",
	}, "\n")

	afterTurn1 := strings.Replace(orig, "return 1", "return 100", 1)
	afterTurn2 := strings.Replace(afterTurn1, "return 3", "return 300", 1)

	if err := os.WriteFile(target, []byte(afterTurn2), 0o644); err != nil {
		t.Fatalf("write target: %v", err)
	}

	svc := NewService(workDir, nil, nil, "")
	rec := SessionRecord{
		ID:           "ses_undo_1",
		WorktreePath: workDir,
		ProjectDir:   workDir,
		Turns: []MessageTurn{
			{Info: MessageInfo{ID: "msg_u1", Role: "user"}, Parts: []MessagePart{{ID: "p1", Type: "text", Text: "change alpha"}}},
			{
				Info: MessageInfo{ID: "msg_a1", Role: "assistant"},
				Parts: []MessagePart{{
					ID:   "prt_t1",
					Type: "tool",
					Tool: "edit",
					State: &ToolState{
						Status: "completed",
						Input:  map[string]interface{}{"filePath": "main.go"},
						Metadata: map[string]interface{}{
							"filediff": map[string]interface{}{
								"file":   "main.go",
								"before": orig,
								"after":  afterTurn1,
							},
						},
					},
				}},
			},
			{Info: MessageInfo{ID: "msg_u2", Role: "user"}, Parts: []MessagePart{{ID: "p2", Type: "text", Text: "change gamma"}}},
			{
				Info: MessageInfo{ID: "msg_a2", Role: "assistant"},
				Parts: []MessagePart{{
					ID:   "prt_t2",
					Type: "tool",
					Tool: "edit",
					State: &ToolState{
						Status: "completed",
						Input:  map[string]interface{}{"filePath": "main.go"},
						Metadata: map[string]interface{}{
							"filediff": map[string]interface{}{
								"file":   "main.go",
								"before": afterTurn1,
								"after":  afterTurn2,
							},
						},
					},
				}},
			},
		},
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatalf("put session: %v", err)
	}

	// 1. Preview undoing Turn 1 (while Turn 2 remains on disk).
	reqPrev := httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/ses_undo_1/turn-undo-preview",
		strings.NewReader(`{"messageID":"msg_a1"}`))
	recPrev := httptest.NewRecorder()
	svc.handleSessionTurnUndoPreview(recPrev, reqPrev, "ses_undo_1")
	if recPrev.Code != http.StatusOK {
		t.Fatalf("preview status=%d body=%s", recPrev.Code, recPrev.Body.String())
	}
	var prev TurnUndoPreview
	if err := json.Unmarshal(recPrev.Body.Bytes(), &prev); err != nil {
		t.Fatalf("decode preview: %v", err)
	}
	if !prev.CanApply || prev.TurnIndex != 1 || len(prev.Files) != 1 || prev.Files[0].Action != "modify" {
		t.Fatalf("unexpected preview: %+v", prev)
	}

	// 2. Apply surgical undo of Turn 1.
	applyBody, _ := json.Marshal(map[string]interface{}{
		"messageID":       "msg_a1",
		"expectedDigests": prev.ExpectedDigests,
	})
	reqApply := httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/ses_undo_1/turn-undo",
		bytes.NewReader(applyBody))
	recApply := httptest.NewRecorder()
	svc.handleSessionTurnUndo(recApply, reqApply, "ses_undo_1")
	if recApply.Code != http.StatusOK {
		t.Fatalf("apply status=%d body=%s", recApply.Code, recApply.Body.String())
	}

	gotBytes, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("read after undo: %v", err)
	}
	got := string(gotBytes)
	if !strings.Contains(got, "return 1\n") {
		t.Fatalf("expected Turn 1 edit to be undone back to return 1, got:\n%s", got)
	}
	if !strings.Contains(got, "return 300\n") {
		t.Fatalf("expected Turn 2 edit (return 300) to be preserved, got:\n%s", got)
	}
}

func TestSurgicalTurnUndoFailsClosedOnOverlapStaleAndSymlink(t *testing.T) {
	workDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideSecret := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideSecret, []byte("top-secret\n"), 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	// Overlap conflict test
	fOverlap := filepath.Join(workDir, "overlap.txt")
	if err := os.WriteFile(fOverlap, []byte("a\nTURN2_OVERWROTE\nc\n"), 0o644); err != nil {
		t.Fatalf("write overlap: %v", err)
	}
	// Symlink escape test
	fLink := filepath.Join(workDir, "escape.txt")
	if err := os.Symlink(outsideSecret, fLink); err != nil {
		t.Fatalf("symlink: %v", err)
	}

	rec := SessionRecord{
		ID:           "ses_conflict",
		WorktreePath: workDir,
		ProjectDir:   workDir,
		Turns: []MessageTurn{
			{Info: MessageInfo{ID: "msg_u1", Role: "user"}},
			{
				Info: MessageInfo{ID: "msg_a1", Role: "assistant"},
				Parts: []MessagePart{
					{
						ID:   "p_ov",
						Type: "tool",
						Tool: "edit",
						State: &ToolState{
							Status: "completed",
							Input:  map[string]interface{}{"filePath": "overlap.txt"},
							Metadata: map[string]interface{}{
								"filediff": map[string]interface{}{
									"file":   "overlap.txt",
									"before": "a\nORIG\nc\n",
									"after":  "a\nTURN1\nc\n",
								},
							},
						},
					},
					{
						ID:   "p_link",
						Type: "tool",
						Tool: "edit",
						State: &ToolState{
							Status: "completed",
							Input:  map[string]interface{}{"filePath": "escape.txt"},
							Metadata: map[string]interface{}{
								"filediff": map[string]interface{}{
									"file":   "escape.txt",
									"before": "old\n",
									"after":  "top-secret\n",
								},
							},
						},
					},
				},
			},
		},
	}

	plan, status, errMsg := computeTurnUndoPlan(rec, "msg_a1")
	if status != http.StatusOK || errMsg != "" {
		t.Fatalf("computeTurnUndoPlan status=%d err=%q", status, errMsg)
	}
	if plan.preview.CanApply {
		t.Fatalf("expected CanApply=false on overlap + symlink escape, got %+v", plan.preview)
	}
	if len(plan.preview.Conflicts) != 2 {
		t.Fatalf("expected 2 conflicts, got %+v", plan.preview.Conflicts)
	}

	// Verify TOCTOU stale detection on apply.
	cleanFile := filepath.Join(workDir, "clean.txt")
	if err := os.WriteFile(cleanFile, []byte("x\nafter\ny\n"), 0o644); err != nil {
		t.Fatalf("write clean: %v", err)
	}
	svc := NewService(workDir, nil, nil, "")
	cleanRec := SessionRecord{
		ID:           "ses_stale",
		WorktreePath: workDir,
		ProjectDir:   workDir,
		Turns: []MessageTurn{
			{Info: MessageInfo{ID: "msg_u1", Role: "user"}},
			{
				Info: MessageInfo{ID: "msg_a1", Role: "assistant"},
				Parts: []MessagePart{{
					ID:   "p1",
					Type: "tool",
					Tool: "edit",
					State: &ToolState{
						Status: "completed",
						Input:  map[string]interface{}{"filePath": "clean.txt"},
						Metadata: map[string]interface{}{
							"filediff": map[string]interface{}{
								"file":   "clean.txt",
								"before": "x\nbefore\ny\n",
								"after":  "x\nafter\ny\n",
							},
						},
					},
				}},
			},
		},
	}
	_ = svc.store.Put(cleanRec)

	reqPrev := httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/ses_stale/turn-undo-preview",
		strings.NewReader(`{"messageID":"msg_a1"}`))
	recPrev := httptest.NewRecorder()
	svc.handleSessionTurnUndoPreview(recPrev, reqPrev, "ses_stale")
	var prev TurnUndoPreview
	_ = json.Unmarshal(recPrev.Body.Bytes(), &prev)
	if !prev.CanApply {
		t.Fatalf("expected clean preview CanApply=true, got %+v", prev)
	}

	// Mutate file between preview and apply.
	if err := os.WriteFile(cleanFile, []byte("x\nafter\ny\nextra\n"), 0o644); err != nil {
		t.Fatalf("mutate clean: %v", err)
	}
	applyBody, _ := json.Marshal(map[string]interface{}{
		"messageID":       "msg_a1",
		"expectedDigests": prev.ExpectedDigests,
	})
	reqApply := httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/ses_stale/turn-undo",
		bytes.NewReader(applyBody))
	recApply := httptest.NewRecorder()
	svc.handleSessionTurnUndo(recApply, reqApply, "ses_stale")
	if recApply.Code != http.StatusConflict {
		t.Fatalf("expected 409 stale conflict, got %d: %s", recApply.Code, recApply.Body.String())
	}

	// Remote requests must be rejected with 403.
	reqRemote := httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/ses_stale/turn-undo-preview",
		strings.NewReader(`{"messageID":"msg_a1"}`))
	reqRemote.Header.Set(ApprovalSourceHeader, "tunnel")
	recRemote := httptest.NewRecorder()
	svc.handleSessionTurnUndoPreview(recRemote, reqRemote, "ses_stale")
	if recRemote.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote controller, got %d", recRemote.Code)
	}
}

func TestSurgicalTurnUndoCreateDeleteAndAtomicRollback(t *testing.T) {
	workDir := t.TempDir()
	created := filepath.Join(workDir, "created.txt")
	if err := os.WriteFile(created, []byte("hello world\n"), 0o644); err != nil {
		t.Fatalf("write created: %v", err)
	}

	rec := SessionRecord{
		ID:           "ses_create",
		WorktreePath: workDir,
		ProjectDir:   workDir,
		Turns: []MessageTurn{
			{Info: MessageInfo{ID: "msg_u1", Role: "user"}},
			{
				Info: MessageInfo{ID: "msg_a1", Role: "assistant"},
				Parts: []MessagePart{{
					ID:   "p_add",
					Type: "tool",
					Tool: "apply_patch",
					State: &ToolState{
						Status: "completed",
						Metadata: map[string]interface{}{
							"files": []interface{}{
								map[string]interface{}{
									"relativePath": "created.txt",
									"type":         "add",
									"before":       "",
									"after":        "hello world\n",
								},
							},
						},
					},
				}},
			},
		},
	}

	// Unmodified newly created file -> planned for delete.
	plan, _, _ := computeTurnUndoPlan(rec, "msg_a1")
	if !plan.preview.CanApply || len(plan.preview.Files) != 1 || plan.preview.Files[0].Action != "delete" {
		t.Fatalf("expected delete plan for untouched added file, got %+v", plan.preview)
	}

	// Modify newly created file -> fails closed (modified_since_turn).
	if err := os.WriteFile(created, []byte("hello world\nuser added this\n"), 0o644); err != nil {
		t.Fatalf("modify created: %v", err)
	}
	planMod, _, _ := computeTurnUndoPlan(rec, "msg_a1")
	if planMod.preview.CanApply || len(planMod.preview.Conflicts) != 1 || planMod.preview.Conflicts[0].Code != "modified_since_turn" {
		t.Fatalf("expected modified_since_turn conflict, got %+v", planMod.preview)
	}

	// Atomic rollback test: first file succeeds, second fails -> first must be restored!
	f1 := filepath.Join(workDir, "first.txt")
	if err := os.WriteFile(f1, []byte("original-1\n"), 0o644); err != nil {
		t.Fatalf("write f1: %v", err)
	}
	err := applyTurnUndoPlans([]turnUndoFilePlan{
		{
			relPath:   "first.txt",
			absPath:   f1,
			action:    "modify",
			existed:   true,
			origBytes: []byte("original-1\n"),
			origMode:  0o644,
			nextBytes: []byte("undone-1\n"),
		},
		{
			relPath: "missing.txt",
			absPath: filepath.Join(workDir, "does-not-exist.txt"),
			action:  "delete",
		},
	})
	if err == nil {
		t.Fatal("expected error when second file delete fails")
	}
	restored, _ := os.ReadFile(f1)
	if string(restored) != "original-1\n" {
		t.Fatalf("expected atomic rollback to restore first.txt, got %q", string(restored))
	}
}
