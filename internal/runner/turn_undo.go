package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode/utf8"
)

const (
	maxTurnUndoFileBytes = 4 << 20 // 4 MiB
	turnUndoMissingTag   = "<missing>"
)

// TurnUndoFilePreview describes one file change planned by a surgical turn undo.
type TurnUndoFilePreview struct {
	Path      string `json:"path"`
	Action    string `json:"action"` // "modify" | "delete" | "restore"
	Additions int    `json:"additions"`
	Deletions int    `json:"deletions"`
	Digest    string `json:"digest"`
}

// TurnUndoConflict describes why a file in the turn cannot be safely undone.
type TurnUndoConflict struct {
	Path   string `json:"path"`
	Code   string `json:"code"` // "content_mismatch" | "ambiguous_match" | "overlap_conflict" | "modified_since_turn" | "unsupported" | "path_escaped" | "binary_or_large" | "diff_too_large"
	Reason string `json:"reason"`
}

// TurnUndoPreview is returned by POST /api/hoxi/sessions/{id}/turn-undo-preview.
type TurnUndoPreview struct {
	SessionID       string                `json:"sessionID"`
	MessageID       string                `json:"messageID"`
	TurnIndex       int                   `json:"turnIndex"`
	CanApply        bool                  `json:"canApply"`
	Files           []TurnUndoFilePreview `json:"files"`
	Conflicts       []TurnUndoConflict    `json:"conflicts"`
	ExpectedDigests map[string]string     `json:"expectedDigests"`
}

type turnUndoOpKind int

const (
	turnUndoOpSnapshot turnUndoOpKind = iota
	turnUndoOpSnippet
	turnUndoOpUnsupported
)

type turnUndoRecordedOp struct {
	relPath     string
	kind        turnUndoOpKind
	changeType  string // "edit" | "add" | "delete"
	before      string
	after       string
	hasBefore   bool
	hasAfter    bool
	oldSnippet  string
	newSnippet  string
	unsupported string
}

type turnUndoFilePlan struct {
	relPath   string
	absPath   string
	action    string // "modify" | "delete" | "restore"
	digest    string
	existed   bool
	origBytes []byte
	origMode  os.FileMode
	nextBytes []byte
	additions int
	deletions int
}

type turnUndoComputedPlan struct {
	preview   TurnUndoPreview
	filePlans []turnUndoFilePlan
}

