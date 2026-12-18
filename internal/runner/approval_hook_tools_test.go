package runner

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/statusbar"
)

// Claude Code's Monitor runs its command in a background shell. It used to
// take the generic tool gate, which allowed `sudo` or a force push in auto and
// full trust without asking, asked for `ls` in smart mode and refused every
// call while unattended. It now takes the Bash command policy.
func TestClaudeHookMonitorUsesCommandPolicy(t *testing.T) {
	t.Parallel()
	f := newClaudeGateFixture(t)
	if d := f.decide(t, f.payload("Monitor", "tail -n 20 app.log", "", "cc-uuid-1")); d != "allow|" {
		t.Fatalf("smart mode, read-only Monitor command: %q", d)
	}
	for _, mode := range []string{ApprovalModeAuto, ApprovalModeTrusted} {
		setTestApprovalPolicy(t, f.svc, ApprovalPolicy{Mode: mode})
		for _, cmd := range []string{"sudo rm -rf /", "git push --force origin main", "cat .env"} {
			events, unsub := f.svc.Subscribe("ses_cc_gate")
			result := f.asyncDecide(t, f.payload("Monitor", cmd, "", "cc-uuid-1"))
			asked := waitForEvent(t, events, "permission.asked")
			unsub()
			meta, _ := asked.Properties["metadata"].(map[string]interface{})
			if asked.Properties["permission"] != "bash" || meta["command"] != cmd {
				t.Fatalf("%s: Monitor %q asked as %#v", mode, cmd, asked.Properties)
			}
			id, _ := asked.Properties["id"].(string)
			if code := f.reply(t, id, "reject", ""); code != http.StatusOK {
				t.Fatalf("reply status %d", code)
			}
			if d := <-result; !strings.HasPrefix(d, "deny|") {
				t.Fatalf("%s: rejected Monitor %q decided %q", mode, cmd, d)
			}
		}
	}
}

// newUnattendedHookService returns a service in unattended mode with one
// isolated, command-sandboxed session per runtime.
func newUnattendedHookService(t *testing.T) (*Service, string) {
	t.Helper()
	root := t.TempDir()
	worktree := filepath.Join(root, ".hoxi", "worktrees", "ses_1")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	svc := NewService(root, nil, statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeUnattended})
	for id, runtime := range map[string]string{"ses_un_cc": "claude-code", "ses_un_gm": "gemini-cli"} {
		if err := svc.store.Put(SessionRecord{ID: id, Runtime: runtime, ProjectDir: root, WorktreePath: worktree, CommandSandbox: true}); err != nil {
			t.Fatal(err)
		}
	}
	return svc, worktree
}

func TestUnattendedMonitorAndGeminiTodos(t *testing.T) {
	t.Parallel()
	svc, worktree := newUnattendedHookService(t)
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	claude := func(tool, command string) (string, string) {
		var p claudeHookPayload
		p.ToolName, p.Cwd, p.ToolUseID = tool, worktree, "toolu_"+randomHex(4)
		p.ToolInput.Command = command
		p.rawInput = marshalJSON(map[string]interface{}{"command": command}, false)
		return svc.decideClaudeHookCall(r, hookCredential{runtime: "claude-code", sessionID: "ses_un_cc", messageID: "msg_1"}, p)
	}
	if d, reason := claude("Monitor", "go test ./... 2>&1 | tail -20"); d != "allow" {
		t.Fatalf("unattended Monitor of a plain command: %q %q", d, reason)
	}
	if d, reason := claude("Monitor", "git push origin main"); d != "deny" || !strings.Contains(reason, "push/publish") {
		t.Fatalf("unattended Monitor push must be hard-denied: %q %q", d, reason)
	}
	gemini := func(tool string, input string) (string, string) {
		p := geminiHookPayload{ToolName: tool, Cwd: worktree, ToolUseID: "g_" + randomHex(4), ToolInput: []byte(input)}
		return svc.decideGeminiHookCall(r, hookCredential{runtime: "gemini-cli", sessionID: "ses_un_gm", messageID: "msg_1"}, p)
	}
	if d, reason := gemini("write_todos", `{"todos":[{"description":"x","status":"pending"}]}`); d != "allow" {
		t.Fatalf("Gemini write_todos is a todo list, not an unsupported tool: %q %q", d, reason)
	}
	// Only the todo list became a control tool; other unknown tools keep the gate.
	if d, _ := gemini("save_memory", `{"fact":"x"}`); d != "deny" {
		t.Fatalf("unattended save_memory must stay refused, got %q", d)
	}
}

