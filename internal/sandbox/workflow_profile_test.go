package sandbox

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/subproc"
)

func TestWorkflowProfileValidation(t *testing.T) {
	ws := t.TempDir()
	scratch := t.TempDir()
	if _, err := WorkflowProfile(ws, scratch, 0, false); err == nil {
		t.Fatal("expected error for invalid callbackPort=0")
	}
	if _, err := WorkflowProfile("/", scratch, 54321, false); err == nil {
		t.Fatal("expected error when workspace is filesystem root")
	}
	if _, err := WorkflowProfile(ws, "/", 54321, false); err == nil {
		t.Fatal("expected error when scratchDir is filesystem root")
	}
}

func TestWorkflowProfileSeatbeltEnforcement(t *testing.T) {
	if runtime.GOOS != "darwin" || !CanApply() {
		t.Skip("macOS Seatbelt sandbox is not available on this host")
	}
	pythonBin, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 not found")
	}

	hoxiHome := t.TempDir()
	t.Setenv("HOXI_HOME", hoxiHome)
	secretAuth := filepath.Join(hoxiHome, "auth.json")
	if err := os.WriteFile(secretAuth, []byte(`{"token":"super-secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	ws := t.TempDir()
	outside := t.TempDir()
	scratch := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "data.txt"), []byte("hello-ws"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".env"), []byte("API_KEY=secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(ws, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".git", "config"), []byte("[core]\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Allowed callback listener + blocked sibling loopback listener.
	cbLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer cbLn.Close()
	cbSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("callback-ok"))
		}),
	}
	go func() { _ = cbSrv.Serve(cbLn) }()
	defer cbSrv.Close()

	otherLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer otherLn.Close()
	otherSrv := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("other-loopback"))
		}),
	}
	go func() { _ = otherSrv.Serve(otherLn) }()
	defer otherSrv.Close()

	cbPort := cbLn.Addr().(*net.TCPAddr).Port
	otherPort := otherLn.Addr().(*net.TCPAddr).Port

	runInProfile := func(t *testing.T, readOnly bool, pyCode string) (string, error) {
		t.Helper()
		prof, err := WorkflowProfile(ws, scratch, cbPort, readOnly)
		if err != nil {
			t.Fatalf("WorkflowProfile: %v", err)
		}
		execPath, execArgs, err := WrapExec(prof, pythonBin, []string{"-c", pyCode})
		if err != nil {
			t.Fatalf("WrapExec: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		cmd := subproc.CommandContext(ctx, execPath, execArgs...)
		cmd.Dir = ws
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + os.Getenv("HOME"),
			"TMPDIR=" + scratch,
			"PYTHONDONTWRITEBYTECODE=1",
		}
		out, runErr := cmd.CombinedOutput()
		return strings.TrimSpace(string(out)), runErr
	}

	// 1. Read workspace file + call allowed callbackPort succeeds.
	out, err := runInProfile(t, false, fmt.Sprintf(`
import urllib.request
data = open(%q).read()
body = urllib.request.build_opener(urllib.request.ProxyHandler({})).open("http://127.0.0.1:%d/", timeout=5).read().decode()
print(data + "|" + body)
`, filepath.Join(ws, "data.txt"), cbPort))
	if err != nil || out != "hello-ws|callback-ok" {
		t.Fatalf("expected allowed workspace read + callback port, err=%v out=%q", err, out)
	}

	// 2. Connecting to another localhost port is denied by Seatbelt.
	if out, err := runInProfile(t, false, fmt.Sprintf(`
import urllib.request
print(urllib.request.build_opener(urllib.request.ProxyHandler({})).open("http://127.0.0.1:%d/", timeout=3).read().decode())
`, otherPort)); err == nil {
		t.Fatalf("expected other loopback port %d to be blocked, got out=%q", otherPort, out)
	}

	// 3. Reading ~/.hoxi/auth.json and workspace .env are both denied by Seatbelt.
	for _, secretPath := range []string{secretAuth, filepath.Join(ws, ".env")} {
		if out, err := runInProfile(t, false, fmt.Sprintf(`print(open(%q).read())`, secretPath)); err == nil {
			t.Fatalf("expected secret read %s to be denied, got out=%q", secretPath, out)
		}
	}

	// 4. Writing outside workspace or into .git/config is denied by Seatbelt.
	for _, badWrite := range []string{filepath.Join(outside, "pwn.txt"), filepath.Join(ws, ".git", "config")} {
		if out, err := runInProfile(t, false, fmt.Sprintf(`open(%q, "w").write("x")`, badWrite)); err == nil {
			t.Fatalf("expected write to %s to be denied, got out=%q", badWrite, out)
		}
	}

	// 5. Read-only mode blocks writing even inside workspace, while still allowing callbackPort.
	if out, err := runInProfile(t, true, fmt.Sprintf(`open(%q, "w").write("ro-fail")`, filepath.Join(ws, "new.txt"))); err == nil {
		t.Fatalf("expected read-only workflow sandbox to block workspace write, got out=%q", out)
	}
}
