package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/hoxiai/hoxi/internal/llm"
)

const (
	defaultSideChatMaxBytes      = 48 * 1024
	maxSideChatMaxBytes          = 96 * 1024
	minSideChatMaxBytes          = 4 * 1024
	defaultSideChatMaxTokens     = 2048
	defaultSideChatTimeout       = 90 * time.Second
	maxSideChatHistoryEntries    = 12
	maxSideChatHistoryTotalBytes = 16 * 1024
	maxSideChatQuestionBytes     = 16 * 1024
	maxSideChatQuoteBytes        = 8 * 1024
)

// SideChatHistoryItem represents one prior Q&A pair inside the read-only side
// chat thread.
type SideChatHistoryItem struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// SideChatRequest is the JSON payload for POST /api/hoxi/sessions/{id}/side-chat.
type SideChatRequest struct {
	Question   string                `json:"question"`
	Quote      string                `json:"quote,omitempty"`
	History    []SideChatHistoryItem `json:"history,omitempty"`
	ProviderID string                `json:"providerID,omitempty"`
	ModelID    string                `json:"modelID,omitempty"`
	Runtime    string                `json:"runtime,omitempty"`
	MaxBytes   int                   `json:"maxBytes,omitempty"`
}

// SideChatSnapshotMeta reports how much of the main session transcript was
// captured into the read-only side-chat context snapshot.
type SideChatSnapshotMeta struct {
	Tier          int `json:"tier"`
	TurnsIncluded int `json:"turnsIncluded"`
	TotalTurns    int `json:"totalTurns"`
	Bytes         int `json:"bytes"`
}

// SideChatResponse is returned by POST /api/hoxi/sessions/{id}/side-chat.
type SideChatResponse struct {
	Answer     string               `json:"answer"`
	ProviderID string               `json:"providerID"`
	ModelID    string               `json:"modelID"`
	DurationMs int64                `json:"durationMs"`
	Snapshot   SideChatSnapshotMeta `json:"snapshot"`
}

type sideChatDetailTier struct {
	tier       int
	inputCap   int
	outputHead int
	outputTail int
	msgCap     int
}

var sideChatDetailTiers = []sideChatDetailTier{
	{tier: 1, inputCap: 2000, outputHead: 1400, outputTail: 1400, msgCap: 24000},
	{tier: 2, inputCap: 600, outputHead: 500, outputTail: 400, msgCap: 12000},
	{tier: 3, inputCap: 200, outputHead: 220, outputTail: 0, msgCap: 6000},
	{tier: 4, inputCap: 0, outputHead: 0, outputTail: 0, msgCap: 4000},
}

// SetLLM injects the provider-backed lightweight LLM client used for read-only
// side-chat answers without importing internal/provider.
func (s *Service) SetLLM(c llm.Client) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.llmClient = c
	s.mu.Unlock()
}

func (s *Service) getLLMClient() llm.Client {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.llmClient
}

