package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

var (
	ErrQuestionNotFound        = errors.New("question not found")
	ErrQuestionForbidden       = errors.New("question does not belong to this session or is not allowed")
	ErrQuestionAlreadyAnswered = errors.New("question already answered")
)

// IsPlanConsentQuestion reports whether a pending question payload is a Plan -> Build
// consent prompt rather than a clarifying Q&A question.
func IsPlanConsentQuestion(req map[string]interface{}) bool {
	if len(req) == 0 {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(firstString(req["kind"])), "plan_consent") {
		return true
	}
	if rawPlan, exists := req["plan"]; exists && rawPlan != nil {
		if m, ok := rawPlan.(map[string]interface{}); ok {
			return len(m) > 0
		}
		return true
	}
	return false
}

// HasPendingToolApproval reports whether sessionID currently has any pending tool or
// command permission approval awaiting owner confirmation (excluding interactive questions).
func (s *Service) HasPendingToolApproval(sessionID string) bool {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || s == nil {
		return false
	}
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	for _, p := range s.gate.pending {
		if p != nil && p.sid == sid {
			return true
		}
	}
	for _, ask := range s.gate.openCodeAsks {
		if ask.sessionID == sid {
			return true
		}
	}
	return false
}

func cloneQuestionPayload(src map[string]interface{}) map[string]interface{} {
	if src == nil {
		return nil
	}
	raw, err := json.Marshal(src)
	if err != nil {
		cp := make(map[string]interface{}, len(src))
		for k, v := range src {
			cp[k] = v
		}
		return cp
	}
	var out map[string]interface{}
	if json.Unmarshal(raw, &out) != nil {
		return nil
	}
	return out
}

func questionCreatedAtMs(req map[string]interface{}) int64 {
	switch v := req["createdAt"].(type) {
	case int64:
		return v
	case int:
		return int64(v)
	case float64:
		return int64(v)
	default:
		return 0
	}
}

// ListSessionQuestions returns pending interactive questions strictly belonging to sessionID.
func (s *Service) ListSessionQuestions(ctx context.Context, sessionID string) []map[string]interface{} {
	sid := strings.TrimSpace(sessionID)
	if sid == "" || s == nil {
		return nil
	}
	rec, ok := s.store.Meta(sid)
	if !ok || rec.ArchivedAt > 0 {
		return nil
	}

	seen := make(map[string]bool)
	var out []map[string]interface{}

	s.gate.mu.Lock()
	for _, pq := range s.gate.questions {
		if pq == nil || pq.sid != sid {
			continue
		}
		if cp := cloneQuestionPayload(pq.req); cp != nil {
			if qid := strings.TrimSpace(firstString(cp["id"])); qid != "" {
				seen[qid] = true
			}
			out = append(out, cp)
		}
	}
	s.gate.mu.Unlock()

	if s.openCode != nil && rec.Runtime == string(RuntimeOpenCode) {
		if ctx == nil {
			ctx = context.Background()
		}
		dir := firstNonEmptyStr(rec.WorktreePath, rec.ProjectDir)
		for _, q := range s.listUnifiedQuestions(ctx, dir) {
			if strings.TrimSpace(firstString(q["sessionID"])) != sid {
				continue
			}
			qid := strings.TrimSpace(firstString(q["id"]))
			if qid != "" && seen[qid] {
				continue
			}
			if qid != "" {
				seen[qid] = true
			}
			if cp := cloneQuestionPayload(q); cp != nil {
				out = append(out, cp)
			}
		}
	}

	sort.Slice(out, func(i, j int) bool {
		ci, cj := questionCreatedAtMs(out[i]), questionCreatedAtMs(out[j])
		if ci != cj {
			return ci < cj
		}
		return firstString(out[i]["id"]) < firstString(out[j]["id"])
	})
	return out
}

func isValidQuestionID(qid string) bool {
	return qid != "" && len(qid) <= 128 && !strings.ContainsAny(qid, "/\\?#") && !strings.Contains(qid, "..")
}