func sha256HexBytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func computeTurnUndoPlan(rec SessionRecord, messageID string) (*turnUndoComputedPlan, int, string) {
	worktreeDir := strings.TrimSpace(rec.WorktreePath)
	if worktreeDir == "" {
		return nil, http.StatusBadRequest, "session has no worktree directory"
	}
	worktreeReal, err := filepath.EvalSymlinks(worktreeDir)
	if err != nil {
		return nil, http.StatusBadRequest, "session worktree directory is unavailable"
	}
	turnIndex, msgs, found := findLogicalTurnForMessage(rec.Turns, messageID)
	if !found {
		return nil, http.StatusNotFound, "message not found in session"
	}

	ops := extractTurnUndoOps(worktreeDir, msgs)
	preview := TurnUndoPreview{
		SessionID:       rec.ID,
		MessageID:       messageID,
		TurnIndex:       turnIndex,
		Files:           []TurnUndoFilePreview{},
		Conflicts:       []TurnUndoConflict{},
		ExpectedDigests: map[string]string{},
	}
	if len(ops) == 0 {
		preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
			Code:   "unsupported",
			Reason: "this turn has no reversible structured file edits",
		})
		return &turnUndoComputedPlan{preview: preview}, http.StatusOK, ""
	}

	// Group operations per file while preserving order.
	opsByFile := map[string][]turnUndoRecordedOp{}
	fileOrder := make([]string, 0, len(ops))
	for _, op := range ops {
		if _, seen := opsByFile[op.relPath]; !seen {
			fileOrder = append(fileOrder, op.relPath)
		}
		opsByFile[op.relPath] = append(opsByFile[op.relPath], op)
	}
	sort.Strings(fileOrder)

	plans := make([]turnUndoFilePlan, 0, len(fileOrder))
	for _, rel := range fileOrder {
		fileOps := opsByFile[rel]
		absPath, pathErr := resolveContainedUndoPath(worktreeReal, rel)
		if pathErr != nil {
			preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
				Path:   rel,
				Code:   "path_escaped",
				Reason: pathErr.Error(),
			})
			continue
		}

		// Read current disk state.
		var existed bool
		var origBytes []byte
		var origMode os.FileMode = 0o644
		digest := turnUndoMissingTag
		if st, statErr := os.Lstat(absPath); statErr == nil {
			if st.Mode()&os.ModeSymlink != 0 {
				preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
					Path:   rel,
					Code:   "path_escaped",
					Reason: "target is a symlink",
				})
				continue
			}
			if st.IsDir() {
				preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
					Path:   rel,
					Code:   "unsupported",
					Reason: "target is a directory",
				})
				continue
			}
			if st.Size() > maxTurnUndoFileBytes {
				preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
					Path:   rel,
					Code:   "binary_or_large",
					Reason: "file exceeds 4 MiB safety cap for surgical undo",
				})
				continue
			}
			raw, rErr := os.ReadFile(absPath)
			if rErr != nil {
				preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
					Path:   rel,
					Code:   "content_mismatch",
					Reason: "failed to read current file: " + rErr.Error(),
				})
				continue
			}
			if bytes.IndexByte(raw, 0) >= 0 || !utf8.Valid(raw) {
				preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
					Path:   rel,
					Code:   "binary_or_large",
					Reason: "binary or non-UTF-8 file cannot be patched surgically",
				})
				continue
			}
			existed = true
			origBytes = raw
			origMode = st.Mode().Perm()
			digest = sha256HexBytes(raw)
		} else if !os.IsNotExist(statErr) {
			preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
				Path:   rel,
				Code:   "content_mismatch",
				Reason: statErr.Error(),
			})
			continue
		}

		// Replay this file's recorded ops in reverse order.
		curPresent := existed
		curText := string(origBytes)
		failed := false
		for i := len(fileOps) - 1; i >= 0; i-- {
			op := fileOps[i]
			switch op.kind {
			case turnUndoOpUnsupported:
				preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
					Path:   rel,
					Code:   "unsupported",
					Reason: op.unsupported,
				})
				failed = true
			case turnUndoOpSnapshot:
				switch op.changeType {
				case "add":
					if !curPresent {
						// Already removed; nothing to reverse for this step.
						continue
					}
					if curText != op.after {
						preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
							Path:   rel,
							Code:   "modified_since_turn",
							Reason: "file created in this turn was modified later; refusing to delete newer edits",
						})
						failed = true
					} else {
						curPresent = false
						curText = ""
					}
				case "delete":
					if curPresent {
						preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
							Path:   rel,
							Code:   "content_mismatch",
							Reason: "file deleted in this turn now exists again on disk",
						})
						failed = true
					} else {
						curPresent = true
						curText = op.before
					}
				default:
					if !curPresent {
						preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
							Path:   rel,
							Code:   "content_mismatch",
							Reason: "file modified in this turn no longer exists on disk",
						})
						failed = true
						break
					}
					nextText, code, rErr := reverseApplySnapshotEdit(curText, op.before, op.after)
					if rErr != nil {
						preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
							Path:   rel,
							Code:   code,
							Reason: rErr.Error(),
						})
						failed = true
					} else {
						curText = nextText
					}
				}
			case turnUndoOpSnippet:
				if !curPresent {
					preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
						Path:   rel,
						Code:   "content_mismatch",
						Reason: "file edited in this turn no longer exists on disk",
					})
					failed = true
					break
				}
				nextText, code, rErr := reverseApplySnippetEdit(curText, op.oldSnippet, op.newSnippet)
				if rErr != nil {
					preview.Conflicts = append(preview.Conflicts, TurnUndoConflict{
						Path:   rel,
						Code:   code,
						Reason: rErr.Error(),
					})
					failed = true
				} else {
					curText = nextText
				}
			}
			if failed {
				break
			}
		}
		if failed {
			continue
		}

		// Skip no-op files (disk already equals the reversed result).
		if curPresent == existed && (!curPresent || curText == string(origBytes)) {
			continue
		}

		action := "modify"
		if existed && !curPresent {
			action = "delete"
		} else if !existed && curPresent {
			action = "restore"
		}

		adds, dels := 0, 0
		if existed && !curPresent {
			dels = len(splitLinesExact(string(origBytes)))
		} else if !existed && curPresent {
			adds = len(splitLinesExact(curText))
		} else {
			if _, a, d, dErr := extractDiffHunks(string(origBytes), curText, 0); dErr == nil {
				adds, dels = a, d
			} else {
				// Fallback line-delta count when edit distance exceeds Myers cap.
				origLines := splitLinesExact(string(origBytes))
				nextLines := splitLinesExact(curText)
				prefix := 0
				for prefix < len(origLines) && prefix < len(nextLines) && origLines[prefix] == nextLines[prefix] {
					prefix++
				}
				suffix := 0
				for suffix < len(origLines)-prefix && suffix < len(nextLines)-prefix &&
					origLines[len(origLines)-1-suffix] == nextLines[len(nextLines)-1-suffix] {
					suffix++
				}
				dels = len(origLines) - prefix - suffix
				adds = len(nextLines) - prefix - suffix
			}
		}

		preview.ExpectedDigests[rel] = digest
		preview.Files = append(preview.Files, TurnUndoFilePreview{
			Path:      rel,
			Action:    action,
			Additions: adds,
			Deletions: dels,
			Digest:    digest,
		})
		plans = append(plans, turnUndoFilePlan{
			relPath:   rel,
			absPath:   absPath,
			action:    action,
			digest:    digest,
			existed:   existed,
			origBytes: origBytes,
			origMode:  origMode,
			nextBytes: []byte(curText),
			additions: adds,
			deletions: dels,
		})
	}

	preview.CanApply = len(preview.Conflicts) == 0 && len(preview.Files) > 0
	return &turnUndoComputedPlan{preview: preview, filePlans: plans}, http.StatusOK, ""
}

