package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ApprovalGrant describes one in-memory session-scoped "always" grant.
// Grants live in memory only for the lifetime of the Hoxi process and never
// cover destructive commands or ones full trust cannot reduce
// (sessionGrantRefusal).
type ApprovalGrant struct {
	ID           string `json:"id"`
	SessionID    string `json:"sessionID"`
	SessionTitle string `json:"sessionTitle,omitempty"`
	Runtime      string `json:"runtime,omitempty"`
	Kind         string `json:"kind"` // "bash" | "tool" | "doom_loop" | "class" | "file"
	Tool         string `json:"tool"` // "bash" or tool name
	// Key is the internal lookup key (the raw command or a tool+args hash).
	// It is never serialized: it can contain credentials the redacted
	// Pattern hides, and only the gate needs it.
	Key       string `json:"-"`       // internal lookup key
	Pattern   string `json:"pattern"` // redacted human-readable command or args summary
	Scope     string `json:"scope"`   // "session_memory"
	Source    string `json:"source"`  // "desktop"
	CreatedAt int64  `json:"createdAt"`
	ExpiresAt int64  `json:"expiresAt,omitempty"`
}

// openCodeSessionGrantRefused applies sessionGrantRefusal to an OpenCode shell
// request, judged as the whole command like the card does.
func openCodeSessionGrantRefused(item map[string]interface{}) bool {
	if permissionCategory(item) != permissionCategoryBash {
		return false
	}
	command := firstString(itemMetadata(item)["command"])
	if strings.TrimSpace(command) == "" {
		if candidates := commandCandidates(item); len(candidates) > 0 {
			command = candidates[0]
		}
	}
	return sessionGrantRefusal(unwrapSandboxCommand(command)) != ""
}

func runnerExactGrantError(item map[string]interface{}) string {
	meta := itemMetadata(item)
	switch {
	case meta[devOfferKey] != nil:
		return "use the verified development grant or allow once"
	case firstString(meta[approvalOnceReasonKey]) == approvalSourcePathScope:
		return "command requires one-time approval because its workspace paths are not sandbox-enforced"
	case firstString(meta["nativePatchReason"]) != "":
		return "patch approval is one-time; select a file or workspace folder grant only if offered"
	case firstString(meta["externalEditScope"]) != "":
		return "external file edit cannot use an exact-call always grant; allow once or grant the workspace folder if offered"
	case func() bool { b, _ := meta["productionSSH"].(bool); return b }():
		return "production SSH calls require one-time approval; session-wide grants are disabled"
	case func() bool { b, _ := meta["explicitAskOnceOnly"].(bool); return b }(),
		meta["explicitAsk"] == true && permissionName(item) == "bash":
		return "explicit approval rule requires one-time confirmation; session-wide grants are disabled"
	}
	return ""
}

func (s *Service) runnerShellGrantApproves(item map[string]interface{}, sid, dir string) bool {
	if permissionName(item) != "bash" || runnerExactGrantError(item) != "" || isDestructivePermissionRequest(item) {
		return false
	}
	meta := itemMetadata(item)
	cwd := firstNonEmptyStr(firstString(meta["cwd"]), dir)
	return dir != "" && pathWithin(dir, cwd) && s.gate.hasAlways(sid, cwd, firstString(meta["command"]))
}

func shellGrantKey(cwd, command string) string {
	if !filepath.IsAbs(cwd) || command == "" {
		return ""
	}
	// Resolve at each use: a directory symlink may have been retargeted
	// since the user approved the command. The session lookup cache is not an
	// authorization boundary.
	resolved, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return ""
	}
	return filepath.Clean(cwd) + "\x00" + resolved + "\x00" + command
}

func makeGrantID(sessionID, kind, key string) string {
	sum := sha256.Sum256([]byte(sessionID + "\x00" + kind + "\x00" + key))
	return "grt_" + hex.EncodeToString(sum[:8])
}

