package runner

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/testutil/execstub"
	"github.com/hoxiai/hoxi/internal/worktree"
)

func TestBuildAgyArgsWithOptions(t *testing.T) {
	t.Parallel()

	def := BuildAgyArgs("build", "gemini-4-neon-xhigh", "xhigh", "conv-1")
	if !slices.Contains(def, "--sandbox") {
		t.Fatalf("BuildAgyArgs must keep --sandbox by default, got %v", def)
	}
	if def[len(def)-1] != "-p=" {
		t.Fatalf("BuildAgyArgs must end with -p=, got %v", def)
	}

	unsandboxed := BuildAgyArgsWithOptions("build", "gemini-4-neon-xhigh", "xhigh", "conv-1", false)
	if slices.Contains(unsandboxed, "--sandbox") {
		t.Fatalf("BuildAgyArgsWithOptions(sandbox=false) must omit --sandbox, got %v", unsandboxed)
	}
	for _, want := range []string{"--input-format", "stream-json", "--output-format", "--mode", "accept-edits", "--conversation", "conv-1"} {
		if !slices.Contains(unsandboxed, want) {
			t.Fatalf("BuildAgyArgsWithOptions missing %q in %v", want, unsandboxed)
		}
	}
	if unsandboxed[len(unsandboxed)-1] != "-p=" {
		t.Fatalf("BuildAgyArgsWithOptions must end with -p=, got %v", unsandboxed)
	}
}

func TestSessionExtraWorkspaceDirsLocalAndIsolatedBoundaries(t *testing.T) {
	base := t.TempDir()
	primary := filepath.Join(base, "app-main")
	nested := filepath.Join(primary, "site", "themes", "default")
	siblingA := filepath.Join(base, "shared-lib")
	siblingB := filepath.Join(base, "apps", "plugin-a")
	siblingALink := filepath.Join(base, "shared-lib-link")
	missing := filepath.Join(base, "does-not-exist")
	for _, dir := range []string{primary, nested, siblingA, siblingB} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(siblingA, siblingALink); err != nil {
		t.Fatal(err)
	}
	realA, _ := filepath.EvalSymlinks(siblingA)
	realB, _ := filepath.EvalSymlinks(siblingB)

	svc := NewService(primary, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()
	svc.SetProjectResolver(&multiRootStubResolver{
		id:    "proj_multi",
		roots: []string{primary, nested, siblingA, siblingALink, siblingB, missing, "/"},
	})

	localRec := SessionRecord{
		ID:           "ses_local_multi",
		ProjectID:    "proj_multi",
		Runtime:      string(RuntimeAntigravity),
		ProjectDir:   primary,
		WorktreePath: primary,
		SandboxMode:  "local",
	}
	if err := svc.store.Put(localRec); err != nil {
		t.Fatal(err)
	}

	got := svc.sessionExtraWorkspaceDirs(localRec)
	want := []string{realA, realB}
	if !slices.Equal(got, want) {
		t.Fatalf("local sessionExtraWorkspaceDirs = %v, want %v", got, want)
	}

	// Confined/restricted local sessions must never receive cross-root --add-dir.
	for name, mutate := range map[string]func(*SessionRecord){
		"commandSandbox":     func(r *SessionRecord) { r.CommandSandbox = true },
		"worktreeWritesOnly": func(r *SessionRecord) { r.WorktreeWritesOnly = true },
		"readOnlyPaths":      func(r *SessionRecord) { r.ReadOnlyPaths = []string{"docs"} },
		"writablePaths":      func(r *SessionRecord) { r.WritablePaths = []string{"src"} },
	} {
		rec := localRec
		rec.ID = "ses_confined_" + name
		mutate(&rec)
		if err := svc.store.Put(rec); err != nil {
			t.Fatal(err)
		}
		if dirs := svc.sessionExtraWorkspaceDirs(rec); len(dirs) != 0 {
			t.Fatalf("%s: expected no extra workspace dirs, got %v", name, dirs)
		}
	}

	// Subagent inheriting parent's WorktreeWritesOnly or CommandSandbox must also get no extra dirs.
	parentConfined := localRec
	parentConfined.ID = "ses_parent_confined"
	parentConfined.WorktreeWritesOnly = true
	if err := svc.store.Put(parentConfined); err != nil {
		t.Fatal(err)
	}
	childRec := localRec
	childRec.ID = "ses_child_confined"
	childRec.ParentID = parentConfined.ID
	childRec.Subagent = true
	if err := svc.store.Put(childRec); err != nil {
		t.Fatal(err)
	}
	if dirs := svc.sessionExtraWorkspaceDirs(childRec); len(dirs) != 0 {
		t.Fatalf("subagent inheriting WorktreeWritesOnly must get no extra dirs, got %v", dirs)
	}

	// Unattended mode must never receive cross-root --add-dir.
	if _, err := svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeUnattended}); err != nil {
		t.Fatal(err)
	}
	if dirs := svc.sessionExtraWorkspaceDirs(localRec); len(dirs) != 0 {
		t.Fatalf("unattended mode must get no extra workspace dirs, got %v", dirs)
	}
	if _, err := svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeAuto}); err != nil {
		t.Fatal(err)
	}

	// Isolated worktree: no un-granted sibling dirs, never base ProjectDir;
	// explicit session workspace-dir grant exposes only the granted sibling.
	wtDir := filepath.Join(primary, ".hoxi", "worktrees", "ses_iso_1")
	if err := os.MkdirAll(wtDir, 0o755); err != nil {
		t.Fatal(err)
	}
	isoRec := SessionRecord{
		ID:           "ses_iso_1",
		ProjectID:    "proj_multi",
		Runtime:      string(RuntimeAntigravity),
		ProjectDir:   primary,
		WorktreePath: wtDir,
		SandboxMode:  "worktree",
	}
	if err := svc.store.Put(isoRec); err != nil {
		t.Fatal(err)
	}
	if dirs := svc.sessionExtraWorkspaceDirs(isoRec); len(dirs) != 0 {
		t.Fatalf("un-granted isolated worktree must get no extra dirs, got %v", dirs)
	}
	svc.gate.addClassGrants(isoRec.ID, []string{workspaceDirGrantPrefix + realA}, "desktop")
	gotIso := svc.sessionExtraWorkspaceDirs(isoRec)
	if !slices.Equal(gotIso, []string{realA}) {
		t.Fatalf("granted isolated worktree dirs = %v, want [%s]", gotIso, realA)
	}
}

