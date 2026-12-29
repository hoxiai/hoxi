package shellpolicy

import (
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

var (
	hookReadTools = map[string]bool{
		"read_file":                     true,
		"read_many_files":               true,
		"view_file":                     true,
		"view_file_outline":             true,
		"view_code_item":                true,
		"list_dir":                      true,
		"list_directory":                true,
		"find_by_name":                  true,
		"grep_search":                   true,
		"search_file_content":           true,
		"read_resource":                 true,
		"list_resources":                true,
		"read_browser_page":             true,
		"browser_get_dom":               true,
		"browser_get_network_request":   true,
		"browser_list_network_requests": true,
		"list_browser_pages":            true,
		"capture_browser_console_logs":  true,
		"capture_browser_screenshot":    true,
		"list_permissions":              true,
		"list_plugin_accounts":          true,
		"search_marketplace":            true,
		"command_status":                true,
		"wait":                          true,
		"wait_5_seconds":                true,
	}
	hookEditTools = map[string]bool{
		"edit_file":                  true,
		"multi_edit":                 true,
		"write_to_file":              true,
		"write_file":                 true,
		"replace":                    true,
		"replace_file_content":       true,
		"multi_replace_file_content": true,
		"sed_file":                   true,
		"notebook_edit":              true,
	}
	protectedWorktreeDirs = map[string]bool{
		".git":      true,
		".agents":   true,
		".opencode": true,
		".claude":   true,
		".hoxi":     true,
		".envrc":    true,
	}
)

func isReadOnlyTaskControlCall(name string, args map[string]interface{}) bool {
	if len(args) == 0 {
		return false
	}
	raw := strings.TrimSpace(firstString(args["Action"], args["action"]))
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		if unquoted, err := strconv.Unquote(raw); err == nil {
			raw = strings.TrimSpace(unquoted)
		}
	}
	act := strings.ToLower(raw)
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "manage_task":
		return act == "status" || act == "list"
	case "manage_subagents":
		return act == "list"
	}
	return false
}

var hookToolPathKeyLower = func() map[string]bool {
	m := make(map[string]bool, len(toolArgPathKeys)+1)
	for _, k := range toolArgPathKeys {
		m[strings.ToLower(strings.TrimSpace(k))] = true
	}
	m["target"] = true
	return m
}()

func unquoteHookPathValue(raw string) string {
	raw = strings.TrimSpace(raw)
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		if unquoted, err := strconv.Unquote(raw); err == nil {
			raw = strings.TrimSpace(unquoted)
		}
	}
	return raw
}

func rawHookToolPath(args map[string]interface{}) string {
	raw := firstString(args["Path"], args["AbsolutePath"], args["absolute_path"], args["TargetFile"],
		args["target_file"], args["file_path"], args["filePath"], args["filepath"], args["File"],
		args["file"], args["path"], args[" target"], args["target"], args["DirectoryPath"], args["directory_path"],
		args["dir_path"], args["dirPath"], args["SearchPath"], args["search_path"], args["SearchDirectory"],
		args["search_directory"], args["Directory"], args["directory"],
		args["NotebookPath"], args["notebook_path"])
	if raw == "" {
		if multi := stringList(args["paths"]); len(multi) > 0 {
			raw = multi[0]
		}
	}
	if raw == "" {
		if all := allHookToolPaths(args); len(all) > 0 {
			return all[0]
		}
		return ""
	}
	return unquoteHookPathValue(raw)
}

// isEditSnippetTargetKey reports whether args carries Antigravity edit_file's
// {Path, Target, Replacement} text-replacement schema, where Target is the old
// code snippet rather than a file path. Requires tool == "edit_file", a single
// string Target key, a separate recognized path key, and Replacement (which may
// be empty when deleting text). All other tools and malformed payloads continue
// treating target as a path key so secondary path keys cannot smuggle a
// protected target.
func isEditSnippetTargetKey(tool string, args map[string]interface{}) bool {
	if !strings.EqualFold(strings.TrimSpace(tool), "edit_file") || len(args) == 0 {
		return false
	}
	hasPath := false
	hasReplacement := false
	targetKeys := 0
	targetIsString := false
	for k, v := range args {
		lk := strings.ToLower(strings.TrimSpace(k))
		switch {
		case lk == "target":
			targetKeys++
			_, targetIsString = v.(string)
		case lk == "replacement":
			hasReplacement = true
		case hookToolPathKeyLower[lk]:
			if len(stringList(v)) > 0 {
				hasPath = true
			}
		}
	}
	return hasPath && hasReplacement && targetKeys == 1 && targetIsString
}

