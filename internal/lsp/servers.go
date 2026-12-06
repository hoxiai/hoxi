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
		if cand.CheckNodeBins {
			if p := findLocalNodeBin(cand.Bin, projectRoot, worktreeRoot); p != "" {
				return p, cand.Args, true
			}
		}
		if p, err := exec.LookPath(cand.Bin); err == nil && p != "" {
			return p, cand.Args, true
		}
		// Check common user Go/Cargo/Homebrew paths when launched from GUI desktop app.
		if p := findCommonUserBin(cand.Bin); p != "" {
			return p, cand.Args, true
		}
	}
	return "", nil, false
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

func pathWithin(root, target string) bool {
	cleanRoot := filepath.Clean(strings.TrimSpace(root))
	cleanTarget := filepath.Clean(strings.TrimSpace(target))
	if cleanRoot == "" || cleanTarget == "" {
		return false
	}
	if realRoot, err := filepath.EvalSymlinks(cleanRoot); err == nil {
		cleanRoot = filepath.Clean(realRoot)
	}
	if realTarget, err := filepath.EvalSymlinks(cleanTarget); err == nil {
		cleanTarget = filepath.Clean(realTarget)
	}
	rel, err := filepath.Rel(cleanRoot, cleanTarget)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

func isSensitivePath(filePath string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(filePath)))
	if base == ".env" || strings.HasPrefix(base, ".env.") || base == ".envrc" {
		return true
	}
	for _, ext := range []string{".pem", ".key", ".p12", ".pfx"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}
