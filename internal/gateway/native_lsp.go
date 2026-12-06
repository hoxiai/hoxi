package gateway

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/hoxiai/hoxi-agent/agent"
	"github.com/hoxiai/hoxi/internal/lsp"
)

const (
	lspEnrichHoverTimeout = 1500 * time.Millisecond
	lspEnrichRefsTimeout  = 2500 * time.Millisecond
	lspDirectQueryTimeout = 8 * time.Second
)

func (g *Gateway) initNativeLSP() {
	mgr := lsp.NewManager()
	g.originMu.Lock()
	g.lspMgr = mgr
	g.originMu.Unlock()
	if g.runner != nil {
		g.runner.SetLSPDiagnosticsFunc(mgr.DiagnoseFile)
	}
}

func (g *Gateway) closeNativeLSP() {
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

func (g *Gateway) notifyNativeLSPFilesEdited(dir string, paths []string) {
	mgr := g.getLSPManager()
	if mgr == nil || strings.TrimSpace(dir) == "" {
		return
	}
	for _, p := range paths {
		if strings.TrimSpace(p) != "" {
			mgr.NotifyFileChanged(dir, p)
		}
	}
}

func (g *Gateway) invokeNativeLSPToolAction(
	ctx context.Context,
	tc agent.ToolContext,
	act, relPath, symbol string,
	line1, col1, limit int,
) (agent.HostToolResult, error) {
	mgr := g.getLSPManager()
	if mgr == nil {
		return agent.HostToolResult{Title: "LSP: " + act}, fmt.Errorf("LSP manager is not initialized")
	}
	if strings.TrimSpace(relPath) == "" {
		return agent.HostToolResult{Title: "LSP: " + act}, fmt.Errorf("path is required for hoxi_code_index action=%q", act)
	}
	if isDisallowedCodeIndexPath(tc.WorktreeDir, relPath) {
		return agent.HostToolResult{Title: "LSP: " + act}, fmt.Errorf("refusing to inspect protected or secret path: %s", relPath)
	}
	absPath := relPath
	if !filepath.IsAbs(absPath) {
		absPath = filepath.Join(tc.WorktreeDir, relPath)
	}
	absPath = filepath.Clean(absPath)

	qCtx, cancel := context.WithTimeout(ctx, lspDirectQueryTimeout)
	defer cancel()

	switch act {
	case "diagnostics":
		report, handled := mgr.DiagnoseFile(qCtx, tc.WorktreeDir, absPath)
		if !handled {
			return agent.HostToolResult{
				Title:  "LSP: diagnostics",
				Output: fmt.Sprintf("No active LSP server available for %s; edit/write diagnostics will use CLI checkers.", filepath.Base(absPath)),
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

// enrichCodeIndexWithLSP augments code-index inspect/callers/context responses
// with exact type-resolved LSP hover and cross-package references when a
// language server is available for the resolved target symbol.
func (g *Gateway) enrichCodeIndexWithLSP(
	ctx context.Context,
	worktreeDir, act, relPath, symbol string,
	startLine, limit int,
	parsed map[string]any,
	baseOutput string,
) string {
	mgr := g.getLSPManager()
	if mgr == nil || strings.TrimSpace(worktreeDir) == "" {
		return baseOutput
	}
	if act != "callers" && act != "inspect" && act != "context" {
		return baseOutput
	}

	targetRel, targetSym, targetLine := extractCodeIndexTarget(relPath, symbol, startLine, parsed)
	if targetRel == "" || targetSym == "" || isDisallowedCodeIndexPath(worktreeDir, targetRel) {
		return baseOutput
	}
	absTarget := targetRel
	if !filepath.IsAbs(absTarget) {
		absTarget = filepath.Join(worktreeDir, targetRel)
	}
	absTarget = filepath.Clean(absTarget)

	var additions []string
	if act == "inspect" || act == "context" {
		hCtx, cancel := context.WithTimeout(ctx, lspEnrichHoverTimeout)
		hoverText, serverID, err := mgr.Hover(hCtx, worktreeDir, absTarget, targetLine, 0, targetSym)
		cancel()
		if err == nil && serverID != "" && strings.TrimSpace(hoverText) != "" {
			if len(hoverText) > 500 {
				hoverText = hoverText[:500] + "…"
			}
			additions = append(additions, fmt.Sprintf("LSP type (%s):\n%s", serverID, strings.TrimSpace(hoverText)))
		}
	}

	if act == "callers" || act == "context" {
		refLimit := limit
		if refLimit <= 0 || refLimit > 20 {
			refLimit = 15
		}
		rCtx, cancel := context.WithTimeout(ctx, lspEnrichRefsTimeout)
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
	if target, ok := parsed["target"].(map[string]any); ok {
		readObj(target)
	}
	if def, ok := parsed["definition"].(map[string]any); ok {
		readObj(def)
	}
	return outPath, outSym, outLine
}
