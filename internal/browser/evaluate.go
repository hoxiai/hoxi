package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/page"
	cdpruntime "github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

const (
	defaultEvaluateTimeout  = 15 * time.Second
	minEvaluateTimeout      = 100 * time.Millisecond
	maxEvaluateTimeout      = 25 * time.Second
	evaluateStateReserve    = 3 * time.Second
	defaultEvaluateMaxChars = 65536
	maxEvaluateSaveToBytes  = 16 << 20 // 16 MiB
	evaluatePreviewRunes    = 500
	hoxiEvalWorldName       = "hoxi_browser_eval"
)

// FrameInfo describes a live frame in the active tab's CDP FrameTree.
type FrameInfo struct {
	FrameID string `json:"frameId"`
	URL     string `json:"url"`
	Host    string `json:"host,omitempty"`
	Name    string `json:"name,omitempty"`
	Label   string `json:"label,omitempty"`
	IsMain  bool   `json:"isMain,omitempty"`
}

type frameNotFoundError struct {
	Query  string
	Frames []FrameInfo
}

func (e frameNotFoundError) Error() string {
	b, _ := json.Marshal(e.Frames)
	return fmt.Sprintf("frame %q did not match any live frame; available frames: %s", e.Query, string(b))
}

// frameContextTracker tracks each frame's default (main-world) CDP
// ExecutionContextID for a single tab so evaluate(frame=...) can inspect both
// DOM and page JS globals in cross-origin iframes without falling back unless
// the context has not been observed yet or was destroyed.
type frameContextTracker struct {
	mu         sync.Mutex
	byFrame    map[cdp.FrameID]cdpruntime.ExecutionContextID
	frameByCtx map[cdpruntime.ExecutionContextID]cdp.FrameID
}

func newFrameContextTracker() *frameContextTracker {
	return &frameContextTracker{
		byFrame:    make(map[cdp.FrameID]cdpruntime.ExecutionContextID),
		frameByCtx: make(map[cdpruntime.ExecutionContextID]cdp.FrameID),
	}
}

func (t *frameContextTracker) receive(raw any) {
	if t == nil {
		return
	}
	switch ev := raw.(type) {
	case *cdpruntime.EventExecutionContextCreated:
		if ev == nil || ev.Context == nil || ev.Context.ID == 0 || len(ev.Context.AuxData) == 0 {
			return
		}
		var aux struct {
			IsDefault bool   `json:"isDefault"`
			FrameID   string `json:"frameId"`
		}
		if json.Unmarshal(ev.Context.AuxData, &aux) != nil || !aux.IsDefault || strings.TrimSpace(aux.FrameID) == "" {
			return
		}
		fid := cdp.FrameID(strings.TrimSpace(aux.FrameID))
		t.mu.Lock()
		if oldID, ok := t.byFrame[fid]; ok {
			delete(t.frameByCtx, oldID)
		}
		t.byFrame[fid] = ev.Context.ID
		t.frameByCtx[ev.Context.ID] = fid
		t.mu.Unlock()
	case *cdpruntime.EventExecutionContextDestroyed:
		if ev == nil || ev.ExecutionContextID == 0 {
			return
		}
		t.mu.Lock()
		if fid, ok := t.frameByCtx[ev.ExecutionContextID]; ok {
			delete(t.frameByCtx, ev.ExecutionContextID)
			if t.byFrame[fid] == ev.ExecutionContextID {
				delete(t.byFrame, fid)
			}
		}
		t.mu.Unlock()
	case *cdpruntime.EventExecutionContextsCleared:
		t.mu.Lock()
		clear(t.byFrame)
		clear(t.frameByCtx)
		t.mu.Unlock()
	}
}

func (t *frameContextTracker) mainContext(frameID cdp.FrameID) (cdpruntime.ExecutionContextID, bool) {
	if t == nil || frameID == "" {
		return 0, false
	}
	t.mu.Lock()
	id, ok := t.byFrame[frameID]
	t.mu.Unlock()
	return id, ok && id != 0
}

func frameHostFromURL(rawURL string) (host, hostPort string) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || u == nil {
		return "", ""
	}
	if !strings.EqualFold(u.Scheme, "http") && !strings.EqualFold(u.Scheme, "https") {
		return "", ""
	}
	return strings.ToLower(strings.TrimSpace(u.Hostname())), strings.ToLower(strings.TrimSpace(u.Host))
}

