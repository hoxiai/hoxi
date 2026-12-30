package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"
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
	// BuiltInPolicyStatusMCPToolName is the read-only Policy Lease preflight
	// inspection tool exported by hoxi-workflow MCP.
	BuiltInPolicyStatusMCPToolName = "hoxi_policy_status"
)

// WorkflowMCPProvider mints a per-turn loopback MCP server entry for Hoxi's
// policy-gated workflow runner and returns a cleanup callback that revokes its
// bearer credential when the turn finishes.
type WorkflowMCPProvider func(rec SessionRecord, mode, messageID string) (entry map[string]any, cleanup func())

// WorkflowToolMetadata describes one tool discovered on a mounted session MCP
// server (or built-in host tool) for workflow policy evaluation.
type WorkflowToolMetadata struct {
	Server             string
	Name               string
	Description        string
	ReadOnlyHint       bool
	ReadOnlyActions    []string
	DestructiveHint    bool
	DestructiveHintSet bool
	OpenWorldHint      bool
	IsLocalWorkServer  bool
}

// WorkflowToolDecision is the policy verdict for a single call_tool(name, args)
// request inside a workflow script. High-risk/publish/delete/exec tools always
// receive Allowed=false, RequiresApproval=false (hard-denied) unless covered by
// an active scoped autonomy lease or interactive durable approval escalation.
type WorkflowToolDecision struct {
	Allowed          bool
	RequiresApproval bool
	Classification   string // "read-only", "trusted-readonly-script", "local-work", "draft-authorized", "session-authorized", "lease-authorized", "approval-required", "denied"
	Reason           string
	LeaseID          string
	RedlineReason    string
	Action           string
	Domain           string
	AppID            string
	ScriptKind       string
	ScriptSHA256     string
}

// WorkflowScopeContext binds a workflow execution to a Work App/Store autonomy
// scope and controls lease quota consumption and approval-suspension escalation.
type WorkflowScopeContext struct {
	AppID            string
	StoreID          string
	Domain           string
	RunID            string
	TraceID          string
	LeaseID          string
	Directory        string
	ConsumeLease     bool
	SuspendOnRedline bool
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
	return s.EvaluateWorkflowToolCallWithContext(sessionID, mode, meta, args, WorkflowScopeContext{})
}

