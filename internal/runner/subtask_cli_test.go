package runner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/testutil/execstub"
)

func TestNativeSubtaskCLISelection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	svc := NewService(t.TempDir(), nil, nil, filepath.Join(t.TempDir(), "sessions"))
	resolve := svc.nativeSubtaskCLI("ses_local")
	if fn, err := resolve("explore", "http-api", "m"); err != nil || fn != nil {
		t.Fatal("API requests should stay on the native HTTP client")
	}
	if fn, err := resolve("explore", "qoder", "m"); err == nil || fn != nil {
		t.Fatal("Qoder is not an isolated model transport")
	}
	for _, doc := range []string{
		`{}`, `{"agent":{"review":{"model":"antigravity/m"}}}`,
		`{"agent":{"explore":{"model":"antigravity/other"}}}`,
		`{"agent":{"explore":{"model":"antigravity/m","disable":true}}}`,
		`{"agent":{"explore":{"model":"antigravity/m"}},"disabled_providers":["antigravity"]}`,
		`{"agent":{"explore":{"model":"antigravity/m"}},"disabled_providers":[" Antigravity "]}`,
	} {
		if err := os.WriteFile(filepath.Join(home, "models.json"), []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		if fn, err := resolve("explore", "antigravity", "m"); err == nil || fn != nil {
			t.Fatal("project or disabled CLI selection authorized a process")
		}
	}
}

func TestNativeSubtaskCLIIsolationFlags(t *testing.T) {
	for _, rt := range []string{string(RuntimeClaudeCode), string(RuntimeCodeBuddy), string(RuntimeCodex)} {
		args, err := subtaskCLIArgs(rt, false, false, buildSideChatCLIArgs(rt, rt, "pinned-model", false, nil), nil)
		if err != nil || !slices.Contains(args, "pinned-model") {
			t.Fatalf("%s lost model binding: %v %v", rt, args, err)
		}
		if rt == string(RuntimeCodex) {
			if args[len(args)-1] != "-" || !slices.Contains(args, "read-only") || !slices.Contains(args, "--ignore-user-config") || !strings.Contains(strings.Join(args, " "), "--disable shell_tool") {
				t.Fatalf("unsafe Codex args: %v", args)
			}
		} else if i := slices.Index(args, "--tools"); i < 0 || i+1 >= len(args) || args[i+1] != "" || !slices.Contains(args, "--strict-mcp-config") {
			t.Fatalf("unsafe %s args: %v", rt, args)
		}
	}
	for _, rt := range []string{string(RuntimeGeminiCLI), string(RuntimeAntigravity), string(RuntimeCodex), string(RuntimeQoder)} {
		if _, err := subtaskCLIArgs(rt, rt == string(RuntimeAntigravity), false, nil, nil); err == nil {
			t.Fatalf("%s missing isolation not rejected", rt)
		}
	}
}

func TestNativeSubtaskCLIIsolatedAntigravity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOXI_HOME", home)
	root := t.TempDir()
	svc := NewService(root, nil, nil, filepath.Join(t.TempDir(), "sessions"))
	info := createSandboxSession(t, svc, string(RuntimeNative), root, "local")
	const model = "gemini-4-neon-xhigh"
	path := filepath.Join(home, "models.json")
	if err := os.WriteFile(path, []byte(`{"agent":{"explore":{"model":"antigravity/`+model+`"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	withHookPaths(t, "/test/hoxi")
	svc.SetHookBaseURL("http://127.0.0.1:5400")
	svc.agyNoServerProbe = func(string) bool { return true }
	log := filepath.Join(t.TempDir(), "launch")
	bin := execstub.Write(t, t.TempDir(), "agy", fmt.Sprintf(`#!/bin/sh
pwd > %q
printf '%%s\n' "$@" >> %q
cat >/dev/null
printf '%%s\n' '{"event":"init","init":{"model":"gemini-4-neon-xhigh"}}' '{"event":"result","result":{"status":"DONE","response":"{\"answer\":\"ok\"}","usage":{"input_tokens":42,"output_tokens":7}}}'
`, log, log))
	svc.sideChatBinResolver = func(_, _ string) (string, bool, string) { return bin, false, "" }
	step, err := svc.nativeSubtaskCLI(info.ID)("explore", "antigravity", model)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = step(t.Context(), "inspect"); err == nil || !strings.Contains(err.Error(), "hook") {
		t.Fatalf("missing hook not rejected: %v", err)
	}
	if _, err := os.Stat(log); !os.IsNotExist(err) {
		t.Fatal("CLI ran without tool isolation")
	}
	svc.EnableAgyHookAutoInstall()
	answer, usage, err := step(t.Context(), "inspect")
	if err != nil || answer != `{"answer":"ok"}` || usage.Input != 42 {
		t.Fatalf("answer=%q usage=%+v err=%v", answer, usage, err)
	}
	raw, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	cwd, args, _ := strings.Cut(string(raw), "\n")
	if normalizeComparePath(cwd) == normalizeComparePath(root) || !strings.Contains(args, "--model\n"+model+"\n") ||
		!strings.Contains(args, "--mode\nplan\n") || !strings.Contains(args, "--no-server\n") || !strings.Contains(args, "--sandbox\n") || strings.Contains(args, "--effort") {
		t.Fatalf("unsafe or wrong CLI invocation %q", raw)
	}
	if _, err := os.Stat(cwd); !os.IsNotExist(err) {
		t.Fatal("isolated directory not removed")
	}
	bin = execstub.Write(t, t.TempDir(), "agy", `#!/bin/sh
cat >/dev/null
printf '%s\n' '{"event":"init","init":{"model":"other"}}' '{"event":"result","result":{"status":"DONE","response":"unexpected"}}'
`)
	if _, _, err := step(t.Context(), "inspect"); err == nil || !strings.Contains(err.Error(), "instead of") {
		t.Fatalf("unexpected model accepted: %v", err)
	}
	bin = execstub.Write(t, t.TempDir(), "agy", "#!/bin/sh\ncat >/dev/null\nsleep 30\n")
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, _, err := step(ctx, "inspect"); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) > 5*time.Second {
		t.Fatalf("CLI did not cancel promptly: %v", err)
	}
	svc.gate.mu.Lock()
	remaining := len(svc.gate.tokens)
	svc.gate.mu.Unlock()
	if remaining != 0 {
		t.Fatal("leaked hook credentials")
	}
	if err := os.WriteFile(path, []byte(`{}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := step(t.Context(), "inspect"); err == nil || !strings.Contains(err.Error(), "Settings") {
		t.Fatalf("stale binding was not revoked: %v", err)
	}
}
