package runner

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// decodeNativePermissionArgs parses tool input JSON into a map while rejecting
// duplicate or Unicode case-folded conflicting top-level keys (e.g. "action"
// alongside "Action"). Go's encoding/json struct decoding matches field names
// case-insensitively with last-key-wins, so accepting colliding keys here would
// let a tool call pass a safe lowercase key to the permission gate while
// delivering a different mixed-case key to the downstream struct decoder.
func decodeNativePermissionArgs(raw json.RawMessage) (map[string]interface{}, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return map[string]interface{}{}, nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	tok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("invalid tool arguments JSON: %w", err)
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return nil, fmt.Errorf("tool arguments must be a JSON object")
	}
	seenKeys := make([]string, 0, 8)
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return nil, fmt.Errorf("invalid tool argument key: %w", err)
		}
		key, ok := keyTok.(string)
		if !ok {
			return nil, fmt.Errorf("invalid tool argument key")
		}
		for _, prev := range seenKeys {
			if strings.EqualFold(prev, key) {
				return nil, fmt.Errorf("ambiguous duplicate tool argument key %q", key)
			}
		}
		seenKeys = append(seenKeys, key)
		var discard json.RawMessage
		if err := dec.Decode(&discard); err != nil {
			return nil, fmt.Errorf("invalid tool argument value for %q: %w", key, err)
		}
	}
	endTok, err := dec.Token()
	if err != nil {
		return nil, fmt.Errorf("invalid tool arguments JSON: %w", err)
	}
	if endDelim, ok := endTok.(json.Delim); !ok || endDelim != '}' {
		return nil, fmt.Errorf("invalid tool arguments JSON")
	}
	if extra, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("unexpected trailing token %v in tool arguments JSON", extra)
	}

	var args map[string]interface{}
	if err := json.Unmarshal(trimmed, &args); err != nil {
		return nil, fmt.Errorf("invalid tool arguments JSON: %w", err)
	}
	if args == nil {
		args = map[string]interface{}{}
	}
	return args, nil
}

// foldedArg looks up a top-level argument key case-insensitively (mirroring
// Go's encoding/json struct binding). Callers must have validated collision
// freedom via decodeNativePermissionArgs.
func foldedArg(args map[string]interface{}, name string) (interface{}, bool) {
	if len(args) == 0 {
		return nil, false
	}
	if val, ok := args[name]; ok {
		return val, true
	}
	for k, v := range args {
		if strings.EqualFold(k, name) {
			return v, true
		}
	}
	return nil, false
}

func foldedStringArg(args map[string]interface{}, names ...string) string {
	for _, name := range names {
		if raw, ok := foldedArg(args, name); ok {
			if s := firstString(raw); s != "" {
				return s
			}
		}
	}
	return ""
}

func extractNativePatchTargets(worktree string, args map[string]interface{}) []string {
	raw := foldedStringArg(args, "patch", "diff")
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var out []string
	for _, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		var rel string
		switch {
		case strings.HasPrefix(trimmed, "*** Add File:"):
			rel = strings.TrimSpace(strings.TrimPrefix(trimmed, "*** Add File:"))
		case strings.HasPrefix(trimmed, "*** Update File:"):
			rel = strings.TrimSpace(strings.TrimPrefix(trimmed, "*** Update File:"))
		case strings.HasPrefix(trimmed, "*** Delete File:"):
			rel = strings.TrimSpace(strings.TrimPrefix(trimmed, "*** Delete File:"))
		case strings.HasPrefix(trimmed, "*** Move to:"):
			rel = strings.TrimSpace(strings.TrimPrefix(trimmed, "*** Move to:"))
		case strings.HasPrefix(trimmed, "+++ ") && trimmed != "+++ /dev/null":
			cand := strings.TrimSpace(strings.TrimPrefix(trimmed, "+++ "))
			if idx := strings.IndexByte(cand, '\t'); idx >= 0 {
				cand = strings.TrimSpace(cand[:idx])
			}
			cand = strings.TrimPrefix(strings.TrimPrefix(cand, "b/"), "a/")
			rel = cand
		}
		if rel == "" {
			continue
		}
		resolved := resolveHookToolPath(worktree, map[string]interface{}{"path": rel})
		if resolved == "" {
			return nil
		}
		out = append(out, resolved)
	}
	return out
}

func (s *Service) nativeImageCallAutoAllowed(rec SessionRecord, args map[string]interface{}) bool {
	if strings.TrimSpace(rec.WorktreePath) == "" {
		return false
	}
	rawInputs, _ := foldedArg(args, "inputPaths")
	for _, inPath := range stringList(rawInputs) {
		resolvedIn := resolveHookToolPath(rec.WorktreePath, map[string]interface{}{"path": inPath})
		if resolvedIn == "" || !pathWithin(rec.WorktreePath, resolvedIn) ||
			isProtectedWorktreePath(rec.WorktreePath, resolvedIn) ||
			isSecretFilePath(resolvedIn) || isSensitiveExternalReadPath(resolvedIn) {
			return false
		}
	}
	outPath := strings.TrimSpace(foldedStringArg(args, "outputPath"))
	if outPath == "" {
		return s.ApprovalPolicy().Mode != ApprovalModeManual
	}
	resolvedOut := resolveHookToolPath(rec.WorktreePath, map[string]interface{}{"path": outPath})
	if resolvedOut == "" || !pathWithin(rec.WorktreePath, resolvedOut) ||
		isProtectedWorktreePath(rec.WorktreePath, resolvedOut) || isSecretFilePath(resolvedOut) {
		return false
	}
	return s.policyApprovesWorktreeEdit(rec, resolvedOut)
}
