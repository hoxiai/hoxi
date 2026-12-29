package runner

import "strings"

func isWorkflowReadOnlyBrowserAction(args map[string]any) bool {
	if args == nil || hasFoldedKeyCollision(args, "action") {
		return false
	}
	act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
	switch act {
	case "snapshot", "screenshot", "diagnostics", "wait", "network", "downloads", "locate":
		return true
	default:
		return false
	}
}

func isWorkflowReadOnlyActionCall(meta WorkflowToolMetadata, args map[string]any) bool {
	lowerName := strings.ToLower(strings.TrimSpace(meta.Name))
	if lowerName == BuiltInBrowserMCPToolName {
		return isWorkflowReadOnlyBrowserAction(args)
	}
	if args == nil || hasFoldedKeyCollision(args, "action") {
		return false
	}
	act := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action")))
	if act == "" {
		return false
	}
	// Never exempt exec/secret/sql/delete tools or spend/high-risk payloads.
	if isWorkflowNeverExecTool(lowerName) ||
		hasToolVerbToken(lowerName, "secret") || hasToolVerbToken(lowerName, "credential") ||
		hasToolVerbToken(lowerName, "token") || hasToolVerbToken(lowerName, "password") ||
		hasToolVerbToken(lowerName, "api_key") || hasToolVerbToken(lowerName, "sql") ||
		hasToolVerbToken(lowerName, "delete") {
		return false
	}
	for _, k := range []string{"spend", "adSpend", "ad_spend", "budget", "paymentAmount", "chargeAmount", "amountCents"} {
		if hasFoldedKeyCollision(args, k) {
			return false
		}
		if raw, ok := foldedArg(args, k); ok && isPositiveNumericValue(raw) {
			return false
		}
	}
	for _, rk := range []string{"risk", "riskLevel", "risk_level"} {
		if hasFoldedKeyCollision(args, rk) {
			return false
		}
	}
	if risk := strings.ToLower(strings.TrimSpace(foldedStringArg(args, "risk", "riskLevel", "risk_level"))); risk == "high" || risk == "critical" {
		return false
	}
	// 1. Explicit MCP tool metadata declaring read-only sub-actions (tightly allowlisted).
	if len(meta.ReadOnlyActions) > 0 {
		for _, allowedAct := range meta.ReadOnlyActions {
			if norm := strings.ToLower(strings.TrimSpace(allowedAct)); norm != "" && norm == act {
				switch norm {
				case "health", "status", "verify", "list", "get", "list_drafts", "get_draft":
					return true
				}
			}
		}
	}
	// 2. Local Work App servers (work-local-*) support standard preflight read-only actions
	//    (health/status/verify) generically across multi-action tools.
	if meta.IsLocalWorkServer && !meta.DestructiveHint {
		switch act {
		case "health", "status", "verify":
			return true
		}
	}
	return false
}

func isWorkflowHardDeniedTool(meta WorkflowToolMetadata, args map[string]any) bool {
	if isWorkflowReadOnlyActionCall(meta, args) {
		return false
	}
	lowerName := strings.ToLower(strings.TrimSpace(meta.Name))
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
		"cancel", "void", "fulfill", "ship", "capture", "settle", "dispute",
		"ban", "suspend", "terminate", "deactivate", "archive", "rollback", "reset", "migrate",
		"sql", "webhook", "api_key", "token", "secret", "credential", "password",
		"status_set", "set_status", "status_batch_set",
	} {
		if hasToolVerbToken(lowerName, token) {
			return true
		}
	}
	return false
}

func isWorkflowSafeDraftToolName(lowerName string) bool {
	if isWorkflowHardDeniedTool(WorkflowToolMetadata{Name: lowerName}, nil) {
		return false
	}
	return strings.HasSuffix(lowerName, "_save_draft") ||
		strings.HasSuffix(lowerName, "_create_draft") ||
		strings.HasSuffix(lowerName, "_update_draft") ||
		strings.Contains(lowerName, "_draft_save") ||
		strings.Contains(lowerName, "_draft_create") ||
		strings.Contains(lowerName, "_draft_upsert") ||
		strings.HasSuffix(lowerName, "_changeset_save") ||
		strings.HasSuffix(lowerName, "_translation_propose") ||
		strings.HasSuffix(lowerName, "_propose_batch") ||
		strings.HasSuffix(lowerName, "_private_build") ||
		strings.HasSuffix(lowerName, "_private_verify") ||
		strings.HasSuffix(lowerName, "_private_preview") ||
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
