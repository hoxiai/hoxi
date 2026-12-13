package runner

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/sandbox"
)

func TestSessionBundleCommandSnapshot(t *testing.T) {
	home := resolveExistingAncestors(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	ws := t.TempDir()
	s := NewService(ws, nil, nil, filepath.Join(home, "sessions.json"))
	t.Cleanup(s.CloseAll)
	rec := SessionRecord{ID: "ses_bundle", ProjectDir: ws, WorktreePath: ws, Runtime: "native", CommandSandbox: sandbox.Available()}
	if err := s.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(hoxipaths.WorkRuntimesDir(), "demo")
	binDir := filepath.Join(root, "bin")
	if err := os.MkdirAll(binDir, 0o700); err != nil {
		t.Fatal(err)
	}
	calls := 0
	version := "first"
	s.SetSessionBundleResolver(func(sid, dir string) (SessionBundleSpec, error) {
		calls++
		if sid != rec.ID || dir != ws {
			t.Fatalf("wrong scope: %q %q", sid, dir)
		}
		return SessionBundleSpec{
			ReadOnlyExecRoots: []string{root}, ExtraPathDirs: []string{binDir},
			ExtraEnv: map[string]string{"BUNDLE_VERSION": version, "GIT_ASKPASS": "blocked"},
		}, nil
	})
	base := []string{"PATH=/usr/bin"}
	cli, first, err := s.prepareCLICommand(rec, "/bin/echo", nil, base, nil)
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || !slices.Contains(cli.Env, "PATH=/usr/bin"+string(os.PathListSeparator)+binDir) ||
		!slices.Contains(cli.Env, "BUNDLE_VERSION=first") || slices.Contains(cli.Env, "GIT_ASKPASS=blocked") {
		t.Fatalf("inconsistent CLI launch after %d resolutions", calls)
	}
	retry, _, err := s.prepareCLICommand(rec, "/bin/echo", nil, base, &first)
	if err != nil || calls != 2 || !slices.Equal(cli.Env, retry.Env) {
		t.Fatalf("unchanged retry: %v (calls=%d)", err, calls)
	}
	version = "second"
	if cmd, _, err := s.prepareCLICommand(rec, "/bin/echo", nil, base, &first); err == nil || cmd != nil {
		t.Fatal("retried with a different binding")
	}
	native, err := s.prepareNativeCommand(rec, "", "/bin/echo", nil)
	if err != nil || calls != 4 || !slices.Contains(native.Env, "BUNDLE_VERSION=second") {
		t.Fatalf("inconsistent native launch: %v (calls=%d)", err, calls)
	}
	if sandbox.BackendName() == "seatbelt" && rec.CommandSandbox {
		for _, args := range [][]string{cli.Args, native.Args} {
			if !strings.Contains(strings.Join(args, " "), `subpath "`+root+`"`) {
				t.Fatal("command did not pin its selected runtime read-only")
			}
		}
	}
	reads, writes := s.sessionWorkspaceRoots(rec)
	if !slices.Contains(reads, root) || slices.Contains(writes, root) {
		t.Fatal("bundle root must be read-only for native file tools")
	}
	s.SetSessionBundleResolver(nil)
	if cmd, _, err := s.prepareCLICommand(rec, "/bin/echo", nil, base, &first); err == nil || cmd != nil {
		t.Fatal("revoked bundle survived retry")
	}
	s.SetSessionBundleResolver(func(_, _ string) (SessionBundleSpec, error) {
		return first, nil
	})
	if err := s.store.Delete(rec.ID); err != nil {
		t.Fatal(err)
	}
	if cmd, _, err := s.prepareCLICommand(rec, "/bin/echo", nil, base, &first); err == nil || cmd != nil {
		t.Fatal("deleted session retained its execution bundle")
	}
}

func TestSessionBundleCommandRejectsBrokenScope(t *testing.T) {
	ws, other := t.TempDir(), t.TempDir()
	s := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(s.CloseAll)
	rec := SessionRecord{ID: "ses_scope", WorktreePath: ws, ProjectDir: other, OpenCodeIDs: []string{"old"}, OpenCodeDirectories: map[string]string{"old": other}}
	if err := s.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	calls := 0
	broken := errors.New("invalid execution roots")
	s.SetSessionBundleResolver(func(_, _ string) (SessionBundleSpec, error) {
		calls++
		return SessionBundleSpec{}, broken
	})
	if _, err := s.ResolveSessionBundle(rec.ID, other); err == nil {
		t.Fatal("primary checkout must not impersonate an isolated session")
	}
	if _, err := s.ResolveSessionBundle("old", ws); err == nil {
		t.Fatal("stale handle received current sandbox's bundle")
	}
	if b, err := s.commandBundle(SessionRecord{}); err != nil || !b.IsEmpty() || calls != 0 {
		t.Fatal("draft or invalid scope reached the execution resolver")
	}
	if cmd, err := s.prepareNativeCommand(rec, "", "/bin/echo", nil); cmd != nil || !errors.Is(err, broken) {
		t.Fatalf("native launch ignored resolver failure: %v", err)
	}
	if cmd, _, err := s.prepareCLICommand(rec, "/bin/echo", nil, nil, nil); cmd != nil || !errors.Is(err, broken) {
		t.Fatalf("CLI launch ignored resolver failure: %v", err)
	}
	if _, err := s.runtimeCommandProfile(rec); !errors.Is(err, broken) {
		t.Fatalf("sandbox ignored resolver failure: %v", err)
	}
	if _, err := s.commandProfileWithRoots(rec, []string{filepath.Join(ws, "gone")}); err == nil {
		t.Fatal("disappearing execution root returned a broader default profile")
	}
	stderr := bytes.NewBufferString("stale error")
	if started, err := s.runRetrySubprocess(rec, "unused", nil, nil, SessionBundleSpec{}, nil, &activeProcess{}, stderr, false, nil); started || !errors.Is(err, broken) || stderr.Len() != 0 {
		t.Fatalf("retry masked bundle error: %v, stderr=%q", err, stderr)
	}
}

func TestSessionBundleDirectoryRecheckedAfterLinkChange(t *testing.T) {
	ws, other := t.TempDir(), t.TempDir()
	s := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(s.CloseAll)
	rec := SessionRecord{ID: "ses_redirect", WorktreePath: ws, ProjectDir: ws}
	if err := s.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(ws, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	s.SetSessionBundleResolver(func(_, dir string) (SessionBundleSpec, error) {
		if dir != ws {
			t.Fatal("resolver received a caller-controlled alias")
		}
		return SessionBundleSpec{}, nil
	})
	_ = normalizeComparePath(alias)
	if _, err := s.ResolveSessionBundle(rec.ID, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveSessionBundle(rec.ID, alias); err == nil {
		t.Fatal("session accepted a stale directory identity")
	}
	rec.ArchivedAt = 1
	if err := s.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveSessionBundle(rec.ID, ws); err == nil {
		t.Fatal("archived session reached bundle resolver")
	}
}

func TestSessionBundleLaunchFailureConsumesTicket(t *testing.T) {
	ws := t.TempDir()
	s := NewService(ws, nil, nil, filepath.Join(t.TempDir(), "sessions.json"))
	t.Cleanup(s.CloseAll)
	rec := SessionRecord{ID: "ses_ticket", WorktreePath: ws, ProjectDir: ws, Runtime: "native"}
	if err := s.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	broken := errors.New("resolver failed")
	s.SetSessionBundleResolver(func(_, _ string) (SessionBundleSpec, error) {
		return SessionBundleSpec{}, broken
	})
	const command = "echo blocked"
	ap := &activeProcess{steerQueue: &nativeSteerQueue{}}
	for _, run := range []func(context.Context, string, string) (string, int, error){s.nativeCommandRunner(rec, ap), s.nativePromotableCommandRunner(rec, ap)} {
		s.gate.stashNativeOnDemand(rec.ID, command, "one-shot")
		if _, _, err := run(t.Context(), ws, command); !errors.Is(err, broken) || ap.cmd != nil || s.gate.consumeNativeOnDemand(rec.ID, command) != "" {
			t.Fatalf("foreground failure leaked process or ticket: %v", err)
		}
	}
	bg := s.nativeBackgroundManager(rec)
	for _, want := range []error{broken, context.Canceled} {
		ctx, cancel := context.WithCancel(t.Context())
		if want == context.Canceled {
			cancel()
		}
		s.gate.stashNativeOnDemand(rec.ID, command, "one-shot")
		_, err := bg.Start(ctx, ws, command)
		cancel()
		if !errors.Is(err, want) || s.gate.consumeNativeOnDemand(rec.ID, command) != "" {
			t.Fatalf("background failure leaked ticket: %v", err)
		}
	}
	s.bgProcs.mu.Lock()
	defer s.bgProcs.mu.Unlock()
	if s.bgProcs.sessions[rec.ID] != nil {
		t.Fatal("failed background launch retained a session")
	}
}

func TestSessionBundleOnDemandOnlyUsesCoveredRoots(t *testing.T) {
	if !sandbox.CanApply() {
		t.Skip("command sandbox unavailable")
	}
	home := resolveExistingAncestors(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	ws := filepath.Join(home, "workspace")
	root := filepath.Join(hoxipaths.WorkRuntimesDir(), "demo")
	for _, dir := range []string{ws, root} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	s := NewService(ws, nil, nil, filepath.Join(home, "sessions.json"))
	t.Cleanup(s.CloseAll)
	rec := SessionRecord{ID: "ses_profile", WorktreePath: ws, ProjectDir: ws, CommandSandbox: true}
	if err := s.store.Put(rec); err != nil {
		t.Fatal(err)
	}
	profile, err := sandbox.NewManager("").WriteOnDemand(ws, nil)
	if err != nil {
		t.Fatal(err)
	}
	s.SetSessionBundleResolver(func(_, _ string) (SessionBundleSpec, error) {
		return SessionBundleSpec{ReadOnlyExecRoots: []string{root}}, nil
	})
	if cmd, err := s.prepareNativeCommand(rec, profile, "/bin/echo", nil); err != nil || cmd == nil {
		t.Fatalf("managed runtime rejected: %v", err)
	}
	root = ws
	if cmd, err := s.prepareNativeCommand(rec, profile, "/bin/echo", nil); err == nil || cmd != nil {
		t.Fatal("ticket accepted a read-only root it leaves writable")
	}
}

func TestSessionBundleRejectsRedirectedManagedZone(t *testing.T) {
	home := resolveExistingAncestors(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", filepath.Join(home, ".hoxi"))
	outside := filepath.Join(home, "other", "demo")
	for _, dir := range []string{outside, hoxipaths.WorkDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Dir(outside), hoxipaths.WorkPackagesDir()); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if b, err := SanitizeSessionBundleSpec(SessionBundleSpec{ReadOnlyExecRoots: []string{filepath.Join(hoxipaths.WorkPackagesDir(), "demo")}}); err == nil || !b.IsEmpty() {
		t.Fatal("managed zone followed an external link")
	}
}