// ReplySessionQuestion submits answers to a pending interactive question owned by sessionID.
// When allowPlanConsent is false, plan_consent prompts are rejected with ErrQuestionForbidden.
func (s *Service) ReplySessionQuestion(ctx context.Context, sessionID, questionID string, answers [][]string, source string, allowPlanConsent bool) error {
	sid := strings.TrimSpace(sessionID)
	qid := strings.TrimSpace(questionID)
	if sid == "" || !isValidQuestionID(qid) || s == nil {
		return ErrQuestionNotFound
	}
	if answers == nil {
		return errors.New("answers array is required")
	}
	if strings.HasPrefix(qid, runnerQuestionID) {
		return s.submitRunnerQuestionReply(
			qid,
			func(pq *pendingQuestion) error {
				if pq.sid != sid {
					return ErrQuestionForbidden
				}
				if !allowPlanConsent && IsPlanConsentQuestion(pq.req) {
					return ErrQuestionForbidden
				}
				return nil
			},
			func(meta resolvedQuestionMeta) error {
				if meta.sid != sid {
					return ErrQuestionForbidden
				}
				if !allowPlanConsent && meta.isPlanConsent {
					return ErrQuestionForbidden
				}
				return nil
			},
			func(pq *pendingQuestion) questionReply {
				return questionReply{
					Answers:  normalizeAnswerMatrix(answers, len(pq.questions)),
					Rejected: false,
					Source:   firstNonEmptyStr(strings.TrimSpace(source), "portal"),
				}
			},
		)
	}
	return s.actOpenCodeSessionQuestion(ctx, sid, qid, "reply", answers, allowPlanConsent)
}

// RejectSessionQuestion skips/dismisses a pending interactive question owned by sessionID.
// When allowPlanConsent is false, plan_consent prompts are rejected with ErrQuestionForbidden.
func (s *Service) RejectSessionQuestion(ctx context.Context, sessionID, questionID, source string, allowPlanConsent bool) error {
	sid := strings.TrimSpace(sessionID)
	qid := strings.TrimSpace(questionID)
	if sid == "" || !isValidQuestionID(qid) || s == nil {
		return ErrQuestionNotFound
	}
	if strings.HasPrefix(qid, runnerQuestionID) {
		return s.submitRunnerQuestionReply(
			qid,
			func(pq *pendingQuestion) error {
				if pq.sid != sid {
					return ErrQuestionForbidden
				}
				if !allowPlanConsent && IsPlanConsentQuestion(pq.req) {
					return ErrQuestionForbidden
				}
				return nil
			},
			func(meta resolvedQuestionMeta) error {
				if meta.sid != sid {
					return ErrQuestionForbidden
				}
				if !allowPlanConsent && meta.isPlanConsent {
					return ErrQuestionForbidden
				}
				return nil
			},
			func(_ *pendingQuestion) questionReply {
				return questionReply{
					Rejected: true,
					Message:  questionDismissedReason,
					Source:   firstNonEmptyStr(strings.TrimSpace(source), "portal"),
				}
			},
		)
	}
	return s.actOpenCodeSessionQuestion(ctx, sid, qid, "reject", nil, allowPlanConsent)
}