func collectLiveFrames(ctx context.Context) ([]FrameInfo, error) {
	tree, err := page.GetFrameTree().Do(ctx)
	if err != nil {
		return nil, err
	}
	if tree == nil || tree.Frame == nil {
		return nil, nil
	}
	var out []FrameInfo
	seen := make(map[string]bool)
	addFrame := func(f *cdp.Frame, isMain bool, childIdx int) {
		if f == nil || f.ID == "" {
			return
		}
		id := string(f.ID)
		if seen[id] {
			return
		}
		u := strings.TrimSpace(f.URL)
		if !isMain && u != "" && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") && u != "about:blank" && u != "about:srcdoc" {
			return
		}
		seen[id] = true
		host, _ := frameHostFromURL(u)
		label := "main"
		if !isMain {
			label = frameOriginLabel(u, f.Name, childIdx)
		}
		out = append(out, FrameInfo{
			FrameID: id,
			URL:     u,
			Host:    host,
			Name:    strings.TrimSpace(f.Name),
			Label:   label,
			IsMain:  isMain,
		})
	}
	addFrame(tree.Frame, true, 0)
	childIdx := 0
	var walk func(nodes []*page.FrameTree)
	walk = func(nodes []*page.FrameTree) {
		for _, node := range nodes {
			if node == nil || node.Frame == nil {
				continue
			}
			childIdx++
			addFrame(node.Frame, false, childIdx)
			if len(node.ChildFrames) > 0 {
				walk(node.ChildFrames)
			}
		}
	}
	walk(tree.ChildFrames)
	return out, nil
}

// matchFrameTarget matches a user-supplied frame selector against live frames.
// Supports exact frameId, snapshot label ("iframe:<host>" / "iframe:<name>" /
// "iframe#N"), hostname/host:port, frame name, or URL substring.
func matchFrameTarget(frames []FrameInfo, rawQuery string) (FrameInfo, bool) {
	q := strings.TrimSpace(rawQuery)
	if q == "" || len(frames) == 0 {
		return FrameInfo{}, false
	}
	qLower := strings.ToLower(q)

	// 1. Exact frameId match across all frames.
	for _, f := range frames {
		if f.FrameID == q {
			return f, true
		}
	}
	// 2. Exact snapshot label match (e.g. "iframe:air.1688.com", "iframe#1").
	for _, f := range frames {
		if f.Label != "" && strings.EqualFold(f.Label, q) {
			return f, true
		}
	}

	// 3. Explicit "iframe:<target>" prefix matches child frames only.
	if strings.HasPrefix(qLower, "iframe:") {
		target := strings.TrimSpace(qLower[len("iframe:"):])
		if target == "" {
			return FrameInfo{}, false
		}
		for _, f := range frames {
			if f.IsMain {
				continue
			}
			host, hostPort := frameHostFromURL(f.URL)
			if strings.EqualFold(f.Name, target) || hostPort == target || host == target {
				return f, true
			}
		}
		for _, f := range frames {
			if f.IsMain {
				continue
			}
			if strings.Contains(strings.ToLower(f.URL), target) || strings.Contains(strings.ToLower(f.Host), target) {
				return f, true
			}
		}
		return FrameInfo{}, false
	}

	// 4. Bare host / name / URL substring: prefer child frames before main frame.
	ordered := make([]FrameInfo, 0, len(frames))
	for _, f := range frames {
		if !f.IsMain {
			ordered = append(ordered, f)
		}
	}
	for _, f := range frames {
		if f.IsMain {
			ordered = append(ordered, f)
		}
	}
	for _, f := range ordered {
		host, hostPort := frameHostFromURL(f.URL)
		if (f.Name != "" && strings.EqualFold(f.Name, q)) ||
			(hostPort != "" && hostPort == qLower) ||
			(host != "" && host == qLower) {
			return f, true
		}
	}
	for _, f := range ordered {
		if f.URL != "" && strings.Contains(strings.ToLower(f.URL), qLower) {
			return f, true
		}
	}
	return FrameInfo{}, false
}

func isStaleContextCDPError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "cannot find context with specified id") ||
		strings.Contains(msg, "execution context was destroyed") ||
		strings.Contains(msg, "no execution context")
}

