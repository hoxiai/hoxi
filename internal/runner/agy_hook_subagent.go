package runner

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/runner/turnstream"
)

// Antigravity subagents run as their own conversations inside the parent's
// agy process and inherit its hook environment, so their tool calls reach the
// hook with the parent turn's credential but their own conversationId. A call
// is accepted only from the session's own conversation or from a subagent
// child session recorded under it; any other conversation is still denied.

const (
	// agySubagentHookWait bounds how long a call from a not-yet-recorded
	// conversation waits for its child session: the record is written when
	// the dispatch step completes, which a subagent's first call can race.
	agySubagentHookWait = 5 * time.Second
	agySubagentHookPoll = 100 * time.Millisecond
)

// agyHookOrigin is the conversation a hook call came from.
type agyHookOrigin struct {
	convID    string // conversation the call belongs to ("" when unknown)
	childID   string // subagent child session, empty for the session itself
	synthetic bool   // true when verified via parent transcript before a child SessionRecord exists
}

// guardKey scopes per-stream doom-loop state, so parallel subagents do not
// interleave their call histories with each other or with the parent.
// Subagent keys are prefixed with "<sessionID>:" so "always" exemptions,
// resetTurn, listing, and revocation always resolve under the root session.
func (o agyHookOrigin) guardKey(sessionID string) string {
	if o.synthetic && sessionID != "" && o.convID != "" {
		return sessionID + ":agy_sub:" + o.convID
	}
	if o.childID != "" {
		return doomLoopScopedKey(sessionID, o.childID)
	}
	return sessionID
}

// callID keys approvals per call; step indexes restart in every subagent
// conversation, so a subagent's ID must not collide with the parent's.
func (o agyHookOrigin) callID(messageID string, stepIdx int) string {
	if o.childID != "" {
		return fmt.Sprintf("call_%s_%s_%d", messageID, o.childID, stepIdx)
	}
	return fmt.Sprintf("call_%s_%d", messageID, stepIdx)
}

// subagentSessionID returns the persisted Hoxi child session ID for recorded
// subagent conversations, or "" for the parent or synthetic pre-record origins.
func (o agyHookOrigin) subagentSessionID() string {
	if o.synthetic {
		return ""
	}
	return strings.TrimSpace(o.childID)
}

// leaseKey returns the subagent lease identity for subFileCoord: the persisted
// child session ID when known, a root-scoped synthetic key while waiting for
// child record creation, or sessionID for the parent itself.
func (o agyHookOrigin) leaseKey(sessionID string) string {
	if o.synthetic && strings.TrimSpace(sessionID) != "" && strings.TrimSpace(o.convID) != "" {
		return subagentSyntheticLeaseKey(sessionID, "agy", o.convID)
	}
	if id := strings.TrimSpace(o.childID); id != "" {
		return id
	}
	return strings.TrimSpace(sessionID)
}

// stampSubagentOrigin annotates a runner permission/question request with its
// originating child subagent session ID (both top-level and inside metadata)
// while keeping sessionID pinned to the root session.
func stampSubagentOrigin(req map[string]interface{}, subagentSessionID string) {
	sub := strings.TrimSpace(subagentSessionID)
	if req == nil || sub == "" {
		return
	}
	if firstString(req["subagentSessionID"]) == "" {
		req["subagentSessionID"] = sub
	}
	meta, _ := req["metadata"].(map[string]interface{})
	if meta == nil {
		meta = make(map[string]interface{}, 1)
		req["metadata"] = meta
	}
	if firstString(meta["subagentSessionID"]) == "" {
		meta["subagentSessionID"] = sub
	}
}

// resolveAgyHookOrigin reports which conversation of rec a hook call belongs
// to, or false when it belongs to neither the session nor its subagents.
func (s *Service) resolveAgyHookOrigin(r *http.Request, rec SessionRecord, convID string) (agyHookOrigin, bool) {
	convID = strings.TrimSpace(convID)
	ext := strings.TrimSpace(rec.ExternalID)
	if convID == "" || ext == "" || convID == ext {
		return agyHookOrigin{convID: firstNonEmptyStr(convID, ext)}, true
	}
	wait := s.gate.subagentWaitLimit()
	deadline := time.Now().Add(wait)
	for {
		s.mu.Lock()
		ap := s.procs[rec.ID]
		s.mu.Unlock()
		if ap != nil {
			if childID := strings.TrimSpace(ap.lookupSubagentSessionID(convID, "")); childID != "" {
				return agyHookOrigin{convID: convID, childID: childID}, true
			}
		}
		if childID, ok := s.store.SubagentChildByExternalID(rec.ID, convID); ok {
			return agyHookOrigin{convID: convID, childID: childID}, true
		}
		if turnstream.IsAgySubagentConversation(ext, convID) {
			return agyHookOrigin{convID: convID, childID: "agy_sub_" + convID, synthetic: true}, true
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return agyHookOrigin{}, false
		}
		timer := time.NewTimer(min(remaining, agySubagentHookPoll))
		select {
		case <-r.Context().Done():
			timer.Stop()
			return agyHookOrigin{}, false
		case <-timer.C:
		}
	}
}

func (g *approvalGate) subagentWaitLimit() time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.subagentWait
}
