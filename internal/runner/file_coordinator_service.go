package runner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const syntheticSubagentLeaseMarker = ":sub:"

func subagentSyntheticLeaseKey(rootSessionID, runtimeTag, extID string) string {
	root := strings.TrimSpace(rootSessionID)
	tag := strings.TrimSpace(runtimeTag)
	ext := strings.TrimSpace(extID)
	if root == "" || ext == "" {
		return root
	}
	if tag == "" {
		tag = "ext"
	}
	return root + syntheticSubagentLeaseMarker + tag + ":" + ext
}

func parseSyntheticSubagentLeaseKey(key string) (rootID, runtimeTag, extID string, ok bool) {
	idx := strings.Index(key, syntheticSubagentLeaseMarker)
	if idx <= 0 {
		return "", "", "", false
	}
	rootID = strings.TrimSpace(key[:idx])
	rest := key[idx+len(syntheticSubagentLeaseMarker):]
	tag, ext, hasSep := strings.Cut(rest, ":")
	if rootID == "" || !hasSep || strings.TrimSpace(ext) == "" {
		return "", "", "", false
	}
	return rootID, strings.TrimSpace(tag), strings.TrimSpace(ext), true
}

func (s *Service) rootLeaseOwner(sessionID string) string {
	cur := strings.TrimSpace(sessionID)
	if s == nil || cur == "" {
		return cur
	}
	if rootID, _, _, ok := parseSyntheticSubagentLeaseKey(cur); ok {
		cur = rootID
	}
	for hop := 0; hop < 8; hop++ {
		if parentID, ok := s.openCodeChildParent.Load(cur); ok && strings.TrimSpace(parentID) != "" && parentID != cur {
			cur = strings.TrimSpace(parentID)
			continue
		}
		rec, ok := s.store.Meta(cur)
		if !ok || !rec.Subagent || strings.TrimSpace(rec.ParentID) == "" || rec.ParentID == cur {
			break
		}
		cur = strings.TrimSpace(rec.ParentID)
	}
	return cur
}

func (s *Service) isLeaseOwnerActive(ownerID string) bool {
	if s == nil || strings.TrimSpace(ownerID) == "" {
		return false
	}
	s.mu.Lock()
	ap := s.procs[ownerID]
	s.mu.Unlock()
	if ap == nil {
		return false
	}
	if ap.wasAborted() && !ap.wasSteered() && !ap.wasRestarting() {
		return false
	}
	return true
}

func (s *Service) describeLeaseOwner(ownerID string) string {
	id := strings.TrimSpace(ownerID)
	if s == nil || id == "" {
		return ""
	}
	if s.store != nil {
		if rec, ok := s.store.Meta(id); ok {
			title := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(rec.Title, "\n", " "), "\r", " "))
			if title != "" {
				title = redactApprovalText(title, 48)
				return fmt.Sprintf("%q / %s", title, id)
			}
		}
	}
	return id
}

func (s *Service) resolveBoundSubagentChildID(rootID, extID string) string {
	rootID = strings.TrimSpace(rootID)
	extID = strings.TrimSpace(extID)
	if s == nil || rootID == "" || extID == "" {
		return ""
	}
	s.mu.Lock()
	ap := s.procs[rootID]
	s.mu.Unlock()
	if ap != nil {
		if childID := strings.TrimSpace(ap.lookupSubagentSessionID(extID, "")); childID != "" {
			return childID
		}
	}
	if s.store != nil {
		if childID, ok := s.store.SubagentChildByExternalID(rootID, extID); ok {
			return strings.TrimSpace(childID)
		}
	}
	return ""
}

func (s *Service) isSubagentLeaseActive(childID string) bool {
	cid := strings.TrimSpace(childID)
	if s == nil || cid == "" {
		return false
	}
	if rootID, _, extID, ok := parseSyntheticSubagentLeaseKey(cid); ok {
		if !s.isLeaseOwnerActive(rootID) {
			return false
		}
		if realChildID := s.resolveBoundSubagentChildID(rootID, extID); realChildID != "" {
			s.mu.Lock()
			busy := s.childBusy[realChildID]
			s.mu.Unlock()
			return busy
		}
		return true
	}
	s.mu.Lock()
	busy := s.childBusy[cid]
	s.mu.Unlock()
	if !busy {
		return false
	}
	rootID := s.rootLeaseOwner(cid)
	return rootID != "" && rootID != cid && s.isLeaseOwnerActive(rootID)
}

