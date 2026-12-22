package browser

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
	"github.com/hoxiai/hoxi/internal/subproc"
)

const browserGracefulCloseTimeout = 3 * time.Second

type singletonState int

const (
	singletonUnlocked singletonState = iota
	singletonStale
	singletonActive
)

// SetProfileRoot configures the base directory for persistent desktop Chrome
// profiles (for example ~/.hoxi/browser-profile). An empty path disables
// persistent profiles and falls back to temporary profiles.
func (s *Service) SetProfileRoot(dir string) {
	dir = strings.TrimSpace(dir)
	var persistedToken string
	if dir != "" {
		for _, sessionDir := range hashedDirectories(filepath.Clean(dir) + "-background") {
			if pendingBackgroundDeletion(sessionDir) {
				removeBackgroundData(sessionDir)
			}
		}
		tokenPath := filepath.Join(dir, ".hoxi-extension-token")
		if raw, err := os.ReadFile(tokenPath); err == nil {
			candidate := strings.TrimSpace(string(raw))
			if len(candidate) == 64 && isHexToken(candidate) {
				persistedToken = candidate
			}
		}
	}
	s.mu.Lock()
	s.profileRoot = dir
	if persistedToken != "" {
		s.linkToken = persistedToken
	}
	s.mu.Unlock()
}

func (s *Service) persistLinkToken() {
	s.mu.Lock()
	dir := s.profileRoot
	token := s.linkToken
	s.mu.Unlock()
	if dir == "" || len(token) != 64 {
		return
	}
	tokenPath := filepath.Join(dir, ".hoxi-extension-token")
	if _, err := os.Stat(tokenPath); err == nil {
		return
	}
	_ = hoxipaths.WriteFileAtomic(tokenPath, []byte(token+"\n"), 0o600)
}

func isHexToken(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return len(s) > 0
}

// SetDefaultWindowMode controls whether new scopes default to launching a
// visible desktop Chrome window with a persistent profile instead of a
// headless temporary browser. Setting HOXI_BROWSER_HEADLESS=1 forces headless.
func (s *Service) SetDefaultWindowMode(window bool) {
	if os.Getenv("HOXI_BROWSER_HEADLESS") == "1" {
		window = false
	}
	s.mu.Lock()
	s.defaultWindow = window
	s.mu.Unlock()
}

// allocateLoopbackDebugPort reserves and releases an unused non-zero loopback
// TCP port for Chrome's --remote-debugging-port flag. Passing a concrete
// non-zero port in desktop window mode avoids Chromium's automatic
// AutomationControlled mode (which activates on --remote-debugging-port=0)
// without requiring --disable-blink-features=AutomationControlled, which
// triggers Chrome's "unsupported command-line flag" warning infobar.
func allocateLoopbackDebugPort() int {
	ipv6Available := false
	if probe6, err := net.Listen("tcp6", "[::1]:0"); err == nil {
		ipv6Available = true
		_ = probe6.Close()
	}
	for range 8 {
		ln4, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return 0
		}
		addr, ok := ln4.Addr().(*net.TCPAddr)
		port := 0
		if ok {
			port = addr.Port
		}
		if port <= 0 {
			_ = ln4.Close()
			return 0
		}
		if !ipv6Available {
			_ = ln4.Close()
			return port
		}
		ln6, err6 := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(port)))
		if err6 == nil {
			_ = ln6.Close()
			_ = ln4.Close()
			return port
		}
		_ = ln4.Close()
	}
	return 0
}

// allocatorOptions builds Chrome launch flags. Desktop window mode avoids
// chromedp's headless test flags (--enable-automation, --disable-extensions,
// --use-mock-keychain, --disable-features=site-per-process, etc.) and passes
// an explicit loopback --remote-debugging-port so persistent profiles behave
// like a normal desktop Chrome window without showing unsupported-flag banners.
func (sc *scope) allocatorOptions(profile string) []chromedp.ExecAllocatorOption {
	debugPort := 0
	if sc.window || sc.background {
		debugPort = allocateLoopbackDebugPort()
	}
	return sc.allocatorOptionsWithDebugPort(profile, debugPort)
}

