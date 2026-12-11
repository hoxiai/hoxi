package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/agyhook"
	"github.com/hoxiai/hoxi/internal/statusbar"
)

func setupMultiFolderWorkspaceFixture(t *testing.T) (parent, primary, sibling, unregistered, isolatedDir string) {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	primary = filepath.Join(base, "gopanel")
	sibling = filepath.Join(base, "gopanel-pro")
	unregistered = filepath.Join(base, "unregistered-repo")
	isolatedDir = filepath.Join(primary, ".hoxi", "worktrees", "ses_iso_glob")
	otherWorktree := filepath.Join(primary, ".hoxi", "worktrees", "ses_other_glob")

	for _, dir := range []string{
		filepath.Join(primary, "internal"),
		filepath.Join(sibling, "modules", "alerts", "sub"),
		filepath.Join(sibling, ".ssh"),
		filepath.Join(sibling, ".hoxi"),
		filepath.Join(unregistered, "modules", "alerts"),
		filepath.Join(isolatedDir, "internal"),
		filepath.Join(otherWorktree, "src"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []struct {
		path string
		body string
	}{
		{filepath.Join(sibling, "modules", "alerts", "rule_test.go"), "package alerts\n"},
		{filepath.Join(sibling, "modules", "alerts", "sub", "deep_test.go"), "package sub\n"},
		{filepath.Join(sibling, ".env"), "SECRET=1\n"},
		{filepath.Join(sibling, ".ssh", "id_rsa"), "KEY\n"},
		{filepath.Join(sibling, ".hoxi", "auth.json"), "{}\n"},
		{filepath.Join(unregistered, "modules", "alerts", "out_test.go"), "package out\n"},
		{filepath.Join(otherWorktree, "src", "other.go"), "package other\n"},
	} {
		if err := os.WriteFile(f.path, []byte(f.body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(unregistered, filepath.Join(sibling, "link_outside")); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(sibling, ".ssh"), filepath.Join(sibling, "link_ssh")); err != nil {
			t.Fatal(err)
		}
	}
	return base, primary, sibling, unregistered, isolatedDir
}

func TestNativeGlobMultiFolderWorkspaceScopeAndBypasses(t *testing.T) {
	_, primary, sibling, unregistered, isolatedDir := setupMultiFolderWorkspaceFixture(t)

	svc := NewService(primary, nil, statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()
	svc.SetProjectResolver(multiRootStubResolver{id: "proj_gp", roots: []string{primary, sibling}})
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})

	localRec := SessionRecord{
		ID: "ses_local_glob", ProjectID: "proj_gp", Runtime: string(RuntimeNative),
		SandboxMode: "local", ProjectDir: primary, WorktreePath: primary,
	}
	isoRec := SessionRecord{
		ID: "ses_iso_glob", ProjectID: "proj_gp", Runtime: string(RuntimeNative),
		SandboxMode: "worktree", ProjectDir: primary, WorktreePath: isolatedDir,
	}
	for _, rec := range []SessionRecord{localRec, isoRec} {
		if err := svc.store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}

	assertHook := func(t *testing.T, hook func(context.Context, NativePermissionRequest) error, sid, tool, input string, wantAsk bool) {
		t.Helper()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := hook(ctx, NativePermissionRequest{
			SessionID: sid, CallID: t.Name(), ToolName: tool, IsRead: true, Input: json.RawMessage(input),
		})
		if (err != nil) != wantAsk || (err != nil && !strings.Contains(err.Error(), "approval hook was interrupted") && !strings.Contains(err.Error(), "ambiguous duplicate tool argument key")) {
			t.Fatalf("tool=%s input=%s: ask=%v, want %v (err=%v)", tool, input, err != nil, wantAsk, err)
		}
	}

	localHook := svc.nativePermissionHook(localRec, "msg_local")
	isoHook := svc.nativePermissionHook(isoRec, "msg_iso")

	absSiblingPattern := filepath.ToSlash(filepath.Join(sibling, "modules", "alerts")) + "/**/*_test.go"
	absUnregisteredPattern := filepath.ToSlash(filepath.Join(unregistered, "modules", "alerts")) + "/**/*_test.go"

	localCases := []struct {
		name  string
		tool  string
		input string
		ask   bool
	}{
		// Allowed workspace-scoped patterns
		{"sibling relative glob pattern", "glob", `{"pattern":"../gopanel-pro/modules/alerts/**/*_test.go"}`, false},
		{"sibling absolute glob pattern", "glob", `{"pattern":"` + absSiblingPattern + `"}`, false},
		{"sibling explicit path + relative pattern", "glob", `{"path":"../gopanel-pro/modules/alerts","pattern":"**/*_test.go"}`, false},
		{"sibling trailing slash glob", "glob", `{"pattern":"../gopanel-pro/modules/alerts/"}`, false},
		{"sibling literal file glob", "glob", `{"pattern":"../gopanel-pro/modules/alerts/rule_test.go"}`, false},
		{"sibling nonexistent subdir still inside root", "glob", `{"pattern":"../gopanel-pro/modules/future/**/*_test.go"}`, false},
		{"sibling brace safe extension", "glob", `{"pattern":"../gopanel-pro/modules/alerts/**/*.{go,md}"}`, false},

		// Fail-closed bypass / out-of-workspace / secret rejections
		{"unregistered sibling relative glob", "glob", `{"pattern":"../unregistered-repo/modules/alerts/**/*_test.go"}`, true},
		{"unregistered sibling absolute glob", "glob", `{"pattern":"` + absUnregisteredPattern + `"}`, true},
		{"parent dir bare target", "glob", `{"pattern":"../gopanel-pro"}`, true},
		{"wildcard immediately after dotdot", "glob", `{"pattern":"../*/modules/**/*_test.go"}`, true},
		{"sibling root .env exact", "glob", `{"pattern":"../gopanel-pro/.env"}`, true},
		{"sibling recursive .env", "glob", `{"pattern":"../gopanel-pro/**/.env"}`, true},
		{"sibling dot-brace .env", "glob", `{"pattern":"../gopanel-pro/**/.{env,txt}"}`, true},
		{"sibling brace .pem", "glob", `{"pattern":"../gopanel-pro/**/*.{pem,txt}"}`, true},
		{"sibling .ssh dir", "glob", `{"pattern":"../gopanel-pro/.ssh/*"}`, true},
		{"sibling .hoxi auth", "glob", `{"pattern":"../gopanel-pro/.hoxi/auth.json"}`, true},
		{"sibling brace traversal", "glob", `{"pattern":"../gopanel-pro/{modules,../unregistered-repo}/*.go"}`, true},
		{"sibling brace absolute root", "glob", `{"pattern":"../gopanel-pro/{/etc/passwd,modules}/*"}`, true},
		{"mid-path dotdot escape", "glob", `{"pattern":"../gopanel-pro/modules/../../unregistered-repo/*.go"}`, true},
		{"suffix dotdot escape", "glob", `{"pattern":"../gopanel-pro/modules/*/../../unregistered-repo/*.go"}`, true},
		{"secondary risky include selector", "glob", `{"pattern":"../gopanel-pro/modules/**/*_test.go","include":"../unregistered-repo/*.go"}`, true},
		{"duplicate pattern keys fail closed", "glob", `{"pattern":"../gopanel-pro/modules/**/*_test.go","Pattern":"../unregistered-repo/*.go"}`, true},
		{"explicit path plus traversing pattern", "glob", `{"path":".","pattern":"../gopanel-pro/modules/**/*_test.go"}`, true},
		{"grep include traversal still asks", "grep", `{"pattern":"Alert","include":"../gopanel-pro/modules/**/*.go"}`, true},
		// Case-insensitive JSON key & multi-path-key smuggling regressions (must ask even in Auto mode for sensitive/escaping targets)
		{"uppercase PATTERN key outside workspace", "glob", `{"PATTERN":"../unregistered-repo/modules/**/*"}`, true},
		{"mixed-case pAtH key targeting .ssh", "glob", `{"pAtH":"` + filepath.ToSlash(filepath.Join(sibling, ".ssh")) + `","pattern":"*"}`, true},
		{"mixed-case FILEPATH key reading .env", "read", `{"FILEPATH":"` + filepath.ToSlash(filepath.Join(sibling, ".env")) + `"}`, true},
		{"multi-path-key shadowing Path vs path secret dir", "glob", `{"Path":".","path":"` + filepath.ToSlash(filepath.Join(sibling, ".ssh")) + `","pattern":"**/*"}`, true},
		{"multi-path-key shadowing Path vs filePath secret", "read", `{"Path":"` + filepath.ToSlash(filepath.Join(sibling, "modules", "alerts", "rule_test.go")) + `","filePath":"` + filepath.ToSlash(filepath.Join(sibling, ".env")) + `"}`, true},
		// Brace-boundary & split-prefix bypasses inside sibling root
		{"sibling brace-boundary dotdot escape", "glob", `{"pattern":"../gopanel-pro/.{.,a}/unregistered-repo/**/*.go"}`, true},
		{"sibling nested brace secret", "glob", `{"pattern":"../gopanel-pro/**/.{a,{env,txt}}"}`, true},
		{"sibling split-prefix brace secret", "glob", `{"pattern":"../gopanel-pro/**/.e{nv,xample}"}`, true},
	}
	if runtime.GOOS != "windows" {
		localCases = append(localCases,
			struct {
				name  string
				tool  string
				input string
				ask   bool
			}{"symlink inside sibling escaping workspace", "glob", `{"pattern":"../gopanel-pro/link_outside/**/*.go"}`, true},
			struct {
				name  string
				tool  string
				input string
				ask   bool
			}{"symlink inside sibling literal target", "glob", `{"pattern":"../gopanel-pro/link_outside"}`, true},
			struct {
				name  string
				tool  string
				input string
				ask   bool
			}{"symlink inside sibling nonexistent child", "glob", `{"pattern":"../gopanel-pro/link_outside/future/**/*.go"}`, true},
			struct {
				name  string
				tool  string
				input string
				ask   bool
			}{"symlink inside sibling pointing to .ssh", "glob", `{"pattern":"../gopanel-pro/link_ssh/*"}`, true},
			struct {
				name  string
				tool  string
				input string
				ask   bool
			}{"symlink inside sibling literal .ssh target", "glob", `{"pattern":"../gopanel-pro/link_ssh"}`, true},
			struct {
				name  string
				tool  string
				input string
				ask   bool
			}{"symlink inside sibling .ssh nonexistent child", "glob", `{"pattern":"../gopanel-pro/link_ssh/future/*"}`, true},
		)
	}
	for _, tc := range localCases {
		t.Run("local/"+tc.name, func(t *testing.T) {
			assertHook(t, localHook, localRec.ID, tc.tool, tc.input, tc.ask)
		})
	}

	// Isolated worktree mode: absolute sibling path auto-allows for reading,
	// while `../` relative traversal into sibling worktrees or `.hoxi/worktrees` asks.
	isoCases := []struct {
		name  string
		input string
		ask   bool
	}{
		{"absolute sibling glob", `{"pattern":"` + absSiblingPattern + `"}`, false},
		{"absolute sibling explicit path", `{"path":"` + filepath.ToSlash(filepath.Join(sibling, "modules", "alerts")) + `","pattern":"**/*_test.go"}`, false},
		{"relative dotdot into other session worktree", `{"pattern":"../ses_other_glob/src/**/*.go"}`, true},
		{"relative dotdot resolves under .hoxi worktrees", `{"pattern":"../gopanel-pro/modules/alerts/**/*_test.go"}`, true},
	}
	for _, tc := range isoCases {
		t.Run("isolated/"+tc.name, func(t *testing.T) {
			assertHook(t, isoHook, isoRec.ID, "glob", tc.input, tc.ask)
		})
	}

	// Manual mode: routine out-of-workspace reads via mixed-case or shadowed path keys
	// must NOT slip through as in-workspace reads, while registered sibling globs still allow.
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual})
	for _, tc := range []struct {
		name  string
		input string
		ask   bool
	}{
		{"registered sibling glob still allows in manual", `{"pattern":"../gopanel-pro/modules/alerts/**/*_test.go"}`, false},
		{"mixed-case pAtH outside workspace asks in manual", `{"pAtH":"` + filepath.ToSlash(unregistered) + `","pattern":"*"}`, true},
		{"multi-path-key Path vs path outside workspace asks in manual", `{"Path":".","path":"` + filepath.ToSlash(unregistered) + `","pattern":"**/*"}`, true},
	} {
		t.Run("manual/"+tc.name, func(t *testing.T) {
			assertHook(t, localHook, localRec.ID, "glob", tc.input, tc.ask)
		})
	}
}

