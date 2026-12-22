package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/runner"
)

const (
	ansiReset  = "\033[0m"
	ansiBold   = "\033[1m"
	ansiDim    = "\033[2m"
	ansiItalic = "\033[3m"
	ansiCyan   = "\033[36m"
	ansiGreen  = "\033[32m"
	ansiYellow = "\033[33m"
	ansiRed    = "\033[31m"
)

// TurnRenderer formats unified Hoxi SSE events into a clean terminal stream.
type TurnRenderer struct {
	mu           sync.Mutex
	out          io.Writer
	errOut       io.Writer
	in           io.Reader
	inFile       *os.File
	inReader     *bufio.Reader
	client       *Client
	directory    string
	msgRoles     map[string]string
	partTypes    map[string]string
	printedBytes map[string]int
	toolStates   map[string]string
	inReasoning  bool
	lineOpen     bool
}

func NewTurnRenderer(in io.Reader, out, errOut io.Writer, client *Client, directory string) *TurnRenderer {
	if out == nil {
		out = io.Discard
	}
	if errOut == nil {
		errOut = out
	}
	var inFile *os.File
	var inReader *bufio.Reader
	if in != nil {
		if f, ok := in.(*os.File); ok {
			inFile = f
		} else if uf, ok := in.(interface{ underlyingFile() *os.File }); ok {
			inFile = uf.underlyingFile()
		}
		if br, ok := in.(*bufio.Reader); ok {
			inReader = br
		} else if fbr, ok := in.(*fileBufReader); ok {
			inReader = fbr.Reader
		} else {
			inReader = bufio.NewReader(in)
		}
	}
	return &TurnRenderer{
		out:          out,
		errOut:       errOut,
		in:           in,
		inFile:       inFile,
		inReader:     inReader,
		client:       client,
		directory:    directory,
		msgRoles:     make(map[string]string),
		partTypes:    make(map[string]string),
		printedBytes: make(map[string]int),
		toolStates:   make(map[string]string),
	}
}

