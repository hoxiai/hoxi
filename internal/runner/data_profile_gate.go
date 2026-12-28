package runner

import (
	"strings"

	datapolicy "github.com/hoxiai/hoxi/internal/dataprofiles/policy"
)

// DataProfileSafetyChecker optionally verifies whether a named profile is marked
// ReadOnly in the host dataprofiles store.
type DataProfileSafetyChecker func(profileID string) (kind string, readOnly bool, exists bool)

// DataProfileTierChecker reports the environment tier ("standard" | "production")
// of a named host dataprofile so production SSH targets always ask explicitly.
type DataProfileTierChecker func(profileID string) (tier string, exists bool)

// MCPGuardChecker reports whether a named MCP server has unreviewed tool
// definition changes that must block calls until accepted on desktop.
type MCPGuardChecker func(serverID, toolName string) (blocked bool, reason string)

// MCPGuardChangePreview is a compact JSON-serializable summary of one changed,
// added, or removed MCP tool shown inside a desktop approval card.
type MCPGuardChangePreview struct {
	ToolName       string `json:"toolName"`
	Kind           string `json:"kind"`
	SchemaChanged  bool   `json:"schemaChanged,omitempty"`
	OldDescription string `json:"oldDescription,omitempty"`
	NewDescription string `json:"newDescription,omitempty"`
}

// MCPGuardDecision describes whether an MCP tool call is currently blocked by
// an unreviewed tool-definition change and whether a desktop human can accept
// the pending snapshot inline.
type MCPGuardDecision struct {
	Blocked       bool
	CanApprove    bool
	ServerKey     string
	DisplayServer string
	Reason        string
	ChangedCount  int
	AddedCount    int
	RemovedCount  int
	Changes       []MCPGuardChangePreview
}

// MCPGuardGateChecker evaluates a session-scoped MCP call against the rug-pull guard.
type MCPGuardGateChecker func(sessionID, directory, serverID, toolName string) MCPGuardDecision

// MCPGuardAccepter promotes the pending tool snapshot for serverKey into the
// persisted baseline after explicit desktop human approval.
type MCPGuardAccepter func(serverKey string) error

// SetDataProfileSafetyChecker attaches a read-only profile metadata lookup callback.
func (s *Service) SetDataProfileSafetyChecker(fn DataProfileSafetyChecker) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.dataProfileChecker = fn
	s.mu.Unlock()
}

// SetDataProfileTierChecker attaches a profile tier lookup callback.
func (s *Service) SetDataProfileTierChecker(fn DataProfileTierChecker) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.dataProfileTierChecker = fn
	s.mu.Unlock()
}

// SetMCPGuardChecker attaches the MCP tool rug-pull guard checker.
func (s *Service) SetMCPGuardChecker(fn MCPGuardChecker) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.mcpGuardChecker = fn
	s.mu.Unlock()
}

// SetMCPGuardGate attaches the structured session-aware MCP guard checker and
// desktop-only baseline acceptance callback.
func (s *Service) SetMCPGuardGate(check MCPGuardGateChecker, accept MCPGuardAccepter) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.mcpGuardGateCheck = check
	s.mcpGuardAccept = accept
	s.mu.Unlock()
}

func (s *Service) checkMCPGuard(serverID, toolName string) (bool, string) {
	if s == nil || strings.TrimSpace(serverID) == "" {
		return false, ""
	}
	s.mu.Lock()
	checker := s.mcpGuardChecker
	s.mu.Unlock()
	if checker == nil {
		return false, ""
	}
	return checker(strings.TrimSpace(serverID), strings.TrimSpace(toolName))
}

func (s *Service) checkMCPGuardDecision(sessionID, directory, serverID, toolName string) MCPGuardDecision {
	srv := strings.TrimSpace(serverID)
	if s == nil || srv == "" {
		return MCPGuardDecision{}
	}
	s.mu.Lock()
	gateCheck := s.mcpGuardGateCheck
	legacyCheck := s.mcpGuardChecker
	canAccept := s.mcpGuardAccept != nil
	s.mu.Unlock()
	if gateCheck != nil {
		dec := gateCheck(strings.TrimSpace(sessionID), strings.TrimSpace(directory), srv, strings.TrimSpace(toolName))
		if !canAccept {
			dec.CanApprove = false
		}
		return dec
	}
	if legacyCheck == nil {
		return MCPGuardDecision{}
	}
	blocked, reason := legacyCheck(srv, strings.TrimSpace(toolName))
	if !blocked {
		return MCPGuardDecision{}
	}
	return MCPGuardDecision{
		Blocked:       true,
		CanApprove:    false,
		ServerKey:     strings.ToLower(srv),
		DisplayServer: srv,
		Reason:        reason,
	}
}

