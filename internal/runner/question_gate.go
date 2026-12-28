package runner

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	runnerQuestionID              = "que_rnr_"
	questionDismissedReason       = "The user dismissed this question."
	maxTrackedResolvedQuestionIDs = 512
)

type questionReply struct {
	Answers  [][]string
	Rejected bool
	Message  string
	Source   string
}

type pendingQuestion struct {
	req       map[string]interface{}
	sid       string
	msgID     string
	callID    string
	callKey   string
	questions []map[string]interface{}
	reply     chan questionReply
	done      chan struct{}
	result    questionReply
	answered  bool
}

type resolvedQuestionMeta struct {
	sid           string
	directory     string
	isPlanConsent bool
}

type resolvedQuestionRegistry struct {
	byID  map[string]resolvedQuestionMeta
	order []string
}

func (r *resolvedQuestionRegistry) record(id string, meta resolvedQuestionMeta) {
	if id == "" {
		return
	}
	if r.byID == nil {
		r.byID = make(map[string]resolvedQuestionMeta)
	}
	if _, exists := r.byID[id]; exists {
		return
	}
	r.byID[id] = meta
	r.order = append(r.order, id)
	for len(r.order) > maxTrackedResolvedQuestionIDs {
		evicted := r.order[0]
		r.order[0] = ""
		r.order = r.order[1:]
		delete(r.byID, evicted)
	}
	if cap(r.order) > maxTrackedResolvedQuestionIDs*2 && len(r.order) <= maxTrackedResolvedQuestionIDs {
		r.order = append([]string(nil), r.order...)
	}
}

func (r *resolvedQuestionRegistry) lookup(id string) (resolvedQuestionMeta, bool) {
	if id == "" || r.byID == nil {
		return resolvedQuestionMeta{}, false
	}
	meta, ok := r.byID[id]
	return meta, ok
}

func (r *resolvedQuestionRegistry) forgetSession(sessionID string) {
	if sessionID == "" || len(r.byID) == 0 {
		return
	}
	kept := r.order[:0]
	for _, id := range r.order {
		if meta, ok := r.byID[id]; ok && meta.sid == sessionID {
			delete(r.byID, id)
			continue
		}
		kept = append(kept, id)
	}
	r.order = kept
}

func (g *approvalGate) claimQuestionLocked(id string, pq *pendingQuestion, reply questionReply) bool {
	if pq == nil || pq.answered {
		return false
	}
	pq.answered = true
	g.resolvedQIDs.record(id, resolvedQuestionMeta{
		sid:           pq.sid,
		directory:     firstString(pq.req["directory"]),
		isPlanConsent: IsPlanConsentQuestion(pq.req),
	})
	delete(g.questions, id)
	select {
	case pq.reply <- reply:
	default:
	}
	return true
}

func (g *approvalGate) cancelSessionQuestionsLocked(sessionID, reason string) {
	for id, q := range g.questions {
		if q != nil && q.sid == sessionID && !q.answered {
			g.claimQuestionLocked(id, q, questionReply{
				Rejected: true,
				Message:  reason,
				Source:   "system",
			})
		}
	}
}

func (s *Service) resolveRunnerQuestionMeta(qid string) (sid, dir string, found bool, alreadyAnswered bool) {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	if pq := s.gate.questions[qid]; pq != nil {
		return pq.sid, firstString(pq.req["directory"]), true, pq.answered
	}
	if meta, ok := s.gate.resolvedQIDs.lookup(qid); ok {
		return meta.sid, meta.directory, true, true
	}
	return "", "", false, false
}

// submitRunnerQuestionReply performs a single atomic state transition on a
// pending runner question so concurrent Reply and Reject calls can never both
// report success.
func (s *Service) submitRunnerQuestionReply(
	qid string,
	validatePending func(*pendingQuestion) error,
	validateResolved func(resolvedQuestionMeta) error,
	buildReply func(*pendingQuestion) questionReply,
) error {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	pq := s.gate.questions[qid]
	if pq == nil {
		meta, ok := s.gate.resolvedQIDs.lookup(qid)
		if !ok {
			return ErrQuestionNotFound
		}
		if validateResolved != nil {
			if err := validateResolved(meta); err != nil {
				return err
			}
		}
		return ErrQuestionAlreadyAnswered
	}
	if validatePending != nil {
		if err := validatePending(pq); err != nil {
			return err
		}
	}
	if pq.answered {
		return ErrQuestionAlreadyAnswered
	}
	s.gate.claimQuestionLocked(qid, pq, buildReply(pq))
	return nil
}

