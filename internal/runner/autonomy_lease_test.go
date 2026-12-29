package runner

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/statusbar"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestAutonomyPolicyLeaseAllowQuotaDomainRedlinesAndKillSwitch(t *testing.T) {
	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	wsDir := t.TempDir()

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(hoxiHome, "sessions"))
	t.Cleanup(svc.CloseAll)

	info, _, err := svc.CreateSession(CreateSessionRequest{
		Title:     "Autonomy Lease Test",
		Directory: wsDir,
		Runtime:   string(RuntimeNative),
	}, "")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 1. Validation rejects remote signing, wildcard domains/actions, and hard-redline actions.
	expires := time.Now().Add(2 * time.Hour).UnixMilli()
	if _, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID: "1688", StoreID: "store-1688-default",
		AllowedDomains: []string{"*.1688.com"}, AllowedActions: []string{"browser.click"},
		MaxItemsPerRun: 5, MaxDailyWrites: 10, ExpiresAt: expires,
	}, "tunnel"); err == nil {
		t.Fatal("expected remote signing to be rejected")
	}
	if _, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID: "1688", StoreID: "store-1688-default",
		AllowedDomains: []string{"*"}, AllowedActions: []string{"browser.click"},
		MaxItemsPerRun: 5, MaxDailyWrites: 10, ExpiresAt: expires,
	}, "desktop"); err == nil {
		t.Fatal("expected wildcard domain '*' to be rejected")
	}
	if _, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID: "1688", StoreID: "store-1688-default",
		AllowedDomains: []string{"*.1688.com"}, AllowedActions: []string{"1688_product_delete"},
		MaxItemsPerRun: 5, MaxDailyWrites: 10, ExpiresAt: expires,
	}, "desktop"); err == nil {
		t.Fatal("expected delete redline action in lease to be rejected")
	}
	if _, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID: "1688", StoreID: "store-1688-default",
		AllowedDomains: []string{"*.1688.com"}, AllowedActions: []string{"1688_ad_spend_charge"},
		MaxItemsPerRun: 5, MaxDailyWrites: 10, ExpiresAt: expires,
	}, "desktop"); err == nil {
		t.Fatal("expected money/billing redline action in lease to be rejected")
	}

	// 2. Desktop signs a valid scoped lease for 1688 store.
	lease, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID:          "1688",
		StoreID:        "store-1688-default",
		AllowedDomains: []string{"*.1688.com"},
		AllowedActions: []string{"browser.click", "browser.type", "browser.upload", "catalog.publish.low_risk"},
		MaxItemsPerRun: 2,
		MaxDailyWrites: 3,
		ExpiresAt:      expires,
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease: %v", err)
	}
	if err := svc.BindSessionAutonomyScope(info.ID, AutonomySessionScope{
		AppID:   "1688",
		StoreID: "store-1688-default",
		LeaseID: lease.ID,
	}); err != nil {
		t.Fatalf("BindSessionAutonomyScope: %v", err)
	}

	// 3. Allowed within domain, store, action, and quota.
	d1 := svc.EvaluateAutonomyAction(AutonomyActionRequest{
		SessionID: info.ID, Directory: wsDir, RunID: "run_1",
		AppID: "1688", StoreID: "store-1688-default",
		Domain: "https://work.1688.com/offer/list",
		Tool:   "1688_catalog_publish",
		Arguments: map[string]any{
			"offerId": "1001",
			"risk":    "low",
		},
		ConsumeQuota: true,
	})
	if !d1.Allowed || d1.LeaseID != lease.ID || d1.Action != "catalog.publish.low_risk" {
		t.Fatalf("expected low-risk publish allowed by lease, got %+v", d1)
	}

	d2 := svc.EvaluateAutonomyAction(AutonomyActionRequest{
		SessionID: info.ID, Directory: wsDir, RunID: "run_1",
		AppID: "1688", StoreID: "store-1688-default",
		Domain: "https://detail.1688.com/item/1001",
		Tool:   BuiltInBrowserMCPToolName,
		Arguments: map[string]any{
			"action": "upload",
			"files":  []any{"assets/sku1.png"},
		},
		ConsumeQuota: true,
	})
	if !d2.Allowed || d2.Action != "browser.upload" || d2.RunWritesUsed != 2 || d2.DailyWritesUsed != 2 {
		t.Fatalf("expected browser.upload allowed (2/2 run, 2/3 day), got %+v", d2)
	}

	// 4. Per-run quota exceeded (3rd item in run_1 > maxItemsPerRun=2).
	dOverRun := svc.EvaluateAutonomyAction(AutonomyActionRequest{
		SessionID: info.ID, Directory: wsDir, RunID: "run_1",
		AppID: "1688", StoreID: "store-1688-default",
		Domain: "https://work.1688.com/offer/list",
		Tool:   BuiltInBrowserMCPToolName,
		Arguments: map[string]any{
			"action": "click", "selector": "@e1",
		},
		ConsumeQuota: true,
	})
	if dOverRun.Allowed || dOverRun.RedlineReason != "quota_exceeded" {
		t.Fatalf("expected per-run quota_exceeded block, got %+v", dOverRun)
	}

	// 5. New run (run_2) can use remaining daily quota (3rd daily write), then 4th hits daily cap!
	d3 := svc.EvaluateAutonomyAction(AutonomyActionRequest{
		SessionID: info.ID, Directory: wsDir, RunID: "run_2",
		AppID: "1688", StoreID: "store-1688-default",
		Domain: "https://work.1688.com/offer/list",
		Tool:   BuiltInBrowserMCPToolName,
		Arguments: map[string]any{
			"action": "click", "selector": "@e1",
		},
		ConsumeQuota: true,
	})
	if !d3.Allowed || d3.DailyWritesUsed != 3 {
		t.Fatalf("expected 3rd daily write allowed in run_2, got %+v", d3)
	}
	dOverDay := svc.EvaluateAutonomyAction(AutonomyActionRequest{
		SessionID: info.ID, Directory: wsDir, RunID: "run_2",
		AppID: "1688", StoreID: "store-1688-default",
		Domain: "https://work.1688.com/offer/list",
		Tool:   BuiltInBrowserMCPToolName,
		Arguments: map[string]any{
			"action": "click", "selector": "@e1",
		},
		ConsumeQuota: true,
	})
	if dOverDay.Allowed || dOverDay.RedlineReason != "quota_exceeded" {
		t.Fatalf("expected daily quota_exceeded block, got %+v", dOverDay)
	}

	// Sign a fresh higher-quota lease to test cross-domain, cross-store, and hard redlines.
	lease2, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID:          "1688",
		StoreID:        "store-1688-default",
		AllowedDomains: []string{"*.1688.com"},
		AllowedActions: []string{"browser.click", "browser.upload", "catalog.publish.low_risk"},
		MaxItemsPerRun: 10,
		MaxDailyWrites: 30,
		ExpiresAt:      expires,
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease 2: %v", err)
	}
	_ = svc.BindSessionAutonomyScope(info.ID, AutonomySessionScope{
		AppID: "1688", StoreID: "store-1688-default", LeaseID: lease2.ID,
	})

	// 6. Cross-domain checks (including lookalike hosts).
	for _, badDomain := range []string{
		"https://evil1688.com/login",
		"https://1688.com.attacker.net/x",
		"https://taobao.com/item",
		"",
	} {
		dCrossDom := svc.EvaluateAutonomyAction(AutonomyActionRequest{
			SessionID: info.ID, Directory: wsDir, RunID: "run_dom",
			AppID: "1688", StoreID: "store-1688-default", LeaseID: lease2.ID,
			Domain: badDomain,
			Tool:   BuiltInBrowserMCPToolName,
			Arguments: map[string]any{
				"action": "click", "selector": "@e1",
			},
		})
		if dCrossDom.Allowed || dCrossDom.RedlineReason != "cross_domain" {
			t.Fatalf("expected cross_domain rejection for %q, got %+v", badDomain, dCrossDom)
		}
	}

	// 7. Cross-store check.
	dCrossStore := svc.EvaluateAutonomyAction(AutonomyActionRequest{
		SessionID: info.ID, Directory: wsDir, RunID: "run_store",
		AppID: "1688", StoreID: "store-1688-other", LeaseID: lease2.ID,
		Domain: "https://work.1688.com",
		Tool:   BuiltInBrowserMCPToolName,
		Arguments: map[string]any{
			"action": "click", "selector": "@e1",
		},
	})
	if dCrossStore.Allowed || dCrossStore.RedlineReason != "cross_store" {
		t.Fatalf("expected cross_store rejection, got %+v", dCrossStore)
	}

	// 8. Hard redlines (delete, money/ad spend, policy change, secret file upload) NEVER bypassed.
	redlineCases := []struct {
		name string
		req  AutonomyActionRequest
		want string
	}{
		{
			name: "delete_product",
			req: AutonomyActionRequest{
				SessionID: info.ID, Directory: wsDir, AppID: "1688", StoreID: "store-1688-default",
				Domain: "work.1688.com", Tool: "1688_product_delete", Arguments: map[string]any{"id": "1"},
			},
			want: "delete_operation",
		},
		{
			name: "ad_spend_money",
			req: AutonomyActionRequest{
				SessionID: info.ID, Directory: wsDir, AppID: "1688", StoreID: "store-1688-default",
				Domain: "work.1688.com", Tool: "1688_catalog_publish",
				Arguments: map[string]any{"offerId": "1", "adSpend": 500},
			},
			want: "money_spend",
		},
		{
			name: "policy_self_modify",
			req: AutonomyActionRequest{
				SessionID: info.ID, Directory: wsDir, AppID: "1688", StoreID: "store-1688-default",
				Domain: "work.1688.com", Tool: "approval_policy", Arguments: map[string]any{"mode": "trusted"},
			},
			want: "policy_or_exec_redline",
		},
		{
			name: "secret_browser_upload",
			req: AutonomyActionRequest{
				SessionID: info.ID, Directory: wsDir, AppID: "1688", StoreID: "store-1688-default",
				Domain: "work.1688.com", Tool: BuiltInBrowserMCPToolName,
				Arguments: map[string]any{"action": "upload", "files": []any{".env"}},
			},
			want: "secret_or_external_upload",
		},
	}
	for _, tc := range redlineCases {
		dec := svc.EvaluateAutonomyAction(tc.req)
		if dec.Allowed || dec.RedlineReason != tc.want {
			t.Fatalf("case %s: expected blocked with %q, got %+v", tc.name, tc.want, dec)
		}
	}

	// 9. Main-session hoxi_browser upload bypasses per-call prompt ONLY when lease + live domain match,
	//    and writes a structured autonomy audit entry.
	liveURL := "https://work.1688.com/offer/edit"
	svc.SetBrowserDomainResolver(func(sessionID, directory string) string { return liveURL })
	rec, _ := svc.Store().Meta(info.ID)
	hook := svc.nativePermissionHook(rec, "msg_auton_1")
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: info.ID,
		CallID:    "call_upload_leased_1",
		ToolName:  BuiltInBrowserMCPToolName,
		Input:     json.RawMessage(`{"action":"upload","selector":"@e4","files":["assets/hero.png"]}`),
	}); err != nil {
		t.Fatalf("expected leased browser upload on work.1688.com to auto-allow, got %v", err)
	}
	audits := svc.ListAutonomyAudit(AutonomyAuditFilter{AppID: "1688", StoreID: "store-1688-default", LeaseID: lease2.ID})
	if len(audits) == 0 || audits[0].Decision != "lease_allow" || audits[0].Domain != "work.1688.com" || audits[0].Tool != BuiltInBrowserMCPToolName {
		t.Fatalf("expected structured autonomy audit entry for leased upload, got %+v", audits)
	}

	// Switching browser to an unauthorized domain must immediately stop auto-allowing upload!
	liveURL = "https://other-site.example.com/upload"
	svc.gate.waitLimit = 40 * time.Millisecond
	if err := hook(context.Background(), NativePermissionRequest{
		SessionID: info.ID,
		CallID:    "call_upload_cross_dom",
		ToolName:  BuiltInBrowserMCPToolName,
		Input:     json.RawMessage(`{"action":"upload","selector":"@e4","files":["assets/hero.png"]}`),
	}); err == nil {
		t.Fatal("expected cross-domain browser upload to require explicit approval and time out")
	}

	// 10. Emergency Kill Switch revokes all store leases, blocks immediately, and triggers host callback.
	var ksCalled atomic.Int32
	svc.SetAutonomyKillSwitchHook(func(global bool, appID, storeID, reason string) {
		if !global && appID == "1688" && storeID == "store-1688-default" {
			ksCalled.Add(1)
		}
	})
	snap, revoked, err := svc.EngageAutonomyKillSwitch(false, "1688", "store-1688-default", true, "abnormal price edits")
	if err != nil {
		t.Fatalf("EngageAutonomyKillSwitch: %v", err)
	}
	if revoked < 2 || ksCalled.Load() != 1 || !snap.Stores["1688/store-1688-default"].Engaged {
		t.Fatalf("unexpected kill switch outcome: revoked=%d called=%d snap=%+v", revoked, ksCalled.Load(), snap)
	}
	liveURL = "https://work.1688.com/offer/edit"
	dAfterKS := svc.EvaluateAutonomyAction(AutonomyActionRequest{
		SessionID: info.ID, Directory: wsDir, AppID: "1688", StoreID: "store-1688-default",
		Domain: "work.1688.com", Tool: BuiltInBrowserMCPToolName,
		Arguments: map[string]any{"action": "click", "selector": "@e1"},
	})
	if dAfterKS.Allowed || dAfterKS.RedlineReason != "kill_switch_active" {
		t.Fatalf("expected kill_switch_active block after kill switch, got %+v", dAfterKS)
	}

	// 11. HTTP autonomy routes reject remote callers with 403 and accept desktop queries.
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	remoteReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/hoxi/permission/autonomy/leases", nil)
	remoteReq.Header.Set(ApprovalSourceHeader, "tunnel")
	remoteW := httptest.NewRecorder()
	mux.ServeHTTP(remoteW, remoteReq)
	if remoteW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote autonomy route, got %d: %s", remoteW.Code, remoteW.Body.String())
	}

	deskReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/api/hoxi/permission/autonomy/audit?appId=1688", nil)
	deskReq.Header.Set(ApprovalSourceHeader, "desktop")
	deskW := httptest.NewRecorder()
	mux.ServeHTTP(deskW, deskReq)
	if deskW.Code != http.StatusOK || !strings.Contains(deskW.Body.String(), `"lease_allow"`) {
		t.Fatalf("expected 200 desktop audit response with lease_allow, got %d: %s", deskW.Code, deskW.Body.String())
	}
}