// "Always" on a command full trust can reduce is kept, so the identical
// command no longer prompts. An opaque or destructive command still asks every
// time: the card hides the button for it (sessionGrantRefusal in
// opaque-command.js) and the gate never stores the grant.
func TestSessionGrantSticksOnlyWhenTheGateKeepsIt(t *testing.T) {
	t.Parallel()
	f := newClaudeGateFixture(t)
	askAndAnswer := func(cmd, reply string) {
		t.Helper()
		events, unsub := f.svc.Subscribe("ses_cc_gate")
		defer unsub()
		result := f.asyncDecide(t, f.payload("Bash", cmd, "", "cc-uuid-1"))
		asked := waitForEvent(t, events, "permission.asked")
		id, _ := asked.Properties["id"].(string)
		if code := f.reply(t, id, reply, ""); code != http.StatusOK {
			t.Fatalf("reply status %d", code)
		}
		if d := <-result; d != "allow|" {
			t.Fatalf("%q answered %s decided %q", cmd, reply, d)
		}
	}
	kept := "python3 -c 'import os; os.mkdir(0)'"
	askAndAnswer(kept, "always")
	if d := f.decide(t, f.payload("Bash", kept, "", "cc-uuid-1")); d != "allow|" {
		t.Fatalf("granted command asked again: %q", d)
	}
	for _, cmd := range []string{`bash -c "$X"`, "env | grep -i token", "rm -rf build"} {
		if refusal := sessionGrantRefusal(cmd); refusal == "" {
			t.Fatalf("%q must not get a session grant", cmd)
		}
		askAndAnswer(cmd, "always")
		askAndAnswer(cmd, "once") // asked again: the grant was not stored
	}
}

