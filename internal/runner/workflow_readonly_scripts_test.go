package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func setupInstalledWorkAppForTest(t *testing.T, hoxiHome, appID string, manifest map[string]any) string {
	t.Helper()
	pkgDir := filepath.Join(hoxiHome, "work", "packages", appID)
	if err := os.MkdirAll(pkgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkgDir, "work-package.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return pkgDir
}

func TestTrustedReadOnlyBrowserScriptTokenAndManifestVerification(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	readExpr := `(()=>{return Array.from(document.querySelectorAll('.offer-card')).map(e=>e.textContent.trim())})()`
	sum := sha256.Sum256([]byte(readExpr))
	exprHash := hex.EncodeToString(sum[:])

	setupInstalledWorkAppForTest(t, hoxiHome, "1688", map[string]any{
		"id": "1688",
		"session": map[string]any{
			"browserPolicy": map[string]any{
				"allowedHosts": []string{"*.1688.com"},
			},
		},
		"readOnlyScripts": []map[string]any{
			{
				"kind":           "competitor_list",
				"readOnly":       true,
				"sha256":         exprHash,
				"allowedDomains": []string{"*.1688.com"},
			},
		},
	})

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(svc.CloseAll)
	svc.SetBrowserDomainResolver(func(string, string) string { return "https://shop123.1688.com/page/offerlist.htm" })

	info, _, err := svc.CreateSession(CreateSessionRequest{
		Title:     "ReadOnly Script Test",
		Directory: wsDir,
		Runtime:   string(RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatal(err)
	}

	browserMeta := WorkflowToolMetadata{Server: BuiltInBrowserMCPServerName, Name: BuiltInBrowserMCPToolName}
	scope := WorkflowScopeContext{AppID: "1688", StoreID: "store-1", Directory: wsDir}

	// 1. Arbitrary hand-written evaluate MUST stay hard-denied (redline).
	arb := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", browserMeta, map[string]any{
		"action": "evaluate",
		"text":   "document.title",
	}, scope)
	if arb.Allowed || arb.RequiresApproval || arb.RedlineReason != "policy_or_exec_redline" {
		t.Fatalf("arbitrary evaluate must remain hard-denied redline, got %+v", arb)
	}

	// 2. Host-issued short-lived scriptToken from official installed Work App MCP output -> ALLOWED!
	tok, issuedHash, err := svc.IssueTrustedReadOnlyBrowserScript(TrustedReadOnlyScriptIssueInput{
		SessionID:  info.ID,
		AppID:      "1688",
		ScriptKind: "competitor_list",
		Expression: readExpr,
		ReadOnly:   true,
	})
	if err != nil || !strings.HasPrefix(tok, trustedReadOnlyScriptTokenPrefix) || issuedHash != exprHash {
		t.Fatalf("IssueTrustedReadOnlyBrowserScript failed: tok=%q hash=%q err=%v", tok, issuedHash, err)
	}
	okDec := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", browserMeta, map[string]any{
		"action":      "evaluate",
		"text":        readExpr,
		"scriptToken": tok,
	}, scope)
	if !okDec.Allowed || okDec.Classification != "trusted-readonly-script" ||
		okDec.AppID != "1688" || okDec.ScriptKind != "competitor_list" || okDec.Domain != "shop123.1688.com" {
		t.Fatalf("expected trusted-readonly-script allow with appId+scriptKind+domain, got %+v", okDec)
	}

	// 3. Tampering with even 1 char (whitespace or code) of expression MUST be hard-denied!
	for _, mutated := range []string{readExpr + " ", readExpr + ";/*x*/"} {
		tampered := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", browserMeta, map[string]any{
			"action":      "evaluate",
			"text":        mutated,
			"scriptToken": tok,
		}, scope)
		if tampered.Allowed || tampered.RequiresApproval || !strings.Contains(tampered.Reason, "tampered") {
			t.Fatalf("tampered script %q must be hard-denied, got %+v", mutated, tampered)
		}
	}

	// 4. Replaying scriptToken from a different session MUST be hard-denied!
	otherSess, _, err := svc.CreateSession(CreateSessionRequest{Title: "Other", Directory: wsDir, Runtime: string(RuntimeAntigravity)}, "")
	if err != nil {
		t.Fatal(err)
	}
	crossSess := svc.EvaluateWorkflowToolCallWithContext(otherSess.ID, "build", browserMeta, map[string]any{
		"action":      "evaluate",
		"text":        readExpr,
		"scriptToken": tok,
	}, scope)
	if crossSess.Allowed || crossSess.RequiresApproval {
		t.Fatalf("cross-session scriptToken replay must be denied, got %+v", crossSess)
	}

	// 5. Direct manifest whitelist verification by (appId, scriptKind, sha256(expression)) -> ALLOWED!
	manifestOK := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", browserMeta, map[string]any{
		"action":     "evaluate",
		"text":       readExpr,
		"appId":      "1688",
		"scriptKind": "competitor_list",
	}, scope)
	if !manifestOK.Allowed || manifestOK.Classification != "trusted-readonly-script" || manifestOK.AppID != "1688" {
		t.Fatalf("expected manifest-verified readonly script allow, got %+v", manifestOK)
	}

	for _, tc := range []struct {
		key   string
		value any
	}{
		{"scriptSha256", strings.Repeat("0", 64)}, {"scriptSha256", nil}, {"SCRIPTsha256", exprHash},
		{"kind", "different"}, {"appId", "other"}, {"readOnly", false}, {"scriptToken", "unknown"},
	} {
		args := map[string]any{"action": "evaluate", "text": readExpr, "appId": "1688", "scriptKind": "competitor_list", "scriptSha256": exprHash}
		args[tc.key] = tc.value
		d := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", browserMeta, args, scope)
		if d.Allowed || d.RequiresApproval || d.RedlineReason != "policy_or_exec_redline" {
			t.Fatalf("invalid %s must be hard denied: %+v", tc.key, d)
		}
	}
	selfSigned := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", browserMeta, map[string]any{
		"action": "evaluate", "text": "document.title", "appId": "1688", "kind": "competitor_list", "readOnly": true,
		"scriptSha256": sha256HexString("document.title"),
	}, scope)
	if selfSigned.Allowed || selfSigned.RequiresApproval || selfSigned.RedlineReason != "policy_or_exec_redline" {
		t.Fatalf("self-declared hash must not grant access: %+v", selfSigned)
	}

	// 6. Wrong domain outside allowedHosts MUST be hard-denied!
	svc.SetBrowserDomainResolver(func(string, string) string { return "https://evil.example.com/checkout" })
	badDomain := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", browserMeta, map[string]any{
		"action":      "evaluate",
		"text":        readExpr,
		"scriptToken": tok,
	}, scope)
	if badDomain.Allowed || badDomain.RequiresApproval || !strings.Contains(badDomain.Reason, "domain") {
		t.Fatalf("out-of-domain script must be hard-denied, got %+v", badDomain)
	}
	svc.SetBrowserDomainResolver(func(string, string) string { return "https://shop123.1688.com/page/offerlist.htm" })

	// 7. Non-readOnly declaration or mutating JS (click/submit/POST/cookie write/eval) MUST be rejected even at issue time!
	if _, _, err := svc.IssueTrustedReadOnlyBrowserScript(TrustedReadOnlyScriptIssueInput{
		SessionID:  info.ID,
		AppID:      "1688",
		ScriptKind: "offer_detail",
		Expression: readExpr,
		ReadOnly:   false,
	}); err == nil {
		t.Fatal("expected readOnly=false script signing to fail")
	}
	for _, mutatingJS := range []string{
		`document.querySelector('#buy-now').click()`,
		`document.querySelector('form').submit()`,
		`fetch('/api/order', {method: 'POST', body: '{}'})`,
		`document.cookie = 'x=1'`,
		`localStorage.setItem('a', 'b')`,
		`eval('1+1')`,
		`location.href = 'https://evil.com'`,
	} {
		if err := ValidateReadOnlyBrowserScriptJS(mutatingJS); err == nil {
			t.Errorf("expected ValidateReadOnlyBrowserScriptJS to reject %q", mutatingJS)
		}
	}

	// 8. Uninstalled work app MUST fail closed.
	if _, _, err := svc.IssueTrustedReadOnlyBrowserScript(TrustedReadOnlyScriptIssueInput{
		SessionID:  info.ID,
		AppID:      "uninstalled-app",
		ScriptKind: "scrape",
		Expression: readExpr,
		ReadOnly:   true,
	}); err == nil {
		t.Fatal("expected uninstalled work app to be rejected")
	}

	// 9. Session cleanup removes issued tokens.
	svc.forgetTrustedReadOnlyScripts(info.ID)
	afterCleanup := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", browserMeta, map[string]any{
		"action":      "evaluate",
		"text":        readExpr,
		"scriptToken": tok,
	}, scope)
	if afterCleanup.Allowed {
		t.Fatalf("expected revoked token after session cleanup, got %+v", afterCleanup)
	}
}