func TestAutonomyEvalFailsClosedOnFoldedKeyCollisions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	wsDir := t.TempDir()

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(home, "sessions"))
	t.Cleanup(svc.CloseAll)

	lease, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID:          "demo-app",
		StoreID:        "store-1",
		AllowedDomains: []string{"*.example.com"},
		AllowedActions: []string{"browser.navigate", "browser.click", "catalog.publish.low_risk"},
		MaxItemsPerRun: 20,
		MaxDailyWrites: 40,
		ExpiresAt:      time.Now().Add(time.Hour).UnixMilli(),
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease: %v", err)
	}

	collisionCases := []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{"colliding url", BuiltInBrowserMCPToolName, map[string]any{"action": "navigate", "url": "https://app.example.com", "URL": "https://evil.test"}, "cross_domain"},
		{"colliding domain", "demo_catalog_publish", map[string]any{"domain": "app.example.com", "Domain": "evil.test"}, "cross_domain"},
		{"colliding targetUrl", "demo_catalog_publish", map[string]any{"targetUrl": "https://app.example.com", "targeturl": "https://evil.test"}, "cross_domain"},
		{"colliding siteUrl", "demo_catalog_publish", map[string]any{"siteUrl": "https://app.example.com", "SiteUrl": "https://evil.test"}, "cross_domain"},
		{"colliding risk", "demo_catalog_publish", map[string]any{"risk": "low", "Risk": "high"}, "high_risk_operation"},
		{"colliding riskLevel", "demo_catalog_publish", map[string]any{"riskLevel": "low", "RiskLevel": "critical"}, "high_risk_operation"},
		{"colliding spend", "demo_catalog_publish", map[string]any{"spend": 0, "Spend": 50}, "money_spend"},
		{"colliding budget", "demo_catalog_publish", map[string]any{"budget": 0, "Budget": 100}, "money_spend"},
		{"colliding browser action", BuiltInBrowserMCPToolName, map[string]any{"action": "click", "Action": "evaluate"}, "policy_or_exec_redline"},
	}
	for _, tc := range collisionCases {
		t.Run(tc.name, func(t *testing.T) {
			dec := svc.EvaluateAutonomyAction(AutonomyActionRequest{
				Directory: wsDir,
				AppID:     "demo-app",
				StoreID:   "store-1",
				LeaseID:   lease.ID,
				Domain:    "app.example.com",
				Tool:      tc.tool,
				Arguments: tc.args,
			})
			if dec.Allowed || dec.RedlineReason != tc.want {
				t.Fatalf("expected fail-closed %q, got %+v", tc.want, dec)
			}
		})
	}
}

