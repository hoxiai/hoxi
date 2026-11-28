package runner

import (
	"regexp"
	"strings"
)

const awaitingReplyTailLines = 3

var (
	inlineThinkClosedRe   = regexp.MustCompile(`(?is)<think(?:ing)?>.*?</think(?:ing)?>`)
	inlineThinkUnclosedRe = regexp.MustCompile(`(?is)<think(?:ing)?>.*$`)
	markdownRuleLineRe    = regexp.MustCompile(`^[\s\-*_—─━=]{3,}$`)
	markdownBulletLeadRe  = regexp.MustCompile(`^\s*(?:>+\s*)*(?:#{1,6}\s+)?(?:(?:[-*•+]\s+(?:\[[ xX]\]\s+)?)|(?:\d+[.)、]\s+))?`)
	sentenceSplitRe       = regexp.MustCompile(`[。！!;；]+|\.\s+`)
	multiSpaceRe          = regexp.MustCompile(`\s+`)

	// Generic polite closings that LLMs append to completed turns. They must never
	// turn a finished session into "awaiting confirmation".
	awaitingReplyPoliteClosingPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?:如果|若|如)(?:你|您)?(?:还|還)?有(?:其他|其它|别的|別的|任何|更多)?(?:问题|問題|需求|需要|疑问|疑問|想法|建议|建議)`),
		regexp.MustCompile(`(?:有|如)(?:任何|其他|其它|进一步|進一步)?(?:问题|問題|需要|需求|调整|調整|修改)(?:请|請)?(?:随时|隨時)?(?:告诉|告訴|告知|联系|聯繫|说|說|问|問)`),
		regexp.MustCompile(`(?:欢迎|歡迎)?(?:随时|隨時)(?:告诉|告訴|告知|联系|聯繫|提问|提問|找我|说|說)`),
		regexp.MustCompile(`(?:还有什么|還有什麼|还有没有|還有沒有)(?:其他|其它|别的|別的)?(?:可以|能)(?:帮|幫)(?:你|您)`),
		regexp.MustCompile(`(?:希望|祝)(?:这对|這對|对|對)?(?:你|您)?(?:有帮助|有幫助|使用愉快|顺利|順利)`),
		regexp.MustCompile(`(?i)\b(?:let\s+me\s+know|feel\s+free\s+to\s+(?:ask|reach\s+out)|just\s+(?:ask|say|tell\s+me))\s+if\s+(?:you\s+)?(?:need|have|want|would\s+like)\s+(?:anything\s+else|any\s+(?:other|further|more)?\s*(?:questions?|help|changes?|adjustments?))\b`),
		regexp.MustCompile(`(?i)\bif\s+you\s+(?:need|have|want|would\s+like)\s+(?:anything\s+else|any\s+(?:other|further|more)?\s*(?:questions?|help|changes?|adjustments?))\b.{0,40}\b(?:let\s+me\s+know|feel\s+free|just\s+ask|happy\s+to\s+help)\b`),
		regexp.MustCompile(`(?i)\b(?:is\s+there\s+anything\s+else\s+i\s+can\s+help|hope\s+this\s+helps|happy\s+to\s+help\s+if\s+you\s+need)\b`),
		regexp.MustCompile(`(?:他に|ほかに)(?:ご質問|ご要望|何か|お手伝いできること)|お気軽にお知らせください|お役に立てれば幸い`),
		regexp.MustCompile(`추가로\s*(?:필요한|궁금한)|더\s*궁금한\s*점이\s*있으|도움이\s*되었으면`),
		regexp.MustCompile(`(?i)(?:avísame|dime)\s+si\s+necesitas\s+algo\s+más|n['’]hésitez\s+pas\s+si\s+vous\s+avez\s+d['’]autres\s+questions|lass\s+(?:es\s+)?mich\s+wissen,\s*wenn\s+du\s+noch\s+etwas\s+brauchst|me\s+avise\s+se\s+precisar\s+de\s+mais\s+alguma\s+coisa`),
	}

	// Code/narrative descriptions that talk ABOUT checking or confirming rather
	// than asking the user to confirm.
	awaitingReplyNarrativePatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?:判断|判斷|检查|檢查|决定|決定|控制|校验|校驗|用于|用於|用来|用來)(?:是否|能否|确认|確認)`),
		regexp.MustCompile(`(?:已|已经|已經|经|經|均已)(?:确认|確認|核对|核對)`),
		regexp.MustCompile(`(?i)\b(?:i(?:'ve|\s+have)?\s+(?:already\s+)?confirmed|checks?\s+whether|decides?\s+whether|determines?\s+whether)\b`),
		regexp.MustCompile(`確認(?:しました|済み)|확인(?:했습니다|하였|완료)`),
	}

	// Multilingual explicit confirmation / follow-up decision cues.
	awaitingReplyConfirmPatterns = []*regexp.Regexp{
		// Chinese (Simplified & Traditional)
		regexp.MustCompile(`(?:请|請|烦请|煩請|麻烦|麻煩|需要你|需要您|需你|需您|请你|請你|请您|請您|待你|待您|先)(?:再)?(?:确认|確認|核对|核對|拍板|定夺|定奪|批准)`),
		regexp.MustCompile(`(?:等待|等你|等您|待)(?:你的|您的)?(?:确认|確認|回复|回覆|反馈|反饋|决定|決定|选择|選擇|拍板|指示|批准|同意)`),
		regexp.MustCompile(`(?:确认|確認)(?:一下|后(?:我|再|开始|開始|继续|繼續|执行|執行|修改|改动|改動|实施|實施|推进|推進)|後(?:我|再|開始|繼續|執行|修改|改動|實施|推進)|无误后|無誤後|没问题后|沒問題後|没问题再|沒問題再|没问题的话|沒問題的話|是否|能否|要不要)`),
		regexp.MustCompile(`(?:回复|回覆|输入|輸入).{0,8}(?:确认|確認|继续|繼續|同意|执行|執行|好的|开始|開始|数字|數字|编号|編號|选项|選項|方案|[AaBb123])`),
		regexp.MustCompile(`(?:^|[，,。；;：:\s])(?:请问|請問)?(?:是否|要不要|可否|能否|需要我|要我).{0,18}(?:继续|繼續|开始|開始|执行|執行|动手|動手|实施|實施|修改|改动|改動|应用|應用|落地|推进|推進|提交|发布|發布|部署|推送|覆盖|覆蓋|删除|刪除|切换|切換|采用|採用|按此|按这个|按這個|按上面|按以上)`),
		regexp.MustCompile(`(?:同意|认可|認可|确认|確認|没问题|沒問題|可行|可以)(?:的话|的話|后|後|我就|就|即可).{0,12}(?:继续|繼續|开始|開始|执行|執行|动手|動手|修改|改动|改動|实施|實施|推进|推進|落地)`),
		regexp.MustCompile(`(?:你|您)(?:看|觉得|覺得).{0,12}(?:可以吗|可以嗎|行吗|行嗎|合适吗|合適嗎|可行吗|可行嗎|没问题吗|沒問題嗎|没问题吧|沒問題吧)[？?]?`),
		regexp.MustCompile(`(?:你|您)(?:看|想|打算|准备|準備|倾向|傾向|偏好|选择|選擇|觉得|覺得).{0,10}(?:选|選|用|走|采用|採用)?(?:哪[个種种一]|方案|选项|選項)`),
		regexp.MustCompile(`(?:请|請)(?:选择|選擇|挑选|挑選|指定|告知|告诉|告訴).{0,14}(?:哪[个種种一]|方案|选项|選項|你的决定|你的決定|你的选择|你的選擇|是否)`),

		// English
		regexp.MustCompile(`(?i)\bplease\s+(?:confirm|approve|verify\s+and\s+confirm)\b`),
		regexp.MustCompile(`(?i)\bconfirm\b.{0,40}\b(?:if|whether|before|to\s+proceed|to\s+continue|this|the\s+plan|option|approach|which|go\s+ahead|apply|execute|start|below|above)\b`),
		regexp.MustCompile(`(?i)\b(?:awaiting|waiting\s+for)\s+(?:your\s+)?(?:confirmation|approval|reply|response|decision|go-ahead|sign-off|input)\b`),
		regexp.MustCompile(`(?i)\bbefore\s+i\s+(?:proceed|continue|start|edit|modify|apply|implement|execute|run|commit|push|deploy|delete|make\s+(?:any|these)\s+changes)\b`),
		regexp.MustCompile(`(?i)\b(?:once|after|when)\s+you\s+(?:confirm|approve|decide|choose)\b`),
		regexp.MustCompile(`(?i)\b(?:shall|should)\s+i\s+(?:proceed|continue|go\s+ahead|start|implement|apply|execute|make\s+these\s+changes|commit|push|deploy|switch)\b`),
		regexp.MustCompile(`(?i)\bwould\s+you\s+like\s+me\s+to\s+(?:proceed|continue|go\s+ahead|start|implement|apply|execute|make\s+these\s+changes|switch)\b`),
		regexp.MustCompile(`(?i)\bdo\s+you\s+(?:want\s+me\s+to\s+(?:proceed|continue|go\s+ahead|implement|apply)|approve\s+(?:this|the)|confirm|prefer\s+(?:option|approach))\b`),
		regexp.MustCompile(`(?i)\bwhich\s+(?:option|approach|plan|direction|one|strategy)\s+(?:do\s+you\s+prefer|would\s+you\s+like|should\s+(?:i|we))\b`),
		regexp.MustCompile(`(?i)\b(?:reply|respond)\s+(?:with\s+)?(?:["']?(?:yes|confirm|ok|proceed|approve|go|1|2|a|b)["']?|your\s+(?:choice|decision|preference))\b`),
		regexp.MustCompile(`(?i)\bgive\s+(?:me\s+)?the\s+go-ahead\b|\bready\s+for\s+(?:your\s+)?(?:confirmation|approval|go-ahead)\b`),
		regexp.MustCompile(`(?i)\blet\s+me\s+know\s+(?:which\s+(?:option|approach|one)|whether\s+(?:to|i\s+should|you(?:'d|\s+would)\s+like\s+me\s+to)|if\s+i\s+should\s+(?:proceed|continue|go\s+ahead)|how\s+you(?:'d|\s+would)\s+like\s+to\s+proceed)\b`),

		// Japanese
		regexp.MustCompile(`ご確認(?:ください|いただけますか|をお願い|の上|後|待ち)|確認(?:してください|をお願いします|後|待ち)`),
		regexp.MustCompile(`(?:進め|続行し|実行し|適用し|変更し)て(?:も)?(?:よろしい|よい|いい)(?:でしょうか|ですか)`),
		regexp.MustCompile(`どちら(?:の案|の方法|にしますか|を選|がよい|がよろしい)|お選びください|ご指示ください|承認をお待ちして`),

		// Korean
		regexp.MustCompile(`확인해\s*주세요|확인\s*부탁드립니다|확인\s*후\s*(?:진행|수정|실행|적용)|확인\s*대기|승인해\s*주세요`),
		regexp.MustCompile(`(?:계속\s*)?(?:진행|적용|실행|수정)(?:할까요|해도\s*될까요)`),
		regexp.MustCompile(`어느\s*(?:방안|옵션|방법|안)|선택해\s*주세요`),

		// Spanish, French, German, Portuguese, Russian
		regexp.MustCompile(`(?i)(?:por\s+favor,?\s*confirma|confirma\s+(?:si|antes\s+de|qué\s+opción)|(?:puedo|debo)\s+(?:proceder|continuar|aplicar)|qué\s+opción\s+prefieres|esperando\s+tu\s+confirmación)`),
		regexp.MustCompile(`(?i)(?:veuillez\s+confirmer|merci\s+de\s+confirmer|confirmez(?:-moi)?\s+(?:si|avant\s+de|quelle\s+option)|puis-je\s+(?:procéder|continuer|appliquer)|quelle\s+option\s+préférez-vous|en\s+attente\s+de\s+votre\s+confirmation)`),
		regexp.MustCompile(`(?i)(?:bitte\s+bestätig|bestätige\s+(?:bitte|ob|vorher)|soll\s+ich\s+(?:fortfahren|weitermachen|das\s+umsetzen|die\s+änderungen)|welche\s+option\s+bevorzug|warte\s+auf\s+(?:deine|ihre)\s+bestätigung)`),
		regexp.MustCompile(`(?i)(?:por\s+favor,?\s*confirme|confirme\s+(?:se|antes\s+de|qual\s+opção)|posso\s+(?:prosseguir|continuar|aplicar)|qual\s+opção\s+(?:você\s+)?prefere|aguardando\s+(?:sua\s+)?confirmação)`),
		regexp.MustCompile(`(?i)(?:пожалуйста,?\s*подтвердите|подтвердите,?\s*(?:пожалуйста|что|перед|какой)|могу\s+ли\s+я\s+(?:продолжить|приступить|применить)|какой\s+вариант\s+(?:вы\s+)?предпочитаете|жду\s+вашего\s+подтверждения)`),
	}
)

