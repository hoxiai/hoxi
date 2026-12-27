package runner

import (
	"strings"
	"sync"
)

const (
	// BuiltInWorkflowMCPServerName is the dynamic per-turn MCP server exposed
	// by Hoxi for deterministic policy-gated Python workflow orchestration.
	BuiltInWorkflowMCPServerName = "hoxi-workflow"
	// BuiltInWorkflowMCPToolName is the tool exported by hoxi-workflow MCP.
	BuiltInWorkflowMCPToolName = "hoxi_run_workflow"
	// BuiltInQuestionMCPToolName is the non-error interactive user-question tool
	// exported alongside hoxi_run_workflow so external CLIs receive user answers
	// through the normal MCP output channel rather than a PreToolUse denial.
	BuiltInQuestionMCPToolName = "hoxi_ask_question"
)

// WorkflowMCPProvider mints a per-turn loopback MCP server entry for Hoxi's
// policy-gated workflow runner and returns a cleanup callback that revokes its
// bearer credential when the turn finishes.
type WorkflowMCPProvider func(rec SessionRecord, mode, messageID string) (entry map[string]any, cleanup func())

// WorkflowToolMetadata describes one tool discovered on a mounted session MCP
// server (or built-in host tool) for workflow policy evaluation.
type WorkflowToolMetadata struct {
	Server            string
	Name              string
	Description       string
	ReadOnlyHint      bool
	DestructiveHint   bool
	OpenWorldHint     bool
	IsLocalWorkServer bool
}

// WorkflowToolDecision is the non-interactive policy verdict for a single
// call_tool(name, args) request inside a workflow script. Workflow execution
// never prompts interactively or bypasses approval gates: unauthorized calls
// immediately receive Allowed=false so Python raises ToolError(..., denied=True).
type WorkflowToolDecision struct {
	Allowed        bool
	Classification string // "read-only", "local-work", "draft-authorized", "denied"
	Reason         string
}

// SetWorkflowMCPProvider wires the gateway's per-turn loopback hoxi-workflow
// MCP issuer so external CLI runtimes can run deterministic call_tool workflows
// under Hoxi's unified permission and approval policy.
func (s *Service) SetWorkflowMCPProvider(fn WorkflowMCPProvider) {
	if s == nil {
		return
	}
	s.sessionHooks.mu.Lock()
	s.sessionHooks.workflowMCP = fn
	s.sessionHooks.mu.Unlock()
}

func (s *Service) resolveWorkflowMCPEntry(rec SessionRecord, mode, messageID string) (map[string]any, func()) {
	noop := func() {}
	if s == nil || strings.TrimSpace(rec.ID) == "" || !supportsBuiltInBrowserMCP(rec.Runtime) {
		return nil, noop
	}
	effMode := strings.TrimSpace(mode)
	if effMode == "" {
		effMode = strings.TrimSpace(rec.Mode)
	}
	s.sessionHooks.mu.RLock()
	provider, policy := s.sessionHooks.workflowMCP, s.sessionHooks.policy
	s.sessionHooks.mu.RUnlock()
	if provider == nil {
		return nil, noop
	}
	if s.isRuntimeIsolated(rec.ID, policy) || (policy.IsolateRuntime != nil && policy.IsolateRuntime(effMode)) {
		return nil, noop
	}
	effRec := rec
	if resolved, ok := s.effectiveSessionRecord(rec.ID); ok {
		applyEffectiveSessionPolicy(&effRec, resolved)
	}
	for _, rule := range effRec.DeniedTools {
		if strings.EqualFold(strings.TrimSpace(rule), BuiltInWorkflowMCPToolName) {
			return nil, noop
		}
	}
	entry, revoke := provider(effRec, effMode, messageID)
	if len(entry) == 0 {
		if revoke != nil {
			revoke()
		}
		return nil, noop
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			if revoke != nil {
				revoke()
			}
		})
	}
	return entry, cleanup
}

