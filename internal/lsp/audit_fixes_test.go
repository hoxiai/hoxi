package lsp

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestIsSensitivePathBlocksSymlinksAndAllowsWorktreeSource(t *testing.T) {
	proj := t.TempDir()
	wt := filepath.Join(proj, ".hoxi", "worktrees", "ses_lsp_1")
	if err := os.MkdirAll(filepath.Join(wt, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	envFile := filepath.Join(wt, ".env")
	gitCfg := filepath.Join(wt, ".git", "config")
	mainGo := filepath.Join(wt, "main.go")
	for _, p := range []string{envFile, gitCfg, mainGo} {
		if err := os.WriteFile(p, []byte("x=1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	leakEnv := filepath.Join(wt, "leak_env.go")
	leakGit := filepath.Join(wt, "leak_git.go")
	if err := os.Symlink(envFile, leakEnv); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(gitCfg, leakGit); err != nil {
		t.Fatal(err)
	}

	if isSensitivePath(mainGo) {
		t.Fatalf("expected ordinary worktree file %s to be allowed", mainGo)
	}
	if !isSensitivePath(leakEnv) {
		t.Fatalf("expected symlink %s -> .env to be blocked as sensitive", leakEnv)
	}
	if !isSensitivePath(leakGit) {
		t.Fatalf("expected symlink %s -> .git/config to be blocked as sensitive", leakGit)
	}
}

func TestParseLocationsSkipsOutsideWorktreePreviewAndTruncatesUTF8Safely(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	outFile := filepath.Join(outside, "secret_note.go")
	if err := os.WriteFile(outFile, []byte("package s // DO_NOT_PREVIEW_OUTSIDE\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal([]map[string]any{{
		"uri":   PathToURI(outFile),
		"range": map[string]any{"start": map[string]int{"line": 0, "character": 0}, "end": map[string]int{"line": 0, "character": 5}},
	}})
	locs := parseLocations(raw, ws, "gopls")
	if len(locs) != 1 {
		t.Fatalf("expected 1 location, got %d", len(locs))
	}
	if locs[0].Preview != "" {
		t.Fatalf("expected empty preview for file outside worktree, got %q", locs[0].Preview)
	}

	cjk := strings.Repeat("中文诊断信息", 50)
	trimmed := truncateUTF8Ellipsis(cjk, 160)
	if !utf8.ValidString(trimmed) {
		t.Fatalf("truncateUTF8Ellipsis produced invalid UTF-8: %q", trimmed)
	}
}

func TestResolveServerInitOptionsMatchesWindowsTSLSWrapper(t *testing.T) {
	ws := t.TempDir()
	tsServer := filepath.Join(ws, "node_modules", "typescript", "lib", "tsserver.js")
	if err := os.MkdirAll(filepath.Dir(tsServer), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(tsServer, []byte("// tsserver"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := resolveServerInitOptions(serverSpec{ID: "typescript"}, `C:\npm\typescript-language-server.cmd`, ws, ws)
	tsMap, _ := opts["tsserver"].(map[string]any)
	if tsMap == nil || tsMap["path"] != tsServer {
		t.Fatalf("expected tsserver.path=%q for .cmd wrapper, got %+v", tsServer, opts)
	}
}
