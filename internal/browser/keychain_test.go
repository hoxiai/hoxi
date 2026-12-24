package browser

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/synctest"
)

func TestBrowserKeychainPreflight(t *testing.T) {
	t.Setenv("HOXI_BROWSER_HEADLESS", "")
	// Resolve an inert fixture instead of requiring an installed browser or
	// querying the developer's keychain on any platform.
	pick, header := pickedEngineFixture(t, t.TempDir())
	if err := os.WriteFile(pick, []byte(header+"fixture"), 0o700); err != nil {
		t.Fatal(err)
	}
	path, digest, err := InspectPickedBrowser(pick)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{DefaultModeWindow, DefaultModeBackground} {
		t.Run(mode, func(t *testing.T) {
			s, _ := newProfileService(t)
			s.SetAgentToken("secret")
			s.SetEngine(Settings{Engine: "custom", CustomExecutable: path, CustomSHA256: digest})
			if err := s.SetDefaultMode(mode); err != nil {
				t.Fatal(err)
			}
			calls := 0
			s.keychain = &browserKeychain{probe: func() error {
				calls++
				if calls == 1 {
					return errKeychainLocked
				}
				return errKeychainUnavailable
			}}
			dir := t.TempDir()
			key := canonicalKey(t, dir, "ses_keychain")
			const navigate = `{"action":"navigate","url":"about:blank"}`
			for i, want := range []error{errKeychainLocked, errKeychainUnavailable} {
				if i == 1 {
					decodeState(t, request(t, s, dir, key.session, "action", `{"action":"control","manual":true}`, false))
				}
				w := request(t, s, dir, key.session, "action", navigate, i == 0)
				if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), want.Error()) || strings.Contains(w.Body.String(), path) {
					t.Fatalf("unexpected response: %d %s", w.Code, w.Body.String())
				}
				sc := liveScope(s, key)
				if sc == nil || sc.browser != nil || sc.profile != "" || sc.releaseProfile != nil || sc.allocatorCancel != nil || len(s.ControlActivities()) != 0 {
					t.Fatal("blocked startup allocated browser resources or displayed an overlay")
				}
				state := decodeState(t, request(t, s, dir, key.session, "state", "", false))
				if state["mode"] != mode || state["manual"] != (i == 1) || calls != i+1 {
					t.Fatalf("polling retried launch, changed mode or lost ownership: %+v, calls=%d", state, calls)
				}
			}
			if w := request(t, s, dir, key.session, "action", navigate, true); w.Code != http.StatusForbidden || calls != 2 {
				t.Fatal("manual lock bypassed after a failed launch")
			}
		})
	}
}

func TestBrowserKeychainWaitAndRecovery(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unblock := make(chan struct{})
		calls := 0
		k := &browserKeychain{probe: func() error {
			calls++
			<-unblock
			return nil
		}}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		lifetime, closeScope := context.WithCancel(t.Context())
		defer closeScope()
		result := make(chan error, 2)
		go func() { result <- k.check(ctx, t.Context()) }()
		go func() { result <- k.check(t.Context(), lifetime) }()
		synctest.Wait()
		cancel()
		closeScope()
		for range 2 {
			if err := <-result; !errors.Is(err, context.Canceled) {
				t.Fatalf("probe waiter ignored cancellation: %v", err)
			}
		}
		if err := k.check(t.Context(), t.Context()); !errors.Is(err, errKeychainUnavailable) || calls != 1 {
			t.Fatalf("stalled probe did not time out or spawned more probes: %v, calls=%d", err, calls)
		}
		close(unblock)
		synctest.Wait()
		if err := k.check(t.Context(), t.Context()); err != nil || calls != 2 {
			t.Fatalf("explicit retry did not recheck the keychain: %v, calls=%d", err, calls)
		}
	})
}

func TestBrowserKeychainTemporaryBypass(t *testing.T) {
	if os.Getenv("HOXI_BROWSER_TEST") != "1" {
		t.Skip("requires Chrome integration")
	}
	s, _ := newProfileService(t)
	s.SetAgentToken("secret")
	s.keychain = &browserKeychain{probe: func() error { return errKeychainUnavailable }}
	dir := t.TempDir()
	decodeState(t, request(t, s, dir, "ses_temp", "action", `{"action":"mode","window":false}`, false))
	decodeState(t, request(t, s, dir, "ses_temp", "action", `{"action":"navigate","url":"about:blank"}`, true))
	if len(s.ControlActivities()) != 0 {
		t.Fatal("temporary browser opened desktop feedback")
	}
}
