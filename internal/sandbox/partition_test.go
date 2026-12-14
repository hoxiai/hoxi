package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

func TestPartitionView(t *testing.T) {
	home := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")
	root := hoxipaths.WorkStoresDir()
	leaf := filepath.Join(root, "demo", "one")
	sibling := filepath.Join(root, "demo", "two")
	scratch := resolvePathSymlinks(t.TempDir())
	secret := filepath.Join(home, ".ssh")
	for _, path := range []string{leaf, secret, hoxipaths.WorkRuntimesDir()} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{root, filepath.Dir(leaf), home, scratch, filepath.Join(root, "missing")} {
		if _, err := partitionProfile(NetworkDeny, scratch, root, bad); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}
	p, err := partitionProfile(NetworkDeny, scratch, root, leaf)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Filesystem.AllowWrite) != 2 || !hasPathRule(p.Filesystem.AllowWrite, leaf, PathSubtree) || !hasPathRule(p.Filesystem.DenyRead, secret, PathSubtree) {
		t.Fatal("invalid partition profile")
	}
	if err := os.MkdirAll(sibling, 0700); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{sibling, secret} {
		if err := os.WriteFile(filepath.Join(dir, "private"), []byte("hidden"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if BackendName() == "" {
		bin, args, err := WrapPartitionedExec(NetworkDeny, 0, scratch, root, leaf, "program", nil)
		if err == nil || bin != "" || len(args) != 0 {
			t.Fatal("partitioned execution must fail closed without an OS backend")
		}
		return
	}
	args, err := BuildBwrapArgs(p)
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(args, " ")
	mask := strings.Index(plan, "--tmpfs "+root+" --dir "+leaf+" --remount-ro "+root)
	if mask < 0 || strings.Index(plan, "--bind "+leaf+" "+leaf) < mask || !slices.Contains(args, "--unshare-net") || slices.Contains(args, sibling) {
		t.Fatalf("invalid partition mount order: %s", plan)
	}
	if !CanApply() {
		t.Skip("OS sandbox unavailable")
	}
	check := func(script string, allowed bool) {
		t.Helper()
		bin, args, err := WrapPartitionedExec(NetworkDeny, 0, scratch, root, leaf, "/bin/sh", []string{"-c", script})
		if err != nil {
			t.Fatal(err)
		}
		if err := runCommand(bin, args...); (err == nil) != allowed {
			t.Fatalf("%q allowed=%t: %v", script, allowed, err)
		}
	}
	for _, dir := range []string{leaf, scratch} {
		check("echo ok > "+shellQuote(filepath.Join(dir, "ok"))+" && cat "+shellQuote(filepath.Join(dir, "ok")), true)
	}
	for _, dir := range []string{sibling, secret} {
		check("cat "+shellQuote(filepath.Join(dir, "private")), false)
	}
	for _, dir := range []string{sibling, hoxipaths.WorkRuntimesDir(), home} {
		check("echo no > "+shellQuote(filepath.Join(dir, "no")), false)
	}
}

func TestPartitionSeatbeltAllowsAncestorMetadataAndRejectsLibrary(t *testing.T) {
	home := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("HOXI_HOME", "")
	root := hoxipaths.WorkStoresDir()
	leaf := filepath.Join(root, "demo", "one")
	scratch := resolvePathSymlinks(t.TempDir())
	homeLib := filepath.Join(home, "Library", "LaunchAgents")
	for _, path := range []string{leaf, homeLib} {
		if err := os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := InstallerProfile(NetworkDeny, scratch, homeLib); err == nil {
		t.Fatal("expected InstallerProfile to reject ~/Library/LaunchAgents")
	}
	p, err := partitionProfile(NetworkDeny, scratch, root, leaf)
	if err != nil {
		t.Fatal(err)
	}
	text, err := ProfileText(p)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := quoteProfilePath(filepath.Dir(leaf))
	if err != nil || !strings.Contains(text, "(allow file-read-metadata") || !strings.Contains(text, parent) {
		t.Fatalf("expected Seatbelt profile to allow ancestor metadata for realpath, got:\n%s", text)
	}
	p.partition.listenPort = 18080
	if _, err := BuildBwrapArgs(p); err == nil {
		t.Fatal("expected BuildBwrapArgs to reject listenPort under isolated network mode")
	}
}
