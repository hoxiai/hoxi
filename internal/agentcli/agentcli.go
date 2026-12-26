// Package agentcli discovers locally installed agent CLIs (Qoder, CodeBuddy)
// and the models they expose, plus the shared reasoning-effort vocabulary.
//
// It is a foundation package: it shells out to the CLIs with a bounded
// context but never imports a business domain package, so both the runner
// (which drives the CLIs) and handoff (which reports their status) can use it.
package agentcli

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/subproc"
)

// Runtime identifiers shared with the runner's RuntimeType values.
const (
	RuntimeOpenCode    = "opencode"
	RuntimeCodex       = "codex"
	RuntimeAntigravity = "antigravity"
	RuntimeClaudeCode  = "claude-code"
	RuntimeGeminiCLI   = "gemini-cli"
	RuntimeCodeBuddy   = "codebuddy"
	RuntimeQoder       = "qoder"
)

// ModelItem is one model a local agent CLI can run.
type ModelItem struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	ProviderID    string   `json:"providerID"`
	Runtime       string   `json:"runtime"`
	Reasoning     bool     `json:"reasoning,omitempty"`
	Efforts       []string `json:"efforts,omitempty"`
	DefaultEffort string   `json:"defaultEffort,omitempty"`
	Image         bool     `json:"image,omitempty"`
	Free          bool     `json:"free,omitempty"`
	Multiplier    string   `json:"multiplier,omitempty"`
	ContextLimit  int      `json:"contextLimit,omitempty"`
	OutputLimit   int      `json:"outputLimit,omitempty"`
	InputCost     float64  `json:"inputCost,omitempty"`
	OutputCost    float64  `json:"outputCost,omitempty"`
}

// CommonUserBinDirs lists user-level bin directories that GUI apps miss from PATH.
func CommonUserBinDirs() []string {
	var dirs []string
	if binDir := hoxipaths.BinDir(); binDir != "" {
		dirs = append(dirs, binDir)
	}
	if home, _ := os.UserHomeDir(); home != "" {
		dirs = append(dirs,
			filepath.Join(home, ".hoxi", "bin"),
			filepath.Join(home, ".gemini", "antigravity-cli", "bin"),
			filepath.Join(home, ".gemini", "bin"),
			filepath.Join(home, ".opencode", "bin"),
			filepath.Join(home, ".bun", "bin"),
			filepath.Join(home, ".local", "bin"),
			filepath.Join(home, ".cargo", "bin"),
			filepath.Join(home, "go", "bin"),
			filepath.Join(home, "sdk", "node", "bin"),
			filepath.Join(home, ".volta", "bin"),
			filepath.Join(home, ".fnm", "current", "bin"),
			filepath.Join(home, ".npm-global", "bin"),
		)
		if nvmBins, err := filepath.Glob(filepath.Join(home, ".nvm", "versions", "node", "*", "bin")); err == nil && len(nvmBins) > 0 {
			sort.Strings(nvmBins)
			for i := len(nvmBins) - 1; i >= 0; i-- {
				dirs = append(dirs, nvmBins[i])
			}
		}
	}
	if runtime.GOOS == "windows" {
		if home, _ := os.UserHomeDir(); home != "" {
			dirs = append(dirs, filepath.Join(home, "scoop", "shims"))
		}
		if appData := strings.TrimSpace(os.Getenv("APPDATA")); appData != "" {
			dirs = append(dirs, filepath.Join(appData, "npm"))
		}
		if localApp := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localApp != "" {
			dirs = append(dirs,
				filepath.Join(localApp, "Microsoft", "WinGet", "Links"),
				filepath.Join(localApp, "Programs", "Antigravity", "resources", "app", "bin"),
				filepath.Join(localApp, "Programs", "Gemini", "resources", "app", "bin"),
				filepath.Join(localApp, "Programs", "claude-code"),
			)
		}
		if programFiles := strings.TrimSpace(os.Getenv("ProgramFiles")); programFiles != "" {
			dirs = append(dirs, filepath.Join(programFiles, "Go", "bin"))
		} else {
			dirs = append(dirs, `C:\Program Files\Go\bin`)
		}
	} else {
		dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/go/bin", "/usr/local/bin")
	}
	return dirs
}

