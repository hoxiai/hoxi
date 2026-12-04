package runner

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoxiai/hoxi/internal/hoxiconfig"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/llm"
)

// ResolvedDelegatedSubagent describes a validated user-selected subagent target
// for a single prompt turn (e.g., selected via @review in the Composer).
type ResolvedDelegatedSubagent struct {
	ID          string
	Model       string
	Description string
	ReadOnly    bool
}

var reservedPrimaryOrSystemAgentIDs = map[string]bool{
	"build":      true,
	"plan":       true,
	"ask":        true,
	"debug":      true,
	"compaction": true,
	"title":      true,
	"summary":    true,
}

func readJSONConfigMap(path string) map[string]any {
	raw, err := os.ReadFile(path)
	if err != nil || len(raw) == 0 {
		return nil
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil
	}
	return doc
}

type userSubagentOverride struct {
	originalText string
	subagent     ResolvedDelegatedSubagent
}

func (s *Service) recordUserSubagentOverride(messageID, originalText string, sub *ResolvedDelegatedSubagent) {
	if sub == nil || strings.TrimSpace(sub.ID) == "" || strings.TrimSpace(messageID) == "" {
		return
	}
	s.userSubagentByMsg.Store(messageID, userSubagentOverride{
		originalText: originalText,
		subagent:     *sub,
	})
}

func (s *Service) hasUserSubagentOverride(messageID string) bool {
	if strings.TrimSpace(messageID) == "" {
		return false
	}
	_, ok := s.userSubagentByMsg.Load(messageID)
	return ok
}

func stripDelegatedSubagentDirective(text string) string {
	const openTag = "<hoxi_delegated_subagent "
	const closeTag = "</hoxi_delegated_subagent>"
	start := strings.Index(text, openTag)
	if start < 0 {
		return text
	}
	end := strings.Index(text[start:], closeTag)
	if end < 0 {
		return text
	}
	after := text[start+end+len(closeTag):]
	before := text[:start]
	joined := strings.TrimSpace(before)
	rest := strings.TrimLeft(after, "\r\n")
	if joined == "" {
		return rest
	}
	if rest == "" {
		return joined
	}
	return joined + "\n\n" + rest
}

func delegatedSubagentMetadata(sub ResolvedDelegatedSubagent) map[string]interface{} {
	meta := map[string]interface{}{
		"id":       sub.ID,
		"readOnly": sub.ReadOnly,
	}
	if sub.Model != "" {
		meta["model"] = sub.Model
	}
	return meta
}

func (s *Service) applyUserSubagentOverride(sessionID string, part *MessagePart) {
	if part == nil || part.Type != "text" {
		return
	}
	if ov, ok := s.userSubagentByMsg.Load(part.MessageID); ok {
		part.Text = ov.originalText
		if part.Metadata == nil {
			part.Metadata = make(map[string]interface{})
		}
		part.Metadata["hoxiSubagent"] = delegatedSubagentMetadata(ov.subagent)
		return
	}
	if rec, ok := s.store.Get(sessionID); ok {
		for _, t := range rec.Turns {
			if t.Info.ID != part.MessageID {
				continue
			}
			for _, existing := range t.Parts {
				if existing.Type == "text" && existing.Metadata != nil && existing.Metadata["hoxiSubagent"] != nil {
					if part.Metadata == nil {
						part.Metadata = make(map[string]interface{})
					}
					part.Metadata["hoxiSubagent"] = existing.Metadata["hoxiSubagent"]
					part.Text = existing.Text
					return
				}
			}
		}
	}
	// Defensive strip if an OpenCode daemon echoed the hidden directive after restart.
	part.Text = stripDelegatedSubagentDirective(part.Text)
}

func loadEffectiveSubagentConfigDoc(worktreeDir string) (map[string]any, error) {
	var merged map[string]any
	if p := strings.TrimSpace(hoxipaths.Join("models.json")); p != "" {
		if base := readJSONConfigMap(p); base != nil {
			merged = base
		}
	}
	dir := strings.TrimSpace(worktreeDir)
	if dir != "" {
		if localModels := readJSONConfigMap(filepath.Join(dir, ".hoxi", "models.json")); localModels != nil {
			if merged == nil {
				merged = localModels
			} else {
				merged = hoxiconfig.Overlay(merged, localModels)
			}
		}
		projCfg, err := hoxiconfig.Load(dir)
		if err != nil {
			return nil, fmt.Errorf("failed to load project hoxi.json: %w", err)
		}
		if projCfg != nil {
			if merged == nil {
				merged = projCfg
			} else {
				merged = hoxiconfig.Overlay(merged, projCfg)
			}
		}
	}
	return merged, nil
}

func supportsExplicitSubagentDelegation(runtimeName string) bool {
	rt := strings.TrimSpace(runtimeName)
	return rt == "" || rt == string(RuntimeNative) || rt == string(RuntimeOpenCode)
}