// EvaluateWorkflowToolCallWithContext evaluates a call_tool() invocation with
// optional Scoped Autonomy Policy Lease enforcement and durable approval
// suspension escalation.
func (s *Service) EvaluateWorkflowToolCallWithContext(
	sessionID, mode string,
	meta WorkflowToolMetadata,
	args map[string]any,
	scope WorkflowScopeContext,
) WorkflowToolDecision {
	toolName := strings.TrimSpace(meta.Name)
	lowerName := strings.ToLower(toolName)
	if toolName == "" {
		return WorkflowToolDecision{Allowed: false, Classification: "denied", Reason: "empty tool name"}
	}
	if lowerName == BuiltInWorkflowMCPToolName || lowerName == BuiltInQuestionMCPToolName || lowerName == BuiltInPolicyStatusMCPToolName || strings.EqualFold(strings.TrimSpace(meta.Server), BuiltInWorkflowMCPServerName) {
		return WorkflowToolDecision{Allowed: false, Classification: "denied", Reason: "built-in workflow/question/policy tools cannot be invoked recursively inside a workflow script"}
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

	// Merge session-bound autonomy scope when caller did not override it.
	if (strings.TrimSpace(scope.AppID) == "" || strings.TrimSpace(scope.StoreID) == "") && strings.TrimSpace(sessionID) != "" {
		if bound, ok := s.SessionAutonomyScope(sessionID); ok {
			if strings.TrimSpace(scope.AppID) == "" {
				scope.AppID = bound.AppID
			}
			if strings.TrimSpace(scope.StoreID) == "" {
				scope.StoreID = bound.StoreID
			}
			if strings.TrimSpace(scope.LeaseID) == "" {
				scope.LeaseID = bound.LeaseID
			}
		}
	}
	if strings.TrimSpace(scope.Directory) == "" {
		scope.Directory = firstNonEmptyStr(rec.WorktreePath, rec.ProjectDir)
	}
	hasScope := strings.TrimSpace(scope.AppID) != "" && strings.TrimSpace(scope.StoreID) != ""

	effMode := strings.TrimSpace(mode)
	if effMode == "" {
		effMode = strings.TrimSpace(rec.Mode)
	}
	readOnlySession := isReadOnlyMode(effMode)
	policyMode := s.ApprovalPolicy().Mode

	// Helper to evaluate a user-signed scoped autonomy lease for this call.
	tryLease := func() (AutonomyDecision, bool) {
		if !hasScope || readOnlySession || policyMode == ApprovalModeUnattended {
			return AutonomyDecision{}, false
		}
		dec := s.EvaluateAutonomyAction(AutonomyActionRequest{
			SessionID:       sessionID,
			Directory:       scope.Directory,
			RunID:           scope.RunID,
			TraceID:         scope.TraceID,
			AppID:           scope.AppID,
			StoreID:         scope.StoreID,
			LeaseID:         scope.LeaseID,
			Domain:          scope.Domain,
			Tool:            toolName,
			Arguments:       args,
			DestructiveHint: meta.DestructiveHint,
			ConsumeQuota:    scope.ConsumeLease,
		})
		return dec, true
	}

	// Shell/OS execution and security-policy self-modification are NEVER allowed inside workflows.
	if isWorkflowNeverExecTool(lowerName) {
		return WorkflowToolDecision{
			Allowed:        false,
			Classification: "denied",
			RedlineReason:  "policy_or_exec_redline",
			Reason:         "tool " + toolName + " is a shell/system/policy tool and is forbidden inside a workflow",
		}
	}

	// Tool-level read-only action calls (e.g. MCP readOnlyActions metadata,
	// local work preflight actions health/status/verify, and read-only
	// hoxi_browser actions) bypass kill switch, Policy Lease, and approval gates.
	if isWorkflowReadOnlyActionCall(meta, args) {
		return WorkflowToolDecision{Allowed: true, Classification: "read-only"}
	}

	// Kill switch halts all mutating operations for this store/globally immediately.
	if hasScope && !meta.ReadOnlyHint {
		if halted, ksReason := s.IsAutonomyKillSwitchEngaged(scope.AppID, scope.StoreID); halted {
			return WorkflowToolDecision{
				Allowed:        false,
				Classification: "denied",
				RedlineReason:  "kill_switch_active",
				Reason:         "emergency kill switch is engaged: " + ksReason,
			}
		}
	}

	// Built-in media tools inside workflows: hoxi_media_models is read-only;
	// hoxi_image/hoxi_video/hoxi_speech are allowed when paths stay strictly
	// inside workspace/.hoxi/attachments (matching native runtime rules).
	if IsBuiltInMediaMCPToolName(lowerName) {
		if lowerName == BuiltInMediaModelsToolName {
			return WorkflowToolDecision{Allowed: true, Classification: "read-only"}
		}
		if readOnlySession || policyMode == ApprovalModeUnattended {
			return WorkflowToolDecision{
				Allowed:        false,
				Classification: "denied",
				Reason:         toolName + " is disabled in " + firstNonEmptyStr(effMode, string(policyMode)) + " mode",
			}
		}
		if s.nativeImageCallAutoAllowed(rec, args) {
			return WorkflowToolDecision{Allowed: true, Classification: "media-safe"}
		}
		return WorkflowToolDecision{
			Allowed:          false,
			RequiresApproval: true,
			Classification:   "approval-required",
			Reason:           toolName + " accesses paths outside default workspace attachments and requires explicit approval",
		}
	}

	// Built-in browser tool: read-only actions are always allowed; mutating actions
	// may run automatically under a valid signed Policy Lease (with domain/quota
	// enforcement), or suspend for interactive approval when durable suspension is active.
	if lowerName == BuiltInBrowserMCPToolName {
		if isWorkflowReadOnlyBrowserAction(args) {
			return WorkflowToolDecision{Allowed: true, Classification: "read-only"}
		}
		if dec, handled := s.evaluateWorkflowTrustedReadOnlyEvaluate(sessionID, scope, args); handled {
			return dec
		}
		if readOnlySession || policyMode == ApprovalModeUnattended {
			return WorkflowToolDecision{
				Allowed:        false,
				Classification: "denied",
				Reason:         "hoxi_browser mutating action is denied in " + firstNonEmptyStr(effMode, string(policyMode)) + " mode",
			}
		}
		browserAct := "browser." + strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
		if isRedline, redlineCode := ClassifyAutonomyHardRedline(toolName, browserAct, args, meta.DestructiveHint); isRedline {
			if redlineCode == "policy_or_exec_redline" || redlineCode == "policy_modification" {
				return WorkflowToolDecision{
					Allowed:        false,
					Classification: "denied",
					RedlineReason:  redlineCode,
					Action:         browserAct,
					Reason:         "hoxi_browser action hits hard redline (" + redlineCode + ") and is denied inside workflow",
				}
			}
			if scope.SuspendOnRedline {
				return WorkflowToolDecision{
					Allowed:          false,
					RequiresApproval: true,
					Classification:   "approval-required",
					RedlineReason:    redlineCode,
					Action:           browserAct,
					Reason:           "hoxi_browser action hits hard redline (" + redlineCode + ") and requires explicit Hoxi approval",
				}
			}
			return WorkflowToolDecision{
				Allowed:        false,
				Classification: "denied",
				RedlineReason:  redlineCode,
				Action:         browserAct,
				Reason:         "hoxi_browser action hits hard redline (" + redlineCode + ") and is denied inside workflow",
			}
		}
		if isHoxiBrowserUploadSecret(s, sessionID, scope.Directory, args) {
			return WorkflowToolDecision{
				Allowed:        false,
				Classification: "denied",
				RedlineReason:  "secret_or_external_upload",
				Action:         browserAct,
				Reason:         "browser upload targets a secret, protected, or out-of-workspace path and is denied inside workflow",
			}
		}
		if dec, checked := tryLease(); checked {
			if dec.Allowed {
				return WorkflowToolDecision{
					Allowed:        true,
					Classification: "lease-authorized",
					LeaseID:        dec.LeaseID,
					Action:         dec.Action,
					Domain:         dec.Domain,
				}
			}
			if dec.RedlineReason == "kill_switch_active" || dec.RedlineReason == "secret_or_external_upload" ||
				dec.RedlineReason == "policy_or_exec_redline" || dec.RedlineReason == "policy_modification" {
				return WorkflowToolDecision{
					Allowed:        false,
					Classification: "denied",
					LeaseID:        dec.LeaseID,
					RedlineReason:  dec.RedlineReason,
					Action:         dec.Action,
					Domain:         dec.Domain,
					Reason:         dec.Reason,
				}
			}
			if scope.SuspendOnRedline || dec.LeaseMatched || dec.RedlineReason != "" {
				return WorkflowToolDecision{
					Allowed:          false,
					RequiresApproval: true,
					Classification:   "approval-required",
					LeaseID:          dec.LeaseID,
					RedlineReason:    dec.RedlineReason,
					Action:           dec.Action,
					Domain:           dec.Domain,
					Reason:           firstNonEmptyStr(dec.Reason, "hoxi_browser action requires explicit Hoxi approval"),
				}
			}
		}
		if scope.SuspendOnRedline {
			return WorkflowToolDecision{
				Allowed:          false,
				RequiresApproval: true,
				Classification:   "approval-required",
				Action:           browserAct,
				Reason:           "hoxi_browser write action requires explicit Hoxi approval",
			}
		}
		return WorkflowToolDecision{
			Allowed:        false,
			Classification: "denied",
			Reason:         "hoxi_browser inside run_workflow only permits read-only actions (snapshot, screenshot, diagnostics, wait, network, downloads, locate)",
		}
	}

	if meta.DestructiveHint || isWorkflowHardDeniedTool(meta, args) {
		if dec, checked := tryLease(); checked {
			if dec.Allowed {
				return WorkflowToolDecision{
					Allowed:        true,
					Classification: "lease-authorized",
					LeaseID:        dec.LeaseID,
					Action:         dec.Action,
					Domain:         dec.Domain,
				}
			}
			if dec.RedlineReason == "kill_switch_active" {
				return WorkflowToolDecision{
					Allowed:        false,
					Classification: "denied",
					RedlineReason:  dec.RedlineReason,
					Reason:         dec.Reason,
				}
			}
			if scope.SuspendOnRedline && !readOnlySession && policyMode != ApprovalModeUnattended {
				return WorkflowToolDecision{
					Allowed:          false,
					RequiresApproval: true,
					Classification:   "approval-required",
					LeaseID:          dec.LeaseID,
					RedlineReason:    dec.RedlineReason,
					Action:           dec.Action,
					Domain:           dec.Domain,
					Reason:           firstNonEmptyStr(dec.Reason, "high-risk tool "+toolName+" requires explicit Hoxi approval"),
				}
			}
		}
		if scope.SuspendOnRedline && !readOnlySession && policyMode != ApprovalModeUnattended {
			_, redline := ClassifyAutonomyHardRedline(toolName, lowerName, args, meta.DestructiveHint)
			return WorkflowToolDecision{
				Allowed:          false,
				RequiresApproval: true,
				Classification:   "approval-required",
				RedlineReason:    firstNonEmptyStr(redline, "high_risk_operation"),
				Action:           lowerName,
				Reason:           "high-risk tool " + toolName + " requires explicit Hoxi approval before executing in workflow",
			}
		}
		return WorkflowToolDecision{
			Allowed:        false,
			Classification: "denied",
			Reason:         "tool " + toolName + " is a high-risk/publish/destructive write and cannot bypass Hoxi approval inside a workflow; invoke it directly outside run_workflow to request approval",
		}
	}

	// 1. Read-only MCP tools require an explicit MCP readOnlyHint annotation.
	// Never auto-allow unknown tools by name prefix/suffix heuristic (AGENTS.md).
	if meta.ReadOnlyHint {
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

	// 2b. Signed Scoped Autonomy Policy Lease for explicit non-destructive writes.
	if dec, checked := tryLease(); checked {
		if dec.Allowed {
			return WorkflowToolDecision{
				Allowed:        true,
				Classification: "lease-authorized",
				LeaseID:        dec.LeaseID,
				Action:         dec.Action,
				Domain:         dec.Domain,
			}
		}
		if dec.RedlineReason == "kill_switch_active" {
			return WorkflowToolDecision{
				Allowed:        false,
				Classification: "denied",
				RedlineReason:  dec.RedlineReason,
				Reason:         dec.Reason,
			}
		}
	}

	// 3. Explicit session "always" grant (non-unattended, non-destructive).
	// Matches exact tool grants, per-tool workflow grants, and cross-runtime
	// MCP server grants recorded when the user approved that MCP server in this
	// session (high-risk publish/delete/billing/exec tools were already hard-denied above).
	if policyMode != ApprovalModeUnattended && s.hasWorkflowSessionGrant(sessionID, meta, args) {
		return WorkflowToolDecision{Allowed: true, Classification: "session-authorized"}
	}

	// 4. Non-destructive remote draft tools (e.g. *_save_draft, *_create_draft)
	// when running under an interactive approval policy (not manual/unattended).
	if isWorkflowSafeDraftToolName(lowerName) && policyMode != ApprovalModeUnattended && policyMode != ApprovalModeManual {
		return WorkflowToolDecision{Allowed: true, Classification: "draft-authorized"}
	}

	if policyMode == ApprovalModeUnattended {
		return WorkflowToolDecision{
			Allowed:        false,
			Classification: "denied",
			Reason:         "mutating tool " + toolName + " is denied in unattended mode inside workflow",
		}
	}

	return WorkflowToolDecision{
		Allowed:          false,
		RequiresApproval: true,
		Classification:   "approval-required",
		Action:           lowerName,
		Reason:           "write tool " + toolName + " requires explicit Hoxi approval before running inside a workflow",
	}
}

func isWorkflowNeverExecTool(lowerName string) bool {
	switch lowerName {
	case "run_command", "bash", "shell", "exec", "terminal", "computer", "hoxi_computer",
		"hoxi_schedule", "autonomy_lease", "autonomy_kill_switch", "approval_policy",
		"hoxi_app_ask":
		return true
	}
	return false
}

func isHoxiBrowserUploadSecret(s *Service, sessionID, dir string, args map[string]any) bool {
	if s == nil || !isHoxiBrowserUploadCall(BuiltInBrowserMCPToolName, args) {
		return false
	}
	_, _, destructive, externalDir := s.inspectHookToolRiskIn(sessionID, BuiltInBrowserMCPToolName, dir, args)
	return destructive || externalDir
}

func workflowToolGrantKey(server, toolName string) string {
	srv := strings.ToLower(strings.TrimSpace(server))
	tn := strings.ToLower(strings.TrimSpace(toolName))
	if srv != "" {
		return "tool:workflow:" + srv + ":" + tn
	}
	return "tool:workflow:" + tn
}

func (s *Service) hasWorkflowSessionGrant(sessionID string, meta WorkflowToolMetadata, args map[string]any) bool {
	if s == nil || s.gate == nil {
		return false
	}
	sid := strings.TrimSpace(sessionID)
	toolName := strings.TrimSpace(meta.Name)
	if sid == "" || toolName == "" {
		return false
	}
	if s.gate.hasToolAlways(sid, hookToolGrantKey(toolName, args)) {
		return true
	}
	if s.gate.hasToolAlways(sid, workflowToolGrantKey(meta.Server, toolName)) {
		return true
	}
	if meta.Server != "" && s.gate.hasToolAlways(sid, workflowToolGrantKey("", toolName)) {
		return true
	}
	srv := strings.ToLower(strings.TrimSpace(meta.Server))
	if srv == "" || srv == "hoxi" ||
		srv == BuiltInBrowserMCPServerName || srv == "hoxi_browser" ||
		srv == BuiltInComputerMCPServerName || srv == "hoxi_computer" ||
		srv == BuiltInWorkflowMCPServerName || srv == "hoxi_workflow" ||
		srv == BuiltInMediaMCPServerName || srv == "hoxi_media" ||
		strings.ContainsAny(srv, " \t\r\n/\\") {
		return false
	}
	serverCandidates := []string{srv}
	if alt := strings.ReplaceAll(srv, "-", "_"); alt != srv {
		serverCandidates = append(serverCandidates, alt)
	}
	if alt := strings.ReplaceAll(srv, "_", "-"); alt != srv {
		serverCandidates = append(serverCandidates, alt)
	}
	for _, cand := range serverCandidates {
		for _, key := range []string{
			"tool:call_mcp_tool:server:" + cand,
			"tool:mcp:server:" + cand,
			"tool:mcp_call_tool:server:" + cand,
		} {
			if s.gate.hasToolAlways(sid, key) {
				return true
			}
		}
	}
	return false
}

// ExternalCLIWorkflowApprovalMaxWait bounds a single interactive workflow tool
// approval wait for external CLI runtimes (e.g. Antigravity's 5m MCP timeout)
// so Hoxi cleanly cancels the pending dialog and returns structured progress
// before the external client aborts the RPC.
const ExternalCLIWorkflowApprovalMaxWait = 240 * time.Second

// WorkflowApprovalOutcome captures the verdict of an interactive workflow tool
// approval prompt, including whether the prompt ended because the wait limit
// expired before the user replied.
type WorkflowApprovalOutcome struct {
	Approved       bool
	SessionGranted bool
	TimedOut       bool
	Reason         string
}

// RequestWorkflowToolApproval routes a non-destructive, approval-required
// workflow tool call through Hoxi's unified interactive approval dialog.
// High-risk/publish/delete/billing/exec tools are never eligible and fail
// closed immediately without prompting.
func (s *Service) RequestWorkflowToolApproval(
	ctx context.Context,
	sessionID, runtimeName, mode, messageID string,
	meta WorkflowToolMetadata,
	args map[string]any,
) (approved bool, sessionGranted bool, reason string) {
	out := s.RequestWorkflowToolApprovalWithTimeout(ctx, sessionID, runtimeName, mode, messageID, meta, args, 0)
	return out.Approved, out.SessionGranted, out.Reason
}

// RequestWorkflowToolApprovalWithTimeout behaves like RequestWorkflowToolApproval
// while optionally capping how long Hoxi waits for the user's reply (when
// maxWait > 0). If the wait cap expires, Hoxi cancels the pending approval
// cleanly and reports TimedOut=true.
func (s *Service) RequestWorkflowToolApprovalWithTimeout(
	ctx context.Context,
	sessionID, runtimeName, mode, messageID string,
	meta WorkflowToolMetadata,
	args map[string]any,
	maxWait time.Duration,
) WorkflowApprovalOutcome {
	return s.RequestWorkflowToolApprovalWithScope(ctx, sessionID, runtimeName, mode, messageID, meta, args, WorkflowScopeContext{}, maxWait)
}

func (s *Service) RequestWorkflowToolApprovalWithScope(
	ctx context.Context,
	sessionID, runtimeName, mode, messageID string,
	meta WorkflowToolMetadata,
	args map[string]any,
	scope WorkflowScopeContext,
	maxWait time.Duration,
) WorkflowApprovalOutcome {
	scope.ConsumeLease = false
	decision := s.EvaluateWorkflowToolCallWithContext(sessionID, mode, meta, args, scope)
	if decision.Allowed {
		return WorkflowApprovalOutcome{Approved: true}
	}
	if !decision.RequiresApproval {
		return WorkflowApprovalOutcome{Reason: decision.Reason}
	}
	sid := strings.TrimSpace(sessionID)
	rec, ok := s.effectiveSessionRecord(sid)
	if !ok && s.store != nil {
		rec, ok = s.store.Meta(sid)
	}
	if !ok {
		return WorkflowApprovalOutcome{Reason: "Hoxi session no longer exists"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/api/hoxi/workflow/mcp", nil)
	if err != nil {
		return WorkflowApprovalOutcome{Reason: err.Error()}
	}
	toolName := strings.TrimSpace(meta.Name)
	serverName := strings.TrimSpace(meta.Server)
	cred := hookCredential{
		runtime:   firstNonEmptyStr(strings.TrimSpace(runtimeName), strings.TrimSpace(rec.Runtime)),
		sessionID: sid,
		messageID: strings.TrimSpace(messageID),
		waitLimit: maxWait,
	}
	id := runnerPermissionID + randomHex(12)
	pretty, _ := json.MarshalIndent(args, "", "  ")
	desc := "hoxi_run_workflow batch tool (this workflow run): " + toolName
	if serverName != "" {
		desc += " (" + serverName + ")"
	}
	permMeta := map[string]interface{}{
		"tool":        toolName,
		"server":      serverName,
		"workflow":    true,
		"args":        string(pretty),
		"description": redactApprovalText(desc, 200),
		"source":      firstNonEmptyStr(cred.runtime, string(RuntimeNative)),
	}
	if wt := strings.TrimSpace(rec.WorktreePath); wt != "" {
		permMeta["cwd"] = wt
	}
	if extID := strings.TrimSpace(rec.ExternalID); extID != "" {
		permMeta["externalID"] = extID
	}
	permReq := map[string]interface{}{
		"id":         id,
		"sessionID":  sid,
		"permission": "tool",
		"patterns":   []string{toolName},
		"metadata":   permMeta,
		"always":     []string{toolName},
		"tool": map[string]interface{}{
			"messageID": cred.messageID,
		},
	}
	answer := s.awaitReply(req, cred, id, permReq)
	switch answer.Reply {
	case "always":
		grantKey := workflowToolGrantKey(serverName, toolName)
		pattern := "workflow: " + toolName
		if serverName != "" {
			pattern = "workflow (" + serverName + "): " + toolName
		}
		s.gate.addToolAlways(sid, grantKey, toolName, redactApprovalText(pattern, 200), answer.Source)
		return WorkflowApprovalOutcome{Approved: true, SessionGranted: true}
	case "once":
		return WorkflowApprovalOutcome{Approved: true}
	default:
		if answer.Source == approvalSourceTimeout {
			msg := "approval timed out waiting for user decision on workflow tool " + toolName
			if extra := strings.TrimSpace(answer.Message); extra != "" {
				msg += " (" + extra + ")"
			}
			return WorkflowApprovalOutcome{TimedOut: true, Reason: msg}
		}
		msg := "The user rejected workflow tool " + toolName + " in Hoxi"
		if extra := strings.TrimSpace(answer.Message); extra != "" {
			msg += ": " + extra
		}
		return WorkflowApprovalOutcome{Reason: msg}
	}
}

// FilterWorkflowAllowedTools returns the subset of discovered session tools
// permitted for call_tool() without further interactive prompting.
func (s *Service) FilterWorkflowAllowedTools(
	sessionID, mode string,
	catalog []WorkflowToolMetadata,
) []WorkflowToolMetadata {
	return s.FilterWorkflowAllowedToolsWithScope(sessionID, mode, catalog, WorkflowScopeContext{})
}

// FilterWorkflowAllowedToolsWithScope returns the subset of discovered session
// tools permitted for call_tool() under the effective autonomy scope (without
// consuming lease quota).
func (s *Service) FilterWorkflowAllowedToolsWithScope(
	sessionID, mode string,
	catalog []WorkflowToolMetadata,
	scope WorkflowScopeContext,
) []WorkflowToolMetadata {
	if s == nil || len(catalog) == 0 {
		return nil
	}
	scope.ConsumeLease = false
	out := make([]WorkflowToolMetadata, 0, len(catalog))
	for _, item := range catalog {
		probeArgs := map[string]any(nil)
		if strings.EqualFold(strings.TrimSpace(item.Name), BuiltInBrowserMCPToolName) {
			probeArgs = map[string]any{"action": "snapshot"}
		}
		if s.EvaluateWorkflowToolCallWithContext(sessionID, mode, item, probeArgs, scope).Allowed {
			out = append(out, item)
		}
	}
	return out
}

// FilterWorkflowApprovalGatedTools returns non-destructive discovered session
// tools that may run inside hoxi_run_workflow once the user approves them via
// Hoxi's unified approval gate (never including publish/delete/billing/exec).
func (s *Service) FilterWorkflowApprovalGatedTools(
	sessionID, mode string,
	catalog []WorkflowToolMetadata,
) []WorkflowToolMetadata {
	if s == nil || len(catalog) == 0 {
		return nil
	}
	out := make([]WorkflowToolMetadata, 0, len(catalog))
	for _, item := range catalog {
		if strings.EqualFold(strings.TrimSpace(item.Name), BuiltInBrowserMCPToolName) {
			continue
		}
		d := s.EvaluateWorkflowToolCall(sessionID, mode, item, nil)
		if !d.Allowed && d.RequiresApproval {
			out = append(out, item)
		}
	}
	return out
}
