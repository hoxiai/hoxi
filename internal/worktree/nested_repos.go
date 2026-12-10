package worktree

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// NestedGitRepoPaths returns sorted slash-separated relative paths of nested
// Git repositories (standalone nested repos and .gitmodules submodules) inside
// dir. Parent `git worktree add` does not clone or isolate nested repositories.
func NestedGitRepoPaths(dir string) []string {
	clean := filepath.Clean(strings.TrimSpace(dir))
	if clean == "" || clean == "." {
		return nil
	}
	info, err := os.Stat(clean)
	if err != nil || !info.IsDir() {
		return nil
	}
	seen := make(map[string]struct{})
	var scanned []gitRepoTarget
	visited := 0
	scanNestedGitReposWithLimit(clean, clean, 1, 400, 64, &visited, &scanned)
	for _, r := range scanned {
		if p := strings.Trim(strings.TrimSpace(r.RelPrefix), "/"); p != "" {
			seen[p] = struct{}{}
		}
	}
	for _, sub := range parseGitmodulesPaths(filepath.Join(clean, ".gitmodules")) {
		seen[sub] = struct{}{}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

func parseGitmodulesPaths(gitmodulesFile string) []string {
	f, err := os.Open(gitmodulesFile)
	if err != nil {
		return nil
	}
	defer f.Close()
	var out []string
	scanner := bufio.NewScanner(io.LimitReader(f, 256<<10))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") || strings.HasPrefix(line, "[") {
			continue
		}
		eq := strings.IndexByte(line, '=')
		if eq <= 0 {
			continue
		}
		if !strings.EqualFold(strings.TrimSpace(line[:eq]), "path") {
			continue
		}
		rawVal := strings.Trim(strings.TrimSpace(line[eq+1:]), `"'`)
		if rawVal == "" {
			continue
		}
		cleanRel := filepath.ToSlash(filepath.Clean(rawVal))
		if cleanRel == "." || cleanRel == ".." || strings.HasPrefix(cleanRel, "../") || strings.HasPrefix(cleanRel, "/") {
			continue
		}
		out = append(out, cleanRel)
	}
	return out
}
