package dataprofiles

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestDiscoverSSHConfigHostsMissingReturnsEmpty(t *testing.T) {
	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	hosts, err := DiscoverSSHConfigHostsInDir(missingDir)
	if err != nil {
		t.Fatalf("expected nil error for missing ssh dir, got %v", err)
	}
	if len(hosts) != 0 {
		t.Fatalf("expected empty host list, got %+v", hosts)
	}

	emptyDir := t.TempDir()
	hosts, err = DiscoverSSHConfigHostsInDir(emptyDir)
	if err != nil {
		t.Fatalf("expected nil error for missing ssh config, got %v", err)
	}
	if len(hosts) != 0 {
		t.Fatalf("expected empty host list, got %+v", hosts)
	}
}

func TestDiscoverSSHConfigHostsFiltersWildcardsDashAndLocalhost(t *testing.T) {
	home := t.TempDir()
	sshDir := filepath.Join(home, ".ssh")
	confD := filepath.Join(sshDir, "config.d")
	if err := os.MkdirAll(confD, 0o700); err != nil {
		t.Fatal(err)
	}

	mainCfg := `
# Global defaults
Include config.d/*.conf
Include ~/.ssh/config.d/extra.conf

Host *
    User fallback
    Port 2200

Host prod-edge *.internal web-? !bastion-exclude
    HostName 198.51.100.10
    User deploy
    Port 2222
    IdentityFile ~/.ssh/nonexistent_private_key

Host LOCALHOST localhost
    HostName 127.0.0.1

Host -oProxyCommand=sh -evil
    HostName 198.51.100.99

Match host staging-*
    User ignored

Host db.node_1
    User=ops
    Port=5422
`
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte(mainCfg), 0o600); err != nil {
		t.Fatal(err)
	}
	extraCfg := `
Host gopanel-origin
    HostName 203.0.113.42
    User root
    Port 2022
`
	if err := os.WriteFile(filepath.Join(confD, "extra.conf"), []byte(extraCfg), 0o600); err != nil {
		t.Fatal(err)
	}

	hosts, err := DiscoverSSHConfigHostsInDir(sshDir)
	if err != nil {
		t.Fatalf("DiscoverSSHConfigHostsInDir failed: %v", err)
	}
	want := []SSHConfigHost{
		{Alias: "gopanel-origin", Port: 2022, Username: "root"},
		{Alias: "prod-edge", Port: 2222, Username: "deploy"},
		{Alias: "db.node_1", Port: 5422, Username: "ops"},
	}
	if len(hosts) != len(want) {
		t.Fatalf("hosts = %+v, want %+v", hosts, want)
	}
	for i := range want {
		if hosts[i] != want[i] {
			t.Fatalf("hosts[%d] = %+v, want %+v", i, hosts[i], want[i])
		}
	}
}

func TestDiscoverSSHConfigHostsRejectsEscapingIncludesAndSymlinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	base := t.TempDir()
	sshDir := filepath.Join(base, ".ssh")
	confD := filepath.Join(sshDir, "config.d")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(confD, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o700); err != nil {
		t.Fatal(err)
	}

	outsideFile := filepath.Join(outsideDir, "secret.conf")
	if err := os.WriteFile(outsideFile, []byte("Host leaked-outside\n  User root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Symlink file pointing outside ~/.ssh/
	if err := os.Symlink(outsideFile, filepath.Join(confD, "escape.conf")); err != nil {
		t.Fatal(err)
	}
	// Symlink directory pointing outside ~/.ssh/
	if err := os.Symlink(outsideDir, filepath.Join(sshDir, "linked_outside")); err != nil {
		t.Fatal(err)
	}
	// Safe file inside ~/.ssh/config.d
	if err := os.WriteFile(filepath.Join(confD, "safe.conf"), []byte("Host safe-box\n  User ubuntu\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Cyclic include back to config must not hang
	if err := os.WriteFile(filepath.Join(confD, "cycle.conf"), []byte("Include config\nHost cycle-box\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := "Include config.d/*.conf\n" +
		"Include linked_outside/*.conf\n" +
		"Include ../outside/*.conf\n" +
		"Include " + outsideFile + "\n"
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}

	hosts, err := DiscoverSSHConfigHostsInDir(sshDir)
	if err != nil {
		t.Fatalf("DiscoverSSHConfigHostsInDir failed: %v", err)
	}
	got := make(map[string]bool, len(hosts))
	for _, h := range hosts {
		got[h.Alias] = true
	}
	if got["leaked-outside"] {
		t.Fatalf("escaping symlink/path Include leaked host from outside ~/.ssh/: %+v", hosts)
	}
	if !got["safe-box"] || !got["cycle-box"] {
		t.Fatalf("expected safe-box and cycle-box to be parsed, got %+v", hosts)
	}

	// Main ~/.ssh/config symlink escaping ~/.ssh/ must also be rejected.
	escapedSSH := filepath.Join(base, "escaped-ssh")
	if err := os.MkdirAll(escapedSSH, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(escapedSSH, "config")); err != nil {
		t.Fatal(err)
	}
	escapedHosts, err := DiscoverSSHConfigHostsInDir(escapedSSH)
	if err != nil {
		t.Fatalf("expected nil error when main config symlink escapes, got %v", err)
	}
	if len(escapedHosts) != 0 {
		t.Fatalf("expected escaping main config symlink to return empty hosts, got %+v", escapedHosts)
	}
}

func TestSSHHostsRouteDesktopOnlyAndMethodGuard(t *testing.T) {
	dir := t.TempDir()
	sshDir := filepath.Join(dir, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sshDir, "config"), []byte("Host edge-a\n  User deploy\n  Port 2201\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	svc := NewService(filepath.Join(dir, "dataprofiles.json"), nil)
	svc.SetSSHDirForTest(sshDir)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux, func(r *http.Request) bool {
		return r.Header.Get("X-Test-Remote") == "1"
	})

	// Remote caller must be rejected with 403.
	remReq := httptest.NewRequest(http.MethodGet, "/api/hoxi/dataprofiles/ssh-hosts", nil)
	remReq.Header.Set("X-Test-Remote", "1")
	remRec := httptest.NewRecorder()
	mux.ServeHTTP(remRec, remReq)
	if remRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote /ssh-hosts, got %d: %s", remRec.Code, remRec.Body.String())
	}

	// Non-GET on /ssh-hosts returns 405.
	postRec := httptest.NewRecorder()
	mux.ServeHTTP(postRec, httptest.NewRequest(http.MethodPost, "/api/hoxi/dataprofiles/ssh-hosts", nil))
	if postRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 for POST /ssh-hosts, got %d: %s", postRec.Code, postRec.Body.String())
	}

	// Local GET returns discovered aliases.
	okRec := httptest.NewRecorder()
	mux.ServeHTTP(okRec, httptest.NewRequest(http.MethodGet, "/api/hoxi/dataprofiles/ssh-hosts", nil))
	if okRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for local GET /ssh-hosts, got %d: %s", okRec.Code, okRec.Body.String())
	}
	var env struct {
		Hosts []SSHConfigHost `json:"hosts"`
	}
	if err := json.Unmarshal(okRec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode ssh-hosts response: %v", err)
	}
	if len(env.Hosts) != 1 || env.Hosts[0].Alias != "edge-a" || env.Hosts[0].Port != 2201 || env.Hosts[0].Username != "deploy" {
		t.Fatalf("unexpected ssh-hosts payload: %+v", env.Hosts)
	}
}