func TestExactShellGrantSettlesQueuedMatchesOnlyInTheApprovedDirectory(t *testing.T) {
	t.Parallel()
	f := newClaudeGateFixture(t)
	otherDir := filepath.Join(f.dir, "other")
	if err := os.Mkdir(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	events, unsub := f.svc.Subscribe("ses_cc_gate")
	defer unsub()
	const command = "python3 -c 'import os; os.mkdir(0)'"
	ask := func(id, cmd, dir string) (string, chan string) {
		t.Helper()
		body := bytes.Replace(f.payload("Bash", cmd, dir, "cc-uuid-1"), []byte("toolu_01abc"), []byte(id), 1)
		result := f.asyncDecide(t, body)
		return firstString(waitForEvent(t, events, "permission.asked").Properties["id"]), result
	}
	firstID, first := ask("toolu_1", command, f.dir)
	_, matching := ask("toolu_2", command, f.dir)
	otherID, other := ask("toolu_3", command, otherDir)
	differentID, different := ask("toolu_4", command+" # different", f.dir)
	if code := f.reply(t, firstID, "always", ""); code != http.StatusOK {
		t.Fatalf("session grant status %d", code)
	}
	for _, result := range []chan string{first, matching} {
		select {
		case got := <-result:
			if got != "allow|" {
				t.Fatalf("matching command did not use the grant: %q", got)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("matching request still waiting after the grant")
		}
	}
	for id, result := range map[string]chan string{otherID: other, differentID: different} {
		if code := f.reply(t, id, "reject", "outside grant"); code != http.StatusOK {
			t.Fatalf("nonmatching request was not still pending: status %d", code)
		}
		if got := <-result; !strings.HasPrefix(got, "deny|") {
			t.Fatalf("nonmatching request used the grant: %q", got)
		}
	}
	if f.svc.gate.hasAlways("ses_other", f.dir, command) || f.svc.gate.hasAlways("ses_cc_gate", otherDir, command) {
		t.Fatal("exact command grant was not confined to the session and working directory")
	}
}

func TestExactShellGrantDoesNotFollowRetargetedDirectory(t *testing.T) {
	t.Parallel()
	link := filepath.Join(t.TempDir(), "cwd")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	const command = "node smoke.mjs"
	approved := shellGrantKey(link, command)
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}
	g := newApprovalGate()
	if !g.addAlways("session", approved, command, "desktop") {
		t.Fatal("expected to store the key captured when presenting the request")
	}
	if g.hasAlways("session", link, command) {
		t.Fatal("the approved shell command reused its grant after a symlink retarget")
	}
}

func TestScopedShellApprovalOnlyAcceptsOneTimeReply(t *testing.T) {
	t.Parallel()
	f := newClaudeGateFixture(t)
	setTestApprovalPolicy(t, f.svc, ApprovalPolicy{Mode: ApprovalModeTrusted})
	rec, ok := f.svc.store.Meta("ses_cc_gate")
	if !ok {
		t.Fatal("fixture session missing")
	}
	rec.ReadOnlyPaths = []string{"protected"}
	rec.CommandSandbox = false
	if err := f.svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	events, unsub := f.svc.Subscribe(rec.ID)
	defer unsub()
	const command = `node -e 'require("fs").writeFileSync("out.txt", "ok")'`
	for range 2 {
		result := f.asyncDecide(t, f.payload("Bash", command, f.dir, "cc-uuid-1"))
		item := waitForEvent(t, events, "permission.asked").Properties
		meta := itemMetadata(item)
		if meta[approvalOnceReasonKey] != approvalSourcePathScope || len(grantableRequestClasses(item, f.dir)) != 0 || !openCodeAlwaysRefused(item) {
			t.Fatalf("scope-blocked request offered a session grant: %#v", meta)
		}
		id := firstString(item["id"])
		if code := f.reply(t, id, "always", ""); code != http.StatusBadRequest {
			t.Fatalf("exact grant for scope-blocked request: status %d", code)
		}
		if code := f.reply(t, id, "once", ""); code != http.StatusOK {
			t.Fatalf("one-time reply for scope-blocked request: status %d", code)
		}
		if d := <-result; d != "allow|" {
			t.Fatalf("one-time reply failed: %q", d)
		}
	}
	if entries := f.svc.audit.list(rec.ID, 1); len(entries) != 1 || entries[0].Category != approvalSourcePathScope || entries[0].Decision != "once" {
		t.Fatalf("missing one-time path scope category in audit: %#v", entries)
	}
}

// A grant from another mode never outranks the unattended hard-refuse classes.
func TestUnattendedHardDenyOutranksSessionGrant(t *testing.T) {
	t.Parallel()
	svc, worktree := newUnattendedHookService(t)
	svc.gate.addAlways("ses_un_cc", shellGrantKey(worktree, "git push origin main"), "git push origin main", "desktop")
	if !svc.gate.hasAlways("ses_un_cc", worktree, "git push origin main") {
		t.Fatal("fixture: a plain push is grantable outside unattended mode")
	}
	var p claudeHookPayload
	p.ToolName, p.Cwd, p.ToolUseID = "Bash", worktree, "toolu_push"
	p.ToolInput.Command = "git push origin main"
	p.rawInput = marshalJSON(map[string]interface{}{"command": p.ToolInput.Command}, false)
	d, reason := svc.decideClaudeHookCall(httptest.NewRequest(http.MethodPost, "/", nil), hookCredential{runtime: "claude-code", sessionID: "ses_un_cc", messageID: "msg_1"}, p)
	if d != "deny" || !strings.Contains(reason, "push/publish") {
		t.Fatalf("granted push while unattended: %q %q", d, reason)
	}
}

// OpenCode would remember "always" for its whole instance, so it only ever
// gets "once"; Hoxi keeps a session grant only for a command the gate would
// grant for the session.
func TestOpenCodeAlwaysOnlyForCommandsTheGateWouldGrant(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	svc := NewService(dir, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})
	fake := &fakeOpenCodePermissions{replies: map[string]string{}}
	upstream := httptest.NewServer(http.HandlerFunc(fake.handler))
	defer upstream.Close()
	svc.ConfigureOpenCode(upstream.URL, "secret")
	if err := svc.store.Put(SessionRecord{ID: "ses_oc_always", Runtime: "opencode", ProjectDir: dir, WorktreePath: dir, ExternalID: "oc-always"}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	rec, _ := svc.store.Get("ses_oc_always")
	events, unsub := svc.Subscribe("ses_oc_always")
	defer unsub()
	for i, c := range []struct {
		command string
		grant   bool
	}{
		{`bash -c "$X"`, false},
		{"env | grep -i token", false},
		{"rm -rf dist", false},
		{"python3 -c 'import os; os.mkdir(0)'", true},
	} {
		id := "per_oc_always" + string(rune('a'+i))
		event, _ := json.Marshal(map[string]interface{}{"type": "permission.asked", "properties": map[string]interface{}{
			"id": id, "sessionID": "oc-always", "permission": "bash", "patterns": []string{c.command},
			"always": []string{c.command}, "metadata": map[string]interface{}{"command": c.command},
		}})
		svc.relayOpenCodeEvent(rec, event)
		if asked := waitForEvent(t, events, "permission.asked"); asked.Properties["id"] != id {
			t.Fatalf("%q: asked %#v", c.command, asked.Properties)
		}
		body, _ := json.Marshal(map[string]string{"reply": "always"})
		resp, err := http.Post(srv.URL+"/api/hoxi/permission/"+id+"/reply?directory="+dir, "application/json", bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%q: reply status %d", c.command, resp.StatusCode)
		}
		if got := fake.reply(id); got != "once" {
			t.Fatalf("%q: OpenCode got %q, want once", c.command, got)
		}
		granted := svc.gate.openCodeAlwaysCovers("ses_oc_always", "bash", []string{c.command})
		if granted != c.grant {
			t.Fatalf("%q: session grant kept = %v, want %v", c.command, granted, c.grant)
		}
	}
}

func TestAgyHookDeniesForeignBrainPathsAndAllowsOwnBrain(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HOME", filepath.Join(home, ".gemini"))
	dir := t.TempDir()
	svc := NewService(dir, nil, statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions.json"))
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeSmart})
	if err := svc.store.Put(SessionRecord{ID: "ses_agy_brain", Runtime: "antigravity", ProjectDir: dir, WorktreePath: dir, ExternalID: "conv-1"}); err != nil {
		t.Fatal(err)
	}

	ownBrainFile := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-1", ".system_generated", "logs", "transcript.jsonl")
	foreignBrainFile := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "conv-old-split", ".system_generated", "logs", "transcript_full.jsonl")
	if err := os.MkdirAll(filepath.Dir(ownBrainFile), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(foreignBrainFile), 0o755); err != nil {
		t.Fatal(err)
	}

	callRead := func(path string) (string, string) {
		var p hookPayload
		p.ConversationID = "conv-1"
		p.StepIdx = 3
		p.WorkspacePaths = []string{dir}
		p.ToolCall.Name = "read_file"
		p.ToolCall.Args = map[string]interface{}{"Path": path}
		return svc.decideHookCall(httptest.NewRequest(http.MethodPost, "/", nil), hookCredential{runtime: string(RuntimeAntigravity), sessionID: "ses_agy_brain", messageID: "msg_a_1"}, p)
	}

	for _, mode := range []string{ApprovalModeSmart, ApprovalModeManual} {
		setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: mode})
		if d, reason := callRead(ownBrainFile); d != "auto_approve" {
			t.Fatalf("%s: expected own conversation brain read to be approved, got %q (%q)", mode, d, reason)
		}
		if d, reason := callRead(foreignBrainFile); d != "deny" || !strings.Contains(reason, "conv-old-split") {
			t.Fatalf("%s: expected foreign conversation brain read to be denied by hook so agy does not abort the turn, got %q (%q)", mode, d, reason)
		}
	}
}

