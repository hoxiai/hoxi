package runner

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/hoxiai/hoxi/internal/runner/memstore"
)

const (
	defaultSessionHistoryLimit    = 5
	maxSessionHistoryLimit        = 20
	defaultSessionHistoryMaxBytes = 16 * 1024
	maxSessionHistoryMaxBytes     = 64 * 1024
	minSessionHistoryMaxBytes     = 1024
	sessionHistoryOmittedMarker   = "[... omitted ...]"
)

// SessionHistoryQuery specifies pagination and budget options for reading
// historical turns of a session on demand.
type SessionHistoryQuery struct {
	Turn     int // 1-based exact turn to inspect (takes precedence over Before/Limit)
	Before   int // 1-based exclusive upper bound for pagination (0 = end)
	Limit    int // max turns to return (default 5, max 20)
	MaxBytes int // total rendered byte budget (default 16384, max 65536)
}

// SessionHistoryTool summarizes one tool call inside a historical turn.
type SessionHistoryTool struct {
	Tool   string `json:"tool"`
	Status string `json:"status"`
	Title  string `json:"title,omitempty"`
	Input  string `json:"input,omitempty"`
	Output string `json:"output,omitempty"`
}

// SessionHistoryTurn is one 1-based logical exchange (user prompt + assistant
// steps and final reply) returned by GET /api/hoxi/sessions/{id}/history.
type SessionHistoryTurn struct {
	Turn      int                  `json:"turn"`
	MessageID string               `json:"messageID,omitempty"`
	CreatedAt int64                `json:"createdAt,omitempty"`
	User      string               `json:"user,omitempty"`
	Reply     string               `json:"reply,omitempty"`
	Tools     []SessionHistoryTool `json:"tools,omitempty"`
	Truncated bool                 `json:"truncated,omitempty"`
}

// SessionHistoryPage is the bounded JSON response for read-only session
// history inspection during cross-agent handoff or long-session recall.
type SessionHistoryPage struct {
	SessionID  string               `json:"sessionID"`
	TotalTurns int                  `json:"totalTurns"`
	FromTurn   int                  `json:"fromTurn,omitempty"`
	ToTurn     int                  `json:"toTurn,omitempty"`
	HasMore    bool                 `json:"hasMore"`
	Turns      []SessionHistoryTurn `json:"turns"`
}

type logicalHistoryTurn struct {
	number    int
	messageID string
	createdAt int64
	userParts []string
	replyText []string
	tools     []SessionHistoryTool
}

// condenseMiddleUTF8 preserves both the opening context and the closing
// conclusion/error text of s within maxBytes UTF-8 bytes.
func condenseMiddleUTF8(s string, maxBytes int, headRatio float64) string {
	s = strings.TrimSpace(s)
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	marker := "\n" + sessionHistoryOmittedMarker + "\n"
	if maxBytes <= len(marker)+24 {
		return cutUTF8Tail(s, maxBytes)
	}
	room := maxBytes - len(marker)
	headBudget := int(float64(room) * headRatio)
	if headBudget < 16 {
		headBudget = 16
	}
	if headBudget > room-16 {
		headBudget = room / 2
	}
	head := cutUTF8Head(s, headBudget)
	tailBudget := room - len(head)
	tail := cutUTF8Tail(s, tailBudget)
	return head + marker + tail
}

// condenseAssistantReplyExcerpt folds the middle of a long assistant reply on
// valid UTF-8 boundaries while giving 65% of the budget to the tail so final
// conclusions and exact error messages survive handoff compression.
func condenseAssistantReplyExcerpt(txt string, maxBytes int) string {
	cleaned := strings.TrimSpace(memstore.StripANSI(txt))
	if maxBytes <= 0 || len(cleaned) <= maxBytes {
		return cleaned
	}
	return condenseMiddleUTF8(cleaned, maxBytes, 0.35)
}

func cutUTF8Head(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return strings.TrimRight(s[:end], " \t\r\n")
}

func cutUTF8Tail(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	start := len(s) - maxBytes
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return strings.TrimLeft(s[start:], " \t\r\n")
}

