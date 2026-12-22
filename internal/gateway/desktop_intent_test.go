package gateway

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func consumeIntentInTest(t *testing.T, gw *Gateway) (DesktopIntent, bool) {
	t.Helper()
	res := serve(gw, http.MethodPost, "/api/hoxi/desktop/intent", "")
	if res.Code != http.StatusOK {
		t.Fatalf("consume intent status = %d, want 200", res.Code)
	}
	var body struct {
		Intent *DesktopIntent `json:"intent"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode intent response: %v", err)
	}
	if body.Intent == nil {
		return DesktopIntent{}, false
	}
	return *body.Intent, true
}

func TestFocusDesktopDirectoryOnly(t *testing.T) {
	dir := t.TempDir()
	gw := New(0, "test", dir, nil, nil)
	if gw.FocusDesktopWindow(dir, "") {
		t.Fatal("detached desktop reported success")
	}
	var focused, notified int
	gw.SetDesktopFocusHandler(func(_, _ string) { focused++ })
	gw.SetDesktopIntentNotifier(func() { notified++ })
	if !gw.FocusDesktopWindow("  "+dir+"  ", "") || focused != 1 || notified != 1 {
		t.Fatalf("focus calls=%d notifications=%d", focused, notified)
	}
	if _, ok := consumeIntentInTest(t, gw); ok {
		t.Fatal("ordinary HTTP client consumed private directory intent")
	}
	intent, ok := gw.ConsumeDesktopIntent()
	if !ok || intent.Action != "focus-directory" || intent.Directory != dir || intent.SessionID != "" {
		t.Fatalf("unexpected directory intent: %+v", intent)
	}
	if !gw.FocusDesktopWindow("", "") || focused != 2 || notified != 1 {
		t.Fatal("window-only focus must not queue another navigation")
	}
	if gw.FocusDesktopWindow("relative/path", "") || gw.FocusDesktopWindow(dir, "bad") {
		t.Fatal("invalid focus target accepted")
	}
	if _, ok := gw.ConsumeDesktopIntent(); ok {
		t.Fatal("directory intent replayed")
	}
	res := serve(gw, http.MethodPost, "/api/hoxi/desktop/focus", `{"directory":`+jsonString(dir)+`}`)
	intent, ok = gw.ConsumeDesktopIntent()
	if res.Code != http.StatusOK || !ok || intent.Action != "focus-directory" || intent.Directory != dir {
		t.Fatalf("HTTP focus status=%d intent=%+v", res.Code, intent)
	}
}

func TestDesktopIntentRoundTrip(t *testing.T) {
	dir := t.TempDir()
	gw := New(0, "test", dir, nil, nil)
	notified := 0
	gw.SetDesktopIntentNotifier(func() { notified++ })

	gw.QueueDesktopIntent(DesktopIntent{
		SessionID: " ses_abc ",
		MessageID: " msg_a_1 ",
		Directory: "  " + dir + string(filepath.Separator) + "  ",
	})
	if notified != 1 {
		t.Fatalf("notifier calls = %d, want 1", notified)
	}

	intent, ok := consumeIntentInTest(t, gw)
	if !ok {
		t.Fatal("expected a pending intent")
	}
	if intent.SessionID != "ses_abc" || intent.MessageID != "msg_a_1" || intent.Directory != dir {
		t.Fatalf("unexpected intent: %+v", intent)
	}

	if _, ok := consumeIntentInTest(t, gw); ok {
		t.Fatal("expected intent to be cleared after consume")
	}
}

func TestDesktopIntentIgnoresEmptyOrInvalidInputs(t *testing.T) {
	dir := t.TempDir()
	gw := New(0, "test", dir, nil, nil)
	notified := 0
	gw.SetDesktopIntentNotifier(func() { notified++ })

	invalidCases := []DesktopIntent{
		{Action: "focus-directory"},
		{Action: "focus-directory", Directory: dir, SessionID: "ses_other"},
		{SessionID: "   "},
		{SessionID: "ses_"},
		{SessionID: "abc_123"},
		{SessionID: "ses_bad.dot"},
		{SessionID: "ses_bad/slash"},
		{SessionID: "ses_" + strings.Repeat("a", 96)},
		{SessionID: "ses_valid", MessageID: "msg_"},
		{SessionID: "ses_valid", MessageID: "not_msg_1"},
		{SessionID: "ses_valid", MessageID: "msg_bad.dot"},
		{SessionID: "ses_valid", MessageID: "msg_" + strings.Repeat("a", 96)},
		{SessionID: "ses_valid", Directory: "relative/path"},
		{SessionID: "ses_valid", Directory: filepath.Join(dir, "with\nnewline")},
		{SessionID: "ses_valid", Directory: filepath.Join(dir, "with\x00null")},
		{Action: "unknown-action"},
		{Action: "unknown-action", SessionID: "ses_valid"},
	}
	for i, tc := range invalidCases {
		gw.QueueDesktopIntent(tc)
		if notified != 0 {
			t.Fatalf("case %d (%+v): notifier calls = %d, want 0", i, tc, notified)
		}
		if got, ok := consumeIntentInTest(t, gw); ok {
			t.Fatalf("case %d (%+v): expected no pending intent, got %+v", i, tc, got)
		}
	}
}

func TestDesktopIntentActionWithoutSession(t *testing.T) {
	gw := New(0, "test", t.TempDir(), nil, nil)
	for _, action := range []string{
		DesktopIntentActionAttention,
		DesktopIntentActionRunning,
		DesktopIntentActionNewThread,
		DesktopIntentActionHandoff,
		DesktopIntentActionPolicy,
		DesktopIntentActionSettings,
		DesktopIntentActionSyncKeepAwake,
	} {
		gw.QueueDesktopIntent(DesktopIntent{Action: action})
		got, ok := consumeIntentInTest(t, gw)
		if !ok || got.Action != action || got.SessionID != "" {
			t.Fatalf("action %q round-trip got %+v (ok=%v)", action, got, ok)
		}
	}
}

func TestDesktopFocusQueuesIntent(t *testing.T) {
	dir := t.TempDir()
	gw := New(0, "test", dir, nil, nil)
	focused := 0
	gw.SetDesktopFocusHandler(func(directory, sessionID string) { focused++ })

	res := serve(gw, http.MethodPost, "/api/hoxi/desktop/focus", `{"directory":`+jsonString(dir)+`,"sessionID":"ses_1"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("focus status = %d, want 200", res.Code)
	}
	if focused != 1 {
		t.Fatalf("focus handler calls = %d, want 1", focused)
	}
	intent, ok := gw.ConsumeDesktopIntent()
	if !ok || intent.SessionID != "ses_1" || intent.Directory != dir {
		t.Fatalf("unexpected intent: %+v (ok=%v)", intent, ok)
	}
}

func TestDesktopIntentRequiresPost(t *testing.T) {
	gw := New(0, "test", t.TempDir(), nil, nil)
	res := serve(gw, http.MethodGet, "/api/hoxi/desktop/intent", "")
	if res.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", res.Code)
	}
}
