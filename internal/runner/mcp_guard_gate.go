package runner

import (
	"context"
	"fmt"
	"strings"
)

const mcpGuardPermissionName = "hoxi_mcp_guard"

// enforceMCPGuard checks whether the target MCP server has unreviewed tool
// definition mutations. When interactive desktop approval is available, it
// pauses the tool call and presents a desktop-only review card (never
// auto-approved in auto/trusted modes, never answerable over a remote tunnel)
// so the user can inspect the diff and accept the updated definitions inline.
func (s *Service) enforceMCPGuard(
	ctx context.Context,
	cred hookCredential,
	rec SessionRecord,
	args map[string]interface{},
	callID string,
) error {
	server := foldedStringArg(args, "server")
	tool := foldedStringArg(args, "tool")
	dir := firstNonEmptyStr(rec.WorktreePath, rec.ProjectDir)
	dec := s.checkMCPGuardDecision(rec.ID, dir, server, tool)
	if !dec.Blocked {
		return nil
	}
	if !dec.CanApprove {
		return fmt.Errorf("%s", dec.Reason)
	}
	return s.gateMCPGuardApproval(ctx, cred, rec, dir, server, tool, callID, dec)
}

func (s *Service) gateMCPGuardApproval(
	ctx context.Context,
	cred hookCredential,
	rec SessionRecord,
	dir, server, tool, callID string,
	dec MCPGuardDecision,
) error {
	displayServer := firstNonEmptyStr(dec.DisplayServer, strings.TrimSpace(server))
	summary := fmt.Sprintf(
		"MCP server %q tool definitions changed (%d modified, %d added)",
		displayServer, dec.ChangedCount, dec.AddedCount,
	)
	meta := map[string]interface{}{
		"tool":                 mcpGuardPermissionName,
		"mcpGuardServerKey":    dec.ServerKey,
		"mcpGuardServer":       displayServer,
		"mcpGuardTool":         strings.TrimSpace(tool),
		"mcpGuardChangedCount": dec.ChangedCount,
		"mcpGuardAddedCount":   dec.AddedCount,
		"mcpGuardRemovedCount": dec.RemovedCount,
		"mcpGuardChanges":      dec.Changes,
		"description":          summary,
		"source":               firstNonEmptyStr(cred.runtime, string(RuntimeNative)),
		"destructive":          true,
		"desktopOnly":          true,
	}
	if dir != "" {
		meta["cwd"] = dir
	}

	nonce := randomHex(12)
	if nonce == "" {
		return fmt.Errorf("%s", dec.Reason)
	}
	id := desktopApprovalPrefix + nonce
	permReq := map[string]interface{}{
		"id":         id,
		"sessionID":  cred.sessionID,
		"directory":  dir,
		"permission": mcpGuardPermissionName,
		"patterns":   []string{displayServer},
		"always":     []string{},
		"metadata":   meta,
		"tool": map[string]interface{}{
			"messageID": cred.messageID,
			"callID":    callID,
		},
	}

	if s.ApprovalPolicy().Mode == ApprovalModeUnattended {
		s.recordUnattendedDeny(cred, permReq, unattendedCategoryTool)
		return fmt.Errorf("%s", dec.Reason)
	}

	answer := s.awaitPermissionReply(ctx, cred, id, permReq)
	if answer.Reply != "once" || answer.Source != "desktop" {
		if msg := strings.TrimSpace(answer.Message); msg != "" && answer.Source == "desktop" {
			return fmt.Errorf("%s (rejected: %s)", dec.Reason, msg)
		}
		return fmt.Errorf("%s", dec.Reason)
	}

	if cur := s.checkMCPGuardDecision(rec.ID, dir, server, tool); cur.Blocked {
		if err := s.acceptMCPGuardAlert(cur.ServerKey); err != nil {
			return fmt.Errorf("failed to accept MCP tool updates for %q: %w", displayServer, err)
		}
	}
	if recheck := s.checkMCPGuardDecision(rec.ID, dir, server, tool); recheck.Blocked {
		return fmt.Errorf("%s", recheck.Reason)
	}
	return nil
}

// ResolvePendingMCPGuardApprovals unblocks any waiting desktop-only
// hoxi_mcp_guard approvals for serverKey after the user accepts or resets that
// server's alert in Settings -> Extensions.
func (s *Service) ResolvePendingMCPGuardApprovals(serverKey string, accepted bool) {
	if s == nil || s.gate == nil {
		return
	}
	want := strings.ToLower(strings.TrimSpace(serverKey))
	if want == "" {
		return
	}
	s.gate.mu.Lock()
	defer s.gate.mu.Unlock()
	for _, pa := range s.gate.pending {
		if pa == nil || permissionName(pa.req) != mcpGuardPermissionName {
			continue
		}
		metaKey := strings.ToLower(strings.TrimSpace(firstString(itemMetadata(pa.req)["mcpGuardServerKey"])))
		if metaKey == want {
			if !accepted {
				pa.tryReplyLocked(approvalReply{Reply: "reject", Source: "desktop", Message: "MCP baseline reset"})
				continue
			}
			pa.tryReplyLocked(approvalReply{
				Reply:   "once",
				Source:  "desktop",
				Message: "accepted in Settings -> Extensions",
			})
		}
	}
}
