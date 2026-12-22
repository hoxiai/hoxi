package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/agyhook"
)

func TestExplicitAskRefusesClassAndExactGrants(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	item := map[string]interface{}{
		"permission": "bash",
		"patterns":   []string{"rm -rf build"},
		"metadata": map[string]interface{}{
			"command":             "rm -rf build",
			"explicitAsk":         true,
			"explicitAskOnceOnly": true,
		},
	}
	if classes := grantableRequestClasses(item, dir); len(classes) != 0 {
		t.Fatalf("explicitAsk must not offer class grants, got %v", classes)
	}
	if problem := runnerExactGrantError(item); problem == "" {
		t.Fatal("explicitAskOnceOnly bash must reject exact always grants")
	}
}

func TestApprovalWaitLimitForRuntimeDistinguishesNativeFromCLIHooks(t *testing.T) {
	t.Parallel()
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto, ApprovalTimeoutSeconds: 1800})

	if got := svc.approvalWaitLimitForRuntime(string(RuntimeNative)); got != 1800*time.Second {
		t.Fatalf("native wait limit = %v, want 1800s", got)
	}
	if got := svc.approvalWaitLimitForRuntime("computer"); got != 1800*time.Second {
		t.Fatalf("computer wait limit = %v, want 1800s", got)
	}
	wantCap := agyhook.ClientTimeout - 5*time.Second
	for _, rt := range []string{string(RuntimeAntigravity), string(RuntimeClaudeCode), string(RuntimeGeminiCLI), ""} {
		if got := svc.approvalWaitLimitForRuntime(rt); got != wantCap {
			t.Fatalf("runtime %q wait limit = %v, want CLI hook cap %v", rt, got, wantCap)
		}
	}
}

func TestQuestionDeadlineUsesRuntimeLimit(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	svc := NewService(dir, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual, ApprovalTimeoutSeconds: 1800})
	for _, tc := range []struct {
		runtime string
		want    time.Duration
	}{
		{string(RuntimeNative), 30 * time.Minute},
		{string(RuntimeAntigravity), agyhook.ClientTimeout - 5*time.Second},
	} {
		t.Run(tc.runtime, func(t *testing.T) {
			rec := SessionRecord{ID: "ses_" + tc.runtime, Runtime: tc.runtime, ProjectDir: dir, WorktreePath: dir}
			if err := svc.store.Put(rec); err != nil {
				t.Fatal(err)
			}
			events, unsub := svc.Subscribe(rec.ID)
			defer unsub()
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan struct{})
			go func() {
				defer close(done)
				const input = `{"questions":[{"header":"Format","question":"Choose","options":[{"label":"CSV"}]}]}`
				if tc.runtime == string(RuntimeNative) {
					_, _, _ = svc.nativeQuestionAsker(rec, "msg_q", nil)(ctx, "call_q", input)
					return
				}
				var args map[string]any
				_ = json.Unmarshal([]byte(input), &args)
				cred := hookCredential{runtime: tc.runtime, sessionID: rec.ID, messageID: "msg_q"}
				svc.gateQuestion(httptest.NewRequestWithContext(ctx, http.MethodPost, "/", nil), cred, rec, "ask_question", args, "call_q")
			}()
			asked := waitForEvent(t, events, "question.asked").Properties
			cancel()
			<-done
			if got := time.Duration(asked["expiresAt"].(int64)-asked["createdAt"].(int64)) * time.Millisecond; got != tc.want {
				t.Fatalf("question lifetime = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestOpenCodePermissionRelayIncludesStableDeadline(t *testing.T) {
	t.Parallel()
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	svc.ConfigureOpenCode("http://127.0.0.1:1", "fixture")
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual, ApprovalTimeoutSeconds: 300})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const event = `{"type":"permission.asked","properties":{"id":"per_oc_relay","sessionID":"ses_external","permission":"bash","patterns":["git status"]},"seq":9007199254740993}`
	frames := "data: " + event + "\n\n" + `data: {"directory":"/repo","payload":` + event + "}\r\n\r\n"
	out := make(chan string, 2)
	svc.relayOpenCodeFrames(ctx, cancel, strings.NewReader(frames), out, svc.rootDir)
	ask, ok := svc.gate.openCodeAskFor("per_oc_relay")
	defer svc.gate.forgetOpenCodeAsk("per_oc_relay")
	if !ok || ask.expiresAt.IsZero() || len(out) != 2 {
		t.Fatalf("missing pending request or frames: pending=%v, frames=%d", ok, len(out))
	}
	type permissionEvent struct {
		Seq        int64
		Properties struct {
			ID        string
			ExpiresAt int64
		}
	}
	for i := range 2 {
		var frame struct {
			permissionEvent
			Directory string
			Payload   *permissionEvent
		}
		line := <-out
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &frame); err != nil {
			t.Fatal(err)
		}
		got := frame.permissionEvent
		if i == 1 {
			if frame.Payload == nil || frame.Directory != "/repo" {
				t.Fatalf("lost global event envelope: %s", line)
			}
			got = *frame.Payload
		}
		if got.Seq != 9007199254740993 || got.Properties.ID != "per_oc_relay" || got.Properties.ExpiresAt != ask.expiresAt.UnixMilli() {
			t.Errorf("expected original event with deadline %d, got %s", ask.expiresAt.UnixMilli(), line)
		}
	}
}