// WithUserBinPath prepends CommonUserBinDirs to PATH. Agent CLIs spawned by
// the GUI app inherit a minimal PATH, so a `#!/usr/bin/env node` launcher
// fails with "env: node: No such file or directory" even though node is
// installed under fnm, nvm, volta or a package-manager bin directory.
func WithUserBinPath(env []string) []string {
	pathIndex, current, keyPrefix := -1, "", "PATH="
	for i, kv := range env {
		if len(kv) >= 5 && strings.EqualFold(kv[:5], "PATH=") {
			pathIndex, current, keyPrefix = i, kv[5:], kv[:5]
			break
		}
	}
	seen := make(map[string]bool)
	var parts []string
	for _, dir := range filepath.SplitList(current) {
		if dir = strings.TrimSpace(dir); dir != "" {
			seen[filepath.Clean(dir)] = true
			parts = append(parts, dir)
		}
	}
	var prepend []string
	for _, dir := range CommonUserBinDirs() {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		key := filepath.Clean(dir)
		if seen[key] {
			continue
		}
		seen[key] = true
		prepend = append(prepend, dir)
	}
	if len(prepend) == 0 {
		return env
	}
	next := strings.Join(append(prepend, parts...), string(os.PathListSeparator))
	out := append([]string(nil), env...)
	if pathIndex >= 0 {
		out[pathIndex] = keyPrefix + next
		return out
	}
	return append(out, "PATH="+next)
}

