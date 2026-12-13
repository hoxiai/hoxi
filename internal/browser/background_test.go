package browser

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

const selectBackground = `{"action":"mode","window":false,"background":true}`

func TestBackgroundModeOwnershipAndLifecycle(t *testing.T) {
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	clock := newFakeClock()
	s := newService(clock.Now, time.Hour)
	defer s.Close()
	s.SetAgentToken("secret")
	s.SetDefaultWindowMode(true)
	s.SetProfileRoot(filepath.Join(t.TempDir(), "profile"))
	s.SetProfileResolver(func(string, string) string { return "default" })
	s.SetSessionResolver(func(id, _ string) (string, error) {
		if id == "engine" {
			return "ses_a", nil
		}
		return id, nil
	})
	dir := t.TempDir()
	key := canonicalKey(t, dir, "ses_a")
	for _, body := range []string{selectBackground, `{"action":"navigate","url":"about:blank","background":true}`, `{"action":"close","background":false}`} {
		if w := request(t, s, dir, "engine", "action", body, true); w.Code != 400 {
			t.Fatalf("agent set persistence: %s: %d", body, w.Code)
		}
	}
	if w := request(t, s, dir, "ses_a", "action", `{"action":"mode","window":true,"background":true}`, false); w.Code != 400 {
		t.Fatal("window and background must be mutually exclusive")
	}
	decodeState(t, request(t, s, dir, "ses_b", "action", `{"action":"control","manual":true}`, false))
	state := decodeState(t, request(t, s, dir, "ses_a", "action", selectBackground, false))
	if sc := liveScope(s, key); sc == nil || sc.window || sc.browser != nil || state["mode"] != backgroundMode {
		t.Fatalf("mode must be lazy, isolated and headless: %v", state)
	}
	decodeState(t, request(t, s, dir, "ses_a", "action", `{"action":"control","manual":true}`, false))
	if w := request(t, s, dir, "engine", "action", `{"action":"close"}`, true); w.Code != 403 {
		t.Fatal("agent bypassed takeover")
	}
	decodeState(t, request(t, s, dir, "ses_a", "action", `{"action":"control","manual":false}`, false))
	busy := true
	s.SetSessionBusyChecker(func(id string) bool { return id == "ses_a" && busy })
	fakeRunning(t, s, key)
	clock.Advance(48 * time.Hour)
	if s.closeIdleScopes() != 0 {
		t.Fatal("busy browser closed with inspector disconnected")
	}
	busy = false
	if s.closeIdleScopes() != 1 {
		t.Fatal("idle browser retained")
	}
	state = decodeState(t, request(t, s, dir, "engine", "state", "", true))
	if state["mode"] != backgroundMode || state["idleClosed"] != true {
		t.Fatalf("idle scope lost its preference: %v", state)
	}
	decodeState(t, request(t, s, dir, "ses_a", "action", `{"action":"resize","width":800,"height":600}`, false))
	if state := decodeState(t, request(t, s, dir, "engine", "action", `{"action":"close"}`, true)); state["mode"] != backgroundMode {
		t.Fatalf("close switched to desktop: %v", state)
	}
	if state := decodeState(t, request(t, s, dir, "ses_b", "state", "", false)); state["manual"] != true || state["mode"] != "window" {
		t.Fatalf("unrelated window changed: %v", state)
	}
	decodeState(t, request(t, s, dir, "ses_a", "action", `{"action":"mode","window":false}`, false))
	if saved, err := s.savedBackground(key); err != nil || saved {
		t.Fatal("temporary mode retained opt-in", err)
	}
}