func TestTrustedReadOnlyBrowserScriptVersionedCurrentPackageAndStaticRules(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	// Real production installed Work App layout:
	// ~/.hoxi/work/packages/1688/versions/1.11.1/work-package.json
	// ~/.hoxi/work/packages/1688/current -> versions/1.11.1
	appDir := filepath.Join(hoxiHome, "work", "packages", "1688")
	verDir := filepath.Join(appDir, "versions", "1.11.1")
	if err := os.MkdirAll(filepath.Join(verDir, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("versions", "1.11.1"), filepath.Join(appDir, "current")); err != nil {
		t.Fatal(err)
	}

	// Includes a normal anonymous JS `function (...)` expression, which must NOT
	// false-positive as the `Function(...)` dynamic constructor.
	offerExpr := `(function () { const helper = function (x) { return String(x || "").trim(); }; return { title: helper(document.title) }; })()`
	manifestScript := `(() => ({ page: document.location.pathname }))()`
	if err := os.WriteFile(filepath.Join(verDir, "scripts", "page-scan.js"), []byte(manifestScript), 0o600); err != nil {
		t.Fatal(err)
	}
	rawManifest, err := json.MarshalIndent(map[string]any{
		"id":      "1688",
		"version": "1.11.1",
		"session": map[string]any{
			"browserPolicy": map[string]any{
				"allowedHosts": []string{"*.1688.com", "detail.1688.com"},
			},
		},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(verDir, "work-package.json"), rawManifest, 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(svc.CloseAll)
	svc.SetBrowserDomainResolver(func(string, string) string { return "https://detail.1688.com/offer/88776655.html" })

	info, _, err := svc.CreateSession(CreateSessionRequest{
		Title:     "Versioned Work App ReadOnly Script Test",
		Directory: wsDir,
		Runtime:   string(RuntimeAntigravity),
	}, "")
	if err != nil {
		t.Fatal(err)
	}

	// 1. Versioned package under current -> versions/1.11.1 issues & verifies token cleanly.
	tok, hash, err := svc.IssueTrustedReadOnlyBrowserScript(TrustedReadOnlyScriptIssueInput{
		SessionID:  info.ID,
		AppID:      "1688",
		ScriptKind: "offer_detail",
		Expression: offerExpr,
		ReadOnly:   true,
	})
	if err != nil || !strings.HasPrefix(tok, trustedReadOnlyScriptTokenPrefix) || hash != sha256HexString(offerExpr) {
		t.Fatalf("expected versioned package signing to succeed, tok=%q hash=%q err=%v", tok, hash, err)
	}
	browserMeta := WorkflowToolMetadata{Server: BuiltInBrowserMCPServerName, Name: BuiltInBrowserMCPToolName}
	scope := WorkflowScopeContext{AppID: "1688", StoreID: "store-1688-default", Directory: wsDir}
	if dec := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", browserMeta, map[string]any{
		"action":      "evaluate",
		"text":        offerExpr,
		"scriptToken": tok,
	}, scope); !dec.Allowed || dec.Classification != "trusted-readonly-script" || dec.ScriptKind != "offer_detail" {
		t.Fatalf("expected versioned scriptToken allow, got %+v", dec)
	}

	// 2. Also compatible with readonly-scripts.json referencing a packaged file under current/.
	extraScripts, _ := json.Marshal(map[string]any{
		"scripts": []map[string]any{
			{"kind": "page_scan", "readOnly": true, "file": "scripts/page-scan.js"},
		},
	})
	if err := os.WriteFile(filepath.Join(verDir, "readonly-scripts.json"), extraScripts, 0o600); err != nil {
		t.Fatal(err)
	}
	if dec := svc.EvaluateWorkflowToolCallWithContext(info.ID, "build", browserMeta, map[string]any{
		"action":     "evaluate",
		"text":       manifestScript,
		"appId":      "1688",
		"scriptKind": "page_scan",
	}, scope); !dec.Allowed || dec.Classification != "trusted-readonly-script" || dec.ScriptKind != "page_scan" {
		t.Fatalf("expected versioned manifest file allow, got %+v", dec)
	}

	// 3. Static dynamic-code checks still reject real dynamic execution while permitting `function ()`.
	for _, forbidden := range []string{
		`new Function("return 1")()`,
		`Function("return 1")()`,
		`eval("1+1")`,
		`import("./evil.js")`,
	} {
		if err := ValidateReadOnlyBrowserScriptJS(forbidden); err == nil {
			t.Errorf("expected ValidateReadOnlyBrowserScriptJS to reject %q", forbidden)
		}
	}

	// 4. Symlink escape from packages/evil-app/current -> outside or sibling app MUST fail closed.
	outsideDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(outsideDir, "work-package.json"), rawManifest, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{
		"evil-outside":  outsideDir,
		"evil-sibling":  filepath.Join("..", "1688", "versions", "1.11.1"),
		"evil-dangling": filepath.Join("versions", "9.9.9"),
	} {
		evilDir := filepath.Join(hoxiHome, "work", "packages", name)
		if err := os.MkdirAll(evilDir, 0o755); err != nil {
			t.Fatal(err)
		}
		// Even with a stale root work-package.json, an invalid/escaping current symlink must fail closed.
		if err := os.WriteFile(filepath.Join(evilDir, "work-package.json"), []byte(`{"id":"`+name+`"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(evilDir, "current")); err != nil {
			t.Fatal(err)
		}
		if _, _, err := svc.IssueTrustedReadOnlyBrowserScript(TrustedReadOnlyScriptIssueInput{
			SessionID:  info.ID,
			AppID:      name,
			ScriptKind: "offer_detail",
			Expression: offerExpr,
			ReadOnly:   true,
		}); err == nil {
			t.Errorf("expected %s (current -> %s) to fail closed", name, target)
		}
	}
}