// readLineContext reads one line from inReader while honoring ctx cancellation
// without blocking indefinitely when the user presses Ctrl+C during a prompt.
func (r *TurnRenderer) readLineContext(ctx context.Context) (string, error) {
	if r.inReader == nil {
		return "", io.EOF
	}
	if ctx != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	if r.inReader.Buffered() > 0 {
		return r.inReader.ReadString('\n')
	}
	if r.inFile != nil {
		ok, err := waitFileReadable(ctx, r.inFile, 0)
		if err != nil {
			return "", err
		}
		if !ok {
			if ctx != nil && ctx.Err() != nil {
				return "", ctx.Err()
			}
			return "", io.EOF
		}
		return r.inReader.ReadString('\n')
	}
	if ctx == nil || ctx.Done() == nil {
		return r.inReader.ReadString('\n')
	}
	type readResult struct {
		line string
		err  error
	}
	ch := make(chan readResult, 1)
	go func() {
		line, err := r.inReader.ReadString('\n')
		ch <- readResult{line: line, err: err}
	}()
	select {
	case res := <-ch:
		return res.line, res.err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

func (r *TurnRenderer) HandleEvent(ctx context.Context, evt runner.SSEEvent) {
	r.mu.Lock()
	defer r.mu.Unlock()

	switch evt.Type {
	case "message.updated":
		raw, _ := json.Marshal(evt.Properties["info"])
		var info runner.MessageInfo
		if json.Unmarshal(raw, &info) == nil && info.ID != "" {
			r.msgRoles[info.ID] = info.Role
		}

	case "message.part.updated":
		raw, _ := json.Marshal(evt.Properties["part"])
		var part runner.MessagePart
		if json.Unmarshal(raw, &part) != nil || part.ID == "" {
			return
		}
		if r.isUserMessage(part.MessageID, part.ID) {
			return
		}
		r.partTypes[part.ID] = part.Type
		switch part.Type {
		case "reasoning":
			r.writeIncrementalText(part.ID, part.Text, true)
		case "text":
			r.writeIncrementalText(part.ID, part.Text, false)
		case "tool":
			r.renderToolPart(part)
		}

	case "message.part.delta":
		msgID, _ := evt.Properties["messageID"].(string)
		partID, _ := evt.Properties["partID"].(string)
		delta, _ := evt.Properties["delta"].(string)
		field, _ := evt.Properties["field"].(string)
		if partID == "" || delta == "" || r.isUserMessage(msgID, partID) {
			return
		}
		if field != "" && field != "text" {
			return
		}
		pType := r.partTypes[partID]
		isReasoning := pType == "reasoning" || strings.Contains(partID, "_r_")
		r.appendDelta(partID, delta, isReasoning)

	case "permission.asked":
		r.closeOpenLine()
		r.promptPermission(ctx, evt.Properties)

	case "question.asked", "question.v2.asked":
		r.closeOpenLine()
		r.promptQuestion(ctx, evt.Properties)
	}
}

func (r *TurnRenderer) Finish() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.closeOpenLine()
}

func (r *TurnRenderer) isUserMessage(msgID, partID string) bool {
	if r.msgRoles[msgID] == "user" {
		return true
	}
	return strings.HasPrefix(msgID, "msg_u_") || strings.HasPrefix(partID, "prt_u_")
}

func (r *TurnRenderer) appendDelta(partID, delta string, isReasoning bool) {
	if isReasoning && !r.inReasoning {
		r.closeOpenLine()
		fmt.Fprintf(r.out, "%s%s💭 ", ansiDim, ansiItalic)
		r.inReasoning = true
	} else if !isReasoning && r.inReasoning {
		fmt.Fprintf(r.out, "%s\n\n", ansiReset)
		r.inReasoning = false
		r.lineOpen = false
	}
	fmt.Fprint(r.out, delta)
	r.printedBytes[partID] += len(delta)
	r.lineOpen = !strings.HasSuffix(delta, "\n")
}

func (r *TurnRenderer) writeIncrementalText(partID, fullText string, isReasoning bool) {
	already := r.printedBytes[partID]
	if len(fullText) <= already {
		return
	}
	suffix := fullText[already:]
	r.appendDelta(partID, suffix, isReasoning)
	r.printedBytes[partID] = len(fullText)
}

func (r *TurnRenderer) renderToolPart(part runner.MessagePart) {
	if part.State == nil {
		return
	}
	status := part.State.Status
	prev := r.toolStates[part.ID]
	if status == prev || status == "pending" {
		return
	}
	r.toolStates[part.ID] = status
	r.closeOpenLine()

	toolName := firstNonEmpty(part.Tool, "tool")
	summary := strings.TrimSpace(part.State.Title)
	if summary == "" && part.State.Input != nil {
		for _, k := range []string{"command", "CommandLine", "filePath", "path", "AbsolutePath", "pattern", "query"} {
			if v, ok := part.State.Input[k].(string); ok && strings.TrimSpace(v) != "" {
				summary = strings.TrimSpace(v)
				break
			}
		}
	}
	if len(summary) > 76 {
		summary = summary[:73] + "..."
	}

	switch status {
	case "running":
		if summary != "" {
			fmt.Fprintf(r.out, "%s  ⟳ %s%s %s%s%s\n", ansiCyan, toolName, ansiReset, ansiDim, summary, ansiReset)
		} else {
			fmt.Fprintf(r.out, "%s  ⟳ %s%s\n", ansiCyan, toolName, ansiReset)
		}
	case "completed":
		dur := ""
		if part.State.Time != nil && part.State.Time.Start > 0 && part.State.Time.End >= part.State.Time.Start {
			dur = fmt.Sprintf(" (%dms)", part.State.Time.End-part.State.Time.Start)
		}
		if summary != "" {
			fmt.Fprintf(r.out, "%s  ✓ %s%s %s%s%s%s\n", ansiGreen, toolName, ansiReset, ansiDim, summary, dur, ansiReset)
		} else {
			fmt.Fprintf(r.out, "%s  ✓ %s%s%s\n", ansiGreen, toolName, dur, ansiReset)
		}
	case "error":
		errMsg := firstNonEmpty(part.State.Error, "failed")
		fmt.Fprintf(r.out, "%s  ✗ %s: %s%s\n", ansiRed, toolName, errMsg, ansiReset)
	}
}

func (r *TurnRenderer) promptPermission(ctx context.Context, props map[string]interface{}) {
	reqID, _ := props["id"].(string)
	if reqID == "" || r.client == nil {
		return
	}
	perm, _ := props["permission"].(string)
	cmdText := ""
	if meta, ok := props["metadata"].(map[string]interface{}); ok {
		if c, ok := meta["command"].(string); ok {
			cmdText = c
		}
	}
	if cmdText == "" {
		if patterns, ok := props["patterns"].([]interface{}); ok && len(patterns) > 0 {
			cmdText, _ = patterns[0].(string)
		}
	}
	fmt.Fprintf(r.out, "\n%s%s⚠️  Approval Required [%s]%s\n", ansiYellow, ansiBold, firstNonEmpty(perm, "tool"), ansiReset)
	if cmdText != "" {
		fmt.Fprintf(r.out, "   Command: %s%s%s\n", ansiBold, cmdText, ansiReset)
	}
	fmt.Fprintf(r.out, "   Allow? %s[y]es once / [a]lways / [N]o (or approve in Hoxi Desktop/Mobile): %s", ansiDim, ansiReset)

	if r.inReader == nil {
		return
	}
	line, err := r.readLineContext(ctx)
	if ctx.Err() != nil {
		rejCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = r.client.ReplyPermission(rejCtx, reqID, r.directory, "reject")
		return
	}
	choice := strings.ToLower(strings.TrimSpace(line))
	if err != nil && choice == "" {
		_ = r.client.ReplyPermission(ctx, reqID, r.directory, "reject")
		return
	}
	reply := "reject"
	switch choice {
	case "y", "yes":
		reply = "once"
	case "a", "always":
		reply = "always"
	}
	_ = r.client.ReplyPermission(ctx, reqID, r.directory, reply)
}

type cliQuestionOption struct {
	Label       string
	Description string
}

type cliQuestionItem struct {
	Header      string
	Question    string
	Multiple    bool
	AllowCustom bool
	Options     []cliQuestionOption
}

type cliPlanPreview struct {
	Title   string
	Summary string
	Steps   []string
	Files   []string
	Risks   []string
}

func (r *TurnRenderer) promptQuestion(ctx context.Context, props map[string]interface{}) {
	reqID := stringProp(props["id"])
	if reqID == "" || r.client == nil {
		return
	}
	dir := firstNonEmpty(r.directory, stringProp(props["directory"]))
	plan := parseCLIPlanPreview(props["plan"])
	isPlanConsent := plan != nil || strings.EqualFold(stringProp(props["kind"]), "plan_consent")
	questions := parseCLIQuestionItems(props["questions"])

	if isPlanConsent {
		fmt.Fprintf(r.out, "\n%s%s📋 Plan Approval Required%s\n", ansiYellow, ansiBold, ansiReset)
		if plan != nil {
			renderCLIPlanPreview(r.out, plan)
		}
	} else {
		fmt.Fprintf(r.out, "\n%s%s❓ Question%s\n", ansiCyan, ansiBold, ansiReset)
	}

	if len(questions) == 0 {
		fmt.Fprintf(r.errOut, "   Question request %s contained no prompts; declining.\n", reqID)
		if err := r.client.RejectQuestion(ctx, reqID, dir); err != nil {
			fmt.Fprintf(r.errOut, "   Failed to decline question: %v\n", err)
		}
		return
	}

	if r.inReader == nil {
		for qi, q := range questions {
			renderCLIQuestionItem(r.out, qi, len(questions), q, isPlanConsent && plan != nil)
		}
		fmt.Fprintf(r.errOut, "   Non-interactive stdin; declining %s (use interactive CLI or Hoxi Desktop/Mobile to answer).\n", questionNoun(isPlanConsent))
		if err := r.client.RejectQuestion(ctx, reqID, dir); err != nil {
			fmt.Fprintf(r.errOut, "   Failed to decline %s: %v\n", questionNoun(isPlanConsent), err)
		}
		return
	}

	answers := make([][]string, 0, len(questions))
	for qi, q := range questions {
		renderCLIQuestionItem(r.out, qi, len(questions), q, isPlanConsent && plan != nil)

		var picked []string
		for {
			writeCLIQuestionPrompt(r.out, q, isPlanConsent)
			line, readErr := r.readLineContext(ctx)
			if ctx.Err() != nil {
				rejCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				_ = r.client.RejectQuestion(rejCtx, reqID, dir)
				return
			}
			trimmed := strings.TrimSpace(line)
			if readErr != nil && trimmed == "" {
				fmt.Fprintf(r.out, "\n")
				fmt.Fprintf(r.errOut, "   No interactive input (EOF); declining %s.\n", questionNoun(isPlanConsent))
				if err := r.client.RejectQuestion(ctx, reqID, dir); err != nil {
					fmt.Fprintf(r.errOut, "   Failed to decline %s: %v\n", questionNoun(isPlanConsent), err)
				}
				return
			}
			if isQuestionDeclineInput(trimmed, q, isPlanConsent) {
				fmt.Fprintf(r.out, "   %sDeclined %s.%s\n", ansiDim, questionNoun(isPlanConsent), ansiReset)
				if err := r.client.RejectQuestion(ctx, reqID, dir); err != nil {
					fmt.Fprintf(r.errOut, "   Failed to decline %s: %v\n", questionNoun(isPlanConsent), err)
				}
				return
			}
			ans, ok := parseCLIQuestionAnswer(trimmed, q, isPlanConsent)
			if ok {
				picked = ans
				break
			}
			fmt.Fprintf(r.errOut, "   Invalid selection %q. Choose 1-%d or press Enter to decline.\n", trimmed, len(q.Options))
			if readErr != nil {
				fmt.Fprintf(r.errOut, "   No interactive input remaining; declining %s.\n", questionNoun(isPlanConsent))
				if err := r.client.RejectQuestion(ctx, reqID, dir); err != nil {
					fmt.Fprintf(r.errOut, "   Failed to decline %s: %v\n", questionNoun(isPlanConsent), err)
				}
				return
			}
		}
		answers = append(answers, picked)
	}

	if err := r.client.ReplyQuestion(ctx, reqID, dir, answers); err != nil {
		fmt.Fprintf(r.errOut, "   Failed to submit answer: %v\n", err)
		return
	}
	if isPlanConsent {
		fmt.Fprintf(r.out, "   %s✓ Submitted plan decision.%s\n", ansiGreen, ansiReset)
	} else {
		fmt.Fprintf(r.out, "   %s✓ Submitted answer.%s\n", ansiGreen, ansiReset)
	}
}

func questionNoun(isPlanConsent bool) string {
	if isPlanConsent {
		return "plan approval"
	}
	return "question"
}

func renderCLIPlanPreview(w io.Writer, plan *cliPlanPreview) {
	if plan.Title != "" {
		fmt.Fprintf(w, "   %s%s%s\n", ansiBold, plan.Title, ansiReset)
	}
	if plan.Summary != "" {
		fmt.Fprintf(w, "   %s%s%s\n", ansiDim, plan.Summary, ansiReset)
	}
	if len(plan.Steps) > 0 {
		fmt.Fprintf(w, "   Steps:\n")
		for i, step := range plan.Steps {
			fmt.Fprintf(w, "     %d. %s\n", i+1, step)
		}
	}
	if len(plan.Files) > 0 {
		fmt.Fprintf(w, "   Files: %s%s%s\n", ansiDim, strings.Join(plan.Files, ", "), ansiReset)
	}
	if len(plan.Risks) > 0 {
		fmt.Fprintf(w, "   Risks:\n")
		for _, risk := range plan.Risks {
			fmt.Fprintf(w, "     - %s\n", risk)
		}
	}
}

func renderCLIQuestionItem(w io.Writer, idx, total int, q cliQuestionItem, hasPlanPreview bool) {
	prefix := ""
	if total > 1 {
		prefix = fmt.Sprintf("[%d/%d] ", idx+1, total)
	}
	if q.Header != "" && (!hasPlanPreview || !strings.EqualFold(q.Header, "Plan Consent")) {
		fmt.Fprintf(w, "   %s%s%s%s\n", prefix, ansiBold, q.Header, ansiReset)
		prefix = ""
	}
	if q.Question != "" && !hasPlanPreview {
		fmt.Fprintf(w, "   %s%s\n", prefix, q.Question)
	}
	for oi, opt := range q.Options {
		if opt.Description != "" {
			fmt.Fprintf(w, "     %s%d.%s %s %s— %s%s\n", ansiCyan, oi+1, ansiReset, opt.Label, ansiDim, opt.Description, ansiReset)
		} else {
			fmt.Fprintf(w, "     %s%d.%s %s\n", ansiCyan, oi+1, ansiReset, opt.Label)
		}
	}
}

func writeCLIQuestionPrompt(w io.Writer, q cliQuestionItem, isPlanConsent bool) {
	if isPlanConsent && len(q.Options) > 0 {
		fmt.Fprintf(w, "   Choose %s[1-%d], [y]es to approve, type revision notes, or [Enter/q] to decline: %s", ansiDim, len(q.Options), ansiReset)
		return
	}
	if len(q.Options) == 0 {
		fmt.Fprintf(w, "   Answer %s(or [Enter/q] to decline): %s", ansiDim, ansiReset)
		return
	}
	if q.Multiple {
		if q.AllowCustom {
			fmt.Fprintf(w, "   Select %s1-%d (e.g. 1,2), type custom answer, or [Enter/q] to decline: %s", ansiDim, len(q.Options), ansiReset)
		} else {
			fmt.Fprintf(w, "   Select %s1-%d (e.g. 1,2) or [Enter/q] to decline: %s", ansiDim, len(q.Options), ansiReset)
		}
		return
	}
	if q.AllowCustom {
		fmt.Fprintf(w, "   Select %s[1-%d], type custom answer, or [Enter/q] to decline: %s", ansiDim, len(q.Options), ansiReset)
	} else {
		fmt.Fprintf(w, "   Select %s[1-%d] or [Enter/q] to decline: %s", ansiDim, len(q.Options), ansiReset)
	}
}

func isQuestionDeclineInput(trimmed string, q cliQuestionItem, isPlanConsent bool) bool {
	if trimmed == "" {
		return true
	}
	for _, opt := range q.Options {
		if strings.EqualFold(trimmed, opt.Label) {
			return false
		}
	}
	switch strings.ToLower(trimmed) {
	case "q", "/cancel", "/reject", "/decline":
		return true
	case "n", "no":
		return isPlanConsent
	default:
		return false
	}
}

func parseCLIQuestionAnswer(trimmed string, q cliQuestionItem, isPlanConsent bool) ([]string, bool) {
	if isPlanConsent && len(q.Options) > 0 {
		lower := strings.ToLower(trimmed)
		if lower == "y" || lower == "yes" {
			return []string{q.Options[0].Label}, true
		}
	}

	resolveOptionToken := func(tok string) (string, bool) {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			return "", false
		}
		if n, err := strconv.Atoi(tok); err == nil && n >= 1 && n <= len(q.Options) {
			return q.Options[n-1].Label, true
		}
		for _, opt := range q.Options {
			if strings.EqualFold(tok, opt.Label) {
				return opt.Label, true
			}
		}
		return "", false
	}

	if q.Multiple && len(q.Options) > 0 {
		if picks, ok := parseMultiTokens(strings.Split(trimmed, ","), resolveOptionToken); ok {
			return picks, true
		}
		if fields := strings.Fields(trimmed); len(fields) > 1 {
			if picks, ok := parseMultiTokens(fields, func(tok string) (string, bool) {
				if n, err := strconv.Atoi(strings.TrimSpace(tok)); err == nil && n >= 1 && n <= len(q.Options) {
					return q.Options[n-1].Label, true
				}
				return "", false
			}); ok {
				return picks, true
			}
		}
		if q.AllowCustom {
			return []string{trimmed}, true
		}
		return nil, false
	}

	if label, ok := resolveOptionToken(trimmed); ok {
		return []string{label}, true
	}
	if q.AllowCustom || len(q.Options) == 0 {
		return []string{trimmed}, true
	}
	return nil, false
}

