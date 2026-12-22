package lsp

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

type serverSpec struct {
	ID          string
	DisplayName string
	LanguageIDs map[string]string // lowercase ext -> LSP languageId
	Markers     []string
	Candidates  []commandCandidate
	InitOptions map[string]any
}

type commandCandidate struct {
	Bin           string
	Args          []string
	CheckNodeBins bool
	RequireTSGo   bool
}

var builtinServerSpecs = []serverSpec{
	{
		ID:          "gopls",
		DisplayName: "Go",
		LanguageIDs: map[string]string{".go": "go"},
		Markers:     []string{"go.work", "go.mod"},
		Candidates:  []commandCandidate{{Bin: "gopls", Args: []string{"serve"}}},
		InitOptions: map[string]any{
			"staticcheck": false,
		},
	},
	{
		ID:          "typescript",
		DisplayName: "TypeScript",
		LanguageIDs: map[string]string{
			".ts":  "typescript",
			".tsx": "typescriptreact",
			".mts": "typescript",
			".cts": "typescript",
			".js":  "javascript",
			".jsx": "javascriptreact",
			".mjs": "javascript",
			".cjs": "javascript",
		},
		Markers: []string{"tsconfig.json", "jsconfig.json", "package.json"},
		Candidates: []commandCandidate{
			{Bin: "tsgo", Args: []string{"--lsp", "--stdio"}, CheckNodeBins: true},
			{Bin: "tsc", Args: []string{"--lsp", "--stdio"}, CheckNodeBins: true, RequireTSGo: true},
			{Bin: "typescript-language-server", Args: []string{"--stdio"}, CheckNodeBins: true},
		},
	},
	{
		ID:          "pyright",
		DisplayName: "Python",
		LanguageIDs: map[string]string{".py": "python"},
		Markers:     []string{"pyrightconfig.json", "pyproject.toml", "setup.py", "requirements.txt"},
		Candidates: []commandCandidate{
			{Bin: "basedpyright-langserver", Args: []string{"--stdio"}},
			{Bin: "pyright-langserver", Args: []string{"--stdio"}},
			{Bin: "pylsp", Args: nil},
		},
	},
	{
		ID:          "rust-analyzer",
		DisplayName: "Rust",
		LanguageIDs: map[string]string{".rs": "rust"},
		Markers:     []string{"Cargo.toml"},
		Candidates:  []commandCandidate{{Bin: "rust-analyzer", Args: nil}},
	},
	{
		ID:          "dart",
		DisplayName: "Dart / Flutter",
		LanguageIDs: map[string]string{".dart": "dart"},
		Markers:     []string{"pubspec.yaml"},
		Candidates:  []commandCandidate{{Bin: "dart", Args: []string{"language-server", "--protocol=lsp"}}},
	},
	{
		ID:          "clangd",
		DisplayName: "C / C++",
		LanguageIDs: map[string]string{
			".c": "c", ".h": "c", ".cc": "cpp", ".cpp": "cpp", ".cxx": "cpp", ".hpp": "cpp",
		},
		Markers:    []string{"compile_commands.json", "CMakeLists.txt"},
		Candidates: []commandCandidate{{Bin: "clangd", Args: []string{"--background-index=false"}}},
	},
	{
		ID:          "intelephense",
		DisplayName: "PHP",
		LanguageIDs: map[string]string{".php": "php"},
		Markers:     []string{"composer.json"},
		Candidates: []commandCandidate{
			{Bin: "intelephense", Args: []string{"--stdio"}, CheckNodeBins: true},
		},
	},
}

func specForFile(filePath string) (serverSpec, string, bool) {
	ext := strings.ToLower(filepath.Ext(strings.TrimSpace(filePath)))
	for _, spec := range builtinServerSpecs {
		if langID, ok := spec.LanguageIDs[ext]; ok {
			return spec, langID, true
		}
	}
	return serverSpec{}, "", false
}

