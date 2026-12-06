package runner

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/sandbox"
	"github.com/hoxiai/hoxi/internal/subproc"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestConfineRuntimeCommandDisabled(t *testing.T) {
	t.Parallel()
	svc := &Service{}
	bin, args, err := svc.confineRuntimeCommand(SessionRecord{WorktreePath: t.TempDir()}, "/bin/echo", []string{"hi"})
	if err != nil {
		t.Fatal(err)
	}
	if bin != "/bin/echo" || len(args) != 1 || args[0] != "hi" {
		t.Fatalf("disabled sandbox must not wrap: %s %#v", bin, args)
	}
}

func TestIsolatedTaskRejectsUnconfinedCLIs(t *testing.T) {
	svc := &Service{}
	for _, runtime := range []string{string(RuntimeQoder), string(RuntimeCodeBuddy), "opencode"} {
		rec := SessionRecord{Runtime: runtime, WorktreeWritesOnly: true}
		bin, args, err := svc.confineRuntimeCommand(rec, "/bin/echo", []string{"hi"})
		if !errors.Is(err, errIsolatedTaskNeedsCommandSandbox) || bin != "" || len(args) != 0 {
			t.Errorf("%s subprocess may start unconfined: %q %v %v", runtime, bin, args, err)
		}
	}
}

func TestIsolatedTaskCommandProfileKeepsTempCheckoutsReadOnly(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo, ref := filepath.Join(base, "repo"), filepath.Join(base, "reference")
	worktree := filepath.Join(repo, ".hoxi", "worktrees", "ses_task")
	editable := filepath.Join(worktree, "editable")
	for _, dir := range []string{filepath.Join(repo, ".git"), editable, ref} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	svc := NewService(repo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	svc.SetProjectResolver(multiRootStubResolver{id: "proj_multi", roots: []string{repo, ref}})
	for _, tc := range []struct {
		name    string
		scope   []string
		allowed string
	}{
		{name: "worktree", allowed: worktree},
		{name: "scoped worktree", scope: []string{"editable"}, allowed: editable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := SessionRecord{ID: "ses_task", Runtime: string(RuntimeNative), ProjectID: "proj_multi",
				ProjectDir: repo, WorktreePath: worktree, SandboxMode: "worktree", CommandSandbox: true,
				WorktreeWritesOnly: true, WritablePaths: tc.scope}
			profile, err := svc.runtimeCommandProfile(rec)
			if err != nil {
				t.Fatal(err)
			}
			repoRule := sandbox.PathRule{Path: repo, Kind: sandbox.PathSubtree}
			allowed := []sandbox.PathRule{{Path: tc.allowed, Kind: sandbox.PathSubtree}}
			var restrictions int
			for _, restriction := range profile.Filesystem.WriteRestrictions {
				if restriction.Root == repoRule {
					restrictions++
					if !slices.Equal(restriction.AllowWrite, allowed) {
						t.Fatalf("unexpected primary checkout exemptions: %v", restriction.AllowWrite)
					}
				}
			}
			if restrictions != 1 {
				t.Fatalf("want one primary checkout restriction, got %d", restrictions)
			}
			refRule := sandbox.PathRule{Path: ref, Kind: sandbox.PathSubtree}
			if !slices.Contains(profile.Filesystem.DenyWrite, refRule) || !slices.Contains(profile.Filesystem.DenyExec, refRule) {
				t.Fatal("reference is not explicitly protected by the command profile")
			}
			if !sandbox.CanApply() {
				t.Log("OS sandbox cannot be applied here; verified profile rules only")
				return
			}
			blocked := []string{filepath.Join(repo, "primary.txt"), filepath.Join(ref, "reference.txt"), filepath.Join(repo, ".git", "metadata")}
			if len(tc.scope) > 0 {
				blocked = append(blocked, filepath.Join(worktree, "outside-allowlist.txt"))
			}
			probe := filepath.Join(tc.allowed, "editable.txt")
			args := []string{"-c", `printf ok > "$1" || exit 1; shift; for path do (printf unsafe > "$path") && exit 2; done; exit 0`, "sh", probe}
			bin, args, err := svc.confineRuntimeCommand(rec, "/bin/sh", append(args, blocked...))
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			cmd := subproc.CommandContext(ctx, bin, args...)
			cmd.Dir = worktree
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("confined command did not enforce writes: %v\n%s", err, out)
			}
			for _, path := range blocked {
				if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("blocked path %s did not remain absent: %v", path, err)
				}
			}
		})
	}
}