// allHookToolPaths extracts every path value from args across all recognized
// path keys matched case-insensitively (mirroring Go's encoding/json struct
// binding), so mixed-case keys (e.g. `pAtH`) or secondary path keys (e.g.
// `Path` alongside `filePath`) cannot bypass read/write permission gates.
func allHookToolPaths(args map[string]interface{}) []string {
	return allHookToolPathsForTool("", args)
}

func allHookToolPathsForTool(tool string, args map[string]interface{}) []string {
	if len(args) == 0 {
		return nil
	}
	skipTarget := isEditSnippetTargetKey(tool, args)
	keys := make([]string, 0, len(args))
	for k := range args {
		lk := strings.ToLower(strings.TrimSpace(k))
		if skipTarget && lk == "target" {
			continue
		}
		if hookToolPathKeyLower[lk] {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	sort.Strings(keys)
	var out []string
	seen := make(map[string]bool)
	for _, k := range keys {
		for _, v := range stringList(args[k]) {
			u := unquoteHookPathValue(v)
			if u != "" && !seen[u] {
				seen[u] = true
				out = append(out, u)
			}
		}
	}
	return out
}

func stripWorktreePrefix(slash string) string {
	if wsRel, ok := stripWorkAppWorkspacePrefix(slash); ok {
		slash = wsRel
	}
	const marker = "/.hoxi/worktrees/"
	if idx := strings.LastIndex(slash, marker); idx != -1 {
		rest := slash[idx+len(marker):]
		if nextSlash := strings.IndexByte(rest, '/'); nextSlash != -1 {
			return rest[nextSlash+1:]
		}
		return ""
	}
	const relMarker = ".hoxi/worktrees/"
	if strings.HasPrefix(slash, relMarker) {
		rest := slash[len(relMarker):]
		if nextSlash := strings.IndexByte(rest, '/'); nextSlash != -1 {
			return rest[nextSlash+1:]
		}
		return ""
	}
	return slash
}

func isProtectedRelPath(rel string) bool {
	if isGlobalHoxiHomePath(rel) {
		return true
	}
	rawSlash := strings.ToLower(filepath.ToSlash(filepath.Clean(rel)))
	slash := stripWorktreePrefix(rawSlash)
	if slash == "." || slash == "" {
		return false
	}
	hasSubstTraversal := strings.Contains(rel, "..") && (strings.Contains(rel, "$(") || strings.Contains(rel, "_dirname_") || strings.Contains(rel, "_hoxi_dirname_"))
	if (!hasSubstTraversal && isRoutineAttachmentSubpath(slash)) || isProjectHoxiScratchPath(rel) {
		return false
	}
	if slash == "hoxi.json" || strings.HasSuffix(slash, "/hoxi.json") ||
		slash == ".vscode/settings.json" || strings.HasSuffix(slash, "/.vscode/settings.json") ||
		slash == ".gemini/settings.json" || strings.HasSuffix(slash, "/.gemini/settings.json") ||
		slash == ".gemini/config/hooks.json" || strings.HasSuffix(slash, "/.gemini/config/hooks.json") {
		return true
	}
	for _, part := range strings.Split(slash, "/") {
		if protectedWorktreeDirs[part] {
			return true
		}
	}
	return false
}

func isProtectedWorktreePath(base, target string) bool {
	cleanBase := filepath.Clean(strings.TrimSpace(base))
	cleanTarget := filepath.Clean(strings.TrimSpace(target))
	if OutsideWorkWorkspace(base, target) || isGlobalHoxiHomePath(cleanTarget) {
		return true
	}
	if isWindowsDriveAbs(cleanBase) && isWindowsDriveAbs(cleanTarget) {
		if rel, ok := windowsRelPath(cleanBase, cleanTarget); ok && isProtectedRelPath(rel) {
			return true
		}
	} else if rel, err := filepath.Rel(cleanBase, cleanTarget); err == nil && isProtectedRelPath(rel) {
		return true
	}
	realBase, okBase := resolvePathWithSymlinks(base, 0)
	realTarget, okTarget := resolvePathWithSymlinks(target, 0)
	if !okBase || !okTarget || OutsideWorkWorkspace(realBase, realTarget) || isGlobalHoxiHomePath(realTarget) {
		return true
	}
	if isWindowsDriveAbs(realBase) && isWindowsDriveAbs(realTarget) {
		rel, ok := windowsRelPath(realBase, realTarget)
		return !ok || isProtectedRelPath(rel)
	}
	rel, err := filepath.Rel(realBase, realTarget)
	return err != nil || isProtectedRelPath(rel)
}

func hasDotDotSegment(p string) bool {
	for _, seg := range strings.FieldsFunc(p, func(r rune) bool { return r == '/' || r == '\\' }) {
		if seg == ".." {
			return true
		}
	}
	return false
}

// resolveDotDotPathWithSymlinks walks an absolute path segment-by-segment,
// resolving symlinks before applying ".." so symlink_dir/.. follows POSIX
// kernel semantics rather than collapsing lexically before EvalSymlinks.
func resolveDotDotPathWithSymlinks(raw string, depth int) (string, bool) {
	if depth > 40 {
		return "", false
	}
	if !filepath.IsAbs(raw) {
		return resolvePathWithSymlinks(filepath.Clean(raw), depth+1)
	}
	vol := filepath.VolumeName(raw)
	rest := strings.TrimPrefix(raw, vol)
	cur := vol + string(filepath.Separator)
	parts := strings.FieldsFunc(rest, func(r rune) bool { return r == '/' || r == '\\' })
	for i, seg := range parts {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			cur = filepath.Dir(cur)
			continue
		}
		next := filepath.Join(cur, seg)
		info, err := os.Lstat(next)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				link, err := os.Readlink(next)
				if err != nil {
					return "", false
				}
				if !filepath.IsAbs(link) {
					link = filepath.Join(cur, link)
				}
				joined := link
				for _, rem := range parts[i+1:] {
					if rem != "" {
						joined += string(filepath.Separator) + rem
					}
				}
				return resolvePathWithSymlinks(joined, depth+1)
			}
		} else if !os.IsNotExist(err) {
			return "", false
		}
		cur = next
	}
	return cur, true
}

