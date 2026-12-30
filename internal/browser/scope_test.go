package browser

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/chromedp/chromedp"
)

func TestResolvedScopeSharesManualOwnershipAcrossUIAndAgent(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	dir := t.TempDir()
	s.SetSessionResolver(func(id, directory string) (string, error) {
		if id == "ses_engine" {
			return "ses_hoxi", nil
		}
		if id == "ses_wrong_directory" {
			return "", errors.New("directory mismatch")
		}
		if id == "ses_invalid_resolved" {
			return "../invalid", nil
		}
		return id, nil
	})
	if w := request(t, s, dir, "ses_hoxi", "action", `{"action":"control","manual":true}`, false); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, endpoint := range []string{"state", "frame", "action"} {
		w := request(t, s, dir, "ses_engine", endpoint, `{"action":"screenshot"}`, true)
		if w.Code != 403 || !strings.Contains(w.Body.String(), "manual control is active") {
			t.Fatalf("agent bypassed UI control on %s: %d %s", endpoint, w.Code, w.Body.String())
		}
	}
	if w := request(t, s, dir, "ses_other", "state", "", true); w.Code != 200 || strings.Contains(w.Body.String(), `"manual":true`) {
		t.Fatal("unrelated session shared ownership", w.Code, w.Body.String())
	}
	if len(s.scopes) != 1 {
		t.Fatal("engine handle allocated another browser")
	}
	for _, id := range []string{"ses_wrong_directory", "ses_invalid_resolved"} {
		for _, endpoint := range []string{"state", "frame", "stream", "action"} {
			if w := request(t, s, dir, id, endpoint, `{"action":"snapshot"}`, false); w.Code != 400 {
				t.Fatalf("invalid scope accepted on %s: %d %s", endpoint, w.Code, w.Body.String())
			}
		}
	}
	if w := request(t, s, dir, "ses_engine", "action", `{"action":"control","manual":false}`, false); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request(t, s, dir, "ses_engine", "state", "", true); w.Code != 200 {
		t.Fatal("returning control did not unblock engine", w.Code, w.Body.String())
	}
}

func TestProfileResolverIsolatesPersistentStoreProfiles(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	root := filepath.Join(t.TempDir(), "browser-profile")
	s.SetProfileRoot(root)
	s.SetProfileResolver(func(sessionID, _ string) string {
		switch sessionID {
		case "ses_store_a", "workstore_store-1688-a":
			return "store-1688-a"
		case "ses_store_b", "workstore_store-1688-b":
			return "store-1688-b"
		case "ses_unsafe":
			return "../escape"
		default:
			return ""
		}
	})

	dir := t.TempDir()
	// Opening/controlling via workstore_store-1688-a and then accessing via ses_store_a
	// must hit the exact same live store browser scope without allocating a duplicate scope.
	if w := request(t, s, dir, "workstore_store-1688-a", "action", `{"action":"control","manual":true}`, false); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(s.scopes) != 1 {
		t.Fatalf("expected 1 scope after workstore_ action, got %d", len(s.scopes))
	}
	if w := request(t, s, dir, "ses_store_a", "state", "", false); w.Code != 200 || !strings.Contains(w.Body.String(), `"manual":true`) {
		t.Fatalf("expected ses_store_a to share workstore_store-1688-a scope state, got %d %s", w.Code, w.Body.String())
	}
	if len(s.scopes) != 1 {
		t.Fatalf("expected ses_store_a to reuse the store scope, got %d scopes", len(s.scopes))
	}

	scA := &scope{service: s, sessionID: "workstore_store-1688-a", directory: dir, window: true}
	profA, err := s.acquirePersistentProfile(scA)
	if err != nil {
		t.Fatalf("acquirePersistentProfile for store A failed: %v", err)
	}
	wantA := filepath.Join(root+"-stores", "store-1688-a")
	if profA != wantA {
		t.Fatalf("expected store A profile %q, got %q", wantA, profA)
	}

	scB := &scope{service: s, sessionID: "ses_store_b", directory: dir, window: true}
	profB, err := s.acquirePersistentProfile(scB)
	if err != nil {
		t.Fatalf("acquirePersistentProfile for store B failed: %v", err)
	}
	wantB := filepath.Join(root+"-stores", "store-1688-b")
	if profB != wantB {
		t.Fatalf("expected store B profile %q, got %q", wantB, profB)
	}

	scUnsafe := &scope{service: s, sessionID: "ses_unsafe", directory: dir, window: true}
	profUnsafe, err := s.acquirePersistentProfile(scUnsafe)
	if err != nil {
		t.Fatalf("acquirePersistentProfile for unsafe failed: %v", err)
	}
	if profUnsafe != root {
		t.Fatalf("expected unsafe profile key to fall back to root %q, got %q", root, profUnsafe)
	}
}

