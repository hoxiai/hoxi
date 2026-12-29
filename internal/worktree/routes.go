package worktree

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
)

func (m *worktreeManager) RegisterRoutes(mux *http.ServeMux) {
	m.registerRoutes(mux)
}

func RunGit(workDir string, args ...string) (string, error) {
	return runGit(workDir, args...)
}

func RunGitContext(ctx context.Context, workDir string, args ...string) (string, error) {
	return runGitContext(ctx, workDir, args...)
}

func RunGitRaw(workDir string, args ...string) (string, error) {
	return runGitRaw(workDir, args...)
}

func RunGitRawContext(ctx context.Context, workDir string, args ...string) (string, error) {
	return runGitRawContext(ctx, workDir, args...)
}

func ParseBranchFromPorcelainHeader(headerLine string) string {
	return parseBranchFromPorcelainHeader(headerLine)
}

func (m *worktreeManager) registerRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/hoxi/worktree/create", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID string `json:"sessionID"`
			Directory string `json:"directory"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		meta, err := m.scoped(body.Directory, body.SessionID).Create(body.SessionID)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, meta)
	})

	mux.HandleFunc("/api/hoxi/worktree/status", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		sessionID := q.Get("sessionID")
		dir := q.Get("directory")
		if !m.checkSessionDirectory(w, sessionID, dir) {
			return
		}
		scoped := m.scoped(dir, sessionID)
		st, err := scoped.StatusWithExtraDirs(sessionID, q["extraDir"])
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		if q.Get("mergeReview") == "true" {
			review, ahead := scoped.describeMerge(st)
			writeJSON(w, http.StatusOK, struct {
				worktreeStatus
				Review *mergeReview `json:"mergeReview"`
				Ahead  int          `json:"mergeAhead"`
			}{st, review, ahead})
			return
		}
		writeJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("/api/hoxi/worktree/diff", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		sessionID := q.Get("sessionID")
		dir := q.Get("directory")
		if !m.checkSessionDirectory(w, sessionID, dir) {
			return
		}
		scoped := m.scoped(dir, sessionID)
		if file := strings.TrimSpace(q.Get("file")); file != "" {
			diff, err := scoped.DiffFileWithExtraDirs(sessionID, file, q["extraDir"])
			if err != nil {
				writeJSONError(w, http.StatusBadRequest, err.Error())
				return
			}
			writeJSON(w, http.StatusOK, diff)
			return
		}
		diffs, err := scoped.DiffWithExtraDirs(sessionID, q["extraDir"])
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, diffs)
	})

	mux.HandleFunc("/api/hoxi/worktree/apply", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID string       `json:"sessionID"`
			Mode      string       `json:"mode"`
			Message   string       `json:"message"`
			Directory string       `json:"directory"`
			Review    *mergeReview `json:"mergeReview"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		dir := firstNonEmpty(body.Directory, r.URL.Query().Get("directory"))
		if !m.checkSessionDirectory(w, body.SessionID, body.Directory, r.URL.Query().Get("directory")) {
			return
		}
		if body.Review != nil && (body.Mode != "merge" || !body.Review.valid()) {
			writeJSONError(w, http.StatusBadRequest, "invalid merge review")
			return
		}
		if err := m.scoped(dir, body.SessionID).applyWithReview(body.SessionID, body.Mode, body.Message, body.Review); err != nil {
			if errors.Is(err, errMergeReviewChanged) {
				writeCodedJSONError(w, http.StatusConflict, "merge_review_changed", err.Error())
				return
			}
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hoxi/worktree/sync", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID string `json:"sessionID"`
			Directory string `json:"directory"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !m.checkSessionDirectory(w, body.SessionID, body.Directory, r.URL.Query().Get("directory")) {
			return
		}
		dir := firstNonEmpty(body.Directory, r.URL.Query().Get("directory"))
		st, err := m.scoped(dir, body.SessionID).SyncWithBase(body.SessionID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("/api/hoxi/worktree/revert-file", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID string `json:"sessionID"`
			File      string `json:"file"`
			Directory string `json:"directory"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !m.checkSessionDirectory(w, body.SessionID, body.Directory, r.URL.Query().Get("directory")) {
			return
		}
		dir := firstNonEmpty(body.Directory, r.URL.Query().Get("directory"))
		if err := m.scoped(dir, body.SessionID).RevertFile(body.SessionID, body.File); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	mux.HandleFunc("/api/hoxi/worktree/commit", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID       string         `json:"sessionID"`
			Message         string         `json:"message"`
			Push            bool           `json:"push"`
			Directory       string         `json:"directory"`
			SessionDiffs    *[]SessionDiff `json:"sessionDiffs"`
			Files           *[]string      `json:"files"`
			ClientRequestID string         `json:"clientRequestId"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		clientReqID := strings.TrimSpace(body.ClientRequestID)
		if clientReqID == "" {
			clientReqID = strings.TrimSpace(r.Header.Get("X-Idempotency-Key"))
		}
		var res CommitAndPushResult
		var err error
		binding, known, bindErr := m.BindingForSession(body.SessionID)
		if bindErr != nil {
			writeJSONError(w, http.StatusForbidden, bindErr.Error())
			return
		}
		// ParseQuery reports malformed selectors that URL.Query would drop.
		query, queryErr := url.ParseQuery(r.URL.RawQuery)
		if queryErr != nil || len(query["directory"]) > 1 {
			writeJSONError(w, http.StatusBadRequest, "invalid directory query")
			return
		}
		selected := ""
		selectors := []string{}
		if body.Directory != "" {
			selectors = append(selectors, body.Directory)
		}
		if values, present := query["directory"]; present {
			selectors = append(selectors, values[0])
		}
		for _, selector := range selectors {
			canonical, resolveErr := bindingFromDirectory(strings.TrimSpace(selector))
			if !filepath.IsAbs(strings.TrimSpace(selector)) || resolveErr != nil {
				writeJSONError(w, http.StatusBadRequest, "invalid session directory selector")
				return
			}
			if known && canonical.Directory != binding.Directory {
				writeJSONError(w, http.StatusForbidden, "session directory does not match its sandbox")
				return
			}
			if selected != "" && selected != canonical.Directory {
				writeJSONError(w, http.StatusBadRequest, "conflicting session directory selectors")
				return
			}
			selected = canonical.Directory
		}
		if known {
			selected = binding.Directory
		}
		targetMgr := m.scoped(selected, body.SessionID)
		workDir := targetMgr.resolveWorkDir(body.SessionID)
		commitRepoDir := workDir
		ledger := targetMgr.commitLedger()
		var scope string
		var preHead string
		if ledger != nil {
			scope = CommitRequestScope(body.SessionID, workDir)
			unlockScope := targetMgr.lockCommitScope(scope)
			defer unlockScope()

			if body.SessionDiffs == nil && body.Files != nil {
				if resolvedRoot, _, resolveErr := resolveSelectiveCommitTargetReadOnly(workDir, *body.Files); resolveErr == nil && resolvedRoot != "" {
					commitRepoDir = resolvedRoot
				}
			}

			var digestFiles []string
			if body.Files != nil {
				digestFiles = *body.Files
			}
			digest := CommitRequestDigestWithFiles(scope, body.Message, body.Push, body.SessionDiffs, digestFiles, body.Files != nil)
			preHead = ObserveGitHead(commitRepoDir)
			dec := ledger.AdmitCommit(scope, strings.TrimSpace(body.SessionID), clientReqID, digest, map[string]string{
				"workDir": commitRepoDir,
				"preHead": preHead,
			})
			switch dec.State {
			case CommitAdmissionDone:
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.Header().Set("X-Hoxi-Deduplicated", "true")
				status := dec.HTTPStatus
				if status <= 0 {
					status = http.StatusOK
				}
				w.WriteHeader(status)
				_, _ = w.Write(injectCommitDeduplicated(dec.ResponseBody))
				return
			case CommitAdmissionNew:
				// Only explicit durable admission may start the Git mutation.
			default:
				status := dec.HTTPStatus
				if status <= 0 {
					status = http.StatusConflict
				}
				writeCodedJSONError(w, status, dec.ErrorCode, dec.ErrorMessage)
				return
			}
		}
		if body.SessionDiffs != nil {
			res, err = targetMgr.CommitSessionChanges(body.SessionID, body.Message, body.Push, *body.SessionDiffs)
		} else if body.Files != nil {
			res, err = targetMgr.CommitAndPushWorktreeFiles(body.SessionID, body.Message, body.Push, *body.Files)
		} else {
			res, err = targetMgr.CommitAndPushWorktree(body.SessionID, body.Message, body.Push)
		}
		if err != nil {
			if clientReqID != "" && ledger != nil {
				postHead := ObserveGitHead(commitRepoDir)
				if res.Commit != "" || (postHead != "" && postHead != preHead) {
					ledger.MarkCommitUnknown(scope, clientReqID, err.Error())
				} else {
					ledger.AbortUncommittedCommit(scope, clientReqID)
				}
			}
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if clientReqID != "" {
			res.ClientRequestID = clientReqID
		}
		if clientReqID != "" && ledger != nil {
			if rawResp, mErr := json.Marshal(res); mErr == nil {
				ledger.CompleteCommit(scope, clientReqID, http.StatusOK, append(rawResp, '\n'))
			}
		}
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("/api/hoxi/worktree/push", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID string `json:"sessionID"`
			Directory string `json:"directory"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if !m.checkSessionDirectory(w, body.SessionID, body.Directory, r.URL.Query().Get("directory")) {
			return
		}
		dir := firstNonEmpty(body.Directory, r.URL.Query().Get("directory"))
		res, err := m.scoped(dir, body.SessionID).PushWorktree(body.SessionID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("/api/hoxi/worktree/branches", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		res, err := m.ForDirectory(r.URL.Query().Get("directory")).ListBranches()
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, res)
	})

	mux.HandleFunc("/api/hoxi/worktree/checkout", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Branch    string `json:"branch"`
			Create    bool   `json:"create"`
			Directory string `json:"directory"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		st, err := m.ForDirectory(body.Directory).CheckoutBranch(body.Branch, body.Create)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("/api/hoxi/worktree/rename-branch", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID string `json:"sessionID"`
			NewBranch string `json:"newBranch"`
			Directory string `json:"directory"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !m.checkSessionDirectory(w, body.SessionID, body.Directory, r.URL.Query().Get("directory")) {
			return
		}
		dir := firstNonEmpty(body.Directory, r.URL.Query().Get("directory"))
		br, err := m.scoped(dir, body.SessionID).RenameBranch(body.SessionID, body.NewBranch)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "branch": br})
	})

	mux.HandleFunc("/api/hoxi/worktree/prune-sandboxes", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			ExcludeSessionID string `json:"excludeSessionID"`
			Directory        string `json:"directory"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		removed, err := m.ForDirectory(body.Directory).PruneSandboxes(body.ExcludeSessionID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removedCount": removed})
	})

	mux.HandleFunc("/api/hoxi/worktree/setup-retry", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID string `json:"sessionID"`
			Directory string `json:"directory"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if !m.checkSessionDirectory(w, body.SessionID, body.Directory, r.URL.Query().Get("directory")) {
			return
		}
		dir := firstNonEmpty(body.Directory, r.URL.Query().Get("directory"))
		st, err := m.scoped(dir, body.SessionID).RetrySetup(body.SessionID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("/api/hoxi/worktree/verify-status", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		q := r.URL.Query()
		sessionID := q.Get("sessionID")
		dir := q.Get("directory")
		if !m.checkSessionDirectory(w, sessionID, dir) {
			return
		}
		st, err := m.scoped(dir, sessionID).VerifyStatus(sessionID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("/api/hoxi/worktree/verify-config", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Directory   string `json:"directory"`
			RunCommand  string `json:"runCommand"`
			TestCommand string `json:"testCommand"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		dir := firstNonEmpty(body.Directory, r.URL.Query().Get("directory"))
		cfg, err := m.ForDirectory(dir).SaveVerifyConfig(WorktreeVerifyConfig{
			RunCommand:  body.RunCommand,
			TestCommand: body.TestCommand,
		})
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, cfg)
	})

	mux.HandleFunc("/api/hoxi/worktree/verify-run", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID string `json:"sessionID"`
			Directory string `json:"directory"`
			Kind      string `json:"kind"`
			Command   string `json:"command"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		if !m.checkSessionDirectory(w, body.SessionID, body.Directory, r.URL.Query().Get("directory")) {
			return
		}
		dir := firstNonEmpty(body.Directory, r.URL.Query().Get("directory"))
		st, err := m.scoped(dir, body.SessionID).StartVerify(body.SessionID, body.Kind, body.Command)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("/api/hoxi/worktree/verify-stop", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			SessionID string `json:"sessionID"`
			Directory string `json:"directory"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if !m.checkSessionDirectory(w, body.SessionID, body.Directory, r.URL.Query().Get("directory")) {
			return
		}
		dir := firstNonEmpty(body.Directory, r.URL.Query().Get("directory"))
		st, err := m.scoped(dir, body.SessionID).StopVerify(body.SessionID)
		if err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, st)
	})

	mux.HandleFunc("/api/hoxi/worktree/review", m.handleReviewDiff)

	mux.HandleFunc("/api/hoxi/worktree/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodDelete {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		sessionID := strings.TrimPrefix(r.URL.Path, "/api/hoxi/worktree/")
		dir := r.URL.Query().Get("directory")
		if !m.checkSessionDirectory(w, sessionID, dir) {
			return
		}
		force := r.URL.Query().Get("force") == "true"
		keepBranch := r.URL.Query().Get("keepBranch") == "true"
		if err := m.scoped(dir, sessionID).RemoveWithOptions(sessionID, force, keepBranch); err != nil {
			writeJSONError(w, http.StatusBadRequest, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})
}

func (m *worktreeManager) checkSessionDirectory(w http.ResponseWriter, sessionID string, dirs ...string) bool {
	if len(dirs) == 0 {
		if !m.sessionAllowsDirectory(sessionID, "") {
			writeJSONError(w, http.StatusForbidden, "session directory does not match its sandbox")
			return false
		}
		return true
	}
	for _, dir := range dirs {
		if !m.sessionAllowsDirectory(sessionID, dir) {
			writeJSONError(w, http.StatusForbidden, "session directory does not match its sandbox")
			return false
		}
	}
	return true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func writeCodedJSONError(w http.ResponseWriter, status int, code, msg string) {
	if strings.TrimSpace(code) == "" {
		writeJSONError(w, status, msg)
		return
	}
	writeJSON(w, status, map[string]any{"error": msg, "code": code})
}
