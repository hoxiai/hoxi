package dataprofiles

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSSHProfileTierValidationAndSafeReadCall(t *testing.T) {
	storePath := filepath.Join(t.TempDir(), "data-profiles.json")
	svc := NewService(storePath, nil)

	if _, err := svc.Upsert(Profile{
		ID:       "bad-tier",
		Kind:     KindSSH,
		Host:     "10.0.0.10",
		ReadOnly: true,
		Tier:     "staging",
	}); err == nil {
		t.Fatal("expected invalid SSH tier to be rejected")
	}

	if _, err := svc.Upsert(Profile{
		ID:       "std-ssh",
		Kind:     KindSSH,
		Host:     "10.0.0.11",
		ReadOnly: true,
		Tier:     TierStandard,
	}); err != nil {
		t.Fatalf("upsert standard ssh: %v", err)
	}
	if _, err := svc.Upsert(Profile{
		ID:       "prod-ssh",
		Kind:     KindSSH,
		Host:     "10.0.0.12",
		ReadOnly: true,
		Tier:     TierProduction,
	}); err != nil {
		t.Fatalf("upsert production ssh: %v", err)
	}

	pub, ok := svc.GetPublic("prod-ssh")
	if !ok || pub.Tier != TierProduction {
		t.Fatalf("expected prod-ssh tier=%q, got ok=%v tier=%q", TierProduction, ok, pub.Tier)
	}

	mustRaw := func(req InvokeRequest) json.RawMessage {
		raw, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("marshal invoke request: %v", err)
		}
		return raw
	}

	// Standard read-only SSH allows safe ssh_exec and ssh_read_file.
	if !svc.IsSafeReadCall(mustRaw(InvokeRequest{Action: "ssh_exec", Profile: "std-ssh", Command: "ls -la /var/log"})) {
		t.Fatal("expected standard read-only SSH profile to allow safe ssh_exec")
	}
	if !svc.IsSafeReadCall(mustRaw(InvokeRequest{Action: "ssh_read_file", Profile: "std-ssh", Path: "/var/log/app.log"})) {
		t.Fatal("expected standard read-only SSH profile to allow safe ssh_read_file")
	}
	// Production SSH NEVER auto-approves read calls even when ReadOnly is true.
	if svc.IsSafeReadCall(mustRaw(InvokeRequest{Action: "ssh_exec", Profile: "prod-ssh", Command: "ls -la /var/log"})) {
		t.Fatal("expected production SSH profile to refuse silent read-only ssh_exec")
	}
	if svc.IsSafeReadCall(mustRaw(InvokeRequest{Action: "ssh_read_file", Profile: "prod-ssh", Path: "/var/log/app.log"})) {
		t.Fatal("expected production SSH profile to refuse silent read-only ssh_read_file")
	}
	if svc.IsSafeReadCall(mustRaw(InvokeRequest{Action: "test", Profile: "prod-ssh"})) {
		t.Fatal("expected production SSH profile to refuse silent test action")
	}
	if !svc.IsSafeReadCall(mustRaw(InvokeRequest{Action: "test", Profile: "std-ssh"})) {
		t.Fatal("expected standard SSH profile test action to be treated as safe read")
	}
	// Port forwarding is never treated as a silent read call.
	if svc.IsSafeReadCall(mustRaw(InvokeRequest{Action: "ssh_forward_port", Profile: "std-ssh", RemotePort: 3000})) {
		t.Fatal("expected ssh_forward_port to require explicit approval")
	}
	if svc.IsSafeReadCall(mustRaw(InvokeRequest{Action: "ssh_stop_forward", Profile: "std-ssh", ForwardID: "fwd_1234"})) {
		t.Fatal("expected ssh_stop_forward to require explicit approval")
	}
	if !svc.IsSafeReadCall(mustRaw(InvokeRequest{Action: "ssh_list_forwards"})) {
		t.Fatal("expected ssh_list_forwards metadata listing to be safe")
	}
}

func TestIsSafeSSHReadPathBlocksTraversalAndSecrets(t *testing.T) {
	allowed := []string{
		"/var/log/nginx/error.log",
		"/etc/nginx/nginx.conf",
		"/srv/app/config.yaml",
		"/tmp/build-123.txt",
	}
	for _, p := range allowed {
		if ok, reason := IsSafeSSHReadPath(p); !ok {
			t.Errorf("expected path %q to be allowed, rejected: %s", p, reason)
		}
	}

	blocked := []string{
		"",
		"relative/path.log",
		"/var/log/../etc/shadow",
		"/etc/shadow",
		"/etc/sudoers",
		"/home/deploy/.ssh/id_rsa",
		"/srv/app/.env",
		"/srv/app/.env.production",
		"/var/log/app.log;id",
		"/var/log/$(whoami).log",
		"/var/log/app.log\nid",
	}
	for _, p := range blocked {
		if ok, _ := IsSafeSSHReadPath(p); ok {
			t.Errorf("expected path %q to be blocked", p)
		}
	}
}

