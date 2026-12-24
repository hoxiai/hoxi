package gateway

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/lsp"
	"github.com/hoxiai/hoxi/internal/runner"
	"github.com/hoxiai/hoxi/internal/sandbox"
)

const (
	lspEnrichHoverTimeout = 1500 * time.Millisecond
	lspEnrichRefsTimeout  = 2500 * time.Millisecond
	lspDirectQueryTimeout = 8 * time.Second
)

var (
	lspSandboxMu       sync.RWMutex
	lspSandboxCanApply = sandbox.CanApply
	lspSandboxWrapExec = sandbox.WrapExec
)

func canApplyLSPSandbox() bool {
	lspSandboxMu.RLock()
	fn := lspSandboxCanApply
	lspSandboxMu.RUnlock()
	return fn != nil && fn()
}

func wrapLSPSandboxExec(profile sandbox.Profile, bin string, args []string) (string, []string, error) {
	lspSandboxMu.RLock()
	fn := lspSandboxWrapExec
	lspSandboxMu.RUnlock()
	if fn == nil {
		return "", nil, errors.New(sandbox.UnavailableReason())
	}
	return fn(profile, bin, args)
}

func (g *Gateway) initNativeLSP() {
	if g == nil || !canApplyLSPSandbox() {
		return
	}
	mgr := lsp.NewManager(lsp.WithConfiner(g.confineLSPProcess))
	g.originMu.Lock()
	prev := g.lspMgr
	g.lspMgr = mgr
	g.originMu.Unlock()
	if prev != nil {
		prev.Close()
	}
	if g.runner != nil {
		g.runner.SetSessionLSPDiagnosticsFunc(g.diagnoseNativeLSPFile)
		g.runner.SetSessionScopeChangedHook(func(sessionID string) {
			if active := g.getLSPManager(); active != nil {
				active.ForgetSession(sessionID)
			}
		})
	}
}

func (g *Gateway) closeNativeLSP() {
	if g != nil && g.runner != nil {
		g.runner.SetSessionLSPDiagnosticsFunc(nil)
		g.runner.SetSessionScopeChangedHook(nil)
	}
	g.originMu.Lock()
	mgr := g.lspMgr
	g.lspMgr = nil
	g.originMu.Unlock()
	if mgr != nil {
		mgr.Close()
	}
}

func (g *Gateway) getLSPManager() *lsp.Manager {
	if g == nil {
		return nil
	}
	g.originMu.RLock()
	mgr := g.lspMgr
	g.originMu.RUnlock()
	return mgr
}

func (g *Gateway) lspStatusForDir(dir string) []lsp.ServerStatus {
	mgr := g.getLSPManager()
	if mgr == nil {
		return []lsp.ServerStatus{}
	}
	return mgr.Status(dir)
}

func (g *Gateway) diagnoseNativeLSPFile(ctx context.Context, sessionID, dir, filePath string) (string, bool) {
	mgr := g.getLSPManager()
	if mgr == nil || strings.TrimSpace(dir) == "" || strings.TrimSpace(filePath) == "" {
		return "", false
	}
	return mgr.DiagnoseFile(lsp.WithSessionScope(ctx, sessionID), dir, filePath)
}

func (g *Gateway) notifyNativeLSPFilesEdited(sessionID, dir string, paths []string) {
	mgr := g.getLSPManager()
	if mgr == nil || strings.TrimSpace(dir) == "" {
		return
	}
	ctx := lsp.WithSessionScope(context.Background(), sessionID)
	for _, p := range paths {
		if strings.TrimSpace(p) != "" {
			mgr.NotifyFileChangedContext(ctx, dir, p)
		}
	}
}

