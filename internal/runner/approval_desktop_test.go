package runner

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const desktopTestSession = "ses_agy_gate"

func testDesktopAction() DesktopApproval {
	return DesktopApproval{
		Permission: "hoxi_extension_review", Pattern: "Review revision 1", Description: "Check this revision",
		Arguments: `{"revision":1}`, ScopeIDs: map[string]string{"targetId": "first"},
	}
}

func beginDesktopApproval(t *testing.T, f *gateFixture, ctx context.Context) (string, <-chan error) {
	t.Helper()
	events, unsub := f.svc.Subscribe(desktopTestSession)
	defer unsub()
	result := make(chan error, 1)
	action := testDesktopAction()
	go func() { result <- f.svc.RequestDesktopApproval(ctx, desktopTestSession, f.dir, action) }()
	item := waitForEvent(t, events, "permission.asked").Properties
	id := firstString(item["id"])
	action.ScopeIDs["targetId"] = "later"
	meta := itemMetadata(item)
	if !strings.HasPrefix(id, desktopApprovalPrefix) || item["sessionID"] != desktopTestSession || item["directory"] != f.dir ||
		meta["targetId"] != "first" || meta["desktopOnly"] != true || meta["destructive"] != true ||
		meta["args"] != action.Arguments || len(stringList(item["always"])) != 0 {
		t.Fatalf("invalid desktop review: %+v", item)
	}
	if deadline, ok := ctx.Deadline(); ok && item["expiresAt"].(int64) > deadline.UnixMilli() {
		t.Fatal("approval outlives caller deadline")
	}
	return id, result
}

func desktopTestReply(s *Service, id, dir, body string, sources ...string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/api/hoxi/permission/"+url.PathEscape(id)+"/reply?directory="+url.QueryEscape(dir), strings.NewReader(body))
	for _, source := range sources {
		r.Header.Add(ApprovalSourceHeader, source)
	}
	w := httptest.NewRecorder()
	s.handleUnifiedPermissionRoutes(w, r)
	return w
}

func TestDesktopApprovalRequiresExplicitOnceAcrossModes(t *testing.T) {
	for _, mode := range []string{ApprovalModeManual, ApprovalModeAuto, ApprovalModeSmart, ApprovalModeTrusted} {
		t.Run(mode, func(t *testing.T) {
			f := newGateFixture(t)
			defer f.revoke()
			setTestApprovalPolicy(t, f.svc, ApprovalPolicy{Mode: mode})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			id, result := beginDesktopApproval(t, f, ctx)
			f.svc.reconcilePendingApprovals()
			const once = `{"reply":"once","clientRequestId":"test-once"}`
			other := t.TempDir()
			for _, tc := range []struct {
				dir, body string
				sources   []string
			}{
				{f.dir, once, nil}, {f.dir, once, []string{"unknown"}}, {f.dir, once, []string{"desktop", "relay"}},
				{f.dir, once, []string{"tunnel"}}, {f.dir, once, []string{"lan"}}, {f.dir, `{"reply":"reject"}`, []string{"relay"}},
				{f.dir, `{"reply":"always"}`, []string{"desktop"}}, {f.dir, `{"reply":"once","grantClass":true}`, []string{"desktop"}},
				{other, once, []string{"desktop"}}, {"", once, []string{"desktop"}},
			} {
				if w := desktopTestReply(f.svc, id, tc.dir, tc.body, tc.sources...); w.Code != http.StatusForbidden {
					t.Fatalf("invalid reply %+v: %d %s", tc, w.Code, w.Body)
				}
			}
			if w := desktopTestReply(f.svc, id, f.dir, once, "desktop"); w.Code != http.StatusOK {
				t.Fatalf("desktop: %d %s", w.Code, w.Body)
			}
			if err := <-result; err != nil {
				t.Fatal(err)
			}
			if w := desktopTestReply(f.svc, id, f.dir, once, "desktop"); w.Code != 200 || w.Header().Get("X-Hoxi-Deduplicated") != "true" {
				t.Fatalf("local retry lost its receipt: %d %s", w.Code, w.Body)
			}
			for _, w := range []*httptest.ResponseRecorder{
				desktopTestReply(f.svc, id, f.dir, once, "relay"), desktopTestReply(f.svc, " "+id, f.dir, once, "tunnel"),
				desktopTestReply(f.svc, id, other, once, "desktop"), desktopTestReply(f.svc, id, f.dir, once),
			} {
				if w.Code != 403 || w.Header().Get("X-Hoxi-Deduplicated") != "" {
					t.Fatalf("exposed receipt: %d %s", w.Code, w.Body)
				}
			}
			for source, want := range map[string]int{"desktop": 200, "tunnel": 403, "unexpected": 403} {
				req := httptest.NewRequest("GET", "/api/hoxi/requests/test-once?kind=permission_reply&scope="+id+"&directory="+url.QueryEscape(f.dir), nil)
				req.Header.Set(ApprovalSourceHeader, source)
				w := httptest.NewRecorder()
				f.svc.handleInspectRequest(w, req)
				if w.Code != want {
					t.Fatalf("inspect %s: %d %s", source, w.Code, w.Body)
				}
			}
			rows := f.svc.audit.list(desktopTestSession, 10)
			if len(rows) != 1 || rows[0].Decision != "once" || rows[0].Source != "desktop" || !rows[0].Destructive {
				t.Fatalf("unexpected audit: %+v", rows)
			}
		})
	}
}