func (s *Service) listApprovalGrants(sessionID, directory string) []ApprovalGrant {
	sidFilter := strings.TrimSpace(sessionID)
	dirFilter := normalizeComparePath(directory)

	raw := s.gate.listGrants()
	raw = append(raw, s.doomLoop.listExemptGrants()...)

	out := make([]ApprovalGrant, 0, len(raw))
	for _, g := range raw {
		if sidFilter != "" && g.SessionID != sidFilter {
			continue
		}
		title, rt, _ := s.enrichSessionMeta(g.SessionID)
		if dirFilter != "" {
			rec, ok := s.store.Meta(g.SessionID)
			if !ok || (normalizeComparePath(rec.ProjectDir) != dirFilter && normalizeComparePath(rec.WorktreePath) != dirFilter) {
				continue
			}
		}
		g.SessionTitle = title
		g.Runtime = rt
		out = append(out, g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt != out[j].CreatedAt {
			return out[i].CreatedAt > out[j].CreatedAt
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (s *Service) revokeApprovalGrants(id, sessionID string, all bool) int {
	id = strings.TrimSpace(id)
	sessionID = strings.TrimSpace(sessionID)
	revoked := s.gate.revokeGrants(id, sessionID, all)
	revoked += s.doomLoop.revokeExemptGrants(id, sessionID, all)
	return revoked
}

func (s *Service) handleApprovalGrants(w http.ResponseWriter, r *http.Request) {
	if isRemoteApprovalSource(requestApprovalSource(r)) {
		writeJSONError(w, http.StatusForbidden, "route is not available for remote controllers")
		return
	}
	q := r.URL.Query()
	switch r.Method {
	case http.MethodGet:
		grants := s.listApprovalGrants(q.Get("sessionID"), q.Get("directory"))
		writeJSON(w, http.StatusOK, map[string]interface{}{"grants": grants})
	case http.MethodDelete:
		id := strings.TrimSpace(q.Get("id"))
		sessionID := strings.TrimSpace(q.Get("sessionID"))
		all := q.Get("all") == "1" || q.Get("all") == "true"
		if id == "" && sessionID == "" && !all {
			writeJSONError(w, http.StatusBadRequest, "id, sessionID, or all=1 is required to revoke grants")
			return
		}
		revoked := s.revokeApprovalGrants(id, sessionID, all)
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"revoked": revoked,
			"grants":  s.listApprovalGrants("", ""),
		})
	default:
		writeJSONError(w, http.StatusMethodNotAllowed, "GET or DELETE required")
	}
}

func (g *approvalGate) listGrants() []ApprovalGrant {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []ApprovalGrant
	for _, cmds := range g.always {
		for _, gr := range cmds {
			out = append(out, gr)
		}
	}
	for _, tools := range g.toolAlways {
		for _, gr := range tools {
			out = append(out, gr)
		}
	}
	now := time.Now().UnixMilli()
	for sid, classes := range g.classGrants {
		for k, gr := range classes {
			if gr.ExpiresAt > 0 && now >= gr.ExpiresAt {
				delete(classes, k)
				continue
			}
			out = append(out, gr)
		}
		if len(classes) == 0 {
			delete(g.classGrants, sid)
		}
	}
	return out
}

func (g *approvalGate) revokeGrants(id, sessionID string, all bool) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	revoked := 0
	for sid, cmds := range g.always {
		if sessionID != "" && sid != sessionID {
			continue
		}
		for k, gr := range cmds {
			if all || (sessionID != "" && id == "") || (id != "" && gr.ID == id) {
				delete(cmds, k)
				revoked++
			}
		}
		if len(cmds) == 0 {
			delete(g.always, sid)
		}
	}
	for sid, classes := range g.classGrants {
		if sessionID != "" && sid != sessionID {
			continue
		}
		for k, gr := range classes {
			if all || (sessionID != "" && id == "") || (id != "" && gr.ID == id) {
				delete(classes, k)
				revoked++
			}
		}
		if len(classes) == 0 {
			delete(g.classGrants, sid)
		}
	}
	for sid, tools := range g.toolAlways {
		if sessionID != "" && sid != sessionID {
			continue
		}
		for k, gr := range tools {
			if all || (sessionID != "" && id == "") || (id != "" && gr.ID == id) {
				delete(tools, k)
				revoked++
			}
		}
		if len(tools) == 0 {
			delete(g.toolAlways, sid)
		}
	}
	return revoked
}