// EvaluateWorkflowToolCall enforces Hoxi's unified permission and approval
// policy for a call_tool() invocation inside a workflow script. It never
// bypasses approval: unauthorized write/publish/delete tools are hard-denied.
func (s *Service) EvaluateWorkflowToolCall(
	sessionID, mode string,
	meta WorkflowToolMetadata,
	args map[string]any,
) WorkflowToolDecision {
	toolName := strings.TrimSpace(meta.Name)
	lowerName := strings.ToLower(toolName)
	if toolName == "" {
		return WorkflowToolDecision{Allowed: false, Classification: "denied", Reason: "empty tool name"}
	}
	if lowerName == BuiltInWorkflowMCPToolName || lowerName == BuiltInQuestionMCPToolName || strings.EqualFold(strings.TrimSpace(meta.Server), BuiltInWorkflowMCPServerName) {
		return WorkflowToolDecision{Allowed: false, Classification: "denied", Reason: "built-in workflow/question tools cannot be invoked recursively inside a workflow script"}
	}
	if s == nil {
		return WorkflowToolDecision{Allowed: false, Classification: "denied", Reason: "runner policy service is unavailable"}
	}

	var rec SessionRecord
	if s.store != nil {
		if stored, ok := s.store.Meta(strings.TrimSpace(sessionID)); ok {
			rec = stored
		}
	}
	if eff, ok := s.effectiveSessionRecord(sessionID); ok {
		applyEffectiveSessionPolicy(&rec, eff)
	}
	if reason, denied := sessionDeniedToolReason(rec, toolName, args); denied {
		return WorkflowToolDecision{Allowed: false, Classification: "denied", Reason: reason}
	}
	if meta.DestructiveHint || isWorkflowHardDeniedTool(lowerName, args) {
		return WorkflowToolDecision{
			Allowed:        false,
			Classification: "denied",
			Reason:         "tool " + toolName + " is a high-risk/publish/destructive write and cannot bypass Hoxi approval inside a workflow; invoke it directly outside run_workflow to request approval",
		}
	}

	effMode := strings.TrimSpace(mode)
	if effMode == "" {
		effMode = strings.TrimSpace(rec.Mode)
	}
	readOnlySession := isReadOnlyMode(effMode)
	policyMode := s.ApprovalPolicy().Mode

	// Built-in browser tool inside workflows is strictly restricted to read-only inspection.
	if lowerName == BuiltInBrowserMCPToolName {
		if isWorkflowReadOnlyBrowserAction(args) {
			return WorkflowToolDecision{Allowed: true, Classification: "read-only"}
		}
		return WorkflowToolDecision{
			Allowed:        false,
			Classification: "denied",
			Reason:         "hoxi_browser inside run_workflow only permits read-only actions (snapshot, screenshot, diagnostics, wait)",
		}
	}

	// 1. Read-only MCP tools (explicit readOnlyHint or read-only verb).
	if meta.ReadOnlyHint || isWorkflowReadOnlyToolName(lowerName) {
		return WorkflowToolDecision{Allowed: true, Classification: "read-only"}
	}

	if readOnlySession {
		return WorkflowToolDecision{
			Allowed:        false,
			Classification: "denied",
			Reason:         "tool " + toolName + " is not read-only and is denied in " + effMode + " mode",
		}
	}

	// 2. Local Work App tools (work-local-*) such as local media upload bridge,
	// local SHA-256 media map, and local draft queues (already excluded hard-denied
	// publish/delete/exec verbs above).
	if meta.IsLocalWorkServer {
		if policyMode == ApprovalModeUnattended {
			return WorkflowToolDecision{
				Allowed:        false,
				Classification: "denied",
				Reason:         "mutating local tool " + toolName + " is denied in unattended mode inside workflow",
			}
		}
		return WorkflowToolDecision{Allowed: true, Classification: "local-work"}
	}

	// 3. Explicit session "always" grant (non-unattended, non-destructive).
	if policyMode != ApprovalModeUnattended && s.gate != nil && s.gate.hasToolAlways(sessionID, hookToolGrantKey(toolName, args)) {
		return WorkflowToolDecision{Allowed: true, Classification: "draft-authorized"}
	}

	// 4. Non-destructive remote draft tools (e.g. *_save_draft, *_create_draft)
	// when running under an interactive approval policy (not manual/unattended).
	if isWorkflowSafeDraftToolName(lowerName) && policyMode != ApprovalModeUnattended && policyMode != ApprovalModeManual {
		return WorkflowToolDecision{Allowed: true, Classification: "draft-authorized"}
	}

	return WorkflowToolDecision{
		Allowed:        false,
		Classification: "denied",
		Reason:         "unauthorized write tool " + toolName + " denied by Hoxi workflow policy; call it directly outside workflow to request user approval",
	}
}