func parseMultiTokens(parts []string, resolve func(string) (string, bool)) ([]string, bool) {
	var picks []string
	seen := make(map[string]bool, len(parts))
	for _, raw := range parts {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		label, ok := resolve(raw)
		if !ok {
			return nil, false
		}
		if !seen[label] {
			seen[label] = true
			picks = append(picks, label)
		}
	}
	return picks, len(picks) > 0
}

func parseCLIPlanPreview(raw interface{}) *cliPlanPreview {
	m, ok := raw.(map[string]interface{})
	if !ok || len(m) == 0 {
		return nil
	}
	plan := &cliPlanPreview{
		Title:   stringProp(m["title"]),
		Summary: stringProp(m["summary"]),
		Steps:   stringSliceProp(m["steps"]),
		Files:   stringSliceProp(m["files"]),
		Risks:   stringSliceProp(m["risks"]),
	}
	if plan.Title == "" && len(plan.Steps) == 0 {
		return nil
	}
	return plan
}

func parseCLIQuestionItems(raw interface{}) []cliQuestionItem {
	var rawList []map[string]interface{}
	switch list := raw.(type) {
	case []interface{}:
		for _, item := range list {
			if m, ok := item.(map[string]interface{}); ok {
				rawList = append(rawList, m)
			}
		}
	case []map[string]interface{}:
		rawList = list
	}
	out := make([]cliQuestionItem, 0, len(rawList))
	for _, m := range rawList {
		allowCustom := true
		if cv, hasCustom := m["custom"]; hasCustom {
			if b, ok := cv.(bool); ok && !b {
				allowCustom = false
			}
		}
		multiple, _ := m["multiple"].(bool)
		item := cliQuestionItem{
			Header:      stringProp(m["header"]),
			Question:    stringProp(m["question"]),
			Multiple:    multiple,
			AllowCustom: allowCustom,
			Options:     parseCLIQuestionOptions(m["options"]),
		}
		if item.Question == "" && item.Header != "" {
			item.Question = item.Header
		}
		if item.Question != "" || len(item.Options) > 0 {
			out = append(out, item)
		}
	}
	return out
}

