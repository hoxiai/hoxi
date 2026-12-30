package runner

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hoxiai/hoxi/internal/agentcli"
	"github.com/hoxiai/hoxi/internal/runner/turnstream"
	"github.com/hoxiai/hoxi/internal/testutil/execstub"
)

func TestAgyRegionClassification(t *testing.T) {
	for msg, want := range map[string]string{
		"FAILED_PRECONDITION (code 400): User location is not supported for the API use.":            "regionUnavailable",
		"PERMISSION_DENIED (code 403): Your location is not eligible for this service at this time.": "regionUnavailable",
		"LOCATION_NOT_ELIGIBLE":                         "regionUnavailable",
		"FAILED_PRECONDITION (code 400): invalid field": "badRequest",
		"HTTP 403: forbidden":                           "auth",
		"RESOURCE_EXHAUSTED: too many requests":         "rateLimit",
		"RESOURCE_EXHAUSTED: insufficient_quota":        "quota",
		"--effort is not supported for model x":         "unsupportedEffort",
		`invalid model selection (--model "gemini-4-neon-xhigh" --effort ""): model gemini-4-neon-xhigh is not recognized as a known model or custom model in settings`: "modelCatalogUnavailable",
	} {
		if got := turnstream.NewAgyMessageError("RunnerError", msg).Data.Kind; got != want {
			t.Errorf("%s => %s, want %s", msg, got, want)
		}
	}
	if turnstream.IsAgyRegionError("NOT_LOCATION_NOT_ELIGIBLE_TEST") {
		t.Fatal("imprecise match")
	}
	if got := turnstream.ExtractAgyUnrecognizedModel(`invalid model selection (--model "gemini-4-neon-xhigh" --effort ""): model gemini-4-neon-xhigh is not recognized as a known model or custom model in settings`); got != "gemini-4-neon-xhigh" {
		t.Fatalf("ExtractAgyUnrecognizedModel = %q, want gemini-4-neon-xhigh", got)
	}
	if got := turnstream.ExtractAgyUnrecognizedModel(`invalid model selection (--model "gemini-4-neon-xhigh" --effort ""): model is not recognized as a known model or custom model in settings`); got != "gemini-4-neon-xhigh" {
		t.Fatalf("ExtractAgyUnrecognizedModel fallback = %q, want gemini-4-neon-xhigh", got)
	}
	for _, neg := range []string{
		"",
		"--effort is not supported for model gemini-4-neon-xhigh",
		"LOCATION_NOT_ELIGIBLE: model gemini-4-neon-xhigh is not recognized as a known model or custom model in settings",
		"HTTP 401: Unauthorized: model gemini-4-neon-xhigh is not recognized as a known model or custom model in settings",
		"model_not_found: gemini-4-neon-xhigh",
	} {
		if turnstream.IsAgyModelNotRecognizedError(neg) {
			t.Fatalf("did not expect %q to match IsAgyModelNotRecognizedError", neg)
		}
	}
}

func TestAgyStrictFinalEnvironment(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	if err := agentcli.SetAgyStrictProxy(true); err != nil {
		t.Fatal(err)
	}
	env, err := cliTurnEnv(SessionRecord{Runtime: "gemini-cli", CommandSandbox: true}, true,
		[]string{"HTTPS_PROXY=http://corp.example:8080", "NO_PROXY=*"}, []string{"NO_PROXY=*,localhost", "no_proxy=*"})
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, kv := range env {
		name, value, _ := strings.Cut(kv, "=")
		if strings.EqualFold(name, "NO_PROXY") {
			if value != "127.0.0.1,localhost,::1" {
				t.Fatal("MCP restored a strict proxy bypass")
			}
			seen++
		}
	}
	if seen != 2 {
		t.Fatal("missing loopback exclusions")
	}
}

func TestCLIStopDuringLaunchPreparation(t *testing.T) {
	s := &Service{procs: make(map[string]*activeProcess)}
	ap := s.reserveCLIProcess(SessionRecord{ID: "ses_p", Runtime: "antigravity"}, "msg_1", "req_1")
	ap.beginAbort()
	if _, _, err := ap.startCLI(&exec.Cmd{}, &bytes.Buffer{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("launch after cancel: %v", err)
	}
	close(ap.done)
}

func TestAgyRegionErrorsAllowImmediateManualRetryAndProtectReplay(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	s, mux, session, bin := setupAgyStartupRetrySession(t, []time.Duration{time.Millisecond})
	count := filepath.Join(t.TempDir(), "calls")
	t.Setenv("TEST_AGY_CALLS", count)
	agy := execstub.Write(t, bin, "agy", `cat >/dev/null
echo run >> "$TEST_AGY_CALLS"
if [ -n "$TEST_AGY_TOOL" ]; then
  echo '{"event":"step_update","step_update":{"step_index":1,"step_type":"tool","tool_name":"run_command","state":"DONE"}}'
fi
echo '{"event":"result","result":{"status":"ERROR","error":"LOCATION_NOT_ELIGIBLE: try again"}}'
`)
	t.Setenv("AGY_BIN", agy)
	t.Setenv("GEMINI_BIN", agy)
	gemini := createSandboxSession(t, s, "gemini-cli", session.Directory, "local")
	check := func(sessionID string, n int, kind string, safe bool) {
		t.Helper()
		ch, unsub := s.Subscribe(sessionID)
		defer unsub()
		id := fmt.Sprintf("prompt_00000000000000%d", n)
		w := httptest.NewRecorder()
		text := "hello"
		if kind == "proxyUnavailable" {
			text = "<primary_skill>new skill not delivered</primary_skill> hello"
		}
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/hoxi/runner/sessions/"+sessionID+"/prompt", strings.NewReader(`{"text":"`+text+`","clientRequestId":"`+id+`"}`)))
		if w.Code != 200 {
			t.Fatalf("submit: %d %s", w.Code, w.Body)
		}
		retry, failure := waitForTurnTerminalEvents(t, ch)
		if failure == nil || failure.Data == nil {
			t.Fatalf("turn %d missing CLI error", n)
		}
		if retry || failure.Data.IsRetryable || failure.Data.RetryAfterMs != 0 ||
			failure.Data.Kind != kind || failure.Data.CLIRequestID != id || failure.Data.CLICanFallback != safe {
			t.Fatalf("turn %d retry=%v err=%+v", n, retry, failure.Data)
		}
		rec, _ := s.store.Get(sessionID)
		last := rec.Turns[len(rec.Turns)-1].Info
		if last.Error == nil || last.Error.Data.CLIRequestID != "" || last.Error.Data.CLICanFallback {
			t.Fatal("replay permission stored in transcript")
		}
	}
	check(session.ID, 1, "regionUnavailable", true)
	t.Setenv("TEST_AGY_TOOL", "1")
	check(session.ID, 2, "regionUnavailable", false)
	t.Setenv("TEST_AGY_TOOL", "")
	// Repeated denials must not block either a manual retry or another session using agy.
	check(session.ID, 3, "regionUnavailable", true)
	check(gemini.ID, 4, "regionUnavailable", true)
	if err := agentcli.SetAgyStrictProxy(true); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HTTPS_PROXY", "invalid")
	check(session.ID, 5, "proxyUnavailable", false)
	rec, _ := s.store.Get(session.ID)
	if _, found := s.lookupAppSkillCursor(rec); found {
		t.Fatal("blocked CLI launch recorded an undelivered skill")
	}
	if buf, err := os.ReadFile(count); err != nil || strings.Count(string(buf), "run") != 4 {
		t.Fatalf("unexpected CLI launches: %s %v", buf, err)
	}
}