func (s *Service) subagentIdentityTuple(key string) (rootID, extID string) {
	trimmed := strings.TrimSpace(key)
	if s == nil || trimmed == "" {
		return "", ""
	}
	if r, _, ext, ok := parseSyntheticSubagentLeaseKey(trimmed); ok {
		return s.rootLeaseOwner(r), ext
	}
	if s.store != nil {
		if rec, ok := s.store.Meta(trimmed); ok && rec.Subagent && strings.TrimSpace(rec.ExternalID) != "" {
			return s.rootLeaseOwner(trimmed), strings.TrimSpace(rec.ExternalID)
		}
	}
	return "", ""
}

func (s *Service) isSubagentDescendantOf(requesterID, holderID string) bool {
	cur := strings.TrimSpace(requesterID)
	target := strings.TrimSpace(holderID)
	if s == nil || cur == "" || target == "" {
		return false
	}
	for hop := 0; hop < 8; hop++ {
		if parentID, ok := s.openCodeChildParent.Load(cur); ok && strings.TrimSpace(parentID) != "" && parentID != cur {
			cur = strings.TrimSpace(parentID)
			if cur == target {
				return true
			}
			continue
		}
		rec, ok := s.store.Meta(cur)
		if !ok || !rec.Subagent || strings.TrimSpace(rec.ParentID) == "" || rec.ParentID == cur {
			return false
		}
		cur = strings.TrimSpace(rec.ParentID)
		if cur == target {
			return true
		}
	}
	return false
}

func (s *Service) sharesSubagentLease(requesterID, holderID string) bool {
	if s.isSubagentDescendantOf(requesterID, holderID) {
		return true
	}
	reqRoot, reqExt := s.subagentIdentityTuple(requesterID)
	holdRoot, holdExt := s.subagentIdentityTuple(holderID)
	return reqRoot != "" && reqRoot == holdRoot && reqExt != "" && reqExt == holdExt
}

func (s *Service) transferSyntheticSubagentLease(rootID, childID, externalID string) {
	rootID = strings.TrimSpace(rootID)
	childID = strings.TrimSpace(childID)
	externalID = strings.TrimSpace(externalID)
	if s == nil || s.subFileCoord == nil || rootID == "" || childID == "" || externalID == "" {
		return
	}
	for _, tag := range []string{"agy", "claude"} {
		s.subFileCoord.TransferOwner(subagentSyntheticLeaseKey(rootID, tag, externalID), childID)
	}
}

func (s *Service) releaseSubagentLease(childID string) {
	cid := strings.TrimSpace(childID)
	if s == nil || s.subFileCoord == nil || cid == "" {
		return
	}
	s.subFileCoord.ReleaseTurn(cid)
	if rootID, extID := s.subagentIdentityTuple(cid); rootID != "" && extID != "" {
		for _, tag := range []string{"agy", "claude"} {
			s.subFileCoord.ReleaseTurn(subagentSyntheticLeaseKey(rootID, tag, extID))
		}
	}
}

func (s *Service) releaseSubagentLeasesForRoot(rootID string) {
	rootID = strings.TrimSpace(rootID)
	if s == nil || rootID == "" {
		return
	}
	s.mu.Lock()
	delete(s.subPeerMods, rootID)
	s.mu.Unlock()
	if s.subFileCoord == nil {
		return
	}
	s.subFileCoord.mu.Lock()
	var childIDs []string
	for cid := range s.subFileCoord.ownerTurns {
		if s.rootLeaseOwner(cid) == rootID {
			childIDs = append(childIDs, cid)
		}
	}
	s.subFileCoord.mu.Unlock()
	for _, cid := range childIDs {
		s.subFileCoord.ReleaseTurn(cid)
	}
}

func (s *Service) stashNativeSubagentPeerMods(rootID string, mods map[string]bool) {
	rootID = strings.TrimSpace(rootID)
	if s == nil || rootID == "" || len(mods) == 0 {
		return
	}
	s.mu.Lock()
	if s.subPeerMods == nil {
		s.subPeerMods = make(map[string]map[string]bool)
	}
	dst := s.subPeerMods[rootID]
	if dst == nil {
		dst = make(map[string]bool, len(mods))
		s.subPeerMods[rootID] = dst
	}
	for k, v := range mods {
		if v && strings.TrimSpace(k) != "" {
			dst[k] = true
		}
	}
	s.mu.Unlock()
}

