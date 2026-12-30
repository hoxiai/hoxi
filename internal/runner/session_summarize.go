package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const summarizeTimeout = 3 * time.Minute

// handleSessionSummarize compacts an OpenCode or Native Go Agent conversation.
// External CLI runtimes compact their own context, so they report false.
func (s *Service) handleSessionSummarize(w http.ResponseWriter, r *http.Request, sessionID string) {
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	// Serialize with prompts and other turn mutations: compaction rewrites the
	// upstream context, so it must not overlap a running or starting turn.
	unlock := s.turnMu.lock(sessionID)
	defer unlock()
	var body struct {
		ProviderID string `json:"providerID"`
		ModelID    string `json:"modelID"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 16<<10)).Decode(&body); err != nil && err != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "invalid summarize request")
		return
	}

	rec, ok := s.store.Get(sessionID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}
	if rec.Subagent {
		writeJSONError(w, http.StatusConflict, errSubagentSessionReadOnly.Error())
		return
	}
	if rec.Runtime == string(RuntimeOpenCode) && !s.openCodeDaemonUp() {
		writeJSONError(w, http.StatusServiceUnavailable, "context compaction requires an active OpenCode daemon; daemonless OpenCode CLI manages its own context")
		return
	}
	isOpenCode := rec.Runtime == "opencode" && strings.TrimSpace(rec.ExternalID) != ""
	isNative := rec.Runtime == string(RuntimeNative)
	if !isOpenCode && !isNative {
		writeJSON(w, http.StatusOK, false)
		return
	}

	s.mu.Lock()
	busy := s.procs[sessionID] != nil
	s.mu.Unlock()
	if busy {
		writeJSONError(w, http.StatusConflict, "cannot compact while the session is running")
		return
	}

	providerID := strings.TrimSpace(body.ProviderID)
	modelID := strings.TrimSpace(body.ModelID)
	if providerID == "" {
		providerID = rec.ProviderID
	}
	if modelID == "" {
		modelID = rec.ModelID
	}

	if isNative {
		s.handleNativeSessionSummarize(w, r, rec, providerID, modelID)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), summarizeTimeout)
	defer cancel()
	providerID, modelID = s.resolveOpenCodeModel(ctx, rec.WorktreePath, providerID, modelID)
	if providerID == "" || modelID == "" {
		writeJSONError(w, http.StatusBadRequest, "providerID and modelID are required")
		return
	}

	payload := map[string]string{"providerID": providerID, "modelID": modelID}
	if err := s.openCodeJSON(ctx, http.MethodPost, "/session/"+rec.ExternalID+"/summarize", rec.WorktreePath, payload, nil); err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}

	var turns []MessageTurn
	if err := s.openCodeJSON(ctx, http.MethodGet, "/session/"+rec.ExternalID+"/message", rec.WorktreePath, nil, &turns); err != nil {
		writeJSONError(w, http.StatusBadGateway, err.Error())
		return
	}
	normalized := make([]MessageTurn, 0, len(turns))
	continuations := make(map[string]bool)
	for _, turn := range rec.Turns {
		continuations[turn.Info.ID] = turn.Info.ContinueTask
	}
	for _, turn := range turns {
		turn.Info.SessionID = rec.ID
		turn.Info.ContinueTask = turn.Info.ContinueTask || continuations[turn.Info.ID]
		parts := make([]MessagePart, 0, len(turn.Parts))
		for _, part := range turn.Parts {
			part.SessionID = rec.ID
			if !s.normalizeOpenCodePart(rec, &part, nil) {
				continue
			}
			parts = append(parts, part)
		}
		turn.Parts = parts
		normalized = append(normalized, turn)
	}

	seenMessages := make(map[string]bool, len(rec.Turns))
	seenParts := make(map[partKey]bool)
	for _, turn := range rec.Turns {
		seenMessages[turn.Info.ID] = true
		for _, part := range turn.Parts {
			seenParts[partKey{messageID: part.MessageID, partID: part.ID}] = true
		}
	}

	updated, ok, err := s.store.Update(sessionID, func(r *SessionRecord) {
		r.Turns = normalized
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}
	rec = updated

	for _, turn := range normalized {
		if !seenMessages[turn.Info.ID] {
			s.broadcast(rec.ID, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": turn.Info}})
		}
		for _, part := range turn.Parts {
			if seenParts[partKey{messageID: part.MessageID, partID: part.ID}] {
				continue
			}
			s.broadcast(rec.ID, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": part}})
		}
	}
	s.InvalidateAppSkillCursor(rec.ID)
	s.syncSessionMemoryFile(rec.ID)

	writeJSON(w, http.StatusOK, true)
}

func (s *Service) handleNativeSessionSummarize(
	w http.ResponseWriter,
	r *http.Request,
	rec SessionRecord,
	providerID, modelID string,
) {
	s.mu.Lock()
	eng := s.nativeEngine
	s.mu.Unlock()
	if eng == nil {
		writeJSONError(w, http.StatusServiceUnavailable, "native engine is not configured")
		return
	}
	if providerID == "" || modelID == "" {
		writeJSONError(w, http.StatusBadRequest, "providerID and modelID are required")
		return
	}
	transcript := formatTurnsForNativeSummary(rec.Turns)
	if strings.TrimSpace(transcript) == "" {
		writeJSON(w, http.StatusOK, false)
		return
	}

	ctx, cancel := context.WithTimeout(r.Context(), summarizeTimeout)
	defer cancel()
	var usage NativeTokenUsage
	var summary string
	var summaryErr error
	if metered, ok := eng.(interface {
		SummarizeWithUsage(context.Context, string, string, string, func(NativeTokenUsage)) (string, error)
	}); ok {
		summary, summaryErr = metered.SummarizeWithUsage(ctx, providerID, modelID, transcript, usage.Add)
	} else {
		summary, summaryErr = eng.Summarize(ctx, providerID, modelID, transcript)
	}
	if summaryErr != nil && usage == (NativeTokenUsage{}) {
		writeJSONError(w, http.StatusBadGateway, summaryErr.Error())
		return
	}

	nowMs := time.Now().UnixMilli()
	s.mu.Lock()
	s.seqSeed++
	seq := s.seqSeed
	s.mu.Unlock()

	trimmedSummary := strings.TrimSpace(summary)
	asstMsgID := fmt.Sprintf("msg_a_cmp_%d_%d", nowMs, seq)
	var parentUserID string
	for i := len(rec.Turns) - 1; i >= 0; i-- {
		if strings.EqualFold(strings.TrimSpace(rec.Turns[i].Info.Role), "user") {
			parentUserID = rec.Turns[i].Info.ID
			break
		}
	}
	compPart := MessagePart{
		ID:        "prt_cmp_" + asstMsgID,
		SessionID: rec.ID,
		MessageID: asstMsgID,
		Type:      "compaction",
		Text:      trimmedSummary,
		Metadata:  map[string]interface{}{"scope": "after_turn"},
		Time:      &PartTime{Start: nowMs, End: nowMs + 1},
	}
	summaryBody := "### Compacted Context Summary\n\n" + trimmedSummary
	asstPart := MessagePart{
		ID:        fmt.Sprintf("prt_a_cmp_%d_%d", nowMs, seq),
		SessionID: rec.ID,
		MessageID: asstMsgID,
		Type:      "text",
		Text:      summaryBody,
		Time:      &PartTime{Start: nowMs, End: nowMs + 1},
	}
	tokens := buildNativeMessageTokens(usage, NativeTokenUsage{}, usage)
	if summaryErr == nil {
		// The checkpoint occupies the new context; only provider receipts are billable.
		tokens.Context = max(1, len(summaryBody)/4)
		tokens.Total = tokens.Context
	}
	checkpointTurn := MessageTurn{
		Info: MessageInfo{
			ID:         asstMsgID,
			SessionID:  rec.ID,
			Role:       "assistant",
			ParentID:   parentUserID,
			Time:       MessageTime{Created: nowMs, Completed: nowMs + 1},
			Agent:      firstNonEmptyStr(rec.Mode, "build"),
			ProviderID: providerID,
			ModelID:    modelID,
			Finish:     "stop",
			Tokens:     tokens,
			Cost:       usage.CostUSD,
		},
		Parts: []MessagePart{compPart, asstPart},
	}

	if summaryErr != nil {
		// Persist paid segments even when the remaining request fails. An empty
		// accounting message has no checkpoint or model-visible history content.
		checkpointTurn.Info.Finish = "error"
		checkpointTurn.Parts = []MessagePart{}
	}
	_, ok, err := s.store.Update(rec.ID, func(sr *SessionRecord) {
		sr.Turns = append(sr.Turns, checkpointTurn)
	})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if !ok {
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}
	s.broadcast(rec.ID, SSEEvent{Type: "message.updated", Properties: map[string]interface{}{"info": checkpointTurn.Info}})
	for _, part := range checkpointTurn.Parts {
		s.broadcast(rec.ID, SSEEvent{Type: "message.part.updated", Properties: map[string]interface{}{"part": part}})
	}
	if summaryErr != nil {
		writeJSONError(w, http.StatusBadGateway, summaryErr.Error())
		return
	}
	s.InvalidateAppSkillCursor(rec.ID)
	s.syncSessionMemoryFile(rec.ID)
	writeJSON(w, http.StatusOK, true)
}

func formatTurnsForNativeSummary(turns []MessageTurn) string {
	var b strings.Builder
	startIdx := 0
	if compIdx, summary, scope, _, ok := findLatestCompactionCheckpoint(turns); ok {
		fmt.Fprintf(&b, "[PRIOR CHECKPOINT]\n%s\n\n", summary)
		switch scope {
		case "before_step":
			startIdx = compIdx
		case "after_turn":
			startIdx = compIdx + 1
		default:
			startIdx = compIdx
			if parentID := strings.TrimSpace(turns[compIdx].Info.ParentID); parentID != "" {
				for k := compIdx - 1; k >= 0; k-- {
					if turns[k].Info.ID == parentID {
						startIdx = k
						break
					}
				}
			} else if compIdx > 0 && strings.EqualFold(strings.TrimSpace(turns[compIdx-1].Info.Role), "user") {
				startIdx = compIdx - 1
			}
		}
	}
	slice := turns[startIdx:]
	supersededReads, lastGUIIdx := indexSummaryPrecompactParts(slice)
	for ti, t := range slice {
		role := strings.ToUpper(strings.TrimSpace(t.Info.Role))
		if role == "" {
			role = "MESSAGE"
		}
		for pi, p := range t.Parts {
			switch p.Type {
			case "text":
				if strings.TrimSpace(p.Text) != "" {
					fmt.Fprintf(&b, "[%s]\n%s\n\n", role, strings.TrimSpace(p.Text))
				}
			case "file":
				fmt.Fprintf(&b, "[%s ATTACHMENT: %s (%s)]\n\n", role, p.Filename, p.Mime)
			case "tool":
				if p.State == nil {
					continue
				}
				completed := strings.EqualFold(strings.TrimSpace(p.State.Status), "completed") && strings.TrimSpace(p.State.Error) == ""
				out := strings.TrimSpace(firstNonEmptyStr(p.State.Output, p.State.Error))
				if len(p.State.Input) > 0 {
					input := formatSummaryToolInput(p.Tool, p.State.Input, completed)
					fmt.Fprintf(&b, "[TOOL INPUT %s]\n%s\n", p.Tool, input)
				}
				if completed {
					out = formatSummaryToolOutput(p.Tool, p.State.Input, out, summaryPartPos{ti, pi}, supersededReads, lastGUIIdx)
				}
				fmt.Fprintf(&b, "[TOOL %s (%s)] %s\n%s\n\n", p.Tool, p.State.Status, p.State.Title, out)
			}
		}
	}
	// The engine chunks the complete transcript to the selected model's budget.
	return strings.TrimSpace(b.String())
}

type summaryPartPos struct{ turn, part int }

var (
	summaryVerificationCmdRe = regexp.MustCompile(`(?i)\b(go\s+(?:test|vet|build|mod\s+(?:tidy|download))|npm\s+(?:--prefix\s+\S+\s+)?(?:test|install|ci|i|run\s+(?:test|lint|build|check\S*))|pnpm\s+(?:test|install|i|lint|build|check\S*)|yarn\s+(?:test|install|lint|build)|flutter\s+(?:test|analyze|pub\s+get)|pytest|cargo\s+(?:test|check|clippy|fetch)|tsc\b|node\s+--test)\b`)
	summaryFailureOutputRe   = regexp.MustCompile(`(?m)(?:^|\s)(?:FAIL\b|--- FAIL:|FAIL\t|AssertionError|panic:|error TS\d+|error\[[A-Za-z0-9_-]+\]:|undefined:\s+\S|\bcannot\s+(?:use|find|load|assign|convert|call|resolve|import)\b|ERR!|fatal:|SyntaxError:|TypeError:|ReferenceError:|Traceback \(most recent call last\):|BUILD FAILED|build failed|compilation failed|compile error|Command failed|ELIFECYCLE|(?:exit status|exit code|exited with code)\s+[1-9]\d*)`)
)

func indexSummaryPrecompactParts(turns []MessageTurn) (map[summaryPartPos]string, map[string]summaryPartPos) {
	type readRec struct {
		pos    summaryPartPos
		path   string
		offset int
		limit  int
	}
	var reads []readRec
	superseded := make(map[summaryPartPos]string)
	lastGUI := make(map[string]summaryPartPos, 2)

	for ti, t := range turns {
		for pi, p := range t.Parts {
			if p.Type != "tool" || p.State == nil {
				continue
			}
			if !strings.EqualFold(strings.TrimSpace(p.State.Status), "completed") || strings.TrimSpace(p.State.Error) != "" {
				continue
			}
			pos := summaryPartPos{ti, pi}
			name := strings.ToLower(strings.TrimSpace(p.Tool))
			switch name {
			case "hoxi_computer", "hoxi_browser":
				lastGUI[name] = pos
			case "read":
				path := normalizeSummaryToolPath(p.State.Input)
				if path == "" {
					continue
				}
				off := intFromMap(p.State.Input, "offset")
				lim := intFromMap(p.State.Input, "limit")
				for _, prev := range reads {
					if prev.path != path {
						continue
					}
					if prev.offset == off && prev.limit == lim {
						superseded[prev.pos] = path
					}
				}
				reads = append(reads, readRec{pos: pos, path: path, offset: off, limit: lim})
			case "write", "edit", "multiedit", "apply_patch":
				for _, path := range summaryMutatedPaths(name, p.State.Input) {
					for _, prev := range reads {
						if prev.path == path {
							superseded[prev.pos] = path
						}
					}
				}
			}
		}
	}
	return superseded, lastGUI
}

func normalizeSummaryToolPath(input map[string]interface{}) string {
	for _, key := range []string{"filePath", "file_path", "path"} {
		if raw, ok := input[key].(string); ok {
			if cleaned := strings.TrimSpace(raw); cleaned != "" {
				return filepath.ToSlash(filepath.Clean(cleaned))
			}
		}
	}
	return ""
}

func summaryMutatedPaths(tool string, input map[string]interface{}) []string {
	if p := normalizeSummaryToolPath(input); p != "" {
		return []string{p}
	}
	if tool == "apply_patch" {
		raw, _ := input["patchText"].(string)
		if raw == "" {
			raw, _ = input["patch"].(string)
		}
		if raw == "" {
			raw, _ = input["diff"].(string)
		}
		var out []string
		for _, line := range strings.Split(raw, "\n") {
			for _, prefix := range []string{"*** Update File: ", "*** Add File: ", "*** Delete File: ", "*** Move to: "} {
				if strings.HasPrefix(line, prefix) {
					if cleaned := strings.TrimSpace(strings.TrimPrefix(line, prefix)); cleaned != "" {
						out = append(out, filepath.ToSlash(filepath.Clean(cleaned)))
					}
				}
			}
		}
		return out
	}
	return nil
}

func formatSummaryToolInput(tool string, input map[string]interface{}, completed bool) []byte {
	raw, _ := json.Marshal(input)
	if !completed || len(raw) <= 4096 {
		return raw
	}
	name := strings.ToLower(strings.TrimSpace(tool))
	if name != "write" && name != "apply_patch" && name != "edit" && name != "multiedit" {
		return raw
	}
	cloned := make(map[string]interface{}, len(input))
	changed := false
	for k, v := range input {
		switch name {
		case "write", "apply_patch":
			if s, ok := v.(string); ok && len(s) > 2048 && (k == "content" || k == "patch" || k == "patchText" || k == "diff") {
				cloned[k] = condenseSummaryHeadTail(s, 768, 768)
				changed = true
				continue
			}
		case "edit":
			if s, ok := v.(string); ok && len(s) > 2048 && isSummaryEditTextKey(k) {
				cloned[k] = condenseSummaryHeadTail(s, 768, 768)
				changed = true
				continue
			}
		case "multiedit":
			if k == "edits" {
				if nextEdits, ok := condenseSummaryEditList(v); ok {
					cloned[k] = nextEdits
					changed = true
					continue
				}
			}
		}
		cloned[k] = v
	}
	if !changed {
		return raw
	}
	condensed, err := json.Marshal(cloned)
	if err != nil {
		return raw
	}
	return condensed
}

func isSummaryEditTextKey(k string) bool {
	return k == "oldString" || k == "newString" || k == "old_string" || k == "new_string"
}

func condenseSummaryEditList(v interface{}) ([]interface{}, bool) {
	var items []map[string]interface{}
	switch typed := v.(type) {
	case []interface{}:
		items = make([]map[string]interface{}, len(typed))
		for i, raw := range typed {
			m, ok := raw.(map[string]interface{})
			if !ok {
				return nil, false
			}
			items[i] = m
		}
	case []map[string]interface{}:
		items = typed
	default:
		return nil, false
	}
	out := make([]interface{}, len(items))
	changed := false
	for i, item := range items {
		clonedItem := make(map[string]interface{}, len(item))
		for k, val := range item {
			if s, ok := val.(string); ok && len(s) > 2048 && isSummaryEditTextKey(k) {
				clonedItem[k] = condenseSummaryHeadTail(s, 768, 768)
				changed = true
				continue
			}
			clonedItem[k] = val
		}
		out[i] = clonedItem
	}
	if !changed {
		return nil, false
	}
	return out, true
}

func formatSummaryToolOutput(
	tool string,
	input map[string]interface{},
	out string,
	pos summaryPartPos,
	supersededReads map[summaryPartPos]string,
	lastGUI map[string]summaryPartPos,
) string {
	name := strings.ToLower(strings.TrimSpace(tool))
	switch name {
	case "read":
		if path, ok := supersededReads[pos]; ok && len(out) > 1024 {
			return fmt.Sprintf("[superseded read of %s, %d bytes]", path, len(out))
		}
	case "bash":
		if len(out) > 4096 {
			cmd, _ := input["command"].(string)
			if summaryVerificationCmdRe.MatchString(cmd) && !summaryFailureOutputRe.MatchString(out) {
				lines := strings.Split(out, "\n")
				if len(lines) > 40 {
					head := strings.Join(lines[:12], "\n")
					tail := strings.Join(lines[len(lines)-15:], "\n")
					return fmt.Sprintf("%s\n... [%d lines of passing check output condensed] ...\n%s", head, len(lines)-27, tail)
				}
			}
		}
	case "hoxi_computer", "hoxi_browser":
		if last, ok := lastGUI[name]; ok && last != pos && len(out) > 4096 {
			if compact, ok := summarizeStaleGUIObservation(name, out); ok {
				return compact
			}
		}
	}
	return out
}

func summarizeStaleGUIObservation(tool, body string) (string, bool) {
	trimmed := strings.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return "", false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(trimmed), &obj); err != nil || obj == nil {
		return "", false
	}
	var parts []string
	if tool == "hoxi_computer" {
		if appObj, ok := obj["app"].(map[string]any); ok {
			if name, _ := appObj["name"].(string); strings.TrimSpace(name) != "" {
				parts = append(parts, "app="+strings.TrimSpace(name))
			}
		}
		if winID, _ := obj["windowID"].(string); winID != "" {
			parts = append(parts, "window="+winID)
		}
		if elems, ok := obj["elements"].([]any); ok {
			parts = append(parts, fmt.Sprintf("elements=%d", len(elems)))
		}
		if len(parts) == 0 {
			return "", false
		}
		return fmt.Sprintf("[earlier hoxi_computer observation condensed: %d bytes; %s]", len(body), strings.Join(parts, " ")), true
	}
	if u, _ := obj["url"].(string); strings.TrimSpace(u) != "" {
		parts = append(parts, "url="+strings.TrimSpace(u))
	}
	if title, _ := obj["title"].(string); strings.TrimSpace(title) != "" {
		parts = append(parts, "title="+strings.TrimSpace(title))
	}
	if snap, ok := obj["snapshot"].(map[string]any); ok {
		if ctrls, ok := snap["controls"].([]any); ok {
			parts = append(parts, fmt.Sprintf("controls=%d", len(ctrls)))
		}
	}
	if len(parts) == 0 {
		return "", false
	}
	return fmt.Sprintf("[earlier hoxi_browser snapshot condensed: %d bytes; %s]", len(body), strings.Join(parts, " ")), true
}

func condenseSummaryHeadTail(s string, headMax, tailMax int) string {
	if len(s) <= headMax+tailMax+64 {
		return s
	}
	hEnd := headMax
	for hEnd > 0 && !utf8.RuneStart(s[hEnd]) {
		hEnd--
	}
	tStart := len(s) - tailMax
	for tStart < len(s) && !utf8.RuneStart(s[tStart]) {
		tStart++
	}
	omitted := tStart - hEnd
	if omitted <= 0 {
		return s
	}
	return fmt.Sprintf("%s\n... [%d bytes condensed; head and tail preserved] ...\n%s", s[:hEnd], omitted, s[tStart:])
}
