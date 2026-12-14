package runner

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// findLogicalTurnForMessage returns the 1-based logical turn index and all
// MessageTurns belonging to the logical turn containing messageID.
func findLogicalTurnForMessage(turns []MessageTurn, messageID string) (int, []MessageTurn, bool) {
	var groups [][]MessageTurn
	var current []MessageTurn
	for _, mt := range turns {
		if strings.EqualFold(strings.TrimSpace(mt.Info.Role), "user") {
			if len(current) > 0 {
				groups = append(groups, current)
			}
			current = []MessageTurn{mt}
			continue
		}
		current = append(current, mt)
	}
	if len(current) > 0 {
		groups = append(groups, current)
	}
	for i, grp := range groups {
		for _, mt := range grp {
			if mt.Info.ID == messageID {
				return i + 1, grp, true
			}
		}
	}
	return 0, nil, false
}

func stringValueOK(m map[string]interface{}, keys ...string) (string, bool) {
	if m == nil {
		return "", false
	}
	for _, k := range keys {
		if raw, exists := m[k]; exists {
			if s, ok := raw.(string); ok {
				return s, true
			}
		}
	}
	return "", false
}

func boolValue(m map[string]interface{}, keys ...string) bool {
	if m == nil {
		return false
	}
	for _, k := range keys {
		if b, ok := m[k].(bool); ok && b {
			return true
		}
	}
	return false
}

func extractTurnUndoOps(worktreePath string, msgs []MessageTurn) []turnUndoRecordedOp {
	var ops []turnUndoRecordedOp
	for _, msg := range msgs {
		for _, part := range msg.Parts {
			if part.Type != "tool" || part.State == nil {
				continue
			}
			st := strings.ToLower(strings.TrimSpace(part.State.Status))
			if st != "" && st != "completed" {
				continue
			}
			toolLower := strings.ToLower(strings.TrimSpace(part.Tool))
			meta := part.State.Metadata
			input := part.State.Input

			if toolLower == "bash" {
				for _, f := range stringList(meta["checkpointFiles"]) {
					if rel := normalizeWorktreeRelPath(worktreePath, f); rel != "" {
						ops = append(ops, turnUndoRecordedOp{
							relPath:     rel,
							kind:        turnUndoOpUnsupported,
							unsupported: "file was modified by a shell command in this turn and cannot be reversed surgically",
						})
					}
				}
				continue
			}
			if !editToolNames[toolLower] {
				continue
			}

			// 1. Multi-file metadata (`metadata.files`, e.g. apply_patch)
			if rawFiles, ok := meta["files"].([]interface{}); ok && len(rawFiles) > 0 {
				for _, rf := range rawFiles {
					fm, ok := rf.(map[string]interface{})
					if !ok {
						continue
					}
					rawPath := firstString(fm["relativePath"], fm["filePath"], fm["file"], fm["path"])
					rel := normalizeWorktreeRelPath(worktreePath, rawPath)
					if rel == "" {
						continue
					}
					itemType := strings.ToLower(strings.TrimSpace(firstString(fm["type"], fm["status"])))
					if itemType == "move" || strings.TrimSpace(firstString(fm["movePath"])) != "" {
						ops = append(ops, turnUndoRecordedOp{
							relPath:     rel,
							kind:        turnUndoOpUnsupported,
							unsupported: "file move/rename cannot be reversed surgically without full revert",
						})
						continue
					}
					before, hasBefore := stringValueOK(fm, "before")
					after, hasAfter := stringValueOK(fm, "after")
					ct := "edit"
					if itemType == "add" || itemType == "added" {
						ct = "add"
					} else if itemType == "delete" || itemType == "deleted" {
						ct = "delete"
					}
					validSnapshot := (ct == "edit" && hasBefore && hasAfter) ||
						(ct == "add" && hasAfter) ||
						(ct == "delete" && hasBefore)
					if !validSnapshot {
						ops = append(ops, turnUndoRecordedOp{
							relPath:     rel,
							kind:        turnUndoOpUnsupported,
							unsupported: "tool did not record complete before/after file snapshots for surgical undo",
						})
						continue
					}
					ops = append(ops, turnUndoRecordedOp{
						relPath:    rel,
						kind:       turnUndoOpSnapshot,
						changeType: ct,
						before:     before,
						after:      after,
						hasBefore:  hasBefore,
						hasAfter:   hasAfter,
					})
				}
				continue
			}

			// 2. Single-file metadata (`metadata.filediff`)
			var primaryRaw string
			for _, k := range editTargetKeys {
				if v := firstString(input[k]); v != "" {
					primaryRaw = v
					break
				}
			}
			if diffMap, ok := meta["filediff"].(map[string]interface{}); ok {
				if p := firstString(diffMap["file"], diffMap["path"], diffMap["filePath"]); p != "" {
					primaryRaw = p
				}
				rel := normalizeWorktreeRelPath(worktreePath, primaryRaw)
				if rel != "" {
					before, hasBefore := stringValueOK(diffMap, "before")
					after, hasAfter := stringValueOK(diffMap, "after")
					status := strings.ToLower(strings.TrimSpace(firstString(diffMap["status"], diffMap["type"])))
					if hasBefore && hasAfter {
						ct := "edit"
						if status == "added" || status == "add" {
							ct = "add"
						} else if status == "deleted" || status == "delete" {
							ct = "delete"
						}
						ops = append(ops, turnUndoRecordedOp{
							relPath:    rel,
							kind:       turnUndoOpSnapshot,
							changeType: ct,
							before:     before,
							after:      after,
							hasBefore:  true,
							hasAfter:   true,
						})
						continue
					}
				}
			}

			rel := normalizeWorktreeRelPath(worktreePath, primaryRaw)
			if rel == "" {
				continue
			}

			// 3. Snippet edits (`edits` / `ReplacementChunks` / `oldString` -> `newString`)
			if rawChunks := extractEditChunkList(input); len(rawChunks) > 0 {
				if boolValue(input, "replaceAll", "replace_all") {
					ops = append(ops, turnUndoRecordedOp{
						relPath:     rel,
						kind:        turnUndoOpUnsupported,
						unsupported: "replace-all edits cannot be reversed safely without full snapshots",
					})
					continue
				}
				for _, ch := range rawChunks {
					oldS, hasOld := stringValueOK(ch, "TargetContent", "targetContent", "oldString", "old_string")
					newS, hasNew := stringValueOK(ch, "ReplacementContent", "replacementContent", "newString", "new_string")
					if hasOld && hasNew {
						ops = append(ops, turnUndoRecordedOp{
							relPath:    rel,
							kind:       turnUndoOpSnippet,
							oldSnippet: oldS,
							newSnippet: newS,
						})
					} else {
						ops = append(ops, turnUndoRecordedOp{
							relPath:     rel,
							kind:        turnUndoOpUnsupported,
							unsupported: "incomplete multi-edit chunk cannot be reversed safely",
						})
					}
				}
				continue
			}

			oldS, hasOld := stringValueOK(input, "oldString", "old_string", "TargetContent", "targetContent", "Target")
			newS, hasNew := stringValueOK(input, "newString", "new_string", "ReplacementContent", "replacementContent", "Replacement")
			if hasOld && hasNew {
				if boolValue(input, "replaceAll", "replace_all") {
					ops = append(ops, turnUndoRecordedOp{
						relPath:     rel,
						kind:        turnUndoOpUnsupported,
						unsupported: "replace-all edits cannot be reversed safely without full snapshots",
					})
					continue
				}
				ops = append(ops, turnUndoRecordedOp{
					relPath:    rel,
					kind:       turnUndoOpSnippet,
					oldSnippet: oldS,
					newSnippet: newS,
				})
				continue
			}

			// 4. Write without before snapshot — fail closed rather than guessing whether the file existed.
			ops = append(ops, turnUndoRecordedOp{
				relPath:     rel,
				kind:        turnUndoOpUnsupported,
				unsupported: "full-file write without a recorded pre-edit snapshot cannot be undone surgically",
			})
		}
	}
	return ops
}