func resolveServerCommand(spec serverSpec, projectRoot, worktreeRoot string) (string, []string, bool) {
	for _, cand := range spec.Candidates {
		var resolved string
		if cand.CheckNodeBins {
			resolved = findLocalNodeBin(cand.Bin, projectRoot, worktreeRoot)
		}
		if resolved == "" {
			if p, err := exec.LookPath(cand.Bin); err == nil && p != "" {
				resolved = p
			}
		}
		if resolved == "" {
			// Check common user Go/Cargo/Homebrew/Node paths when launched from GUI desktop app.
			resolved = findCommonUserBin(cand.Bin)
		}
		if resolved == "" {
			continue
		}
		if cand.RequireTSGo && !isNativeTSGoTSC(resolved) {
			continue
		}
		if cand.Bin == "typescript-language-server" && resolveTSServerJSPath(resolved, projectRoot, worktreeRoot) == "" {
			continue
		}
		return resolved, cand.Args, true
	}
	return "", nil, false
}

// isNativeTSGoTSC returns true when tscBin belongs to TypeScript 7+ native
// (typescript-go), which ships lib/getExePath.js and supports `tsc --lsp --stdio`.
func isNativeTSGoTSC(tscBin string) bool {
	realBin, err := filepath.EvalSymlinks(tscBin)
	if err != nil || realBin == "" {
		realBin = tscBin
	}
	dir := filepath.Dir(realBin)
	for _, rel := range []string{
		filepath.Join(dir, "..", "lib", "getExePath.js"),
		filepath.Join(dir, "getExePath.js"),
	} {
		if st, sErr := os.Stat(filepath.Clean(rel)); sErr == nil && !st.IsDir() {
			return true
		}
	}
	return false
}

func findLocalNodeBin(bin, projectRoot, worktreeRoot string) string {
	names := []string{bin}
	if runtime.GOOS == "windows" {
		names = []string{bin + ".cmd", bin + ".exe", bin}
	}
	for _, root := range []string{projectRoot, worktreeRoot} {
		if strings.TrimSpace(root) == "" {
			continue
		}
		for _, n := range names {
			cand := filepath.Join(root, "node_modules", ".bin", n)
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand
			}
		}
	}
	return ""
}

func findCommonUserBin(bin string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	name := bin
	if runtime.GOOS == "windows" && !strings.HasSuffix(strings.ToLower(name), ".exe") {
		name += ".exe"
	}
	dirs := []string{
		filepath.Join(home, "go", "bin"),
		filepath.Join(home, ".cargo", "bin"),
		filepath.Join(home, ".local", "bin"),
		filepath.Join(home, "sdk", "node", "bin"),
		filepath.Join(home, ".volta", "bin"),
		filepath.Join(home, ".fnm", "current", "bin"),
		"/opt/homebrew/bin",
		"/usr/local/bin",
	}
	for _, dir := range dirs {
		cand := filepath.Join(dir, name)
		if st, sErr := os.Stat(cand); sErr == nil && !st.IsDir() {
			return cand
		}
	}
	return ""
}

// resolveServerInitOptions builds per-workspace LSP initializationOptions,
// automatically locating local or global typescript/lib/tsserver.js for
// typescript-language-server so workspaces without a local node_modules/typescript
// still initialize cleanly.
func resolveServerInitOptions(spec serverSpec, binPath, projectRoot, worktreeRoot string) map[string]any {
	var opts map[string]any
	if len(spec.InitOptions) > 0 {
		opts = make(map[string]any, len(spec.InitOptions))
		for k, v := range spec.InitOptions {
			opts[k] = v
		}
	}
	baseBin := strings.ToLower(filepath.Base(strings.ReplaceAll(binPath, "\\", "/")))
	baseBin = strings.TrimSuffix(strings.TrimSuffix(baseBin, ".cmd"), ".exe")
	if spec.ID == "typescript" && baseBin == "typescript-language-server" {
		if tsPath := resolveTSServerJSPath(binPath, projectRoot, worktreeRoot); tsPath != "" {
			if opts == nil {
				opts = make(map[string]any)
			}
			opts["tsserver"] = map[string]any{"path": tsPath}
		}
	}
	return opts
}

