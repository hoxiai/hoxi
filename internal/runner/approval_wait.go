package runner

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strings"
	"time"
)

type pendingApproval struct {
	req         map[string]any
	sid         string
	callKey     string
	reply       chan approvalReply
	done        chan struct{}
	result      approvalReply
	desktopOnce bool
	callerDone  <-chan struct{}
	expiresAt   time.Time
	answered    bool // protected by approvalGate.mu, including after reply is drained
}

func (pa *pendingApproval) tryReplyLocked(answer approvalReply) bool {
	if pa.answered {
		return false
	}
	select {
	case pa.reply <- answer:
		pa.answered = true
		pa.result = answer
		return true
	default:
		return false
	}
}

// approvalDedupWaiters reports how many hook calls are currently coalesced onto
// an already-pending approval. Tests use it to wait for a duplicate to join
// before answering, instead of racing the answer against the duplicate's arrival.
func (s *Service) approvalDedupWaiters() int {
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	total := 0
	for _, n := range s.gate.dedupWaiters {
		total += n
	}
	return total
}

func pendingCallKey(sessionID string, req map[string]any) string {
	toolMap, _ := req["tool"].(map[string]any)
	callID, _ := toolMap["callID"].(string)
	callID = strings.TrimSpace(callID)
	if sessionID == "" || callID == "" {
		return ""
	}
	perm, _ := req["permission"].(string)
	if perm == "bash" {
		// Retransmissions may share an answer, but not a different operation
		// that happens to have the same runtime call ID or step index.
		meta := itemMetadata(req)
		grant, _ := meta[devOfferKey].(developmentGrant)
		cmd, _ := meta["command"].(string)
		callID += fmt.Sprintf("\x00%x:%q:%q:%t:%s:%s", sha256.Sum256([]byte(cmd)), firstString(meta["cwd"]), firstString(req["subagentSessionID"]), meta["explicitAsk"] == true, grant.ID, firstString(meta[approvalOnceReasonKey]))
	}
	return sessionID + "\x00" + perm + "\x00" + callID
}

func (s *Service) awaitReply(r *http.Request, cred hookCredential, id string, req map[string]any) approvalReply {
	return s.awaitPermissionReply(r.Context(), cred, id, req)
}

// awaitPermissionReply shares delivery, audit, timeout and cleanup between
// CLI hooks and in-process callers. Only hooks carry coalescible call IDs.
func (s *Service) awaitPermissionReply(ctx context.Context, cred hookCredential, id string, req map[string]any) approvalReply {
	s.stampApprovalSessionScope(req, cred.sessionID, "", true)
	stampSubagentOrigin(req, cred.subagentSessionID)
	desktop := strings.HasPrefix(id, desktopApprovalPrefix)
	callKey := ""
	if !desktop {
		callKey = pendingCallKey(cred.sessionID, req)
	}
	interrupted := approvalReply{Reply: "reject", Message: "approval hook was interrupted", Source: "system"}
	limit := s.approvalWaitLimitForRuntime(cred.runtime)
	if cred.waitLimit > 0 && (limit <= 0 || cred.waitLimit < limit) {
		limit = cred.waitLimit
	}
	s.gate.mu.Lock()
	if desktop && (s.gate.desktopClosed || s.gate.deletingSessions[cred.sessionID] > 0 || ctx.Err() != nil || s.ApprovalPolicy().Mode == ApprovalModeUnattended) {
		s.gate.mu.Unlock()
		return interrupted
	}
	if callKey != "" {
		if existing := s.gate.byCallKey[callKey]; existing != nil {
			s.gate.dedupWaiters[callKey]++
			s.gate.mu.Unlock()
			defer func() {
				s.gate.mu.Lock()
				if remaining := s.gate.dedupWaiters[callKey] - 1; remaining > 0 {
					s.gate.dedupWaiters[callKey] = remaining
				} else {
					delete(s.gate.dedupWaiters, callKey)
				}
				s.gate.mu.Unlock()
			}()
			select {
			case <-existing.done:
				return existing.result
			case <-ctx.Done():
				return interrupted
			}
		}
	}
	now := time.Now()
	expires := now.Add(limit)
	// A caller (including the computer gateway) can stop waiting before
	// the configured approval timeout. Advertise the same cutoff we enforce.
	if deadline, ok := ctx.Deadline(); ok && deadline.Before(expires) {
		expires = deadline
	}
	req["createdAt"] = now.UnixMilli()
	req["expiresAt"] = expires.UnixMilli()
	pa := &pendingApproval{
		req: req, sid: cred.sessionID, callKey: callKey, desktopOnce: desktop, expiresAt: expires,
		reply: make(chan approvalReply, 1), done: make(chan struct{}), callerDone: ctx.Done(),
	}
	s.gate.pending[id] = pa
	if callKey != "" {
		s.gate.byCallKey[callKey] = pa
	}
	s.gate.mu.Unlock()
	if desktop {
		// The session could have been removed or archived between validation
		// and registration. Further removals now see this waiter under gate.mu.
		if rec, ok := s.store.Meta(pa.sid); !ok || rec.ArchivedAt > 0 {
			s.gate.rejectDesktopApproval(pa, "system", "session no longer active")
		}
	}
	if s.status != nil {
		s.status.SetPendingApproval(id, cred.sessionID, true)
	}
	s.broadcast(cred.sessionID, SSEEvent{Type: "permission.asked", Properties: req})

	policy := s.ApprovalPolicy()
	timeoutText := approvalTimeoutReason(policy)
	if policy.Mode == ApprovalModeUnattended && isQuestionRequest(req) {
		timeoutText = unattendedQuestionTimeoutReason()
	}
	answer := approvalReply{Reply: "reject", Message: timeoutText, Source: approvalSourceTimeout}
	timer := time.NewTimer(time.Until(expires))
	defer timer.Stop()
	select {
	case answer = <-pa.reply:
	case <-ctx.Done():
		answer = interrupted
	case <-timer.C:
	}

	s.gate.mu.Lock()
	// An accepted desktop reply has already won the race under this lock.
	// Its receipt and audit must agree even when the caller subsequently
	// cancels. Execution is still subject to the caller's final scope check.
	if pa.answered && (desktop || pa.result.GrantScope != "") {
		answer = pa.result
	}
	pa.answered = true
	pa.result = answer
	close(pa.done)
	delete(s.gate.pending, id)
	if callKey != "" && s.gate.byCallKey[callKey] == pa {
		delete(s.gate.byCallKey, callKey)
	}
	s.gate.mu.Unlock()
	decision := answer.Reply
	if answer.Source == approvalSourceTimeout {
		decision = "timeout"
		s.rememberDeferred(cred.sessionID, id, "timeout", permissionSummaryText(req))
		s.noteTurn(cred.sessionID, "timeout")
	} else if answer.Source == "system" && answer.Reply == "reject" && answer.Message != "approval timed out" {
		decision = "interrupted"
	}
	if s.status != nil {
		s.status.SetPendingApproval(id, cred.sessionID, false)
	}
	if answer.GrantScope != "" {
		decision = answer.GrantScope
	}
	s.recordRunnerApprovalAudit(cred, req, decision, answer)
	s.broadcast(cred.sessionID, SSEEvent{Type: "permission.replied", Properties: map[string]any{
		"sessionID": cred.sessionID,
		"requestID": id,
		"reply":     answer.Reply,
		"source":    firstNonEmptyStr(answer.Source, "desktop"),
		"reason":    answer.Message,
	}})
	return answer
}
