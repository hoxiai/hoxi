package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Doom-loop guard for CLI runtimes, mirroring OpenCode's built-in check: a
// model that issues the same tool call with identical input several times in
// a row is usually stuck, so the next identical call waits for the user
// (permission "doom_loop") instead of burning tokens. Rejecting it tells the
// model why, which is often enough to break the loop.

const (
	doomLoopThreshold       = 3
	doomLoopNoEditThreshold = 3
)

// Status tools are polled with the same input on purpose.
var doomLoopPollingTools = map[string]bool{
	"BashOutput":     true,
	"TaskOutput":     true,
	"TaskGet":        true,
	"TaskList":       true,
	"command_status": true,
	"agent_status":   true,
	"agent_wait":     true,
	"wait":           true,
	"wait_5_seconds": true,
}

func isDoomLoopPollingCall(tool string, input json.RawMessage) bool {
	if doomLoopPollingTools[tool] || doomLoopPollingTools[strings.ToLower(strings.TrimSpace(tool))] {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "bash":
		act := extractDoomLoopToolAction(input)
		return act == "output" || act == "list"
	case "manage_task":
		act := extractDoomLoopToolAction(input)
		return act == "status" || act == "list"
	case "manage_subagents":
		return extractDoomLoopToolAction(input) == "list"
	case "hoxi_computer":
		act := extractDoomLoopToolAction(input)
		if act == "status" || act == "apps" || act == "wait" {
			return true
		}
		if act == "state" || act == "screenshot" {
			return !hasDoomLoopNonEmptyField(input, "app", "App")
		}
		if act == "menu" {
			return !hasDoomLoopNonEmptyField(input, "menuPath")
		}
		return false
	case "hoxi_browser":
		act := extractDoomLoopToolAction(input)
		return act == "snapshot" || act == "screenshot" || act == "diagnostics" || act == "wait" || act == "locate" || act == "network" || act == "downloads"
	}
	return false
}

func isDoomLoopScrollCall(tool string, input json.RawMessage) bool {
	name := strings.ToLower(strings.TrimSpace(tool))
	if name == "scroll" || strings.HasSuffix(name, "_scroll") || strings.HasSuffix(name, ".scroll") {
		return true
	}
	act := extractDoomLoopToolAction(input)
	return act == "scroll" || strings.HasPrefix(act, "scroll_") || strings.HasPrefix(act, "scroll-")
}

var (
	doomLoopDevNullRedirRe = regexp.MustCompile(`(?:&|\d+)?>>?\s*/dev/null\b`)
	doomLoopFdDupRe        = regexp.MustCompile(`\d*>&\d+`)
	doomLoopHereStrRe      = regexp.MustCompile(`<<<?`)
	doomLoopFileRedirRe    = regexp.MustCompile(`(?:^|[^<>&])\d*>>?\|?\s*\S`)
	doomLoopSedInPlaceRe   = regexp.MustCompile(`\bsed\b[^\n;|&]*\s-(?:[a-zA-Z]*i|--in-place)\b`)
	doomLoopPerlInPlaceRe  = regexp.MustCompile(`\bperl\b[^\n;|&]*\s-[a-zA-Z]*i`)
	doomLoopMutatingBinRe  = regexp.MustCompile(`\b(?:tee|patch|cp|mv|rm|mkdir|rmdir|touch|truncate|install|dd|chmod|chown|ln)\b`)
	doomLoopInlineEvalRe   = regexp.MustCompile(`\b(?:python3?|node|ruby|perl|php)\b[^\n]*\s-(?:c|e)\b`)
	doomLoopHeredocEvalRe  = regexp.MustCompile(`\b(?:python3?|node|ruby|perl|php|sh|bash|zsh)\b[^\n]*<<`)
)

var doomLoopGitMutateSubcommands = map[string]bool{
	"add":         true,
	"commit":      true,
	"apply":       true,
	"am":          true,
	"checkout":    true,
	"switch":      true,
	"restore":     true,
	"reset":       true,
	"clean":       true,
	"revert":      true,
	"cherry-pick": true,
	"merge":       true,
	"rebase":      true,
	"mv":          true,
	"rm":          true,
	"push":        true,
	"pull":        true,
	"fetch":       true,
}

