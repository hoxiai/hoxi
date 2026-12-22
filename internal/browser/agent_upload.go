package browser

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/chromedp/cdproto/dom"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const (
	maxAgentUploadFiles      = 10
	maxAgentUploadSingleSize = 50 << 20  // 50 MiB
	maxAgentUploadTotalSize  = 100 << 20 // 100 MiB
)

var blockedUploadDirNames = map[string]bool{
	".git":      true,
	".hoxi":     true,
	".claude":   true,
	".agents":   true,
	".opencode": true,
	".gemini":   true,
	".codex":    true,
	".ssh":      true,
	".gnupg":    true,
	".aws":      true,
	".azure":    true,
	".kube":     true,
	".docker":   true,
	".vscode":   true,
}

var blockedUploadSecretExts = map[string]bool{
	".pem":      true,
	".key":      true,
	".p8":       true,
	".p12":      true,
	".pfx":      true,
	".jks":      true,
	".keystore": true,
	".kdbx":     true,
	".ppk":      true,
	".gpg":      true,
	".asc":      true,
}

func isBlockedUploadRelativePath(rel string) bool {
	cleaned := filepath.ToSlash(filepath.Clean(rel))
	if cleaned == "." || cleaned == "" || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") || cleaned == ".." {
		return true
	}
	parts := strings.Split(cleaned, "/")
	for i, seg := range parts {
		lower := strings.ToLower(strings.TrimSpace(seg))
		if lower == "" || lower == "." || lower == ".." {
			return true
		}
		if blockedUploadDirNames[lower] {
			return true
		}
		if i == len(parts)-1 {
			if lower == ".env" || strings.HasPrefix(lower, ".env.") || lower == ".envrc" ||
				lower == "hoxi.json" || lower == ".npmrc" || lower == ".netrc" || lower == ".pypirc" ||
				lower == ".git-credentials" || lower == ".htpasswd" || lower == ".claude.json" ||
				lower == "oauth_creds.json" || lower == "authorized_keys" ||
				lower == "models.json" || lower == "pairing.json" || lower == "cloudflared.json" ||
				lower == "relay-keys.json" || lower == "tunnel.json" || lower == "tunnel-dev.json" ||
				lower == "node-relay.json" || lower == "node-relay-dev.json" ||
				strings.HasPrefix(lower, "id_rsa") || strings.HasPrefix(lower, "id_dsa") ||
				strings.HasPrefix(lower, "id_ed25519") || strings.HasPrefix(lower, "id_ecdsa") ||
				strings.Contains(lower, "credentials") || strings.Contains(lower, "secret") {
				return true
			}
			if ext := strings.ToLower(filepath.Ext(lower)); blockedUploadSecretExts[ext] {
				return true
			}
		}
	}
	return false
}

// resolveSafeUploadFiles validates workspace-relative file paths for agent upload,
// enforcing strict confinement inside worktreeDir (including symlink resolution),
// regular-file checks, size bounds, and protected/secret path blocks.
func resolveSafeUploadFiles(worktreeDir string, rawPaths []string) ([]string, []string, error) {
	if len(rawPaths) == 0 || len(rawPaths) > maxAgentUploadFiles {
		return nil, nil, actionConflictError{msg: fmt.Sprintf("upload requires 1..%d workspace-relative file paths", maxAgentUploadFiles)}
	}
	root := strings.TrimSpace(worktreeDir)
	if root == "" || !filepath.IsAbs(root) {
		return nil, nil, actionConflictError{msg: "valid workspace directory is required for upload"}
	}
	realRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return nil, nil, actionConflictError{msg: "workspace directory does not exist"}
	}
	rootInfo, err := os.Stat(realRoot)
	if err != nil || !rootInfo.IsDir() {
		return nil, nil, actionConflictError{msg: "workspace directory is invalid"}
	}

	var (
		absPaths  []string
		relNames  []string
		totalSize int64
	)
	for _, raw := range rawPaths {
		p := strings.TrimSpace(raw)
		if p == "" || strings.ContainsRune(p, 0) || filepath.IsAbs(p) || strings.HasPrefix(p, "\\") || strings.HasPrefix(p, "~") {
			return nil, nil, actionConflictError{msg: fmt.Sprintf("upload path %q must be a relative path inside the workspace", raw)}
		}
		if len(p) >= 2 && p[1] == ':' {
			return nil, nil, actionConflictError{msg: fmt.Sprintf("upload path %q must be a relative path inside the workspace", raw)}
		}
		if isBlockedUploadRelativePath(p) {
			return nil, nil, actionConflictError{msg: fmt.Sprintf("upload path %q is a protected or sensitive path and cannot be uploaded", raw)}
		}
		joined := filepath.Join(realRoot, filepath.FromSlash(p))
		realFile, err := filepath.EvalSymlinks(joined)
		if err != nil {
			return nil, nil, actionConflictError{msg: fmt.Sprintf("upload file %q not found", raw)}
		}
		relReal, err := filepath.Rel(realRoot, realFile)
		if err != nil || relReal == "." || relReal == ".." || strings.HasPrefix(relReal, ".."+string(filepath.Separator)) || filepath.IsAbs(relReal) {
			return nil, nil, actionConflictError{msg: fmt.Sprintf("upload file %q resolves outside the workspace", raw)}
		}
		if isBlockedUploadRelativePath(relReal) {
			return nil, nil, actionConflictError{msg: fmt.Sprintf("upload file %q resolves to a protected or sensitive path", raw)}
		}
		info, err := os.Stat(realFile)
		if err != nil || !info.Mode().IsRegular() {
			return nil, nil, actionConflictError{msg: fmt.Sprintf("upload path %q must be a regular file", raw)}
		}
		if info.Size() > maxAgentUploadSingleSize {
			return nil, nil, actionConflictError{msg: fmt.Sprintf("upload file %q exceeds 50 MiB limit", raw)}
		}
		totalSize += info.Size()
		if totalSize > maxAgentUploadTotalSize {
			return nil, nil, actionConflictError{msg: "total upload size exceeds 100 MiB limit"}
		}
		absPaths = append(absPaths, realFile)
		relNames = append(relNames, filepath.ToSlash(relReal))
	}
	return absPaths, relNames, nil
}