func TestBackgroundProfileIsolationAndCleanup(t *testing.T) {
	s, root := newProfileService(t)
	key := canonicalKey(t, t.TempDir(), "ses_test")
	if err := s.saveBackground(key, true); err != nil {
		t.Fatal(err)
	}
	sc, err := s.acquire(context.Background(), key, true)
	if err != nil {
		t.Fatal(err)
	}
	<-sc.gate
	profile, err := s.backgroundProfile(sc, StoreEnvConfig{StoreID: "a"})
	if err != nil || !strings.HasPrefix(profile, root+"-background"+string(filepath.Separator)) {
		t.Fatal(profile, err)
	}
	for _, id := range []string{"b", "../../outside", ""} {
		if path, err := s.backgroundProfile(sc, StoreEnvConfig{StoreID: id}); err != nil || path == profile || filepath.Dir(path) != filepath.Dir(profile) {
			t.Fatal("unsafe store isolation", path, err)
		}
	}
	if ok, err := s.savedBackground(scopeKey{t.TempDir(), key.session}); err != nil || ok {
		t.Fatal("preference leaked across worktrees", err)
	}
	if err := sc.reserveBackgroundProfile(profile); err != nil {
		t.Fatal(err)
	}
	if _, err := lockBackgroundProfile(profile); !errors.Is(err, errBackgroundBusy) {
		t.Fatal("did not reject conflicting owner", err)
	}
	writeProfileFile(t, filepath.Join(profile, "Default", "Cookies"), 10)
	writeProfileFile(t, filepath.Join(profile, "Default", "Cache", "data"), 20)
	if freed, skipped := s.ClearProfileCaches(); freed != 0 || skipped != 1 {
		t.Fatal("cleaned running profile", freed, skipped)
	}
	sc.resetBrowser()
	if s.SessionProfileBytes(key.session) != 30 || s.ProfileStorageBytes() != 30 {
		t.Fatal("missing bytes")
	}
	if freed, skipped := s.ClearProfileCaches(); freed != 20 || skipped != 0 {
		t.Fatal("unexpected cache accounting", freed, skipped)
	}
	if s.ForgetSession(key.session) != 10 || exists(filepath.Dir(profile)) {
		t.Fatal("session deletion left login data or mode marker behind")
	}
	if w := request(t, s, key.directory, "preview_1", "action", selectBackground, false); w.Code == 200 {
		t.Fatal("preview may not persist a profile")
	}
	if err := os.Symlink(t.TempDir(), filepath.Dir(profile)); err != nil {
		t.Fatal(err)
	}
	if w := request(t, s, key.directory, key.session, "action", selectBackground, false); w.Code == 200 {
		t.Fatal("followed symlinked profile directory")
	}
}

func TestBackgroundDeletionWhileInUse(t *testing.T) {
	s, root := newProfileService(t)
	key := canonicalKey(t, t.TempDir(), "ses_delete")
	if err := s.saveBackground(key, true); err != nil {
		t.Fatal(err)
	}
	sc, err := s.acquire(context.Background(), key, true)
	if err != nil {
		t.Fatal(err)
	}
	// Hold the gate and wait until deletion has unregistered this scope.
	done := make(chan struct{})
	go func() { s.ForgetSession(key.session); close(done) }()
	select {
	case <-sc.ctx.Done():
	case <-time.After(time.Second):
		<-sc.gate
		t.Fatal("deletion did not retire scope")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	next, err := s.acquire(ctx, key, true)
	<-sc.gate
	if next != nil {
		<-next.gate
	}
	<-done
	if !errors.Is(err, errSessionDeleting) {
		t.Fatal("concurrent recreation was not blocked", err)
	}
	// An independent owner may still hold the Chrome profile lease. Never
	// delete under it; complete cleanup when the last owner releases it.
	if err := s.saveBackground(key, true); err != nil {
		t.Fatal(err)
	}
	owner := New()
	defer owner.Close()
	owner.SetProfileRoot(root)
	other, err := owner.acquire(ctx, key, true)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := owner.backgroundProfile(other, StoreEnvConfig{})
	if err == nil {
		err = other.reserveBackgroundProfile(profile)
	}
	<-other.gate
	if err != nil {
		t.Fatal(err)
	}
	writeProfileFile(t, filepath.Join(profile, "Cookies"), 8)
	if s.ForgetSession(key.session) != 0 || !exists(profile) || !pendingBackgroundDeletion(filepath.Dir(profile)) {
		t.Fatal("did not defer cleanup of leased profile")
	}
	owner.Close()
	if exists(filepath.Dir(profile)) {
		t.Fatal("last owner left profile behind")
	}
}

func TestBackgroundBindingCheckedBeforeReadingOrActing(t *testing.T) {
	for _, action := range []string{"snapshot", "screenshot", "click"} {
		s, _ := newProfileService(t)
		s.SetAgentToken("secret")
		key := canonicalKey(t, t.TempDir(), "ses_binding")
		if err := s.saveBackground(key, true); err != nil {
			t.Fatal(err)
		}
		sc := fakeRunning(t, s, key)
		sc.env = StoreEnvConfig{StoreID: "account-a"}
		sc.envFingerprint = sc.env.fingerprint()
		sc.profile, _ = s.backgroundProfile(sc, sc.env)
		sc.persistentProfile = true
		s.SetEnvironmentResolver(func(string, string) (StoreEnvConfig, error) {
			return StoreEnvConfig{StoreID: "account-b"}, nil
		})
		w := request(t, s, key.directory, key.session, "action", `{"action":"`+action+`"}`, true)
		if w.Code == 200 || !strings.Contains(w.Body.String(), errBindingChanged.Error()) || sc.browser != nil {
			t.Fatalf("%s reused stale account: %d %s", action, w.Code, w.Body.String())
		}
	}
}

func TestWindowDoesNotReclaimBusyBrowserBetweenAgentCalls(t *testing.T) {
	s, root := newProfileService(t)
	s.SetSessionBusyChecker(func(id string) bool { return id == "running" })
	busy := fakeRunning(t, s, scopeKey{t.TempDir(), "running"})
	busy.window, busy.persistentProfile, busy.profile = true, true, root
	other := &scope{sessionID: "other", window: true}
	profile, err := s.acquirePersistentProfile(other)
	if err != nil || profile == root || busy.browser == nil {
		t.Fatal("busy Chrome was interrupted by another conversation", profile, err)
	}
}

func TestBackgroundChromeRealPersistence(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("set HOXI_BROWSER_TEST=1 for Chrome integration")
	}
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = io.WriteString(w, `<title>new</title><input id="name"><button id="save" onclick="localStorage.name=document.querySelector('#name').value;document.cookie='fixture=yes; Max-Age=3600';document.title='saved'">Save</button><script>if(document.cookie.includes('fixture=yes')) document.title=localStorage.name</script>`)
	}))
	defer page.Close()
	root, dir := filepath.Join(t.TempDir(), "profile"), t.TempDir()
	start := func() *Service {
		s := New()
		t.Cleanup(s.Close)
		s.SetAgentToken("secret")
		s.SetProfileRoot(root)
		s.SetDefaultWindowMode(true)
		return s
	}
	s := start()
	call := func(id, body string, agent bool) map[string]any {
		t.Helper()
		return decodeState(t, request(t, s, dir, id, "action", body, agent))
	}
	nav := `{"action":"navigate","url":"` + page.URL + `"}`
	call("a", selectBackground, false)
	if st := call("a", nav, true); st["title"] != "new" || st["mode"] != backgroundMode {
		t.Fatal(st)
	}
	call("a", `{"action":"evaluate","text":"window.resizes=0;window.onresize=()=>resizes++;0"}`, true)
	mux := http.NewServeMux()
	s.RegisterRoutes(mux)
	server := httptest.NewServer(mux)
	defer server.Close()
	u := "ws" + strings.TrimPrefix(server.URL, "http") + "/api/hoxi/browser/stream?sessionID=a&directory=" + url.QueryEscape(dir)
	for range 2 {
		conn, _, err := websocket.DefaultDialer.Dial(u, http.Header{"Origin": []string{"wails://wails"}})
		if err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		var frame streamFrame
		err = conn.ReadJSON(&frame)
		_ = conn.Close()
		if err != nil || frame.Image == "" || frame.Width != 1280 || frame.Height != 800 {
			t.Fatalf("background preview: %dx%d, %v", frame.Width, frame.Height, err)
		}
	}
	if st := call("a", `{"action":"evaluate","text":"window.resizes"}`, true); st["result"] != "0" {
		t.Fatal("passive preview resized the page", st)
	}
	call("a", `{"action":"type","selector":"#name","text":"retained"}`, true)
	call("a", `{"action":"click","selector":"#save"}`, true)
	if st := call("a", `{"action":"snapshot"}`, true); st["title"] != "saved" {
		t.Fatal(st)
	}
	call("b", selectBackground, false)
	if st := call("b", nav, true); st["title"] != "new" {
		t.Fatal("other session read login", st)
	}
	call("a", `{"action":"close"}`, true)
	s.Close()
	s = start()
	if st := call("a", nav, true); st["mode"] != backgroundMode || st["title"] != "retained" {
		t.Fatal("persistent cookie and local storage did not survive restart", st)
	}
	call("a", `{"action":"mode","window":false}`, false)
	if st := call("a", nav, true); st["title"] != "new" || st["mode"] == backgroundMode {
		t.Fatal("temporary mode read login", st)
	}
	if s.ForgetSession("a") == 0 || s.SessionProfileBytes("a") != 0 || s.SessionProfileBytes("b") == 0 {
		t.Fatal("deletion did not target exactly one conversation")
	}
}

