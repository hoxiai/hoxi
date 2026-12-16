package runner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/runner/shellpolicy"
)

const (
	projectGrantFile = "approval-project-grants.json"
	maxProjectGrants = 256
	maxDevExecutable = 128 << 20
	devOfferKey      = "hoxiDevelopmentGrant"
)

// Only the executable, checkout and allowed operation are stored. Do not
// persist command lines, script contents or test arguments in the grant file.
type developmentGrant struct {
	ID         string `json:"id"`
	Directory  string `json:"directory"`
	Kind       string `json:"kind"`
	Executable string `json:"executable"`
	Action     string `json:"action"`
	CreatedAt  int64  `json:"createdAt,omitempty"`
}

func (g developmentGrant) sameScope(other developmentGrant) bool {
	return g.Directory == other.Directory && g.Kind == other.Kind && g.Executable == other.Executable && g.Action == other.Action
}

func (s *Service) eligibleDevelopmentSession(sid, cwd string) bool {
	rec, ok := s.effectiveSessionRecord(sid)
	return ok && rec.ArchivedAt == 0 && !rec.Subagent && rec.ParentID == "" && rec.ScheduleID == "" &&
		!s.isScheduledTurnActive(sid) && !rec.HasPathScope() && len(rec.DeniedTools) == 0 &&
		rec.SandboxModeValue() == "local" && rec.WorktreePath == cwd && rec.ProjectDir == cwd
}

func (s *Service) developmentModeActive() bool {
	p := s.ApprovalPolicy()
	return (p.Mode == ApprovalModeAuto || p.Mode == ApprovalModeTrusted) && p.EffectiveRule("bash") == "allow"
}

// This consent is checked only for POSIX shell invocations rooted at the
// local checkout. A session with inherited constraints cannot acquire or reuse
// it. In particular the main checkout's grant never travels to a worktree.
func (s *Service) developmentOffer(sid, cwd, command string) (string, developmentGrant) {
	rec, ok := s.effectiveSessionRecord(sid)
	if !ok {
		return "mode_policy", developmentGrant{}
	}
	reason, parsed := shellpolicy.CommandPromptReason(command, rec.WorktreePath, s.ApprovalPolicy(), s.currentPermissionRules())
	if parsed.Kind == "" {
		return reason, developmentGrant{}
	}
	if runtime.GOOS == "windows" || !s.eligibleDevelopmentSession(sid, cwd) ||
		!filepath.IsAbs(cwd) || filepath.Clean(cwd) != cwd || filepath.Dir(cwd) == cwd || shellpolicy.IsIsolatedWorktree(cwd) ||
		strings.Contains(strings.ToLower(filepath.ToSlash(cwd))+"/", "/.hoxi/") || shellpolicy.IsSensitiveExternalPath(cwd) {
		return "dynamic_executable_path", developmentGrant{}
	}
	root, err := existingDirectory(cwd)
	if err != nil || cwd != root {
		return "unverified_target", developmentGrant{}
	}
	grant := developmentGrant{Directory: root, Kind: parsed.Kind, Executable: parsed.Executable, Action: parsed.Action}
	h := sha256.New()
	for _, field := range []string{"dev-v1", root, grant.Kind, grant.Executable, grant.Action} {
		io.WriteString(h, field+"\x00")
	}
	// No links (including parent components), hidden targets, pipes, devices,
	// elevated binaries or outside paths. Rehash on every use, not by mtime.
	// Validate targets after the potentially expensive SDK hash, and check
	// the identity and policy again before returning the grant.
	var executable os.FileInfo
	for _, rel := range append([]string{parsed.Executable}, parsed.Targets...) {
		p := filepath.Join(root, rel)
		if !pathWithin(root, p) || shellpolicy.IsProtectedWorktreePath(root, p) || shellpolicy.IsSecretFilePath(p) || shellpolicy.IsSensitiveExternalPath(p) {
			return "unverified_target", developmentGrant{}
		}
		real, err := filepath.EvalSymlinks(p)
		if err != nil || real != p {
			return "unverified_target", developmentGrant{}
		}
		info, err := os.Lstat(p)
		if err != nil || (!info.Mode().IsRegular() && !(info.IsDir() && filepath.Base(parsed.Executable) == "go" && rel != parsed.Executable)) {
			return "unverified_target", developmentGrant{}
		}
		if rel == parsed.Executable {
			if !hashDevelopmentTool(root, rel, info, h) {
				return "unverified_target", developmentGrant{}
			}
			executable = info
		}
	}
	tool := filepath.Join(root, parsed.Executable)
	if actual, err := filepath.EvalSymlinks(tool); err != nil || actual != tool || !sameDevelopmentTool(tool, executable) {
		return "unverified_target", developmentGrant{}
	}
	if !s.eligibleDevelopmentSession(sid, root) || !s.developmentModeActive() {
		return "mode_policy", developmentGrant{}
	}
	if !shellpolicy.DevelopmentRulesAllow(command, s.currentPermissionRules()) {
		return "command_rule", developmentGrant{}
	}
	grant.ID = hex.EncodeToString(h.Sum(nil))
	return reason, grant
}

