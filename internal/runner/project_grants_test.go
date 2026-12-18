package runner

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/runner/shellpolicy"
)

const devTestCommand = `sdk=tools/sdk; "$sdk/bin/flutter" test --no-pub test/one.dart`
const devTestSID = "ses_agy_gate"

func newDevelopmentFixture(t *testing.T) *gateFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell only")
	}
	f := newGateFixture(t)
	setTestApprovalPolicy(t, f.svc, ApprovalPolicy{Mode: ApprovalModeTrusted, HighRiskExemptions: shellpolicy.AllHighRiskExemptions()})
	real, err := existingDirectory(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	if real != f.dir {
		f.dir = real
		if _, ok, err := f.svc.store.Update(devTestSID, func(rec *SessionRecord) { rec.WorktreePath = real; rec.ProjectDir = real }); err != nil || !ok {
			t.Fatal(err)
		}
	}
	for _, rel := range []string{"tools/sdk/bin/flutter", "test/one.dart", "test/two.dart", "scripts/check.sh", "build/tools/probe"} {
		p := filepath.Join(f.dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fixture-contents"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func devRequest(s *Service, method, source, query, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/hoxi/permission/project-grants?"+query, strings.NewReader(body))
	if source != "" {
		r.Header.Set(ApprovalSourceHeader, source)
	}
	w := httptest.NewRecorder()
	s.handleUnifiedPermissionRoutes(w, r)
	return w
}

func devReply(f *gateFixture, req map[string]any, scope, source, dir string) int {
	offer, _ := itemMetadata(req)[devOfferKey].(developmentGrant)
	data, _ := json.Marshal(map[string]any{"id": offer.ID, "requestID": req["id"], "scope": scope})
	return devRequest(f.svc, http.MethodPost, source, "directory="+url.QueryEscape(dir), string(data)).Code
}

func TestProjectGrantLifecycle(t *testing.T) {
	for _, scope := range []string{"session", "project"} {
		t.Run(scope, func(t *testing.T) {
			f := newDevelopmentFixture(t)
			events, closeEvents := f.svc.Subscribe(devTestSID)
			defer closeEvents()
			result := f.asyncHook(t, f.payload(devTestCommand, "", "conv-1"))
			req := waitForEvent(t, events, "permission.asked").Properties
			offer, ok := itemMetadata(req)[devOfferKey].(developmentGrant)
			if !ok || offer.Executable != "tools/sdk/bin/flutter" || offer.Kind != "project_sdk" || offer.Action != "test" || offer.ID == "" {
				t.Fatalf("offer missing: %+v", req)
			}
			for _, source := range []string{"tunnel", "lan", "relay", "", "unknown"} {
				if devReply(f, req, scope, source, f.dir) != 403 || devRequest(f.svc, "GET", source, "", "").Code != 403 || devRequest(f.svc, "DELETE", source, "id="+offer.ID, "").Code != 403 {
					t.Errorf("granted non-desktop %s", source)
				}
			}
			if devReply(f, req, scope, "desktop", t.TempDir()) != 403 || devReply(f, req, scope, "desktop", "") != 403 || devReply(f, req, "global", "desktop", f.dir) != 400 {
				t.Fatal("accepted wrong scope")
			}
			if devReply(f, req, scope, "desktop", f.dir) != 200 || waitDecision(t, result, "first").Decision != "auto_approve" {
				t.Fatal("grant failed")
			}
			if devReply(f, req, scope, "desktop", f.dir) == 200 {
				t.Fatal("replayed grant")
			}
			next := strings.ReplaceAll(devTestCommand, "one.dart", "two.dart")
			if d := waitDecision(t, f.asyncHook(t, f.payload(next, "", "conv-1")), "reuse"); d.Decision != "auto_approve" {
				t.Fatal(d)
			}
			rows := f.svc.audit.list(devTestSID, 4)
			if len(rows) != 2 || rows[0].Category != "project_sdk" || rows[1].Category != "project_sdk" || rows[1].Source != "desktop" {
				t.Fatalf("audit: %+v", rows)
			}
			store := f.svc.projectGrants
			if scope == "session" {
				grants := f.svc.listApprovalGrants(devTestSID, "")
				if len(grants) != 1 || grants[0].Kind != "development" || rows[0].Source != "grant" || rows[1].Decision != "always" || len(store.list()) != 0 {
					t.Fatalf("session: %+v %+v", grants, rows)
				}
				if f.svc.developmentGrantSource("other", offer) != "" || f.svc.revokeApprovalGrants(grants[0].ID, "", false) != 1 {
					t.Fatal("session isolation/revocation failed")
				}
			} else {
				if rows[0].Source != projectGrantSource || rows[1].Decision != "project" || !store.has(offer) || !newProjectGrantStore(store.path).has(offer) {
					t.Fatalf("project: %+v", rows)
				}
				data, err := os.ReadFile(store.path)
				if err != nil || strings.Contains(string(data), "one.dart") || strings.Contains(string(data), "fixture-contents") {
					t.Fatal("unexpected stored data")
				}
				if devRequest(f.svc, "DELETE", "desktop", "id="+offer.ID, "").Code != 200 || newProjectGrantStore(store.path).has(offer) {
					t.Fatal("project revocation failed")
				}
			}
			if f.svc.developmentGrantSource(devTestSID, offer) != "" {
				t.Fatal("grant survived revoke")
			}
		})
	}
}

func TestDevelopmentGrantRechecks(t *testing.T) {
	f := newDevelopmentFixture(t)
	s := f.svc
	for _, cmd := range []string{devTestCommand, `script=scripts/check.sh; "$script"`, `stage=build/tools; "$stage/probe" --help`} {
		if reason, g := s.developmentOffer(devTestSID, f.dir, cmd); g.ID == "" {
			t.Errorf("no offer: %s %s", reason, cmd)
		}
	}
	for _, pol := range []ApprovalPolicy{{Mode: ApprovalModeTrusted, Bash: "ask"}, {Mode: ApprovalModeTrusted, Bash: "smart"}, {Mode: ApprovalModeUnattended}, {Mode: ApprovalModeSmart}, {Mode: ApprovalModeManual}} {
		setTestApprovalPolicy(t, s, pol)
		if _, g := s.developmentOffer(devTestSID, f.dir, devTestCommand); g.ID != "" {
			t.Fatalf("relaxed policy %+v", pol)
		}
	}
	setTestApprovalPolicy(t, s, ApprovalPolicy{Mode: ApprovalModeTrusted})
	s.SetPermissionRulesSource(func() map[string]any { return map[string]any{"bash": map[string]any{"*": "deny"}} })
	if reason, g := s.developmentOffer(devTestSID, f.dir, devTestCommand); g.ID != "" || reason != "command_rule" {
		t.Fatal("ignored deny rule")
	}
	s.SetPermissionRulesSource(nil)
	for _, mutation := range []func(*SessionRecord){func(r *SessionRecord) { r.ReadOnlyPaths = []string{"test"} }, func(r *SessionRecord) { r.WorktreeWritesOnly = true }, func(r *SessionRecord) { r.Subagent = true }, func(r *SessionRecord) { r.SandboxMode = "worktree" }, func(r *SessionRecord) { r.ScheduleID = "task" }, func(r *SessionRecord) { r.ArchivedAt = 1 }} {
		rec, _ := s.store.Meta(devTestSID)
		rec.ID = "ses_restricted"
		mutation(&rec)
		if err := s.store.Put(rec); err != nil {
			t.Fatal(err)
		}
		if _, g := s.developmentOffer(rec.ID, f.dir, devTestCommand); g.ID != "" {
			t.Fatal("offered for restricted session")
		}
	}
	for _, rel := range []string{"test/one.dart", "tools/sdk/bin/flutter"} {
		p := filepath.Join(f.dir, rel)
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(f.dir, "test/two.dart"), p); err != nil {
			t.Fatal(err)
		}
		if _, g := s.developmentOffer(devTestSID, f.dir, devTestCommand); g.ID != "" {
			t.Fatal("accepted symlink")
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("fixture"), 0700); err != nil {
			t.Fatal(err)
		}
	}
}