func (s *Service) consumeNativeSubagentPeerMods(rootID string, paths []string) map[string]bool {
	rootID = strings.TrimSpace(rootID)
	if s == nil || rootID == "" || len(paths) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	src := s.subPeerMods[rootID]
	if len(src) == 0 {
		return nil
	}
	var out map[string]bool
	for _, raw := range paths {
		k := canonicalCoordFileKey(raw)
		if src[raw] || (k != "" && src[k]) {
			if out == nil {
				out = make(map[string]bool, 2)
			}
			out[raw] = true
			if k != "" {
				out[k] = true
				delete(src, k)
			}
			delete(src, raw)
		}
	}
	if len(src) == 0 {
		delete(s.subPeerMods, rootID)
	}
	return out
}

func (s *Service) beginSessionFileTurn(sessionID string) {
	if s == nil || s.fileCoord == nil {
		return
	}
	s.fileCoord.BeginTurn(s.rootLeaseOwner(sessionID))
}

func (s *Service) isWaitingOnPeerFileLease(sessionID string) bool {
	if s == nil || s.fileCoord == nil {
		return false
	}
	holders := s.fileCoord.WaitingHolders(s.rootLeaseOwner(sessionID))
	if len(holders) == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, holderID := range holders {
		if holderAP := s.procs[holderID]; holderAP != nil && holderAP.stall.stalledSince.Load() == 0 {
			return true
		}
	}
	return false
}

func (s *Service) nativeCoordinateFileEdit(rec SessionRecord, ap *activeProcess) func(context.Context, []string, func(string)) (NativeFileEditCoordination, error) {
	ownerID := s.rootLeaseOwner(rec.ID)
	return func(ctx context.Context, paths []string, onWait func(string)) (NativeFileEditCoordination, error) {
		subMods := s.consumeNativeSubagentPeerMods(ownerID, paths)
		if s.fileCoord == nil {
			for _, p := range paths {
				if _, err := os.Lstat(p); os.IsNotExist(err) && s.gate != nil {
					s.gate.recordSessionCreatedFile(rec.ID, p)
				}
			}
			return NativeFileEditCoordination{Release: func() {}, ModifiedByPeer: subMods}, nil
		}
		release, waited, modifiedByPeer, err := s.fileCoord.AcquireAndLock(ctx, ownerID, paths, 0, func(waitedPath string) {
			if ap != nil {
				s.noteActivity(ap)
			}
			if onWait != nil {
				onWait(waitedPath)
			}
		})
		if ap != nil && waited {
			s.noteActivity(ap)
		}
		if err != nil {
			return NativeFileEditCoordination{}, err
		}
		if len(subMods) > 0 {
			if modifiedByPeer == nil {
				modifiedByPeer = subMods
			} else {
				for k, v := range subMods {
					if v {
						modifiedByPeer[k] = true
					}
				}
			}
		}
		if s.gate != nil {
			for _, p := range paths {
				if _, statErr := os.Lstat(p); os.IsNotExist(statErr) {
					s.gate.recordSessionCreatedFile(rec.ID, p)
				}
			}
		}
		return NativeFileEditCoordination{
			Release:        release,
			Waited:         waited,
			ModifiedByPeer: modifiedByPeer,
		}, nil
	}
}

func (s *Service) nativeRecordFileEdit(rec SessionRecord) func([]string) {
	ownerID := s.rootLeaseOwner(rec.ID)
	return func(paths []string) {
		if s.fileCoord != nil {
			s.fileCoord.RecordModified(ownerID, paths)
		}
	}
}

func sameOrNestedDirectory(a, b string) bool {
	a = filepath.Clean(strings.TrimSpace(a))
	b = filepath.Clean(strings.TrimSpace(b))
	if a == "" || b == "" || a == "." || b == "." {
		return false
	}
	if runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		a = strings.ToLower(a)
		b = strings.ToLower(b)
	}
	if a == b {
		return true
	}
	sep := string(filepath.Separator)
	// Never treat filesystem roots ("/" or "c:\") as overlapping every repo.
	if filepath.Dir(a) == a || filepath.Dir(b) == b {
		return false
	}
	return strings.HasPrefix(a, b+sep) || strings.HasPrefix(b, a+sep)
}

