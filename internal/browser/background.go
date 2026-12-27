package browser

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/gofrs/flock"
	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const backgroundMode = "background"

var (
	errSessionDeleting   = errors.New("browser session being deleted")
	errBindingChanged    = errors.New("background browser account changed")
	errBackgroundProfile = errors.New("background browser profile unavailable")
	errBackgroundBusy    = errors.New("background browser profile in use")
)

// Directory names contain no project paths, store IDs or user-controlled path
// components. Keep the mode marker outside Chrome's user-data directory.
func profileHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

func backgroundSessionDir(root, session string) string {
	return filepath.Join(root+"-background", profileHash(session))
}

func backgroundMarker(root string, key scopeKey) (string, error) {
	if root == "" || key.session == "default" || strings.HasPrefix(key.session, previewScopePrefix) {
		return "", nil
	}
	dir := backgroundSessionDir(root, key.session)
	marker := filepath.Join(dir, profileHash(key.directory)+".enabled")
	for _, path := range []string{filepath.Dir(dir), dir} {
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			return marker, nil
		}
		if err != nil || !info.IsDir() {
			return "", errBackgroundProfile
		}
	}
	if pendingBackgroundDeletion(dir) {
		return "", errSessionDeleting
	}
	return marker, nil
}

// Only a desktop mode action may opt a scope into persistence. A missing
// marker means the old default. Other read failures must not open a window.
func (s *Service) savedBackground(key scopeKey) (bool, error) {
	path, err := backgroundMarker(s.currentProfileRoot(), key)
	if err != nil || path == "" {
		return false, err
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() {
		return false, errBackgroundProfile
	}
	return true, nil
}

func (s *Service) saveBackground(key scopeKey, enabled bool) error {
	path, err := backgroundMarker(s.currentProfileRoot(), key)
	if err != nil || path == "" {
		return errBackgroundProfile
	}
	if enabled {
		err = hoxipaths.WriteFileAtomic(path, nil, 0o600)
	} else {
		err = os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
	}
	if err != nil {
		return errBackgroundProfile
	}
	return nil
}

func (sc *scope) mode() string {
	if sc.background {
		return backgroundMode
	}
	if sc.window {
		return "window"
	}
	return ""
}

// The caller holds sc.gate. Routing also reads window under the service lock.
func (sc *scope) setMode(window, background bool) {
	sc.service.mu.Lock()
	sc.window, sc.background = window, background
	sc.service.mu.Unlock()
}

// canAutoBackground reports whether sc can persist a session-scoped background
// headless profile (inheriting any Work App store profile via resolveProfile).
func (sc *scope) canAutoBackground() bool {
	if sc == nil || sc.service == nil {
		return false
	}
	root := sc.service.currentProfileRoot()
	if root == "" || sc.sessionID == "" || sc.sessionID == "default" || strings.HasPrefix(sc.sessionID, previewScopePrefix) {
		return false
	}
	if _, err := backgroundMarker(root, scopeKey{directory: sc.directory, session: sc.sessionID}); err != nil {
		return false
	}
	return true
}

// hasActiveScope reports whether key currently owns a live browser process, an
// attached Chrome Link extension, a pending pairing flow, or manual UI control.
func (s *Service) hasActiveScope(key scopeKey) bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	sc := s.scopes[key]
	s.mu.Unlock()
	if sc == nil {
		return false
	}
	select {
	case sc.gate <- struct{}{}:
		active := !sc.closed && (sc.browser != nil || sc.extension != nil || sc.manual || sc.pairToken != "")
		<-sc.gate
		return active
	default:
		// Scope gate is actively held by an in-flight operation.
		return true
	}
}

func (s *Service) backgroundProfile(sc *scope, env StoreEnvConfig) (string, error) {
	dir, _, err := s.backgroundProfileWithAccount(sc, env)
	return dir, err
}

func (s *Service) backgroundProfileWithAccount(sc *scope, env StoreEnvConfig) (string, string, error) {
	key := scopeKey{directory: sc.directory, session: sc.sessionID}
	root := s.currentProfileRoot()
	marker, err := backgroundMarker(root, key)
	if err != nil || marker == "" {
		return "", "", errBackgroundProfile
	}
	s.mu.Lock()
	resolve := s.resolveProfile
	bgScope := s.backgroundScope
	s.mu.Unlock()
	var account string
	if resolve != nil {
		account = resolve(key.session, key.directory)
	}
	identity := key.directory + "\x00" + account + "\x00" + env.StoreID
	if ns := sc.engine.namespace(); ns != "" {
		identity += "\x00" + ns
	}
	name := profileHash(identity)
	if bgScope == BackgroundScopeProject {
		return filepath.Join(root+"-background", "projects", name), account, nil
	}
	return filepath.Join(filepath.Dir(marker), name), account, nil
}