func TestProjectGrantStaleAndStorageFailure(t *testing.T) {
	for _, problem := range []string{"changed", "unwritable", "expired", "canceled", "policy"} {
		t.Run(problem, func(t *testing.T) {
			f := newDevelopmentFixture(t)
			events, unsub := f.svc.Subscribe(devTestSID)
			defer unsub()
			result := f.asyncHook(t, f.payload(devTestCommand, "", "conv-1"))
			req := waitForEvent(t, events, "permission.asked").Properties
			id := req["id"].(string)
			switch problem {
			case "changed":
				if err := os.WriteFile(filepath.Join(f.dir, "tools/sdk/bin/flutter"), []byte("updated"), 0700); err != nil {
					t.Fatal(err)
				}
			case "unwritable":
				if err := os.Mkdir(f.svc.projectGrants.path, 0700); err != nil {
					t.Fatal(err)
				}
			case "expired":
				f.svc.gate.mu.Lock()
				f.svc.gate.pending[id].expiresAt = time.Now().Add(-time.Minute)
				f.svc.gate.mu.Unlock()
			case "canceled":
				f.svc.cancelPendingSessionApprovals(devTestSID, "stopped")
			case "policy":
				setTestApprovalPolicy(t, f.svc, ApprovalPolicy{Mode: ApprovalModeManual})
			}
			if devReply(f, req, "project", "desktop", f.dir) == 200 || len(f.svc.projectGrants.list()) != 0 {
				t.Fatal("grant survived failed check")
			}
			if problem != "canceled" {
				f.reply(t, id, "reject", "")
			}
			if waitDecision(t, result, "reject").Decision != "deny" {
				t.Fatal("failed grant approved")
			}
		})
	}
}