const findFileInputJS = `((opts)=>{
 let el = null;
 if (opts.refKey) {
  const reg = globalThis[Symbol.for("hoxi.browser.refs.v1")];
  if (reg && reg.has(opts.refKey)) {
   const d = reg.get(opts.refKey).deref();
   if (!d || !d.isConnected) throw new Error("snapshot ref " + opts.refKey + " is stale; call snapshot again");
   el = d;
  }
 }
 if (!el) {
  let root = document;
  const path = Array.isArray(opts.shadowPath) ? opts.shadowPath : [];
  if (path.length) {
   for (const h of path) {
    const host = root.querySelector(h);
    if (!host || !host.shadowRoot) return null;
    root = host.shadowRoot;
   }
   el = root.querySelector(opts.selector);
  } else if (typeof opts.selector === "string" && opts.selector.includes(">>>")) {
   const parts = opts.selector.split(">>>").map(s => s.trim()).filter(Boolean);
   for (let i = 0; i < parts.length - 1; i++) {
    const host = root.querySelector(parts[i]);
    if (!host || !host.shadowRoot) return null;
    root = host.shadowRoot;
   }
   el = root.querySelector(parts[parts.length - 1]);
  } else {
   const deepQuery = (r, sel) => {
    try { const hit = r.querySelector(sel); if (hit) return hit; } catch { return null; }
    const all = r.querySelectorAll ? r.querySelectorAll("*") : [];
    for (let i = 0; i < all.length; i++) {
     if (all[i].shadowRoot) {
      const hit = deepQuery(all[i].shadowRoot, sel);
      if (hit) return hit;
     }
    }
    return null;
   };
   el = deepQuery(document, opts.selector);
  }
 }
 if (!el) return null;
 if (!(el instanceof HTMLInputElement) || (el.type || "").toLowerCase() !== "file") {
  throw new Error("target element is not an <input type=\"file\">");
 }
 if (el.disabled) throw new Error("target file input is disabled");
 if (opts.fileCount > 1 && !el.multiple) throw new Error("target file input does not accept multiple files");
 return el;
})`