func TestConfineRuntimeCommandWrapsWorkspace(t *testing.T) {
	t.Parallel()
	if !sandbox.Available() {
		t.Skip("seatbelt backend unavailable")
	}
	workspace := t.TempDir()
	project := filepath.Dir(workspace)
	svc := &Service{}
	bin, args, err := svc.confineRuntimeCommand(
		SessionRecord{WorktreePath: workspace, ProjectDir: project, CommandSandbox: true},
		"/bin/echo",
		[]string{"hi"},
	)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(args, " ")
	switch sandbox.BackendName() {
	case "seatbelt":
		if bin != "/usr/bin/sandbox-exec" {
			t.Fatalf("expected seatbelt binary, got %q", bin)
		}
		if !strings.Contains(joined, "(deny default)") {
			t.Fatalf("profile must deny by default: %s", joined)
		}
	case "bwrap":
		if filepath.Base(bin) != "bwrap" {
			t.Fatalf("expected bwrap binary, got %q", bin)
		}
		if !strings.Contains(joined, "--ro-bind / /") {
			t.Fatalf("bwrap args must mount root read-only: %s", joined)
		}
	default:
		t.Fatalf("unexpected sandbox backend %q", sandbox.BackendName())
	}
	if !strings.Contains(joined, workspace) {
		t.Fatalf("profile must include the workspace: %s", joined)
	}
	if args[len(args)-2] != "/bin/echo" || args[len(args)-1] != "hi" {
		t.Fatalf("wrapped command lost its arguments: %#v", args)
	}
}

func TestReadableGitDir(t *testing.T) {
	t.Parallel()
	project := t.TempDir()
	if got := writableGitDir(project); got != "" {
		t.Fatalf("expected no git dir, got %q", got)
	}
	git := filepath.Join(project, ".git")
	if err := os.Mkdir(git, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := writableGitDir(project); got != git {
		t.Fatalf("expected %q, got %q", git, got)
	}
}

func TestOpenCodeConversationAndAdoptPreserveCommandSandbox(t *testing.T) {
	if !sandbox.Available() || sandbox.BackendName() != "seatbelt" {
		t.Skip("seatbelt backend unavailable")
	}
	t.Setenv("HOXI_HOME", t.TempDir())
	project := t.TempDir()

	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/config/providers":
			_ = json.NewEncoder(w).Encode(map[string]any{"providers": []any{}, "default": map[string]string{}})
		case r.Method == http.MethodPost && r.URL.Path == "/session":
			_ = json.NewEncoder(w).Encode(SessionInfo{ID: "ses_oc_created", Title: "Created", Directory: project})
		case r.Method == http.MethodGet && r.URL.Path == "/session/ses_oc_adopted":
			_ = json.NewEncoder(w).Encode(SessionInfo{ID: "ses_oc_adopted", Title: "Adopted", Directory: project})
		case r.Method == http.MethodGet && r.URL.Path == "/session/status":
			_ = json.NewEncoder(w).Encode(map[string]SessionStatus{})
		case r.Method == http.MethodGet && r.URL.Path == "/session/ses_oc_adopted/message":
			_ = json.NewEncoder(w).Encode([]MessageTurn{})
		default:
			http.NotFound(w, r)
		}
	}))
	defer engine.Close()

	svc := NewService(project, worktree.NewManager(project), nil, filepath.Join(t.TempDir(), "sessions.json"))
	svc.ConfigureOpenCode(engine.URL, "secret")

	info, status, err := svc.CreateConversation(context.Background(), CreateSessionRequest{
		Runtime:        "opencode",
		Directory:      project,
		CommandSandbox: true,
	}, project)
	if err != nil || status != http.StatusOK {
		t.Fatalf("CreateConversation status=%d err=%v", status, err)
	}
	if !info.CommandSandbox {
		t.Fatalf("CreateConversation dropped CommandSandbox: %+v", info)
	}
	if _, enabled, err := sandbox.NewManager("").Get("ses_oc_created"); err != nil || !enabled {
		t.Fatalf("expected OpenCode sandbox manager entry for ses_oc_created, enabled=%v err=%v", enabled, err)
	}

	if _, err := sandbox.NewManager("").Set("ses_oc_adopted", project, true, sandbox.NetworkAllow); err != nil {
		t.Fatal(err)
	}
	adopted, err := svc.adoptOpenCodeSession(context.Background(), "ses_oc_adopted", project)
	if err != nil {
		t.Fatalf("adoptOpenCodeSession: %v", err)
	}
	if !adopted.CommandSandbox {
		t.Fatalf("adoptOpenCodeSession dropped CommandSandbox: %+v", adopted)
	}
}