func (s *Service) activeOverlappingLocalPeerSessions(rec SessionRecord) []SessionRecord {
	if s == nil || s.store == nil || rec.Subagent || rec.SandboxModeValue() != "local" {
		return nil
	}
	targetDir := canonicalCoordFileKey(firstNonEmptyStr(rec.WorktreePath, rec.ProjectDir))
	if targetDir == "" {
		return nil
	}
	s.mu.Lock()
	activeIDs := make([]string, 0, len(s.procs))
	for id, ap := range s.procs {
		if id == rec.ID || ap == nil {
			continue
		}
		if ap.wasAborted() && !ap.wasSteered() && !ap.wasRestarting() {
			continue
		}
		activeIDs = append(activeIDs, id)
	}
	s.mu.Unlock()
	if len(activeIDs) == 0 {
		return nil
	}
	sort.Strings(activeIDs)
	var peers []SessionRecord
	for _, id := range activeIDs {
		peer, ok := s.store.Meta(id)
		if !ok || peer.Subagent || peer.SandboxModeValue() != "local" {
			continue
		}
		peerDir := canonicalCoordFileKey(firstNonEmptyStr(peer.WorktreePath, peer.ProjectDir))
		if !sameOrNestedDirectory(targetDir, peerDir) {
			continue
		}
		peers = append(peers, peer)
	}
	return peers
}

// Persist only the anonymous count, never peer IDs, paths or arbitrary prompt
// text. Keep this renderer stable for existing turns across session reloads.
const nativeLocalPeersKey = "nativeLocalPeersV1"

func (s *Service) prependConcurrentLocalSessionNotice(rec SessionRecord, userBlocks []NativeContentBlock, storedParts []MessagePart) []NativeContentBlock {
	if len(userBlocks) == 0 {
		return userBlocks
	}
	count := len(s.activeOverlappingLocalPeerSessions(rec))
	if count == 0 {
		return userBlocks
	}
	// A synthetic restart prompt has no new durable user message.
	if len(storedParts) > 0 {
		if storedParts[0].Metadata == nil {
			storedParts[0].Metadata = make(map[string]interface{})
		}
		storedParts[0].Metadata[nativeLocalPeersKey] = count
	}
	return prependLocalPeerSnapshot(userBlocks, count)
}

func prependLocalPeerSnapshot(userBlocks []NativeContentBlock, count int) []NativeContentBlock {
	if count <= 0 || len(userBlocks) == 0 {
		return userBlocks
	}
	var b strings.Builder
	b.WriteString("<hoxi_concurrent_local_sessions>\n")
	b.WriteString("Snapshot for this turn only; do not infer current activity from past notices.\n")
	if count == 1 {
		b.WriteString("1 other active Hoxi local-mode session is running in this same or overlapping working tree.\n")
	} else {
		fmt.Fprintf(&b, "%d other active Hoxi local-mode sessions are running in this same or overlapping working tree.\n", count)
	}
	b.WriteString("Hoxi's file coordinator only serializes direct edit tools (edit/write/apply_patch); it does NOT coordinate shell scripts, file moves, symlink rewrites, or nested Git repositories.\n")
	b.WriteString("- Do NOT create ad-hoc git worktrees under .tmp/ or $TMPDIR, convert tracked files into cross-repo symlinks, or run bulk restructuring scripts across shared directories while peer sessions are active.\n")
	b.WriteString("- Keep edits strictly within non-overlapping files, or stop and ask the user to switch to Hoxi Worktree isolation or finish/commit the peer task first.\n")
	b.WriteString("</hoxi_concurrent_local_sessions>")
	notice := NativeContentBlock{Type: "text", Text: b.String()}
	out := make([]NativeContentBlock, 0, len(userBlocks)+1)
	out = append(out, notice)
	out = append(out, userBlocks...)
	return out
}

func (s *Service) acquireNativeSubagentFileLeases(ctx context.Context, parentSessionID, subagentSessionID string, paths []string) (bool, string) {
	if s == nil || s.subFileCoord == nil || len(paths) == 0 {
		return true, ""
	}
	cleanPaths := make([]string, 0, len(paths))
	for _, p := range paths {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			cleanPaths = append(cleanPaths, trimmed)
		}
	}
	if len(cleanPaths) == 0 {
		return true, ""
	}
	ownerID := s.rootLeaseOwner(parentSessionID)
	subID := strings.TrimSpace(subagentSessionID)
	s.subFileCoord.mu.Lock()
	limit := s.subFileCoord.maxWait
	s.subFileCoord.mu.Unlock()
	touchActivity := func(string) {
		s.mu.Lock()
		ap := s.procs[ownerID]
		s.mu.Unlock()
		if ap != nil {
			s.noteActivity(ap)
		}
	}
	if subID != "" && subID != ownerID && s.isSubagentLeaseActive(subID) {
		subRel, subWaited, subMods, err := s.subFileCoord.AcquireAndLock(ctx, subID, cleanPaths, limit, touchActivity)
		if subRel != nil {
			subRel()
		}
		if subWaited {
			touchActivity("")
		}
		if err != nil {
			return false, err.Error()
		}
		if len(subMods) > 0 {
			s.stashNativeSubagentPeerMods(ownerID, subMods)
		}
		return true, ""
	}
	subWaited, err := s.subFileCoord.WaitUntilAvailable(ctx, cleanPaths, limit, touchActivity)
	if subWaited {
		touchActivity("")
	}
	if err != nil {
		return false, err.Error()
	}
	if subWaited {
		mods := make(map[string]bool, len(cleanPaths)*2)
		for _, p := range cleanPaths {
			mods[p] = true
			if k := canonicalCoordFileKey(p); k != "" {
				mods[k] = true
			}
		}
		s.stashNativeSubagentPeerMods(ownerID, mods)
	}
	return true, ""
}