func hashDevelopmentTool(root, rel string, info os.FileInfo, h io.Writer) bool {
	if info.Mode()&0111 == 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid|0002) != 0 || info.Size() < 1 || info.Size() > maxDevExecutable {
		return false
	}
	f, err := os.OpenInRoot(root, rel)
	if err != nil {
		return false
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false
	}
	n, err := io.Copy(h, io.LimitReader(f, maxDevExecutable+1))
	if err != nil || n != info.Size() {
		return false
	}
	return true
}

func sameDevelopmentTool(path string, info os.FileInfo) bool {
	end, err := os.Lstat(path)
	return err == nil && os.SameFile(end, info) && end.Mode() == info.Mode() && end.ModTime() == info.ModTime() && end.Size() == info.Size()
}

type projectGrantDoc struct {
	Version int                `json:"version"`
	Grants  []developmentGrant `json:"grants"`
}

type projectGrantStore struct {
	writer  sync.Mutex // serializes snapshot + stage + commit, never taken under gate.mu
	mu      sync.RWMutex
	path    string
	grants  []developmentGrant
	blocked bool
}

func newProjectGrantStore(customStorePath string) *projectGrantStore {
	path := hoxipaths.Join(projectGrantFile)
	if strings.TrimSpace(customStorePath) != "" {
		path = filepath.Join(filepath.Dir(customStorePath), projectGrantFile)
	}
	s := &projectGrantStore{path: path}
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return s
	}
	if err != nil || !st.Mode().IsRegular() || st.Size() > 2<<20 {
		s.blocked = true
		return s
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		s.blocked = true
		return s
	}
	var doc projectGrantDoc
	if json.Unmarshal(raw, &doc) != nil || doc.Version != 1 || len(doc.Grants) > maxProjectGrants || slices.ContainsFunc(doc.Grants, func(g developmentGrant) bool {
		_, err := hex.DecodeString(g.ID)
		return len(g.ID) != 64 || err != nil || !filepath.IsAbs(g.Directory) || !filepath.IsLocal(g.Executable) || g.Action == "" || g.CreatedAt <= 0
	}) {
		s.blocked = os.Rename(path, path+".corrupt-"+time.Now().UTC().Format("20060102T150405.000000000")) != nil
		return s
	}
	s.grants = doc.Grants
	return s
}

func (s *projectGrantStore) list() []developmentGrant {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]developmentGrant{}, s.grants...)
}

func (s *projectGrantStore) has(grant developmentGrant) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return grant.ID != "" && slices.ContainsFunc(s.grants, func(g developmentGrant) bool { return g.ID == grant.ID && g.sameScope(grant) })
}

// Stage all writes and fsync outside the approval lock. Only the final rename
// and publication happen in the same critical section as accepting the reply.
func (s *projectGrantStore) stage(grants []developmentGrant) (string, error) {
	if s.blocked || len(grants) > maxProjectGrants {
		return "", errors.New("project grant store unavailable or full")
	}
	staged := s.path + ".stage-" + randomHex(12)
	if err := hoxipaths.WriteJSONAtomic(staged, projectGrantDoc{Version: 1, Grants: grants}, 0600); err != nil {
		return "", err
	}
	return staged, nil
}

func (s *projectGrantStore) commit(staged string, grants []developmentGrant) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.Rename(staged, s.path); err != nil {
		return err
	}
	s.grants = grants
	return nil
}

func (s *projectGrantStore) revoke(id string) error {
	s.writer.Lock()
	defer s.writer.Unlock()
	next := slices.DeleteFunc(s.list(), func(g developmentGrant) bool { return g.ID == id })
	staged, err := s.stage(next)
	if err != nil {
		return err
	}
	defer os.Remove(staged)
	return s.commit(staged, next)
}