func TestWindowAllocatorOptionsAvoidAutomationFlags(t *testing.T) {
	collectArgsFromOpts := func(t *testing.T, base []chromedp.ExecAllocatorOption) []string {
		t.Helper()
		var captured []string
		opts := append(base,
			chromedp.ExecPath("/nonexistent-chrome-binary"),
			chromedp.ModifyCmdFunc(func(cmd *exec.Cmd) {
				captured = append([]string(nil), cmd.Args...)
			}),
		)
		allocCtx, cancel := chromedp.NewExecAllocator(context.Background(), opts...)
		defer cancel()
		browserCtx, browserCancel := chromedp.NewContext(allocCtx)
		defer browserCancel()
		_ = chromedp.Run(browserCtx)
		if len(captured) == 0 {
			t.Fatal("expected ModifyCmdFunc to capture command args before Start failed")
		}
		return captured
	}
	collectArgs := func(t *testing.T, window bool) []string {
		t.Helper()
		sc := &scope{window: window, width: 1280, height: 800}
		return collectArgsFromOpts(t, sc.allocatorOptions("/tmp/hoxi-test-profile"))
	}

	winArgs := collectArgs(t, true)
	for _, forbidden := range []string{
		"--headless",
		"--enable-automation",
		"--disable-blink-features=AutomationControlled",
		"--remote-debugging-port=0",
		"--disable-extensions",
		"--use-mock-keychain",
		"--password-store=basic",
	} {
		if slices.Contains(winArgs, forbidden) {
			t.Fatalf("window mode should not pass %q, got args: %v", forbidden, winArgs)
		}
	}
	for _, required := range []string{
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-back-forward-cache",
		"--user-data-dir=/tmp/hoxi-test-profile",
	} {
		if !slices.Contains(winArgs, required) {
			t.Fatalf("window mode missing %q in args: %v", required, winArgs)
		}
	}
	foundDebugPort := false
	for _, arg := range winArgs {
		if raw, ok := strings.CutPrefix(arg, "--remote-debugging-port="); ok {
			port, err := strconv.Atoi(raw)
			if err != nil || port <= 0 || port > 65535 {
				t.Fatalf("window mode invalid debug port %q in args: %v", arg, winArgs)
			}
			foundDebugPort = true
		}
	}
	if !foundDebugPort {
		t.Fatalf("window mode missing explicit non-zero --remote-debugging-port in args: %v", winArgs)
	}

	// Fallback when port allocation fails (debugPort == 0) must still avoid the
	// unsupported --disable-blink-features banner and fall back to chromedp's port=0.
	fallbackScope := &scope{window: true, width: 1280, height: 800}
	fallbackArgs := collectArgsFromOpts(t, fallbackScope.allocatorOptionsWithDebugPort("/tmp/hoxi-test-profile", 0))
	if slices.Contains(fallbackArgs, "--disable-blink-features=AutomationControlled") {
		t.Fatalf("window fallback mode should not pass unsupported blink flag, got args: %v", fallbackArgs)
	}
	if !slices.Contains(fallbackArgs, "--remote-debugging-port=0") {
		t.Fatalf("window fallback mode should fall back to --remote-debugging-port=0, got args: %v", fallbackArgs)
	}

	headlessArgs := collectArgs(t, false)
	if !slices.Contains(headlessArgs, "--headless") {
		t.Fatalf("headless mode should still include --headless, got: %v", headlessArgs)
	}
	if !slices.Contains(headlessArgs, "--remote-debugging-port=0") {
		t.Fatalf("headless mode should keep --remote-debugging-port=0, got: %v", headlessArgs)
	}
	if !slices.Contains(headlessArgs, "--use-mock-keychain") {
		t.Fatal("temporary browsers must not require the login keychain")
	}
	s := New()
	defer s.Close()
	for _, window := range []bool{false, true} {
		sc := &scope{service: s, window: window, background: !window, width: 1280, height: 800}
		args := collectArgsFromOpts(t, sc.allocatorOptions(t.TempDir()))
		if slices.Contains(args, "--use-mock-keychain") != (runtime.GOOS == "darwin") || slices.Contains(args, "--password-store=basic") {
			t.Fatalf("unexpected integration test credential flags: %v", args)
		}
		// Simulate the production service. An environment switch alone must
		// never enable mock encryption on a user's persistent profile.
		t.Setenv("HOXI_BROWSER_TEST", "1")
		sc.service = &Service{keychain: &browserKeychain{probe: probeDefaultKeychain}}
		args = collectArgsFromOpts(t, sc.allocatorOptions(t.TempDir()))
		if slices.Contains(args, "--use-mock-keychain") || slices.Contains(args, "--password-store=basic") {
			t.Fatalf("real browser lost native credential storage: %v", args)
		}
	}
}

