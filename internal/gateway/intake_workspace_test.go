package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/intake"
	"github.com/hoxiai/hoxi/internal/runner"
)

type intakeWorkspaceEngine struct {
	captureNativeEngine
	inspect func(context.Context, runner.NativeTurnRequest) error
}

func (e *intakeWorkspaceEngine) RunTurn(ctx context.Context, req runner.NativeTurnRequest) error {
	if err := e.inspect(ctx, req); err != nil {
		return err
	}
	return e.captureNativeEngine.RunTurn(ctx, req)
}

func TestExistingIntakeLinkDiscoversNewWorkspaceFolderReadOnly(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	project := initGatewayGitRepo(t)
	ref, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	other, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	refFile := filepath.Join(ref, "fixture.txt")
	if err := os.WriteFile(refFile, []byte("read-only reference"), 0o600); err != nil {
		t.Fatal(err)
	}
	gw := New(0, "test-pass", project, nil, nil)
	t.Cleanup(gw.CloseBrowser)
	if _, err := gw.runner.UpdateApprovalPolicy(runner.ApprovalPolicy{Mode: runner.ApprovalModeTrusted}); err != nil {
		t.Fatal(err)
	}
	bridge := &gatewayIntakeSessions{runner: gw.runner}
	svc := intake.NewService(filepath.Join(t.TempDir(), "intake.json"), nil, bridge, nil)
	t.Cleanup(svc.Close)
	pub, err := svc.CreateLink(intake.CreateLinkInput{Directory: project, Label: "QA"})
	if err != nil {
		t.Fatal(err)
	}
	token := strings.TrimPrefix(pub.PortalPath, "/qa/")
	link, err := svc.AuthorizePortalToken(token)
	if err != nil {
		t.Fatal(err)
	}

	// The host adds a folder to the current project after sharing the link.
	id, err := gw.workspaces.EnsureProjectForDirectory(project)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	gw.workspaces.RegisterRoutes(mux)
	update, err := json.Marshal(map[string]any{"name": "QA Workspace", "folders": []map[string]any{
		{"path": project, "isPrimary": true}, {"path": ref},
	}})
	if err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodPut, "/api/hoxi/workspaces/"+id, bytes.NewReader(update)))
	if response.Code != http.StatusOK {
		t.Fatalf("workspace update: %d %s", response.Code, response.Body.String())
	}

	seen := make(chan error, 1)
	engine := &intakeWorkspaceEngine{inspect: func(ctx context.Context, req runner.NativeTurnRequest) error {
		err := func() error {
			if !strings.Contains(req.System, fmt.Sprintf("Active Git worktree: %q", req.WorktreeDir)) ||
				!strings.Contains(req.System, fmt.Sprintf("- %q", ref)) || !strings.Contains(req.System, "read-only reference") {
				return fmt.Errorf("system lacks the active worktree or new reference: %s", req.System)
			}
			if strings.Contains(req.System, other) || !strings.Contains(req.UserPrompt, other) {
				return fmt.Errorf("tester path was not kept in the untrusted report")
			}
			call := func(tool, id string, read bool, args map[string]string) error {
				raw, _ := json.Marshal(args)
				return req.PermissionHook(ctx, runner.NativePermissionRequest{
					SessionID: req.SessionID, CallID: id, ToolName: tool, IsRead: read, Input: raw,
				})
			}
			// Avoid wedging the test if a regression asks before a normal read.
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, time.Second)
			defer cancel()
			if err := call("glob", "find_reference", true, map[string]string{"path": ref, "pattern": "*.txt"}); err != nil {
				return fmt.Errorf("find reference file: %w", err)
			}
			if err := call("read", "read_reference", true, map[string]string{"filePath": refFile}); err != nil {
				return fmt.Errorf("read reference file: %w", err)
			}
			if err := call("write", "write_reference", false, map[string]string{"filePath": refFile}); err == nil || !strings.Contains(err.Error(), "only edit its isolated worktree") {
				return fmt.Errorf("reference write must be denied even in trusted mode, got %v", err)
			}
			if err := call("write", "write_worktree", false, map[string]string{"filePath": filepath.Join(req.WorktreeDir, "fix.txt")}); err != nil {
				return fmt.Errorf("in-worktree edit blocked: %w", err)
			}
			return nil
		}()
		seen <- err
		return err
	}}
	gw.runner.SetNativeEngine(engine)
	item, err := svc.SubmitPortalTask(link, intake.SubmitTaskInput{Title: "QA regression", Description: "See " + other})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	approved, err := svc.ApproveAndRun(ctx, intake.ApproveTaskInput{TaskID: item.ID, Provider: "native"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-seen:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatalf("QA engine did not start; tasks=%+v", svc.ListDesktopTasks(project))
	}
	rec, ok := gw.runner.Store().Meta(approved.SessionID)
	if !ok || !rec.WorktreeWritesOnly || rec.SandboxModeValue() != "worktree" {
		t.Fatalf("expected persisted isolated task write scope, got %+v", rec)
	}
	if raw, err := os.ReadFile(refFile); err != nil || string(raw) != "read-only reference" {
		t.Fatalf("reference changed: %q, %v", raw, err)
	}
	for {
		items := svc.ListDesktopTasks(project)
		if len(items) == 1 && items[0].Status != intake.StatusRunning {
			if items[0].Status != intake.StatusSucceeded || strings.TrimSpace(items[0].Summary) == "" {
				t.Fatalf("QA repair did not finish with a summary: %+v", items[0])
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("QA repair did not finish")
		case <-time.After(10 * time.Millisecond):
		}
	}
}