func decodeEvaluateRemoteString(rem *cdpruntime.RemoteObject, exp *cdpruntime.ExceptionDetails, err error) (string, error) {
	if err != nil {
		return "", err
	}
	if exp != nil {
		return "", errors.New(jsExceptionMessage(exp))
	}
	if rem == nil || len(rem.Value) == 0 {
		return "undefined", nil
	}
	var out string
	if uErr := json.Unmarshal(rem.Value, &out); uErr == nil {
		return out, nil
	}
	return string(rem.Value), nil
}

func (sc *scope) evalWrappedInChildFrame(
	tctx context.Context,
	target FrameInfo,
	wrapped string,
	timeoutMillis int64,
) (string, error) {
	fid := cdp.FrameID(target.FrameID)

	// 1. Prefer the frame's tracked main-world execution context so expressions
	// can inspect both DOM and page globals (e.g. window.__INITIAL_STATE__).
	if sc.frameContexts != nil {
		if tracker := sc.frameContexts[sc.tabID]; tracker != nil {
			if ctxID, ok := tracker.mainContext(fid); ok {
				rem, exp, err := cdpruntime.Evaluate(wrapped).
					WithContextID(ctxID).
					WithAwaitPromise(true).
					WithReturnByValue(true).
					WithTimeout(cdpruntime.TimeDelta(timeoutMillis)).
					Do(tctx)
				if err == nil || !isStaleContextCDPError(err) {
					if err == nil {
						return decodeEvaluateRemoteString(rem, exp, nil)
					}
				}
			}
		}
	}

	// 2. Fallback to Page.createIsolatedWorld for same-process cross-origin frames
	// whose main-world context predated listener attachment.
	if worldID, wErr := page.CreateIsolatedWorld(fid).WithWorldName(hoxiEvalWorldName).Do(tctx); wErr == nil && worldID != 0 {
		rem, exp, err := cdpruntime.Evaluate(wrapped).
			WithContextID(worldID).
			WithAwaitPromise(true).
			WithReturnByValue(true).
			WithTimeout(cdpruntime.TimeDelta(timeoutMillis)).
			Do(tctx)
		return decodeEvaluateRemoteString(rem, exp, err)
	}

	// 3. OOPIF fallback: cross-site iframes run in a separate CDP target whose
	// TargetID matches the FrameID. Attach briefly to evaluate in its main world.
	if sc.browser != nil {
		if infos, tErr := chromedp.Targets(tctx); tErr == nil {
			for _, info := range infos {
				if info == nil || info.Type != "iframe" {
					continue
				}
				if string(info.TargetID) != target.FrameID &&
					(target.URL == "" || !strings.EqualFold(strings.TrimSpace(info.URL), target.URL)) {
					continue
				}
				frameCtx, cancel := chromedp.NewContext(sc.browser, chromedp.WithTargetID(info.TargetID))
				opCtx, opCancel := context.WithCancel(frameCtx)
				stop := context.AfterFunc(tctx, opCancel)
				var res string
				evalErr := chromedp.Run(opCtx, chromedp.Evaluate(wrapped, &res, func(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams {
					return p.WithAwaitPromise(true).WithTimeout(cdpruntime.TimeDelta(timeoutMillis))
				}))
				stop()
				opCancel()
				cancel()
				return res, evalErr
			}
		}
	}

	return "", actionConflictError{msg: fmt.Sprintf("unable to access execution context for frame %q (%s)", target.FrameID, target.URL)}
}

func buildEvaluateWrappedJS(exprText string, timeoutMillis int64, saveTo bool) string {
	if saveTo {
		return fmt.Sprintf(
			`(async()=>{let tid;const timer=new Promise((_,rej)=>{tid=setTimeout(()=>rej(new Error("evaluate timed out after %dms")),%d)});try{const v=await Promise.race([Promise.resolve().then(()=>(0,eval)(%q)),timer]);const s=typeof v==="string"?v:JSON.stringify(v);const out=s===undefined?"undefined":s;if(out.length>%d)throw new Error("evaluate result exceeds %d byte saveTo limit");return out}finally{clearTimeout(tid)}})()`,
			timeoutMillis,
			timeoutMillis,
			exprText,
			maxEvaluateSaveToBytes,
			maxEvaluateSaveToBytes,
		)
	}
	return fmt.Sprintf(
		`(async()=>{let tid;const timer=new Promise((_,rej)=>{tid=setTimeout(()=>rej(new Error("evaluate timed out after %dms")),%d)});try{const v=await Promise.race([Promise.resolve().then(()=>(0,eval)(%q)),timer]);const s=JSON.stringify(v);return (s===undefined?"undefined":s).slice(0,%d)}finally{clearTimeout(tid)}})()`,
		timeoutMillis,
		timeoutMillis,
		exprText,
		defaultEvaluateMaxChars,
	)
}

func (sc *scope) performEvaluate(ctx context.Context, exprText string, timeoutMs int) (map[string]any, error) {
	return sc.performEvaluateAction(ctx, sc.directory, Action{
		Action:    "evaluate",
		Text:      exprText,
		TimeoutMs: timeoutMs,
	})
}

func (sc *scope) performEvaluateAction(ctx context.Context, callerDir string, a Action) (map[string]any, error) {
	if sc.workflows != nil && sc.tabID != "" {
		if wf := sc.workflows.snapshot(sc.tabID); wf.Dialog != nil {
			return nil, actionConflictError{
				msg: fmt.Sprintf("page has an open JavaScript %s dialog (%q); handle it with action='dialog' before calling evaluate", wf.Dialog.Type, wf.Dialog.Message),
			}
		}
	}

	saveTo := strings.TrimSpace(a.SaveTo)
	worktreeDir := strings.TrimSpace(callerDir)
	if worktreeDir == "" {
		worktreeDir = strings.TrimSpace(sc.directory)
	}
	if saveTo != "" {
		// Validate target path before executing any page JavaScript so path
		// traversal / symlink escapes fail fast without running side effects.
		if _, _, err := resolveSafeEvaluateSavePath(worktreeDir, saveTo); err != nil {
			return nil, err
		}
	}

	evalTimeout := defaultEvaluateTimeout
	if a.TimeoutMs > 0 {
		evalTimeout = time.Duration(a.TimeoutMs) * time.Millisecond
		if evalTimeout < minEvaluateTimeout {
			evalTimeout = minEvaluateTimeout
		}
		if evalTimeout > maxEvaluateTimeout {
			evalTimeout = maxEvaluateTimeout
		}
	}
	if deadline, ok := ctx.Deadline(); ok {
		if rem := time.Until(deadline) - evaluateStateReserve; rem > 0 && rem < evalTimeout {
			if rem < minEvaluateTimeout {
				rem = minEvaluateTimeout
			}
			evalTimeout = rem
		}
	}
	timeoutMillis := evalTimeout.Milliseconds()
	wrapped := buildEvaluateWrappedJS(a.Text, timeoutMillis, saveTo != "")

	var (
		result   string
		frameURL string
		frameID  string
	)
	frameQuery := strings.TrimSpace(a.Frame)
	evalCtx, cancel := context.WithTimeout(ctx, evalTimeout+2*time.Second)
	defer cancel()

	err := sc.withTab(evalCtx, chromedp.ActionFunc(func(tctx context.Context) error {
		if frameQuery == "" {
			if frames, fErr := collectLiveFrames(tctx); fErr == nil && len(frames) > 0 {
				frameURL = frames[0].URL
			}
			return chromedp.Evaluate(wrapped, &result, func(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams {
				return p.WithAwaitPromise(true).WithTimeout(cdpruntime.TimeDelta(timeoutMillis))
			}).Do(tctx)
		}
		frames, fErr := collectLiveFrames(tctx)
		if fErr != nil {
			return fErr
		}
		matched, ok := matchFrameTarget(frames, frameQuery)
		if !ok {
			return frameNotFoundError{Query: frameQuery, Frames: frames}
		}
		frameURL = matched.URL
		frameID = matched.FrameID
		if matched.IsMain {
			return chromedp.Evaluate(wrapped, &result, func(p *cdpruntime.EvaluateParams) *cdpruntime.EvaluateParams {
				return p.WithAwaitPromise(true).WithTimeout(cdpruntime.TimeDelta(timeoutMillis))
			}).Do(tctx)
		}
		var evalErr error
		result, evalErr = sc.evalWrappedInChildFrame(tctx, matched, wrapped, timeoutMillis)
		return evalErr
	}))
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return nil, actionConflictError{
				msg: fmt.Sprintf("evaluate timed out after %dms (page main thread or pending promise did not settle)", timeoutMillis),
			}
		}
		return nil, err
	}

	if saveTo != "" {
		return finalizeEvaluateSaveTo(worktreeDir, saveTo, result, frameURL, frameID)
	}

	out := map[string]any{"result": result}
	if frameURL != "" {
		out["frameUrl"] = frameURL
	}
	if frameID != "" {
		out["frameId"] = frameID
	}
	return out, nil
}