func TestWindowModeAvoidsWebdriverWithoutBadFlags(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 to run Chrome integration tests")
	}
	pageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><title>Window Check</title><p>ok</p>"))
	}))
	defer pageServer.Close()

	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetDefaultWindowMode(true)
	s.SetProfileRoot(filepath.Join(t.TempDir(), "browser-profile"))

	dir := t.TempDir()
	wNav := request(t, s, dir, "ses_win_webdriver", "action", `{"action":"navigate","url":`+strconvQuote(pageServer.URL)+`}`, true)
	if wNav.Code != 200 {
		t.Fatalf("navigate failed: %d %s", wNav.Code, wNav.Body.String())
	}
	wEval := request(t, s, dir, "ses_win_webdriver", "action", `{"action":"evaluate","text":"navigator.webdriver"}`, true)
	if wEval.Code != 200 {
		t.Fatalf("evaluate failed: %d %s", wEval.Code, wEval.Body.String())
	}
	var out map[string]any
	if err := json.Unmarshal(wEval.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["result"] != "false" {
		t.Fatalf("expected navigator.webdriver to be false in desktop window mode, got %v", out["result"])
	}
}

func TestHeadlessModeIsolatesFromSharedDefaultWindowScope(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetDefaultWindowMode(true)
	s.SetProfileResolver(func(_, _ string) string { return "default" })

	dirA := t.TempDir()
	dirB := t.TempDir()

	// Two window-mode sessions share workstore_default.
	if w := request(t, s, dirA, "ses_win_a", "action", `{"action":"control","manual":true}`, false); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if w := request(t, s, dirB, "ses_win_b", "state", "", false); w.Code != 200 || !strings.Contains(w.Body.String(), `"manual":true`) {
		t.Fatalf("expected window-mode sessions to share workstore_default, got %d %s", w.Code, w.Body.String())
	}
	if len(s.scopes) != 1 {
		t.Fatalf("expected 1 unified window scope, got %d", len(s.scopes))
	}

	// Switching ses_headless to headless mode allocates an isolated scope without resetting workstore_default.
	if w := request(t, s, dirB, "ses_headless", "action", `{"action":"mode","window":false}`, false); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(s.scopes) != 2 {
		t.Fatalf("expected isolated headless scope alongside unified window scope, got %d", len(s.scopes))
	}
	if w := request(t, s, dirB, "ses_headless", "state", "", false); w.Code != 200 || strings.Contains(w.Body.String(), `"manual":true`) || strings.Contains(w.Body.String(), `"mode":"window"`) {
		t.Fatalf("expected ses_headless to have isolated headless state, got %d %s", w.Code, w.Body.String())
	}
	if w := request(t, s, dirA, "ses_win_a", "state", "", false); w.Code != 200 || !strings.Contains(w.Body.String(), `"manual":true`) {
		t.Fatalf("expected workstore_default manual state untouched, got %d %s", w.Code, w.Body.String())
	}

	// Switching ses_headless back to window mode removes its isolated scope and rejoins workstore_default.
	if w := request(t, s, dirB, "ses_headless", "action", `{"action":"mode","window":true}`, false); w.Code != 200 {
		t.Fatal(w.Code, w.Body.String())
	}
	if len(s.scopes) != 1 {
		t.Fatalf("expected isolated headless scope removed after returning to window mode, got %d", len(s.scopes))
	}
	if w := request(t, s, dirB, "ses_headless", "state", "", false); w.Code != 200 || !strings.Contains(w.Body.String(), `"manual":true`) {
		t.Fatalf("expected ses_headless to rejoin workstore_default, got %d %s", w.Code, w.Body.String())
	}

	sc := &scope{sessionID: "workstore_default", sessionTabs: map[string]string{"ses_a": "tab_1"}}
	if !sc.tabOwnedByOtherSession("tab_1", "ses_b") {
		t.Fatal("expected tab_1 owned by ses_a to be reported as owned for ses_b")
	}
	if sc.tabOwnedByOtherSession("tab_1", "ses_a") {
		t.Fatal("expected tab_1 not reported as owned by other session for its owner ses_a")
	}
}