func (sc *scope) allocatorOptionsWithDebugPort(profile string, debugPort int) []chromedp.ExecAllocatorOption {
	var opts []chromedp.ExecAllocatorOption
	if sc.window || sc.background {
		opts = []chromedp.ExecAllocatorOption{
			chromedp.NoFirstRun,
			chromedp.NoDefaultBrowserCheck,
			// Keep timers and rendering responsive when the window is occluded
			// or Chrome runs headless in the background.
			chromedp.Flag("disable-background-timer-throttling", true),
			chromedp.Flag("disable-backgrounding-occluded-windows", true),
			chromedp.Flag("disable-renderer-backgrounding", true),
		}
		if sc.background {
			// Never use the test allocator's mock keychain, plaintext password
			// store or reduced site isolation for real saved logins.
			opts = append(opts, chromedp.Headless, chromedp.Flag("disable-extensions", true))
		}
		if debugPort > 0 && debugPort <= 65535 {
			opts = append(opts, chromedp.Flag("remote-debugging-port", strconv.Itoa(debugPort)))
		}
	} else {
		opts = append(opts, chromedp.DefaultExecAllocatorOptions[:]...)
	}
	opts = append(opts,
		chromedp.UserDataDir(profile),
		chromedp.WindowSize(sc.width, sc.height),
		// Back/forward-cache restores fire no document load, so chromedp's
		// history actions would wait until the request deadline.
		chromedp.Flag("disable-back-forward-cache", true),
		chromedp.Flag("disk-cache-size", strconv.Itoa(diskCacheBytes)),
	)
	if sc.previewProxy != nil && sc.previewProxy.Addr() != "" {
		opts = append(opts,
			chromedp.Flag("proxy-server", "http://"+sc.previewProxy.Addr()),
			chromedp.Flag("proxy-bypass-list", "<-loopback>"),
			chromedp.Flag("force-webrtc-ip-handling-policy", "disable_non_proxied_udp"),
			chromedp.Flag("webrtc-ip-handling-policy", "disable_non_proxied_udp"),
		)
	} else if sc.proxyBridge != nil && sc.proxyBridge.Addr() != "" {
		opts = append(opts,
			chromedp.Flag("proxy-server", "http://"+sc.proxyBridge.Addr()),
			chromedp.Flag("force-webrtc-ip-handling-policy", "disable_non_proxied_udp"),
			chromedp.Flag("webrtc-ip-handling-policy", "disable_non_proxied_udp"),
		)
	}
	if loc := strings.TrimSpace(sc.env.Locale); loc != "" {
		opts = append(opts, chromedp.Flag("lang", loc))
	}
	if tz := strings.TrimSpace(sc.env.Timezone); tz != "" {
		opts = append(opts, chromedp.Env("TZ="+tz))
	}
	if execPath := resolveBrowserExecPath(); execPath != "" {
		opts = append(opts, chromedp.ExecPath(execPath))
	}
	return opts
}

func (s *Service) desiredProfileRoot(sc *scope) string {
	s.mu.Lock()
	root := s.profileRoot
	resolveProfile := s.resolveProfile
	s.mu.Unlock()
	if root == "" {
		return ""
	}
	root = filepath.Clean(root)
	if resolveProfile != nil {
		if subKey := sanitizeProfileSubKey(resolveProfile(sc.sessionID, sc.directory)); subKey != "" && subKey != "default" {
			root = filepath.Join(root+"-stores", subKey)
		}
	}
	return root
}

// acquirePersistentProfile selects and prepares the persistent profile
// directory for sc. When another idle scope is holding the primary profile,
// its Chrome is closed first so the user's primary login state can be reused
// without a Chrome SingletonLock conflict.
func (s *Service) acquirePersistentProfile(sc *scope) (string, error) {
	root := s.desiredProfileRoot(sc)
	if root == "" {
		return "", nil
	}
	s.mu.Lock()
	isBusy := s.isSessionBusy
	var others []*scope
	for _, other := range s.scopes {
		if other != sc && other.window {
			others = append(others, other)
		}
	}
	s.mu.Unlock()
	busyPrimary := false
	usedFallback := make(map[string]bool)
	for _, other := range others {
		if s.desiredProfileRoot(other) != root {
			continue
		}
		select {
		case other.gate <- struct{}{}:
			if !other.closed && other.browser != nil {
				if other.profile == root {
					if other.manual || other.hasBusySession(other.sessionID, isBusy) {
						busyPrimary = true
					} else {
						other.resetBrowser()
					}
				} else if other.profile != "" {
					usedFallback[other.profile] = true
				}
			}
			<-other.gate
		default:
			// Another scope sharing this profile root is actively executing an
			// operation; do not block on its gate (which could deadlock) or steal
			// its profile.
			busyPrimary = true
		}
	}
	profile := root
	if !busyPrimary && isProfileLocked(root) {
		// Another live process (such as a sibling Hoxi build variant or an external
		// Chrome instance) holds the primary profile lock; isolate into -sessions
		// instead of deleting its SingletonLock and corrupting the shared profile.
		busyPrimary = true
	}
	if busyPrimary {
		session := sc.sessionID
		if session == "" {
			session = "default"
		}
		profile = filepath.Join(root+"-sessions", session)
		for suffix := 2; usedFallback[profile] || isProfileLocked(profile); suffix++ {
			profile = filepath.Join(root+"-sessions", fmt.Sprintf("%s-%d", session, suffix))
		}
	}
	if err := os.MkdirAll(profile, 0o700); err != nil {
		return "", err
	}
	sc.profileRootUsed = root
	cleanStaleSingletonLocks(profile)
	return profile, nil
}

