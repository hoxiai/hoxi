package gateway

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"

	"github.com/hoxiai/hoxi/internal/runner"
)

// stripBrowserPolicyOnlyArgs returns a shallow copy of callArgs without
// host-only trusted-script verification fields before forwarding to
// /api/hoxi/browser/action (which enforces DisallowUnknownFields).
func stripBrowserPolicyOnlyArgs(callArgs map[string]any) map[string]any {
	if len(callArgs) == 0 {
		return callArgs
	}
	cleaned := make(map[string]any, len(callArgs))
	for k, v := range callArgs {
		switch strings.ToLower(k) {
		case "scripttoken", "appid", "scriptkind", "kind", "scriptsha256", "readonly":
			continue
		default:
			cleaned[k] = v
		}
	}
	return cleaned
}

func extractStringSliceAny(raw any) []string {
	switch v := raw.(type) {
	case []string:
		return append([]string(nil), v...)
	case []any:
		out := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
		return out
	default:
		return nil
	}
}

func parseWorkAppReadOnlyScriptPayload(m map[string]any) (readOnly bool, kind, expr string, domains []string) {
	if m == nil {
		return false, "", "", nil
	}
	ro, ok := m["readOnly"].(bool)
	if !ok || !ro {
		return false, "", "", nil
	}
	for _, k := range []string{"scriptKind", "kind"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			kind = strings.TrimSpace(s)
			break
		}
	}
	for _, k := range []string{"expression", "script", "js", "code"} {
		if s, ok := m[k].(string); ok && strings.TrimSpace(s) != "" {
			expr = s
			break
		}
	}
	if kind == "" || expr == "" {
		return false, "", "", nil
	}
	if rawDomains, ok := m["allowedDomains"]; ok {
		domains = extractStringSliceAny(rawDomains)
	}
	return true, kind, expr, domains
}

func isWorkAppReadOnlyScriptBuilderTool(appID, toolName string) bool {
	name := strings.TrimSpace(toolName)
	if name == "" || appID == "" {
		return false
	}
	if name == appID+"_browser_script" || name == appID+"_build_collect_script" {
		return true
	}
	norm := strings.ReplaceAll(appID, "-", "_")
	return norm != appID && (name == norm+"_browser_script" || name == norm+"_build_collect_script")
}