func TestExtensionPinnedActionKeepsTargetAcrossFollowups(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetBridgeURL("ws://127.0.0.1:5420")
	dir := t.TempDir()
	received := linkChrome(t, s, dir, []string{"strictTab"})
	for _, body := range []string{
		`{"action":"click","tabID":"42","selector":"#save","waitForSelector":"#ready","includeSnapshot":true}`,
		`{"action":"batch","tabID":"42","steps":[{"action":"click","selector":"#save"}]}`,
	} {
		if w := request(t, s, dir, "a", "action", body, true); w.Code != 200 {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	got := received()
	want := []string{"click", "wait", "snapshot", "state", "click"}
	if len(got) != len(want) {
		t.Fatalf("expected %v, received %+v", want, got)
	}
	for i, a := range got {
		if a.Action != want[i] || a.TabID != "42" {
			t.Errorf("expected pinned %s, got %s tabID=%q", want[i], a.Action, a.TabID)
		}
	}
}

func TestExplicitTabNeverFallsBack(t *testing.T) {
	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	dir := t.TempDir()
	call := func(body string) *httptest.ResponseRecorder {
		return request(t, s, dir, "ses_target", "action", body, true)
	}
	if w := call(`{"action":"snapshot","tabID":"missing"}`); w.Code != http.StatusConflict {
		t.Errorf("explicit tab on idle scope: %d %s", w.Code, w.Body)
	}
	if w := call(`{"action":"close","tabID":"missing"}`); w.Code != http.StatusBadRequest {
		t.Errorf("tab-targeted close must not close the whole browser: %d", w.Code)
	}
	if w := request(t, s, dir, "ses_target", "action", `{"action":"resize","tabID":"missing","width":640,"height":480}`, false); w.Code != http.StatusBadRequest {
		t.Errorf("tab-targeted resize must not change the browser-wide viewport: %d", w.Code)
	}
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		return
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "1")
	first := decodeState(t, call(`{"action":"navigate","url":"about:blank"}`))["tabID"].(string)
	second := decodeState(t, call(`{"action":"tab_new"}`))["tabID"].(string)
	if first == second {
		t.Fatal("expected two distinct tabs")
	}
	id := strconvQuote(first)
	if res := decodeState(t, call(`{"action":"snapshot","tabID":`+id+`}`)); res["tabID"] != first {
		t.Fatalf("explicit live target ignored: %v", res["tabID"])
	}
	decodeState(t, call(`{"action":"tab_close","tabID":`+id+`}`))
	for _, body := range []string{
		`{"action":"evaluate","text":"document.title = 'wrong tab'","tabID":` + id + `}`,
		`{"action":"snapshot","tabID":` + id + `}`,
		`{"action":"navigate","url":"about:blank","tabID":` + id + `}`,
	} {
		if w := call(body); w.Code != http.StatusConflict {
			t.Errorf("stale tab accepted: %d %s", w.Code, body)
		}
	}
	if res := decodeState(t, call(`{"action":"snapshot"}`)); res["tabID"] != second || res["title"] == "wrong tab" {
		t.Fatalf("wrong tab modified: %v", res)
	}
	// If the page closes itself on the first click, even a same-URL fallback
	// must not receive a second click or supply the automatically attached snapshot.
	child := decodeState(t, call(`{"action":"tab_new"}`))["tabID"].(string)
	decodeState(t, call(`{"action":"evaluate","text":"document.body.innerHTML = '<button id=bye onclick=window.close()>close</button>'"}`))
	res := decodeState(t, call(`{"action":"batch","tabID":`+strconvQuote(child)+`,"includeSnapshot":true,"steps":[{"action":"click","selector":"#bye"},{"action":"click","x":5,"y":5}]}`))
	batch, _ := res["batch"].(map[string]any)
	if batch["completedSteps"] != float64(1) || res["snapshot"] != nil || res["tabID"] == second {
		t.Fatalf("pinned batch followed a fallback: %v", res)
	}
}

func TestConversationsUseDifferentTabsForSameURL(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 to run Chrome integration tests")
	}
	pageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><title>" + r.URL.Path + "</title><p>" + r.URL.String() + "</p>"))
	}))
	defer pageServer.Close()

	s := New()
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetProfileRoot(filepath.Join(t.TempDir(), "browser-profile"))
	s.SetProfileResolver(func(_, _ string) string { return "store-shared" })

	dir := t.TempDir()
	sharedURL := pageServer.URL + "/shared?from=first"
	secondURL := pageServer.URL + "/second"

	doPost := func(session, body string) map[string]any {
		t.Helper()
		w := request(t, s, dir, session, "action", body, true)
		if w.Code != 200 {
			t.Fatalf("session=%s body=%s status=%d resp=%s", session, body, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	first := doPost("ses_conv_a", `{"action":"navigate","url":`+strconvQuote(sharedURL)+`}`)
	second := doPost("ses_conv_b", `{"action":"navigate","url":`+strconvQuote(sharedURL)+`}`)
	if first["tabID"] == second["tabID"] {
		t.Fatalf("independent conversations attached to the same tab %q for shared URL", first["tabID"])
	}

	doPost("ses_conv_b", `{"action":"navigate","url":`+strconvQuote(secondURL)+`}`)
	evalA := doPost("ses_conv_a", `{"action":"evaluate","text":"window.location.href"}`)
	if evalA["result"] != strconvQuote(sharedURL) || evalA["url"] != sharedURL {
		t.Fatalf("conversation A tab was overwritten by conversation B: got result=%v url=%v, want %q", evalA["result"], evalA["url"], sharedURL)
	}

	// Direct workstore_<storeKey> caller (where callerSession == sc.sessionID)
	// must also get its own tab and restore it without overwriting coding sessions.
	storeInitialURL := pageServer.URL + "/store"
	storeNextURL := pageServer.URL + "/store-next"
	storeFirst := doPost("workstore_store-shared", `{"action":"navigate","url":`+strconvQuote(storeInitialURL)+`}`)
	if storeFirst["tabID"] == first["tabID"] || storeFirst["tabID"] == second["tabID"] {
		t.Fatalf("direct workstore caller overwrote conversation tab: storeTab=%v convA=%v convB=%v", storeFirst["tabID"], first["tabID"], second["tabID"])
	}
	// Switch active tab to ses_conv_a, then navigate workstore_store-shared again.
	doPost("ses_conv_a", `{"action":"snapshot"}`)
	storeSecond := doPost("workstore_store-shared", `{"action":"navigate","url":`+strconvQuote(storeNextURL)+`}`)
	if storeSecond["tabID"] != storeFirst["tabID"] {
		t.Fatalf("direct workstore caller did not restore its own tab: got %v, want %v", storeSecond["tabID"], storeFirst["tabID"])
	}
	stateA := request(t, s, dir, "ses_conv_a", "state", "", true)
	if stateA.Code != 200 {
		t.Fatalf("ses_conv_a state: %d %s", stateA.Code, stateA.Body.String())
	}
	var parsedStateA map[string]any
	if err := json.Unmarshal(stateA.Body.Bytes(), &parsedStateA); err != nil {
		t.Fatal(err)
	}
	if parsedStateA["tabID"] != first["tabID"] || parsedStateA["url"] != sharedURL {
		t.Fatalf("ses_conv_a state corrupted after direct workstore navigation: got tab=%v url=%v, want tab=%v url=%q", parsedStateA["tabID"], parsedStateA["url"], first["tabID"], sharedURL)
	}
	stateStore := request(t, s, dir, "workstore_store-shared", "state", "", true)
	if stateStore.Code != 200 {
		t.Fatalf("workstore_store-shared state: %d %s", stateStore.Code, stateStore.Body.String())
	}
	var parsedStateStore map[string]any
	if err := json.Unmarshal(stateStore.Body.Bytes(), &parsedStateStore); err != nil {
		t.Fatal(err)
	}
	if parsedStateStore["tabID"] != storeFirst["tabID"] || parsedStateStore["url"] != storeNextURL {
		t.Fatalf("workstore_store-shared state did not restore its own tab: got tab=%v url=%v, want tab=%v url=%q", parsedStateStore["tabID"], parsedStateStore["url"], storeFirst["tabID"], storeNextURL)
	}

	// Also verify when direct workstore_* is the FIRST caller on a fresh shared scope,
	// followed by a coding session, followed by direct workstore_* navigating again.
	s2 := New()
	defer s2.Close()
	s2.SetAgentToken("secret")
	s2.SetProfileRoot(filepath.Join(t.TempDir(), "browser-profile-2"))
	s2.SetProfileResolver(func(_, _ string) string { return "audit-shared" })
	dir2 := t.TempDir()
	doPost2 := func(session, body string) map[string]any {
		t.Helper()
		w := request(t, s2, dir2, session, "action", body, true)
		if w.Code != 200 {
			t.Fatalf("session=%s body=%s status=%d resp=%s", session, body, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	storeTab := doPost2("workstore_audit-shared", `{"action":"navigate","url":`+strconvQuote(storeInitialURL)+`}`)
	codingTab := doPost2("ses_coding", `{"action":"navigate","url":`+strconvQuote(secondURL)+`}`)
	storeChanged := doPost2("workstore_audit-shared", `{"action":"navigate","url":`+strconvQuote(storeNextURL)+`}`)
	if storeChanged["tabID"] != storeTab["tabID"] || storeChanged["tabID"] == codingTab["tabID"] {
		t.Fatalf("direct store scope changed coding session tab instead of restoring its own: storeTab=%v codingTab=%v storeNextTab=%v", storeTab["tabID"], codingTab["tabID"], storeChanged["tabID"])
	}
	codingStateW := request(t, s2, dir2, "ses_coding", "state", "", true)
	var codingState map[string]any
	if err := json.Unmarshal(codingStateW.Body.Bytes(), &codingState); err != nil {
		t.Fatal(err)
	}
	if codingState["tabID"] != codingTab["tabID"] || codingState["url"] != secondURL {
		t.Fatalf("coding session URL overwritten by direct store navigation: got tab=%v url=%v, want tab=%v url=%q", codingState["tabID"], codingState["url"], codingTab["tabID"], secondURL)
	}
}

func TestSharedWindowAvoidsPhantomBlankTabs(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 to run Chrome integration tests")
	}
	pageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<!doctype html><title>" + r.URL.Path + "</title><button id='btn'>Orders</button><p>" + r.URL.String() + "</p>"))
	}))
	defer pageServer.Close()

	// 1. Cold-starting via tab_new with a URL must navigate the initial tab directly
	// instead of leaving an orphaned about:blank tab alongside a second tab.
	sCold := New()
	defer sCold.Close()
	sCold.SetAgentToken("secret")
	sCold.SetProfileRoot(filepath.Join(t.TempDir(), "profile-cold"))
	dirCold := t.TempDir()
	coldURL := pageServer.URL + "/cold-tab-new"
	wCold := request(t, sCold, dirCold, "ses_cold", "action", `{"action":"tab_new","url":`+strconvQuote(coldURL)+`}`, true)
	if wCold.Code != 200 {
		t.Fatalf("cold tab_new: %d %s", wCold.Code, wCold.Body.String())
	}
	var coldRes map[string]any
	if err := json.Unmarshal(wCold.Body.Bytes(), &coldRes); err != nil {
		t.Fatal(err)
	}
	if tabs := coldRes["tabs"].([]any); len(tabs) != 1 || coldRes["url"] != coldURL {
		t.Fatalf("cold tab_new left extra blank tab: url=%v tabs=%v", coldRes["url"], tabs)
	}

	// 2. Shared workstore_* tab: unbound chat session reading/clicking/evaluating
	// reuses the open store tab instead of spawning about:blank, and UI pointer
	// moves in another session also never spawn about:blank.
	sStore := New()
	defer sStore.Close()
	sStore.SetAgentToken("secret")
	sStore.SetProfileRoot(filepath.Join(t.TempDir(), "profile-store"))
	sStore.SetProfileResolver(func(_, _ string) string { return "amazon-us" })
	dirStore := t.TempDir()
	storeURL := pageServer.URL + "/seller-central"
	wStore := request(t, sStore, dirStore, "workstore_amazon-us", "action", `{"action":"navigate","url":`+strconvQuote(storeURL)+`}`, false)
	if wStore.Code != 200 {
		t.Fatalf("open store portal: %d %s", wStore.Code, wStore.Body.String())
	}
	for _, body := range []string{
		`{"action":"snapshot"}`,
		`{"action":"click","selector":"#btn"}`,
		`{"action":"evaluate","text":"window.location.href"}`,
	} {
		w := request(t, sStore, dirStore, "ses_work_chat", "action", body, true)
		if w.Code != 200 {
			t.Fatalf("ses_work_chat %s: %d %s", body, w.Code, w.Body.String())
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if tabs := out["tabs"].([]any); len(tabs) != 1 || out["url"] != storeURL {
			t.Fatalf("ses_work_chat %s spawned unexpected tab or changed URL: url=%v tabs=%v", body, out["url"], tabs)
		}
	}
	// UI pointer hover in an unbound session must never spawn about:blank.
	wPtr := request(t, sStore, dirStore, "ses_other_inspector", "action", `{"action":"pointer","phase":"move","x":10,"y":10}`, false)
	if wPtr.Code != 200 {
		t.Fatalf("pointer move: %d %s", wPtr.Code, wPtr.Body.String())
	}
	var ptrRes map[string]any
	if err := json.Unmarshal(wPtr.Body.Bytes(), &ptrRes); err != nil {
		t.Fatal(err)
	}
	if tabs := ptrRes["tabs"].([]any); len(tabs) != 1 {
		t.Fatalf("pointer move in unbound session spawned about:blank: tabs=%v", tabs)
	}

	// 3. Isolated conversations with no shared store tab: unbound session B
	// probing snapshot gets idle empty tabs (no leak, no about:blank), mutating
	// without navigate gets 409, and failed navigation cleans up its blank tab.
	sIso := New()
	defer sIso.Close()
	sIso.SetAgentToken("secret")
	sIso.SetProfileRoot(filepath.Join(t.TempDir(), "profile-iso"))
	dirIso := t.TempDir()
	privURL := pageServer.URL + "/private-a"
	wA := request(t, sIso, dirIso, "ses_priv_a", "action", `{"action":"navigate","url":`+strconvQuote(privURL)+`}`, true)
	if wA.Code != 200 {
		t.Fatalf("ses_priv_a navigate: %d %s", wA.Code, wA.Body.String())
	}
	wProbeB := request(t, sIso, dirIso, "ses_priv_b", "action", `{"action":"snapshot"}`, true)
	if wProbeB.Code != 200 {
		t.Fatalf("ses_priv_b snapshot: %d %s", wProbeB.Code, wProbeB.Body.String())
	}
	var probeB State
	if err := json.Unmarshal(wProbeB.Body.Bytes(), &probeB); err != nil {
		t.Fatal(err)
	}
	if len(probeB.Tabs) != 0 || probeB.URL != "" {
		t.Fatalf("ses_priv_b snapshot leaked tab or opened blank: %+v", probeB)
	}
	if wMutB := request(t, sIso, dirIso, "ses_priv_b", "action", `{"action":"evaluate","text":"location.href"}`, true); wMutB.Code != 409 {
		t.Fatalf("expected 409 for unbound ses_priv_b evaluate, got %d %s", wMutB.Code, wMutB.Body.String())
	}
	// Failed cross-session navigation must clean up its temporary about:blank tab.
	wFailNav := request(t, sIso, dirIso, "ses_priv_b", "action", `{"action":"navigate","url":"http://127.0.0.1:1/unreachable"}`, true)
	if wFailNav.Code != 502 {
		t.Fatalf("expected 502 on unreachable URL, got %d %s", wFailNav.Code, wFailNav.Body.String())
	}
	wStateA := request(t, sIso, dirIso, "ses_priv_a", "state", "", true)
	var stateA State
	if err := json.Unmarshal(wStateA.Body.Bytes(), &stateA); err != nil {
		t.Fatal(err)
	}
	if len(stateA.Tabs) != 1 || stateA.URL != privURL {
		t.Fatalf("failed tab_new left orphaned about:blank tab: %+v", stateA)
	}
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