func TestAgyTranslatorDistinguishesGeminiPathDenialFromMissingHook(t *testing.T) {
	t.Parallel()
	tr := NewTurnTranslator("ses_agy_gempath", string(RuntimeAntigravity), "msg_a_gp", "msg_u_gp", "antigravity", "claude-sonnet-4-6", "build", "")
	lines := []string{
		`{"conversation_id":"c1","event":"step_update","step_update":{"conversation_id":"c1","duration_seconds":0,"state":"ERROR","step_index":2,"step_type":"tool","tool_info":{"error":{"message":"permission check failed for read_file \"/Users/dev/.gemini/antigravity-cli/brain/other/.system_generated/logs/transcript_full.jsonl\": user denied permission","type":"PermissionDenied"},"name":"read_file","output":"","parameters":{"Path":"/Users/dev/.gemini/antigravity-cli/brain/other/.system_generated/logs/transcript_full.jsonl"}},"tool_name":"read_file"}}`,
		`{"conversation_id":"c1","event":"result","result":{"conversation_id":"c1","denied_actions":[{"action":"read_file","display_name":"ReadFile"}],"duration_seconds":1.2,"error":"","num_turns":1,"response":"","status":"DONE"}}`,
	}
	var evts []SSEEvent
	for _, l := range lines {
		evts = append(evts, tr.FeedLine(l)...)
	}
	var deniedText string
	for _, evt := range evts {
		if evt.Type == "message.part.updated" {
			if p, ok := evt.Properties["part"].(MessagePart); ok && p.ID == "prt_msg_a_gp_text_denied" {
				deniedText = p.Text
			}
		}
	}
	if !strings.Contains(deniedText, "built-in ~/.gemini path policy") || strings.Contains(deniedText, "Hoxi's approval hook did not handle it") {
		t.Fatalf("unexpected denied notice: %q", deniedText)
	}
}