func (s *Service) actOpenCodeSessionQuestion(ctx context.Context, sid, qid, action string, answers [][]string, allowPlanConsent bool) error {
	if s.openCode == nil {
		return ErrQuestionNotFound
	}
	if ctx == nil {
		ctx = context.Background()
	}
	var matched map[string]interface{}
	for _, q := range s.ListSessionQuestions(ctx, sid) {
		if strings.TrimSpace(firstString(q["id"])) == qid {
			matched = q
			break
		}
	}
	if matched == nil {
		return ErrQuestionNotFound
	}
	if !allowPlanConsent && IsPlanConsentQuestion(matched) {
		return ErrQuestionForbidden
	}
	var rawBody []byte
	if action == "reply" {
		b, err := json.Marshal(map[string]any{"answers": answers})
		if err != nil {
			return err
		}
		rawBody = b
	}
	dir := firstString(matched["directory"])
	if dir == "" {
		if rec, ok := s.store.Meta(sid); ok {
			dir = firstNonEmptyStr(rec.WorktreePath, rec.ProjectDir)
		}
	}
	var lastStatus int
	var lastErr error
	for _, candidateDir := range s.openCodeCandidateDirs(dir) {
		lastStatus, _, lastErr = s.openCodeRaw(
			ctx,
			http.MethodPost,
			"/question/"+url.PathEscape(qid)+"/"+action,
			directoryQuery(candidateDir, nil),
			rawBody,
		)
		if lastErr == nil && lastStatus >= 200 && lastStatus < 300 {
			break
		}
	}
	if lastErr != nil {
		return lastErr
	}
	if (lastStatus >= 200 && lastStatus < 300) || lastStatus == http.StatusNotFound {
		if s.status != nil {
			s.status.SetPendingQuestion(qid, sid, false)
		}
	}
	if lastStatus == http.StatusNotFound {
		return ErrQuestionNotFound
	}
	if lastStatus == http.StatusConflict {
		return ErrQuestionAlreadyAnswered
	}
	if lastStatus < 200 || lastStatus >= 300 {
		return fmt.Errorf("question %s failed with status %d", action, lastStatus)
	}
	return nil
}

func (s *Service) listPendingQuestions(directory string) []map[string]interface{} {
	dir := normalizeComparePath(directory)
	s.gate.mu.Lock()
	all := make([]*pendingQuestion, 0, len(s.gate.questions))
	for _, q := range s.gate.questions {
		all = append(all, q)
	}
	s.gate.mu.Unlock()
	out := make([]map[string]interface{}, 0, len(all))
	for _, q := range all {
		rec, ok := s.store.Meta(q.sid)
		if !ok || rec.ArchivedAt > 0 {
			continue
		}
		if dir != "" {
			if normalizeComparePath(rec.ProjectDir) != dir && normalizeComparePath(rec.WorktreePath) != dir {
				continue
			}
		}
		out = append(out, q.req)
	}
	return out
}

// FilterOpenCodeQuestions rewrites engine/subagent session IDs to Hoxi
// conversation IDs, drops questions left behind by finished, archived, or
// deleted Hoxi turns, and appends Runner-gated pending questions.
func (s *Service) FilterOpenCodeQuestions(raw []byte, directory string) []byte {
	var questions []map[string]interface{}
	if json.Unmarshal(raw, &questions) != nil {
		return raw
	}
	if s.openCode != nil {
		reqKey := normalizeComparePath(directory)
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		for _, dir := range s.openCodeCandidateDirs(directory) {
			if normalizeComparePath(dir) == reqKey {
				continue
			}
			qStatus, qRaw, qErr := s.openCodeRaw(ctx, http.MethodGet, "/question", directoryQuery(dir, nil), nil)
			var extra []map[string]interface{}
			if qErr == nil && qStatus == http.StatusOK && json.Unmarshal(qRaw, &extra) == nil {
				for _, item := range extra {
					if dir != "" && firstString(item["directory"]) == "" {
						item["directory"] = dir
					}
					questions = append(questions, item)
				}
			}
		}
		cancel()
	}
	kept := s.filterAndMergeQuestions(questions, directory)
	encoded, err := json.Marshal(kept)
	if err != nil {
		return raw
	}
	return encoded
}