func groupLogicalHistoryTurns(turns []MessageTurn) []logicalHistoryTurn {
	var grouped []logicalHistoryTurn
	ensureCurrent := func(t MessageTurn) *logicalHistoryTurn {
		if len(grouped) == 0 {
			grouped = append(grouped, logicalHistoryTurn{
				number:    1,
				messageID: t.Info.ID,
				createdAt: t.Info.Time.Created,
			})
		}
		return &grouped[len(grouped)-1]
	}

	for _, t := range turns {
		role := strings.ToLower(strings.TrimSpace(t.Info.Role))
		if role == "user" {
			var texts []string
			for _, p := range t.Parts {
				switch p.Type {
				case "text":
					if txt := strings.TrimSpace(p.Text); txt != "" {
						texts = append(texts, txt)
					}
				case "file":
					if p.Filename != "" {
						texts = append(texts, fmt.Sprintf("[attachment: %s]", p.Filename))
					}
				}
			}
			grouped = append(grouped, logicalHistoryTurn{
				number:    len(grouped) + 1,
				messageID: t.Info.ID,
				createdAt: t.Info.Time.Created,
				userParts: texts,
			})
			continue
		}

		cur := ensureCurrent(t)
		for _, p := range t.Parts {
			switch p.Type {
			case "text":
				if strings.HasSuffix(p.ID, "_text_denied") {
					continue
				}
				if txt := strings.TrimSpace(p.Text); txt != "" {
					cur.replyText = append(cur.replyText, txt)
				}
			case "tool":
				if p.State == nil {
					continue
				}
				status := firstNonEmptyStr(p.State.Status, "completed")
				out := strings.TrimSpace(firstNonEmptyStr(p.State.Error, p.State.Output))
				if out != "" {
					out = redactMemorySecrets(stripHandoffToolOutputPreamble(out))
				}
				inSummary := summarizeToolInputForHistory(p.State.Input)
				cur.tools = append(cur.tools, SessionHistoryTool{
					Tool:   firstNonEmptyStr(p.Tool, "tool"),
					Status: status,
					Title:  strings.TrimSpace(p.State.Title),
					Input:  redactMemorySecrets(inSummary),
					Output: out,
				})
			}
		}
	}
	return grouped
}

func summarizeToolInputForHistory(input map[string]interface{}) string {
	if len(input) == 0 {
		return ""
	}
	target := firstString(
		input["filePath"], input["file_path"], input["path"], input["Path"],
		input["command"], input["CommandLine"], input["pattern"], input["query"],
		input["symbol"], input["url"],
	)
	return strings.TrimSpace(target)
}

func parseSessionHistoryQuery(q url.Values) SessionHistoryQuery {
	parseInt := func(key string) int {
		v, err := strconv.Atoi(strings.TrimSpace(q.Get(key)))
		if err != nil {
			return 0
		}
		return v
	}
	return SessionHistoryQuery{
		Turn:     parseInt("turn"),
		Before:   parseInt("before"),
		Limit:    parseInt("limit"),
		MaxBytes: parseInt("maxBytes"),
	}
}

// BuildSessionHistoryPage renders a deterministic, byte-bounded page of 1-based
// logical turns from rec, prioritizing each turn's user prompt and final reply
// while folding bulky tool outputs.
func BuildSessionHistoryPage(rec SessionRecord, q SessionHistoryQuery) SessionHistoryPage {
	grouped := groupLogicalHistoryTurns(rec.Turns)
	total := len(grouped)
	page := SessionHistoryPage{
		SessionID:  rec.ID,
		TotalTurns: total,
		Turns:      []SessionHistoryTurn{},
	}
	if total == 0 {
		return page
	}

	limit := q.Limit
	if limit <= 0 {
		limit = defaultSessionHistoryLimit
	}
	if limit > maxSessionHistoryLimit {
		limit = maxSessionHistoryLimit
	}
	maxBytes := q.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultSessionHistoryMaxBytes
	}
	if maxBytes < minSessionHistoryMaxBytes {
		maxBytes = minSessionHistoryMaxBytes
	}
	if maxBytes > maxSessionHistoryMaxBytes {
		maxBytes = maxSessionHistoryMaxBytes
	}

	var slice []logicalHistoryTurn
	if q.Turn > 0 {
		if q.Turn <= total {
			slice = grouped[q.Turn-1 : q.Turn]
		}
	} else {
		end := total
		if q.Before > 0 && q.Before-1 < end {
			end = q.Before - 1
		}
		if end < 0 {
			end = 0
		}
		start := end - limit
		if start < 0 {
			start = 0
		}
		slice = grouped[start:end]
	}
	if len(slice) == 0 {
		return page
	}

	perTurnBudget := maxBytes / len(slice)
	if perTurnBudget < 512 {
		perTurnBudget = 512
	}

	for _, item := range slice {
		rendered := renderLogicalHistoryTurn(item, perTurnBudget)
		page.Turns = append(page.Turns, rendered)
	}
	page.FromTurn = page.Turns[0].Turn
	page.ToTurn = page.Turns[len(page.Turns)-1].Turn
	page.HasMore = page.FromTurn > 1
	return page
}