func TestDesktopApprovalLifecycleRejects(t *testing.T) {
	for _, reason := range []string{"reject", "cancel", "timeout", "stop", "archive", "delete", "close", "unattended", "replaced", "denied"} {
		t.Run(reason, func(t *testing.T) {
			f := newGateFixture(t)
			defer f.revoke()
			if reason == "timeout" {
				f.svc.gate.waitLimit = 30 * time.Millisecond
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			id, result := beginDesktopApproval(t, f, ctx)
			switch reason {
			case "cancel":
				cancel()
			case "stop":
				f.svc.AbortSession(desktopTestSession)
			case "archive":
				if _, changed, err := f.svc.SetSessionAutoArchived(desktopTestSession, time.Now().UnixMilli()); err != nil || !changed {
					t.Fatalf("archive: %v %v", changed, err)
				}
			case "delete":
				if err := f.svc.DeleteConversation(ctx, desktopTestSession); err != nil {
					t.Fatal(err)
				}
			case "close":
				f.svc.CloseAll()
			case "unattended":
				if _, err := f.svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeUnattended}); err != nil {
					t.Fatal(err)
				}
			case "reject", "replaced", "denied":
				body := `{"reply":"reject"}`
				if reason == "replaced" {
					if err := os.Rename(f.dir, f.dir+"-old"); err != nil {
						t.Fatal(err)
					}
					if err := os.Mkdir(f.dir, 0o700); err != nil {
						t.Fatal(err)
					}
					body = `{"reply":"once"}`
				} else if reason == "denied" {
					if _, _, err := f.svc.store.Update(desktopTestSession, func(rec *SessionRecord) {
						rec.DeniedTools = []string{testDesktopAction().Permission}
					}); err != nil {
						t.Fatal(err)
					}
					body = `{"reply":"once"}`
				}
				if w := desktopTestReply(f.svc, id, f.dir, body, "desktop"); w.Code != 200 {
					t.Fatalf("reply: %d %s", w.Code, w.Body)
				}
			}
			select {
			case err := <-result:
				if err == nil || f.svc.HasPendingApproval(desktopTestSession) || f.tracker.Snapshot().Attention != 0 {
					t.Fatalf("expected denial and cleanup, got %v", err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("desktop approval did not settle")
			}
			if reason == "close" || reason == "unattended" || reason == "denied" || reason == "archive" {
				if err := f.svc.RequestDesktopApproval(ctx, desktopTestSession, f.dir, testDesktopAction()); err == nil {
					t.Fatal("another request should not be admitted")
				}
			}
		})
	}
}

func TestDesktopApprovalInvalidInputAndSession(t *testing.T) {
	f := newGateFixture(t)
	defer f.revoke()
	f.svc.gate.waitLimit = 50 * time.Millisecond
	for _, tc := range []struct{ session, dir string }{{"ses_missing", f.dir}, {desktopTestSession, t.TempDir()}, {desktopTestSession, ""}} {
		if err := f.svc.RequestDesktopApproval(t.Context(), tc.session, tc.dir, testDesktopAction()); err == nil {
			t.Fatal("invalid session accepted", tc)
		}
	}
	for _, change := range []func(*DesktopApproval){
		func(a *DesktopApproval) { a.Permission = "bash" }, func(a *DesktopApproval) { a.Surface = "unknown" },
		func(a *DesktopApproval) { a.Arguments = `null` }, func(a *DesktopApproval) { a.Arguments = `{"bad"` },
		func(a *DesktopApproval) { a.ScopeIDs["desktopOnly"] = "false" }, func(a *DesktopApproval) { a.ScopeIDs["targetId"] = "" },
	} {
		a := testDesktopAction()
		change(&a)
		if err := f.svc.RequestDesktopApproval(t.Context(), desktopTestSession, f.dir, a); err == nil {
			t.Fatalf("invalid action accepted: %+v", a)
		}
	}
	if rows := f.svc.audit.list("", 10); len(rows) != 0 {
		t.Fatalf("invalid request reached the gate: %+v", rows)
	}
}

func TestDesktopApprovalDrainedReplyCannotBeAnsweredTwice(t *testing.T) {
	g := newApprovalGate()
	pa := &pendingApproval{desktopOnce: true, expiresAt: time.Now().Add(time.Minute), reply: make(chan approvalReply, 1)}
	id := desktopApprovalPrefix + "test"
	g.pending[id] = pa
	answer := approvalReply{Reply: "once", Source: "desktop"}
	if !g.deliverReplyWithClassGrants(id, pa, answer, nil, "desktop") {
		t.Fatal("first reply lost")
	}
	<-pa.reply
	if g.deliverReplyWithClassGrants(id, pa, answer, nil, "desktop") {
		t.Fatal("accepted another answer before pending cleanup")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pa = &pendingApproval{desktopOnce: true, callerDone: ctx.Done(), expiresAt: time.Now().Add(time.Minute), reply: make(chan approvalReply, 1)}
	g.pending[id] = pa
	if g.deliverReplyWithClassGrants(id, pa, answer, nil, "desktop") {
		t.Fatal("reply accepted after cancellation but before waiter cleanup")
	}
}

func TestDesktopApprovalSessionLifetime(t *testing.T) {
	f := newGateFixture(t)
	defer f.revoke()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	id, result := beginDesktopApproval(t, f, ctx)
	f.svc.finishTurnApprovals(desktopTestSession, "another turn ended")
	if w := desktopTestReply(f.svc, id, f.dir, `{"reply":"once"}`, "desktop"); w.Code != 200 {
		t.Fatalf("independent desktop review lost: %d %s", w.Code, w.Body)
	}
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	// Simulate a blocked deletion of an execution handle: the session is
	// still in the store but cannot accept approvals until cleanup returns.
	finish := f.svc.gate.beginSessionDeletion(desktopTestSession)
	err := f.svc.RequestDesktopApproval(ctx, desktopTestSession, f.dir, testDesktopAction())
	finish()
	if err == nil || ctx.Err() != nil || len(f.svc.gate.deletingSessions) != 0 {
		t.Fatalf("deletion did not block admission or release its marker: %v", err)
	}
	// A failed deletion must not permanently poison the original session.
	id, result = beginDesktopApproval(t, f, ctx)
	if w := desktopTestReply(f.svc, id, f.dir, `{"reply":"reject"}`, "desktop"); w.Code != 200 || <-result == nil {
		t.Fatal("session failed to recover after deletion ended")
	}
}

func TestDesktopApprovalReceiptAfterRestart(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(t.TempDir(), "sessions.json")
	s := NewService(root, nil, nil, path)
	const id = desktopApprovalPrefix + "restart"
	s.ledger.completeRequest(RequestKindPermissionReply, id, desktopTestSession, "retry", PermissionReplyDigest(id, "once", "", false),
		200, []byte("true\n"), map[string]string{"reply": "once", "directory": normalizeComparePath(root)})
	s.CloseAll()
	s.store.ClosePersistence()
	s = NewService(root, nil, nil, path)
	defer s.CloseAll()
	const body = `{"reply":"once","clientRequestId":"retry"}`
	for source, want := range map[string]int{"desktop": 200, "tunnel": 403, "relay": 403, "lan": 403} {
		if w := desktopTestReply(s, id, root, body, source); w.Code != want {
			t.Fatalf("%s retry after restart: %d %s", source, w.Code, w.Body)
		}
	}
}