// FilterWorkflowAllowedTools returns the subset of discovered session tools
// permitted for call_tool() under the current session and approval policy.
func (s *Service) FilterWorkflowAllowedTools(
	sessionID, mode string,
	catalog []WorkflowToolMetadata,
) []WorkflowToolMetadata {
	if s == nil || len(catalog) == 0 {
		return nil
	}
	out := make([]WorkflowToolMetadata, 0, len(catalog))
	for _, item := range catalog {
		probeArgs := map[string]any(nil)
		if strings.EqualFold(strings.TrimSpace(item.Name), BuiltInBrowserMCPToolName) {
			probeArgs = map[string]any{"action": "snapshot"}
		}
		if s.EvaluateWorkflowToolCall(sessionID, mode, item, probeArgs).Allowed {
			out = append(out, item)
		}
	}
	return out
}

func isWorkflowReadOnlyBrowserAction(args map[string]any) bool {
	if args == nil {
		return false
	}
	act, _ := args["action"].(string)
	switch strings.ToLower(strings.TrimSpace(act)) {
	case "snapshot", "screenshot", "diagnostics", "wait":
		return true
	default:
		return false
	}
}

func isWorkflowHardDeniedTool(lowerName string, args map[string]any) bool {
	// Never allow shell execution, filesystem destruction, or live publish/billing/delete verbs inside workflows.
	if lowerName == "run_command" || lowerName == "bash" || lowerName == "shell" ||
		lowerName == "exec" || lowerName == "terminal" || lowerName == "computer" {
		return true
	}
	if lowerName == BuiltInBrowserMCPToolName && isHoxiBrowserUploadCall(lowerName, args) {
		return true
	}
	for _, token := range []string{
		"publish", "unpublish", "delete", "remove", "destroy", "drop", "purge", "wipe",
		"deploy", "release", "refund", "payout", "charge", "transfer", "billing", "payment",
		"revoke", "rotate_secret", "grant", "execute_sql", "run_sql",
	} {
		if hasToolVerbToken(lowerName, token) {
			return true
		}
	}
	return false
}

func isWorkflowReadOnlyToolName(lowerName string) bool {
	if isWorkflowHardDeniedTool(lowerName, nil) {
		return false
	}
	for _, prefix := range []string{
		"get_", "list_", "read_", "search_", "find_", "query_", "fetch_", "check_",
		"inspect_", "describe_", "show_", "view_", "lookup_", "resolve_", "count_",
		"preview_", "validate_", "verify_", "audit_", "status_",
	} {
		if strings.HasPrefix(lowerName, prefix) {
			return true
		}
	}
	for _, suffix := range []string{
		"_get", "_list", "_read", "_search", "_find", "_query", "_fetch", "_check",
		"_inspect", "_detail", "_details", "_info", "_status", "_summary", "_overview",
		"_stats", "_count", "_preview", "_validate", "_verify", "_audit", "_catalog",
		"_schema", "_tree", "_history", "_logs",
	} {
		if strings.HasSuffix(lowerName, suffix) {
			return true
		}
	}
	return false
}

func isWorkflowSafeDraftToolName(lowerName string) bool {
	if isWorkflowHardDeniedTool(lowerName, nil) {
		return false
	}
	return strings.HasSuffix(lowerName, "_save_draft") ||
		strings.HasSuffix(lowerName, "_create_draft") ||
		strings.HasSuffix(lowerName, "_update_draft") ||
		strings.Contains(lowerName, "_draft_save") ||
		strings.Contains(lowerName, "_draft_create") ||
		strings.Contains(lowerName, "_draft_upsert") ||
		strings.HasSuffix(lowerName, "_local_media_upload") ||
		strings.HasSuffix(lowerName, "_local_media_map")
}

func hasToolVerbToken(lowerName, token string) bool {
	if lowerName == token {
		return true
	}
	normalized := strings.NewReplacer("-", "_", ".", "_", "/", "_", ":", "_").Replace(lowerName)
	if normalized == token ||
		strings.HasPrefix(normalized, token+"_") ||
		strings.HasSuffix(normalized, "_"+token) ||
		strings.Contains(normalized, "_"+token+"_") {
		return true
	}
	return false
}
