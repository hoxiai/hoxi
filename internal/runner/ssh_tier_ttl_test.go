package runner

import (
	"testing"
	"time"

	datapolicy "github.com/hoxiai/hoxi/internal/dataprofiles/policy"
)

func TestProductionSSHProfileRefusesSessionGrantsAndSilentRead(t *testing.T) {
	svc := NewService(t.TempDir(), nil, nil, "")
	svc.SetDataProfileSafetyChecker(func(profileID string) (string, bool, bool) {
		switch profileID {
		case "std-ssh", "prod-ssh":
			return datapolicy.KindSSH, true, true
		default:
			return "", false, false
		}
	})
	svc.SetDataProfileTierChecker(func(profileID string) (string, bool) {
		switch profileID {
		case "std-ssh":
			return datapolicy.TierStandard, true
		case "prod-ssh":
			return datapolicy.TierProduction, true
		default:
			return "", false
		}
	})

	if !svc.isSafeReadOnlySSHProfileCall("std-ssh", "ls -la /var/log") {
		t.Fatal("expected standard read-only SSH profile to allow safe read-only command")
	}
	if svc.isSafeReadOnlySSHProfileCall("prod-ssh", "ls -la /var/log") {
		t.Fatal("expected production SSH profile to refuse silent read-only command")
	}
	if !svc.isSafeReadOnlySSHFileCall("std-ssh", "/var/log/app.log") {
		t.Fatal("expected standard read-only SSH profile to allow safe ssh_read_file")
	}
	if svc.isSafeReadOnlySSHFileCall("prod-ssh", "/var/log/app.log") {
		t.Fatal("expected production SSH profile to refuse silent ssh_read_file")
	}

	prodItem := map[string]interface{}{
		"permission": "tool",
		"metadata": map[string]interface{}{
			"tool": "hoxi_data",
			"args": `{"action":"ssh_exec","profile":"prod-ssh","command":"systemctl restart app"}`,
		},
	}
	svc.annotateSessionGrantClasses(prodItem, t.TempDir())
	if classes := stringList(itemMetadata(prodItem)[grantClassesMetaKey]); len(classes) != 0 {
		t.Fatalf("expected production SSH item to omit session grant classes, got %v", classes)
	}
	if _, problem := svc.grantClassesForSessionReply("desktop", "once", prodItem, "ses_1", t.TempDir()); problem == "" {
		t.Fatal("expected grantClassesForSessionReply to refuse production SSH session grant")
	}

	stdItem := map[string]interface{}{
		"permission": "tool",
		"metadata": map[string]interface{}{
			"tool": "hoxi_data",
			"args": `{"action":"ssh_exec","profile":"std-ssh","command":"systemctl restart app"}`,
		},
	}
	svc.annotateSessionGrantClasses(stdItem, t.TempDir())
	if classes := stringList(itemMetadata(stdItem)[grantClassesMetaKey]); len(classes) == 0 {
		t.Fatal("expected standard SSH item to still offer session grant classes")
	}
}

func TestClassGrantTTLExpiresAutomatically(t *testing.T) {
	gate := newApprovalGate()
	sessionID := "ses_ttl"
	classes := []string{sshProfileGrantPrefix + "std-ssh"}

	gate.addClassGrantsWithTTL(sessionID, classes, "desktop", 15)
	if !gate.hasClassGrants(sessionID, classes) {
		t.Fatal("expected freshly granted TTL class grant to be active")
	}
	grants := gate.listGrants()
	if len(grants) != 1 || grants[0].ExpiresAt <= time.Now().UnixMilli() {
		t.Fatalf("expected 1 grant with future ExpiresAt, got %#v", grants)
	}

	// Simulate expiry in the past and verify both hasClassGrants and listGrants prune it.
	gate.mu.Lock()
	gr := gate.classGrants[sessionID][classes[0]]
	gr.ExpiresAt = time.Now().Add(-time.Second).UnixMilli()
	gate.classGrants[sessionID][classes[0]] = gr
	gate.mu.Unlock()

	if gate.hasClassGrants(sessionID, classes) {
		t.Fatal("expected expired TTL class grant to stop approving")
	}
	if got := gate.listGrants(); len(got) != 0 {
		t.Fatalf("expected expired grant to be pruned from listGrants, got %#v", got)
	}
}

func TestProductionSSHRefusesExactAlwaysAndSilentTest(t *testing.T) {
	svc := NewService(t.TempDir(), nil, nil, "")
	svc.SetDataProfileTierChecker(func(profileID string) (string, bool) {
		if profileID == "prod-ssh" {
			return datapolicy.TierProduction, true
		}
		return datapolicy.TierStandard, true
	})

	// Production SSH test action must NOT auto-allow silently.
	allowed, forceAsk := svc.evaluateDataOrRemoteToolCall("hoxi_data", map[string]interface{}{
		"action":  "test",
		"profile": "prod-ssh",
	}, false)
	if allowed || !forceAsk {
		t.Fatalf("expected production SSH test action to force ask, got allowed=%v forceAsk=%v", allowed, forceAsk)
	}

	// Standard SSH test action must NOT auto-allow in manual mode.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual})
	allowedManual, _ := svc.evaluateDataOrRemoteToolCall("hoxi_data", map[string]interface{}{
		"action":  "test",
		"profile": "std-ssh",
	}, false)
	if allowedManual {
		t.Fatal("expected manual mode to require confirmation for hoxi_data test action")
	}

	// Production SSH permission item must refuse exact "always" grant via runnerExactGrantError.
	prodPerm := map[string]interface{}{
		"permission": "tool",
		"metadata": map[string]interface{}{
			"tool":          "hoxi_data",
			"productionSSH": true,
		},
	}
	if problem := runnerExactGrantError(prodPerm); problem == "" {
		t.Fatal("expected runnerExactGrantError to reject exact always grant for production SSH")
	}

	// PermissionReplyDigestWithTTL must distinguish TTL values.
	d1 := PermissionReplyDigestWithTTL("per_1", "once", "", true, 15)
	d2 := PermissionReplyDigestWithTTL("per_1", "once", "", true, 60)
	if d1 == d2 {
		t.Fatal("expected distinct digests for different grant TTL values")
	}
}