func (s *Service) filterAndMergeQuestions(questions []map[string]interface{}, directory string) []map[string]interface{} {
	engineToHoxi, sessionDirByID, archivedHoxi := s.openCodeEngineSessionMap()
	kept := make([]map[string]interface{}, 0, len(questions))
	seenIDs := make(map[string]bool, len(questions))
	for _, item := range questions {
		qid, _ := item["id"].(string)
		if qid != "" {
			if seenIDs[qid] {
				continue
			}
			seenIDs[qid] = true
		}
		rawSid, _ := item["sessionID"].(string)
		hoxiID := engineToHoxi[rawSid]
		if hoxiID == "" && IsRunnerSessionID(rawSid) {
			if rec, ok := s.store.Meta(rawSid); ok {
				hoxiID = rec.ID
			}
		}
		qDir := firstNonEmptyStr(firstString(item["directory"]), sessionDirByID[rawSid], sessionDirByID[hoxiID], directory)
		if s.isOrphanedOpenCodeSession(rawSid, hoxiID, archivedHoxi) || (hoxiID != "" && !s.isSessionBusy(hoxiID)) {
			go s.rejectStaleOpenCodeQuestion(qid, qDir)
			continue
		}
		if rawSid != "" && hoxiID != "" && rawSid != hoxiID && s.isManagedOpenCodeChild(rawSid) {
			stampSubagentOrigin(item, rawSid)
		}
		if hoxiID != "" {
			item["sessionID"] = hoxiID
		}
		s.stampApprovalSessionScope(item, firstNonEmptyStr(hoxiID, rawSid), qDir, false)
		kept = append(kept, item)
	}
	for _, rq := range s.listPendingQuestions(directory) {
		qid, _ := rq["id"].(string)
		if qid != "" && seenIDs[qid] {
			continue
		}
		if qid != "" {
			seenIDs[qid] = true
		}
		kept = append(kept, rq)
	}
	return kept
}

func (s *Service) listUnifiedQuestions(ctx context.Context, directory string) []map[string]interface{} {
	if !s.openCodeDaemonUp() {
		return s.listPendingQuestions(directory)
	}
	var questions []map[string]interface{}
	qCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	plan := s.openCodePollCandidateDirs(directory, &s.cleanIdleQuestionDirs)
	batches, okList := s.fetchOpenCodeListByDirs(qCtx, "/question", plan.dirs)
	for i, dir := range plan.dirs {
		if !okList[i] {
			continue
		}
		batch := batches[i]
		s.recordOpenCodeDirPollOutcome(&s.cleanIdleQuestionDirs, plan, dir, len(batch) == 0)
		for _, item := range batch {
			if dir != "" && firstString(item["directory"]) == "" {
				item["directory"] = dir
			}
			questions = append(questions, item)
		}
	}
	return s.filterAndMergeQuestions(questions, directory)
}

func (s *Service) handleUnifiedQuestionRoutes(w http.ResponseWriter, r *http.Request) {
	sub := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/hoxi/question"), "/")
	if sub == "" {
		if r.Method != http.MethodGet {
			writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
			return
		}
		writeJSON(w, http.StatusOK, s.listUnifiedQuestions(r.Context(), r.URL.Query().Get("directory")))
		return
	}
	id, action, _ := strings.Cut(sub, "/")
	id = strings.TrimSpace(id)
	if id == "" || r.Method != http.MethodPost || (action != "reply" && action != "reject") {
		writeJSONError(w, http.StatusNotFound, "unknown question endpoint")
		return
	}
	if strings.HasPrefix(id, runnerQuestionID) {
		if action == "reply" {
			s.replyRunnerQuestion(w, r, id)
		} else {
			s.rejectRunnerQuestion(w, r, id)
		}
		return
	}
	s.forwardOpenCodeQuestionAction(w, r, id, action)
}

func (s *Service) matchesQuestionOrApprovalDirectory(sid, fallbackDir, requestedDir string) bool {
	normReq := normalizeComparePath(requestedDir)
	if normReq == "" {
		return true
	}
	if rec, ok := s.store.Meta(sid); ok {
		if sessionMatchesDirectory(rec, normReq) {
			return true
		}
	}
	if wt := normalizeComparePath(s.sessionWorktree(sid)); wt != "" && wt == normReq {
		return true
	}
	if fb := normalizeComparePath(fallbackDir); fb != "" && fb == normReq {
		return true
	}
	return false
}