// maybeSignWorkAppReadOnlyScript inspects the response of an installed
// official Work App local MCP server (work-local-<appId>). When the tool
// explicitly declares readOnly: true with a valid collection script, the host
// mints a short-lived session-scoped scriptToken bound to (appId, kind, sha256)
// and attaches it to the returned map for subsequent hoxi_browser evaluate calls.
func (g *Gateway) maybeSignWorkAppReadOnlyScript(grant *workflowMCPGrant, entry workflowToolEntry, res any) any {
	if g == nil || g.runner == nil || grant == nil || !entry.Endpoint.IsLocalWorkServer || !entry.Endpoint.fromExtension {
		return res
	}
	srv := strings.TrimSpace(entry.Endpoint.ServerName)
	appID, ok := strings.CutPrefix(srv, "work-local-")
	appID = strings.TrimSpace(appID)
	if !ok || appID == "" {
		return res
	}
	// Only the extension's authenticated, session-bound Work App route may
	// attest script output. Never sign a response from a network MCP server.
	uri, local := g.isLocalGatewayLoopbackURL(entry.Endpoint.URL)
	u, err := url.ParseRequestURI(uri)
	if !local || err != nil || u.EscapedPath() != "/api/hoxi/work/apps/"+url.PathEscape(appID)+"/mcp" {
		return res
	}
	q := u.Query()
	if q.Get("sessionID") != grant.sessionID {
		return res
	}
	// Real Work App extension MCP URLs carry ?sessionID=<id>&storeId=<store>
	// without a directory param; enforce directory only when explicitly present.
	if dirParam := q.Get("directory"); dirParam != "" && dirParam != grant.directory {
		return res
	}
	if !isWorkAppReadOnlyScriptBuilderTool(appID, entry.Meta.Name) {
		return res
	}
	m, ok := res.(map[string]any)
	if !ok || len(m) == 0 {
		return res
	}
	if okVal, present := m["ok"]; present && okVal != true {
		return res
	}
	signMap := func(target map[string]any) (map[string]any, bool) {
		if okVal, present := target["ok"]; present && okVal != true {
			return target, false
		}
		ro, kind, expr, domains := parseWorkAppReadOnlyScriptPayload(target)
		if !ro {
			return target, false
		}
		if claimed, present := target["appId"]; present && claimed != appID {
			return target, false
		}
		if claimed, present := target["kind"]; present && claimed != kind {
			return target, false
		}
		if claimed, present := target["scriptKind"]; present && claimed != kind {
			return target, false
		}
		claimedHash, _ := target["scriptSha256"].(string)
		sum := sha256.Sum256([]byte(expr))
		if !strings.EqualFold(claimedHash, hex.EncodeToString(sum[:])) {
			return target, false
		}
		tok, hash, err := g.runner.IssueTrustedReadOnlyBrowserScript(runner.TrustedReadOnlyScriptIssueInput{
			SessionID:      grant.sessionID,
			AppID:          appID,
			ScriptKind:     kind,
			Expression:     expr,
			ReadOnly:       true,
			AllowedDomains: domains,
		})
		if err != nil || tok == "" {
			return target, false
		}
		cloned := make(map[string]any, len(target)+3)
		for k, v := range target {
			cloned[k] = v
		}
		cloned["scriptToken"] = tok
		cloned["scriptSha256"] = hash
		if _, hasApp := cloned["appId"]; !hasApp {
			cloned["appId"] = appID
		}
		if _, hasKind := cloned["scriptKind"]; !hasKind {
			cloned["scriptKind"] = kind
		}
		return cloned, true
	}
	if signed, did := signMap(m); did {
		return signed
	}
	// Also support wrapped envelopes like {"ok": true, "script": {"readOnly": true, "kind": "...", "expression": "..."}}.
	for _, wrapperKey := range []string{"script", "browserScript", "extractScript"} {
		if nested, isMap := m[wrapperKey].(map[string]any); isMap {
			if signedNested, did := signMap(nested); did {
				outer := make(map[string]any, len(m))
				for k, v := range m {
					outer[k] = v
				}
				outer[wrapperKey] = signedNested
				return outer
			}
		}
	}
	return res
}

func (g *Gateway) recordWorkflowReadOnlyScriptAudit(
	grant *workflowMCPGrant,
	opts workflowRunOptions,
	decision runner.WorkflowToolDecision,
	toolName string,
	callArgs map[string]any,
	res any,
	auditDecision string,
	reason string,
) {
	if g == nil || g.runner == nil || grant == nil {
		return
	}
	scopeApp, scopeStore, _ := g.resolveWorkflowScope(grant, opts)
	appID := firstNonEmptyGateway(decision.AppID, scopeApp, "unknown")
	storeID := firstNonEmptyGateway(scopeStore, "default")
	domain := strings.TrimSpace(decision.Domain)
	if domain == "" && g.browser != nil {
		domain = runner.NormalizeDomainHost(g.browser.CurrentURL(grant.sessionID, grant.directory))
	}
	beforeSnap := map[string]any{
		"appId":        appID,
		"scriptKind":   decision.ScriptKind,
		"domain":       domain,
		"scriptSha256": decision.ScriptSHA256,
	}
	afterSnap := map[string]any{}
	if m, ok := res.(map[string]any); ok {
		afterSnap = m
	}
	g.runner.RecordAutonomyAudit(runner.AutonomyAuditEntry{
		TraceID:        opts.TraceID,
		RunID:          opts.DurableRunID,
		SessionID:      grant.sessionID,
		AppID:          appID,
		StoreID:        storeID,
		Domain:         domain,
		Tool:           toolName,
		Action:         firstNonEmptyGateway(decision.Action, "browser.evaluate.readonly"),
		ScriptKind:     decision.ScriptKind,
		ArgsSummary:    runner.SummarizeAutonomyArgs(stripBrowserPolicyOnlyArgs(callArgs)),
		BeforeSnapshot: beforeSnap,
		AfterSnapshot:  afterSnap,
		Decision:       auditDecision,
		Reason:         reason,
	})
}