// Called under the scope gate, including for read-only probes, streams, live
// pointer input and transfers, which do not go through start(). Never replay
// an action aimed at the old account against a newly bound account.
func (sc *scope) checkBackgroundBinding() error {
	if !sc.background || sc.browser == nil {
		return nil
	}
	env, err := sc.service.resolveScopeEnv(sc)
	if err == nil && env.fingerprint() == sc.envFingerprint {
		if profile, account, pErr := sc.service.backgroundProfileWithAccount(sc, env); pErr == nil {
			if profile == sc.profile {
				return nil
			}
			// Only backgroundProfileScope (session <-> project) changed while account and
			// store isolation stayed identical; close cleanly so start() reopens on the new scope.
			if account == sc.backgroundAccount && !sc.manual {
				sc.resetBrowser()
				return nil
			}
		}
	}
	sc.resetBrowser()
	return errBindingChanged
}

// Reserve before launching Chrome, including the gap before SingletonLock is
// created. Never take over another process or silently use an empty profile.
func lockBackgroundProfile(profile string) (*flock.Flock, error) {
	lock := flock.New(profile+".lock", flock.SetPermissions(0o600))
	locked, err := lock.TryLock()
	if err != nil {
		return nil, errBackgroundProfile
	}
	if !locked {
		return nil, errBackgroundBusy
	}
	if isProfileLocked(profile) {
		_ = lock.Close()
		return nil, errBackgroundBusy
	}
	return lock, nil
}

func ensureBackgroundSessionDir(dir string) error {
	parent := filepath.Dir(dir)
	for _, p := range []string{parent, dir} {
		info, err := os.Lstat(p)
		if errors.Is(err, os.ErrNotExist) {
			if mkErr := os.Mkdir(p, 0o700); mkErr != nil && !errors.Is(mkErr, os.ErrExist) {
				return errBackgroundProfile
			}
			info, err = os.Lstat(p)
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errBackgroundProfile
		}
	}
	return nil
}

func (sc *scope) releaseIdlePeerBackgroundProfile(profile string) {
	if sc == nil || sc.service == nil || profile == "" {
		return
	}
	sc.service.mu.Lock()
	isBusy := sc.service.isSessionBusy
	var others []*scope
	for _, other := range sc.service.scopes {
		if other != sc && other.background {
			others = append(others, other)
		}
	}
	sc.service.mu.Unlock()
	for _, other := range others {
		select {
		case other.gate <- struct{}{}:
			if !other.closed && other.browser != nil && other.profile == profile &&
				!other.manual && !other.hasBusySession(other.sessionID, isBusy) {
				other.resetBrowser()
			}
			<-other.gate
		default:
		}
	}
}

func (sc *scope) reserveBackgroundProfile(profile string) error {
	dir := filepath.Dir(profile)
	if err := ensureBackgroundSessionDir(dir); err != nil {
		return err
	}
	if pendingBackgroundDeletion(dir) {
		return errSessionDeleting
	}
	sc.releaseIdlePeerBackgroundProfile(profile)
	lock, err := lockBackgroundProfile(profile)
	if err != nil {
		return err
	}
	if pendingBackgroundDeletion(dir) {
		_ = lock.Close()
		return errSessionDeleting
	}
	if err := os.Mkdir(profile, 0o700); (err != nil && !errors.Is(err, os.ErrExist)) || !isRealDir(profile) {
		_ = lock.Close()
		return errBackgroundProfile
	}
	sc.releaseProfile = func() {
		_ = lock.Close()
		if pendingBackgroundDeletion(dir) {
			removeBackgroundData(dir)
		}
	}
	return nil
}

func hashedDirectories(parent string) []string {
	if !isRealDir(parent) {
		return nil
	}
	entries, _ := os.ReadDir(parent)
	var dirs []string
	for _, e := range entries {
		if e.IsDir() && len(e.Name()) == 32 && isHexToken(e.Name()) {
			dirs = append(dirs, filepath.Join(parent, e.Name()))
		}
	}
	return dirs
}

const deletionMarker = ".pending-delete"

func pendingBackgroundDeletion(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, deletionMarker))
	return err == nil && info.Mode().IsRegular()
}

func forgetBackgroundSession(root, session string) int64 {
	if root == "" || !isRealDir(root+"-background") {
		return 0
	}
	dir := backgroundSessionDir(root, session)
	if !isRealDir(dir) {
		return 0
	}
	// A sibling build can still be using this directory. Leave a tombstone
	// for its release hook or a later host startup instead of losing ownership.
	_ = hoxipaths.WriteFileAtomic(filepath.Join(dir, deletionMarker), nil, 0o600)
	return removeBackgroundData(dir)
}

func removeBackgroundData(dir string) int64 {
	if !isRealDir(filepath.Dir(dir)) || !isRealDir(dir) {
		return 0
	}
	var freed int64
	for _, profile := range hashedDirectories(dir) {
		lock, err := lockBackgroundProfile(profile)
		if err != nil {
			continue // a different Hoxi process still owns it
		}
		size := dirBytes(profile)
		if os.RemoveAll(profile) == nil {
			freed += size
		}
		_ = lock.Close()
	}
	if len(hashedDirectories(dir)) != 0 {
		return freed // keep both the mode and the retry marker until cleanup succeeds
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		name := e.Name()
		if len(name) >= 32 && isHexToken(name[:32]) && (name[32:] == ".enabled" || name[32:] == ".lock") {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
	_ = os.Remove(filepath.Join(dir, deletionMarker))
	_ = os.Remove(dir) // never recursively delete unknown or still-live entries
	return freed
}