func extractEditChunkList(input map[string]interface{}) []map[string]interface{} {
	if input == nil {
		return nil
	}
	for _, key := range []string{"ReplacementChunks", "edits"} {
		raw, ok := input[key].([]interface{})
		if !ok || len(raw) == 0 {
			continue
		}
		out := make([]map[string]interface{}, 0, len(raw))
		for _, item := range raw {
			if m, ok := item.(map[string]interface{}); ok {
				out = append(out, m)
			}
		}
		if len(out) > 0 {
			return out
		}
	}
	return nil
}

func resolveContainedUndoPath(worktreeReal, rel string) (string, error) {
	cleaned := filepath.ToSlash(filepath.Clean(rel))
	if cleaned == "" || cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", errors.New("path escapes worktree root")
	}
	if cleaned == ".git" || strings.HasPrefix(cleaned, ".git/") {
		return "", errors.New("refusing to modify .git internals")
	}
	abs := filepath.Join(worktreeReal, filepath.FromSlash(cleaned))
	if !pathWithin(worktreeReal, abs) {
		return "", errors.New("path escapes worktree root")
	}
	// Verify symlinks on the target (if present) and nearest existing ancestor.
	cur := abs
	for {
		info, err := os.Lstat(cur)
		if err == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				return "", errors.New("refusing to follow symlink during surgical turn undo")
			}
			resolved, rErr := filepath.EvalSymlinks(cur)
			if rErr != nil || !pathWithin(worktreeReal, resolved) {
				return "", errors.New("resolved path escapes worktree root")
			}
			break
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	return abs, nil
}