// DetectAwaitingReply inspects only the last 3 non-empty lines of the final
// assistant reply (ignoring thinking tags and fenced code blocks) and returns
// true when there is an explicit multilingual confirmation/decision prompt
// directed at the user.
func DetectAwaitingReply(text string) bool {
	lines := extractLastNonEmptyLines(text, awaitingReplyTailLines)
	if len(lines) == 0 {
		return false
	}
	for _, rawLine := range lines {
		line := normalizeTailLine(rawLine)
		if line == "" {
			continue
		}
		for _, clause := range splitLineClauses(line) {
			if matchesAnyPattern(clause, awaitingReplyPoliteClosingPatterns) {
				continue
			}
			if matchesAnyPattern(clause, awaitingReplyNarrativePatterns) {
				continue
			}
			if matchesAnyPattern(clause, awaitingReplyConfirmPatterns) {
				return true
			}
		}
	}
	return false
}

func splitLineClauses(line string) []string {
	parts := sentenceSplitRe.Split(line, -1)
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if trimmed := strings.TrimSpace(part); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func extractLastNonEmptyLines(text string, limit int) []string {
	if limit <= 0 || strings.TrimSpace(text) == "" {
		return nil
	}
	cleaned := inlineThinkClosedRe.ReplaceAllString(text, "")
	cleaned = inlineThinkUnclosedRe.ReplaceAllString(cleaned, "")
	cleaned = strings.ReplaceAll(cleaned, "\r\n", "\n")
	cleaned = strings.ReplaceAll(cleaned, "\r", "\n")

	rawLines := strings.Split(cleaned, "\n")
	visible := make([]string, 0, len(rawLines))
	inFence := false
	var fenceChar byte
	fenceLen := 0

	for _, line := range rawLines {
		trimmed := strings.TrimSpace(line)
		if char, n, ok := parseFencePrefix(trimmed); ok {
			if !inFence {
				inFence = true
				fenceChar = char
				fenceLen = n
				continue
			}
			if char == fenceChar && n >= fenceLen && strings.TrimSpace(trimmed[n:]) == "" {
				inFence = false
				fenceChar = 0
				fenceLen = 0
				continue
			}
		}
		if inFence {
			continue
		}
		if trimmed == "" || markdownRuleLineRe.MatchString(trimmed) {
			continue
		}
		visible = append(visible, trimmed)
	}

	if len(visible) <= limit {
		return visible
	}
	return visible[len(visible)-limit:]
}

func parseFencePrefix(trimmed string) (byte, int, bool) {
	if len(trimmed) < 3 {
		return 0, 0, false
	}
	ch := trimmed[0]
	if ch != '`' && ch != '~' {
		return 0, 0, false
	}
	n := 0
	for n < len(trimmed) && trimmed[n] == ch {
		n++
	}
	if n < 3 {
		return 0, 0, false
	}
	return ch, n, true
}

func normalizeTailLine(line string) string {
	s := markdownBulletLeadRe.ReplaceAllString(line, "")
	s = strings.ReplaceAll(s, "**", "")
	s = strings.ReplaceAll(s, "__", "")
	s = strings.ReplaceAll(s, "`", "")
	s = multiSpaceRe.ReplaceAllString(strings.TrimSpace(s), " ")
	return s
}

func matchesAnyPattern(text string, patterns []*regexp.Regexp) bool {
	for _, re := range patterns {
		if re.MatchString(text) {
			return true
		}
	}
	return false
}

// extractFinalTurnAssistantText returns the final assistant text after the last
// tool call in the latest turn, or false when the turn errored or aborted.
func extractFinalTurnAssistantText(turns []MessageTurn) (string, bool) {
	if len(turns) == 0 {
		return "", false
	}
	start := len(turns)
	for start > 0 && turns[start-1].Info.Role != "user" {
		start--
	}
	finalText := ""
	hasAssistant := false
	for _, turn := range turns[start:] {
		if turn.Info.Role != "assistant" {
			continue
		}
		hasAssistant = true
		if turn.Info.Error != nil {
			return "", false
		}
		finish := strings.ToLower(strings.TrimSpace(turn.Info.Finish))
		if finish == "error" || finish == "aborted" {
			return "", false
		}
		for _, part := range turn.Parts {
			switch part.Type {
			case "text":
				if strings.TrimSpace(part.Text) != "" {
					finalText = part.Text
				}
			case "tool":
				finalText = ""
			}
		}
	}
	if !hasAssistant || strings.TrimSpace(finalText) == "" {
		return "", false
	}
	return finalText, true
}

func sessionTurnsNeedReply(turns []MessageTurn) bool {
	text, ok := extractFinalTurnAssistantText(turns)
	if !ok {
		return false
	}
	return DetectAwaitingReply(text)
}

func (s *Service) evaluateAwaitingReplyLockedState(sessionID string) (SessionInfo, bool) {
	rec, ok := s.store.Get(sessionID)
	if !ok {
		return SessionInfo{}, false
	}
	next := false
	if !rec.Subagent && rec.ParentID == "" && rec.ArchivedAt == 0 {
		next = sessionTurnsNeedReply(rec.Turns)
	}
	updated, found, changed, err := s.store.SetAwaitingReply(sessionID, next)
	if err != nil || !found || !changed {
		return SessionInfo{}, false
	}
	return s.sessionInfo(updated), true
}

func (s *Service) clearAwaitingReplyState(sessionID string) (SessionInfo, bool) {
	updated, found, changed, err := s.store.SetAwaitingReply(sessionID, false)
	if err != nil || !found || !changed {
		return SessionInfo{}, false
	}
	return s.sessionInfo(updated), true
}

func (s *Service) syncAwaitingReplyAndBroadcast(sessionID string) {
	if info, changed := s.evaluateAwaitingReplyLockedState(sessionID); changed {
		s.broadcast(sessionID, SSEEvent{
			Type:       "session.updated",
			Properties: map[string]interface{}{"info": info},
		})
	}
}