// resolveSafeEvaluateSavePath validates that rawSaveTo is a workspace-relative
// path strictly inside <worktreeDir>/.hoxi/tmp/ with no ".." traversal,
// symlink escape, or non-regular target file.
func resolveSafeEvaluateSavePath(worktreeDir, rawSaveTo string) (absPath, relSlash string, err error) {
	root := strings.TrimSpace(worktreeDir)
	if root == "" || !filepath.IsAbs(root) {
		return "", "", actionConflictError{msg: "valid workspace directory is required for evaluate saveTo"}
	}
	realRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
	if err != nil {
		return "", "", actionConflictError{msg: "workspace directory does not exist"}
	}
	rootInfo, err := os.Stat(realRoot)
	if err != nil || !rootInfo.IsDir() {
		return "", "", actionConflictError{msg: "workspace directory is invalid"}
	}

	p := strings.TrimSpace(rawSaveTo)
	if p == "" || len(p) > 512 {
		return "", "", actionConflictError{msg: "saveTo must be a non-empty workspace-relative path under .hoxi/tmp/"}
	}
	for _, r := range p {
		if r < 0x20 || r == 0x7f {
			return "", "", actionConflictError{msg: "saveTo contains invalid control characters"}
		}
	}
	if filepath.IsAbs(p) || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "\\") || strings.HasPrefix(p, "~") || (len(p) >= 2 && p[1] == ':') {
		return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q must be a relative path under .hoxi/tmp/", rawSaveTo)}
	}
	slashRaw := strings.ReplaceAll(p, "\\", "/")
	for _, seg := range strings.Split(slashRaw, "/") {
		if seg == ".." {
			return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q must not contain '..' traversal", rawSaveTo)}
		}
	}
	cleaned := path.Clean(slashRaw)
	if !strings.HasPrefix(cleaned, ".hoxi/tmp/") {
		return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q must be inside .hoxi/tmp/", rawSaveTo)}
	}
	insideTmp := strings.TrimPrefix(cleaned, ".hoxi/tmp/")
	if insideTmp == "" || insideTmp == "." || insideTmp == ".." || strings.HasPrefix(insideTmp, "../") {
		return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q must specify a file inside .hoxi/tmp/", rawSaveTo)}
	}
	parts := strings.Split(cleaned, "/")
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q is invalid", rawSaveTo)}
		}
	}

	// Verify no existing ancestor or target component is a symlink or wrong type.
	cur := realRoot
	for i, seg := range parts {
		cur = filepath.Join(cur, seg)
		isLeaf := i == len(parts)-1
		info, lErr := os.Lstat(cur)
		if lErr != nil {
			if errors.Is(lErr, os.ErrNotExist) {
				continue
			}
			return "", "", actionConflictError{msg: fmt.Sprintf("cannot inspect saveTo path %q: %v", rawSaveTo, lErr)}
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q traverses or targets a symlink, which is forbidden", rawSaveTo)}
		}
		if isLeaf {
			if !info.Mode().IsRegular() {
				return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q must target a regular file", rawSaveTo)}
			}
		} else if !info.IsDir() {
			return "", "", actionConflictError{msg: fmt.Sprintf("saveTo parent path for %q is not a directory", rawSaveTo)}
		}
	}

	targetAbs := filepath.Join(realRoot, filepath.FromSlash(cleaned))
	tmpRoot := filepath.Join(realRoot, ".hoxi", "tmp")
	relToTmp, err := filepath.Rel(tmpRoot, targetAbs)
	if err != nil || relToTmp == "." || relToTmp == ".." || strings.HasPrefix(relToTmp, ".."+string(filepath.Separator)) || filepath.IsAbs(relToTmp) {
		return "", "", actionConflictError{msg: fmt.Sprintf("saveTo path %q escapes .hoxi/tmp/", rawSaveTo)}
	}
	return targetAbs, cleaned, nil
}