func TestSSHReadFileBoundsBinaryAndRedaction(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell test helper requires POSIX /bin/sh")
	}
	tmp := t.TempDir()
	fakeSSH := filepath.Join(tmp, "fake-ssh")
	script := `#!/bin/sh
case "$*" in
  *app.bin*)
    printf 'abc\0def'
    exit 0
    ;;
  *app.log*)
    i=1
    while [ $i -le 12 ]; do
      echo "line-$i secret=super-secret-value-12345"
      i=$((i+1))
    done
    exit 0
    ;;
esac
printf 'ok-line-1\nok-line-2\n'
`
	if err := os.WriteFile(fakeSSH, []byte(script), 0o755); err != nil {
		t.Fatalf("write fake ssh: %v", err)
	}

	svc := NewService(filepath.Join(tmp, "profiles.json"), nil)
	svc.SetHelperBinariesForTest(fakeSSH, "", "")
	if _, err := svc.Upsert(Profile{
		ID:       "box",
		Kind:     KindSSH,
		Host:     "10.0.0.20",
		Password: "super-secret-value-12345",
		ReadOnly: true,
	}); err != nil {
		t.Fatalf("upsert box: %v", err)
	}

	// Binary output must be refused.
	if _, err := svc.Invoke(context.Background(), InvokeRequest{
		Action:  "ssh_read_file",
		Profile: "box",
		Path:    "/var/log/app.bin",
	}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "binary") {
		t.Fatalf("expected binary file rejection, got: %v", err)
	}

	// Sensitive path must be rejected before invoking ssh.
	if _, err := svc.Invoke(context.Background(), InvokeRequest{
		Action:  "ssh_read_file",
		Profile: "box",
		Path:    "/etc/shadow",
	}); err == nil {
		t.Fatal("expected /etc/shadow to be rejected")
	}

	// Bounded byte/line cap and secret redaction.
	res, err := svc.Invoke(context.Background(), InvokeRequest{
		Action:    "ssh_read_file",
		Profile:   "box",
		Path:      "/var/log/app.log",
		TailLines: 5,
		MaxBytes:  1024,
	})
	if err != nil {
		t.Fatalf("ssh_read_file failed: %v", err)
	}
	content, _ := res["content"].(string)
	if strings.Contains(content, "super-secret-value-12345") {
		t.Fatalf("expected profile secret to be redacted in ssh_read_file content: %q", content)
	}
	if strings.TrimSpace(content) == "" {
		t.Fatalf("expected non-empty ssh_read_file content, got %#v", res)
	}
}

