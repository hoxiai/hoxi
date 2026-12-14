package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestAudioSessionLifetime(t *testing.T) {
	f := newGateFixture(t)
	defer f.revoke()
	s := f.svc
	check := func(cloud bool) error {
		return s.CheckAudioSession(desktopTestSession, f.dir, "hoxi_music", "intro.mp3", cloud)
	}
	if err := os.WriteFile(filepath.Join(f.dir, "hoxi.json"), []byte(`{"permission":{"hoxi_tools":"deny"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if check(true) == nil || check(false) != nil {
		t.Fatal("project cloud tool deny must not allow cloud or block BYOK")
	}
	for _, stop := range []func(){
		func() { s.AbortSession(desktopTestSession) },
		func() {
			defer s.gate.beginSessionDeletion(desktopTestSession)()
			if _, _, err := s.BindAudioSession(t.Context(), desktopTestSession); err == nil {
				t.Fatal("new audio admitted during deletion")
			}
		},
		s.CloseAll,
	} {
		ctx, release, err := s.BindAudioSession(t.Context(), desktopTestSession)
		if err != nil {
			t.Fatal(err)
		}
		stop()
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatal("audio request survived stop")
		}
		release()
		s.gate.mu.Lock()
		n := len(s.gate.audioJobs)
		s.gate.mu.Unlock()
		if n != 0 {
			t.Fatal("orphan audio session")
		}
	}
}