func TestFailedBackgroundModeSwitchPreservesChromeExtension(t *testing.T) {
	s, root := newProfileService(t)
	dir := t.TempDir()
	key := canonicalKey(t, dir, "ses_ext_mode")
	sc, err := s.acquire(context.Background(), key, true)
	if err != nil {
		t.Fatal(err)
	}
	ext := &extensionBridge{done: make(chan struct{}), responses: make(chan extensionReply, 1)}
	sc.extension = ext
	<-sc.gate

	// Force saveBackground to fail after acquire succeeds (empty profile root).
	s.SetProfileRoot("")

	if w := request(t, s, dir, key.session, "action", selectBackground, false); w.Code != 409 {
		t.Fatalf("expected 409 when saveBackground fails, got %d: %s", w.Code, w.Body.String())
	}
	if sc.extension != ext || ext.isDisconnected() || sc.background {
		t.Fatal("failed mode switch closed Chrome extension or mutated background mode")
	}

	// Once persistence is unblocked, switching to background disconnects Chrome Link cleanly.
	s.SetProfileRoot(root)
	state := decodeState(t, request(t, s, dir, key.session, "action", selectBackground, false))
	if state["mode"] != backgroundMode || sc.extension != nil || !ext.isDisconnected() || !sc.background {
		t.Fatalf("successful mode switch did not disconnect Chrome extension cleanly: %v", state)
	}
}