// BuildSideChatSnapshot renders a read-only, secret-redacted snapshot of rec's
// turns within maxBytes using 4 descending detail tiers. The latest turn is
// always rendered at tier 1 so the user can ask about active work in full
// detail while older tool outputs fold cleanly.
func BuildSideChatSnapshot(rec SessionRecord, maxBytes int) (string, SideChatSnapshotMeta) {
	if maxBytes <= 0 {
		maxBytes = defaultSideChatMaxBytes
	}
	if maxBytes < minSideChatMaxBytes {
		maxBytes = minSideChatMaxBytes
	}
	if maxBytes > maxSideChatMaxBytes {
		maxBytes = maxSideChatMaxBytes
	}

	grouped := groupLogicalHistoryTurns(rec.Turns)
	total := len(grouped)
	if total == 0 {
		return "(The main session has no messages yet.)", SideChatSnapshotMeta{
			Tier:          1,
			TurnsIncluded: 0,
			TotalTurns:    0,
			Bytes:         0,
		}
	}

	latestTier := sideChatDetailTiers[0]
	for _, tier := range sideChatDetailTiers {
		blocks := make([]string, total)
		sum := 0
		for i, item := range grouped {
			t := tier
			if i == total-1 {
				t = latestTier
			}
			blocks[i] = renderSideChatTurn(item, t)
			sum += len(blocks[i]) + 2
		}
		if sum <= maxBytes {
			joined := strings.Join(blocks, "\n\n")
			return joined, SideChatSnapshotMeta{
				Tier:          tier.tier,
				TurnsIncluded: total,
				TotalTurns:    total,
				Bytes:         len(joined),
			}
		}
	}

	// Even tier 4 exceeded maxBytes: keep Turn 1's initial request plus as many
	// newest turns as fit (keeping the latest turn rich within 35% of budget).
	thinnest := sideChatDetailTiers[len(sideChatDetailTiers)-1]
	firstReq := ""
	if total > 1 {
		u := redactMemorySecrets(strings.TrimSpace(strings.Join(grouped[0].userParts, "\n\n")))
		if u != "" {
			firstReq = fmt.Sprintf("[Turn 1 — Initial User Request]\n%s", cutUTF8Head(u, min(2048, maxBytes/6)))
		}
	}
	latestCap := max(2048, maxBytes*35/100)
	latestBlock := renderSideChatTurn(grouped[total-1], latestTier)
	if len(latestBlock) > latestCap {
		latestBlock = condenseMiddleUTF8(latestBlock, latestCap, 0.35)
	}

	used := len(latestBlock) + 2
	if firstReq != "" {
		used += len(firstReq) + 64
	}
	picked := []string{latestBlock}
	included := 1
	for i := total - 2; i >= 0; i-- {
		if i == 0 && firstReq != "" {
			break
		}
		blk := renderSideChatTurn(grouped[i], thinnest)
		if used+len(blk)+2 > maxBytes {
			break
		}
		picked = append(picked, blk)
		used += len(blk) + 2
		included++
	}

	// Reverse picked to chronological order.
	for l, r := 0, len(picked)-1; l < r; l, r = l+1, r-1 {
		picked[l], picked[r] = picked[r], picked[l]
	}

	var parts []string
	if firstReq != "" {
		parts = append(parts, firstReq)
		omitted := total - included - 1
		if omitted > 0 {
			parts = append(parts, fmt.Sprintf("[... %d earlier turn(s) omitted to fit read-only snapshot budget ...]", omitted))
		}
		included++
	}
	parts = append(parts, picked...)
	joined := strings.Join(parts, "\n\n")
	return joined, SideChatSnapshotMeta{
		Tier:          thinnest.tier,
		TurnsIncluded: included,
		TotalTurns:    total,
		Bytes:         len(joined),
	}
}

func renderSideChatTurn(item logicalHistoryTurn, tier sideChatDetailTier) string {
	var b strings.Builder
	fmt.Fprintf(&b, "### Turn %d", item.number)
	if u := redactMemorySecrets(strings.TrimSpace(strings.Join(item.userParts, "\n\n"))); u != "" {
		if len(u) > tier.msgCap {
			u = cutUTF8Head(u, tier.msgCap) + "..."
		}
		b.WriteString("\nUser:\n")
		b.WriteString(u)
	}
	for _, tc := range item.tools {
		title := tc.Title
		if title == "" {
			title = tc.Tool
		}
		fmt.Fprintf(&b, "\n[Tool: %s (%s)] %s", tc.Tool, tc.Status, title)
		if tier.inputCap > 0 && tc.Input != "" {
			in := tc.Input
			if len(in) > tier.inputCap {
				in = cutUTF8Head(in, tier.inputCap) + "..."
			}
			b.WriteString("\n  input: ")
			b.WriteString(in)
		}
		if tier.outputHead > 0 && tc.Output != "" {
			out := tc.Output
			capTotal := tier.outputHead + tier.outputTail
			if tier.outputTail > 0 && len(out) > capTotal {
				out = cutUTF8Head(out, tier.outputHead) + "\n" + sessionHistoryOmittedMarker + "\n" + cutUTF8Tail(out, tier.outputTail)
			} else if len(out) > tier.outputHead {
				out = cutUTF8Head(out, tier.outputHead) + "..."
			}
			b.WriteString("\n  output:\n")
			b.WriteString(out)
		}
	}
	if reply := redactMemorySecrets(strings.TrimSpace(strings.Join(item.replyText, "\n\n"))); reply != "" {
		if len(reply) > tier.msgCap {
			reply = condenseAssistantReplyExcerpt(reply, tier.msgCap)
		}
		b.WriteString("\nAssistant:\n")
		b.WriteString(reply)
	}
	return b.String()
}