func resolveTSServerJSPath(binPath, projectRoot, worktreeRoot string) string {
	var candidates []string
	for _, root := range []string{projectRoot, worktreeRoot} {
		if strings.TrimSpace(root) != "" {
			candidates = append(candidates, filepath.Join(root, "node_modules", "typescript", "lib", "tsserver.js"))
		}
	}
	if realBin, err := filepath.EvalSymlinks(binPath); err == nil && realBin != "" {
		dir := filepath.Dir(realBin)
		candidates = append(candidates,
			filepath.Join(dir, "..", "..", "typescript", "lib", "tsserver.js"),
			filepath.Join(dir, "..", "..", "..", "typescript", "lib", "tsserver.js"),
			filepath.Join(dir, "..", "lib", "node_modules", "typescript", "lib", "tsserver.js"),
		)
	}
	if tscPath, err := exec.LookPath("tsc"); err == nil && tscPath != "" {
		if realTSC, rErr := filepath.EvalSymlinks(tscPath); rErr == nil && realTSC != "" {
			candidates = append(candidates, filepath.Join(filepath.Dir(realTSC), "..", "lib", "tsserver.js"))
		}
	} else if tscPath := findCommonUserBin("tsc"); tscPath != "" {
		if realTSC, rErr := filepath.EvalSymlinks(tscPath); rErr == nil && realTSC != "" {
			candidates = append(candidates, filepath.Join(filepath.Dir(realTSC), "..", "lib", "tsserver.js"))
		}
	}
	for _, cand := range candidates {
		clean := filepath.Clean(cand)
		if st, err := os.Stat(clean); err == nil && !st.IsDir() {
			return clean
		}
	}
	return ""
}

