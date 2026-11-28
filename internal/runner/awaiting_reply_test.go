package runner

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDetectAwaitingReplyMultilingualAndTail3Lines(t *testing.T) {
	positives := []struct {
		name string
		text string
	}{
		{"zh_explicit_confirm", "改动方案已整理完成。\n请确认是否按此方案开始修改？"},
		{"zh_wait_for_confirm", "以上是两种重构方案。\n确认后我立即开始实施。"},
		{"zh_options_3_lines", "请确认你要采用哪个方案：\n1. 方案 A：仅修改前端\n2. 方案 B：前后端同步"},
		{"zh_tw_confirm", "方案規劃已完成。\n請確認是否繼續執行？"},
		{"zh_markdown_bold", "分析完毕。\n**请确认**是否需要我继续修改代码？"},
		{"zh_reply_choice", "以上是主要差异。\n回复 1 或 2，我立刻处理。"},
		{"zh_spoken_go_ahead", "方案整理好了。\n没问题我就开始修改了。"},
		{"zh_spoken_ok_question", "改动范围如上。\n你看这样改可以吗？"},
		{"zh_narrative_then_confirm_same_line", "已确认问题根因；请确认是否按此方案继续修改？"},
		{"en_narrative_then_confirm_same_line", "I have confirmed the root cause. Please confirm if I should proceed."},
		{"en_please_confirm", "I have reviewed the diff.\nPlease confirm before I apply these changes."},
		{"en_should_i_proceed", "Here is the proposed migration:\n- Update schema\nShould I proceed with this plan?"},
		{"en_which_option", "There are two ways to handle this:\n1. Keep legacy endpoint\nWhich option do you prefer?"},
		{"en_awaiting_go_ahead", "Everything is prepared.\nWaiting for your go-ahead to deploy."},
		{"ja_confirm", "変更案をまとめました。\nこの内容で進めてもよろしいでしょうか？"},
		{"ja_gokakunin", "設定ファイルを作成しました。\n内容をご確認ください。"},
		{"ko_confirm", "수정 계획을 정리했습니다.\n이대로 진행할까요?"},
		{"ko_hwagin", "변경 사항을 확인해 주세요.\n확인 후 진행하겠습니다."},
		{"es_confirm", "He preparado el plan de cambios.\nPor favor, confirma si debo continuar."},
		{"fr_confirm", "Voici la proposition de refactorisation.\nVeuillez confirmer avant que je continue."},
		{"de_confirm", "Hier ist der Änderungsplan.\nBitte bestätige, ob ich fortfahren soll."},
		{"pt_confirm", "Preparei o plano de migração.\nPor favor, confirme se posso prosseguir."},
		{"ru_confirm", "План изменений готов.\nПожалуйста, подтвердите, могу ли я продолжить."},
		{"code_fence_ignored_then_confirm", "```go\n// done\n```\n---\n请确认是否继续执行？"},
		{"think_stripped_then_confirm", "<think>maybe done</think>\n方案如下：\nPlease confirm whether to proceed."},
	}
	for _, tc := range positives {
		t.Run("positive/"+tc.name, func(t *testing.T) {
			if !DetectAwaitingReply(tc.text) {
				t.Fatalf("DetectAwaitingReply(%q) = false, want true", tc.text)
			}
		})
	}

	negatives := []struct {
		name string
		text string
	}{
		{"empty", "   \n\n  "},
		{"zh_done_plain", "修改已完成，全部单元测试和构建都已通过。"},
		{"zh_polite_closing", "已经修复完成并验证通过。\n如果你还有其他问题，随时告诉我。"},
		{"zh_polite_adjust", "全部改动已提交。\n如有任何进一步调整需要，请随时告诉我。"},
		{"zh_polite_anything_else", "问题已经定位并解决。\n还有什么其他可以帮你的吗？"},
		{"zh_past_confirmed", "已确认所有接口兼容，构建通过。"},
		{"zh_narrative_code_logic", "这个分支用于判断是否继续重试循环。"},
		{"en_polite_closing", "All tests pass.\nLet me know if you need anything else!"},
		{"en_polite_questions", "The fix is in place.\nFeel free to ask if you have any other questions."},
		{"en_past_confirmed", "I have confirmed that all unit tests pass."},
		{"en_narrative_logic", "This helper checks whether to retry the request."},
		{"ja_polite_closing", "修正が完了しました。\n他にご質問があればお気軽にお知らせください。"},
		{"ja_past_confirmed", "すべてのテストが通ることを確認しました。"},
		{"ko_polite_closing", "수정이 완료되었습니다.\n추가로 필요한 것이 있으면 말씀해 주세요."},
		{"ko_past_confirmed", "모든 테스트 통과를 확인했습니다."},
		{"es_polite_closing", "Cambios listos.\nAvísame si necesitas algo más."},
		{"fr_polite_closing", "C'est terminé.\nN'hésitez pas si vous avez d'autres questions."},
		{"de_polite_closing", "Alles erledigt.\nLass es mich wissen, wenn du noch etwas brauchst."},
		{"pt_polite_closing", "Tudo concluído.\nMe avise se precisar de mais alguma coisa."},
		{"buried_beyond_last_3_lines", "请确认是否继续？\n第一行后续总结。\n第二行执行结果。\n第三行测试全部通过。"},
		{"inside_code_fence", "示例输出：\n```\nPlease confirm before I proceed.\n请确认是否继续？\n```"},
		{"inside_think_only", "<think>请确认是否继续？</think>\n任务已完成。"},
	}
	for _, tc := range negatives {
		t.Run("negative/"+tc.name, func(t *testing.T) {
			if DetectAwaitingReply(tc.text) {
				t.Fatalf("DetectAwaitingReply(%q) = true, want false", tc.text)
			}
		})
	}
}

