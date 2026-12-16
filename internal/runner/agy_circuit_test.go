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

func TestAgyCircuitRecovery(t *testing.T) {
	s := &Service{}
	now := time.Now()
	begin := func() func(time.Time, string) {
		t.Helper()
		finish, err := s.agyChannel.begin(now)
		if err != nil {
			t.Fatal(err)
		}
		return finish
	}
	blocked := func() {
		if _, err := s.agyChannel.begin(now); err == nil {
			t.Fatal("expected paused channel")
		}
	}
	reject := func() { begin()(now, turnstream.AgyRegionUnavailable) }
	reject()
	begin()(now, "stop")
	reject()
	late := begin()
	reject()
	blocked()
	late(now, "stop")
	blocked()
	now = now.Add(agyCooldown)
	probe := begin()
	blocked()
	probe(now, "")
	probe = begin()
	blocked()
	probe(now, turnstream.AgyRegionUnavailable)
	blocked()
	now = now.Add(agyCooldown)
	begin()(now, "stop")
	if until, probing := s.AgyChannelStatus(false); until != 0 || probing {
		t.Fatal("not closed")
	}
	reject()
	reject()
	blocked()
	s.AgyChannelStatus(true)
	begin()(now, "stop")
}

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
	} {
		if got := turnstream.NewAgyMessageError("RunnerError", msg).Data.Kind; got != want {
			t.Errorf("%s => %s, want %s", msg, got, want)
		}
	}
	if turnstream.IsAgyRegionError("NOT_LOCATION_NOT_ELIGIBLE_TEST") {
		t.Fatal("imprecise match")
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

func TestAgyRegionCircuitRejectsBeforeCLIAndProtectsReplay(t *testing.T) {
	t.Setenv("HOXI_HOME", t.TempDir())
	s, mux, session, bin := setupAgyStartupRetrySession(t, []time.Duration{time.Millisecond})
	count := filepath.Join(t.TempDir(), "calls")
	t.Setenv("TEST_AGY_CALLS", count)
	t.Setenv("AGY_BIN", execstub.Write(t, bin, "agy", `cat >/dev/null
echo run >> "$TEST_AGY_CALLS"
if [ -n "$TEST_AGY_TOOL" ]; then
  echo '{"event":"step_update","step_update":{"step_index":1,"step_type":"tool","tool_name":"run_command","state":"DONE"}}'
fi
echo '{"event":"result","result":{"status":"ERROR","error":"LOCATION_NOT_ELIGIBLE: try again"}}'
`))
	ch, unsub := s.Subscribe(session.ID)
	defer unsub()
	check := func(n int, kind string, safe bool) {
		t.Helper()
		id := fmt.Sprintf("prompt_00000000000000%d", n)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/hoxi/runner/sessions/"+session.ID+"/prompt", strings.NewReader(`{"text":"hello","clientRequestId":"`+id+`"}`)))
		if w.Code != 200 {
			t.Fatalf("submit: %d %s", w.Code, w.Body)
		}
		retry, failure := waitForTurnTerminalEvents(t, ch)
		if retry || failure == nil || failure.Data == nil || failure.Data.Kind != kind || failure.Data.CLIRequestID != id || failure.Data.CLICanFallback != safe {
			t.Fatalf("turn %d retry=%v err=%+v", n, retry, failure)
		}
		rec, _ := s.store.Get(session.ID)
		last := rec.Turns[len(rec.Turns)-1].Info
		if last.Error == nil || last.Error.Data.CLIRequestID != "" || last.Error.Data.CLICanFallback {
			t.Fatal("replay permission stored in transcript")
		}
	}
	check(1, "regionUnavailable", true)
	t.Setenv("TEST_AGY_TOOL", "1")
	check(2, "regionUnavailable", false)
	check(3, "regionCooldown", true)
	s.AgyChannelStatus(true)
	if err := agentcli.SetAgyStrictProxy(true); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HTTPS_PROXY", "invalid")
	check(4, "proxyUnavailable", false)
	if buf, err := os.ReadFile(count); err != nil || strings.Count(string(buf), "run") != 2 {
		t.Fatalf("unexpected CLI launches: %s %v", buf, err)
	}
}