// findProjectRoot walks up from fileDir to worktreeRoot (never escaping
// worktreeRoot) looking for the nearest project marker file.
func findProjectRoot(filePath, worktreeRoot string, markers []string) string {
	cleanRoot := filepath.Clean(worktreeRoot)
	dir := filepath.Dir(filepath.Clean(filePath))
	if !pathWithin(cleanRoot, dir) {
		return cleanRoot
	}
	for {
		for _, m := range markers {
			if _, err := os.Stat(filepath.Join(dir, m)); err == nil {
				return dir
			}
		}
		if dir == cleanRoot {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir || !pathWithin(cleanRoot, parent) {
			break
		}
		dir = parent
	}
	return cleanRoot
}

// detectProjectMarkerForWorkspace locates a project root inside worktreeDir
// (checking root and common single-level sub-workspaces like web/ or client/).
func detectProjectMarkerForWorkspace(worktreeDir string, markers []string) (string, bool) {
	clean := filepath.Clean(strings.TrimSpace(worktreeDir))
	if clean == "" {
		return "", false
	}
	subDirs := []string{"", "web", "client", "frontend", "backend", "server", "app"}
	for _, sub := range subDirs {
		base := clean
		if sub != "" {
			base = filepath.Join(clean, sub)
		}
		for _, m := range markers {
			if _, err := os.Stat(filepath.Join(base, m)); err == nil {
				return base, true
			}
		}
	}
	return "", false
}

func relWithin(root, target string) (string, bool) {
	cleanRoot := filepath.Clean(strings.TrimSpace(root))
	cleanTarget := filepath.Clean(strings.TrimSpace(target))
	if cleanRoot == "" || cleanTarget == "" {
		return "", false
	}
	if realRoot, err := filepath.EvalSymlinks(cleanRoot); err == nil {
		cleanRoot = filepath.Clean(realRoot)
	}
	if realTarget, err := filepath.EvalSymlinks(cleanTarget); err == nil {
		cleanTarget = filepath.Clean(realTarget)
	}
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil {
		return "", false
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return filepath.ToSlash(rel), true
	}
	return "", false
}

func pathWithin(root, target string) bool {
	_, ok := relWithin(root, target)
	return ok
}

func isSensitiveDirSegment(seg string) bool {
	switch seg {
	case ".git", ".opencode", ".claude", ".hoxi", ".agents", ".gemini", ".ssh", ".aws", ".gnupg":
		return true
	default:
		return false
	}
}

func isSensitiveRelSlash(checkSlash string) bool {
	if checkSlash == "" {
		return false
	}
	for _, seg := range strings.Split(checkSlash, "/") {
		if isSensitiveDirSegment(seg) {
			return true
		}
	}
	if strings.HasSuffix(checkSlash, "/.vscode/settings.json") || checkSlash == ".vscode/settings.json" {
		return true
	}
	base := checkSlash
	if idx := strings.LastIndexByte(base, '/'); idx >= 0 {
		base = base[idx+1:]
	}
	if base == ".env" || strings.HasPrefix(base, ".env.") || base == ".envrc" ||
		base == ".npmrc" || base == ".netrc" || base == ".git-credentials" ||
		base == "credentials.json" || strings.HasPrefix(base, "id_rsa") || strings.HasPrefix(base, "id_ed25519") {
		return true
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

// isSensitivePathInRoot inspects the worktree-relative path when filePath is
// inside worktreeRoot (and falls back to full-path inspection if a symlink
// resolves outside worktreeRoot or if worktreeRoot is empty).
func isSensitivePathInRoot(worktreeRoot, filePath string) bool {
	trimmed := strings.TrimSpace(filePath)
	if trimmed == "" {
		return false
	}
	if strings.TrimSpace(worktreeRoot) != "" {
		cleanRoot := filepath.Clean(worktreeRoot)
		cleanTarget := filepath.Clean(trimmed)
		if rel, ok := relWithinRaw(cleanRoot, cleanTarget); ok {
			if isSensitiveRelSlash(strings.ToLower(rel)) {
				return true
			}
			if real, err := filepath.EvalSymlinks(cleanTarget); err == nil && real != "" {
				if realRel, ok2 := relWithin(cleanRoot, real); ok2 {
					return isSensitiveRelSlash(strings.ToLower(realRel))
				}
				return isSensitivePath(real)
			}
			return false
		}
		if rel, ok := relWithin(cleanRoot, cleanTarget); ok {
			return isSensitiveRelSlash(strings.ToLower(rel))
		}
	}
	return isSensitivePath(trimmed)
}

func relWithinRaw(root, target string) (string, bool) {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return "", false
	}
	if rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))) {
		return filepath.ToSlash(rel), true
	}
	return "", false
}

func isSensitivePath(filePath string) bool {
	trimmed := strings.TrimSpace(filePath)
	if trimmed == "" {
		return false
	}
	candidates := []string{filepath.Clean(trimmed)}
	if real, err := filepath.EvalSymlinks(trimmed); err == nil && real != "" {
		realClean := filepath.Clean(real)
		if realClean != candidates[0] {
			candidates = append(candidates, realClean)
		}
	}
	for _, cand := range candidates {
		slash := strings.ToLower(filepath.ToSlash(cand))
		checkSlash := slash
		if idx := strings.Index(slash, "/.hoxi/worktrees/"); idx != -1 {
			prefix := slash[:idx]
			prefixSensitive := false
			for _, seg := range strings.Split(prefix, "/") {
				if isSensitiveDirSegment(seg) {
					prefixSensitive = true
					break
				}
			}
			if !prefixSensitive {
				rest := slash[idx+len("/.hoxi/worktrees/"):]
				if next := strings.IndexByte(rest, '/'); next != -1 {
					checkSlash = rest[next+1:]
				}
			}
		}
		if isSensitiveRelSlash(checkSlash) {
			return true
		}
	}
	return false
}