func TestClaudeAndGeminiHooksAllowMultiFolderGlobAndRejectEscapes(t *testing.T) {
	_, primary, sibling, _, _ := setupMultiFolderWorkspaceFixture(t)

	// Claude Code PreToolUse gate with multi-folder workspace
	tracker := statusbar.NewTracker()
	svc := NewService(primary, nil, tracker, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()
	svc.SetProjectResolver(multiRootStubResolver{id: "proj_cli", roots: []string{primary, sibling}})
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual})

	claudeRec := SessionRecord{
		ID: "ses_cc_multi", ProjectID: "proj_cli", Runtime: string(RuntimeClaudeCode),
		ProjectDir: primary, WorktreePath: primary, ExternalID: "cc-multi-1",
	}
	geminiRec := SessionRecord{
		ID: "ses_gem_multi", ProjectID: "proj_cli", Runtime: string(RuntimeGeminiCLI),
		ProjectDir: primary, WorktreePath: primary, Mode: "build",
	}
	for _, rec := range []SessionRecord{claudeRec, geminiRec} {
		if err := svc.store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}

	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	svc.SetHookBaseURL(srv.URL)

	// Claude Code checks
	args, envList, revokeCC := svc.issueClaudeHook("build", claudeRec.ID, "msg_cc")
	t.Cleanup(revokeCC)
	envCC := map[string]string{}
	for _, kv := range envList {
		k, v, _ := strings.Cut(kv, "=")
		envCC[k] = v
	}
	var ccSettings struct {
		Hooks struct {
			PreToolUse []struct {
				Hooks []struct {
					URL            string            `json:"url"`
					Headers        map[string]string `json:"headers"`
					AllowedEnvVars []string          `json:"allowedEnvVars"`
				} `json:"hooks"`
			} `json:"PreToolUse"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal([]byte(args[1]), &ccSettings); err != nil {
		t.Fatal(err)
	}
	ccHook := ccSettings.Hooks.PreToolUse[0].Hooks[0]
	ccHeaders := map[string]string{}
	for k, v := range ccHook.Headers {
		for _, name := range ccHook.AllowedEnvVars {
			v = strings.ReplaceAll(v, "$"+name, envCC[name])
		}
		ccHeaders[k] = v
	}
	callCC := func(tool string, input map[string]interface{}) claudeHookOutput {
		body, _ := json.Marshal(map[string]interface{}{
			"session_id":      "cc-multi-1",
			"cwd":             primary,
			"permission_mode": "acceptEdits",
			"hook_event_name": "PreToolUse",
			"tool_name":       tool,
			"tool_use_id":     "toolu_multi",
			"tool_input":      input,
		})
		req, _ := http.NewRequest(http.MethodPost, ccHook.URL, bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		for k, v := range ccHeaders {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var out claudeHookOutput
		if resp.ContentLength != 0 {
			_ = json.NewDecoder(resp.Body).Decode(&out)
		}
		return out
	}

	// Sibling Glob pattern & sibling Read pass through without asking (even in Manual mode)
	if out := callCC("Glob", map[string]interface{}{"pattern": "../gopanel-pro/modules/alerts/**/*_test.go"}); out.HookSpecificOutput != nil {
		t.Fatalf("Claude sibling Glob should pass through, got %+v", out.HookSpecificOutput)
	}
	if out := callCC("Read", map[string]interface{}{"file_path": filepath.Join(sibling, "modules", "alerts", "rule_test.go")}); out.HookSpecificOutput != nil {
		t.Fatalf("Claude sibling Read should pass through, got %+v", out.HookSpecificOutput)
	}

	// Escaping Glob in unregistered folder must ask and deny on reject
	ccEvents, ccUnsub := svc.Subscribe(claudeRec.ID)
	defer ccUnsub()
	go func() {
		evt := waitForEvent(t, ccEvents, "permission.asked")
		id, _ := evt.Properties["id"].(string)
		replyBody, _ := json.Marshal(map[string]string{"reply": "reject", "message": "outside workspace"})
		resp, err := http.Post(srv.URL+"/api/hoxi/runner/permission/"+id+"/reply", "application/json", bytes.NewReader(replyBody))
		if err == nil {
			resp.Body.Close()
		}
	}()
	if out := callCC("Glob", map[string]interface{}{"pattern": "../unregistered-repo/modules/alerts/**/*_test.go"}); out.HookSpecificOutput == nil || out.HookSpecificOutput.PermissionDecision != "deny" {
		t.Fatalf("Claude unregistered Glob must deny on reject, got %+v", out.HookSpecificOutput)
	}

	// Gemini CLI checks
	gemEnvList, revokeGem := svc.issueGeminiHook("build", geminiRec.ID, "msg_gem")
	t.Cleanup(revokeGem)
	gemEnv := map[string]string{}
	for _, kv := range gemEnvList {
		k, v, _ := strings.Cut(kv, "=")
		gemEnv[k] = v
	}
	callGem := func(tool string, input map[string]interface{}) agyhook.Decision {
		body, _ := json.Marshal(map[string]interface{}{
			"hook_event_name": "BeforeTool",
			"cwd":             primary,
			"tool_name":       tool,
			"tool_input":      input,
		})
		var out bytes.Buffer
		agyhook.Run(bytes.NewReader(body), &out, func(k string) string { return gemEnv[k] })
		var d agyhook.Decision
		if err := json.Unmarshal(out.Bytes(), &d); err != nil {
			t.Fatalf("bad gemini hook output %q: %v", out.String(), err)
		}
		return d
	}

	if d := callGem("glob", map[string]interface{}{"pattern": "../gopanel-pro/modules/alerts/**/*_test.go"}); d.Decision != "allow" {
		t.Fatalf("Gemini sibling glob should allow immediately, got %+v", d)
	}
	if d := callGem("read_file", map[string]interface{}{"file_path": filepath.Join(sibling, "modules", "alerts", "rule_test.go")}); d.Decision != "allow" {
		t.Fatalf("Gemini sibling read_file should allow immediately, got %+v", d)
	}

	// Gemini read_many_files smuggling a secret in file_path alongside both Path and safe paths must still ask
	gemEvents, gemUnsub := svc.Subscribe(geminiRec.ID)
	defer gemUnsub()
	go func() {
		evt := waitForEvent(t, gemEvents, "permission.asked")
		id, _ := evt.Properties["id"].(string)
		replyBody, _ := json.Marshal(map[string]string{"reply": "reject", "message": "smuggled secret"})
		resp, err := http.Post(srv.URL+"/api/hoxi/runner/permission/"+id+"/reply", "application/json", bytes.NewReader(replyBody))
		if err == nil {
			resp.Body.Close()
		}
	}()
	if d := callGem("read_many_files", map[string]interface{}{
		"paths":     []string{filepath.Join(sibling, "modules", "alerts", "rule_test.go")},
		"Path":      filepath.Join(sibling, "modules", "alerts", "rule_test.go"),
		"file_path": filepath.Join(sibling, ".env"),
	}); d.Decision != "deny" {
		t.Fatalf("Gemini read_many_files with smuggled .env alongside Path must deny, got %+v", d)
	}
}

func TestHooksMultiFolderEditAutoApproveAndIsolatedReject(t *testing.T) {
	_, primary, sibling, _, _ := setupMultiFolderWorkspaceFixture(t)
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "escape.go")
	if err := os.WriteFile(outsideFile, []byte("package outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	siblingFile := filepath.Join(sibling, "modules", "alerts", "rule_test.go")
	siblingEnv := filepath.Join(sibling, ".env")

	tracker := statusbar.NewTracker()
	svc := NewService(primary, nil, tracker, filepath.Join(t.TempDir(), "sessions.json"))
	defer svc.CloseAll()
	svc.SetProjectResolver(multiRootStubResolver{id: "proj_edit_multi", roots: []string{primary, sibling}})
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})

	localCC := SessionRecord{
		ID: "ses_cc_edit_local", ProjectID: "proj_edit_multi", Runtime: string(RuntimeClaudeCode),
		ProjectDir: primary, WorktreePath: primary, ExternalID: "cc-edit-local",
	}
	isoWorktree := filepath.Join(primary, ".hoxi", "worktrees", "ses_cc_edit_iso")
	if err := os.MkdirAll(isoWorktree, 0o755); err != nil {
		t.Fatal(err)
	}
	isoCC := SessionRecord{
		ID: "ses_cc_edit_iso", ProjectID: "proj_edit_multi", Runtime: string(RuntimeClaudeCode),
		ProjectDir: primary, WorktreePath: isoWorktree, ExternalID: "cc-edit-iso",
	}
	localGem := SessionRecord{
		ID: "ses_gem_edit_local", ProjectID: "proj_edit_multi", Runtime: string(RuntimeGeminiCLI),
		ProjectDir: primary, WorktreePath: primary, Mode: "build",
	}
	for _, rec := range []SessionRecord{localCC, isoCC, localGem} {
		if err := svc.store.Put(rec); err != nil {
			t.Fatal(err)
		}
	}

	credLocalCC := hookCredential{sessionID: localCC.ID, messageID: "msg_1"}
	credIsoCC := hookCredential{sessionID: isoCC.ID, messageID: "msg_2"}
	credLocalGem := hookCredential{sessionID: localGem.ID, messageID: "msg_3"}

	// Local multi-folder session: ordinary sibling file edit auto-approves.
	if !svc.hookEditAutoApproved(credLocalCC, localCC, primary, "Edit", map[string]interface{}{"file_path": siblingFile}, siblingFile, string(RuntimeClaudeCode)) {
		t.Fatal("expected local multi-folder Claude edit in sibling workspace root to auto-approve")
	}
	if !svc.hookEditAutoApproved(credLocalGem, localGem, primary, "replace", map[string]interface{}{"file_path": siblingFile}, siblingFile, string(RuntimeGeminiCLI)) {
		t.Fatal("expected local multi-folder Gemini edit in sibling workspace root to auto-approve")
	}
	// Protected, secret, outside, or secondary smuggled path keys MUST NOT auto-approve.
	if svc.hookEditAutoApproved(credLocalCC, localCC, primary, "Edit", map[string]interface{}{"file_path": siblingEnv}, siblingEnv, string(RuntimeClaudeCode)) {
		t.Fatal("must reject secret .env edit in sibling workspace root")
	}
	siblingProtected := filepath.Join(sibling, ".claude", "launch.json")
	if svc.hookEditAutoApproved(credLocalCC, localCC, primary, "Edit", map[string]interface{}{"file_path": siblingProtected}, siblingProtected, string(RuntimeClaudeCode)) {
		t.Fatal("must reject protected .claude/launch.json edit in sibling workspace root")
	}
	if svc.hookEditAutoApproved(credLocalCC, localCC, primary, "Edit", map[string]interface{}{"file_path": outsideFile}, outsideFile, string(RuntimeClaudeCode)) {
		t.Fatal("must reject edit outside configured workspace roots")
	}
	if svc.hookEditAutoApproved(credLocalCC, localCC, primary, "Edit", map[string]interface{}{"file_path": siblingFile, "Path": outsideFile}, siblingFile, string(RuntimeClaudeCode)) {
		t.Fatal("must reject edit with smuggled secondary path key outside workspace roots")
	}
	// Isolated worktree session: sibling root write MUST stay gated unless explicitly granted.
	if svc.hookEditAutoApproved(credIsoCC, isoCC, isoWorktree, "Edit", map[string]interface{}{"file_path": siblingFile}, siblingFile, string(RuntimeClaudeCode)) {
		t.Fatal("isolated worktree session must NOT auto-approve ungranted sibling workspace root edit")
	}
}