func TestSSHForwardPortLoopbackLockLifecycleAndRoutes(t *testing.T) {
	// 1. Loopback normalization rules
	for _, okHost := range []string{"", "127.0.0.1", "localhost", "::1", "[::1]", " LOCALHOST "} {
		if norm, ok := NormalizeSSHForwardRemoteHost(okHost); !ok || norm == "" {
			t.Errorf("expected loopback host %q to be allowed, got (%q, %v)", okHost, norm, ok)
		}
	}
	for _, badHost := range []string{"0.0.0.0", "10.0.0.5", "192.168.1.1", "169.254.169.254", "db.internal", "127.0.0.2"} {
		if _, ok := NormalizeSSHForwardRemoteHost(badHost); ok {
			t.Errorf("expected non-loopback host %q to be blocked", badHost)
		}
	}

	tmp := t.TempDir()
	svc := NewService(filepath.Join(tmp, "profiles.json"), nil)
	if _, err := svc.Upsert(Profile{
		ID:   "dev-ssh",
		Kind: KindSSH,
		Host: "10.0.0.30",
	}); err != nil {
		t.Fatalf("upsert dev-ssh: %v", err)
	}

	var nextPort atomic.Int32
	nextPort.Store(41000)
	var cancels atomic.Int32
	svc.forwardStarter = func(_ context.Context, _ Profile, _ string, _ int, localPort int) (int, context.CancelFunc, chan struct{}, error) {
		p := localPort
		if p == 0 {
			p = int(nextPort.Add(1))
		}
		done := make(chan struct{})
		var closed atomic.Bool
		cancel := func() {
			if closed.CompareAndSwap(false, true) {
				cancels.Add(1)
				close(done)
			}
		}
		return p, cancel, done, nil
	}

	// Non-loopback remoteHost is rejected.
	if _, err := svc.Invoke(context.Background(), InvokeRequest{
		Action:     "ssh_forward_port",
		Profile:    "dev-ssh",
		SessionID:  "ses_a",
		RemoteHost: "10.0.0.99",
		RemotePort: 5432,
	}); err == nil {
		t.Fatal("expected non-loopback remoteHost to be rejected")
	}

	// Valid loopback forward succeeds and returns previewUrl.
	res1, err := svc.Invoke(context.Background(), InvokeRequest{
		Action:     "ssh_forward_port",
		Profile:    "dev-ssh",
		SessionID:  "ses_a",
		RemoteHost: "localhost",
		RemotePort: 3000,
		TTLMinutes: 15,
	})
	if err != nil {
		t.Fatalf("ssh_forward_port failed: %v", err)
	}
	fwdID1, _ := res1["id"].(string)
	if fwdID1 == "" {
		t.Fatalf("expected non-empty id, got %#v", res1)
	}
	previewURL, _ := res1["previewUrl"].(string)
	if !strings.HasPrefix(previewURL, "http://127.0.0.1:") {
		t.Fatalf("expected loopback previewUrl, got %q", previewURL)
	}

	// Idempotent reuse for same session/profile/remoteHost/remotePort.
	resReuse, err := svc.Invoke(context.Background(), InvokeRequest{
		Action:     "ssh_forward_port",
		Profile:    "dev-ssh",
		SessionID:  "ses_a",
		RemoteHost: "localhost",
		RemotePort: 3000,
	})
	if err != nil {
		t.Fatalf("idempotent ssh_forward_port failed: %v", err)
	}
	if reused, _ := resReuse["reused"].(bool); !reused || resReuse["id"] != fwdID1 {
		t.Fatalf("expected idempotent reuse of %s, got %#v", fwdID1, resReuse)
	}

	// Another session cannot stop ses_a's forward.
	if _, err := svc.Invoke(context.Background(), InvokeRequest{
		Action:    "ssh_stop_forward",
		SessionID: "ses_other",
		ForwardID: fwdID1,
	}); err == nil {
		t.Fatal("expected cross-session ssh_stop_forward to be rejected")
	}

	// Enforce per-session forward quota.
	for i := 1; i < MaxSSHForwardsPerSession; i++ {
		if _, err := svc.Invoke(context.Background(), InvokeRequest{
			Action:     "ssh_forward_port",
			Profile:    "dev-ssh",
			SessionID:  "ses_a",
			RemotePort: 3000 + i,
		}); err != nil {
			t.Fatalf("forward #%d failed: %v", i+1, err)
		}
	}
	if _, err := svc.Invoke(context.Background(), InvokeRequest{
		Action:     "ssh_forward_port",
		Profile:    "dev-ssh",
		SessionID:  "ses_a",
		RemotePort: 3999,
	}); err == nil {
		t.Fatal("expected per-session forward limit error")
	}

	// HTTP route /api/hoxi/dataprofiles/forwards: remote blocked, desktop lists and deletes.
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux, func(r *http.Request) bool {
		return r.Header.Get("X-Remote") == "1"
	})

	reqRemote := httptest.NewRequest(http.MethodGet, "/api/hoxi/dataprofiles/forwards", nil)
	reqRemote.Header.Set("X-Remote", "1")
	recRemote := httptest.NewRecorder()
	mux.ServeHTTP(recRemote, reqRemote)
	if recRemote.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for remote forwards route, got %d", recRemote.Code)
	}

	reqList := httptest.NewRequest(http.MethodGet, "/api/hoxi/dataprofiles/forwards", nil)
	recList := httptest.NewRecorder()
	mux.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("expected 200 for desktop forwards list, got %d: %s", recList.Code, recList.Body.String())
	}
	var listBody struct {
		Forwards []SSHPortForward `json:"forwards"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listBody); err != nil {
		t.Fatalf("decode forwards list: %v", err)
	}
	if len(listBody.Forwards) != MaxSSHForwardsPerSession {
		t.Fatalf("expected %d active forwards, got %d", MaxSSHForwardsPerSession, len(listBody.Forwards))
	}

	reqDel := httptest.NewRequest(http.MethodDelete, "/api/hoxi/dataprofiles/forwards/"+fwdID1, nil)
	recDel := httptest.NewRecorder()
	mux.ServeHTTP(recDel, reqDel)
	if recDel.Code != http.StatusOK {
		t.Fatalf("expected 200 deleting forward, got %d: %s", recDel.Code, recDel.Body.String())
	}

	// Stopping by session tears down the remaining forwards for ses_a.
	stopped := svc.StopForwardsBySession("ses_a")
	if stopped != MaxSSHForwardsPerSession-1 {
		t.Fatalf("expected %d forwards stopped for ses_a, got %d", MaxSSHForwardsPerSession-1, stopped)
	}
	if len(svc.ListForwards("")) != 0 {
		t.Fatalf("expected 0 active forwards after session teardown, got %d", len(svc.ListForwards("")))
	}
	if cancels.Load() != MaxSSHForwardsPerSession {
		t.Fatalf("expected %d cancel calls, got %d", MaxSSHForwardsPerSession, cancels.Load())
	}
}