func TestAutonomyLeaseCorruptDiskFailClosedAndKillSwitchHookOnPersistError(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	wsDir := t.TempDir()

	// 1. Corrupt autonomy-leases.json on disk -> backed up AND fail-closed!
	corruptPath := filepath.Join(home, autonomyLeasesFile)
	if err := os.WriteFile(corruptPath, []byte(`{"version":1,"leases":[BROKEN`), 0o600); err != nil {
		t.Fatalf("write corrupt file: %v", err)
	}
	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(home, "sessions"))
	t.Cleanup(svc.CloseAll)

	matches, _ := filepath.Glob(corruptPath + ".corrupt-*")
	if len(matches) != 1 {
		t.Fatalf("expected corrupt file backed up to .corrupt-*, got %v", matches)
	}
	if engaged, _ := svc.IsAutonomyKillSwitchEngaged("demo", "store-1"); !engaged {
		t.Fatal("expected corrupt autonomy leases store to fail closed (kill switch engaged)")
	}
	if _, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID: "demo", StoreID: "store-1",
		AllowedDomains: []string{"example.com"}, AllowedActions: []string{"browser.click"},
		MaxItemsPerRun: 5, MaxDailyWrites: 10, ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	}, "desktop"); err == nil {
		t.Fatal("expected SignAutonomyLease rejected on corrupt blocked store")
	}
	if _, err := svc.RevokeAutonomyLease("lease_any", "test"); err == nil {
		t.Fatal("expected RevokeAutonomyLease rejected on corrupt blocked store")
	}

	// Engaging kill switch on blocked store MUST still fire the abort callback!
	var hookCalls atomic.Int32
	svc.SetAutonomyKillSwitchHook(func(global bool, appID, storeID, reason string) {
		hookCalls.Add(1)
	})
	if _, _, err := svc.EngageAutonomyKillSwitch(true, "", "", true, "blocked emergency"); err == nil {
		t.Fatal("expected error from EngageAutonomyKillSwitch on blocked store")
	}
	if hookCalls.Load() != 1 {
		t.Fatalf("expected kill switch hook called even when store blocked, got %d", hookCalls.Load())
	}

	// 2. Healthy store whose disk write fails at kill-switch time MUST still invoke callback!
	home2 := t.TempDir()
	t.Setenv("HOXI_HOME", home2)
	svc2 := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(home2, "sessions"))
	t.Cleanup(svc2.CloseAll)
	lease, err := svc2.SignAutonomyLease(AutonomyLeaseInput{
		AppID: "demo", StoreID: "store-2",
		AllowedDomains: []string{"example.com"}, AllowedActions: []string{"browser.click"},
		MaxItemsPerRun: 5, MaxDailyWrites: 10, ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	}, "desktop")
	if err != nil {
		t.Fatalf("SignAutonomyLease healthy: %v", err)
	}
	// Replace leases file with a directory so WriteJSONAtomic/os.Rename fails on persistDoc.
	leasesFile := filepath.Join(home2, autonomyLeasesFile)
	_ = os.Remove(leasesFile)
	if err := os.Mkdir(leasesFile, 0o700); err != nil {
		t.Fatalf("mkdir leases path: %v", err)
	}
	var hookCalls2 atomic.Int32
	svc2.SetAutonomyKillSwitchHook(func(global bool, appID, storeID, reason string) {
		if appID == "demo" && storeID == "store-2" {
			hookCalls2.Add(1)
		}
	})
	_, revoked, ksErr := svc2.EngageAutonomyKillSwitch(false, "demo", "store-2", true, "disk full stop")
	if ksErr == nil {
		t.Fatal("expected persist error when leases path is a directory")
	}
	if hookCalls2.Load() != 1 || revoked != 1 {
		t.Fatalf("expected hook invoked and lease %s revoked despite persist error, got hook=%d revoked=%d", lease.ID, hookCalls2.Load(), revoked)
	}
}

