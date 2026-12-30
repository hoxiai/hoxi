package runner

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/hoxiai/hoxi/internal/hoxipaths"
)

const (
	trustedReadOnlyScriptTTL           = 15 * time.Minute
	maxTrustedReadOnlyScriptsPerSess   = 128
	maxTrustedReadOnlyScriptBytes      = 128 << 10
	trustedReadOnlyScriptTokenPrefix   = "ros_"
	workPackageManifestFilename        = "work-package.json"
	workPackageReadOnlyScriptsFilename = "readonly-scripts.json"
)

// TrustedReadOnlyScriptIssueInput registers one read-only browser script
// produced by an installed official Work App MCP tool for a single session.
type TrustedReadOnlyScriptIssueInput struct {
	SessionID      string
	AppID          string
	ScriptKind     string
	Expression     string
	ReadOnly       bool
	AllowedDomains []string
}

// TrustedReadOnlyScriptVerifyInput validates a hoxi_browser evaluate invocation
// against either a host-issued short-lived scriptToken or the installed Work
// App package manifest whitelist.
type TrustedReadOnlyScriptVerifyInput struct {
	SessionID    string
	BoundAppID   string
	AppID        string
	ScriptKind   string
	ScriptToken  string
	ScriptSHA256 string
	Expression   string
	Domain       string
}

// TrustedReadOnlyScriptVerdict reports whether a trusted read-only script
// passed all signature, hash, manifest, domain, and static read-only checks.
type TrustedReadOnlyScriptVerdict struct {
	Allowed        bool
	AppID          string
	ScriptKind     string
	ExpressionHash string
	Domain         string
	Source         string // "token" | "manifest"
	Reason         string
}

type trustedReadOnlyScriptEntry struct {
	Token          string
	SessionID      string
	AppID          string
	ScriptKind     string
	ExpressionHash string
	AllowedDomains []string
	AppHosts       []string
	ReadOnly       bool
	IssuedAt       time.Time
	ExpiresAt      time.Time
}

type trustedReadOnlyScriptStore struct {
	mu      sync.Mutex
	byToken map[string]trustedReadOnlyScriptEntry
	bySess  map[string][]string
}

type workAppReadOnlyScriptManifestEntry struct {
	Kind           string   `json:"kind"`
	ReadOnly       bool     `json:"readOnly"`
	SHA256         string   `json:"sha256,omitempty"`
	File           string   `json:"file,omitempty"`
	AllowedDomains []string `json:"allowedDomains,omitempty"`
}

type workAppInstalledManifest struct {
	AppID           string
	PkgDir          string
	AllowedHosts    []string
	ReadOnlyScripts []workAppReadOnlyScriptManifestEntry
}