type resolvedQuestion struct {
	questions []map[string]interface{}
	answers   [][]string
	output    string
	reason    string
	rejected  bool
	resolved  bool
}

func formatQuestionAnswers(questions []map[string]interface{}, answers [][]string) string {
	parts := make([]string, 0, len(questions))
	for i, q := range questions {
		qText := strings.TrimSpace(firstString(q["question"], q["header"]))
		var picked []string
		if i < len(answers) {
			for _, a := range answers[i] {
				if trimmed := strings.TrimSpace(a); trimmed != "" {
					picked = append(picked, trimmed)
				}
			}
		}
		ansText := "Unanswered"
		if len(picked) > 0 {
			ansText = strings.Join(picked, ", ")
		}
		parts = append(parts, fmt.Sprintf("%q=%q", qText, ansText))
	}
	return questionAnsweredPrefix + strings.Join(parts, ", ") + ". [ANSWER_RECEIVED — NOT AN ERROR: Do not retry ask_question; proceed immediately with the user's answers.]"
}

// AskInteractiveQuestion executes an interactive user-question round directly
// (used by the non-error hoxi_ask_question MCP tool) and returns the formatted
// answer text and answer matrix over a normal non-error result channel.
func (s *Service) AskInteractiveQuestion(
	ctx context.Context,
	sessionID, runtime, messageID string,
	rawArgs map[string]interface{},
) (output string, answers [][]string, rejected bool, err error) {
	if s == nil || s.store == nil {
		return "", nil, true, errors.New("runner service is unavailable")
	}
	sid := strings.TrimSpace(sessionID)
	rec, ok := s.store.Meta(sid)
	if !ok {
		return "", nil, true, errors.New("Hoxi session no longer exists")
	}
	questions := normalizeRunnerQuestions(rawArgs)
	if len(questions) == 0 {
		return "", nil, true, errors.New("at least one question with options is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	callID := "call_" + firstNonEmptyStr(strings.TrimSpace(messageID), "msg") + "_hoxi_q_" + randomHex(4)
	fakeHTTP, _ := http.NewRequestWithContext(ctx, http.MethodPost, "/", nil)
	cred := hookCredential{
		runtime:   firstNonEmptyStr(strings.TrimSpace(runtime), rec.Runtime),
		sessionID: sid,
		messageID: strings.TrimSpace(messageID),
	}
	_, reason := s.gateQuestion(fakeHTTP, cred, rec, BuiltInQuestionMCPToolName, rawArgs, callID)
	if resolved, ok := s.lookupSessionQuestion(sid, callID); ok && resolved.resolved {
		if resolved.rejected {
			return firstNonEmptyStr(resolved.reason, questionDismissedReason), nil, true, nil
		}
		return firstNonEmptyStr(resolved.output, reason), resolved.answers, false, nil
	}
	return firstNonEmptyStr(reason, questionDismissedReason), nil, true, nil
}

func normalizeAnswerMatrix(raw [][]string, questionCount int) [][]string {
	out := make([][]string, 0, max(len(raw), questionCount))
	for _, group := range raw {
		clean := make([]string, 0, len(group))
		for _, item := range group {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				clean = append(clean, trimmed)
			}
		}
		out = append(out, clean)
	}
	for len(out) < questionCount {
		out = append(out, []string{})
	}
	return out
}

func (s *Service) gateQuestion(r *http.Request, cred hookCredential, rec SessionRecord, toolName string, rawArgs map[string]interface{}, callID string) (string, string) {
	questions := normalizeRunnerQuestions(rawArgs)
	if len(questions) == 0 {
		return "allow", ""
	}
	callID = strings.TrimSpace(callID)
	if callID == "" {
		callID = "call_" + firstNonEmptyStr(cred.messageID, "msg") + "_question"
	}
	callKey := cred.sessionID + "\x00" + callID

	s.gate.mu.Lock()
	if existing := s.gate.questionsByCallKey[callKey]; existing != nil {
		s.gate.mu.Unlock()
		select {
		case <-existing.done:
			return questionHookDecision(existing.questions, existing.result)
		case <-r.Context().Done():
			return hookDecisionDeny, questionDismissedReason
		}
	}

	id := runnerQuestionID + randomHex(12)
	limit := s.approvalWaitLimitForRuntime(cred.runtime)
	nowMs := time.Now().UnixMilli()
	req := map[string]interface{}{
		"id":        id,
		"sessionID": cred.sessionID,
		"directory": firstNonEmptyStr(rec.WorktreePath, rec.ProjectDir),
		"surface":   NormalizeSessionSurface(rec.Surface, firstNonEmptyStr(rec.ProjectDir, rec.WorktreePath)),
		"questions": questions,
		"createdAt": nowMs,
		"tool": map[string]interface{}{
			"messageID": cred.messageID,
			"callID":    callID,
		},
	}
	stampSubagentOrigin(req, cred.subagentSessionID)
	if planMeta, ok := rawArgs["plan"].(map[string]interface{}); ok && len(planMeta) > 0 {
		req["plan"] = planMeta
		req["kind"] = "plan_consent"
	}
	if limit > 0 {
		req["expiresAt"] = nowMs + limit.Milliseconds()
	}
	pq := &pendingQuestion{
		req:       req,
		sid:       cred.sessionID,
		msgID:     cred.messageID,
		callID:    callID,
		callKey:   callKey,
		questions: questions,
		reply:     make(chan questionReply, 1),
		done:      make(chan struct{}),
	}
	s.gate.questions[id] = pq
	s.gate.questionsByCallKey[callKey] = pq
	s.gate.mu.Unlock()

	s.seedQuestionToolPart(cred, callID, questions, nowMs)
	if s.status != nil {
		s.status.SetPendingQuestion(id, cred.sessionID, true)
	}
	s.broadcast(cred.sessionID, SSEEvent{Type: "question.asked", Properties: req})

	policy := s.ApprovalPolicy()
	timeoutReason := approvalTimeoutReason(policy)
	if policy.Mode == ApprovalModeUnattended {
		timeoutReason = unattendedQuestionTimeoutReason()
	}
	result := questionReply{
		Rejected: true,
		Message:  timeoutReason,
		Source:   approvalSourceTimeout,
	}
	timer := time.NewTimer(limit)
	defer timer.Stop()
	gotReply := false
	timedOut := false
	select {
	case result = <-pq.reply:
		gotReply = true
	case <-r.Context().Done():
		result = questionReply{
			Rejected: true,
			Message:  questionDismissedReason,
			Source:   "system",
		}
	case <-timer.C:
		timedOut = true
	}

	// Atomically claim the one-shot transition if no client won yet, or honor
	// a reply that already won and returned success right as timeout/cancel fired.
	s.gate.mu.Lock()
	if !pq.answered {
		pq.answered = true
		s.gate.resolvedQIDs.record(id, resolvedQuestionMeta{
			sid:           pq.sid,
			directory:     firstString(pq.req["directory"]),
			isPlanConsent: IsPlanConsentQuestion(pq.req),
		})
		delete(s.gate.questions, id)
	} else if !gotReply {
		select {
		case accepted := <-pq.reply:
			result = accepted
			timedOut = false
		default:
		}
	}
	s.gate.mu.Unlock()

	if timedOut {
		s.rememberDeferred(cred.sessionID, id, "timeout", "question")
		s.noteTurn(cred.sessionID, "timeout")
	}

	decision, reason := questionHookDecision(questions, result)
	resolved := resolvedQuestion{
		questions: questions,
		answers:   result.Answers,
		output:    reason,
		reason:    reason,
		rejected:  result.Rejected,
		resolved:  true,
	}

	s.gate.mu.Lock()
	pq.result = result
	close(pq.done)
	delete(s.gate.questions, id)
	if s.gate.questionsByCallKey[callKey] == pq {
		delete(s.gate.questionsByCallKey, callKey)
	}
	s.gate.resolvedQuestions[callKey] = resolved
	s.gate.resolvedQuestions[cred.sessionID+"\x00latest"] = resolved
	s.gate.mu.Unlock()

	if s.status != nil {
		s.status.SetPendingQuestion(id, cred.sessionID, false)
	}
	s.finalizeQuestionToolPart(cred, callID, resolved, time.Now().UnixMilli())
	if result.Rejected {
		s.broadcast(cred.sessionID, SSEEvent{
			Type: "question.rejected",
			Properties: map[string]interface{}{
				"sessionID": cred.sessionID,
				"requestID": id,
			},
		})
	} else {
		s.broadcast(cred.sessionID, SSEEvent{
			Type: "question.replied",
			Properties: map[string]interface{}{
				"sessionID": cred.sessionID,
				"requestID": id,
				"answers":   result.Answers,
			},
		})
	}
	return decision, reason
}

func questionHookDecision(questions []map[string]interface{}, result questionReply) (string, string) {
	if result.Rejected {
		reason := strings.TrimSpace(result.Message)
		if reason == "" {
			reason = questionDismissedReason
		}
		return hookDecisionDeny, reason
	}
	return hookDecisionDeny, formatQuestionAnswers(questions, result.Answers)
}

func findTurnAndQuestionPart(turns []MessageTurn, msgID, callID string) (hasMsg bool, existing *MessagePart) {
	for i := len(turns) - 1; i >= 0; i-- {
		if msgID != "" && turns[i].Info.ID == msgID {
			hasMsg = true
		}
		for j := len(turns[i].Parts) - 1; j >= 0; j-- {
			p := turns[i].Parts[j]
			if p.Type == "tool" && callID != "" && p.CallID == callID {
				cp := clonePart(p)
				return true, &cp
			}
		}
	}
	return hasMsg, nil
}

func agyToolPartIDFromCallID(msgID, callID string) string {
	prefix := "call_" + msgID + "_"
	if msgID == "" || !strings.HasPrefix(callID, prefix) {
		return ""
	}
	stepSuffix := strings.TrimPrefix(callID, prefix)
	if stepSuffix == "" || stepSuffix == "0" {
		return ""
	}
	for i := 0; i < len(stepSuffix); i++ {
		if stepSuffix[i] < '0' || stepSuffix[i] > '9' {
			return ""
		}
	}
	return "prt_" + msgID + "_tool_" + stepSuffix
}

func (s *Service) seedQuestionToolPart(cred hookCredential, callID string, questions []map[string]interface{}, nowMs int64) {
	rec, ok := s.store.Get(cred.sessionID)
	if !ok {
		return
	}
	hasMsg, existing := findTurnAndQuestionPart(rec.Turns, cred.messageID, callID)
	if existing != nil {
		if existing.State == nil {
			existing.State = &ToolState{Status: "running", Time: &PartTime{Start: nowMs}}
		}
		if existing.State.Input == nil {
			existing.State.Input = make(map[string]interface{})
		}
		if !hasQuestionsInput(existing.State.Input) {
			existing.State.Input["questions"] = questions
			if !strings.EqualFold(existing.Tool, "plan_consent") {
				existing.Tool = "question"
			}
			s.broadcast(cred.sessionID, SSEEvent{
				Type:       "message.part.updated",
				Properties: map[string]interface{}{"part": *existing},
			})
		}
		return
	}
	if !hasMsg || cred.runtime != string(RuntimeAntigravity) {
		return
	}
	partID := agyToolPartIDFromCallID(cred.messageID, callID)
	if partID == "" {
		return
	}
	part := MessagePart{
		ID:        partID,
		SessionID: cred.sessionID,
		MessageID: cred.messageID,
		Type:      "tool",
		Tool:      "question",
		CallID:    callID,
		State: &ToolState{
			Status: "running",
			Title:  "question",
			Input:  map[string]interface{}{"questions": questions},
			Time:   &PartTime{Start: nowMs},
		},
	}
	s.broadcast(cred.sessionID, SSEEvent{
		Type:       "message.part.updated",
		Properties: map[string]interface{}{"part": part},
	})
}

func (s *Service) finalizeQuestionToolPart(cred hookCredential, callID string, resolved resolvedQuestion, endMs int64) {
	rec, ok := s.store.Get(cred.sessionID)
	if !ok {
		return
	}
	_, existing := findTurnAndQuestionPart(rec.Turns, cred.messageID, callID)
	if existing == nil {
		return
	}
	startMs := endMs
	if existing.State != nil && existing.State.Time != nil && existing.State.Time.Start > 0 {
		startMs = existing.State.Time.Start
	}
	input := map[string]interface{}{"questions": resolved.questions}
	if existing.State != nil && len(existing.State.Input) > 0 {
		for k, v := range existing.State.Input {
			input[k] = v
		}
		input["questions"] = resolved.questions
	}
	meta := make(map[string]interface{})
	if existing.State != nil && len(existing.State.Metadata) > 0 {
		for k, v := range existing.State.Metadata {
			meta[k] = v
		}
	}
	status := "completed"
	output := resolved.output
	errMsg := ""
	if resolved.rejected {
		status = "error"
		output = ""
		errMsg = firstNonEmptyStr(resolved.reason, questionDismissedReason)
		meta["rejected"] = true
	} else {
		meta["answers"] = resolved.answers
	}
	defaultTitle := "question"
	if strings.EqualFold(existing.Tool, "plan_consent") {
		defaultTitle = "plan_consent"
	} else {
		existing.Tool = "question"
	}
	existingTitle := ""
	if existing.State != nil {
		existingTitle = existing.State.Title
	}
	existing.State = &ToolState{
		Status:   status,
		Title:    firstNonEmptyStr(existingTitle, defaultTitle),
		Input:    input,
		Output:   output,
		Error:    errMsg,
		Metadata: meta,
		Time:     &PartTime{Start: startMs, End: max(endMs, startMs)},
	}
	s.broadcast(cred.sessionID, SSEEvent{
		Type:       "message.part.updated",
		Properties: map[string]interface{}{"part": *existing},
	})
}

func (s *Service) lookupSessionQuestion(sessionID, callID string) (resolvedQuestion, bool) {
	sessionID = strings.TrimSpace(sessionID)
	callID = strings.TrimSpace(callID)
	if sessionID == "" {
		return resolvedQuestion{}, false
	}
	callKey := sessionID + "\x00" + callID
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	if callID != "" {
		if r, ok := s.gate.resolvedQuestions[callKey]; ok {
			return r, true
		}
		if p := s.gate.questionsByCallKey[callKey]; p != nil {
			return resolvedQuestion{questions: p.questions}, true
		}
		// Never fall back to session-wide latest or arbitrary map entries when an
		// explicit callID was requested; concurrent questions would cross-contaminate.
		return resolvedQuestion{}, false
	}
	if r, ok := s.gate.resolvedQuestions[sessionID+"\x00latest"]; ok {
		return r, true
	}
	var sole *pendingQuestion
	for _, p := range s.gate.questions {
		if p.sid == sessionID {
			if sole != nil {
				return resolvedQuestion{}, false
			}
			sole = p
		}
	}
	if sole != nil {
		return resolvedQuestion{questions: sole.questions}, true
	}
	return resolvedQuestion{}, false
}

func (s *Service) decorateQuestionToolEvent(sessionID string, evt *SSEEvent) {
	if evt == nil || evt.Type != "message.part.updated" || evt.Properties == nil {
		return
	}
	part, ok := evt.Properties["part"].(MessagePart)
	if !ok || part.Type != "tool" || (part.Tool != "question" && part.Tool != "plan_consent") || part.State == nil {
		return
	}
	q, found := s.lookupSessionQuestion(sessionID, part.CallID)
	if !found {
		return
	}
	part = clonePart(part)
	if len(q.questions) > 0 && !hasQuestionsInput(part.State.Input) {
		if part.State.Input == nil {
			part.State.Input = make(map[string]interface{})
		}
		part.State.Input["questions"] = q.questions
	}
	if q.resolved && (part.State.Status == "completed" || part.State.Status == "error") {
		if part.State.Metadata == nil {
			part.State.Metadata = make(map[string]interface{})
		}
		if q.rejected {
			part.State.Status = "error"
			part.State.Output = ""
			part.State.Error = firstNonEmptyStr(q.reason, questionDismissedReason)
			part.State.Metadata["rejected"] = true
		} else {
			part.State.Status = "completed"
			part.State.Output = q.output
			part.State.Error = ""
			part.State.Metadata["answers"] = q.answers
		}
	}
	evt.Properties["part"] = part
}

func (s *Service) clearSessionQuestionState(sessionID string) {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return
	}
	prefix := sessionID + "\x00"
	s.gate.mu.Lock()
	for k := range s.gate.resolvedQuestions {
		if strings.HasPrefix(k, prefix) {
			delete(s.gate.resolvedQuestions, k)
		}
	}
	s.gate.mu.Unlock()
}