func TestAgyHookDeniesGitReadPathsAndAllowsNonGitLookalikes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	outsideRepo := t.TempDir()
	for _, p := range []string{
		filepath.Join(dir, ".git", "info", "exclude"),
		filepath.Join(dir, ".git", "config"),
		filepath.Join(dir, ".git", "HEAD"),
		filepath.Join(dir, ".gitignore"),
		filepath.Join(dir, ".github", "workflows", "ci.yml"),
		filepath.Join(dir, ".gitattributes"),
		filepath.Join(dir, "my.git", "config"),
		filepath.Join(dir, "src", "main.go"),
		filepath.Join(outsideRepo, ".git", "info", "exclude"),
	} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("ok\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	linkExclude := filepath.Join(dir, "git_exclude_link")
	if err := os.Symlink(filepath.Join(dir, ".git", "info", "exclude"), linkExclude); err != nil {
		t.Fatal(err)
	}
	linkGitDir := filepath.Join(dir, "git_dir_link")
	if err := os.Symlink(filepath.Join(dir, ".git"), linkGitDir); err != nil {
		t.Fatal(err)
	}

	svc := NewService(dir, nil, statusbar.NewTracker(), filepath.Join(t.TempDir(), "sessions.json"))
	if err := svc.store.Put(SessionRecord{
		ID:             "ses_agy_git",
		Runtime:        string(RuntimeAntigravity),
		ProjectDir:     dir,
		WorktreePath:   dir,
		ExternalID:     "conv-git-1",
		CommandSandbox: true,
	}); err != nil {
		t.Fatal(err)
	}

	call := func(tool string, args map[string]interface{}) (string, string) {
		var p hookPayload
		p.ConversationID = "conv-git-1"
		p.StepIdx = 4
		p.WorkspacePaths = []string{dir}
		p.ToolCall.Name = tool
		p.ToolCall.Args = args
		return svc.decideHookCall(
			httptest.NewRequest(http.MethodPost, "/", nil),
			hookCredential{runtime: string(RuntimeAntigravity), sessionID: "ses_agy_git", messageID: "msg_a_1"},
			p,
		)
	}

	denyCases := []struct {
		name string
		tool string
		args map[string]interface{}
	}{
		{"abs exclude", "read_file", map[string]interface{}{"Path": filepath.Join(dir, ".git", "info", "exclude")}},
		{"relative exclude", "read_file", map[string]interface{}{"Path": ".git/info/exclude"}},
		{"bare git dir", "list_dir", map[string]interface{}{"DirectoryPath": filepath.Join(dir, ".git")}},
		{"view_file config", "view_file", map[string]interface{}{"AbsolutePath": filepath.Join(dir, ".git", "config")}},
		{"traversal to git", "read_file", map[string]interface{}{"Path": filepath.Join(dir, "src", "..", ".git", "HEAD")}},
		{"uppercase .GIT", "read_file", map[string]interface{}{"Path": filepath.Join(dir, ".GIT", "config")}},
		{"file url", "read_file", map[string]interface{}{"Path": "file://" + filepath.ToSlash(filepath.Join(dir, ".git", "info", "exclude"))}},
		{"windows path", "read_file", map[string]interface{}{"Path": `C:\repo\.git\info\exclude`}},
		{"grep inside .git", "grep_search", map[string]interface{}{"SearchPath": filepath.Join(dir, ".git"), "Query": "exclude"}},
		{"find inside .git", "find_by_name", map[string]interface{}{"SearchDirectory": filepath.Join(dir, ".git")}},
		{"read_many_files", "read_many_files", map[string]interface{}{"paths": []interface{}{filepath.Join(dir, "src", "main.go"), filepath.Join(dir, ".git", "info", "exclude")}}},
		{"secondary path key", "read_file", map[string]interface{}{"Path": filepath.Join(dir, "src", "main.go"), "filePath": filepath.Join(dir, ".git", "config")}},
		{"outside repo .git", "read_file", map[string]interface{}{"Path": filepath.Join(outsideRepo, ".git", "info", "exclude")}},
		{"symlink to .git file", "read_file", map[string]interface{}{"Path": linkExclude}},
		{"symlink to .git dir", "read_file", map[string]interface{}{"Path": filepath.Join(linkGitDir, "HEAD")}},
	}

	for _, mode := range []string{ApprovalModeAuto, ApprovalModeTrusted, ApprovalModeSmart, ApprovalModeManual, ApprovalModeUnattended} {
		setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: mode})
		for _, tc := range denyCases {
			d, reason := call(tc.tool, tc.args)
			if d != hookDecisionDeny || !strings.Contains(reason, ".git") || !strings.Contains(reason, "run_command") {
				t.Fatalf("%s / %s: got (%q, %q), want deny mentioning .git and run_command", mode, tc.name, d, reason)
			}
		}
	}

	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeSmart})
	allowCases := []struct {
		name string
		tool string
		args map[string]interface{}
	}{
		{"gitignore", "read_file", map[string]interface{}{"Path": filepath.Join(dir, ".gitignore")}},
		{"github workflow", "read_file", map[string]interface{}{"Path": filepath.Join(dir, ".github", "workflows", "ci.yml")}},
		{"gitattributes", "read_file", map[string]interface{}{"Path": filepath.Join(dir, ".gitattributes")}},
		{"my.git suffix", "read_file", map[string]interface{}{"Path": filepath.Join(dir, "my.git", "config")}},
		{"grep query mentions .git", "grep_search", map[string]interface{}{"SearchPath": dir, "Query": ".git/info/exclude"}},
	}
	for _, tc := range allowCases {
		if d, reason := call(tc.tool, tc.args); d != hookDecisionApprove {
			t.Fatalf("%s: expected auto_approve, got (%q, %q)", tc.name, d, reason)
		}
	}
	if reason := agyHookGitReadReason(dir, "write_to_file", map[string]interface{}{"TargetFile": filepath.Join(dir, ".git", "config")}); reason != "" {
		t.Fatalf("agyHookGitReadReason should not pre-deny edit tools (protected edit gate handles them), got %q", reason)
	}
}