func buildSideChatPrompt(snapshot string, busy bool, req SideChatRequest) string {
	var b strings.Builder
	b.WriteString("You are answering an independent, strictly read-only side question beside a Hoxi coding session.\n")
	b.WriteString("Rules:\n")
	b.WriteString("- The transcript below is read-only reference context from the main session. Do NOT continue, resume, or complete any unfinished task, plan, or pending approval from the main session.\n")
	if busy {
		b.WriteString("- The main session is currently running in parallel. Any in-progress or interrupted step shown in the latest turn is still being handled by the main agent; do not advise re-running it here.\n")
	}
	b.WriteString("- Do NOT call any tools, read files, inspect the workspace, modify files or git state, or run commands. Answer directly, concisely, and accurately in plain text from the transcript below and your technical knowledge. If answering requires inspecting files, editing code, or running a command, say so briefly and suggest asking in the main thread.\n")
	b.WriteString("- Reply in the same language as the user's side question.\n\n")
	b.WriteString("<main_session_snapshot>\n")
	b.WriteString(snapshot)
	b.WriteString("\n</main_session_snapshot>\n")

	if len(req.History) > 0 {
		var kept []SideChatHistoryItem
		used := 0
		for i := len(req.History) - 1; i >= 0 && len(kept) < maxSideChatHistoryEntries; i-- {
			q := strings.TrimSpace(req.History[i].Question)
			a := strings.TrimSpace(req.History[i].Answer)
			if q == "" || a == "" {
				continue
			}
			size := len(q) + len(a)
			if used+size > maxSideChatHistoryTotalBytes && len(kept) > 0 {
				break
			}
			used += size
			kept = append(kept, SideChatHistoryItem{Question: q, Answer: a})
		}
		if len(kept) > 0 {
			b.WriteString("\n<earlier_side_chat>\n")
			for i := len(kept) - 1; i >= 0; i-- {
				fmt.Fprintf(&b, "Q: %s\nA: %s\n\n", kept[i].Question, kept[i].Answer)
			}
			b.WriteString("</earlier_side_chat>\n")
		}
	}

	b.WriteString("\nRemember: answer ONLY the side question below without resuming the main thread.\n")
	if quote := strings.TrimSpace(req.Quote); quote != "" {
		if len(quote) > maxSideChatQuoteBytes {
			quote = cutUTF8Head(quote, maxSideChatQuoteBytes) + "..."
		}
		b.WriteString("\n<quoted_excerpt>\n")
		b.WriteString(quote)
		b.WriteString("\n</quoted_excerpt>\n")
	}
	question := strings.TrimSpace(req.Question)
	if len(question) > maxSideChatQuestionBytes {
		question = cutUTF8Head(question, maxSideChatQuestionBytes) + "..."
	}
	b.WriteString("\nSide question:\n")
	if question != "" {
		b.WriteString(question)
	} else {
		b.WriteString("Explain the quoted excerpt above concisely in the context of this session.")
	}
	return b.String()
}