func (g *Gateway) confineLSPProcess(ctx context.Context, spec lsp.LaunchSpec) (lsp.ConfinedLaunch, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return lsp.ConfinedLaunch{}, err
		}
	}
	if g == nil || g.runner == nil {
		return lsp.ConfinedLaunch{}, errors.New("runner unavailable for LSP confinement")
	}
	if !canApplyLSPSandbox() {
		return lsp.ConfinedLaunch{}, errors.New(sandbox.UnavailableReason())
	}
	sid := strings.TrimSpace(spec.SessionID)
	if sid == "" {
		return lsp.ConfinedLaunch{}, errors.New("session ID is required for confined LSP")
	}
	sessSpec, ok := g.runner.SessionLSPSpec(sid)
	if !ok {
		return lsp.ConfinedLaunch{}, fmt.Errorf("session %q is unavailable for LSP confinement", sid)
	}
	worktreeDir := strings.TrimSpace(spec.WorktreeDir)
	projectRoot := strings.TrimSpace(spec.ProjectRoot)
	if worktreeDir == "" || projectRoot == "" {
		return lsp.ConfinedLaunch{}, errors.New("LSP workspace and project root are required")
	}
	if !isCanonicalPathWithinAny(sessSpec.AllowedRoots, worktreeDir) {
		return lsp.ConfinedLaunch{}, fmt.Errorf("LSP workspace %q is outside session %q boundaries", worktreeDir, sid)
	}
	if !isCanonicalPathWithinAny([]string{worktreeDir}, projectRoot) {
		return lsp.ConfinedLaunch{}, fmt.Errorf("LSP project root %q escapes workspace %q", projectRoot, worktreeDir)
	}

	rawScratchDir, err := os.MkdirTemp("", "hoxi-lsp-*")
	if err != nil {
		return lsp.ConfinedLaunch{}, fmt.Errorf("create LSP scratch dir: %w", err)
	}
	scratchDir := canonicalLSPCheckPath(rawScratchDir)
	var cleanOnce sync.Once
	cleanup := func() {
		cleanOnce.Do(func() { _ = os.RemoveAll(scratchDir) })
	}
	_ = os.Chmod(scratchDir, 0o700)
	tmpSub := filepath.Join(scratchDir, "tmp")
	cacheSub := filepath.Join(scratchDir, "cache")
	goCacheSub := filepath.Join(scratchDir, "gocache")
	cargoSub := filepath.Join(scratchDir, "cargo-target")
	for _, sub := range []string{tmpSub, cacheSub, goCacheSub, cargoSub} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			cleanup()
			return lsp.ConfinedLaunch{}, fmt.Errorf("prepare LSP scratch subdir: %w", err)
		}
	}

	profile, err := sandbox.LSPProfile(worktreeDir, scratchDir, sandbox.LSPOptions{
		ExtraReadOnlyRoots: sessSpec.ExtraReadOnlyRoots,
		DenyExecRoots:      sessSpec.DenyExecRoots,
	})
	if err != nil {
		cleanup()
		return lsp.ConfinedLaunch{}, err
	}
	wrappedBin, wrappedArgs, err := wrapLSPSandboxExec(profile, spec.BinaryPath, spec.Args)
	if err != nil {
		cleanup()
		return lsp.ConfinedLaunch{}, err
	}

	env := runner.SanitizeSubprocessEnv(spec.BaseEnv)
	env = appendEnvPathDirs(env, sessSpec.ExtraPathDirs)
	env = upsertEnvVars(env, map[string]string{
		"TMPDIR":                  tmpSub,
		"TEMP":                    tmpSub,
		"TMP":                     tmpSub,
		"XDG_CACHE_HOME":          cacheSub,
		"GOCACHE":                 goCacheSub,
		"NPM_CONFIG_CACHE":        cacheSub,
		"CARGO_TARGET_DIR":        cargoSub,
		"GOPROXY":                 "off",
		"GOTELEMETRY":             "off",
		"PYTHONDONTWRITEBYTECODE": "1",
		"GIT_TERMINAL_PROMPT":     "0",
		"GCM_INTERACTIVE":         "never",
	})
	return lsp.ConfinedLaunch{
		BinaryPath: wrappedBin,
		Args:       wrappedArgs,
		Env:        env,
		Cleanup:    cleanup,
	}, nil
}

func canonicalLSPCheckPath(p string) string {
	clean := filepath.Clean(strings.TrimSpace(p))
	if clean == "" {
		return ""
	}
	if abs, err := filepath.Abs(clean); err == nil {
		clean = abs
	}
	if real, err := filepath.EvalSymlinks(clean); err == nil && real != "" {
		return filepath.Clean(real)
	}
	return clean
}

