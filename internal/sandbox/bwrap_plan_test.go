package sandbox

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func indexOfArgSequence(args []string, seq ...string) int {
	if len(seq) == 0 || len(seq) > len(args) {
		return -1
	}
	for i := 0; i <= len(args)-len(seq); i++ {
		matched := true
		for j := range seq {
			if args[i+j] != seq[j] {
				matched = false
				break
			}
		}
		if matched {
			return i
		}
	}
	return -1
}

func TestBuildBwrapArgsNetworkModesAndValidation(t *testing.T) {
	ws := resolvePathSymlinks(t.TempDir())

	t.Run("deny uses unshare-net", func(t *testing.T) {
		args, err := BuildBwrapArgs(Profile{
			Filesystem: FilesystemProfile{AllowWrite: []PathRule{{Path: ws, Kind: PathSubtree}}},
			Network:    NetworkProfile{Mode: NetworkDeny},
		})
		if err != nil {
			t.Fatal(err)
		}
		if indexOfArgSequence(args, "--unshare-net") < 0 {
			t.Fatalf("expected --unshare-net for NetworkDeny: %v", args)
		}
		if indexOfArgSequence(args, "--ro-bind", "/", "/") < 0 || indexOfArgSequence(args, "--dev", "/dev") < 0 {
			t.Fatalf("expected base rootfs and /dev mounts: %v", args)
		}
	})

	t.Run("local uses unshare-net for private lo", func(t *testing.T) {
		args, err := BuildBwrapArgs(Profile{
			Filesystem: FilesystemProfile{AllowWrite: []PathRule{{Path: ws, Kind: PathSubtree}}},
			Network:    NetworkProfile{Mode: NetworkLocal},
		})
		if err != nil {
			t.Fatal(err)
		}
		if indexOfArgSequence(args, "--unshare-net") < 0 {
			t.Fatalf("expected --unshare-net for NetworkLocal: %v", args)
		}
	})

	t.Run("allow omits unshare-net", func(t *testing.T) {
		args, err := BuildBwrapArgs(Profile{
			Filesystem: FilesystemProfile{AllowWrite: []PathRule{{Path: ws, Kind: PathSubtree}}},
			Network:    NetworkProfile{Mode: NetworkAllow},
		})
		if err != nil {
			t.Fatal(err)
		}
		if indexOfArgSequence(args, "--unshare-net") >= 0 {
			t.Fatalf("NetworkAllow must not pass --unshare-net: %v", args)
		}
	})

	t.Run("rejects invalid inputs", func(t *testing.T) {
		if _, err := BuildBwrapArgs(Profile{}); err == nil {
			t.Fatal("expected error for empty AllowWrite")
		}
		if _, err := BuildBwrapArgs(Profile{
			Filesystem: FilesystemProfile{AllowWrite: []PathRule{{Path: ws, Kind: PathSubtree}}},
			Network:    NetworkProfile{Mode: "bogus"},
		}); err == nil {
			t.Fatal("expected error for unsupported network mode")
		}
		if _, err := BuildBwrapArgs(Profile{
			Filesystem: FilesystemProfile{AllowWrite: []PathRule{{Path: "relative/path", Kind: PathSubtree}}},
		}); err == nil {
			t.Fatal("expected error for relative path")
		}
		if _, err := BuildBwrapArgs(Profile{
			Filesystem: FilesystemProfile{AllowWrite: []PathRule{{Path: "/tmp/bad\npath", Kind: PathSubtree}}},
		}); err == nil {
			t.Fatal("expected error for control character in path")
		}
	})
}