func parseCLIQuestionOptions(raw interface{}) []cliQuestionOption {
	var out []cliQuestionOption
	addMap := func(m map[string]interface{}) {
		label := firstNonEmpty(stringProp(m["label"]), stringProp(m["value"]), stringProp(m["title"]))
		if label == "" {
			return
		}
		out = append(out, cliQuestionOption{
			Label:       label,
			Description: stringProp(m["description"]),
		})
	}
	switch list := raw.(type) {
	case []interface{}:
		for _, elem := range list {
			switch v := elem.(type) {
			case string:
				if s := strings.TrimSpace(v); s != "" {
					out = append(out, cliQuestionOption{Label: s})
				}
			case map[string]interface{}:
				addMap(v)
			}
		}
	case []map[string]interface{}:
		for _, m := range list {
			addMap(m)
		}
	case []string:
		for _, s := range list {
			if trimmed := strings.TrimSpace(s); trimmed != "" {
				out = append(out, cliQuestionOption{Label: trimmed})
			}
		}
	}
	return out
}

func stringProp(v interface{}) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func stringSliceProp(v interface{}) []string {
	var out []string
	switch list := v.(type) {
	case []interface{}:
		for _, elem := range list {
			if s := stringProp(elem); s != "" {
				out = append(out, s)
			}
		}
	case []string:
		for _, elem := range list {
			if s := strings.TrimSpace(elem); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func (r *TurnRenderer) closeOpenLine() {
	if r.inReasoning {
		fmt.Fprint(r.out, ansiReset)
		r.inReasoning = false
	}
	if r.lineOpen {
		fmt.Fprintln(r.out)
		r.lineOpen = false
	}
}
