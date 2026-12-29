package runner

import "strings"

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

func isWorkflowReadOnlyActionCall(lowerName string, args map[string]any) bool {
	if lowerName == BuiltInBrowserMCPToolName {
		return isWorkflowReadOnlyBrowserAction(args)
	}
	if lowerName == "1688_catalog_publish" {
		if args == nil || hasFoldedKeyCollision(args, "action") {
			return false
		}
		switch strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action"))) {
		case "health", "status", "verify":
			return true
		}
	}
	return false
}

func isWorkflowHardDeniedTool(lowerName string, args map[string]any) bool {
	if isWorkflowReadOnlyActionCall(lowerName, args) {
		return false
	}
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
	if isWorkflowHardDeniedTool(lowerName, nil) {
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