func writeFileAtomicMode(absPath string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(absPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".hoxi-undo-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if mode == 0 {
		mode = 0o644
	}
	if err := tmp.Chmod(mode); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, absPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// applyTurnUndoPlans writes every planned file change atomically; if any write
// or delete fails midway, every already-modified file is restored from its
// in-memory pre-apply snapshot.
func applyTurnUndoPlans(plans []turnUndoFilePlan) error {
	applied := make([]turnUndoFilePlan, 0, len(plans))
	rollback := func() {
		for i := len(applied) - 1; i >= 0; i-- {
			p := applied[i]
			if p.existed {
				_ = writeFileAtomicMode(p.absPath, p.origBytes, p.origMode)
			} else {
				_ = os.Remove(p.absPath)
			}
		}
	}
	for _, p := range plans {
		var err error
		switch p.action {
		case "delete":
			err = os.Remove(p.absPath)
		case "modify", "restore":
			err = writeFileAtomicMode(p.absPath, p.nextBytes, p.origMode)
		default:
			err = fmt.Errorf("unknown undo action %q", p.action)
		}
		if err != nil {
			rollback()
			return fmt.Errorf("failed to undo %s: %w", p.relPath, err)
		}
		applied = append(applied, p)
	}
	return nil
}

func (s *Service) handleSessionTurnUndoPreview(w http.ResponseWriter, r *http.Request, sessionID string) {
	if isRemoteApprovalSource(requestApprovalSource(r)) {
		writeJSONError(w, http.StatusForbidden, "surgical turn undo is desktop-only")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		MessageID string `json:"messageID"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&body); err != nil || strings.TrimSpace(body.MessageID) == "" {
		writeJSONError(w, http.StatusBadRequest, "messageID is required")
		return
	}
	body.MessageID = strings.TrimSpace(body.MessageID)

	unlock := s.turnMu.lock(sessionID)
	defer unlock()

	rec, ok := s.store.Get(sessionID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}
	if rec.Subagent {
		writeJSONError(w, http.StatusConflict, errSubagentSessionReadOnly.Error())
		return
	}
	if directory := strings.TrimSpace(r.URL.Query().Get("directory")); directory != "" &&
		normalizeComparePath(directory) != normalizeComparePath(rec.WorktreePath) &&
		normalizeComparePath(directory) != normalizeComparePath(rec.ProjectDir) {
		writeJSONError(w, http.StatusConflict, "session directory does not match its binding")
		return
	}
	if s.isSessionBusy(sessionID) {
		writeJSONError(w, http.StatusConflict, "cannot undo turn files while the session is running")
		return
	}

	plan, status, errMsg := computeTurnUndoPlan(rec, body.MessageID)
	if errMsg != "" {
		writeJSONError(w, status, errMsg)
		return
	}
	writeJSON(w, http.StatusOK, plan.preview)
}

func (s *Service) handleSessionTurnUndo(w http.ResponseWriter, r *http.Request, sessionID string) {
	if isRemoteApprovalSource(requestApprovalSource(r)) {
		writeJSONError(w, http.StatusForbidden, "surgical turn undo is desktop-only")
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, "POST required")
		return
	}
	var body struct {
		MessageID       string            `json:"messageID"`
		ExpectedDigests map[string]string `json:"expectedDigests"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 256<<10)).Decode(&body); err != nil || strings.TrimSpace(body.MessageID) == "" {
		writeJSONError(w, http.StatusBadRequest, "messageID is required")
		return
	}
	body.MessageID = strings.TrimSpace(body.MessageID)
	if len(body.ExpectedDigests) == 0 {
		writeJSONError(w, http.StatusBadRequest, "expectedDigests from turn-undo-preview is required")
		return
	}

	unlock := s.turnMu.lock(sessionID)
	defer unlock()

	rec, ok := s.store.Get(sessionID)
	if !ok {
		writeJSONError(w, http.StatusNotFound, "session not found")
		return
	}
	if rec.Subagent {
		writeJSONError(w, http.StatusConflict, errSubagentSessionReadOnly.Error())
		return
	}
	if directory := strings.TrimSpace(r.URL.Query().Get("directory")); directory != "" &&
		normalizeComparePath(directory) != normalizeComparePath(rec.WorktreePath) &&
		normalizeComparePath(directory) != normalizeComparePath(rec.ProjectDir) {
		writeJSONError(w, http.StatusConflict, "session directory does not match its binding")
		return
	}
	if s.isSessionBusy(sessionID) {
		writeJSONError(w, http.StatusConflict, "cannot undo turn files while the session is running")
		return
	}

	plan, status, errMsg := computeTurnUndoPlan(rec, body.MessageID)
	if errMsg != "" {
		writeJSONError(w, status, errMsg)
		return
	}
	if !plan.preview.CanApply {
		writeJSON(w, http.StatusConflict, map[string]interface{}{
			"error":     "turn undo has conflicts and cannot be applied",
			"conflicts": plan.preview.Conflicts,
			"preview":   plan.preview,
		})
		return
	}
	if len(plan.preview.ExpectedDigests) != len(body.ExpectedDigests) {
		writeJSON(w, http.StatusConflict, map[string]interface{}{
			"error":   "workspace files changed since preview; refresh preview and try again",
			"stale":   true,
			"preview": plan.preview,
		})
		return
	}
	for rel, curDigest := range plan.preview.ExpectedDigests {
		if body.ExpectedDigests[rel] != curDigest {
			writeJSON(w, http.StatusConflict, map[string]interface{}{
				"error":   fmt.Sprintf("file %s changed since preview; refresh preview and try again", rel),
				"stale":   true,
				"preview": plan.preview,
			})
			return
		}
	}

	if err := applyTurnUndoPlans(plan.filePlans); err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}

	info := s.sessionInfo(rec)
	s.broadcast(sessionID, SSEEvent{
		Type:       "session.updated",
		Properties: map[string]interface{}{"info": info},
	})
	writeJSON(w, http.StatusOK, map[string]interface{}{
		"applied":   true,
		"sessionID": sessionID,
		"messageID": body.MessageID,
		"turnIndex": plan.preview.TurnIndex,
		"files":     plan.preview.Files,
	})
}
