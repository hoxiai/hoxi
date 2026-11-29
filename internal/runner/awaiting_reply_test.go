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
		{"zh_narrative_comma_then_expectation", "已确认问题根因，如果这个方向符合你的预期，我就开始改。"},
		{"zh_direction_matches_expectation", "整体思路如上。\n如果这个方向符合你的预期，我下一步就可以直接开始改代码。"},
		{"zh_direction_matches_expectation_with_bullets", "如果这个方向符合你的预期，下一步我可以：\n1. 修改后端识别规则\n2. 补充单元测试"},
		{"zh_direction_matches_expectation_topic_first", "以上是主要拆解。\n这个方向如果符合你的预期，我就先从核心模块下手。"},
		{"zh_direction_matches_expectation_anytime", "架构草图已列出。\n如果这个方向符合你的预期，请随时告诉我，我马上开始实施。"},
		{"zh_direction_matches_expectation_polite_tail", "设计方案如上。\n如果这个方向符合你的预期，我就开始实现，如果你有其他想法也可以随时告诉我。"},
		{"zh_confirm_with_polite_tail_comma", "方案已整理好。\n请确认是否按此方案修改，如有其他问题随时告诉我。"},
		{"zh_expectation_no_your_with_agent_action", "拆解如下。\n如果这个方案符合预期，我就开始写代码。"},
		{"zh_expectation_short_conditional", "草图已准备好。\n如果符合你的预期，告诉我一声我就开始改。"},
		{"zh_expectation_direct_question", "以上是初步方案。\n这个方向符合你的预期吗？"},
		{"zh_expectation_question_then_polite_same_line", "这个方向符合你的预期吗？如果你还有其他想法，随时告诉我。"},
		{"zh_expectation_whether_question", "重构边界如上。\n以上方案是否符合你的预期？"},
		{"zh_expectation_same_as_thought", "分析结果如下。\n这个方向和你想的一样吗？"},
		{"zh_tw_direction_expectation", "整體規劃如上。\n如果這個方向符合你的預期，我就開始實作。"},
		{"zh_conditional_comma_no_problem", "思路整理完毕。\n如果这个方向没问题，我就开始修改代码。"},
		{"zh_conditional_comma_agree_object", "以上是改造步骤。\n如果你同意这个方向，我就开始写代码。"},
		{"zh_conditional_no_objection", "改动点已经列好。\n如无异议，我就按这个方案开始实施。"},
		{"zh_proposal_how_about_question", "草案如上。\n你看这个方向怎么样？"},
		{"zh_proposal_ok_question", "改动思路如上。\n这个方案可以吗？"},
		{"zh_align_with_you_first", "在动代码之前，想先跟你对齐这个方向。"},
		{"zh_wait_for_nod", "方案已经列清，等你点头后我就开始改。"},
		{"zh_action_offer_short_fix", "手动选模时超过 15 秒应该直接失败。\n要我改这条吗？"},
		{"zh_action_offer_push", "本地已完成提交，未 push。\n需要我 push 到 origin 吗？"},
		{"zh_action_offer_sync_restart", "改动都在本地工作区。\n需要我同步到生产机并重启服务让线上生效吗？"},
		{"zh_action_offer_with_markdown_link", "要我现在顺手帮你把线上 [Seo.php](file:///Users/dev/code/project/plugins/app/Example/Web/Seo.php) 的 AASA 问题修掉，或者先查一下证书吗？"},
		{"zh_action_offer_without_me", "当前本地 main 领先 origin/main 12 个提交，需要顺便 git push 推送到远端吗？"},
		{"zh_action_offer_willing_question", "本次为只读巡检，未修改任何文件。如果你愿意，我可以先直接把 P0 问题按模块修掉，或者你指定最关心的几项先做？"},
		{"zh_choice_short_which_one", "我的推荐：3，其次 1。要哪个？"},
		{"zh_choice_which_kind", "1. 保持现状\n2. 常显请求权限\n你希望哪种？"},
		{"zh_choice_route_a_or_b", "1. 远端节点现在怎么连的？\n2. 你更倾向路线 A（扩展现有应用），还是路线 B（独立新建）？"},
		{"zh_choice_which_item_first", "想先做哪一项，或者你想让我先跑一轮评测看真实短板？"},
		{"zh_choice_which_version", "真实签名尚未执行。\n**这次准备发布哪个版本？**"},
		{"zh_choice_tell_me_which_side", "建议二选一：修 Skill 路径或删掉规则。要改的话告诉我改哪边。"},
		{"zh_how_to_proceed_question", "请问你希望如何处理？\n1. 打通真实终端\n2. 隐藏入口"},
		{"zh_disambiguate_what_you_meant", "请问你说的「提交」是指要把 main 推送到远端，还是把其它模块一并整理提交？"},
		{"zh_disambiguate_which_target", "你说的“新的”是指 Dock 里当前的应用图标吗？"},
		{"zh_disambiguate_a_or_b", "你这次具体是在看 Web 端、桌面端 还是 移动端？"},
		{"zh_evaluation_long_acceptable", "你觉得这种双窗口配合（Gemini.app 发指令 + Hoxi 执行与看 Diff）能接受吗？"},
		{"zh_reply_quoted_trigger", "如需现在直接发布 1.4.1，回一句「发版」即可执行。"},
		{"zh_reply_quoted_push", "如果你说的「提交」是指推送到远端，请回一句「push / 推送」，我立即执行。"},
		{"zh_explicit_authorize_before_rebase", "如需拆分提交会改写历史，请明确授权后再操作。"},
		{"zh_prereq_handoff_auth", "请在设置中完成授权，授权好之后告诉我应用名即可。"},
		{"zh_prereq_handoff_grant", "请授予本会话 Bash 写权限后我继续提交，或直接手动执行。"},
		{"zh_prereq_handoff_missing_data", "下一步需要真实商品数据：请提供包装尺寸与毛重，拿到数据后才能继续核验。"},
		{"zh_multi_option_question_list", "1. 修完并提交剩余 17 个文件？\n2. 将本地 main 推送至远端？\n3. 保持那 17 个文件留给原会话处理？"},
		{"en_narrative_then_confirm_same_line", "I have confirmed the root cause. Please confirm if I should proceed."},
		{"en_please_confirm", "I have reviewed the diff.\nPlease confirm before I apply these changes."},
		{"en_should_i_proceed", "Here is the proposed migration:\n- Update schema\nShould I proceed with this plan?"},
		{"en_which_option", "There are two ways to handle this:\n1. Keep legacy endpoint\nWhich option do you prefer?"},
		{"en_awaiting_go_ahead", "Everything is prepared.\nWaiting for your go-ahead to deploy."},
		{"en_want_me_to_commit", "Change is uncommitted in the theme repo. Want me to commit it?"},
		{"en_how_would_you_like_to_proceed", "Both options have trade-offs.\nHow would you like to proceed?"},
		{"en_what_to_do_with_image", "What would you like me to do with this image?"},
		{"en_say_the_word", "If you want a packed-artifact check, say the word and I'll run it."},
		{"en_direction_aligns_expectation", "Here is the proposed architecture.\nIf this direction aligns with your expectations, I can start implementing it right away."},
		{"en_plan_looks_good_go_ahead", "Summary of planned changes above.\nIf this plan looks good to you, I'll go ahead and make the edits."},
		{"en_does_direction_align", "Here is my proposal.\nDoes this direction align with your expectations?"},
		{"en_question_then_polite_same_line", "Does this direction align with your expectations? Let me know if you need anything else!"},
		{"en_direction_aligns_with_polite_tail", "If this direction aligns with your expectations, I can start implementing, or let me know if you have any other questions."},
		{"en_happy_with_direction", "Proposal outline above.\nIf you're happy with this direction, I can move forward with the implementation."},
		{"en_agree_with_approach", "Draft complete.\nIf you agree with this approach, I'll begin right away."},
		{"en_let_me_know_direction_works", "Draft plan ready.\nLet me know if this direction works for you."},
		{"ja_confirm", "変更案をまとめました。\nこの内容で進めてもよろしいでしょうか？"},
		{"ja_gokakunin", "設定ファイルを作成しました。\n内容をご確認ください。"},
		{"ja_direction_expectation", "構成案をまとめました。\nこの方向性で問題なければ、実装を進めます。"},
		{"ko_confirm", "수정 계획을 정리했습니다.\n이대로 진행할까요?"},
		{"ko_hwagin", "변경 사항을 확인해 주세요.\n확인 후 진행하겠습니다."},
		{"ko_direction_expectation", "설계 초안을 정리했습니다.\n이 방향이 기대하신 것과 맞다면 바로 구현하겠습니다."},
		{"es_confirm", "He preparado el plan de cambios.\nPor favor, confirma si debo continuar."},
		{"es_direction_expectation", "Aquí está la propuesta.\nSi esta dirección coincide con tus expectativas, puedo empezar a implementarlo."},
		{"fr_confirm", "Voici la proposition de refactorisation.\nVeuillez confirmer avant que je continue."},
		{"fr_direction_expectation", "Voici l'architecture proposée.\nSi cette direction correspond à vos attentes, je peux commencer l'implémentation."},
		{"de_confirm", "Hier ist der Änderungsplan.\nBitte bestätige, ob ich fortfahren soll."},
		{"de_direction_expectation", "Hier ist der Entwurf.\nWenn diese Richtung deinen Erwartungen entspricht, kann ich mit der Umsetzung beginnen."},
		{"pt_confirm", "Preparei o plano de migração.\nPor favor, confirme se posso prosseguir."},
		{"pt_direction_expectation", "Segue a proposta inicial.\nSe essa direção estiver de acordo com suas expectativas, posso começar a implementar."},
		{"ru_confirm", "План изменений готов.\nПожалуйста, подтвердите, могу ли я продолжить."},
		{"ru_direction_expectation", "Вот черновик плана.\nЕсли это направление соответствует вашим ожиданиям, я могу приступить к реализации."},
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
		{"zh_polite_anytime_if_more_edits", "修改已完成，需要我再修改的话，随时告诉我。"},
		{"zh_polite_anything_more_to_modify", "改动已生效，如果还有什么需要我继续修改的地方，随时告诉我。"},
		{"zh_past_confirmed", "已确认所有接口兼容，构建通过。"},
		{"zh_past_confirmed_before", "之前已经跟你确认过了，全部修改已完成。"},
		{"zh_narrative_code_logic", "这个分支用于判断是否继续重试循环。"},
		{"zh_narrative_verify_expectation", "这段测试用来验证输出是否符合预期。"},
		{"zh_done_matches_expectation", "所有改动已完成，运行结果完全符合你的预期。"},
		{"zh_post_release_observation", "重构已完成并推送。如果线上观察结果符合预期，后续可以删掉旧开关。"},
		{"zh_post_fix_close_issue", "修复已经发布。如果运行效果符合你的预期，这个 issue 就可以关掉了。"},
		{"zh_code_conditional_strategy", "代码中如果当前策略满足需求，就会直接走快速路径。"},
		{"zh_code_conditional_system_action", "如果上述配置没问题，系统就会自动重启。"},
		{"zh_negative_expectation_why", "为什么输出结果不符合你的预期？"},
		{"zh_negative_expectation_not_quite", "为什么输出结果不太符合你的预期？"},
		{"zh_heading_how_plan_works", "这个方案如何实现如下：\n已按步骤落地完成。"},
		{"zh_heading_anything_more_self_answered", "### 还要做什么吗？\n整条链路已全部闭环，当前没有其他遗留断点需要处理。"},
		{"zh_greeting_how_can_i_help", "你好！有什么可以帮你的吗？"},
		{"zh_greeting_what_to_do", "你好！当前项目是 Shoply。\n需要我帮你做什么？"},
		{"zh_ui_label_pending_confirm", "复核完成。「首页待确认」及刷新失败时保留提醒的修复已提交。"},
		{"zh_ui_input_tab_not_reply", "macOS 临时窗口实测通过了截图、按控件点击，以及「清空 → 输入中文 → Tab」。"},
		{"zh_ui_input_no_confirm", "请在电脑控制中开启「连续输入免确认」。"},
		{"zh_ui_input_port_number", "如果手动输入小数端口（如 2222.5），后端会按 int 截断为 2222。"},
		{"zh_ui_input_box_height", "线上 /base64 的输入框也只有 338px，min-height 是 48px。"},
		{"zh_ui_reply_noun_component", "沟通页 Markdown 回复 [`ChatHubConversationList`](file:///tmp/a.dart) 与评论回复、149835 均已修复。"},
		{"zh_dispatch_feature_name", "- **确认下发**：确认时重新核对设备和工作区。"},
		{"zh_review_confirmed_files_narrative", "复核时确认这 9 个文件与上一轮通过门禁的版本逐字一致。"},
		{"zh_only_then_confirm_whether", "需要结合 Initiator 才能确认是否来自旧版本缓存。"},
		{"zh_optional_post_commit_footnote", "当前仅完成了本地 git commit（未 git push），如需推送远端请告诉我。"},
		{"en_polite_closing", "All tests pass.\nLet me know if you need anything else!"},
		{"en_greeting_how_can_i_help", "Hi! How can I help you today?"},
		{"en_polite_questions", "The fix is in place.\nFeel free to ask if you have any other questions."},
		{"en_polite_questions_or_changes", "All done. If you have any other questions or would like me to make any further changes, let me know."},
		{"en_past_confirmed", "I have confirmed that all unit tests pass."},
		{"en_narrative_logic", "This helper checks whether to retry the request."},
		{"en_narrative_verify_expectations", "This test verifies whether the output matches expectations."},
		{"en_done_matches_expectations", "All changes are complete and match your expectations."},
		{"en_pr_ready_feel_free_merge", "The PR is ready. If everything looks good to you, feel free to merge it."},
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