func resolvePathWithSymlinks(p string, depth int) (string, bool) {
	if depth > 40 {
		return "", false
	}
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", false
	}
	if hasDotDotSegment(trimmed) && filepath.IsAbs(trimmed) {
		return resolveDotDotPathWithSymlinks(trimmed, depth)
	}
	p = filepath.Clean(trimmed)
	if p == "" {
		return "", false
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return real, true
	}
	suffix := ""
	for cur := p; ; {
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(real, suffix), true
		}
		info, err := os.Lstat(cur)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				link, err := os.Readlink(cur)
				if err != nil {
					return "", false
				}
				if !filepath.IsAbs(link) {
					link = filepath.Join(filepath.Dir(cur), link)
				}
				return resolvePathWithSymlinks(filepath.Join(link, suffix), depth+1)
			}
		} else if !os.IsNotExist(err) {
			return "", false
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p, true
		}
		suffix = filepath.Join(filepath.Base(cur), suffix)
		cur = parent
	}
}

func pathWithin(base, target string) bool {
	if strings.TrimSpace(base) == "" || strings.TrimSpace(target) == "" {
		return false
	}
	if isWindowsDriveAbs(base) != isWindowsDriveAbs(target) {
		return false
	}
	if filepath.IsAbs(base) != filepath.IsAbs(target) && isAbsOrRootedPath(base) && isAbsOrRootedPath(target) {
		return false
	}
	realBase, ok := resolvePathWithSymlinks(base, 0)
	if !ok {
		return false
	}
	realTarget, ok := resolvePathWithSymlinks(target, 0)
	if !ok {
		return false
	}
	if isWindowsDriveAbs(realBase) && isWindowsDriveAbs(realTarget) {
		return slashPathWithin(realBase, realTarget)
	}
	rel, err := filepath.Rel(realBase, realTarget)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}