func TestServiceAwaitingReplyLifecycleAndPatch(t *testing.T) {
	t.Setenv("HOXI_SESSION_STORE_DIR", t.TempDir())
	svc := NewService("", nil, nil, "")
	t.Cleanup(svc.CloseAll)

	projectDir := t.TempDir()
	now := time.Now().UnixMilli()
	rec := SessionRecord{
		ID:           "ses_nat_confirm_1",
		Runtime:      string(RuntimeNative),
		ProjectDir:   projectDir,
		WorktreePath: projectDir,
		Title:        "Confirm test",
		CreatedAt:    now - 5000,
		UpdatedAt:    now - 5000,
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatalf("store.Put: %v", err)
	}

	subCh, unsub := svc.Subscribe(rec.ID)
	defer unsub()

	// Complete a turn with an explicit confirmation prompt in the last 3 lines.
	userMsg := MessageInfo{ID: "msg_u_1", SessionID: rec.ID, Role: "user", Time: MessageTime{Created: now}}
	asstMsg := MessageInfo{ID: "msg_a_1", SessionID: rec.ID, Role: "assistant", Finish: "stop", Time: MessageTime{Created: now + 1, Completed: now + 2}}
	svc.broadcast(rec.ID,
		SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": userMsg}},
		SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": MessagePart{ID: "prt_u_1", SessionID: rec.ID, MessageID: userMsg.ID, Type: "text", Text: "design plan"}}},
		SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": asstMsg}},
		SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": MessagePart{ID: "prt_a_1", SessionID: rec.ID, MessageID: asstMsg.ID, Type: "text", Text: "方案已就绪。\n请确认是否按此方案修改？"}}},
		SSEEvent{Type: "session.idle", Properties: map[string]interface{}{"sessionID": rec.ID}},
	)

	meta, ok := svc.store.Meta(rec.ID)
	if !ok || !meta.AwaitingReply {
		t.Fatalf("expected persisted AwaitingReply=true after idle, got %+v (ok=%v)", meta, ok)
	}
	updatedBeforeDismiss := meta.UpdatedAt

	// Verify session.updated event was broadcast with awaitingReply=true.
	sawTrue := false
	deadline := time.After(2 * time.Second)
	for !sawTrue {
		select {
		case evt := <-subCh:
			if evt.Type == "session.updated" {
				if info, ok := evt.Properties["info"].(SessionInfo); ok && info.AwaitingReply {
					sawTrue = true
				}
			}
		case <-deadline:
			t.Fatal("timed out waiting for session.updated with awaitingReply=true")
		}
	}

	// Dismiss via PATCH {"awaitingReply": false}; UpdatedAt must NOT be bumped.
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/hoxi/sessions/"+rec.ID, bytes.NewReader([]byte(`{"awaitingReply":false}`)))
	patchW := httptest.NewRecorder()
	svc.handleSingleSession(patchW, patchReq, rec.ID)
	if patchW.Code != http.StatusOK {
		t.Fatalf("PATCH dismiss = %d %s", patchW.Code, patchW.Body.String())
	}
	var patchedInfo SessionInfo
	if err := json.Unmarshal(patchW.Body.Bytes(), &patchedInfo); err != nil {
		t.Fatalf("decode PATCH response: %v", err)
	}
	if patchedInfo.AwaitingReply {
		t.Fatalf("expected awaitingReply=false after PATCH dismiss, got %+v", patchedInfo)
	}
	if patchedInfo.Time.Updated != updatedBeforeDismiss {
		t.Fatalf("PATCH dismiss bumped UpdatedAt from %d to %d", updatedBeforeDismiss, patchedInfo.Time.Updated)
	}

	// Re-arm AwaitingReply, then verify starting a new turn clears it.
	if _, _, _, err := svc.store.SetAwaitingReply(rec.ID, true); err != nil {
		t.Fatalf("SetAwaitingReply: %v", err)
	}
	svc.recordTurnSnapshot(rec.ID, "msg_u_2")
	meta2, _ := svc.store.Meta(rec.ID)
	if meta2.AwaitingReply {
		t.Fatal("expected recordTurnSnapshot on new turn to clear AwaitingReply")
	}

	// Subagent sessions must never be flagged awaitingReply.
	subRec := SessionRecord{
		ID:           "ses_nat_sub_1",
		ParentID:     rec.ID,
		Subagent:     true,
		Runtime:      string(RuntimeNative),
		ProjectDir:   projectDir,
		WorktreePath: projectDir,
		Title:        "Subagent",
		CreatedAt:    now,
		UpdatedAt:    now,
	}
	if err := svc.store.Put(subRec); err != nil {
		t.Fatalf("store.Put subagent: %v", err)
	}
	svc.broadcast(subRec.ID,
		SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": MessageInfo{ID: "msg_sa_1", SessionID: subRec.ID, Role: "assistant", Finish: "stop"}}},
		SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": MessagePart{ID: "prt_sa_1", SessionID: subRec.ID, MessageID: "msg_sa_1", Type: "text", Text: "Please confirm before I proceed."}}},
		SSEEvent{Type: "session.idle", Properties: map[string]interface{}{"sessionID": subRec.ID}},
	)
	if subMeta, _ := svc.store.Meta(subRec.ID); subMeta.AwaitingReply {
		t.Fatal("subagent session must not be marked awaitingReply")
	}

	// Errored turn must clear stale awaitingReply rather than keeping it.
	if _, _, _, err := svc.store.SetAwaitingReply(rec.ID, true); err != nil {
		t.Fatalf("SetAwaitingReply: %v", err)
	}
	svc.broadcast(rec.ID, SSEEvent{
		Type:       "session.error",
		Properties: map[string]interface{}{"sessionID": rec.ID, "error": &MessageError{Name: "APIError", Data: &MessageErrorData{Message: "boom"}}},
	})
	if errMeta, _ := svc.store.Meta(rec.ID); errMeta.AwaitingReply {
		t.Fatal("session.error must clear awaitingReply")
	}

	// Ensure extractFinalTurnAssistantText resets across tool calls.
	turnsEndingWithTool := []MessageTurn{
		{Info: MessageInfo{ID: "u", Role: "user"}},
		{
			Info: MessageInfo{ID: "a", Role: "assistant", Finish: "stop"},
			Parts: []MessagePart{
				{Type: "text", Text: "请确认是否继续？"},
				{Type: "tool", Tool: "bash"},
			},
		},
	}
	if text, ok := extractFinalTurnAssistantText(turnsEndingWithTool); ok || strings.TrimSpace(text) != "" {
		t.Fatalf("expected no final text after trailing tool call, got %q (ok=%v)", text, ok)
	}
}
