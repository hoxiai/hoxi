package handoff

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/provider"
	"github.com/hoxiai/hoxi/internal/testutil/execstub"
)

const agySample = `{"status":"SUCCESS","response":"private","command":{"name":"usage","data":{"groups":[
{"buckets":[{"id":"3p-5h","window":"5h","remaining_fraction":1},{"id":"3p-weekly","window":"weekly","remaining_fraction":0}]},
{"buckets":[{"id":"gemini-weekly","window":"weekly","remaining_fraction":0.425,"reset_time":"2099-11-11T04:00:00Z"},
{"id":"gemini-5h","window":"5h","remaining_fraction":0.08,"reset_time":"2099-11-10T00:00:00.500Z"}]}]}}}`

func TestAgyQuotaIndependentWindows(t *testing.T) {
	now := time.Date(2099, 11, 9, 23, 0, 0, 0, time.UTC)
	q := parseAgyQuota([]byte(agySample), now)
	if q == nil || len(q.Groups) != 2 || q.Groups[0].Family != "gemini" || q.Groups[1].Family != "3p" {
		t.Fatalf("unexpected groups: %+v", q)
	}
	g, p := q.Groups[0], q.Groups[1]
	if *g.Primary.RemainingPercent != 8 || g.Primary.ResetsAt != now.Add(time.Hour+500*time.Millisecond).UnixMilli() ||
		*g.Secondary.RemainingPercent != 42.5 || *p.Primary.RemainingPercent != 100 || *p.Secondary.RemainingPercent != 0 {
		t.Fatal("lost window, fraction or reset time")
	}
	if after := parseAgyQuota([]byte(agySample), now.Add(2*time.Hour)); after.Groups[0].Primary != nil || after.Groups[0].Secondary == nil {
		t.Fatal("expired window must not be reported as full")
	}
	for _, input := range []string{
		strings.Replace(agySample, "SUCCESS", "ERROR", 1), strings.Replace(agySample, "usage", "models", 1),
		`{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[{"buckets":[
		{"id":"3p-5h","window":"5h"},{"id":"3p-weekly","window":"weekly","remaining_fraction":1.1},
		{"id":"other-5h","window":"5h","remaining_fraction":0.3},{"id":"gemini-5h","window":"5h","remaining_fraction":0.5,"reset_time":"invalid"}]}]}}}`,
	} {
		if parseAgyQuota([]byte(input), now) != nil {
			t.Fatal("malformed or unrelated response treated as quota")
		}
	}
}

func TestCLIQuotaRoute(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", t.TempDir())
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_ENGINE_DATA_DIR", t.TempDir())
	t.Setenv("ANTIGRAVITY_CONVERSATION_ID", "private")
	t.Setenv("GIT_ASKPASS", "private")
	t.Setenv("OPENAI_API_KEY", "private")
	t.Setenv("AGY_BIN", execstub.Write(t, t.TempDir(), "agy", `
[ "$*" = "usage --json" ] && [ -z "$ANTIGRAVITY_CONVERSATION_ID$GIT_ASKPASS$OPENAI_API_KEY" ] || exit 1
echo '`+agySample+`'
`))
	t.Setenv("HOXI_CODEX_BIN", execstub.Write(t, t.TempDir(), "codex", `
[ "$*" = "app-server --listen stdio://" ] || exit 1
read -r init; case "$init" in *'"initialize"'*) ;; *) exit 1;; esac
echo '{"id":1,"result":{"codexHome":"private"}}'
read -r done; read -r query
[ "$done" = '{"method":"initialized"}' ] && [ "$query" = '{"id":2,"method":"account/rateLimits/read"}' ] || exit 1
echo '{"method":"notification"}'
echo '{"id":2,"result":{"accountId":"private","rateLimits":{"limitId":"review","primary":{"usedPercent":5}},"rateLimitsByLimitId":{"codex":{"planType":"plus","primary":{"usedPercent":100,"windowDurationMins":1440},"secondary":{"usedPercent":15,"resetsAt":4102444800}}}}}'
`))
	providers := provider.NewService(0, "", root, nil)
	if err := providers.UpdateHoxiConfigDoc(func(doc map[string]any) error {
		doc["provider"] = map[string]any{"openai": map[string]any{"options": map[string]any{"codexDirect": true}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	svc := NewService(0, "", root, providers)
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)
	get := func(method, toolID string, status int) cliQuotaResponse {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, "/api/hoxi/local-cli/quota?toolID="+toolID, nil))
		if w.Code != status || strings.Contains(w.Body.String(), "private") || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("unexpected response: %d", w.Code)
		}
		var res cliQuotaResponse
		if status == 200 && json.Unmarshal(w.Body.Bytes(), &res) != nil {
			t.Fatal("invalid response")
		}
		return res
	}
	get("POST", "codex-cli", 405)
	get("GET", "codex-cli%20foo", 400)
	get("GET", "", 400)
	if q := get("GET", "gemini-antigravity", 200).Quota; q == nil || len(q.Groups) != 2 {
		t.Fatal("missing Antigravity quotas")
	}
	for _, account := range []string{"unrelated", "private"} {
		svc.mergeOpenCodeEngineAuthFile(map[string]any{"openai": map[string]any{"type": "oauth", "accountId": account, "access": "private"}})
		res := get("GET", "codex-cli", 200)
		q := res.Quota
		if q == nil || q.Source != "cli" || q.PlanType != "plus" || *q.Primary.RemainingPercent != 0 || q.Primary.WindowMinutes != 1440 ||
			*q.Secondary.RemainingPercent != 85 || q.Secondary.ResetsAt != 4102444800000 || res.CodexDirect != (account == "private") {
			t.Fatalf("unexpected codex limits: %+v (direct=%t)", q, res.CodexDirect)
		}
	}
	if err := os.WriteFile(filepath.Join(os.Getenv("CODEX_HOME"), "config.toml"), []byte(`model_provider = "custom"`), 0o600); err != nil {
		t.Fatal(err)
	}
	if get("GET", "codex-cli", 200).Quota != nil {
		t.Fatal("custom provider received ChatGPT limits")
	}
}