func (s *Service) acquireHookFileLease(ctx context.Context, sessionID, path string) (bool, string) {
	if s == nil || s.fileCoord == nil || strings.TrimSpace(path) == "" {
		return true, ""
	}
	subID := strings.TrimSpace(sessionID)
	ownerID := s.rootLeaseOwner(subID)
	if subID != "" && subID != ownerID {
		if _, _, _, isSynth := parseSyntheticSubagentLeaseKey(subID); !isSynth {
			if _, extID := s.subagentIdentityTuple(subID); extID != "" {
				s.transferSyntheticSubagentLease(ownerID, subID, extID)
			}
		}
	}
	s.fileCoord.mu.Lock()
	limit := s.fileCoord.hookMaxWait
	s.fileCoord.mu.Unlock()
	if dl, ok := ctx.Deadline(); ok {
		if rem := time.Until(dl) - 2*time.Second; rem > 0 && rem < limit {
			limit = rem
		}
	}
	var deadline time.Time
	if limit > 0 {
		deadline = time.Now().Add(limit)
	}
	touchActivity := func(string) {
		s.mu.Lock()
		ap := s.procs[ownerID]
		s.mu.Unlock()
		if ap != nil {
			s.noteActivity(ap)
		}
	}
	release, waited, _, err := s.fileCoord.AcquireAndLock(ctx, ownerID, []string{path}, limit, touchActivity)
	if release != nil {
		release()
	}
	if err == nil && s.subFileCoord != nil {
		rem := limit
		if !deadline.IsZero() {
			rem = time.Until(deadline)
			if rem <= 0 {
				err = fmt.Errorf("timed out waiting for another active subagent in this session to finish modifying %q", filepath.Base(path))
			}
		}
		if err == nil {
			if subID != "" && subID != ownerID && s.isSubagentLeaseActive(subID) {
				subRel, subWaited, _, subErr := s.subFileCoord.AcquireAndLock(ctx, subID, []string{path}, rem, touchActivity)
				if subRel != nil {
					subRel()
				}
				waited = waited || subWaited
				err = subErr
			} else if subID == ownerID {
				subWaited, subErr := s.subFileCoord.WaitUntilAvailable(ctx, []string{path}, rem, touchActivity)
				waited = waited || subWaited
				err = subErr
			}
		}
	}
	if waited {
		touchActivity("")
	}
	if err != nil {
		return false, err.Error()
	}
	return true, ""
}

func (s *Service) noteCompletedFileEdits(sessionID string, part MessagePart) {
	if s == nil || s.fileCoord == nil || part.Type != "tool" || part.State == nil || part.State.Status != "completed" {
		return
	}
	if !isRunnerEditingTool(part.Tool) {
		return
	}
	rec, ok := s.store.Meta(sessionID)
	if ok && rec.Runtime == string(RuntimeNative) {
		return
	}
	rawPaths := extractEditedPathsFromPart(part)
	if len(rawPaths) == 0 {
		return
	}
	baseDir := firstNonEmptyStr(rec.WorktreePath, rec.ProjectDir, s.rootDir)
	absPaths := make([]string, 0, len(rawPaths))
	for _, p := range rawPaths {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		if !filepath.IsAbs(trimmed) && baseDir != "" {
			trimmed = filepath.Join(baseDir, trimmed)
		}
		if _, err := os.Stat(filepath.Dir(trimmed)); err == nil {
			absPaths = append(absPaths, trimmed)
		}
	}
	if len(absPaths) > 0 {
		s.fileCoord.RecordModified(s.rootLeaseOwner(sessionID), absPaths)
	}
}