func (sc *scope) performUpload(ctx context.Context, worktreeDir string, a Action) (map[string]any, error) {
	if worktreeDir == "" {
		worktreeDir = sc.directory
	}
	absPaths, relNames, err := resolveSafeUploadFiles(worktreeDir, a.Files)
	if err != nil {
		return nil, err
	}

	sel := strings.TrimSpace(a.Selector)
	if sel == "" {
		if sc.workflows == nil {
			return nil, actionConflictError{msg: "no active file chooser; pass selector targeting <input type=\"file\">"}
		}
		wf := sc.workflows.snapshot(sc.tabID)
		if wf.Upload == nil || wf.Upload.node == 0 {
			return nil, actionConflictError{msg: "no active file chooser; pass selector targeting <input type=\"file\"> or click the upload trigger first"}
		}
		if !wf.Upload.Multiple && len(absPaths) > 1 {
			return nil, actionConflictError{msg: "active file chooser does not accept multiple files"}
		}
		if err := sc.withTab(ctx, dom.SetFileInputFiles(absPaths).WithBackendNodeID(wf.Upload.node)); err != nil {
			return nil, err
		}
		sc.workflows.mu.Lock()
		delete(sc.workflows.uploads, sc.tabID)
		sc.workflows.mu.Unlock()
		return map[string]any{"uploadedFiles": relNames}, nil
	}

	target, err := sc.resolveTarget(sc.tabID, sel)
	if err != nil {
		return nil, err
	}
	if target.BackendNodeID != 0 {
		err = sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
			obj, rErr := dom.ResolveNode().WithBackendNodeID(target.BackendNodeID).Do(tctx)
			if rErr != nil || obj == nil || obj.ObjectID == "" {
				return actionConflictError{msg: fmt.Sprintf("file input %s not found or stale; call snapshot again", sel)}
			}
			defer func() { _ = cdpruntime.ReleaseObject(obj.ObjectID).Do(tctx) }()
			const validateFileInputFn = `function(fileCount){
				if (!(this instanceof HTMLInputElement) || (this.type || "").toLowerCase() !== "file") {
					throw new Error("target element is not an <input type=\"file\">");
				}
				if (this.disabled) throw new Error("target file input is disabled");
				if (fileCount > 1 && !this.multiple) throw new Error("target file input does not accept multiple files");
				return true;
			}`
			_, exp, cErr := cdpruntime.CallFunctionOn(validateFileInputFn).
				WithObjectID(obj.ObjectID).
				WithArguments([]*cdpruntime.CallArgument{{Value: mustMarshalJSON(len(absPaths))}}).
				WithReturnByValue(true).
				Do(tctx)
			if cErr != nil {
				return cErr
			}
			if exp != nil {
				return actionConflictError{msg: jsExceptionMessage(exp)}
			}
			return dom.SetFileInputFiles(absPaths).WithBackendNodeID(target.BackendNodeID).Do(tctx)
		}))
		if err != nil {
			return nil, err
		}
		if sc.workflows != nil {
			sc.workflows.mu.Lock()
			delete(sc.workflows.uploads, sc.tabID)
			sc.workflows.mu.Unlock()
		}
		return map[string]any{"uploadedFiles": relNames}, nil
	}

	optsJSON, _ := json.Marshal(map[string]any{
		"refKey":     target.RefKey,
		"selector":   target.Selector,
		"shadowPath": target.ShadowPath,
		"fileCount":  len(absPaths),
	})
	expr := findFileInputJS + "(" + string(optsJSON) + ")"

	err = sc.withTab(ctx, chromedp.ActionFunc(func(tctx context.Context) error {
		params := cdpruntime.Evaluate(expr).WithReturnByValue(false)
		if target.FrameID != "" {
			worldID, wErr := sc.ensureFrameWorld(tctx, target.FrameID)
			if wErr != nil {
				return wErr
			}
			params = params.WithContextID(worldID)
		}
		rem, exp, eErr := params.Do(tctx)
		if eErr != nil {
			return eErr
		}
		if exp != nil {
			msg := exp.Text
			if exp.Exception != nil && exp.Exception.Description != "" {
				msg = exp.Exception.Description
			}
			return actionConflictError{msg: msg}
		}
		if rem == nil || rem.ObjectID == "" || rem.Subtype == cdpruntime.SubtypeNull {
			return actionConflictError{msg: fmt.Sprintf("file input %s not found", sel)}
		}
		defer func() { _ = cdpruntime.ReleaseObject(rem.ObjectID).Do(tctx) }()
		// Chrome's DOM.setFileInputFiles natively dispatches input and change events.
		return dom.SetFileInputFiles(absPaths).WithObjectID(rem.ObjectID).Do(tctx)
	}))
	if err != nil {
		return nil, err
	}
	if sc.workflows != nil {
		sc.workflows.mu.Lock()
		delete(sc.workflows.uploads, sc.tabID)
		sc.workflows.mu.Unlock()
	}
	return map[string]any{"uploadedFiles": relNames}, nil
}

// isBlockedUploadPathExported is used by tests and runner alignment.
func IsBlockedUploadPath(rel string) bool {
	return isBlockedUploadRelativePath(rel)
}
