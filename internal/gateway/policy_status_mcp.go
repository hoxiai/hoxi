package gateway

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/hoxiai/hoxi/internal/runner"
)

func policyStatusMCPToolDefinition() map[string]any {
	return map[string]any{
		"name": runner.BuiltInPolicyStatusMCPToolName,
		"description": "Read-only preflight inspection of the active desktop-signed Scoped Autonomy Policy Lease for an (appId, storeId) pair. " +
			"Returns sanitized lease status (hasActiveLease, leaseId, expiresAt, allowedScopes, allowedDomains, remainingDailyQuota, browserAutoSubmitAuthorized, killSwitchEngaged) without ever exposing secrets, tokens, or signing keys. " +
			"In a Work App session, appId and storeId default to the session's bound app and store when omitted.",
		"annotations": map[string]any{
			"readOnlyHint":    true,
			"destructiveHint": false,
			"idempotentHint":  true,
			"openWorldHint":   false,
		},
		"inputSchema": map[string]any{
			"type": "object",
			"properties": map[string]any{
				"appId": map[string]any{
					"type":        "string",
					"description": "Optional Work App ID (defaults to the session's bound appId when omitted)",
				},
				"storeId": map[string]any{
					"type":        "string",
					"description": "Optional Store ID (defaults to the session's bound storeId when omitted)",
				},
			},
		},
	}
}

func (g *Gateway) executePolicyStatusMCPTool(
	_ *http.Request,
	grant *workflowMCPGrant,
	key [sha256.Size]byte,
	rawArgs json.RawMessage,
) (any, *hostMCPError) {
	if _, active := g.lookupWorkflowMCPGrant(key); !active {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "workflow MCP session is no longer active"}, true), nil
	}
	if g == nil || g.runner == nil {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "Hoxi runner service is unavailable"}, true), nil
	}

	var params struct {
		AppID   string `json:"appId"`
		StoreID string `json:"storeId"`
	}
	if len(bytes.TrimSpace(rawArgs)) > 0 {
		if err := json.Unmarshal(rawArgs, &params); err != nil {
			return workflowMCPTextResult(map[string]any{"ok": false, "error": "invalid hoxi_policy_status arguments"}, true), nil
		}
	}

	reqAppID := strings.TrimSpace(params.AppID)
	reqStoreID := strings.TrimSpace(params.StoreID)
	if reqAppID != "" && !runner.IsValidAutonomyScopeID(reqAppID) {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "invalid appId"}, true), nil
	}
	if reqStoreID != "" && !runner.IsValidAutonomyScopeID(reqStoreID) {
		return workflowMCPTextResult(map[string]any{"ok": false, "error": "invalid storeId"}, true), nil
	}

	boundApp, boundStore, boundLease, bound := g.resolveAuthoritativeSessionScope(grant)
	var effAppID, effStoreID, effLeaseID string
	if bound {
		if reqAppID != "" && !strings.EqualFold(reqAppID, boundApp) {
			return workflowMCPTextResult(map[string]any{
				"ok":     false,
				"denied": true,
				"error":  fmt.Sprintf("appId %q conflicts with session autonomy scope %q", reqAppID, boundApp),
			}, true), nil
		}
		if reqStoreID != "" && !strings.EqualFold(reqStoreID, boundStore) {
			return workflowMCPTextResult(map[string]any{
				"ok":     false,
				"denied": true,
				"error":  fmt.Sprintf("storeId %q conflicts with session autonomy scope %q", reqStoreID, boundStore),
			}, true), nil
		}
		effAppID = boundApp
		effStoreID = boundStore
		effLeaseID = boundLease
	} else {
		effAppID = reqAppID
		effStoreID = reqStoreID
	}

	st := g.runner.AutonomyPolicyStatus(effAppID, effStoreID, effLeaseID)
	recovery := g.DurableWorkflowStore().RecoveryMetadata(grant.sessionID)
	payload := map[string]any{
		"ok":                          true,
		"appId":                       st.AppID,
		"storeId":                     st.StoreID,
		"hasActiveLease":              st.HasActiveLease,
		"leaseId":                     st.LeaseID,
		"expiresAt":                   st.ExpiresAt,
		"allowedScopes":               st.AllowedScopes,
		"allowedDomains":              st.AllowedDomains,
		"remainingDailyQuota":         st.RemainingDailyQuota,
		"browserAutoSubmitAuthorized": st.BrowserAutoSubmitAuthorized,
		"killSwitchEngaged":           st.KillSwitchEngaged,
		"resumableRunIds":             recovery.ResumableRunIDs,
	}
	if len(recovery.ResumableRunIDs) > 0 || recovery.RecoveredAt > 0 {
		payload["recovery"] = recovery
	}
	return workflowMCPTextResult(payload, false), nil
}