func renderLogicalHistoryTurn(item logicalHistoryTurn, budget int) SessionHistoryTurn {
	userRaw := redactMemorySecrets(strings.TrimSpace(strings.Join(item.userParts, "\n\n")))
	replyRaw := redactMemorySecrets(strings.TrimSpace(strings.Join(item.replyText, "\n\n")))

	// Reserve budget for final reply first, then user prompt, then tool logs.
	userCap := budget / 3
	if userCap < 256 {
		userCap = 256
	}
	replyCap := budget - min(len(userRaw), userCap)
	if replyCap < budget/2 {
		replyCap = budget / 2
	}

	truncated := false
	userOut := userRaw
	if len(userOut) > userCap {
		userOut = cutUTF8Head(userOut, userCap) + "..."
		truncated = true
	}

	replyOut := replyRaw
	if len(replyOut) > replyCap {
		replyOut = condenseAssistantReplyExcerpt(replyOut, replyCap)
		truncated = true
	}

	remaining := budget - len(userOut) - len(replyOut)
	var toolsOut []SessionHistoryTool
	if len(item.tools) > 0 && remaining > 128 {
		perTool := remaining / len(item.tools)
		if perTool < 160 {
			perTool = 160
		}
		usedTools := 0
		for _, tc := range item.tools {
			if usedTools >= remaining && len(toolsOut) > 0 {
				truncated = true
				break
			}
			t := tc
			if len(t.Input) > 200 {
				t.Input = cutUTF8Head(t.Input, 200) + "..."
				truncated = true
			}
			outCap := perTool - len(t.Input) - len(t.Title) - 32
			if outCap < 120 {
				outCap = 120
			}
			if len(t.Output) > outCap {
				t.Output = condenseMiddleUTF8(t.Output, outCap, 0.4)
				truncated = true
			}
			usedTools += len(t.Tool) + len(t.Title) + len(t.Input) + len(t.Output) + 24
			toolsOut = append(toolsOut, t)
		}
	} else if len(item.tools) > 0 {
		// Keep compact tool names/statuses even under tight budgets.
		for _, tc := range item.tools {
			toolsOut = append(toolsOut, SessionHistoryTool{
				Tool:   tc.Tool,
				Status: tc.Status,
				Title:  tc.Title,
			})
		}
		truncated = true
	}

	return SessionHistoryTurn{
		Turn:      item.number,
		MessageID: item.messageID,
		CreatedAt: item.createdAt,
		User:      userOut,
		Reply:     replyOut,
		Tools:     toolsOut,
		Truncated: truncated,
	}
}

func (s *Service) handleSessionHistory(w http.ResponseWriter, r *http.Request, sessionID string) {
	if isRemoteApprovalSource(requestApprovalSource(r)) {
		writeJSONError(w, http.StatusForbidden, "session history inspection is desktop-only")
		return
	}
	if r.Method != http.MethodGet {
		writeJSONError(w, http.StatusMethodNotAllowed, "GET required")
		return
	}
	rec, ok := s.store.Get(sessionID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "runner session not found")
		return
	}
	if directory := strings.TrimSpace(r.URL.Query().Get("directory")); directory != "" &&
		normalizeComparePath(directory) != normalizeComparePath(rec.WorktreePath) &&
		normalizeComparePath(directory) != normalizeComparePath(rec.ProjectDir) {
		writeJSONError(w, http.StatusConflict, "session directory does not match its binding")
		return
	}
	page := BuildSessionHistoryPage(rec, parseSessionHistoryQuery(r.URL.Query()))
	writeJSON(w, http.StatusOK, page)
}