func tokenizeDoomLoopWords(seg string) []string {
	var words []string
	var cur strings.Builder
	var quote byte
	inWord := false
	flush := func() {
		if inWord {
			words = append(words, cur.String())
			cur.Reset()
			inWord = false
		}
	}
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if quote == '\'' {
			if c == '\'' {
				quote = 0
			} else {
				cur.WriteByte(c)
				inWord = true
			}
			continue
		}
		if c == '\\' && i+1 < len(seg) {
			i++
			cur.WriteByte(seg[i])
			inWord = true
			continue
		}
		if quote == '"' {
			if c == '"' {
				quote = 0
			} else {
				cur.WriteByte(c)
				inWord = true
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			inWord = true
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' {
			flush()
			continue
		}
		cur.WriteByte(c)
		inWord = true
	}
	flush()
	return words
}

func isDoomLoopMutatingGitSegment(words []string) bool {
	i := 0
	for i < len(words) {
		w := words[i]
		if strings.Contains(w, "=") && !strings.HasPrefix(w, "-") {
			i++
			continue
		}
		switch w {
		case "if", "then", "else", "elif", "fi", "do", "done", "!", "time", "nohup", "command", "env":
			i++
			continue
		}
		break
	}
	if i >= len(words) {
		return false
	}
	base := strings.ToLower(filepath.Base(strings.ReplaceAll(words[i], `\`, "/")))
	if base != "git" && base != "git.exe" {
		return false
	}
	i++
	for i < len(words) && strings.HasPrefix(words[i], "-") {
		f := words[i]
		if f == "--" {
			return false
		}
		switch f {
		case "-C", "-c", "--git-dir", "--work-tree", "--namespace", "--super-prefix", "--config-env", "--exec-path":
			i += 2
		default:
			i++
		}
	}
	if i >= len(words) {
		return false
	}
	sub := strings.ToLower(words[i])
	rest := words[i+1:]
	if doomLoopGitMutateSubcommands[sub] {
		return true
	}
	switch sub {
	case "stash":
		if len(rest) == 0 {
			return true
		}
		action := strings.ToLower(rest[0])
		return action != "list" && action != "show"
	case "worktree":
		return len(rest) > 0 && strings.ToLower(rest[0]) != "list"
	case "submodule":
		return len(rest) > 0 && strings.ToLower(rest[0]) != "status"
	case "tag":
		if len(rest) == 0 {
			return false
		}
		for _, a := range rest {
			if a == "-l" || a == "--list" || a == "-v" || a == "--verify" {
				return false
			}
		}
		return true
	case "branch":
		for _, a := range rest {
			switch a {
			case "-d", "-D", "-m", "-M", "-c", "-C", "--delete", "--move", "--copy", "--unset-upstream":
				return true
			}
			if strings.HasPrefix(a, "--set-upstream-to") {
				return true
			}
		}
		return false
	}
	return false
}

func hasDoomLoopMutatingGit(cmd string) bool {
	if !strings.Contains(strings.ToLower(cmd), "git") {
		return false
	}
	for _, seg := range splitCommandChain(cmd) {
		if isDoomLoopMutatingGitSegment(tokenizeDoomLoopWords(seg)) {
			return true
		}
	}
	return false
}

func isDoomLoopMutatingBash(cmd string) bool {
	cmd = strings.TrimSpace(cmd)
	if len(cmd) >= 2 && cmd[0] == '"' && cmd[len(cmd)-1] == '"' {
		if unquoted, err := strconv.Unquote(cmd); err == nil {
			cmd = strings.TrimSpace(unquoted)
		}
	}
	if cmd == "" {
		return false
	}
	scrubbed := doomLoopDevNullRedirRe.ReplaceAllString(cmd, " ")
	scrubbed = doomLoopFdDupRe.ReplaceAllString(scrubbed, " ")
	scrubbed = doomLoopHereStrRe.ReplaceAllString(scrubbed, " ")
	if doomLoopFileRedirRe.MatchString(scrubbed) {
		return true
	}
	return doomLoopSedInPlaceRe.MatchString(cmd) ||
		doomLoopPerlInPlaceRe.MatchString(cmd) ||
		doomLoopMutatingBinRe.MatchString(cmd) ||
		hasDoomLoopMutatingGit(cmd) ||
		doomLoopInlineEvalRe.MatchString(cmd) ||
		doomLoopHeredocEvalRe.MatchString(cmd)
}

func isDoomLoopMutatingCall(tool string, input json.RawMessage) bool {
	if isMutatingToolName(tool) {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(tool)) {
	case "bash", "run_shell_command", "run_command", "shell":
		var parsed map[string]interface{}
		if json.Unmarshal(input, &parsed) == nil && parsed != nil {
			cmd := firstString(parsed["command"], parsed["CommandLine"], parsed["cmd"])
			return isDoomLoopMutatingBash(cmd)
		}
	case "hoxi_computer":
		switch extractDoomLoopToolAction(input) {
		case "click", "type", "key", "drag", "batch":
			return true
		case "menu":
			return hasDoomLoopNonEmptyField(input, "menuPath", "MenuPath", "menu_path")
		}
	case "hoxi_browser":
		switch extractDoomLoopToolAction(input) {
		case "click", "type", "navigate", "back", "forward", "reload", "drag", "select", "key",
			"dialog", "upload", "evaluate", "batch", "tab_new", "tab_select", "tab_close", "close":
			return true
		}
	}
	return false
}

func hasDoomLoopNonEmptyField(input json.RawMessage, keys ...string) bool {
	var parsed map[string]interface{}
	if json.Unmarshal(input, &parsed) != nil || parsed == nil {
		return false
	}
	for _, k := range keys {
		v, ok := parsed[k]
		if !ok || v == nil {
			continue
		}
		if s, isStr := v.(string); isStr {
			trimmed := strings.TrimSpace(s)
			if len(trimmed) >= 2 && trimmed[0] == '"' && trimmed[len(trimmed)-1] == '"' {
				if unquoted, err := strconv.Unquote(trimmed); err == nil {
					trimmed = strings.TrimSpace(unquoted)
				}
			}
			if trimmed != "" {
				return true
			}
			continue
		}
		// Non-string value (fail closed so malformed app fields do not bypass doom_loop).
		return true
	}
	return false
}

func extractDoomLoopToolField(input json.RawMessage, keys ...string) string {
	var parsed map[string]interface{}
	if json.Unmarshal(input, &parsed) != nil || parsed == nil {
		return ""
	}
	vals := make([]interface{}, 0, len(keys))
	for _, k := range keys {
		vals = append(vals, parsed[k])
	}
	raw := strings.TrimSpace(firstString(vals...))
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		if unquoted, err := strconv.Unquote(raw); err == nil {
			raw = strings.TrimSpace(unquoted)
		}
	}
	return raw
}

func extractDoomLoopToolAction(input json.RawMessage) string {
	return strings.ToLower(extractDoomLoopToolField(input, "Action", "action"))
}

type doomLoopGuard struct {
	mu        sync.Mutex
	recent    map[string][]string         // session → fingerprints of its latest consecutive calls
	sinceEdit map[string]map[string]int   // session → fingerprint counts since last file mutation in this turn
	turn      map[string]string           // session → turn the recent calls belong to
	exempt    map[string]map[string]int64 // session → tools the user always allows (createdAt ms)
}

func newDoomLoopGuard() *doomLoopGuard {
	return &doomLoopGuard{
		recent:    make(map[string][]string),
		sinceEdit: make(map[string]map[string]int),
		turn:      make(map[string]string),
		exempt:    make(map[string]map[string]int64),
	}
}

// doomLoopScopedKey namespaces a subagent guard key under its owning root
// session ("<ownerSessionID>:<subagentKey>") so repeat counters stay isolated
// per subagent while "always" exemptions, turn resets, listing, and revocation
// resolve cleanly under the root session.
func doomLoopScopedKey(ownerSessionID, guardKey string) string {
	owner := strings.TrimSpace(ownerSessionID)
	key := strings.TrimSpace(guardKey)
	if key == "" {
		return owner
	}
	if owner == "" || key == owner || strings.HasPrefix(key, owner+":") {
		return key
	}
	return owner + ":" + key
}

// doomLoopOwnerSession maps a scoped guardKey (e.g. "<parentSessionID>:<childID>"
// or "<parentSessionID>:agy_sub:<convID>") back to its owning root session ID so
// "always" exemptions are attributed to and revocable under the root session.
func doomLoopOwnerSession(guardKey string) string {
	if idx := strings.IndexByte(guardKey, ':'); idx > 0 {
		return guardKey[:idx]
	}
	return guardKey
}

func matchesDoomLoopScope(key, sessionID string) bool {
	return key == sessionID || (sessionID != "" && strings.HasPrefix(key, sessionID+":"))
}

// observe records a call and reports whether it completes a run of
// doomLoopThreshold identical calls within one turn (or repeats the same
// non-mutating call doomLoopNoEditThreshold times in one turn without any file
// modification in between): the user asking for the same check (`go test ./...`)
// in consecutive turns, or re-running a check after editing a file, is not a loop.
func (g *doomLoopGuard) observe(sessionID, turnID, tool string, input json.RawMessage) bool {
	return g.observeWithThreshold(sessionID, turnID, tool, input, doomLoopThreshold)
}

func (g *doomLoopGuard) observeWithThreshold(sessionID, turnID, tool string, input json.RawMessage, threshold int) bool {
	if threshold <= 0 {
		threshold = doomLoopThreshold
	}
	if isDoomLoopPollingCall(tool, input) {
		return false
	}
	fp := toolCallFingerprint(tool, input)
	ownerID := doomLoopOwnerSession(sessionID)
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.exempt[sessionID][tool] > 0 || (ownerID != sessionID && g.exempt[ownerID][tool] > 0) {
		return false
	}
	if g.turn[sessionID] != turnID {
		g.turn[sessionID] = turnID
		delete(g.recent, sessionID)
		delete(g.sinceEdit, sessionID)
	}
	if isDoomLoopScrollCall(tool, input) {
		delete(g.recent, sessionID)
		delete(g.sinceEdit, sessionID)
		return false
	}
	calls := append(g.recent[sessionID], fp)
	if len(calls) > threshold {
		calls = calls[len(calls)-threshold:]
	}
	g.recent[sessionID] = calls
	consecutiveMatch := len(calls) >= threshold
	if consecutiveMatch {
		for _, c := range calls {
			if c != fp {
				consecutiveMatch = false
				break
			}
		}
	}
	if consecutiveMatch {
		return true
	}

	if isDoomLoopMutatingCall(tool, input) {
		// A file mutation changes workspace state, so reset non-consecutive
		// repeat counts while recording this mutation's own fingerprint.
		g.sinceEdit[sessionID] = map[string]int{fp: 1}
		return false
	}
	if g.sinceEdit[sessionID] == nil {
		g.sinceEdit[sessionID] = make(map[string]int)
	}
	g.sinceEdit[sessionID][fp]++
	return g.sinceEdit[sessionID][fp] >= threshold
}

// settle clears the run after the user answered, so allowing a call once
// does not re-ask on every following identical call.
func (g *doomLoopGuard) settle(sessionID, tool string, always bool) {
	ownerID := doomLoopOwnerSession(sessionID)
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.recent, sessionID)
	delete(g.sinceEdit, sessionID)
	if !always {
		return
	}
	if g.exempt[ownerID] == nil {
		g.exempt[ownerID] = make(map[string]int64)
	}
	g.exempt[ownerID][tool] = time.Now().UnixMilli()
}

// resetTurn clears per-turn repeat counters when a turn finishes, including
// any synthetic subagent guard keys scoped under sessionID.
func (g *doomLoopGuard) resetTurn(sessionID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k := range g.recent {
		if matchesDoomLoopScope(k, sessionID) {
			delete(g.recent, k)
		}
	}
	for k := range g.sinceEdit {
		if matchesDoomLoopScope(k, sessionID) {
			delete(g.sinceEdit, k)
		}
	}
	for k := range g.turn {
		if matchesDoomLoopScope(k, sessionID) {
			delete(g.turn, k)
		}
	}
}

// forget drops a session's guard state (and any synthetic subagent keys scoped
// under it) once it is deleted.
func (g *doomLoopGuard) forget(sessionID string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k := range g.recent {
		if matchesDoomLoopScope(k, sessionID) {
			delete(g.recent, k)
		}
	}
	for k := range g.sinceEdit {
		if matchesDoomLoopScope(k, sessionID) {
			delete(g.sinceEdit, k)
		}
	}
	for k := range g.turn {
		if matchesDoomLoopScope(k, sessionID) {
			delete(g.turn, k)
		}
	}
	for k := range g.exempt {
		if matchesDoomLoopScope(k, sessionID) {
			delete(g.exempt, k)
		}
	}
}

func (g *doomLoopGuard) listExemptGrants() []ApprovalGrant {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []ApprovalGrant
	for sid, tools := range g.exempt {
		for tool, createdAt := range tools {
			key := "doom_loop:" + tool
			out = append(out, ApprovalGrant{
				ID:        makeGrantID(sid, "doom_loop", key),
				SessionID: sid,
				Kind:      "doom_loop",
				Tool:      tool,
				Key:       key,
				Pattern:   tool,
				Scope:     "session_memory",
				Source:    "desktop",
				CreatedAt: createdAt,
			})
		}
	}
	return out
}

func (g *doomLoopGuard) revokeExemptGrants(id, sessionID string, all bool) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	revoked := 0
	for sid, tools := range g.exempt {
		if sessionID != "" && !matchesDoomLoopScope(sid, sessionID) {
			continue
		}
		for tool := range tools {
			key := "doom_loop:" + tool
			gid := makeGrantID(sid, "doom_loop", key)
			if all || (sessionID != "" && id == "") || (id != "" && gid == id) {
				delete(tools, tool)
				revoked++
			}
		}
		if len(tools) == 0 {
			delete(g.exempt, sid)
		}
	}
	return revoked
}

// toolCallFingerprint hashes the tool name and its input with keys sorted,
// so formatting differences do not hide a repeat.
func toolCallFingerprint(tool string, input json.RawMessage) string {
	canonical := []byte(strings.TrimSpace(string(input)))
	var v interface{}
	if json.Unmarshal(input, &v) == nil {
		// Match the native step guard: a new timeline label is not a new command.
		if args, ok := v.(map[string]any); ok {
			switch strings.ToLower(strings.TrimSpace(tool)) {
			case "bash", "shell", "run_shell_command", "execute_command", "terminal":
				delete(args, "description")
			case "run_command":
				delete(args, "description")
				delete(args, "toolSummary")
			}
		}
		if raw, err := json.Marshal(v); err == nil {
			canonical = raw
		}
	}
	sum := sha256.Sum256(append([]byte(tool+"\x00"), canonical...))
	return hex.EncodeToString(sum[:])
}

func isNativeEngineLoopGuardedReadTool(lowerTool string) bool {
	switch lowerTool {
	case "read", "grep", "glob", "hoxi_code_index", "code_search", "symbol_inspect", "impact_analysis":
		return true
	default:
		return false
	}
}

// gateDoomLoop asks the user before a repeated call runs. It reports whether
// the call may proceed to the normal policy, and the reason when it may not.
func (s *Service) gateDoomLoop(r *http.Request, cred hookCredential, tool string, input json.RawMessage, callID string) (bool, string) {
	return s.gateDoomLoopKeyed(r, cred, cred.sessionID, tool, input, callID)
}

// gateDoomLoopKeyed tracks repeats under guardKey (namespaced under
// cred.sessionID when the call came from a subagent) while asking the user in
// cred's session.
func (s *Service) gateDoomLoopKeyed(r *http.Request, cred hookCredential, guardKey, tool string, input json.RawMessage, callID string) (bool, string) {
	return s.gateDoomLoopKeyedWithThreshold(r, cred, guardKey, tool, input, callID, doomLoopThreshold)
}

func (s *Service) gateDoomLoopKeyedWithThreshold(r *http.Request, cred hookCredential, guardKey, tool string, input json.RawMessage, callID string, threshold int) (bool, string) {
	scopedKey := doomLoopScopedKey(cred.sessionID, guardKey)
	if !s.doomLoop.observeWithThreshold(scopedKey, cred.messageID, tool, input, threshold) {
		return true, ""
	}
	var shown interface{}
	if json.Unmarshal(input, &shown) != nil {
		shown = string(input)
	}
	id := runnerPermissionID + randomHex(12)
	req := map[string]interface{}{
		"id":         id,
		"sessionID":  cred.sessionID,
		"permission": "doom_loop",
		"patterns":   []string{tool},
		"metadata":   map[string]interface{}{"tool": tool, "input": shown},
		"always":     []string{tool},
		"tool": map[string]interface{}{
			"messageID": cred.messageID,
			"callID":    callID,
		},
	}
	stampSubagentOrigin(req, cred.subagentSessionID)
	reason := "Hoxi stopped a repeated tool call: " + tool + " was called " +
		"several times in a row with identical input. Try a different approach."
	if s.ApprovalPolicy().Mode == ApprovalModeUnattended {
		s.doomLoop.settle(scopedKey, tool, false)
		s.recordUnattendedDeny(cred, req, unattendedCategoryTool)
		return false, reason
	}
	answer := s.awaitReply(r, cred, id, req)
	s.doomLoop.settle(scopedKey, tool, answer.Reply == "always")
	if answer.Reply == "once" || answer.Reply == "always" {
		return true, ""
	}
	if msg := strings.TrimSpace(answer.Message); msg != "" {
		reason += " User note: " + msg
	}
	return false, reason
}
