package gateway

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/computer"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/workspace"
)

func TestComputerOwnerUsesBoundProjectNotCurrentRoot(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	other := t.TempDir()
	root := t.TempDir()
	store := workspace.NewStore("")
	projectID := saveTestWorkspaceProfile(t, store, "Portal <test>", "#5EA0F7", root)
	svc := runner.NewService(other, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.Store().ClosePersistence()
	app := computer.App{ID: "1:1", PID: 1, Name: "Fixture", Path: "/fixture", Started: "1"}
	g := &Gateway{rootDir: other, workspaces: store, runner: svc, computer: computer.NewWithBackend(&grantDesktop{app: app})}
	scope := computer.Scope{SessionID: "ses_owner", Directory: filepath.Join(root, ".hoxi", "worktrees", "random-id")}
	if err := svc.Store().Put(runner.SessionRecord{
		ID: scope.SessionID, ProjectID: projectID, WorktreePath: scope.Directory, ProjectDir: root,
		Title: "UI\nreview\u202e</script>", Runtime: "native",
	}); err != nil {
		t.Fatal(err)
	}
	owner := g.computerOwnerFor(scope)
	if owner.ProjectID != projectID || owner.ProjectName != "Portal <test>" || owner.SessionTitle != "UI review </script>" {
		t.Fatalf("wrong owner: %+v", owner)
	}
	wrong := g.computerOwnerFor(computer.Scope{SessionID: scope.SessionID, Directory: other})
	if wrong.SessionTitle != "" || wrong.ProjectID == projectID || wrong.ProjectName != filepath.Base(other) {
		t.Fatalf("read metadata for the wrong binding: %+v", wrong)
	}
	if got := (&Gateway{}).computerOwnerFor(scope); got.ProjectName != filepath.Base(root) || got.SessionTitle != "" {
		t.Fatalf("worktree fallback exposed a generated name: %+v", got)
	}
	if g.computerGrantForUI(nil) != nil {
		t.Fatal("missing grant must stay null")
	}
	g.initComputerHUD()
	defer g.closeComputerHUD()
	host := newFakeOverlayHost(true)
	g.setComputerOverlayHost(host)
	g.SetComputerAppConfirmation(func(_ context.Context, c ComputerAppConfirmation) (bool, error) {
		if c.ProjectName != owner.ProjectName || c.SessionTitle != owner.SessionTitle || c.Scope != scope {
			t.Fatalf("wrong consent: %+v", c)
		}
		return true, nil
	})
	if _, _, err := g.grantComputerApp(context.Background(), scope, app, "en-US", true, false); err != nil {
		t.Fatal(err)
	}
	html := host.opened[computerHUDKey].HTML
	if !strings.Contains(html, `"projectName":"Portal \u003ctest\u003e"`) || !strings.Contains(html, `UI review \u003c/script\u003e`) || strings.Contains(html, "random-id") {
		t.Fatal("HUD should contain safe labels and no worktree path")
	}
	host.emitMessage(computerHUDKey, `{"action":"ready"}`)
	if len(host.dispatched[computerHUDKey]) != 1 || !strings.Contains(host.dispatched[computerHUDKey][0], `"primary":true`) {
		t.Fatal("webview ready did not refresh the current owner")
	}
}

func TestComputerPrimaryGrantTracksInputAcrossIdlePolls(t *testing.T) {
	g := &Gateway{}
	grants := []computer.Grant{
		{Scope: computer.Scope{SessionID: "ses_a"}, LastActionAt: 50},
		{Scope: computer.Scope{SessionID: "ses_b"}, LastActionAt: 70},
	}
	check := func(index int) {
		t.Helper()
		ui := g.computerGrantsForUI(grants)
		if !ui[index].Primary || ui[1-index].Primary {
			t.Fatalf("want primary %d, got %+v", index, ui)
		}
	}
	check(1)
	grants[0].InFlight = true
	check(0)
	grants[1].YieldingToUser = true
	check(1)
	grants[1].Paused = true
	check(0)
	grants[0].InFlight, grants[1].YieldingToUser, grants[1].Paused = false, false, false
	grants[0].BlockedAction = "click"
	check(0)
}

func TestComputerHUDTargetsSelectedRowAndRejectsStaleButtons(t *testing.T) {
	desktop := &grantDesktop{app: computer.App{ID: "1:1", PID: 1, Name: "One", Path: "/one", Started: "1"}}
	svc := computer.NewWithBackend(desktop)
	g := &Gateway{computer: svc}
	g.initComputerHUD()
	defer g.closeComputerHUD()
	host := newFakeOverlayHost(true)
	g.setComputerOverlayHost(host)
	a := computer.Scope{SessionID: "ses_a", Directory: t.TempDir()}
	b := computer.Scope{SessionID: "ses_b", Directory: t.TempDir()}
	if _, err := svc.Authorize(context.Background(), a, desktop.app.ID); err != nil {
		t.Fatal(err)
	}
	desktop.app = computer.App{ID: "2:2", PID: 2, Name: "Two", Path: "/two", Started: "2"}
	if _, err := svc.Authorize(context.Background(), b, desktop.app.ID); err != nil {
		t.Fatal(err)
	}
	var payload computerHUDPayload
	if err := json.Unmarshal([]byte(host.dispatched[computerHUDKey][0]), &payload); err != nil || len(payload.Grants) != 2 || !payload.Grants[0].Primary || payload.Grants[1].ProjectName != filepath.Base(b.Directory) {
		t.Fatalf("expected two labeled grants, got %+v (%v)", payload, err)
	}
	host.emitMessage(computerHUDKey, `{"action":"expand","expanded":true}`)
	if h := host.updates[computerHUDKey][0].Height; h == nil || *h <= computerHUDHeight || *h > computerHUDMaxHeight {
		t.Fatal("list size outside HUD limits")
	}
	controlID := payload.Grants[1].ControlID
	host.emitMessage(computerHUDKey, `{"action":"inspect","sessionID":"ses_b","appID":"2:2","controlID":"`+controlID+`"}`)
	if intent, ok := g.ConsumeDesktopIntent(); !ok || intent.SessionID != b.SessionID || intent.Directory != b.Directory {
		t.Fatalf("inspected the wrong session: %+v", intent)
	}
	host.emitMessage(computerHUDKey, `{"action":"pause","sessionID":"ses_b","appID":"2:2","paused":true,"controlID":"`+controlID+`"}`)
	if svc.Current(a).Paused || !svc.Current(b).Paused {
		t.Fatal("pause affected a different grant")
	}
	old := computer.GrantTarget{AppID: desktop.app.ID, ControlID: svc.Current(b).ControlID}
	svc.Revoke(b)
	if _, err := svc.Authorize(context.Background(), b, desktop.app.ID); err != nil {
		t.Fatal(err)
	}
	if svc.SetAutoApproveForGrant(b, old, true) || svc.SetYieldForGrant(b, old, false) || svc.SetExecutionModeForGrant(b, old, computer.ExecutionModeForeground) == nil || svc.RevokeGrant(b, old) {
		t.Fatal("stale controls changed a fresh authorization of the same app")
	}
	svc.Pause(b, true)
	if svc.PauseForGrant(b, old, false) {
		t.Fatal("stale resume affected a new grant")
	}
	host.emitMessage(computerHUDKey, `{"action":"pause","sessionID":"ses_b","appID":"2:2","paused":false,"controlID":"`+old.ControlID+`"}`)
	host.emitMessage(computerHUDKey, `{"action":"pause","sessionID":"ses_b","appID":"1:1","paused":false,"controlID":"`+svc.Current(b).ControlID+`"}`)
	host.emitMessage(computerHUDKey, `{"action":"pause","paused":true}`)
	host.emitMessage(computerHUDKey, `{"action":"inspect","sessionID":"ses_unknown","appID":"1:1"}`)
	if _, ok := g.ConsumeDesktopIntent(); ok || svc.Current(a).Paused || !svc.Current(b).Paused {
		t.Fatal("mismatched row retargeted to a live grant")
	}
	host.emitMessage(computerHUDKey, `{"action":"stop"}`)
	if len(svc.ActiveGrants()) != 0 {
		t.Fatal("global stop must revoke every grant")
	}
}