var (
	readOnlyScriptKindPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]{0,127}$`)
	readOnlySHA256Pattern     = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)

	// Static defense-in-depth denylist rejecting any JS attempting clicks, form
	// submissions, DOM/input/cookie/storage writes, mutating network requests,
	// navigation changes, or dynamic code execution — even if signed.
	readOnlyScriptForbiddenPatterns = []struct {
		name string
		re   *regexp.Regexp
	}{
		{"dom_click_or_submit", regexp.MustCompile(`(?i)\.\s*(?:click|submit|requestSubmit|dispatchEvent|focus)\s*\(|(?:\[\s*['"\x60]\s*(?:click|submit|requestSubmit|dispatchEvent)\s*['"\x60]\s*\])`)},
		{"synthetic_input_event", regexp.MustCompile(`\bnew\s+(?:MouseEvent|PointerEvent|KeyboardEvent|InputEvent|SubmitEvent|Event)\b`)},
		{"dom_mutation_or_injection", regexp.MustCompile(`(?i)(?:\.(?:innerHTML|outerHTML|value|checked|selected|selectedIndex)\s*=[^=])|(?:\.\s*(?:insertAdjacentHTML|insertAdjacentElement|appendChild|removeChild|replaceChild|remove|setAttribute|removeAttribute)\s*\()|(?:\bdocument\s*\.\s*(?:write|writeln)\s*\()|(?:\bcreateElement\s*\(\s*['"\x60]script\b)`)},
		{"storage_or_cookie_write", regexp.MustCompile(`(?i)(?:\bdocument\s*\.\s*cookie\s*=[^=])|(?:\b(?:localStorage|sessionStorage)\s*\.\s*(?:setItem|removeItem|clear)\s*\()|(?:\bindexedDB\s*\.\s*deleteDatabase\s*\()`)},
		{"mutating_network_request", regexp.MustCompile(`(?i)(?:method\s*:\s*['"\x60](?:POST|PUT|DELETE|PATCH)['"\x60])|(?:\.\s*open\s*\(\s*['"\x60](?:POST|PUT|DELETE|PATCH)['"\x60])|(?:\bnavigator\s*\.\s*sendBeacon\s*\()|(?:\bnew\s+(?:WebSocket|EventSource)\b)`)},
		{"navigation_or_popup", regexp.MustCompile(`(?i)(?:\b(?:window\s*\.\s*)?location\s*(?:\.\s*(?:href|pathname|search|hash)\s*=[^=]|\.\s*(?:assign|replace|reload)\s*\())|(?:\bwindow\s*\.\s*open\s*\()|(?:\bhistory\s*\.\s*(?:pushState|replaceState)\s*\()`)},
		{"dynamic_code_execution", regexp.MustCompile(`(?:\beval\s*\()|(?:\bnew\s+Function\b)|(?:\bFunction\s*\()|(?:\bimport\s*\()`)},
	}
)

// ValidateReadOnlyBrowserScriptJS statically verifies that expr is a bounded,
// strictly read-only data collection script containing no click/submit/write/
// storage/cookie/mutating-network/navigation/dynamic-eval primitives.
func ValidateReadOnlyBrowserScriptJS(expr string) error {
	if strings.TrimSpace(expr) == "" {
		return errors.New("read-only script expression is empty")
	}
	if len(expr) > maxTrustedReadOnlyScriptBytes {
		return fmt.Errorf("read-only script exceeds %d byte limit", maxTrustedReadOnlyScriptBytes)
	}
	if strings.ContainsRune(expr, '\x00') {
		return errors.New("read-only script contains NUL byte")
	}
	for _, rule := range readOnlyScriptForbiddenPatterns {
		if rule.re.MatchString(expr) {
			return fmt.Errorf("script violates read-only policy (%s)", rule.name)
		}
	}
	return nil
}

func sha256HexString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func normalizeDomainList(raw []string) []string {
	if len(raw) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(raw))
	var out []string
	for _, item := range raw {
		p := strings.ToLower(strings.TrimSpace(item))
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	return out
}

func resolveInstalledWorkAppContentDir(realPkgDir string) (string, error) {
	currentPath := filepath.Join(realPkgDir, "current")
	if _, err := os.Lstat(currentPath); err == nil {
		realCurrent, err := filepath.EvalSymlinks(currentPath)
		if err != nil {
			return "", errors.New("current package target invalid")
		}
		realCurrent = filepath.Clean(realCurrent)
		if !isBundleStrictSubpath(realPkgDir, realCurrent) {
			return "", errors.New("current package escapes app directory")
		}
		st, err := os.Stat(realCurrent)
		if err != nil || !st.IsDir() {
			return "", errors.New("current package target is not a directory")
		}
		return realCurrent, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return realPkgDir, nil
}

func loadInstalledWorkAppManifest(appID string) (workAppInstalledManifest, error) {
	id, err := hoxipaths.ValidateWorkAppID(appID)
	if err != nil {
		return workAppInstalledManifest{}, fmt.Errorf("invalid work app id %q", appID)
	}
	pkgRoot := hoxipaths.WorkPackagesDir()
	if strings.TrimSpace(pkgRoot) == "" {
		return workAppInstalledManifest{}, errors.New("work packages directory unavailable")
	}
	realPkgRoot, err := filepath.EvalSymlinks(filepath.Clean(pkgRoot))
	if err != nil {
		return workAppInstalledManifest{}, fmt.Errorf("work app %q is not installed", id)
	}
	pkgDir := filepath.Join(realPkgRoot, id)
	info, err := os.Lstat(pkgDir)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return workAppInstalledManifest{}, fmt.Errorf("work app %q is not installed", id)
	}
	realPkgDir, err := filepath.EvalSymlinks(pkgDir)
	if err != nil || !isBundleStrictSubpath(realPkgRoot, realPkgDir) {
		return workAppInstalledManifest{}, fmt.Errorf("work app %q package path is invalid", id)
	}
	contentDir, err := resolveInstalledWorkAppContentDir(realPkgDir)
	if err != nil {
		return workAppInstalledManifest{}, fmt.Errorf("work app %q package path is invalid", id)
	}

	manifestPath := filepath.Join(contentDir, workPackageManifestFilename)
	mInfo, err := os.Lstat(manifestPath)
	if err != nil || !mInfo.Mode().IsRegular() || mInfo.Mode()&os.ModeSymlink != 0 {
		return workAppInstalledManifest{}, fmt.Errorf("work app %q manifest missing", id)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return workAppInstalledManifest{}, fmt.Errorf("read work app %q manifest: %w", id, err)
	}
	var doc struct {
		ID      string `json:"id"`
		Session struct {
			BrowserPolicy struct {
				AllowedHosts []string `json:"allowedHosts"`
			} `json:"browserPolicy"`
		} `json:"session"`
		ReadOnlyScripts []workAppReadOnlyScriptManifestEntry `json:"readOnlyScripts"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return workAppInstalledManifest{}, fmt.Errorf("parse work app %q manifest: %w", id, err)
	}
	if docID := strings.TrimSpace(doc.ID); docID != "" && !strings.EqualFold(docID, id) {
		return workAppInstalledManifest{}, fmt.Errorf("work app manifest id %q does not match %q", docID, id)
	}

	scripts := append([]workAppReadOnlyScriptManifestEntry(nil), doc.ReadOnlyScripts...)
	extraPath := filepath.Join(contentDir, workPackageReadOnlyScriptsFilename)
	if eInfo, eErr := os.Lstat(extraPath); eErr == nil && eInfo.Mode().IsRegular() && eInfo.Mode()&os.ModeSymlink == 0 {
		if extraRaw, rErr := os.ReadFile(extraPath); rErr == nil {
			var extraDoc struct {
				Scripts []workAppReadOnlyScriptManifestEntry `json:"scripts"`
			}
			if json.Unmarshal(extraRaw, &extraDoc) == nil && len(extraDoc.Scripts) > 0 {
				scripts = append(scripts, extraDoc.Scripts...)
			} else {
				var list []workAppReadOnlyScriptManifestEntry
				if json.Unmarshal(extraRaw, &list) == nil && len(list) > 0 {
					scripts = append(scripts, list...)
				}
			}
		}
	}

	return workAppInstalledManifest{
		AppID:           id,
		PkgDir:          contentDir,
		AllowedHosts:    normalizeDomainList(doc.Session.BrowserPolicy.AllowedHosts),
		ReadOnlyScripts: scripts,
	}, nil
}

func readSafeAppScriptFileHash(pkgDir, relFile string) (string, error) {
	rel := strings.TrimSpace(relFile)
	if rel == "" || filepath.IsAbs(rel) || strings.HasPrefix(rel, "~") || strings.Contains(rel, "\x00") {
		return "", errors.New("invalid manifest script file path")
	}
	slash := strings.ReplaceAll(rel, "\\", "/")
	for _, seg := range strings.Split(slash, "/") {
		if seg == "" || seg == "." || seg == ".." || seg == ".git" {
			return "", errors.New("invalid manifest script path segment")
		}
	}
	abs := filepath.Join(pkgDir, filepath.FromSlash(slash))
	cur := pkgDir
	for _, seg := range strings.Split(slash, "/") {
		cur = filepath.Join(cur, seg)
		fi, err := os.Lstat(cur)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("manifest script path missing or symlinked")
		}
	}
	realFile, err := filepath.EvalSymlinks(abs)
	if err != nil || !isBundleStrictSubpath(pkgDir, realFile) {
		return "", errors.New("manifest script escapes package directory")
	}
	f, err := os.Open(realFile)
	if err != nil {
		return "", err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxTrustedReadOnlyScriptBytes+1))
	if err != nil || len(data) > maxTrustedReadOnlyScriptBytes {
		return "", errors.New("manifest script file exceeds limit")
	}
	return sha256HexString(string(data)), nil
}

func matchManifestReadOnlyScript(m workAppInstalledManifest, scriptKind, exprHash string) ([]string, bool, error) {
	for _, entry := range m.ReadOnlyScripts {
		if !entry.ReadOnly || strings.TrimSpace(entry.Kind) != scriptKind {
			continue
		}
		declaredHash := strings.ToLower(strings.TrimSpace(entry.SHA256))
		if declaredHash != "" && !readOnlySHA256Pattern.MatchString(declaredHash) {
			return nil, false, errors.New("invalid sha256 in work app readOnlyScripts manifest")
		}
		fileHash := ""
		if strings.TrimSpace(entry.File) != "" {
			var err error
			fileHash, err = readSafeAppScriptFileHash(m.PkgDir, entry.File)
			if err != nil {
				return nil, false, err
			}
			if declaredHash != "" && subtle.ConstantTimeCompare([]byte(declaredHash), []byte(fileHash)) != 1 {
				return nil, false, errors.New("work app manifest sha256 does not match packaged script file")
			}
		}
		expected := declaredHash
		if expected == "" {
			expected = fileHash
		}
		if expected == "" {
			continue
		}
		if subtle.ConstantTimeCompare([]byte(expected), []byte(exprHash)) == 1 {
			domains := normalizeDomainList(entry.AllowedDomains)
			if len(domains) == 0 {
				domains = m.AllowedHosts
			}
			return domains, true, nil
		}
	}
	return nil, false, nil
}

func (s *Service) ensureTrustedReadOnlyScriptStore() *trustedReadOnlyScriptStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.trustedReadOnlyScripts == nil {
		s.trustedReadOnlyScripts = &trustedReadOnlyScriptStore{
			byToken: make(map[string]trustedReadOnlyScriptEntry),
			bySess:  make(map[string][]string),
		}
	}
	return s.trustedReadOnlyScripts
}

func (s *Service) forgetTrustedReadOnlyScripts(sessionID string) {
	if s == nil {
		return
	}
	sid := strings.TrimSpace(sessionID)
	if sid == "" {
		return
	}
	s.mu.Lock()
	st := s.trustedReadOnlyScripts
	s.mu.Unlock()
	if st == nil {
		return
	}
	st.mu.Lock()
	for _, tok := range st.bySess[sid] {
		delete(st.byToken, tok)
	}
	delete(st.bySess, sid)
	st.mu.Unlock()
}

// IssueTrustedReadOnlyBrowserScript validates a read-only browser collection
// script produced by an installed Work App's official MCP tool and mints a
// short-lived, session-bound scriptToken bound to (appId, scriptKind, sha256).
func (s *Service) IssueTrustedReadOnlyBrowserScript(in TrustedReadOnlyScriptIssueInput) (string, string, error) {
	if s == nil {
		return "", "", errors.New("runner service unavailable")
	}
	if !in.ReadOnly {
		return "", "", errors.New("only scripts explicitly declaring readOnly=true can be signed")
	}
	sid := strings.TrimSpace(in.SessionID)
	if sid == "" {
		return "", "", errors.New("sessionID is required")
	}
	kind := strings.TrimSpace(in.ScriptKind)
	if !readOnlyScriptKindPattern.MatchString(kind) {
		return "", "", fmt.Errorf("invalid read-only script kind %q", in.ScriptKind)
	}
	if err := ValidateReadOnlyBrowserScriptJS(in.Expression); err != nil {
		return "", "", err
	}
	manifest, err := loadInstalledWorkAppManifest(in.AppID)
	if err != nil {
		return "", "", err
	}
	exprHash := sha256HexString(in.Expression)

	allowedDomains := normalizeDomainList(in.AllowedDomains)
	if len(manifest.ReadOnlyScripts) > 0 {
		// A package allowlist must not be bypassed by renaming the kind.
		mDomains, matched, mErr := matchManifestReadOnlyScript(manifest, kind, exprHash)
		if mErr != nil {
			return "", "", mErr
		}
		if !matched {
			return "", "", fmt.Errorf("script %s/%s hash does not match installed work app manifest", manifest.AppID, kind)
		}
		if len(mDomains) > 0 {
			allowedDomains = mDomains
		}
	}
	if len(allowedDomains) == 0 {
		allowedDomains = manifest.AllowedHosts
	}

	now := time.Now()
	token := trustedReadOnlyScriptTokenPrefix + randomHex(16)
	entry := trustedReadOnlyScriptEntry{
		Token:          token,
		SessionID:      sid,
		AppID:          manifest.AppID,
		ScriptKind:     kind,
		ExpressionHash: exprHash,
		AllowedDomains: allowedDomains,
		AppHosts:       manifest.AllowedHosts,
		ReadOnly:       true,
		IssuedAt:       now,
		ExpiresAt:      now.Add(trustedReadOnlyScriptTTL),
	}

	st := s.ensureTrustedReadOnlyScriptStore()
	st.mu.Lock()
	defer st.mu.Unlock()
	kept := st.bySess[sid][:0]
	for _, existingTok := range st.bySess[sid] {
		if existing, ok := st.byToken[existingTok]; ok && now.Before(existing.ExpiresAt) {
			kept = append(kept, existingTok)
		} else {
			delete(st.byToken, existingTok)
		}
	}
	for len(kept) >= maxTrustedReadOnlyScriptsPerSess {
		evict := kept[0]
		kept = kept[1:]
		delete(st.byToken, evict)
	}
	kept = append(kept, token)
	st.bySess[sid] = kept
	st.byToken[token] = entry
	return token, exprHash, nil
}

// A digest is an identifier, never an authority. Look it up only among the
// bounded grants issued from official responses in this very session.
func (s *Service) issuedScriptToken(sid, appID, kind, hash string) string {
	st := s.ensureTrustedReadOnlyScriptStore()
	st.mu.Lock()
	defer st.mu.Unlock()
	tokens := st.bySess[sid]
	for i := len(tokens) - 1; i >= 0; i-- {
		e := st.byToken[tokens[i]]
		if strings.EqualFold(e.AppID, strings.TrimSpace(appID)) && e.ScriptKind == kind && e.ExpressionHash == hash && time.Now().Before(e.ExpiresAt) {
			return e.Token
		}
	}
	return ""
}

// VerifyTrustedReadOnlyBrowserScript validates a hoxi_browser evaluate call
// against a host-issued scriptToken or installed Work App manifest whitelist.
func (s *Service) VerifyTrustedReadOnlyBrowserScript(in TrustedReadOnlyScriptVerifyInput) TrustedReadOnlyScriptVerdict {
	deny := func(appID, kind, domain, reason string) TrustedReadOnlyScriptVerdict {
		return TrustedReadOnlyScriptVerdict{
			Allowed:    false,
			AppID:      strings.TrimSpace(appID),
			ScriptKind: strings.TrimSpace(kind),
			Domain:     NormalizeDomainHost(domain),
			Reason:     reason,
		}
	}
	if s == nil {
		return deny(in.AppID, in.ScriptKind, in.Domain, "runner service unavailable")
	}
	sid := strings.TrimSpace(in.SessionID)
	if sid == "" {
		return deny(in.AppID, in.ScriptKind, in.Domain, "sessionID is required")
	}
	if err := ValidateReadOnlyBrowserScriptJS(in.Expression); err != nil {
		return deny(in.AppID, in.ScriptKind, in.Domain, err.Error())
	}
	exprHash := sha256HexString(in.Expression)
	boundApp := strings.TrimSpace(in.BoundAppID)
	liveDomain := NormalizeDomainHost(in.Domain)
	if in.ScriptSHA256 != "" {
		if !readOnlySHA256Pattern.MatchString(in.ScriptSHA256) || !strings.EqualFold(in.ScriptSHA256, exprHash) {
			return deny(in.AppID, in.ScriptKind, liveDomain, "tampered read-only script: scriptSha256 mismatch")
		}
		if in.ScriptToken == "" && in.AppID != "" && in.ScriptKind != "" {
			in.ScriptToken = s.issuedScriptToken(sid, in.AppID, in.ScriptKind, exprHash)
		}
	}

	checkDomain := func(allowed []string, appID, kind string) (string, bool) {
		if len(allowed) == 0 {
			return "", true
		}
		if liveDomain == "" || !MatchesAllowedDomain(liveDomain, allowed) {
			return fmt.Sprintf("domain %q is not allowed for trusted read-only script %s/%s", liveDomain, appID, kind), false
		}
		return "", true
	}

	if tok := strings.TrimSpace(in.ScriptToken); tok != "" {
		s.mu.Lock()
		st := s.trustedReadOnlyScripts
		s.mu.Unlock()
		if st == nil {
			return deny(in.AppID, in.ScriptKind, liveDomain, "unknown or expired read-only scriptToken")
		}
		st.mu.Lock()
		entry, ok := st.byToken[tok]
		now := time.Now()
		if ok && !now.Before(entry.ExpiresAt) {
			delete(st.byToken, tok)
			ok = false
		}
		st.mu.Unlock()
		if !ok {
			return deny(in.AppID, in.ScriptKind, liveDomain, "unknown or expired read-only scriptToken")
		}
		if entry.SessionID != sid {
			return deny(entry.AppID, entry.ScriptKind, liveDomain, "scriptToken does not belong to this session")
		}
		if !entry.ReadOnly {
			return deny(entry.AppID, entry.ScriptKind, liveDomain, "scriptToken is not marked readOnly")
		}
		if reqApp := strings.TrimSpace(in.AppID); reqApp != "" && !strings.EqualFold(reqApp, entry.AppID) {
			return deny(entry.AppID, entry.ScriptKind, liveDomain, "appId does not match scriptToken")
		}
		if reqKind := strings.TrimSpace(in.ScriptKind); reqKind != "" && reqKind != entry.ScriptKind {
			return deny(entry.AppID, entry.ScriptKind, liveDomain, "scriptKind does not match scriptToken")
		}
		if boundApp != "" && !strings.EqualFold(boundApp, entry.AppID) {
			return deny(entry.AppID, entry.ScriptKind, liveDomain, fmt.Sprintf("scriptToken appId %q conflicts with session app %q", entry.AppID, boundApp))
		}
		if subtle.ConstantTimeCompare([]byte(entry.ExpressionHash), []byte(exprHash)) != 1 {
			return deny(entry.AppID, entry.ScriptKind, liveDomain, "tampered read-only script: expression sha256 does not match signed scriptToken")
		}
		if reason, ok := checkDomain(entry.AppHosts, entry.AppID, entry.ScriptKind); !ok {
			return deny(entry.AppID, entry.ScriptKind, liveDomain, reason)
		}
		if reason, ok := checkDomain(entry.AllowedDomains, entry.AppID, entry.ScriptKind); !ok {
			return deny(entry.AppID, entry.ScriptKind, liveDomain, reason)
		}
		return TrustedReadOnlyScriptVerdict{
			Allowed:        true,
			AppID:          entry.AppID,
			ScriptKind:     entry.ScriptKind,
			ExpressionHash: exprHash,
			Domain:         liveDomain,
			Source:         "token",
		}
	}

	reqApp := strings.TrimSpace(in.AppID)
	reqKind := strings.TrimSpace(in.ScriptKind)
	if reqApp == "" || reqKind == "" {
		return deny(reqApp, reqKind, liveDomain, "arbitrary browser.evaluate is forbidden inside workflow; require a signed Work App read-only scriptToken or manifest (appId, scriptKind)")
	}
	if !readOnlyScriptKindPattern.MatchString(reqKind) {
		return deny(reqApp, reqKind, liveDomain, fmt.Sprintf("invalid scriptKind %q", reqKind))
	}
	if boundApp != "" && !strings.EqualFold(boundApp, reqApp) {
		return deny(reqApp, reqKind, liveDomain, fmt.Sprintf("appId %q conflicts with session app %q", reqApp, boundApp))
	}
	manifest, err := loadInstalledWorkAppManifest(reqApp)
	if err != nil {
		return deny(reqApp, reqKind, liveDomain, err.Error())
	}
	allowedDomains, matched, err := matchManifestReadOnlyScript(manifest, reqKind, exprHash)
	if err != nil {
		return deny(manifest.AppID, reqKind, liveDomain, err.Error())
	}
	if !matched {
		return deny(manifest.AppID, reqKind, liveDomain, fmt.Sprintf("unregistered or tampered script: (%s, %s, sha256) not found in installed work app readOnlyScripts manifest", manifest.AppID, reqKind))
	}
	if reason, ok := checkDomain(manifest.AllowedHosts, manifest.AppID, reqKind); !ok {
		return deny(manifest.AppID, reqKind, liveDomain, reason)
	}
	if reason, ok := checkDomain(allowedDomains, manifest.AppID, reqKind); !ok {
		return deny(manifest.AppID, reqKind, liveDomain, reason)
	}
	return TrustedReadOnlyScriptVerdict{
		Allowed:        true,
		AppID:          manifest.AppID,
		ScriptKind:     reqKind,
		ExpressionHash: exprHash,
		Domain:         liveDomain,
		Source:         "manifest",
	}
}

func (s *Service) evaluateWorkflowTrustedReadOnlyEvaluate(
	sessionID string,
	scope WorkflowScopeContext,
	args map[string]any,
) (WorkflowToolDecision, bool) {
	if args == nil || hasFoldedKeyCollision(args, "action") {
		return WorkflowToolDecision{}, false
	}
	if strings.ToLower(strings.TrimSpace(foldedStringArg(args, "action"))) != "evaluate" {
		return WorkflowToolDecision{}, false
	}
	invalid := func() (WorkflowToolDecision, bool) {
		return WorkflowToolDecision{
			Allowed:        false,
			Classification: "denied",
			RedlineReason:  "policy_or_exec_redline",
			Action:         "browser.evaluate",
			Reason:         "invalid or ambiguous arguments in hoxi_browser evaluate call",
		}, true
	}
	for _, k := range []string{"text", "scriptToken", "appId", "scriptKind", "kind", "scriptSha256", "readOnly"} {
		if hasFoldedKeyCollision(args, k) {
			return invalid()
		}
		if raw, present := foldedArg(args, k); present {
			if k == "readOnly" {
				if raw != true {
					return invalid()
				}
			} else if str, ok := raw.(string); !ok || strings.TrimSpace(str) == "" {
				return invalid()
			}
		}
	}
	scriptToken := strings.TrimSpace(foldedStringArg(args, "scriptToken"))
	appID := strings.TrimSpace(foldedStringArg(args, "appId"))
	scriptKind := strings.TrimSpace(foldedStringArg(args, "scriptKind"))
	if kind := strings.TrimSpace(foldedStringArg(args, "kind")); kind != "" {
		if scriptKind != "" && scriptKind != kind {
			return invalid()
		}
		scriptKind = kind
	}
	if scriptToken == "" && appID == "" && scriptKind == "" {
		return WorkflowToolDecision{}, false
	}
	expr := ""
	if rawText, ok := foldedArg(args, "text"); ok {
		if sVal, ok := rawText.(string); ok {
			expr = sVal
		}
	}
	domain := s.resolveLiveAutonomyDomain(AutonomyActionRequest{
		SessionID: sessionID,
		Directory: scope.Directory,
		Tool:      BuiltInBrowserMCPToolName,
		Arguments: args,
	})
	verdict := s.VerifyTrustedReadOnlyBrowserScript(TrustedReadOnlyScriptVerifyInput{
		SessionID:    sessionID,
		BoundAppID:   scope.AppID,
		AppID:        appID,
		ScriptKind:   scriptKind,
		ScriptToken:  scriptToken,
		ScriptSHA256: foldedStringArg(args, "scriptSha256"),
		Expression:   expr,
		Domain:       domain,
	})
	if verdict.Allowed {
		return WorkflowToolDecision{
			Allowed:        true,
			Classification: "trusted-readonly-script",
			Action:         "browser.evaluate.readonly",
			AppID:          verdict.AppID,
			ScriptKind:     verdict.ScriptKind,
			ScriptSHA256:   verdict.ExpressionHash,
			Domain:         verdict.Domain,
		}, true
	}
	return WorkflowToolDecision{
		Allowed:        false,
		Classification: "denied",
		RedlineReason:  "policy_or_exec_redline",
		Action:         "browser.evaluate",
		AppID:          verdict.AppID,
		ScriptKind:     verdict.ScriptKind,
		Domain:         verdict.Domain,
		Reason:         "trusted read-only script rejected: " + verdict.Reason,
	}, true
}