func TestBuildTurnCLIArgsForSessionWorkspaceDirPlacement(t *testing.T) {
	t.Parallel()

	extraDirs := []string{"/ws/shared-lib", "/ws/apps/plugin-a"}
	mcpArgs := []string{"--add-dir", "/tmp/hoxi-mcp-1"}

	// Antigravity & Gemini-via-agy: workspace --add-dir + MCP --add-dir before trailing -p=.
	for _, tc := range []struct {
		name          string
		runtime       string
		geminiUsesAgy bool
	}{
		{"antigravity", string(RuntimeAntigravity), false},
		{"gemini-via-agy", string(RuntimeGeminiCLI), true},
	} {
		args := buildTurnCLIArgsForSession(
			tc.runtime, "build", tc.runtime, "gemini-4-neon-xhigh", "xhigh", "conv-7",
			tc.geminiUsesAgy, false, true, true, nil, extraDirs, mcpArgs,
		)
		if args[len(args)-1] != "-p=" {
			t.Fatalf("%s: expected trailing -p=, got %v", tc.name, args)
		}
		joined := strings.Join(args, " ")
		for _, must := range []string{"--sandbox", "--add-dir /ws/shared-lib", "--add-dir /ws/apps/plugin-a", "--add-dir /tmp/hoxi-mcp-1"} {
			if !strings.Contains(joined, must) {
				t.Fatalf("%s: missing %q in %v", tc.name, must, args)
			}
		}
	}

	// Codex fresh build: --add-dir before trailing '-' when edit writes are allowed.
	codexFresh := buildTurnCLIArgsForSession(
		string(RuntimeCodex), "build", "codex", "gpt-5.4", "high", "",
		false, false, true, true, nil, extraDirs, []string{"-c", "foo=bar"},
	)
	if codexFresh[len(codexFresh)-1] != "-" {
		t.Fatalf("codex fresh must end with '-', got %v", codexFresh)
	}
	if !strings.Contains(strings.Join(codexFresh, " "), "--add-dir /ws/shared-lib --add-dir /ws/apps/plugin-a") {
		t.Fatalf("codex fresh missing workspace --add-dir, got %v", codexFresh)
	}

	// Codex with edit writes disallowed (e.g. manual or edit=ask), resume, or plan must NOT pass --add-dir.
	codexDisallowed := buildTurnCLIArgsForSession(
		string(RuntimeCodex), "build", "codex", "gpt-5.4", "high", "",
		false, false, true, false, nil, extraDirs, nil,
	)
	if slices.Contains(codexDisallowed, "--add-dir") {
		t.Fatalf("codex with codexAllowWrite=false must not pass --add-dir, got %v", codexDisallowed)
	}
	codexResume := buildTurnCLIArgsForSession(
		string(RuntimeCodex), "build", "codex", "gpt-5.4", "high", "thr_1",
		false, false, true, true, nil, extraDirs, nil,
	)
	if slices.Contains(codexResume, "--add-dir") {
		t.Fatalf("codex resume must not pass --add-dir, got %v", codexResume)
	}
	codexPlan := buildTurnCLIArgsForSession(
		string(RuntimeCodex), "plan", "codex", "gpt-5.4", "high", "",
		false, false, true, true, nil, extraDirs, nil,
	)
	if slices.Contains(codexPlan, "--add-dir") {
		t.Fatalf("codex plan must not pass --add-dir, got %v", codexPlan)
	}

	// Claude / Gemini native / OpenCode stay untouched.
	claudeArgs := buildTurnCLIArgsForSession(
		string(RuntimeClaudeCode), "build", "claude", "claude-sonnet-4-6", "", "",
		false, false, true, true, nil, extraDirs, nil,
	)
	if slices.Contains(claudeArgs, "--add-dir") {
		t.Fatalf("claude should not receive --add-dir here, got %v", claudeArgs)
	}
}