func writeEvaluateSaveFile(worktreeDir, rawSaveTo string, data []byte) (string, error) {
	if len(data) > maxEvaluateSaveToBytes {
		return "", actionConflictError{msg: fmt.Sprintf("evaluate result exceeds %d byte saveTo limit", maxEvaluateSaveToBytes)}
	}
	absPath, relSlash, err := resolveSafeEvaluateSavePath(worktreeDir, rawSaveTo)
	if err != nil {
		return "", err
	}
	realRoot, err := filepath.EvalSymlinks(filepath.Clean(strings.TrimSpace(worktreeDir)))
	if err != nil {
		return "", actionConflictError{msg: "workspace directory does not exist"}
	}
	parts := strings.Split(relSlash, "/")
	cur := realRoot
	for i := 0; i < len(parts)-1; i++ {
		cur = filepath.Join(cur, parts[i])
		info, lErr := os.Lstat(cur)
		if lErr != nil {
			if errors.Is(lErr, os.ErrNotExist) {
				if mkErr := os.Mkdir(cur, 0o755); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
					return "", mkErr
				}
				info, lErr = os.Lstat(cur)
			}
			if lErr != nil {
				return "", lErr
			}
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", actionConflictError{msg: fmt.Sprintf("saveTo path %q traverses a non-directory or symlink", rawSaveTo)}
		}
	}

	parentDir := filepath.Dir(absPath)
	realTmpRoot, err := filepath.EvalSymlinks(filepath.Join(realRoot, ".hoxi", "tmp"))
	if err != nil {
		return "", err
	}
	realParent, err := filepath.EvalSymlinks(parentDir)
	if err != nil {
		return "", err
	}
	relParent, err := filepath.Rel(realTmpRoot, realParent)
	if err != nil || relParent == ".." || strings.HasPrefix(relParent, ".."+string(filepath.Separator)) || filepath.IsAbs(relParent) {
		return "", actionConflictError{msg: fmt.Sprintf("saveTo path %q resolves outside .hoxi/tmp/", rawSaveTo)}
	}

	tmpFile, err := os.CreateTemp(realParent, ".hoxi-eval-*.tmp")
	if err != nil {
		return "", err
	}
	tmpPath := tmpFile.Name()
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Close(); err != nil {
		return "", err
	}
	// Re-verify the target path did not become a symlink before rename.
	if info, lErr := os.Lstat(absPath); lErr == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", actionConflictError{msg: fmt.Sprintf("saveTo path %q targets a symlink or non-regular file", rawSaveTo)}
		}
	} else if !errors.Is(lErr, os.ErrNotExist) {
		return "", lErr
	}
	if err := os.Rename(tmpPath, absPath); err != nil {
		return "", err
	}
	cleanupTmp = false
	return relSlash, nil
}

