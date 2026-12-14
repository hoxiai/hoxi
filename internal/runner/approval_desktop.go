package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"regexp"
	"strings"
	"unicode/utf8"
)

// A distinct runner namespace lets us enforce the same restrictions on a
// receipt replay, even after the waiter has gone away or the host restarted.
const desktopApprovalPrefix = runnerPermissionID + "desktop_"

var (
	desktopPermissionName = regexp.MustCompile(`^hoxi_[a-z][a-z0-9_]{0,63}$`)
	desktopScopeID        = regexp.MustCompile(`^[a-z][a-z0-9]{0,30}Id$`)
)

// DesktopApproval describes a single immutable review from an in-process
// extension. ScopeIDs are display filters, never authorization. The runner
// owns identity, risk flags, expiry, routing and all grant decisions.
type DesktopApproval struct {
	Permission  string
	Surface     string
	Pattern     string
	Description string
	Arguments   string
	ScopeIDs    map[string]string
}

func (a DesktopApproval) metadata() (map[string]any, error) {
	if !desktopPermissionName.MatchString(a.Permission) ||
		(a.Surface != "" && NormalizeSessionSurface(a.Surface, "") != a.Surface) ||
		strings.TrimSpace(a.Pattern) == "" || strings.TrimSpace(a.Description) == "" ||
		len(a.Arguments) > 1<<20 || !utf8.ValidString(a.Arguments) ||
		!strings.HasPrefix(strings.TrimSpace(a.Arguments), "{") || !json.Valid([]byte(a.Arguments)) {
		return nil, errors.New("invalid desktop approval details")
	}
	meta := map[string]any{
		"tool": a.Permission, "args": a.Arguments, "description": a.Description,
		"destructive": true, "desktopOnly": true,
	}
	for key, value := range a.ScopeIDs {
		if !desktopScopeID.MatchString(key) || value == "" || strings.TrimSpace(value) != value {
			return nil, errors.New("invalid desktop approval scope ID")
		}
		meta[key] = value
	}
	return meta, nil
}

// RequestDesktopApproval always asks a local human. Neither a policy nor a
// previous grant can answer it. The caller must still revalidate its own
// resource binding and revision before executing the approved operation.
func (s *Service) RequestDesktopApproval(ctx context.Context, sessionID, directory string, action DesktopApproval) error {
	if s == nil || s.gate == nil || s.store == nil || s.policy == nil || ctx == nil {
		return errors.New("desktop approval unavailable")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	meta, err := action.metadata()
	if err != nil {
		return err
	}
	if sessionID == "" || sessionID != strings.TrimSpace(sessionID) || directory == "" {
		return errors.New("desktop approval requires a session and directory")
	}
	sid, err := s.ResolveBrowserSession(sessionID, directory)
	if err != nil || sid == "" {
		return errors.New("invalid desktop approval session")
	}
	nonce := randomHex(12)
	if nonce == "" {
		return errors.New("desktop approval ID unavailable")
	}
	id := desktopApprovalPrefix + nonce
	req := map[string]any{
		"id": id, "sessionID": sid, "directory": directory, "surface": action.Surface,
		"permission": action.Permission, "patterns": []string{action.Pattern}, "always": []string{}, "metadata": meta,
	}
	// Re-resolve the directory, not just its cached comparison key. A pending
	// request must not follow a retargeted symlink or a replaced worktree.
	target, err := os.Stat(directory)
	if err != nil || !target.IsDir() {
		return errors.New("desktop approval requires an existing directory")
	}
	check := func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if s.ApprovalPolicy().Mode == ApprovalModeUnattended {
			return errors.New("desktop approval unavailable in unattended mode")
		}
		resolved, err := s.ResolveBrowserSession(sessionID, directory)
		rec, ok := s.effectiveSessionRecord(sid)
		if err != nil || resolved != sid || !ok || rec.ArchivedAt > 0 {
			return errors.New("desktop approval requires an active managed session")
		}
		for _, path := range []string{directory, firstNonEmptyStr(rec.WorktreePath, rec.ProjectDir)} {
			if current, err := os.Stat(path); err != nil || !os.SameFile(target, current) {
				return errors.New("desktop approval directory changed")
			}
		}
		if reason, denied := sessionOpenCodeDeniedToolReason(rec, req); denied {
			return errors.New(reason)
		}
		s.gate.mu.Lock()
		unavailable := s.gate.desktopClosed || s.gate.deletingSessions[sid] > 0
		s.gate.mu.Unlock()
		if unavailable {
			return errors.New("desktop approval no longer available")
		}
		return ctx.Err()
	}
	if err := check(); err != nil {
		return err
	}
	answer := s.awaitPermissionReply(ctx, hookCredential{runtime: "extension", sessionID: sid}, id, req)
	if answer.Reply != "once" || answer.Source != "desktop" {
		return errors.New("action was not approved on the desktop")
	}
	return check()
}

// Check the explicit gateway stamp before any idempotency lookup. Unknown
// transports must not inherit requestApprovalSource's legacy desktop default.
func invalidDesktopReply(r *http.Request, id, reply string, grantClass bool) bool {
	if !strings.HasPrefix(strings.TrimSpace(id), desktopApprovalPrefix) {
		return false
	}
	return id != strings.TrimSpace(id) || !desktopRequest(r) || grantClass || (reply != "once" && reply != "reject")
}

func desktopRequest(r *http.Request) bool {
	sources := r.Header.Values(ApprovalSourceHeader)
	dirs := r.URL.Query()["directory"]
	return len(sources) == 1 && sources[0] == "desktop" && len(dirs) == 1 && strings.TrimSpace(dirs[0]) != ""
}

func (s *Service) matchesPermissionDirectory(pa *pendingApproval, dir string) bool {
	bound := firstString(pa.req["directory"])
	if pa.desktopOnce {
		return normalizeComparePath(dir) == normalizeComparePath(bound)
	}
	return s.matchesQuestionOrApprovalDirectory(pa.sid, bound, dir)
}

func (s *Service) matchesDesktopReceipt(id, clientID, directory string) bool {
	if !strings.HasPrefix(id, desktopApprovalPrefix) {
		return true
	}
	rec, found, err := s.ledger.InspectRequest(RequestKindPermissionReply, id, clientID, "")
	return err == nil && found && directory != "" && rec.Meta["directory"] == directory
}

func (g *approvalGate) rejectDesktopApproval(pa *pendingApproval, source, reason string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pa.tryReplyLocked(approvalReply{Reply: "reject", Source: source, Message: reason})
}

// Deleting execution handles may block before the session disappears from
// the store. Close admission across that entire interval, including errors.
func (g *approvalGate) beginSessionDeletion(sessionID string) func() {
	g.mu.Lock()
	if g.deletingSessions == nil {
		g.deletingSessions = make(map[string]int)
	}
	g.deletingSessions[sessionID]++
	g.forgetSessionLocked(sessionID)
	g.mu.Unlock()
	return func() {
		g.mu.Lock()
		g.deletingSessions[sessionID]--
		if g.deletingSessions[sessionID] == 0 {
			delete(g.deletingSessions, sessionID)
		}
		g.mu.Unlock()
	}
}

// Extension requests can outlive a turn or run without a CLI process.
func (g *approvalGate) cancelDesktopApprovalsLocked(sessionID string) {
	g.cancelAudioLocked(sessionID)
	for _, pa := range g.pending {
		if pa.desktopOnce && (g.desktopClosed || pa.sid == sessionID) {
			pa.tryReplyLocked(approvalReply{Reply: "reject", Source: "system", Message: "desktop approval canceled"})
		}
	}
}