func TestDevelopmentGrantPendingScopeAndChildIsolation(t *testing.T) {
	f := newDevelopmentFixture(t)
	s := f.svc
	events, unsub := s.Subscribe(devTestSID)
	defer unsub()
	rec, _ := s.store.Meta(devTestSID)
	start := func(cred hookCredential, cmd string, explicit bool) <-chan bool {
		result := make(chan bool, 1)
		go func() {
			ok, _ := s.gateCommand(httptest.NewRequest(http.MethodPost, "/", nil), cred, rec, approvalAsk{command: cmd, cwd: f.dir, source: cred.runtime, callID: "same-step", forceAsk: explicit})
			result <- ok
		}()
		return result
	}
	await := func(result <-chan bool, want bool) {
		t.Helper()
		select {
		case ok := <-result:
			if ok != want {
				t.Fatalf("got %v, want %v", ok, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("missing approval result")
		}
	}
	parent := hookCredential{runtime: string(RuntimeNative), sessionID: devTestSID}
	first := start(parent, devTestCommand, false)
	req := waitForEvent(t, events, "permission.asked").Properties
	second := start(parent, strings.Replace(devTestCommand, "one.dart", "two.dart", 1), false)
	other := waitForEvent(t, events, "permission.asked").Properties
	if req["id"] == other["id"] {
		t.Fatal("different commands coalesced")
	}
	if devReply(f, req, "project", "desktop", f.dir) != 200 {
		t.Fatal("cannot grant")
	}
	await(first, true)
	await(second, true)
	for _, caseType := range []string{"synthetic", "subagent", "explicit", "different-action", "different-content"} {
		cred := parent
		cmd := devTestCommand
		switch caseType {
		case "synthetic":
			cred.syntheticChild = true
		case "subagent":
			cred.subagentSessionID = "ses_child"
		case "different-action":
			cmd = strings.Replace(cmd, " test ", " analyze ", 1)
		case "different-content":
			if err := os.WriteFile(filepath.Join(f.dir, "tools/sdk/bin/flutter"), []byte("replacement"), 0700); err != nil {
				t.Fatal(err)
			}
		}
		pending := start(cred, cmd, caseType == "explicit")
		asked := waitForEvent(t, events, "permission.asked").Properties
		if !strings.HasPrefix(caseType, "different-") && itemMetadata(asked)[devOfferKey] != nil {
			t.Fatalf("%s got offer", caseType)
		}
		f.reply(t, asked["id"].(string), "reject", "")
		await(pending, false)
	}
}

func TestDevelopmentGrantRechecksRulesAfterHash(t *testing.T) {
	f := newDevelopmentFixture(t)
	checks := 0
	f.svc.SetPermissionRulesSource(func() map[string]any {
		checks++
		if checks > 1 {
			return map[string]any{"bash": "deny"}
		}
		return nil
	})
	if reason, g := f.svc.developmentOffer(devTestSID, f.dir, devTestCommand); reason != "command_rule" || g.ID != "" {
		t.Fatal("stale policy allowed a grant")
	}
}

func TestProjectGrantCorruptStore(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, projectGrantFile)
	if err := os.WriteFile(file, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	s := newProjectGrantStore(filepath.Join(dir, "sessions.json"))
	backups, _ := filepath.Glob(file + ".corrupt-*")
	if len(s.list()) != 0 || len(backups) != 1 {
		t.Fatal("corrupt project grants must fail closed and be backed up")
	}
}

func TestDevelopmentGrantReuseRecheckFailureAuditsRejection(t *testing.T) {
	for _, tc := range []struct {
		name         string
		failOnCall   int
		wantRowCount int
	}{
		{name: "pre_audit_recheck", failOnCall: 1, wantRowCount: 1},
		{name: "post_audit_recheck", failOnCall: 2, wantRowCount: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDevelopmentFixture(t)
			s := f.svc
			_, grant := s.developmentOffer(devTestSID, f.dir, devTestCommand)
			if grant.ID == "" {
				t.Fatal("expected initial development offer")
			}
			grant.CreatedAt = time.Now().UnixMilli()
			staged, err := s.projectGrants.stage([]developmentGrant{grant})
			if err != nil {
				t.Fatalf("stage project grant: %v", err)
			}
			if err := s.projectGrants.commit(staged, []developmentGrant{grant}); err != nil {
				t.Fatalf("commit project grant: %v", err)
			}

			rec, _ := s.store.Meta(devTestSID)
			cred := hookCredential{runtime: string(RuntimeNative), sessionID: devTestSID}
			recheckCalls := 0
			s.SetPermissionRulesSource(func() map[string]any {
				if strings.Contains(string(debug.Stack()), "verifyApprovedDevelopment") {
					recheckCalls++
					// Each verifyApprovedDevelopment invokes developmentOffer (2 rule checks).
					if (recheckCalls+1)/2 >= tc.failOnCall {
						return map[string]any{"bash": "deny"}
					}
				}
				return nil
			})
			ok, reason := s.gateCommand(httptest.NewRequest(http.MethodPost, "/", nil), cred, rec, approvalAsk{
				command: devTestCommand,
				cwd:     f.dir,
				source:  cred.runtime,
				callID:  "call-recheck-fail",
			})
			if ok || !strings.Contains(reason, "changed before execution") {
				t.Fatalf("expected recheck denial, got ok=%v reason=%q", ok, reason)
			}
			rows := s.audit.list(devTestSID, 10)
			if len(rows) != tc.wantRowCount {
				t.Fatalf("expected %d audit row(s), got %+v", tc.wantRowCount, rows)
			}
			if rows[0].Decision != "reject" || rows[0].Source != "system" || !strings.Contains(rows[0].Message, "changed before execution") {
				t.Fatalf("expected latest audit entry to be system reject, got %+v", rows[0])
			}
		})
	}
}