func finalizeEvaluateSaveTo(worktreeDir, saveTo, result, frameURL, frameID string) (map[string]any, error) {
	data := []byte(result)
	savedRel, err := writeEvaluateSaveFile(worktreeDir, saveTo, data)
	if err != nil {
		return nil, err
	}
	out := map[string]any{
		"ok":      true,
		"savedTo": savedRel,
		"bytes":   len(data),
		"preview": buildEvaluatePreview(result, evaluatePreviewRunes),
	}
	if arrCount, isArr := jsonArrayItemCount(data); isArr {
		out["itemCount"] = arrCount
	}
	if frameURL != "" {
		out["frameUrl"] = frameURL
	}
	if frameID != "" {
		out["frameId"] = frameID
	}
	return out, nil
}

func jsonArrayItemCount(data []byte) (int, bool) {
	trimmed := strings.TrimSpace(string(data))
	if !strings.HasPrefix(trimmed, "[") {
		return 0, false
	}
	var items []json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
		return 0, false
	}
	return len(items), true
}

func buildEvaluatePreview(s string, maxRunes int) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	return truncateRunes(s, maxRunes) + "..."
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	if len(s) <= maxRunes {
		return s
	}
	n := 0
	for idx := range s {
		if n == maxRunes {
			return s[:idx]
		}
		n++
	}
	return s
}