func summarizeHandoffToolPart(p MessagePart) string {
	if p.State == nil {
		return ""
	}
	tool := firstNonEmptyStr(p.Tool, "tool")
	status := firstNonEmptyStr(p.State.Status, "completed")
	fileTarget := firstString(
		p.State.Input["filePath"], p.State.Input["file_path"],
		p.State.Input["Path"], p.State.Input["path"],
		p.State.Input["file"], p.State.Input["TargetFile"],
		p.State.Input["target_file"], p.State.Input["AbsolutePath"],
	)
	if isAgyBrainPath(fileTarget) {
		return ""
	}
	target := firstNonEmptyStr(fileTarget, firstString(
		p.State.Input["symbol"], p.State.Input["Symbol"],
		p.State.Input["command"], p.State.Input["CommandLine"],
		p.State.Input["pattern"], p.State.Input["query"],
		p.State.Title,
	))
	summary := fmt.Sprintf("Tool %s [%s]", tool, status)
	if target != "" {
		summary += ": " + singleLineExcerpt(target, 160)
		if qual := extractToolLocationQualifier(p.State.Input); qual != "" && !strings.Contains(target, qual) {
			summary += " " + qual
		}
	}
	if status == "error" || strings.TrimSpace(p.State.Error) != "" {
		errTxt := firstNonEmptyStr(p.State.Error, p.State.Output)
		if strings.TrimSpace(errTxt) != "" {
			summary += " — error: " + redactMemorySecrets(singleLineExcerpt(errTxt, 240))
		}
		return summary
	}
	lowerTool := strings.ToLower(strings.TrimSpace(tool))
	if lowerTool != "read" && lowerTool != "view_file" && lowerTool != "read_file" {
		if out := stripHandoffToolOutputPreamble(p.State.Output); out != "" {
			summary += " — " + redactMemorySecrets(singleLineExcerpt(out, 160))
		}
	}
	return summary
}

// stripHandoffToolOutputPreamble removes Antigravity's timestamp, truncation,
// and task-log headers before excerpting tool output for handoff summaries, so
// a new conversation is not pointed at a prior conversation's brain/ directory.
func stripHandoffToolOutputPreamble(out string) string {
	var kept []string
	inPreamble := true
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		trimmed := strings.TrimSpace(line)
		if inPreamble && (trimmed == "" ||
			strings.HasPrefix(trimmed, "Created At:") ||
			strings.HasPrefix(trimmed, "Completed At:") ||
			strings.HasPrefix(trimmed, "The tool's output was truncated due to being too long.") ||
			strings.HasPrefix(trimmed, "Here is a preview with the middle of the output truncated:")) {
			continue
		}
		inPreamble = false
		if strings.HasPrefix(trimmed, "Log:") && isAgyBrainMemoryLine(trimmed) {
			continue
		}
		kept = append(kept, line)
	}
	return strings.TrimSpace(strings.Join(kept, "\n"))
}

type handoffToolCandidate struct {
	summary  string
	priority bool
}

func selectTurnToolSummaries(parts []MessagePart, maxTools int) map[string]bool {
	if maxTools <= 0 {
		return nil
	}
	var all []handoffToolCandidate
	idxBySummary := make(map[string]int)
	for _, p := range parts {
		if p.Type != "tool" || p.State == nil {
			continue
		}
		summary := summarizeHandoffToolPart(p)
		if summary == "" {
			continue
		}
		prio := isMutatingToolName(p.Tool) || p.State.Status == "error" || strings.TrimSpace(p.State.Error) != ""
		if idx, exists := idxBySummary[summary]; exists {
			if prio {
				all[idx].priority = true
			}
			continue
		}
		idxBySummary[summary] = len(all)
		all = append(all, handoffToolCandidate{summary: summary, priority: prio})
	}
	allowed := make(map[string]bool, min(len(all), maxTools))
	if len(all) <= maxTools {
		for _, item := range all {
			allowed[item.summary] = true
		}
		return allowed
	}
	for i := len(all) - 1; i >= 0 && len(allowed) < maxTools; i-- {
		if all[i].priority {
			allowed[all[i].summary] = true
		}
	}
	for i := len(all) - 1; i >= 0 && len(allowed) < maxTools; i-- {
		allowed[all[i].summary] = true
	}
	return allowed
}