func isCanonicalPathWithinAny(roots []string, target string) bool {
	canonTarget := canonicalLSPCheckPath(target)
	if canonTarget == "" {
		return false
	}
	for _, root := range roots {
		canonRoot := canonicalLSPCheckPath(root)
		if canonRoot == "" {
			continue
		}
		rel, err := filepath.Rel(canonRoot, canonTarget)
		if err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))) {
			return true
		}
	}
	return false
}

func appendEnvPathDirs(env, extraDirs []string) []string {
	if len(extraDirs) == 0 {
		return env
	}
	out := append([]string(nil), env...)
	for i, kv := range out {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || !strings.EqualFold(k, "PATH") {
			continue
		}
		joined := v
		for _, dir := range extraDirs {
			trimmed := strings.TrimSpace(dir)
			if trimmed == "" {
				continue
			}
			if joined == "" {
				joined = trimmed
			} else {
				joined += string(os.PathListSeparator) + trimmed
			}
		}
		out[i] = k + "=" + joined
		return out
	}
	return append(out, "PATH="+strings.Join(extraDirs, string(os.PathListSeparator)))
}

func upsertEnvVars(env []string, overrides map[string]string) []string {
	out := make([]string, 0, len(env)+len(overrides))
	seen := make(map[string]bool, len(overrides))
	for _, kv := range env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		upper := strings.ToUpper(k)
		if val, replace := overrides[upper]; replace {
			if !seen[upper] {
				out = append(out, upper+"="+val)
				seen[upper] = true
			}
			continue
		}
		out = append(out, kv)
	}
	for k, v := range overrides {
		if !seen[k] {
			out = append(out, k+"="+v)
		}
	}
	return out
}