func sanitizeProfileSubKey(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 96 || strings.Contains(raw, "..") {
		return ""
	}
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return ""
		}
		if !isAlphaNum && c != '_' && c != '-' && c != '.' {
			return ""
		}
	}
	return raw
}

func sameLocalHostname(lockHost, currentHost string) bool {
	lockHost = strings.TrimSpace(lockHost)
	currentHost = strings.TrimSpace(currentHost)
	if lockHost == "" || currentHost == "" {
		return false
	}
	if strings.EqualFold(lockHost, currentHost) {
		return true
	}
	short := func(h string) (string, bool) {
		base, rest, ok := strings.Cut(h, ".")
		if !ok {
			return h, true
		}
		if strings.EqualFold(rest, "local") || strings.EqualFold(rest, "lan") || strings.EqualFold(rest, "home.arpa") {
			return base, true
		}
		return "", false
	}
	lb, lok := short(lockHost)
	cb, cok := short(currentHost)
	return lok && cok && lb != "" && strings.EqualFold(lb, cb)
}

func singletonLockCheck(profile, currentHost string, pidAlive func(int) bool) singletonState {
	if isOSProfileLockHeld(profile) {
		return singletonActive
	}
	lockPath := filepath.Join(profile, "SingletonLock")
	info, err := os.Lstat(lockPath)
	if errors.Is(err, fs.ErrNotExist) {
		return singletonUnlocked
	}
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		return singletonActive
	}
	target, err := os.Readlink(lockPath)
	if err != nil {
		return singletonActive
	}
	idx := strings.LastIndexByte(target, '-')
	if idx <= 0 || idx >= len(target)-1 {
		return singletonActive
	}
	pid, err := strconv.Atoi(target[idx+1:])
	if err != nil || pid <= 0 {
		return singletonActive
	}
	if !sameLocalHostname(target[:idx], currentHost) {
		return singletonActive
	}
	if pidAlive == nil || pidAlive(pid) {
		return singletonActive
	}
	return singletonStale
}

func singletonLockState(profile string) singletonState {
	host, _ := os.Hostname()
	return singletonLockCheck(profile, host, isLocalPIDAlive)
}

func isProfileLocked(profile string) bool {
	return singletonLockState(profile) == singletonActive
}

// cleanStaleSingletonLocks removes leftover Chromium Singleton* lock files
// only when the lock holder on this machine has exited; an active lock is
// never deleted.
func cleanStaleSingletonLocks(profile string) {
	switch singletonLockState(profile) {
	case singletonActive:
		return
	case singletonStale:
		_ = os.Remove(filepath.Join(profile, "SingletonLock"))
		fallthrough
	case singletonUnlocked:
		_ = os.Remove(filepath.Join(profile, "SingletonCookie"))
		_ = os.Remove(filepath.Join(profile, "SingletonSocket"))
	}
}

func (sc *scope) closeBrowserGracefully() {
	if sc.browser == nil || sc.browser.Err() != nil {
		return
	}
	c := chromedp.FromContext(sc.browser)
	if c == nil || c.Browser == nil {
		return
	}
	graceCtx, cancel := context.WithTimeout(sc.browser, browserGracefulCloseTimeout)
	defer cancel()
	_ = chromedp.Cancel(graceCtx)
}