// FirstExecutableFile returns the first candidate that is an existing file.
func FirstExecutableFile(candidates ...string) string {
	for _, c := range candidates {
		c = strings.TrimSpace(c)
		if c == "" {
			continue
		}
		if runtime.GOOS == "windows" && filepath.Ext(c) == "" {
			for _, ext := range []string{".exe", ".cmd", ".bat", ""} {
				if st, err := os.Stat(c + ext); err == nil && !st.IsDir() {
					return c + ext
				}
			}
			continue
		}
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	return ""
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// GeminiHomeDir returns $GEMINI_HOME or ~/.gemini.
func GeminiHomeDir() string {
	if env := strings.TrimSpace(os.Getenv("GEMINI_HOME")); env != "" {
		return filepath.Clean(env)
	}
	home, _ := os.UserHomeDir()
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".gemini")
}

// ResolveAgyBinary locates the Antigravity CLI (`agy`) binary.
func ResolveAgyBinary() string {
	if env := strings.TrimSpace(os.Getenv("AGY_BIN")); env != "" {
		return FirstExecutableFile(env)
	}
	if antHome := strings.TrimSpace(os.Getenv("ANTIGRAVITY_HOME")); antHome != "" {
		if p := FirstExecutableFile(filepath.Join(filepath.Clean(antHome), "bin", "agy")); p != "" {
			return p
		}
	}
	if gRoot := GeminiHomeDir(); gRoot != "" {
		if p := FirstExecutableFile(
			filepath.Join(gRoot, "antigravity-cli", "bin", "agy"),
			filepath.Join(gRoot, "bin", "agy"),
		); p != "" {
			return p
		}
		if os.Getenv("GEMINI_HOME") != "" || os.Getenv("ANTIGRAVITY_HOME") != "" {
			return ""
		}
	}
	if p, err := exec.LookPath("agy"); err == nil {
		return p
	}
	var candidates []string
	if home, _ := os.UserHomeDir(); home != "" {
		candidates = append(candidates,
			filepath.Join(home, ".gemini", "antigravity-cli", "bin", "agy"),
			filepath.Join(home, ".local", "bin", "agy"),
			filepath.Join(home, ".gemini", "bin", "agy"),
		)
		if runtime.GOOS == "darwin" {
			candidates = append(candidates,
				filepath.Join(home, "Applications", "Antigravity.app", "Contents", "Helpers", "agy"),
				filepath.Join(home, "Applications", "Antigravity.app", "Contents", "Resources", "app", "bin", "agy"),
				filepath.Join(home, "Applications", "Antigravity.app", "Contents", "Resources", "bin", "agy"),
				filepath.Join(home, "Applications", "Gemini.app", "Contents", "Helpers", "agy"),
			)
		}
	}
	for _, dir := range CommonUserBinDirs() {
		candidates = append(candidates, filepath.Join(dir, "agy"))
	}
	if runtime.GOOS == "darwin" {
		candidates = append(candidates,
			"/Applications/Antigravity.app/Contents/Helpers/agy",
			"/Applications/Antigravity.app/Contents/Resources/app/bin/agy",
			"/Applications/Antigravity.app/Contents/Resources/bin/agy",
			"/Applications/Gemini.app/Contents/Helpers/agy",
		)
	}
	return FirstExecutableFile(candidates...)
}

// ResolveClaudeBinary locates the Claude Code CLI (`claude`) binary.
func ResolveClaudeBinary() string {
	if p, err := exec.LookPath("claude"); err == nil {
		return p
	}
	var candidates []string
	for _, dir := range CommonUserBinDirs() {
		candidates = append(candidates, filepath.Join(dir, "claude"))
	}
	return FirstExecutableFile(candidates...)
}

var (
	agyModelsMu          sync.Mutex
	agyCachedBin         string
	agyCachedTime        time.Time
	agyCachedSlugs       []string
	agyCachedDisplayMap  map[string]string
	agyCachedReverseSlug map[string]string
)

// ParseAgyModelsOutput parses `agy models` stdout into slugs and display-name maps.
func ParseAgyModelsOutput(raw string) (slugs []string, displayBySlug map[string]string, slugByDisplayLower map[string]string) {
	displayBySlug = make(map[string]string)
	slugByDisplayLower = make(map[string]string)
	seen := make(map[string]bool)
	for _, rawLine := range strings.Split(raw, "\n") {
		segments := strings.Split(rawLine, "\r")
		line := strings.TrimSpace(segments[len(segments)-1])
		if line == "" || strings.Contains(line, "Fetching available models") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		slug := strings.TrimSpace(fields[0])
		if slug == "" || strings.ContainsAny(slug, " ()") || !strings.Contains(slug, "-") {
			continue
		}
		display := strings.TrimSpace(strings.TrimPrefix(line, slug))
		if !seen[slug] {
			seen[slug] = true
			slugs = append(slugs, slug)
		}
		if display != "" {
			displayBySlug[slug] = display
			slugByDisplayLower[strings.ToLower(display)] = slug
		}
	}
	return slugs, displayBySlug, slugByDisplayLower
}

// StripInheritedAgySessionEnv removes parent Antigravity session binding
// variables (such as ANTIGRAVITY_LS_ADDRESS, ANTIGRAVITY_CSRF_TOKEN,
// ANTIGRAVITY_CONVERSATION_ID, and ANTIGRAVITY_AGENT) inherited when Hoxi is
// launched from an Antigravity terminal or agent process. Explicit install
// path overrides (ANTIGRAVITY_HOME) are preserved.
func StripInheritedAgySessionEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, kv := range env {
		name, _, ok := strings.Cut(kv, "=")
		if ok {
			upper := strings.ToUpper(strings.TrimSpace(name))
			if strings.HasPrefix(upper, "ANTIGRAVITY_") && upper != "ANTIGRAVITY_HOME" {
				continue
			}
		}
		out = append(out, kv)
	}
	return out
}

