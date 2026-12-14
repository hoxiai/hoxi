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