func TestBuildBwrapArgsMaskedParentViewsAndOrdering(t *testing.T) {
	root := resolvePathSymlinks(t.TempDir())
	fakeHome := filepath.Join(root, "home")
	ws := filepath.Join(fakeHome, "code", "app")
	hoxiDir := filepath.Join(fakeHome, ".hoxi")
	sshDir := filepath.Join(fakeHome, ".ssh")
	configDir := filepath.Join(fakeHome, ".config")
	nonSecretDir := filepath.Join(configDir, "git")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hoxiDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(nonSecretDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bashrc := filepath.Join(fakeHome, ".bashrc")
	if err := os.WriteFile(bashrc, []byte("# ok\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	modelsJSON := filepath.Join(hoxiDir, "models.json")
	if err := os.WriteFile(modelsJSON, []byte(`{"key":"secret"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	safeLink := filepath.Join(fakeHome, "link-rc")
	if err := os.Symlink(".bashrc", safeLink); err != nil {
		t.Fatal(err)
	}
	secretLink := filepath.Join(fakeHome, "sneaky-ssh")
	if err := os.Symlink(sshDir, secretLink); err != nil {
		t.Fatal(err)
	}

	// Missing credential directories under read-only parents:
	missingAWS := filepath.Join(fakeHome, ".aws")
	missingGcloud := filepath.Join(configDir, "gcloud")

	profile := Profile{
		Filesystem: FilesystemProfile{
			AllowWrite: []PathRule{
				{Path: ws, Kind: PathSubtree},
				{Path: hoxiDir, Kind: PathSubtree},
				{Path: "/dev", Kind: PathSubtree}, // Must not overwrite --dev /dev
			},
			DenyRead: []PathRule{
				{Path: sshDir, Kind: PathSubtree},
				{Path: missingAWS, Kind: PathSubtree},
				{Path: missingGcloud, Kind: PathSubtree},
				{Path: modelsJSON, Kind: PathLiteral},
			},
		},
		Network: NetworkProfile{Mode: NetworkDeny},
	}

	args, err := BuildBwrapArgs(profile)
	if err != nil {
		t.Fatal(err)
	}

	// Never bind-mount host /dev over --dev /dev.
	if indexOfArgSequence(args, "--bind", "/dev", "/dev") >= 0 {
		t.Fatalf("must not bind host /dev over --dev /dev: %v", args)
	}

	// Both fakeHome (for missing .aws) and configDir (for missing gcloud) get
	// masked parent views, with fakeHome BEFORE configDir and BEFORE AllowWrite.
	homeTmpfsIdx := indexOfArgSequence(args, "--tmpfs", fakeHome)
	homeRemountIdx := indexOfArgSequence(args, "--remount-ro", fakeHome)
	cfgTmpfsIdx := indexOfArgSequence(args, "--tmpfs", configDir)
	wsBindIdx := indexOfArgSequence(args, "--bind", ws, ws)
	hoxiBindIdx := indexOfArgSequence(args, "--bind", hoxiDir, hoxiDir)
	modelsMaskIdx := indexOfArgSequence(args, "--ro-bind", "/dev/null", modelsJSON)

	if homeTmpfsIdx < 0 || homeRemountIdx < homeTmpfsIdx {
		t.Fatalf("expected masked parent view for %s: %v", fakeHome, args)
	}
	if cfgTmpfsIdx < homeRemountIdx {
		t.Fatalf("expected nested masked parent %s after %s: %v", configDir, fakeHome, args)
	}
	if wsBindIdx < cfgTmpfsIdx || hoxiBindIdx < cfgTmpfsIdx {
		t.Fatalf("expected AllowWrite binds after masked parent views: %v", args)
	}

	// Non-secret sibling and safe symlink preserved; sshDir and sneaky symlink omitted.
	if indexOfArgSequence(args, "--ro-bind", bashrc, bashrc) < 0 {
		t.Fatalf("expected non-secret sibling %s preserved: %v", bashrc, args)
	}
	if indexOfArgSequence(args, "--symlink", ".bashrc", safeLink) < 0 {
		t.Fatalf("expected safe symlink %s preserved: %v", safeLink, args)
	}
	if indexOfArgSequence(args, "--ro-bind", sshDir, sshDir) >= 0 {
		t.Fatalf("secret dir %s must be omitted from masked parent: %v", sshDir, args)
	}
	if indexOfArgSequence(args, "--symlink", sshDir, secretLink) >= 0 {
		t.Fatalf("symlink to secret dir %s must be omitted: %v", secretLink, args)
	}
	// Already omitted from read-only fakeHome tmpfs -> must NOT emit --tmpfs sshDir (would EROFS).
	if indexOfArgSequence(args, "--tmpfs", sshDir) >= 0 {
		t.Fatalf("omitted secret dir %s must not receive redundant --tmpfs mount: %v", sshDir, args)
	}
	// Secret file inside writable ~/.hoxi MUST still be masked AFTER ~/.hoxi is bound RW.
	if modelsMaskIdx < hoxiBindIdx {
		t.Fatalf("expected %s masked with /dev/null after %s bind: %v", modelsJSON, hoxiDir, args)
	}
}

func TestBuildBwrapArgsWriteRestrictionsDenyNamesAndWorkspaceEnv(t *testing.T) {
	ws := resolvePathSymlinks(t.TempDir())
	srcDir := filepath.Join(ws, "src")
	docsDir := filepath.Join(ws, "docs")
	gitDir := filepath.Join(ws, ".git")
	gitHooks := filepath.Join(gitDir, "hooks")
	nestedGit := filepath.Join(ws, "vendor", "dep", ".git")
	for _, dir := range []string{srcDir, docsDir, gitHooks, nestedGit} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitConfig := filepath.Join(gitDir, "config")
	hoxiJSON := filepath.Join(ws, "hoxi.json")
	envFile := filepath.Join(ws, "src", ".env.local")
	envExample := filepath.Join(ws, "src", ".env.example")
	agentsMD := filepath.Join(srcDir, "AGENTS.md")
	for _, f := range []string{gitConfig, hoxiJSON, envFile, envExample, agentsMD} {
		if err := os.WriteFile(f, []byte("data\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	profile, err := DefaultProfile(ws, NetworkAllow, gitDir)
	if err != nil {
		t.Fatal(err)
	}
	profile, err = ApplyPathScope(profile, ws, PathScope{
		WritablePaths: []string{"src"},
		ReadOnlyPaths: []string{"AGENTS.md"},
	})
	if err != nil {
		t.Fatal(err)
	}

	args, err := BuildBwrapArgs(profile)
	if err != nil {
		t.Fatal(err)
	}

	// WriteRestriction re-pins ws read-only and re-binds src (and exempted .git) writable.
	wsROIdx := indexOfArgSequence(args, "--ro-bind", ws, ws)
	srcRWIdx := indexOfArgSequence(args, "--bind", srcDir, srcDir)
	gitRWIdx := indexOfArgSequence(args, "--bind", gitDir, gitDir)
	if wsROIdx < 0 || srcRWIdx < wsROIdx || gitRWIdx < wsROIdx {
		t.Fatalf("expected WriteRestriction to pin %s RO then re-bind %s and %s RW: %v", ws, srcDir, gitDir, args)
	}

	// .git/hooks, .git/config, and src/AGENTS.md must be pinned RO AFTER their parent RW bind.
	hooksROIdx := indexOfArgSequence(args, "--ro-bind", gitHooks, gitHooks)
	cfgROIdx := indexOfArgSequence(args, "--ro-bind", gitConfig, gitConfig)
	agentsROIdx := indexOfArgSequence(args, "--ro-bind", agentsMD, agentsMD)
	if hooksROIdx < gitRWIdx || cfgROIdx < gitRWIdx {
		t.Fatalf("expected .git/hooks and .git/config pinned RO after .git bind: %v", args)
	}
	if agentsROIdx < srcRWIdx {
		t.Fatalf("expected nested AGENTS.md pinned RO after src bind: %v", args)
	}

	// src/.env.local must be masked with /dev/null; src/.env.example stays readable.
	if indexOfArgSequence(args, "--ro-bind", "/dev/null", envFile) < srcRWIdx {
		t.Fatalf("expected %s masked with /dev/null: %v", envFile, args)
	}
	if indexOfArgSequence(args, "--ro-bind", "/dev/null", envExample) >= 0 {
		t.Fatalf(".env.example must remain readable: %v", args)
	}
}

func TestBwrapPlanJSONRoundTripAndValidation(t *testing.T) {
	ws := resolvePathSymlinks(t.TempDir())
	raw, err := RenderBwrapPlanJSON(Profile{
		Filesystem: FilesystemProfile{AllowWrite: []PathRule{{Path: ws, Kind: PathSubtree}}},
		Network:    NetworkProfile{Mode: NetworkLocal},
	})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := ParseBwrapPlanJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if plan.Version != bwrapPlanVersion || indexOfArgSequence(plan.Args, "--unshare-net") < 0 {
		t.Fatalf("unexpected decoded plan: %+v", plan)
	}
	for _, bad := range []string{
		`{}`,
		`{"version":99,"args":["--unshare-net"]}`,
		`{"version":1,"args":[]}`,
		`{"version":1,"args":["bad\u0000arg"]}`,
		`not json`,
	} {
		if _, err := ParseBwrapPlanJSON([]byte(bad)); err == nil {
			t.Errorf("expected error for invalid bwrap plan %q", bad)
		}
	}
}

func TestBuildBwrapArgsPreservesProtectedSystemParents(t *testing.T) {
	ws := resolvePathSymlinks(t.TempDir())
	args, err := BuildBwrapArgs(Profile{
		Filesystem: FilesystemProfile{
			AllowWrite: []PathRule{{Path: ws, Kind: PathSubtree}},
			DenyRead: []PathRule{
				{Path: "/var/run/nonexistent-docker-test.sock", Kind: PathLiteral},
				{Path: "/etc/nonexistent-hoxi-secret", Kind: PathLiteral},
			},
		},
		Network: NetworkProfile{Mode: NetworkDeny},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, sysDir := range []string{"/", "/etc", "/var", "/var/run", "/tmp"} {
		if indexOfArgSequence(args, "--tmpfs", sysDir) >= 0 {
			t.Fatalf("must never mount --tmpfs over system parent %s: %s", sysDir, strings.Join(args, " "))
		}
	}
}

func TestBuildBwrapArgsPinsWritableAncestorsOfProtectedMounts(t *testing.T) {
	ws := resolvePathSymlinks(t.TempDir())
	nestedDir := filepath.Join(ws, "nested")
	repoDir := filepath.Join(nestedDir, "repo")
	nestedGit := filepath.Join(repoDir, ".git")
	srcDir := filepath.Join(ws, "src", "deep")
	if err := os.MkdirAll(nestedGit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(srcDir, 0o755); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(srcDir, ".env")
	if err := os.WriteFile(envFile, []byte("SECRET=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	profile, err := DefaultProfile(ws, NetworkDeny)
	if err != nil {
		t.Fatal(err)
	}
	args, err := BuildBwrapArgs(profile)
	if err != nil {
		t.Fatal(err)
	}

	wsBind := indexOfArgSequence(args, "--bind", ws, ws)
	nestedPin := indexOfArgSequence(args, "--bind", nestedDir, nestedDir)
	repoPin := indexOfArgSequence(args, "--bind", repoDir, repoDir)
	gitRO := indexOfArgSequence(args, "--ro-bind", nestedGit, nestedGit)
	srcParentPin := indexOfArgSequence(args, "--bind", filepath.Join(ws, "src"), filepath.Join(ws, "src"))
	deepPin := indexOfArgSequence(args, "--bind", srcDir, srcDir)
	envMask := indexOfArgSequence(args, "--ro-bind", "/dev/null", envFile)

	if wsBind < 0 || nestedPin <= wsBind || repoPin <= nestedPin || gitRO <= repoPin {
		t.Fatalf("expected nested ancestor pins before .git ro-bind: ws=%d nested=%d repo=%d git=%d args=%v",
			wsBind, nestedPin, repoPin, gitRO, args)
	}
	if srcParentPin <= wsBind || deepPin <= srcParentPin || envMask <= deepPin {
		t.Fatalf("expected src/deep ancestor pins before .env mask: ws=%d src=%d deep=%d env=%d args=%v",
			wsBind, srcParentPin, deepPin, envMask, args)
	}
}

func TestSecretReadRulesCoverXDGAndOnePasswordCredentials(t *testing.T) {
	home := resolvePathSymlinks(t.TempDir())
	xdg := resolvePathSymlinks(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", xdg)
	rules := secretReadRules(t.TempDir())
	got := make(map[string]bool, len(rules))
	for _, r := range rules {
		got[r.Path] = true
	}
	for _, want := range []string{
		filepath.Join(home, ".config", "git", "credentials"),
		filepath.Join(home, ".config", "op"),
		filepath.Join(xdg, "git", "credentials"),
		filepath.Join(xdg, "op"),
		filepath.Join(xdg, "gh"),
		filepath.Join(xdg, "gcloud"),
	} {
		if !got[want] {
			t.Errorf("secretReadRules missing %s", want)
		}
	}
}

func TestBuildBwrapArgsMultiRootAllowWriteScansAllRoots(t *testing.T) {
	root := resolvePathSymlinks(t.TempDir())
	ws1 := filepath.Join(root, "ws1")
	ws2 := filepath.Join(root, "ws2")
	ws1Src := filepath.Join(ws1, "src")
	ws2NestedGit := filepath.Join(ws2, "sub", ".git")
	mainGit := filepath.Join(root, "main-repo", ".git")
	mainGitHooks := filepath.Join(mainGit, "hooks")
	for _, dir := range []string{ws1Src, ws2NestedGit, mainGitHooks} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ws2Env := filepath.Join(ws2, ".env")
	ws2EnvProd := filepath.Join(ws2, "sub", ".env.production")
	ws2HoxiJSON := filepath.Join(ws2, "hoxi.json")
	ws2Agents := filepath.Join(ws2, "sub", "AGENTS.md")
	mainGitCfg := filepath.Join(mainGit, "config")
	for _, f := range []string{ws2Env, ws2EnvProd, ws2HoxiJSON, ws2Agents, mainGitCfg} {
		if err := os.WriteFile(f, []byte("SECRET=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	buildAndVerify := func(t *testing.T, withRestrictions bool) {
		t.Helper()
		profile := Profile{
			Filesystem: FilesystemProfile{
				AllowWrite: []PathRule{
					{Path: ws1, Kind: PathSubtree},
					{Path: ws2, Kind: PathSubtree},
					{Path: mainGit, Kind: PathSubtree},
				},
				DenyRead: anywhereSecretFileRules(),
				DenyWrite: []PathRule{
					{Path: filepath.Join(mainGit, "hooks"), Kind: PathSubtree},
					{Path: mainGitCfg, Kind: PathLiteral},
					{Path: `(^|/)[Aa][Gg][Ee][Nn][Tt][Ss]\.[Mm][Dd](/|$)`, Kind: PathRegex},
				},
				DenyNames:          []string{".git", "hoxi.json"},
				NameDenyExemptions: []PathRule{{Path: mainGit, Kind: PathSubtree}},
			},
			Network: NetworkProfile{Mode: NetworkDeny},
		}
		if withRestrictions {
			profile.Filesystem.WriteRestrictions = []WriteScopeRestriction{{
				Root:       PathRule{Path: ws1, Kind: PathSubtree},
				AllowWrite: []PathRule{{Path: ws1Src, Kind: PathSubtree}},
			}}
		}
		args, err := BuildBwrapArgs(profile)
		if err != nil {
			t.Fatal(err)
		}
		ws2Bind := indexOfArgSequence(args, "--bind", ws2, ws2)
		if ws2Bind < 0 {
			t.Fatalf("expected %s bound RW: %v", ws2, args)
		}
		for _, secret := range []string{ws2Env, ws2EnvProd} {
			if idx := indexOfArgSequence(args, "--ro-bind", "/dev/null", secret); idx <= ws2Bind {
				t.Fatalf("expected second-root secret %s masked with /dev/null after ws2 bind (ws2=%d, mask=%d): %v", secret, ws2Bind, idx, args)
			}
		}
		for _, roTarget := range []string{ws2NestedGit, ws2HoxiJSON, ws2Agents} {
			if idx := indexOfArgSequence(args, "--ro-bind", roTarget, roTarget); idx <= ws2Bind {
				t.Fatalf("expected second-root protected target %s pinned RO after ws2 bind (ws2=%d, ro=%d): %v", roTarget, ws2Bind, idx, args)
			}
		}
		// Exempted mainRepo/.git stays writable while its hooks & config are pinned RO.
		if indexOfArgSequence(args, "--ro-bind", mainGit, mainGit) >= 0 {
			t.Fatalf("exempted git dir %s must not be pinned RO as a whole: %v", mainGit, args)
		}
		if indexOfArgSequence(args, "--ro-bind", mainGitCfg, mainGitCfg) < 0 || indexOfArgSequence(args, "--ro-bind", mainGitHooks, mainGitHooks) < 0 {
			t.Fatalf("expected exempted git config and hooks pinned RO: %v", args)
		}
	}

	t.Run("without write restrictions", func(t *testing.T) { buildAndVerify(t, false) })
	t.Run("with write restrictions on first root", func(t *testing.T) { buildAndVerify(t, true) })
}

func TestOnDemandProfilePrecreatesBuildCacheDirsForFreshHome(t *testing.T) {
	fakeHome := resolvePathSymlinks(t.TempDir())
	ws := filepath.Join(fakeHome, "code", "app")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", fakeHome)
	t.Setenv("GOCACHE", filepath.Join(fakeHome, ".ssh", "go-cache-evil"))
	t.Setenv("GOMODCACHE", "")
	t.Setenv("npm_config_cache", "")

	profile, err := OnDemandProfile(ws, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, wantDir := range []string{
		filepath.Join(fakeHome, ".cache"),
		filepath.Join(fakeHome, ".npm"),
		filepath.Join(fakeHome, "go", "pkg"),
	} {
		st, statErr := os.Stat(wantDir)
		if statErr != nil || !st.IsDir() {
			t.Fatalf("expected fresh-home build cache dir %s pre-created: err=%v", wantDir, statErr)
		}
	}
	// Unsafe env cache inside ~/.ssh must never be pre-created.
	if _, statErr := os.Lstat(filepath.Join(fakeHome, ".ssh")); statErr == nil {
		t.Fatalf("unsafe GOCACHE inside ~/.ssh must not be pre-created")
	}

	// Simulate Linux where $HOME (/home/<user> or /root) is not under macOS
	// /private/var/folders temp roots, so fakeHome is read-only and receives a
	// masked parent view for missing ~/.aws / ~/.azure.
	filteredAllow := make([]PathRule, 0, len(profile.Filesystem.AllowWrite))
	for _, r := range profile.Filesystem.AllowWrite {
		if r.Kind != PathRegex && isPathWithinDir(resolvePathSymlinks(filepath.Clean(r.Path)), fakeHome) {
			continue
		}
		filteredAllow = append(filteredAllow, r)
	}
	profile.Filesystem.AllowWrite = filteredAllow

	args, err := BuildBwrapArgs(profile)
	if err != nil {
		t.Fatal(err)
	}
	homeRemount := indexOfArgSequence(args, "--remount-ro", fakeHome)
	if homeRemount < 0 {
		t.Fatalf("expected fresh home %s to receive masked parent view: %v", fakeHome, args)
	}
	for _, cacheDir := range []string{
		filepath.Join(fakeHome, ".cache"),
		filepath.Join(fakeHome, ".npm"),
		filepath.Join(fakeHome, "go", "pkg"),
	} {
		if idx := indexOfArgSequence(args, "--bind", cacheDir, cacheDir); idx <= homeRemount {
			t.Fatalf("expected build cache %s bound RW after masked home remount (home=%d, bind=%d): %v", cacheDir, homeRemount, idx, args)
		}
	}
}

func TestBuildBwrapArgsSymlinkedSecretAndProtectedTargets(t *testing.T) {
	root := resolvePathSymlinks(t.TempDir())
	fakeHome := filepath.Join(root, "home")
	sshDir := filepath.Join(fakeHome, ".ssh")
	maskedDir := filepath.Join(root, "secret-vault")
	outsideDir := filepath.Join(root, "outside")
	ws := filepath.Join(fakeHome, "code", "app")
	wsVault := filepath.Join(ws, "vault")
	wsSub := filepath.Join(ws, "sub")
	for _, dir := range []string{sshDir, maskedDir, outsideDir, wsVault, wsSub} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	sshSecret := filepath.Join(sshDir, "secret.env")
	sshAgents := filepath.Join(sshDir, "AGENTS.md")
	maskedSecret := filepath.Join(maskedDir, "db.env")
	outsideSecret := filepath.Join(outsideDir, "prod.env")
	wsRealSecret := filepath.Join(wsVault, "real.env")
	for _, f := range []string{sshSecret, sshAgents, maskedSecret, outsideSecret, wsRealSecret} {
		if err := os.WriteFile(f, []byte("TOKEN=topsecret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Workspace symlinks covering every bwrap symlink failure mode:
	envToOmitted := filepath.Join(ws, ".env")
	envToMaskedDir := filepath.Join(ws, ".env.local")
	envToOutsideFile := filepath.Join(ws, ".env.production")
	envToWsFile := filepath.Join(wsSub, ".env")
	envDangling := filepath.Join(ws, ".env.development")
	envToDevNull := filepath.Join(ws, ".env.null")
	envToWsDir := filepath.Join(ws, ".env.dir")
	agentsToOmitted := filepath.Join(ws, "AGENTS.md")

	for link, target := range map[string]string{
		envToOmitted:     sshSecret,
		envToMaskedDir:   maskedSecret,
		envToOutsideFile: outsideSecret,
		envToWsFile:      wsRealSecret,
		envDangling:      filepath.Join(root, "does-not-exist.env"),
		envToDevNull:     "/dev/null",
		envToWsDir:       ws,
		agentsToOmitted:  sshAgents,
	} {
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
	}

	profile := Profile{
		Filesystem: FilesystemProfile{
			AllowWrite: []PathRule{{Path: ws, Kind: PathSubtree}},
			DenyRead: append(
				[]PathRule{
					{Path: sshDir, Kind: PathSubtree},
					{Path: filepath.Join(fakeHome, ".aws"), Kind: PathSubtree}, // missing -> masks fakeHome & omits sshDir
					{Path: maskedDir, Kind: PathSubtree},                       // existing dir -> --tmpfs maskedDir
				},
				anywhereSecretFileRules()...,
			),
			DenyWrite: []PathRule{
				{Path: `(^|/)[Aa][Gg][Ee][Nn][Tt][Ss]\.[Mm][Dd](/|$)`, Kind: PathRegex},
			},
		},
		Network: NetworkProfile{Mode: NetworkDeny},
	}

	args, err := BuildBwrapArgs(profile)
	if err != nil {
		t.Fatal(err)
	}

	// Never emit --ro-bind /dev/null on raw symlink paths or targets already hidden
	// inside omitted masked parents / masked tmpfs dirs / /dev/null / dangling targets.
	for _, forbidden := range []string{
		envToOmitted,
		sshSecret,
		envToMaskedDir,
		maskedSecret,
		envToOutsideFile,
		envToWsFile,
		envDangling,
		envToDevNull,
		"/dev/null",
	} {
		if indexOfArgSequence(args, "--ro-bind", "/dev/null", forbidden) >= 0 {
			t.Fatalf("must not emit --ro-bind /dev/null %s (would crash bwrap or duplicate mask): %v", forbidden, args)
		}
	}
	// Symlink to workspace root must not wipe out workspace with --tmpfs.
	if indexOfArgSequence(args, "--tmpfs", ws) >= 0 {
		t.Fatalf("symlink .env -> workspace root must not mount --tmpfs over %s: %v", ws, args)
	}
	// Symlinked AGENTS.md pointing into omitted ~/.ssh must not emit --ro-bind.
	if indexOfArgSequence(args, "--ro-bind", agentsToOmitted, agentsToOmitted) >= 0 ||
		indexOfArgSequence(args, "--ro-bind", sshAgents, sshAgents) >= 0 {
		t.Fatalf("symlinked DenyWrite pointing into omitted parent must not emit --ro-bind: %v", args)
	}
	// Existing maskedDir receives --tmpfs + --remount-ro.
	if indexOfArgSequence(args, "--tmpfs", maskedDir, "--remount-ro", maskedDir) < 0 {
		t.Fatalf("expected %s masked with --tmpfs --remount-ro: %v", maskedDir, args)
	}
	// Reachable outside file symlink target MUST still be masked at its canonical target.
	if indexOfArgSequence(args, "--ro-bind", "/dev/null", outsideSecret) < 0 {
		t.Fatalf("expected reachable outside symlink target %s masked with /dev/null: %v", outsideSecret, args)
	}
	// Reachable workspace symlink target MUST be masked AND its writable parent pinned.
	wsVaultPin := indexOfArgSequence(args, "--bind", wsVault, wsVault)
	wsRealMask := indexOfArgSequence(args, "--ro-bind", "/dev/null", wsRealSecret)
	if wsVaultPin < 0 || wsRealMask <= wsVaultPin {
		t.Fatalf("expected workspace symlink target %s masked after pinning %s (pin=%d, mask=%d): %v", wsRealSecret, wsVault, wsVaultPin, wsRealMask, args)
	}
}