// DiscoverAgyCLIModels executes `agy models` with a 10-minute cache.
func DiscoverAgyCLIModels(forceRefresh bool) (slugs []string, displayBySlug map[string]string, slugByDisplayLower map[string]string) {
	agyBin := ResolveAgyBinary()
	if agyBin == "" {
		return nil, nil, nil
	}
	agyModelsMu.Lock()
	defer agyModelsMu.Unlock()
	if !forceRefresh && agyCachedBin == agyBin && len(agyCachedSlugs) > 0 && time.Since(agyCachedTime) < 10*time.Minute {
		return agyCachedSlugs, agyCachedDisplayMap, agyCachedReverseSlug
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	cmd := subproc.CommandContext(ctx, agyBin, "models")
	env, err := WithAgyProxy(WithUserBinPath(StripInheritedAgySessionEnv(os.Environ())))
	if err != nil {
		return agyCachedSlugs, agyCachedDisplayMap, agyCachedReverseSlug
	}
	cmd.Env = env
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil && len(bytes.TrimSpace(out)) == 0 {
		return agyCachedSlugs, agyCachedDisplayMap, agyCachedReverseSlug
	}
	s, dMap, rMap := ParseAgyModelsOutput(string(out))
	if len(s) > 0 {
		agyCachedBin = agyBin
		agyCachedTime = time.Now()
		agyCachedSlugs = s
		agyCachedDisplayMap = dMap
		agyCachedReverseSlug = rMap
	}
	return agyCachedSlugs, agyCachedDisplayMap, agyCachedReverseSlug
}

// CachedAgyCLISlugs returns a copy of the most recently discovered Antigravity model slugs without spawning a process.
func CachedAgyCLISlugs() []string {
	agyModelsMu.Lock()
	defer agyModelsMu.Unlock()
	return append([]string(nil), agyCachedSlugs...)
}

// CachedAgyReverseSlug returns a copy of the cached display-name -> slug map without spawning a process.
func CachedAgyReverseSlug() map[string]string {
	agyModelsMu.Lock()
	defer agyModelsMu.Unlock()
	if len(agyCachedReverseSlug) == 0 {
		return nil
	}
	out := make(map[string]string, len(agyCachedReverseSlug))
	for k, v := range agyCachedReverseSlug {
		out[k] = v
	}
	return out
}

type agyNoServerCacheEntry struct {
	resolved    string
	modTime     int64
	size        int64
	linkModTime int64
	supported   bool
}

var (
	agyNoServerMu    sync.Mutex
	agyNoServerCache = map[string]agyNoServerCacheEntry{}
)

// AgySupportsNoServerFlag probes whether the given `agy` executable advertises
// `--no-server` (introduced with the shared local CLI server in agy 1.6.0).
// Passing `--no-server` prevents headless Hoxi turns from attaching to a shared
// `agy server` process that lacks Hoxi's per-turn hook environment variables.
// Results are cached by invoked path, resolved target, modification time, and size.
func AgySupportsNoServerFlag(binPath string) bool {
	binPath = strings.TrimSpace(binPath)
	if binPath == "" {
		return false
	}
	cacheKey := filepath.Clean(binPath)
	if abs, err := filepath.Abs(cacheKey); err == nil && strings.TrimSpace(abs) != "" {
		cacheKey = abs
	}
	resolved := cacheKey
	if eval, err := filepath.EvalSymlinks(cacheKey); err == nil && strings.TrimSpace(eval) != "" {
		resolved = eval
	}
	st, err := os.Stat(resolved)
	if err != nil || st.IsDir() {
		return false
	}
	modTime := st.ModTime().UnixNano()
	size := st.Size()
	linkModTime := modTime
	if lst, lerr := os.Lstat(cacheKey); lerr == nil {
		linkModTime = lst.ModTime().UnixNano()
	}

	agyNoServerMu.Lock()
	if cached, ok := agyNoServerCache[cacheKey]; ok &&
		cached.resolved == resolved &&
		cached.modTime == modTime &&
		cached.size == size &&
		cached.linkModTime == linkModTime {
		agyNoServerMu.Unlock()
		return cached.supported
	}
	agyNoServerMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := subproc.CommandContext(ctx, binPath, "--help")
	cmd.Env = WithUserBinPath(minimalAgyProbeEnv(os.Environ()))
	cmd.WaitDelay = 500 * time.Millisecond
	out, probeErr := cmd.CombinedOutput()
	supported := agyHelpSupportsNoServer(string(out))
	// A timeout, launch error or empty response tells us nothing about older
	// binaries. Some CLIs print valid help on a non-zero exit, so still honor
	// an advertised flag for this invocation without caching a failed probe.
	if probeErr != nil || ctx.Err() != nil || len(bytes.TrimSpace(out)) == 0 {
		return supported
	}

	agyNoServerMu.Lock()
	if len(agyNoServerCache) >= 32 {
		agyNoServerCache = map[string]agyNoServerCacheEntry{}
	}
	agyNoServerCache[cacheKey] = agyNoServerCacheEntry{
		resolved:    resolved,
		modTime:     modTime,
		size:        size,
		linkModTime: linkModTime,
		supported:   supported,
	}
	agyNoServerMu.Unlock()
	return supported
}

func minimalAgyProbeEnv(env []string) []string {
	out := make([]string, 0, 12)
	for _, kv := range env {
		name, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(name)) {
		case "PATH", "HOME", "USER", "LOGNAME", "TMPDIR", "TEMP", "TMP",
			"LANG", "LC_ALL", "LC_CTYPE",
			"SYSTEMROOT", "COMSPEC", "WINDIR", "PATHEXT",
			"APPDATA", "LOCALAPPDATA", "USERPROFILE", "HOMEDRIVE", "HOMEPATH",
			"GEMINI_HOME", "ANTIGRAVITY_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME":
			out = append(out, kv)
		}
	}
	return out
}