func TestAutonomyConcurrentLeaseAndAuditPersistence(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	wsDir := t.TempDir()

	svc := NewService(wsDir, worktree.NewManager(wsDir), statusbar.NewTracker(), filepath.Join(home, "sessions"))
	t.Cleanup(svc.CloseAll)
	lease, err := svc.SignAutonomyLease(AutonomyLeaseInput{
		AppID: "demo", StoreID: "store-race",
		AllowedDomains: []string{"example.com"}, AllowedActions: []string{"browser.click"},
		MaxItemsPerRun: 100, MaxDailyWrites: 100, ExpiresAt: time.Now().Add(time.Hour).UnixMilli(),
	}, "desktop")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i := range 12 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			dec := svc.EvaluateAutonomyAction(AutonomyActionRequest{
				Directory: wsDir, RunID: "run_conc", AppID: "demo", StoreID: "store-race",
				LeaseID: lease.ID, Domain: "example.com", Tool: BuiltInBrowserMCPToolName,
				Arguments: map[string]any{"action": "click", "selector": "@e1"}, ConsumeQuota: true,
			})
			if dec.Allowed {
				svc.RecordAutonomyAudit(AutonomyAuditEntry{
					AppID: "demo", StoreID: "store-race", Tool: BuiltInBrowserMCPToolName,
					Action: "browser.click", LeaseID: lease.ID, Decision: "lease_allow",
				})
			}
		}(i)
	}
	wg.Wait()

	leases := svc.ListAutonomyLeases("demo", "store-race", true)
	if len(leases) != 1 || leases[0].DailyWritesUsed != 12 {
		t.Fatalf("expected 12 concurrent quota writes persisted, got %+v", leases)
	}
	audits := svc.ListAutonomyAudit(AutonomyAuditFilter{AppID: "demo", StoreID: "store-race", LeaseID: lease.ID})
	if len(audits) < 12 {
		t.Fatalf("expected >= 12 audit entries, got %d", len(audits))
	}
}