func (s *Service) acceptMCPGuardAlert(serverKey string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	accept := s.mcpGuardAccept
	s.mu.Unlock()
	if accept == nil {
		return nil
	}
	return accept(strings.TrimSpace(serverKey))
}

func (s *Service) isProductionSSHProfile(profileID string) bool {
	if s == nil || strings.TrimSpace(profileID) == "" {
		return false
	}
	s.mu.Lock()
	checker := s.dataProfileTierChecker
	s.mu.Unlock()
	if checker == nil {
		return false
	}
	tier, exists := checker(strings.TrimSpace(profileID))
	return exists && strings.EqualFold(strings.TrimSpace(tier), datapolicy.TierProduction)
}

func (s *Service) isSafeReadOnlySSHProfileCall(profileID, command string) bool {
	if ok, _ := datapolicy.IsReadOnlySSHCommand(command); !ok {
		return false
	}
	if s == nil {
		return false
	}
	s.mu.Lock()
	checker := s.dataProfileChecker
	s.mu.Unlock()
	if checker == nil {
		return false
	}
	if s.isProductionSSHProfile(profileID) {
		return false
	}
	kind, ro, exists := checker(strings.TrimSpace(profileID))
	return exists && ro && kind == datapolicy.KindSSH
}

func (s *Service) isSafeReadOnlySSHFileCall(profileID, remotePath string) bool {
	if ok, _ := datapolicy.IsSafeSSHReadPath(remotePath); !ok {
		return false
	}
	if s == nil {
		return false
	}
	s.mu.Lock()
	checker := s.dataProfileChecker
	s.mu.Unlock()
	if checker == nil || s.isProductionSSHProfile(profileID) {
		return false
	}
	kind, ro, exists := checker(strings.TrimSpace(profileID))
	return exists && ro && kind == datapolicy.KindSSH
}

func (s *Service) isProductionSSHDataCall(tool string, args map[string]interface{}) bool {
	return strings.EqualFold(tool, "hoxi_data") && s.isProductionSSHProfile(foldedStringArg(args, "profile"))
}

// evaluateDataOrRemoteToolCall determines whether a hoxi_data / hoxi_remote call
// can be auto-allowed or must prompt explicitly (always forcing ask for production SSH).
func (s *Service) evaluateDataOrRemoteToolCall(lowerTool string, args map[string]interface{}, reqForceAsk bool) (autoAllowed bool, forceAsk bool) {
	act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
	prodSSH := lowerTool == "hoxi_data" && s.isProductionSSHProfile(foldedStringArg(args, "profile"))
	if !reqForceAsk {
		mode := s.ApprovalPolicy().Mode
		if act == "list" || act == "ssh_list_forwards" || (act == "test" && !prodSSH && mode != ApprovalModeManual) {
			return true, false
		}
		if lowerTool == "hoxi_data" && (mode == ApprovalModeAuto || mode == ApprovalModeTrusted) {
			switch act {
			case "http_request":
				if datapolicy.IsReadOnlyHTTPMethod(foldedStringArg(args, "method"), false) {
					return true, false
				}
			case "sql_query":
				if ro, _ := datapolicy.IsReadOnlySQL(foldedStringArg(args, "query")); ro {
					return true, false
				}
			case "ssh_exec":
				if s.isSafeReadOnlySSHProfileCall(foldedStringArg(args, "profile"), foldedStringArg(args, "command")) {
					return true, false
				}
			case "ssh_read_file":
				if s.isSafeReadOnlySSHFileCall(foldedStringArg(args, "profile"), foldedStringArg(args, "path")) {
					return true, false
				}
			}
		}
	}
	return false, reqForceAsk || prodSSH
}