func agyHelpSupportsNoServer(raw string) bool {
	for _, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "--no-server") {
			continue
		}
		rest := trimmed[len("--no-server"):]
		if rest == "" || rest[0] == ' ' || rest[0] == '\t' || rest[0] == '=' || rest[0] == ',' {
			return true
		}
	}
	return false
}

// FormatClaudeModelName derives a human-readable label for any Claude model slug or alias
// (e.g., "claude-sonnet-4-6" -> "Claude Sonnet 4.6", "claude-haiku-4-5-20251001" -> "Claude Haiku 4.5")
// without requiring a hardcoded map per point version or tier.
func FormatClaudeModelName(slug string) string {
	trimmed := strings.TrimSpace(slug)
	lower := strings.ToLower(trimmed)
	switch lower {
	case "opus", "sonnet", "haiku", "fable":
		return "Claude " + strings.ToUpper(lower[:1]) + lower[1:]
	}
	if !strings.HasPrefix(lower, "claude-") {
		return trimmed
	}
	parts := strings.Split(strings.TrimPrefix(lower, "claude-"), "-")
	if len(parts) > 1 && len(parts[len(parts)-1]) == 8 && isAllDigits(parts[len(parts)-1]) {
		parts = parts[:len(parts)-1]
	}
	tierIdx := -1
	var tierTitle string
	for i, p := range parts {
		if p == "latest" || p == "thinking" {
			continue
		}
		if isAllASCIIAlpha(p) {
			tierIdx = i
			tierTitle = strings.ToUpper(p[:1]) + p[1:]
			break
		}
	}
	if tierIdx < 0 {
		return trimmed
	}
	var verParts []string
	for _, p := range parts {
		if len(p) == 8 && isAllDigits(p) {
			continue
		}
		if p != "" && isAllDigits(strings.ReplaceAll(p, ".", "")) {
			verParts = append(verParts, p)
		}
	}
	if len(verParts) == 0 {
		return "Claude " + tierTitle
	}
	return "Claude " + tierTitle + " " + strings.Join(verParts, ".")
}

func isAllASCIIAlpha(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 'a' || s[i] > 'z' {
			return false
		}
	}
	return true
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