func (s *Service) replyRunnerQuestion(w http.ResponseWriter, r *http.Request, id string) {
	var body struct {
		Answers [][]string `json:"answers"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil || body.Answers == nil {
		writeJSONError(w, http.StatusBadRequest, "answers array is required")
		return
	}
	sid, fallbackDir, found, _ := s.resolveRunnerQuestionMeta(id)
	if !found {
		writeJSONError(w, http.StatusNotFound, "QuestionNotFound")
		return
	}
	if !s.matchesQuestionOrApprovalDirectory(sid, fallbackDir, r.URL.Query().Get("directory")) {
		writeJSONError(w, http.StatusForbidden, "session directory does not match its sandbox")
		return
	}
	err := s.submitRunnerQuestionReply(id, nil, nil, func(pq *pendingQuestion) questionReply {
		return questionReply{
			Answers:  normalizeAnswerMatrix(body.Answers, len(pq.questions)),
			Rejected: false,
			Source:   requestApprovalSource(r),
		}
	})
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case errors.Is(err, ErrQuestionAlreadyAnswered):
		writeJSONError(w, http.StatusConflict, "question already answered")
	default:
		writeJSONError(w, http.StatusNotFound, "QuestionNotFound")
	}
}

func (s *Service) rejectRunnerQuestion(w http.ResponseWriter, r *http.Request, id string) {
	sid, fallbackDir, found, _ := s.resolveRunnerQuestionMeta(id)
	if !found {
		writeJSONError(w, http.StatusNotFound, "QuestionNotFound")
		return
	}
	if !s.matchesQuestionOrApprovalDirectory(sid, fallbackDir, r.URL.Query().Get("directory")) {
		writeJSONError(w, http.StatusForbidden, "session directory does not match its sandbox")
		return
	}
	err := s.submitRunnerQuestionReply(id, nil, nil, func(_ *pendingQuestion) questionReply {
		return questionReply{
			Rejected: true,
			Message:  questionDismissedReason,
			Source:   requestApprovalSource(r),
		}
	})
	switch {
	case err == nil:
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	case errors.Is(err, ErrQuestionAlreadyAnswered):
		writeJSONError(w, http.StatusConflict, "question already answered")
	default:
		writeJSONError(w, http.StatusNotFound, "QuestionNotFound")
	}
}

func (s *Service) forwardOpenCodeQuestionAction(w http.ResponseWriter, r *http.Request, id, action string) {
	if !isValidQuestionID(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid question id")
		return
	}
	if s.openCode == nil {
		writeJSONError(w, http.StatusNotFound, "QuestionNotFound")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid request body")
		return
	}
	if action == "reply" {
		var body struct {
			Answers [][]string `json:"answers"`
		}
		if json.Unmarshal(raw, &body) != nil || body.Answers == nil {
			writeJSONError(w, http.StatusBadRequest, "answers array is required")
			return
		}
	}
	dir := strings.TrimSpace(r.URL.Query().Get("directory"))
	if dir != "" {
		for _, q := range s.listUnifiedQuestions(r.Context(), "") {
			if strings.TrimSpace(firstString(q["id"])) != id {
				continue
			}
			qSid := strings.TrimSpace(firstString(q["sessionID"], q["session_id"]))
			qDir := strings.TrimSpace(firstString(q["directory"]))
			if !s.matchesQuestionOrApprovalDirectory(qSid, qDir, dir) {
				writeJSONError(w, http.StatusForbidden, "session directory does not match its sandbox")
				return
			}
			break
		}
	}
	var lastStatus int
	var lastRaw []byte
	var lastErr error
	escapedPath := "/question/" + url.PathEscape(id) + "/" + action
	for _, candidateDir := range s.openCodeCandidateDirs(dir) {
		lastStatus, lastRaw, lastErr = s.openCodeRaw(
			r.Context(),
			http.MethodPost,
			escapedPath,
			directoryQuery(candidateDir, nil),
			raw,
		)
		if lastErr == nil && lastStatus >= 200 && lastStatus < 300 {
			break
		}
	}
	if lastErr != nil {
		writeJSONError(w, http.StatusBadGateway, "opencode service unavailable: "+lastErr.Error())
		return
	}
	if (lastStatus >= 200 && lastStatus < 300) || lastStatus == http.StatusNotFound {
		if s.status != nil {
			s.status.SetPendingQuestion(id, "", false)
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(lastStatus)
	_, _ = w.Write(lastRaw)
}