func resolveDelegatedSubagent(
	worktreeDir string,
	primaryMode string,
	rawSubagentID string,
	runtimeName string,
) (ResolvedDelegatedSubagent, int, error) {
	subID := strings.TrimLeft(strings.TrimSpace(rawSubagentID), "@")
	if subID == "" {
		return ResolvedDelegatedSubagent{}, 0, nil
	}
	if !supportsExplicitSubagentDelegation(runtimeName) {
		return ResolvedDelegatedSubagent{}, http.StatusBadRequest, fmt.Errorf(
			"explicit @%s delegation is only supported on Hoxi Native and OpenCode runtimes (current: %s)",
			subID, runtimeName,
		)
	}
	cfgDoc, cfgErr := loadEffectiveSubagentConfigDoc(worktreeDir)
	if cfgErr != nil {
		return ResolvedDelegatedSubagent{}, http.StatusBadRequest, cfgErr
	}
	_, agentMap := llm.LoadAgents(worktreeDir, cfgDoc)
	lower := strings.ToLower(subID)
	if reservedPrimaryOrSystemAgentIDs[lower] {
		return ResolvedDelegatedSubagent{}, http.StatusBadRequest, fmt.Errorf(
			"agent %q is a primary/system mode and cannot be delegated as a subagent",
			subID,
		)
	}
	spec, ok := agentMap[lower]
	if !ok || spec.Disable {
		return ResolvedDelegatedSubagent{}, http.StatusBadRequest, fmt.Errorf(
			"subagent %q is not available or disabled",
			subID,
		)
	}
	if strings.EqualFold(strings.TrimSpace(spec.Mode), "primary") {
		return ResolvedDelegatedSubagent{}, http.StatusBadRequest, fmt.Errorf(
			"agent %q is configured as a primary mode, not a delegatable subagent",
			spec.Name,
		)
	}
	mode := strings.TrimSpace(primaryMode)
	if mode == "" {
		mode = "build"
	}
	if llm.EvalTaskPolicyDecision(mode, spec.Name, agentMap, cfgDoc) == "deny" {
		return ResolvedDelegatedSubagent{}, http.StatusForbidden, fmt.Errorf(
			"subagent %q is denied by task delegation policy in %q mode",
			spec.Name, mode,
		)
	}
	return ResolvedDelegatedSubagent{
		ID:          spec.Name,
		Model:       strings.TrimSpace(spec.Model),
		Description: strings.TrimSpace(spec.Description),
		ReadOnly:    spec.ReadOnly || strings.EqualFold(mode, "plan"),
	}, 0, nil
}

func formatDelegatedSubagentDirective(d ResolvedDelegatedSubagent) string {
	readOnlyVal := "false"
	if d.ReadOnly {
		readOnlyVal = "true"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "<hoxi_delegated_subagent name=%q read_only=%q>\n", d.ID, readOnlyVal)
	fmt.Fprintf(&b, "The user explicitly delegated this request to subagent %q.\n", d.ID)
	fmt.Fprintf(&b, "You MUST immediately invoke the `task` tool with `subagent_type=%q` to handle this request, passing the user's complete goal and any needed workspace context.\n", d.ID)
	fmt.Fprintf(&b, "Do NOT execute or answer the delegated work yourself directly without invoking `task(subagent_type=%q)` first.\n", d.ID)
	if d.ReadOnly {
		b.WriteString("This delegated subagent is read-only; do not make file edits unless the user asks in a follow-up turn.\n")
	}
	b.WriteString("After the subagent finishes, present a concise synthesis of its findings to the user.\n")
	b.WriteString("</hoxi_delegated_subagent>")
	return b.String()
}

func applyDelegatedSubagentToTurnParts(
	sessionID string,
	userMsgID string,
	now int64,
	seq int64,
	userText string,
	d *ResolvedDelegatedSubagent,
	injectDeliveryDirective bool,
	storedParts []MessagePart,
	deliveryParts []MessagePart,
) ([]MessagePart, []MessagePart) {
	if d == nil || strings.TrimSpace(d.ID) == "" {
		return storedParts, deliveryParts
	}
	subMeta := map[string]interface{}{
		"id":       d.ID,
		"readOnly": d.ReadOnly,
	}
	if d.Model != "" {
		subMeta["model"] = d.Model
	}

	hasStoredText := false
	for i := range storedParts {
		if storedParts[i].Type == "text" {
			hasStoredText = true
			if storedParts[i].Metadata == nil {
				storedParts[i].Metadata = make(map[string]interface{})
			}
			storedParts[i].Metadata["hoxiSubagent"] = subMeta
			break
		}
	}
	if !hasStoredText {
		textPart := MessagePart{
			ID:        fmt.Sprintf("prt_u_%d_%d", now, seq),
			SessionID: sessionID,
			MessageID: userMsgID,
			Type:      "text",
			Text:      userText,
			Metadata: map[string]interface{}{
				"hoxiSubagent": subMeta,
			},
		}
		storedParts = append([]MessagePart{textPart}, storedParts...)
	}

	if !injectDeliveryDirective {
		return storedParts, deliveryParts
	}
	directive := formatDelegatedSubagentDirective(*d)
	hasDeliveryText := false
	for i := range deliveryParts {
		if deliveryParts[i].Type == "text" {
			hasDeliveryText = true
			if strings.TrimSpace(deliveryParts[i].Text) != "" {
				deliveryParts[i].Text = directive + "\n\n" + deliveryParts[i].Text
			} else {
				deliveryParts[i].Text = directive
			}
			break
		}
	}
	if !hasDeliveryText {
		deliveryText := directive
		if strings.TrimSpace(userText) != "" {
			deliveryText = directive + "\n\n" + userText
		}
		deliveryParts = append([]MessagePart{{
			ID:        fmt.Sprintf("prt_u_%d_%d", now, seq),
			SessionID: sessionID,
			MessageID: userMsgID,
			Type:      "text",
			Text:      deliveryText,
		}}, deliveryParts...)
	}
	return storedParts, deliveryParts
}