func (g *Gateway) invokeNativeLSPToolAction(
	ctx context.Context,
	tc agent.ToolContext,
	act, relPath, symbol string,
	line1, col1, limit int,
) (agent.HostToolResult, error) {
	mgr := g.getLSPManager()
	if mgr == nil {
		return agent.HostToolResult{Title: "LSP: " + act}, fmt.Errorf("persistent language servers are disabled")
	}

	qCtx, cancel := context.WithTimeout(lsp.WithSessionScope(ctx, tc.SessionID), lspDirectQueryTimeout)
	defer cancel()

	symQuery := strings.TrimSpace(symbol)
	if act == "symbols" || (strings.TrimSpace(relPath) == "" && (act == "definition" || act == "hover" || act == "implementations")) {
		if symQuery == "" {
			return agent.HostToolResult{Title: "LSP: " + act}, fmt.Errorf("path or symbol is required for hoxi_code_index action=%q", act)
		}
		if limit <= 0 || limit > 50 {
			limit = 20
		}
		matches, err := mgr.WorkspaceSymbols(qCtx, tc.WorktreeDir, symQuery, limit)
		if err != nil {
			return agent.HostToolResult{Title: "LSP: " + act}, err
		}
		if act == "symbols" || act == "definition" {
			return formatLSPWorkspaceSymbolsResult(act, symQuery, matches), nil
		}
		if len(matches) == 0 {
			return agent.HostToolResult{
				Title:  "LSP: " + act,
				Output: fmt.Sprintf("[LSP] No workspace symbol found matching %q.", symQuery),
				Metadata: map[string]any{
					"source": "lsp",
					"count":  0,
				},
			}, nil
		}
		top := matches[0]
		relPath = top.Location.RelPath
		line1 = top.Location.Range.Start.Line + 1
		col1 = top.Location.Range.Start.Character + 1
		symbol = top.Name
	}

	if strings.TrimSpace(relPath) == "" {
		return agent.HostToolResult{Title: "LSP: " + act}, fmt.Errorf("path is required for hoxi_code_index action=%q", act)
	}
	if isDisallowedCodeIndexPath(tc.WorktreeDir, relPath) {
		return agent.HostToolResult{Title: "LSP: " + act}, fmt.Errorf("refusing to inspect protected or secret path: %s", relPath)
	}
	absPath := filepath.FromSlash(relPath)
	if !filepath.IsAbs(absPath) {
		absPath = filepath.Join(tc.WorktreeDir, absPath)
	}
	absPath = filepath.Clean(absPath)

	switch act {
	case "diagnostics":
		report, handled := mgr.DiagnoseFile(qCtx, tc.WorktreeDir, absPath)
		if !handled {
			return agent.HostToolResult{
				Title:  "LSP: diagnostics",
				Output: fmt.Sprintf("No current LSP diagnostics available for %s. Edit/write diagnostics fall back to CLI checkers.", filepath.Base(absPath)),
			}, nil
		}
		return agent.HostToolResult{
			Title:  "LSP: diagnostics",
			Output: report,
			Metadata: map[string]any{
				"source": "lsp",
				"path":   relPath,
			},
		}, nil

	case "hover":
		hoverText, serverID, err := mgr.Hover(qCtx, tc.WorktreeDir, absPath, line1, col1, symbol)
		if err != nil {
			return agent.HostToolResult{Title: "LSP: hover"}, err
		}
		if serverID == "" {
			return agent.HostToolResult{
				Title:  "LSP: hover",
				Output: fmt.Sprintf("No LSP server available for %s.", filepath.Base(absPath)),
			}, nil
		}
		if strings.TrimSpace(hoverText) == "" {
			return agent.HostToolResult{
				Title:  "LSP: hover",
				Output: fmt.Sprintf("[%s LSP] No hover information at %s:%d.", serverID, relPath, line1),
			}, nil
		}
		return agent.HostToolResult{
			Title:  "LSP: hover",
			Output: fmt.Sprintf("[%s LSP] %s:\n%s", serverID, relPath, hoverText),
			Metadata: map[string]any{
				"source":   "lsp",
				"serverID": serverID,
				"path":     relPath,
			},
		}, nil

	case "definition":
		locs, serverID, err := mgr.Definition(qCtx, tc.WorktreeDir, absPath, line1, col1, symbol)
		if err != nil {
			return agent.HostToolResult{Title: "LSP: definition"}, err
		}
		return formatLSPLocationsResult("definition", relPath, serverID, locs), nil

	case "implementations":
		if limit <= 0 || limit > 50 {
			limit = 20
		}
		locs, serverID, err := mgr.Implementations(qCtx, tc.WorktreeDir, absPath, line1, col1, symbol, limit)
		if err != nil {
			return agent.HostToolResult{Title: "LSP: implementations"}, err
		}
		return formatLSPLocationsResult("implementations", relPath, serverID, locs), nil

	default:
		return agent.HostToolResult{Title: "LSP: " + act}, fmt.Errorf("unsupported LSP action %q", act)
	}
}