func TestCLIQuotaFailures(t *testing.T) {
	for _, raw := range []string{
		`{"rateLimits":{"limitId":"review","primary":{"usedPercent":0}}}`,
		`{"rateLimits":{"primary":{"usedPercent":-1},"secondary":{"usedPercent":102}}}`,
		`{"rateLimits":{"primary":{"usedPercent":null}}}`,
	} {
		if q, _ := parseCodexQuotaResult([]byte(raw), time.Now()); q != nil {
			t.Fatal("invalid or unrelated quota")
		}
	}
	for _, script := range []string{"echo private; exit 1", "exec sleep 30", "head -c 524289 /dev/zero"} {
		bin := execstub.Write(t, t.TempDir(), "agy", script)
		ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
		data := runQuotaCommand(ctx, bin, nil, nil)
		cancel()
		if data != nil {
			t.Fatal("failed, timed out or oversized command output not discarded")
		}
	}
}

func TestCodexSingleWeeklyWindow(t *testing.T) {
	q, _ := parseCodexQuotaResult([]byte(`{"rateLimits":{"limitId":"codex","primary":{"usedPercent":91,"windowDurationMins":10080},"secondary":null}}`), time.Now())
	if q == nil || q.Primary == nil || q.Primary.WindowMinutes != 10080 || *q.Primary.RemainingPercent != 9 || q.Secondary != nil {
		t.Fatalf("expected only a weekly window: %+v", q)
	}
}

func TestCLIQuotaSingleFlightSurvivesFirstCallerCancel(t *testing.T) {
	root := t.TempDir()
	syncDir := t.TempDir()
	startedFile := filepath.Join(syncDir, "started")
	releaseFile := filepath.Join(syncDir, "release")
	t.Setenv("HOXI_HOME", t.TempDir())
	t.Setenv("HOXI_ENGINE_DATA_DIR", t.TempDir())
	t.Setenv("AGY_BIN", execstub.Write(t, t.TempDir(), "agy", `
touch "`+startedFile+`"
i=0
while [ ! -f "`+releaseFile+`" ] && [ "$i" -lt 250 ]; do
  sleep 0.02
  i=$((i + 1))
done
echo '`+agySample+`'
`))

	svc := NewService(0, "", root, provider.NewService(0, "", root, nil))
	mux := http.NewServeMux()
	svc.RegisterRoutes(mux)

	ctx1, cancel1 := context.WithCancel(context.Background())
	done1 := make(chan struct{})
	go func() {
		defer close(done1)
		req := httptest.NewRequest(http.MethodGet, "/api/hoxi/local-cli/quota?toolID=gemini-antigravity", nil).WithContext(ctx1)
		mux.ServeHTTP(httptest.NewRecorder(), req)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(startedFile); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := os.Stat(startedFile); err != nil {
		t.Fatal("timed out waiting for first caller subprocess to start")
	}

	// Second caller joins the same in-flight single-flight call.
	rec2 := httptest.NewRecorder()
	done2 := make(chan struct{})
	go func() {
		defer close(done2)
		req := httptest.NewRequest(http.MethodGet, "/api/hoxi/local-cli/quota?toolID=gemini-antigravity", nil)
		mux.ServeHTTP(rec2, req)
	}()

	deadline = time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		svc.cacheMu.Lock()
		call := svc.inFlightQuota[ExternalToolGemini]
		joined := call != nil && call.waiters == 2
		svc.cacheMu.Unlock()
		if joined {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	// Cancel caller 1 mid-flight; caller 2 must still receive the full quota.
	cancel1()
	select {
	case <-done1:
	case <-time.After(5 * time.Second):
		t.Fatal("caller 1 did not exit after cancel")
	}

	if err := os.WriteFile(releaseFile, []byte("go"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done2:
	case <-time.After(5 * time.Second):
		t.Fatal("caller 2 did not finish")
	}
	if rec2.Code != http.StatusOK {
		t.Fatalf("caller 2 status = %d, want 200", rec2.Code)
	}
	var res cliQuotaResponse
	if err := json.Unmarshal(rec2.Body.Bytes(), &res); err != nil {
		t.Fatalf("decode caller 2 body: %v", err)
	}
	if res.Quota == nil || len(res.Quota.Groups) != 2 {
		t.Fatalf("expected caller 2 to receive valid quota after caller 1 cancel, got %+v", res)
	}
}