func (s *Service) handleSessionSideChat(w http.ResponseWriter, r *http.Request, sessionID string) {
	if isRemoteApprovalSource(requestApprovalSource(r)) {
		writeJSONError(w, http.StatusForbidden, "side chat is desktop-only")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var req SideChatRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&req); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid side-chat request payload")
		return
	}
	if strings.TrimSpace(req.Question) == "" && strings.TrimSpace(req.Quote) == "" {
		writeJSONError(w, http.StatusBadRequest, "question or quote is required")
		return
	}

	// Read-only lookup without taking s.turnMu so side chat never blocks a busy turn.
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

	explicitModel := strings.TrimSpace(req.ProviderID) != "" || strings.TrimSpace(req.ModelID) != ""
	explicitRuntime := strings.TrimSpace(req.Runtime) != ""
	provID := strings.TrimSpace(req.ProviderID)
	modID := strings.TrimSpace(req.ModelID)
	reqRuntime := strings.TrimSpace(req.Runtime)
	if !explicitModel {
		provID = strings.TrimSpace(rec.ProviderID)
		modID = strings.TrimSpace(rec.ModelID)
		if reqRuntime == "" {
			reqRuntime = strings.TrimSpace(rec.Runtime)
		}
		if provID == "" && isDedicatedLocalCLIRuntime(reqRuntime) {
			provID = reqRuntime
		}
	}
	if provID == "" && modID == "" && !isDedicatedLocalCLIRuntime(reqRuntime) {
		writeJSONError(w, http.StatusServiceUnavailable, "select a model in Hoxi before using side chat")
		return
	}

	cliRuntime := ""
	if isDedicatedLocalCLIRuntime(reqRuntime) {
		cliRuntime = reqRuntime
	} else if reqRuntime == string(RuntimeOpenCode) && (provID == "" || provID == string(RuntimeOpenCode)) {
		if explicitRuntime || ((s.openCode == nil || !s.openCode.Available()) && strings.Contains(modID, "/")) {
			cliRuntime = string(RuntimeOpenCode)
		}
	}

	client := s.getLLMClient()
	var target llm.Target
	if cliRuntime == "" {
		if client != nil {
			target = client.Resolve(provID, modID, "", "")
		}
		// Never silently fall back to an unselected provider (AGENTS.md §2.2 rule 6).
		if !target.Ready() {
			if isDedicatedLocalCLIRuntime(provID) {
				cliRuntime = provID
			} else if client == nil {
				writeJSONError(w, http.StatusServiceUnavailable, "no LLM client configured for side chat")
				return
			} else {
				writeJSONError(w, http.StatusServiceUnavailable, "selected model is unavailable for side chat; select an available HTTP or local CLI model first")
				return
			}
		}
	}

	snapshot, meta := BuildSideChatSnapshot(rec, req.MaxBytes)
	busy := s.isSessionBusy(sessionID)
	prompt := buildSideChatPrompt(snapshot, busy, req)

	ctx, cancel := context.WithTimeout(r.Context(), defaultSideChatTimeout)
	defer cancel()
	started := time.Now()
	var (
		answer        string
		respProvider  string
		respModel     string
		completionErr error
	)
	if cliRuntime != "" {
		answer, respProvider, respModel, completionErr = s.completeSideChatViaCLI(ctx, rec, cliRuntime, provID, modID, prompt)
	} else {
		answer, completionErr = client.Complete(ctx, target, llm.Request{
			Prompt:          prompt,
			MaxTokens:       defaultSideChatMaxTokens,
			Temperature:     0.2,
			Timeout:         defaultSideChatTimeout,
			Purpose:         llm.PurposeInteractive,
			ReasoningEffort: "low",
		})
		respProvider = target.ProviderID
		respModel = target.ModelID
	}
	if completionErr != nil {
		status := http.StatusBadGateway
		if errors.Is(completionErr, llm.ErrUnavailable) {
			status = http.StatusServiceUnavailable
		} else if errors.Is(completionErr, context.Canceled) {
			status = 499
		} else if errors.Is(completionErr, context.DeadlineExceeded) {
			status = http.StatusGatewayTimeout
		}
		writeJSONError(w, status, completionErr.Error())
		return
	}

	writeJSON(w, http.StatusOK, SideChatResponse{
		Answer:     strings.TrimSpace(answer),
		ProviderID: respProvider,
		ModelID:    respModel,
		DurationMs: time.Since(started).Milliseconds(),
		Snapshot:   meta,
	})
}