func formatLSPLocationsResult(act, relPath, serverID string, locs []lsp.Location) agent.HostToolResult {
	if serverID == "" {
		return agent.HostToolResult{
			Title:  "LSP: " + act,
			Output: fmt.Sprintf("No LSP server available for %s.", filepath.Base(relPath)),
		}
	}
	if len(locs) == 0 {
		return agent.HostToolResult{
			Title:  "LSP: " + act,
			Output: fmt.Sprintf("[%s LSP] No %s found for %s.", serverID, act, relPath),
			Metadata: map[string]any{
				"source":   "lsp",
				"serverID": serverID,
				"count":    0,
			},
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[%s LSP] %s (%d):", serverID, act, len(locs))
	for _, loc := range locs {
		fmt.Fprintf(&b, "\n- %s:%d:%d", loc.RelPath, loc.Range.Start.Line+1, loc.Range.Start.Character+1)
		if loc.Preview != "" {
			b.WriteString(" — ")
			b.WriteString(loc.Preview)
		}
	}
	return agent.HostToolResult{
		Title:  "LSP: " + act,
		Output: b.String(),
		Metadata: map[string]any{
			"source":    "lsp",
			"serverID":  serverID,
			"count":     len(locs),
			"locations": locs,
		},
	}
}

func formatLSPWorkspaceSymbolsResult(act, query string, matches []lsp.SymbolMatch) agent.HostToolResult {
	if len(matches) == 0 {
		return agent.HostToolResult{
			Title:  "LSP: " + act,
			Output: fmt.Sprintf("[LSP] No workspace symbols found matching %q.", query),
			Metadata: map[string]any{
				"source": "lsp",
				"count":  0,
			},
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[LSP] %s for %q (%d):", act, query, len(matches))
	for _, m := range matches {
		fmt.Fprintf(&b, "\n- %s:%d:%d", m.Location.RelPath, m.Location.Range.Start.Line+1, m.Location.Range.Start.Character+1)
		if m.Kind != "" {
			fmt.Fprintf(&b, " [%s]", m.Kind)
		}
		b.WriteString(" " + m.Name)
		if m.Container != "" {
			fmt.Fprintf(&b, " (%s)", m.Container)
		}
		if m.Location.Preview != "" {
			b.WriteString(" — " + m.Location.Preview)
		}
	}
	return agent.HostToolResult{
		Title:  "LSP: " + act,
		Output: b.String(),
		Metadata: map[string]any{
			"source":  "lsp",
			"count":   len(matches),
			"symbols": matches,
		},
	}
}

func looksLikeCodeSymbolQuery(raw string) bool {
	s := strings.TrimSpace(raw)
	if len(s) < 3 || len(s) > 120 || strings.ContainsAny(s, " \t\r\n/\\") {
		return false
	}
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '.' || r == ':' || r == '$' {
			continue
		}
		return false
	}
	return true
}

// enrichCodeIndexWithLSP augments code-index search/inspect/callers/context
// responses with exact type-resolved LSP workspace symbols, hover signatures,
// and cross-package references when a language server is available.
func (g *Gateway) enrichCodeIndexWithLSP(
	ctx context.Context,
	sessionID, worktreeDir, act, relPath, symbol string,
	startLine, limit int,
	parsed map[string]any,
	baseOutput string,
) string {
	mgr := g.getLSPManager()
	if mgr == nil || strings.TrimSpace(worktreeDir) == "" {
		return baseOutput
	}
	if act != "callers" && act != "inspect" && act != "context" && act != "search" {
		return baseOutput
	}

	scopedCtx := lsp.WithSessionScope(ctx, sessionID)
	if act == "search" {
		if !looksLikeCodeSymbolQuery(symbol) {
			return baseOutput
		}
		symLimit := limit
		if symLimit <= 0 || symLimit > 8 {
			symLimit = 8
		}
		scopePrefix := normalizeCodeIndexScopePrefix(worktreeDir, relPath)
		queryLimit := symLimit
		if scopePrefix != "" {
			queryLimit = 50
		}
		wCtx, cancel := context.WithTimeout(scopedCtx, lspEnrichHoverTimeout)
		matches, err := mgr.ActiveWorkspaceSymbols(wCtx, worktreeDir, symbol, queryLimit)
		cancel()
		if err != nil || len(matches) == 0 {
			return baseOutput
		}
		if scopePrefix != "" {
			filtered := make([]lsp.SymbolMatch, 0, len(matches))
			for _, m := range matches {
				rel := strings.TrimPrefix(filepath.ToSlash(m.Location.RelPath), "./")
				if rel == scopePrefix || strings.HasPrefix(rel, scopePrefix+"/") {
					filtered = append(filtered, m)
					if len(filtered) >= symLimit {
						break
					}
				}
			}
			matches = filtered
			if len(matches) == 0 {
				return baseOutput
			}
		}
		var b strings.Builder
		fmt.Fprintf(&b, "LSP workspace symbols (%d):", len(matches))
		for _, m := range matches {
			fmt.Fprintf(&b, "\n- %s:%d:%d", m.Location.RelPath, m.Location.Range.Start.Line+1, m.Location.Range.Start.Character+1)
			if m.Kind != "" {
				fmt.Fprintf(&b, " [%s]", m.Kind)
			}
			b.WriteString(" " + m.Name)
			if m.Location.Preview != "" {
				b.WriteString(" — " + m.Location.Preview)
			}
		}
		return strings.TrimSpace(baseOutput) + "\n\n" + b.String()
	}

	targetRel, targetSym, targetLine := extractCodeIndexTarget(relPath, symbol, startLine, parsed)
	if targetRel == "" || targetSym == "" || isDisallowedCodeIndexPath(worktreeDir, targetRel) {
		return baseOutput
	}
	absTarget := filepath.FromSlash(targetRel)
	if !filepath.IsAbs(absTarget) {
		absTarget = filepath.Join(worktreeDir, absTarget)
	}
	absTarget = filepath.Clean(absTarget)

	var additions []string
	if act == "inspect" || act == "context" {
		hCtx, cancel := context.WithTimeout(scopedCtx, lspEnrichHoverTimeout)
		hoverText, serverID, err := mgr.Hover(hCtx, worktreeDir, absTarget, targetLine, 0, targetSym)
		cancel()
		if err == nil && serverID != "" && strings.TrimSpace(hoverText) != "" {
			if len(hoverText) > 500 {
				cut := 500
				for cut > 0 && (hoverText[cut]&0xC0) == 0x80 {
					cut--
				}
				hoverText = hoverText[:cut] + "…"
			}
			additions = append(additions, fmt.Sprintf("LSP type (%s):\n%s", serverID, strings.TrimSpace(hoverText)))
		}
	}

	if act == "callers" || act == "context" {
		refLimit := limit
		if refLimit <= 0 || refLimit > 20 {
			refLimit = 15
		}
		rCtx, cancel := context.WithTimeout(scopedCtx, lspEnrichRefsTimeout)
		refs, serverID, err := mgr.References(rCtx, worktreeDir, absTarget, targetLine, 0, targetSym, refLimit)
		cancel()
		if err == nil && serverID != "" && len(refs) > 0 {
			var b strings.Builder
			fmt.Fprintf(&b, "LSP verified references (%s, %d):", serverID, len(refs))
			for _, ref := range refs {
				fmt.Fprintf(&b, "\n- %s:%d:%d", ref.RelPath, ref.Range.Start.Line+1, ref.Range.Start.Character+1)
				if ref.Preview != "" {
					b.WriteString(" — ")
					b.WriteString(ref.Preview)
				}
			}
			additions = append(additions, b.String())
		}
	}

	if len(additions) == 0 {
		return baseOutput
	}
	return strings.TrimSpace(baseOutput) + "\n\n" + strings.Join(additions, "\n\n")
}

func extractCodeIndexTarget(relPath, symbol string, startLine int, parsed map[string]any) (string, string, int) {
	outPath := strings.TrimSpace(relPath)
	outSym := strings.TrimSpace(symbol)
	outLine := startLine

	readObj := func(obj map[string]any) {
		if obj == nil {
			return
		}
		if outPath == "" {
			if p, ok := obj["path"].(string); ok && strings.TrimSpace(p) != "" {
				outPath = strings.TrimSpace(p)
			}
		}
		if outSym == "" {
			if s, ok := obj["symbol"].(string); ok && strings.TrimSpace(s) != "" {
				outSym = strings.TrimSpace(s)
			}
		}
		if outLine <= 0 {
			if sl, ok := obj["startLine"].(float64); ok && int(sl) > 0 {
				outLine = int(sl)
			} else if ln, ok := obj["line"].(float64); ok && int(ln) > 0 {
				outLine = int(ln)
			}
		}
	}

	readObj(parsed)
	if insp, ok := parsed["inspect"].(map[string]any); ok {
		readObj(insp)
	}
	if target, ok := parsed["target"].(map[string]any); ok {
		readObj(target)
	}
	if def, ok := parsed["definition"].(map[string]any); ok {
		readObj(def)
	}
	return outPath, outSym, outLine
}

func normalizeCodeIndexScopePrefix(worktreeDir, relPath string) string {
	trimmed := strings.TrimSpace(relPath)
	if trimmed == "" || trimmed == "." {
		return ""
	}
	if filepath.IsAbs(trimmed) && strings.TrimSpace(worktreeDir) != "" {
		canonRoot := canonicalLSPCheckPath(worktreeDir)
		canonTarget := canonicalLSPCheckPath(trimmed)
		if rel, err := filepath.Rel(canonRoot, canonTarget); err == nil {
			if rel == "." {
				return ""
			}
			if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				trimmed = rel
			}
		}
	}
	slash := filepath.ToSlash(filepath.Clean(trimmed))
	slash = strings.TrimPrefix(slash, "./")
	slash = strings.Trim(slash, "/")
	if slash == "." {
		return ""
	}
	return slash
}