// resetBrowser tears down a scope's Chrome process while keeping the scope's
// mode and manual control settings intact. Persistent profile directories are
// preserved on disk.
func (sc *scope) resetBrowser() {
	if sc.stream != nil {
		sc.stream.cancel()
		sc.stream = nil
	}
	if sc.pointerState.timer != nil {
		sc.pointerState.timer.Stop()
	}
	for _, n := range sc.navigations {
		n.stop()
	}
	clear(sc.navigations)
	if !sc.pooled {
		sc.closeBrowserGracefully()
	}
	for _, cancel := range sc.tabCancels {
		cancel()
	}
	if sc.browserCancel != nil {
		sc.browserCancel()
		sc.browserCancel = nil
	}
	clear(sc.tabs)
	sc.tabMu.Lock()
	clear(sc.sessionTabs)
	clear(sc.tabOwners)
	clear(sc.recentPopups)
	sc.workflowTabID = ""
	sc.tabMu.Unlock()
	clear(sc.tabCancels)
	clear(sc.viewports)
	clear(sc.pendingViewportReset)
	clear(sc.diagnostics)
	clear(sc.snapshotRefs)
	if sc.pooled {
		bcID := sc.browserContextID
		if sc.service != nil && sc.service.headlessPool != nil {
			sc.service.headlessPool.release(bcID)
		}
		sc.pooled = false
		sc.browserContextID = ""
		sc.browser = nil
		sc.tabID = ""
		sc.profile = ""
		sc.profileRootUsed = ""
		sc.persistentProfile = false
	}
	if sc.allocatorCancel != nil {
		sc.allocatorCancel()
		sc.allocatorCancel = nil
	}
	if sc.releaseProfile != nil {
		sc.releaseProfile()
		sc.releaseProfile = nil
	}
	sc.browser = nil
	sc.tabID = ""
	sc.profileRootUsed = ""
	if sc.proxyBridge != nil {
		sc.proxyBridge.Close()
		sc.proxyBridge = nil
	}
	if sc.previewProxy != nil {
		sc.previewProxy.Close()
		sc.previewProxy = nil
	}
	sc.previewNavBlocked.Store(0)
	sc.previewNavBlockedAcked = 0
	sc.previewLastAllowedURL = ""
	sc.env = StoreEnvConfig{}
	sc.envFingerprint = ""
	if sc.persistentProfile {
		sc.ledger.Forget(sc.ledgerID)
		sc.ledgerID = ""
		sc.profile = ""
		sc.persistentProfile = false
	} else if sc.profile != "" {
		if os.RemoveAll(sc.profile) == nil {
			sc.ledger.Forget(sc.ledgerID)
			sc.ledgerID = ""
		}
		sc.profile = ""
	}
	if sc.workflows != nil {
		sc.workflows.mu.Lock()
		root := sc.workflows.root
		sc.workflows.root = ""
		clear(sc.workflows.uploads)
		clear(sc.workflows.dialogs)
		clear(sc.workflows.tabs)
		clear(sc.workflows.frames)
		clear(sc.workflows.knownTargets)
		sc.workflows.downloads = nil
		sc.workflows.error = ""
		sc.workflows.uploaded = 0
		sc.workflows.mu.Unlock()
		if root != "" && os.RemoveAll(root) == nil {
			sc.ledger.Forget(sc.transferLedgerID)
			sc.transferLedgerID = ""
		}
	}
}

// focusWindow activates the selected tab and brings the desktop Chrome window
// to the foreground.
func (sc *scope) focusWindow(ctx context.Context) error {
	if sc.tabID != "" {
		if err := sc.withTab(ctx, chromedp.ActionFunc(func(ctx context.Context) error {
			return target.ActivateTarget(target.ID(sc.tabID)).Do(ctx)
		})); err != nil {
			return err
		}
	}
	if !sc.window || sc.browser == nil {
		return nil
	}
	proc := chromedp.FromContext(sc.browser).Browser.Process()
	if proc == nil || proc.Pid <= 0 {
		return nil
	}
	focusOSProcess(proc.Pid)
	return nil
}

func focusOSProcess(pid int) {
	if pid <= 0 {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		script := fmt.Sprintf(`tell application "System Events" to set frontmost of first process whose unix id is %d to true`, pid)
		_ = subproc.CommandContext(ctx, "osascript", "-e", script).Run()
	case "windows":
		script := fmt.Sprintf(`(New-Object -ComObject WScript.Shell).AppActivate(%d) | Out-Null`, pid)
		_ = subproc.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-WindowStyle", "Hidden", "-Command", script).Run()
	}
}

func resolveBrowserExecPath() string {
	switch runtime.GOOS {
	case "darwin":
		const macChrome = "/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
		if st, err := os.Stat(macChrome); err == nil && !st.IsDir() {
			return macChrome
		}
	case "windows":
		var roots []string
		for _, k := range []string{"ProgramFiles", "ProgramFiles(x86)", "LocalAppData"} {
			if v := strings.TrimSpace(os.Getenv(k)); v != "" {
				roots = append(roots, v)
			}
		}
		for _, r := range roots {
			p := filepath.Join(r, "Google", "Chrome", "Application", "chrome.exe")
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
		if p, err := exec.LookPath("chrome"); err == nil {
			return p
		}
		for _, r := range roots {
			p := filepath.Join(r, "Microsoft", "Edge", "Application", "msedge.exe")
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				return p
			}
		}
		if p, err := exec.LookPath("msedge"); err == nil {
			return p
		}
	}
	return ""
}