func TestAskOpenCodeUserStampsStableExpiresAtAcrossPolls(t *testing.T) {
	t.Parallel()
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeManual, ApprovalTimeoutSeconds: 300})

	first := map[string]interface{}{"id": "per_oc_exp_1", "permission": "bash", "patterns": []string{"ls"}}
	svc.askOpenCodeUser(first, "ses_oc_1", svc.rootDir)
	exp1, ok := first["expiresAt"].(int64)
	if !ok || exp1 <= time.Now().UnixMilli() {
		t.Fatalf("expected future expiresAt on first poll, got %#v", first["expiresAt"])
	}

	time.Sleep(15 * time.Millisecond)
	second := map[string]interface{}{"id": "per_oc_exp_1", "permission": "bash", "patterns": []string{"ls"}}
	svc.askOpenCodeUser(second, "ses_oc_1", svc.rootDir)
	exp2, ok := second["expiresAt"].(int64)
	if !ok || exp2 != exp1 {
		t.Fatalf("expected stable expiresAt across polls: first=%d second=%v", exp1, second["expiresAt"])
	}
	svc.gate.forgetOpenCodeAsk("per_oc_exp_1")
}

func TestExternalCLIHookSiblingEditOffersWorkspaceDirGrant(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	baseRepo := filepath.Join(root, "primary")
	siblingRepo := filepath.Join(root, "sibling")
	worktree := filepath.Join(baseRepo, ".hoxi", "worktrees", "ses_ext_sib")
	for _, d := range []string{baseRepo, siblingRepo, worktree} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sibFile := filepath.Join(siblingRepo, "notes.txt")
	if err := os.WriteFile(sibFile, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	realSibling, ok := resolvePathWithSymlinks(siblingRepo, 0)
	if !ok {
		realSibling = siblingRepo
	}

	svc := NewService(baseRepo, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(svc.CloseAll)
	svc.SetProjectResolver(multiRootStubResolver{id: "proj_1", roots: []string{baseRepo, siblingRepo}})
	setTestApprovalPolicy(t, svc, ApprovalPolicy{Mode: ApprovalModeAuto})

	rec := SessionRecord{
		ID:           "ses_ext_sib",
		Runtime:      string(RuntimeClaudeCode),
		ProjectID:    "proj_1",
		ProjectDir:   baseRepo,
		WorktreePath: worktree,
		SandboxMode:  "worktree",
	}
	if err := svc.store.Put(rec); err != nil {
		t.Fatal(err)
	}

	events, unsub := svc.Subscribe(rec.ID)
	defer unsub()

	args := map[string]interface{}{"file_path": sibFile, "old_string": "hello", "new_string": "world"}
	cred := hookCredential{runtime: string(RuntimeClaudeCode), sessionID: rec.ID, messageID: "msg_1"}
	done := make(chan bool, 1)
	go func() {
		approved, _ := svc.gateToolCallIn(httptest.NewRequest(http.MethodPost, "/", nil), cred, "Edit", args, "call_1", worktree)
		done <- approved
	}()

	asked := waitForEvent(t, events, "permission.asked").Properties
	meta := itemMetadata(asked)
	if got := firstString(meta["externalEditScope"]); got != "isolated_workspace_folder" {
		t.Fatalf("externalEditScope = %q, want isolated_workspace_folder", got)
	}
	wantClass := workspaceDirGrantPrefix + realSibling
	if classes := stringList(meta[grantClassesMetaKey]); len(classes) != 1 || classes[0] != wantClass {
		t.Fatalf("hoxiGrantClasses = %v, want [%s]", classes, wantClass)
	}

	// Grant the sibling directory via desktop once+grantClass reply.
	reqID := firstString(asked["id"])
	body, _ := json.Marshal(map[string]any{"reply": "once", "grantClass": true})
	httpReq := httptest.NewRequest(http.MethodPost, "/api/hoxi/permission/"+reqID+"/reply", bytes.NewReader(body))
	httpReq.Header.Set(ApprovalSourceHeader, "desktop")
	w := httptest.NewRecorder()
	svc.replyRunnerPermission(w, httpReq, reqID)
	if w.Code != http.StatusOK {
		t.Fatalf("reply status = %d body=%s", w.Code, w.Body.String())
	}
	if !<-done {
		t.Fatal("expected first edit to succeed after workspace-dir grant")
	}

	// Second edit inside the same sibling folder must auto-approve without prompting.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	approved, reason := svc.gateToolCallIn(httptest.NewRequest(http.MethodPost, "/", nil).WithContext(ctx), cred, "Edit", args, "call_2", worktree)
	if !approved {
		t.Fatalf("expected second edit in granted sibling folder to auto-approve, got reason=%q", reason)
	}
}