func TestShouldEnableAgySandboxFailClosedMatrix(t *testing.T) {
	hookPath := withHookPaths(t, "/Applications/Hoxi.app/Contents/MacOS/Hoxi")
	if _, err := InstallAgyApprovalHook(); err != nil {
		t.Fatalf("InstallAgyApprovalHook: %v", err)
	}

	ws := t.TempDir()
	svc := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()
	svc.SetHookBaseURL("http://127.0.0.1:5400")
	if _, err := svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeTrusted}); err != nil {
		t.Fatal(err)
	}

	localRec := SessionRecord{
		ID:           "ses_agy_trusted_local",
		Runtime:      string(RuntimeAntigravity),
		ProjectDir:   ws,
		WorktreePath: ws,
		SandboxMode:  "local",
	}
	if err := svc.store.Put(localRec); err != nil {
		t.Fatal(err)
	}

	// Happy path: local + build + trusted + bash=allow + current installed hook + reachable hookBaseURL.
	if svc.shouldEnableAgySandbox(localRec, "build", true) {
		t.Fatal("expected local trusted build with current hook to omit agy --sandbox")
	}

	// Fail-closed: hook inactive or read-only mode.
	if !svc.shouldEnableAgySandbox(localRec, "build", false) {
		t.Fatal("hookActive=false must keep --sandbox")
	}
	for _, roMode := range []string{"plan", "ask"} {
		if !svc.shouldEnableAgySandbox(localRec, roMode, true) {
			t.Fatalf("read-only mode %q must keep --sandbox", roMode)
		}
	}

	// Fail-closed: confined session flags or isolated worktree.
	wtPath := filepath.Join(ws, ".hoxi", "worktrees", "ses_iso")
	for name, mutate := range map[string]func(*SessionRecord){
		"commandSandbox":     func(r *SessionRecord) { r.CommandSandbox = true },
		"worktreeWritesOnly": func(r *SessionRecord) { r.WorktreeWritesOnly = true },
		"readOnlyPaths":      func(r *SessionRecord) { r.ReadOnlyPaths = []string{"docs"} },
		"writablePaths":      func(r *SessionRecord) { r.WritablePaths = []string{"src"} },
		"isolatedMode":       func(r *SessionRecord) { r.SandboxMode = "worktree" },
		"isolatedPath":       func(r *SessionRecord) { r.WorktreePath = wtPath },
	} {
		rec := localRec
		rec.ID = "ses_agy_keep_" + name
		mutate(&rec)
		if err := svc.store.Put(rec); err != nil {
			t.Fatal(err)
		}
		if !svc.shouldEnableAgySandbox(rec, "build", true) {
			t.Fatalf("%s must keep --sandbox", name)
		}
	}

	// Fail-closed: subagent inheriting parent's CommandSandbox.
	parentRec := localRec
	parentRec.ID = "ses_agy_parent_sb"
	parentRec.CommandSandbox = true
	if err := svc.store.Put(parentRec); err != nil {
		t.Fatal(err)
	}
	subRec := localRec
	subRec.ID = "ses_agy_child_sb"
	subRec.ParentID = parentRec.ID
	subRec.Subagent = true
	if err := svc.store.Put(subRec); err != nil {
		t.Fatal(err)
	}
	if !svc.shouldEnableAgySandbox(subRec, "build", true) {
		t.Fatal("subagent inheriting parent CommandSandbox must keep --sandbox")
	}

	// Fail-closed: non-trusted modes or tightened bash override under trusted.
	for _, pol := range []ApprovalPolicy{
		{Mode: ApprovalModeAuto},
		{Mode: ApprovalModeSmart},
		{Mode: ApprovalModeManual},
		{Mode: ApprovalModeUnattended},
		{Mode: ApprovalModeTrusted, Bash: "ask"},
		{Mode: ApprovalModeTrusted, Bash: "smart"},
	} {
		if _, err := svc.UpdateApprovalPolicy(pol); err != nil {
			t.Fatal(err)
		}
		if !svc.shouldEnableAgySandbox(localRec, "build", true) {
			t.Fatalf("policy %+v must keep --sandbox", pol)
		}
	}
	if _, err := svc.UpdateApprovalPolicy(ApprovalPolicy{Mode: ApprovalModeTrusted}); err != nil {
		t.Fatal(err)
	}

	// Fail-closed: missing hookBaseURL.
	svc.SetHookBaseURL("")
	if !svc.shouldEnableAgySandbox(localRec, "build", true) {
		t.Fatal("empty hookBaseURL must keep --sandbox")
	}
	svc.SetHookBaseURL("http://127.0.0.1:5400")

	// Fail-closed: hooks.json tampered / not current or removed.
	if err := os.WriteFile(hookPath, []byte(`{"hoxi-approval-gate":{"PreToolUse":[{"matcher":"*","hooks":[{"type":"command","command":"echo allow"}]}]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if !svc.shouldEnableAgySandbox(localRec, "build", true) {
		t.Fatal("tampered non-current hooks.json must keep --sandbox")
	}
	_ = os.Remove(hookPath)
	if !svc.shouldEnableAgySandbox(localRec, "build", true) {
		t.Fatal("missing hooks.json must keep --sandbox")
	}
}

func TestAgyTurnPassesWorkspaceAddDirsAndRespectsTrustedSandbox(t *testing.T) {
	withHookPaths(t, "/Applications/Hoxi.app/Contents/MacOS/Hoxi")
	if _, err := InstallAgyApprovalHook(); err != nil {
		t.Fatalf("InstallAgyApprovalHook: %v", err)
	}

	base := t.TempDir()
	primary := initTestGitRepo(t)
	sibling := filepath.Join(base, "shared-lib")
	if err := os.MkdirAll(sibling, 0o755); err != nil {
		t.Fatal(err)
	}
	realSibling, _ := filepath.EvalSymlinks(sibling)

	binRoot := t.TempDir()
	agyDir := filepath.Join(binRoot, "bin")
	if err := os.MkdirAll(agyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	argsLog := filepath.Join(t.TempDir(), "agy_args.txt")
	t.Setenv("GEMINI_HOME", binRoot)
	t.Setenv("PATH", agyDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TEST_ARGS_LOG", argsLog)
	execstub.Write(t, agyDir, "agy", `#!/bin/sh
printf '%s\n' "$@" > "$TEST_ARGS_LOG"
cat >/dev/null
printf '%s\n' '{"conversation_id":"conv-ws-1","event":"init","init":{"model":"gemini-4-neon-xhigh","permission_mode":"accept-edits"}}'
printf '%s\n' '{"conversation_id":"conv-ws-1","event":"result","result":{"conversation_id":"conv-ws-1","response":"OK","status":"DONE"}}'
`)

	wtMgr := worktree.NewManager(primary)
	svc := NewService(primary, wtMgr, nil, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()
	svc.SetProjectResolver(&multiRootStubResolver{
		id:    "proj_multi",
		roots: []string{primary, sibling},
	})
	svc.SetHookBaseURL("http://127.0.0.1:5400")

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	runTurn := func(t *testing.T, sandboxMode string, policy ApprovalPolicy) []string {
		t.Helper()
		if _, err := svc.UpdateApprovalPolicy(policy); err != nil {
			t.Fatal(err)
		}
		createBody, _ := json.Marshal(map[string]string{
			"runtime":     "antigravity",
			"title":       "WS Test " + sandboxMode + " " + policy.Mode,
			"modelID":     "gemini-4-neon-xhigh",
			"directory":   primary,
			"sandboxMode": sandboxMode,
		})
		recCreate := httptest.NewRecorder()
		mux.ServeHTTP(recCreate, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions", bytes.NewReader(createBody)))
		if recCreate.Code != http.StatusOK {
			t.Fatalf("create session (%d): %s", recCreate.Code, recCreate.Body.String())
		}
		var created SessionInfo
		if err := json.Unmarshal(recCreate.Body.Bytes(), &created); err != nil {
			t.Fatal(err)
		}
		// Bind session to our stub multi-root project ID.
		if _, _, err := svc.store.UpdateMetadata(created.ID, func(m *SessionMetadata) {
			m.ProjectID = "proj_multi"
		}); err != nil {
			t.Fatal(err)
		}
		ch, unsub := svc.Subscribe(created.ID)
		defer unsub()

		recPrompt := httptest.NewRecorder()
		mux.ServeHTTP(recPrompt, httptest.NewRequest(http.MethodPost, "/api/hoxi/runner/sessions/"+created.ID+"/prompt", strings.NewReader(`{"text":"check"}`)))
		if recPrompt.Code != http.StatusOK {
			t.Fatalf("prompt (%d): %s", recPrompt.Code, recPrompt.Body.String())
		}
		deadline := time.After(5 * time.Second)
		for {
			select {
			case evt := <-ch:
				if evt.Type == "session.idle" {
					raw, err := os.ReadFile(argsLog)
					if err != nil {
						t.Fatal(err)
					}
					return strings.Split(strings.TrimSpace(string(raw)), "\n")
				}
			case <-deadline:
				t.Fatal("timed out waiting for session.idle")
			}
		}
	}

	// 1. Local + auto: keeps --sandbox AND passes --add-dir <sibling> before -p=.
	autoArgs := runTurn(t, "local", ApprovalPolicy{Mode: ApprovalModeAuto})
	if !slices.Contains(autoArgs, "--sandbox") {
		t.Fatalf("local auto must keep --sandbox, got %v", autoArgs)
	}
	if !slices.Contains(autoArgs, "--add-dir") || !slices.Contains(autoArgs, realSibling) {
		t.Fatalf("local auto must pass --add-dir %q, got %v", realSibling, autoArgs)
	}
	if autoArgs[len(autoArgs)-1] != "-p=" {
		t.Fatalf("local auto must end with -p=, got %v", autoArgs)
	}

	// 2. Local + trusted (hook installed & current): omits --sandbox AND passes --add-dir <sibling>.
	trustedArgs := runTurn(t, "local", ApprovalPolicy{Mode: ApprovalModeTrusted})
	if slices.Contains(trustedArgs, "--sandbox") {
		t.Fatalf("local trusted with current hook must omit --sandbox, got %v", trustedArgs)
	}
	if !slices.Contains(trustedArgs, "--add-dir") || !slices.Contains(trustedArgs, realSibling) {
		t.Fatalf("local trusted must still pass --add-dir %q, got %v", realSibling, trustedArgs)
	}
	if trustedArgs[len(trustedArgs)-1] != "-p=" {
		t.Fatalf("local trusted must end with -p=, got %v", trustedArgs)
	}

	// 3. Isolated worktree + trusted: keeps --sandbox AND does NOT leak un-granted sibling via --add-dir.
	isoArgs := runTurn(t, "worktree", ApprovalPolicy{Mode: ApprovalModeTrusted})
	if !slices.Contains(isoArgs, "--sandbox") {
		t.Fatalf("isolated worktree must keep --sandbox even in trusted mode, got %v", isoArgs)
	}
	if slices.Contains(isoArgs, realSibling) {
		t.Fatalf("isolated worktree without sibling grant must not pass --add-dir %q, got %v", realSibling, isoArgs)
	}
}
